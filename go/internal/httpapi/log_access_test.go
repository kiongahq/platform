package httpapi

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// logPages reads log pages as eve, who has a policy only once a test attaches one.
type logPages struct {
	*iamFixture
	traced  *tracedStore
	server  *Server
	request *http.Request
}

func newLogPages(t *testing.T) *logPages {
	t.Helper()
	f := newIAMFixture(t)
	f.provision("eve", "engineer", []string{f.p1})
	traced := &tracedStore{Store: f.repo}
	request := newTestRequest(http.MethodGet, "/api/v1/logs/stream", nil)
	request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "eve", Roles: []string{auth.RoleEngineer}}))
	return &logPages{iamFixture: f, traced: traced, server: &Server{store: traced}, request: request}
}

// page returns the messages of the next page, moves the filter on as a stream
// does, and reports the store calls it took.
func (l *logPages) page(filter *api.LogFilter) (messages []string, calls string, logCalls int) {
	l.t.Helper()
	l.traced.trace()
	entries, next, err := l.server.logPage(l.request, l.traced, *filter)
	if err != nil {
		l.t.Fatal(err)
	}
	for _, entry := range entries {
		messages = append(messages, entry.Message)
	}
	if next < filter.After {
		l.t.Fatalf("the position went back from %d to %d", filter.After, next)
	}
	filter.After = next
	calls, logCalls = l.traced.trace()
	return messages, calls, logCalls
}

func (l *logPages) write(run, pipeline string, messages ...string) {
	l.t.Helper()
	for _, message := range messages {
		if err := l.repo.AppendLogs([]api.LogEntry{{ProjectID: l.p1, PipelineID: pipeline, RunID: run, Source: "runner", Severity: "info", Message: message}}); err != nil {
			l.t.Fatal(err)
		}
	}
}

func (l *logPages) runOf(name string) string {
	l.t.Helper()
	run, err := l.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: l.p1, Name: name}, "admin")
	if err != nil {
		l.t.Fatal(err)
	}
	return run.ID
}

func (l *logPages) deny(pipeline string) {
	l.t.Helper()
	denyOn(l.t, l.iamFixture, "hide-"+pipeline, "logs:Read", "kionga:project/"+l.p1+"/pipeline/"+pipeline, "eve")
}

// restore removes every policy attached to eve.
func (l *logPages) restore() {
	l.t.Helper()
	for _, attachment := range store.Attachments(l.repo) {
		if err := store.Detach(l.repo, attachment.ID, "admin"); err != nil {
			l.t.Fatal(err)
		}
	}
}

func same(got []string, want ...string) bool { return slices.Equal(got, want) }

// Two streams search for different words. A hidden line matches only one of
// them, and the readable line behind it matches both. What the store is asked
// must not differ, whenever the hidden run or the policy appeared.
func TestLogSearchesDoTheSameWork(t *testing.T) {
	start := func(t *testing.T) (*logPages, func(step string)) {
		l := newLogPages(t)
		filters := map[string]*api.LogFilter{}
		for _, query := range []string{"alpha", "beta", "absent"} {
			filters[query] = &api.LogFilter{ProjectIDs: []string{l.p1}, Query: query, Limit: 5}
		}
		return l, func(step string) {
			t.Helper()
			hidden, hiddenCalls, logCalls := l.page(filters["alpha"])
			other, otherCalls, _ := l.page(filters["beta"])
			none, noneCalls, _ := l.page(filters["absent"])
			if !same(hidden, "alpha beta") || !same(other, "alpha beta") || len(none) != 0 {
				t.Fatalf("%s: %v %v %v", step, hidden, other, none)
			}
			want := 2
			if step == "no policy" {
				want = 1
			}
			if hiddenCalls != otherCalls || hiddenCalls != noneCalls || logCalls != want {
				t.Fatalf("%s: a hidden match changes the work:\n%s\n%s\n%s", step, hiddenCalls, otherCalls, noneCalls)
			}
			if filters["alpha"].After != filters["beta"].After {
				t.Fatalf("%s: positions %d and %d", step, filters["alpha"].After, filters["beta"].After)
			}
		}
	}
	t.Run("a stable denial", func(t *testing.T) {
		l, check := start(t)
		l.deny("hidden-flow")
		run := l.runOf("hidden-flow")
		for range 3 {
			l.write(run, "", "alpha secret")
			l.write(l.run1, "", "alpha beta")
			check("the same denial")
		}
	})
	t.Run("a hidden run created later", func(t *testing.T) {
		l, check := start(t)
		l.deny("hidden-flow")
		l.write(l.run1, "", "alpha beta")
		check("before the run")
		for range 3 {
			l.write(l.runOf("hidden-flow"), "", "alpha secret", "alpha secret")
			l.write(l.run1, "", "alpha beta")
			check("after a new run")
		}
	})
	t.Run("a policy attached later", func(t *testing.T) {
		l, check := start(t)
		l.write(l.run1, "", "alpha beta")
		check("no policy")
		run := l.runOf("hidden-flow")
		l.deny("hidden-flow")
		l.deny(l.def1)
		l.write(run, "", "alpha secret")
		l.write(l.run1, l.def1, "alpha secret")
		l.write(l.run1, "", "alpha beta")
		check("after the policy")
	})
}

// A search that finds nothing must cost the same when nothing at all is
// readable: skipping the second call would tell the two apart.
func TestLogPageWithNothingReadableStillQueries(t *testing.T) {
	l := newLogPages(t)
	l.deny("hidden-flow")
	filter := api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 5}
	if got, calls, logCalls := l.page(&filter); len(got) != 0 || logCalls != 2 {
		t.Fatalf("empty log: %v %s", got, calls)
	}
	l.write(l.runOf("hidden-flow"), "", "secret")
	if got, calls, logCalls := l.page(&filter); len(got) != 0 || logCalls != 2 {
		t.Fatalf("only hidden lines: %v %s", got, calls)
	}
}

// Once a permission is back, the lines written from then on are all sent, also
// when another line that was readable all along comes right behind.
func TestRestoredPermissionLosesNoLine(t *testing.T) {
	setup := func(t *testing.T) (*logPages, *api.LogFilter) {
		l := newLogPages(t)
		l.deny(l.def1)
		l.write(l.run1, l.def1, "hidden")
		l.write(l.run1, "", "open")
		filter := &api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 5}
		if got, _, _ := l.page(filter); !same(got, "open") {
			t.Fatalf("while denied: %v", got)
		}
		return l, filter
	}
	t.Run("between two pages", func(t *testing.T) {
		l, filter := setup(t)
		l.restore()
		l.deny("something-else") // eve still has a policy, so every line is still decided
		l.write(l.run1, l.def1, "restored")
		l.write(l.run1, "", "open again")
		if got, _, _ := l.page(filter); !same(got, "restored", "open again") {
			t.Fatalf("after the denial was removed: %v", got)
		}
	})
	// The page has loaded the old policies when the permission returns.
	t.Run("while a page is read", func(t *testing.T) {
		l, filter := setup(t)
		once := false
		l.traced.before = func(call string) {
			if call != "log:owners" || once {
				return
			}
			once = true
			l.restore()
			l.write(l.run1, l.def1, "restored")
			l.write(l.run1, "", "open again")
		}
		if got, _, _ := l.page(filter); !same(got, "restored", "open again") {
			t.Fatalf("restored during the page: %v", got)
		}
	})
}

// Lines that arrive between the decision and the query belong to the next page.
func TestLogPageIgnoresLinesWrittenAfterTheDecision(t *testing.T) {
	l := newLogPages(t)
	l.deny("hidden-flow")
	l.write(l.run1, "", "one")
	filter := &api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 5}
	once := false
	late := l.runOf("train-later")
	l.traced.before = func(call string) {
		if call != "log:query" || once {
			return
		}
		once = true
		l.write(late, "", "late and undecided")
		l.write(l.runOf("hidden-flow"), "", "secret")
		l.write(l.run1, "", "two")
	}
	if got, _, _ := l.page(filter); !same(got, "one") {
		t.Fatalf("first page: %v", got)
	}
	if got, _, _ := l.page(filter); !same(got, "late and undecided", "two") {
		t.Fatalf("second page: %v", got)
	}
}

// Every page but the last is full, and together they hold each readable line
// once, in order. The lines include some whose run is gone or was never named.
func TestLogPagesLoseAndRepeatNothing(t *testing.T) {
	for _, attached := range []bool{false, true} {
		for _, limit := range []int{1, 3, 7} {
			for _, descending := range []bool{false, true} {
				t.Run(fmt.Sprintf("policy=%v limit=%d desc=%v", attached, limit, descending), func(t *testing.T) {
					l := newLogPages(t)
					hidden := l.runOf("hidden-flow")
					var want []string
					for i := range 40 {
						message := fmt.Sprintf("line %02d", i)
						switch i % 5 {
						case 0, 3:
							l.write(l.run1, "", message)
						case 1:
							l.write(hidden, "", message)
						case 2:
							l.write("run-that-is-gone", "", message)
						case 4:
							l.write("", "", message)
						}
						if !attached || i%5 == 0 || i%5 == 3 {
							want = append(want, message)
						}
					}
					logCalls := 1
					if attached {
						l.deny("hidden-flow")
						logCalls = 2
					}
					if descending {
						slices.Reverse(want)
					}
					filter := api.LogFilter{ProjectIDs: []string{l.p1}, Limit: limit, Descending: descending}
					var got []string
					for {
						l.traced.trace()
						entries, next, err := l.server.logPage(l.request, l.traced, filter)
						if err != nil {
							t.Fatal(err)
						}
						if calls, n := l.traced.trace(); n != logCalls {
							t.Fatalf("store calls %s", calls)
						}
						for _, entry := range entries {
							got = append(got, entry.Message)
						}
						if len(entries) < limit {
							break // what a client takes for the end
						}
						last := entries[len(entries)-1].Sequence
						if next != last {
							t.Fatalf("a full page ended at %d, but a stream would continue from %d", last, next)
						}
						if descending {
							filter.Before = last
						} else {
							filter.After = last
						}
					}
					if !slices.Equal(got, want) {
						t.Fatalf("got %v\nwant %v", got, want)
					}
				})
			}
		}
	}
}

// Many runs are read in one call. The answer is the same as one by one.
func TestLogPageDecidesManyRuns(t *testing.T) {
	l := newLogPages(t)
	l.deny("hidden-flow")
	var want []string
	for i := range listRunsAbove {
		l.write(l.runOf("hidden-flow"), "", "secret")
		message := fmt.Sprintf("open %d", i)
		l.write(l.runOf("open-flow"), "", message)
		want = append(want, message)
	}
	l.write("run-that-is-gone", "", "secret")
	got, calls, _ := l.page(&api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 200})
	if !slices.Equal(got, want) || calls != "log:owners runs run log:query" {
		t.Fatalf("%d lines after %s", len(got), calls)
	}
}

// A run that cannot be read is not a run that is gone: hiding its lines would
// let a stream move past them for good.
func TestLogPageFailsWhenARunCannotBeRead(t *testing.T) {
	l := newLogPages(t)
	l.deny("hidden-flow")
	l.write(l.run1, "", "one")
	filter := &api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 5}
	l.traced.runErr = errors.New("connection lost")
	if entries, next, err := l.server.logPage(l.request, l.traced, *filter); err == nil || next != 0 {
		t.Fatalf("%v, position %d, error %v", entries, next, err)
	}
	l.traced.runErr = nil
	if got, _, _ := l.page(filter); !same(got, "one") {
		t.Fatalf("after the store came back: %v", got)
	}
}

// Without a policy one query is made, and only when the role opens logs.
func TestLogPageFollowsTheRoleWithoutAPolicy(t *testing.T) {
	l := newLogPages(t)
	l.write(l.run1, "", "one")
	as := func(value auth.Principal) {
		l.request = l.request.WithContext(auth.WithPrincipal(l.request.Context(), value))
	}
	for _, test := range []struct {
		name     string
		caller   auth.Principal
		projects []string
		calls    int
		want     []string
	}{
		{"engineer of the project", auth.Principal{Subject: "eve", Roles: []string{auth.RoleEngineer}, Provisioned: true, ProjectIDs: []string{l.p1}}, []string{l.p1}, 1, []string{"one"}},
		{"every project", auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}, nil, 1, []string{"one"}},
		{"engineer of another project", auth.Principal{Subject: "eve", Roles: []string{auth.RoleEngineer}, Provisioned: true, ProjectIDs: []string{l.p2}}, []string{l.p1}, 0, nil},
		{"no pipelines service", auth.Principal{Subject: "user-2", Roles: []string{auth.RoleUser}, Provisioned: true, ProjectIDs: []string{l.p1}, Services: []string{"projects"}}, []string{l.p1}, 0, nil},
		{"no role", auth.Principal{Subject: "nobody"}, nil, 0, nil},
	} {
		as(test.caller)
		if got, calls, logCalls := l.page(&api.LogFilter{ProjectIDs: test.projects, Limit: 5}); !same(got, test.want...) || logCalls != test.calls {
			t.Errorf("%s: %v after %q", test.name, got, calls)
		}
	}
}

// The request's end reaches the store.
func TestLogPageStopsWithItsRequest(t *testing.T) {
	for _, attached := range []bool{false, true} {
		l := newLogPages(t)
		if attached {
			l.deny("hidden-flow")
		}
		ctx, cancel := context.WithCancel(l.request.Context())
		cancel()
		if _, _, err := l.server.logPage(l.request.WithContext(ctx), l.traced, api.LogFilter{Limit: 5}); !errors.Is(err, context.Canceled) {
			t.Errorf("policy=%v: %v", attached, err)
		}
	}
}

// A stream does not search the same entries again every second. Its event id
// stays the last line sent: a higher one would tell that hidden lines follow.
func TestLogStreamMovesOnWithoutTellingTheClient(t *testing.T) {
	l := newLogPages(t)
	l.deny("hidden-flow")
	l.write(l.run1, "", "open")
	l.write(l.runOf("hidden-flow"), "", "secret", "secret")
	entries, _ := l.repo.QueryLogs(api.LogFilter{})
	first, last := entries[0].Sequence, entries[len(entries)-1].Sequence
	handler := New(l.traced, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "eve", Roles: []string{auth.RoleEngineer}})))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/logs/stream", nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewScanner(response.Body)
	if !lines.Scan() || lines.Text() != fmt.Sprintf("id: %d", first) {
		t.Fatalf("first event starts with %q, want id %d", lines.Text(), first)
	}
	for {
		l.traced.mu.Lock()
		started := slices.Clone(l.traced.after)
		l.traced.mu.Unlock()
		if len(started) > 1 {
			if started[0] != 0 || started[1] != last {
				t.Fatalf("pages started after %v, want 0 and %d", started, last)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal("no second page")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The next event still arrives, once, with its own id.
	l.write(l.run1, "", "open later")
	var text strings.Builder
	for lines.Scan() {
		text.WriteString(lines.Text() + "\n")
		if strings.Contains(lines.Text(), "open later") {
			break
		}
	}
	if got := text.String(); !strings.Contains(got, fmt.Sprintf("id: %d\n", last+1)) || strings.Contains(got, "secret") {
		t.Fatalf("after the first event: %s", got)
	}
}
