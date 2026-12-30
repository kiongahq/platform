package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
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
			want := 3
			if step == "no policy" {
				want = 2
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
// readable: skipping the last call would tell the two apart.
func TestLogPageWithNothingReadableStillQueries(t *testing.T) {
	l := newLogPages(t)
	l.deny("hidden-flow")
	filter := api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 5}
	if got, calls, logCalls := l.page(&filter); len(got) != 0 || logCalls != 3 {
		t.Fatalf("empty log: %v %s", got, calls)
	}
	l.write(l.runOf("hidden-flow"), "", "secret")
	if got, calls, logCalls := l.page(&filter); len(got) != 0 || logCalls != 3 {
		t.Fatalf("only hidden lines: %v %s", got, calls)
	}
}

// Once a permission is back, the lines written from then on are all sent, also
// when another line that was readable all along comes right behind.
func TestRestoredPermissionLosesNoLine(t *testing.T) {
	setup := func(t *testing.T) (*logPages, *api.LogFilter) {
		l := newLogPages(t)
		l.provisioned()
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
	// The permission returns in the middle of a page. Whether the page used the old
	// policies or the new ones, it and the next one hold both lines, once.
	for _, moment := range logMoments {
		t.Run("while a page is read, at "+moment, func(t *testing.T) {
			l, filter := setup(t)
			done := false
			l.once(moment, func() {
				done = true
				l.restore()
				l.write(l.run1, l.def1, "restored")
				l.write(l.run1, "", "open again")
			})
			first, _, _ := l.page(filter)
			second, _, _ := l.page(filter)
			if got := append(first, second...); !done || !same(got, "restored", "open again") {
				t.Fatalf("restored during the page (it happened: %v): %v", done, got)
			}
		})
	}
}

// A caller names the upper end of a page with before. One above the newest line
// must not let in a line written after the policies were read.
func TestLogPageKeepsItsEndForALaterCursor(t *testing.T) {
	for _, attached := range []bool{false, true} {
		for _, descending := range []bool{false, true} {
			l := newLogPages(t)
			if attached {
				l.deny("something-else")
			}
			attach := l.denial(store.PrincipalUser)
			// Both lines have the same owner: only the end of the page can keep the
			// second one out.
			l.write(l.run1, l.def1, "open")
			l.once("log:query", func() {
				attach()
				l.write(l.run1, l.def1, "secret")
			})
			filter := &api.LogFilter{ProjectIDs: []string{l.p1}, Before: 1 << 40, Limit: 5, Descending: descending}
			if got, _, _ := l.page(filter); !same(got, "open") {
				t.Errorf("policy=%v desc=%v: %v", attached, descending, got)
			}
		}
	}
}

// logMoments are the points in a page at which another gateway can change
// something: before each read that the page is made of.
var logMoments = []string{"log:last", "read:owners", "read:together", "log:owners", "log:query"}

// once runs change ahead of the next call.
func (l *logPages) once(call string, change func()) {
	l.traced.before = func(now string) {
		if now == call {
			l.traced.before = nil
			change()
		}
	}
}

// A line written after its denial is never sent, at whatever moment of a page
// both happen. The reader has no policy until then, or already has another one.
func TestLogPageKeepsALineBehindADenialMadeMeanwhile(t *testing.T) {
	for _, principal := range []string{store.PrincipalUser, store.PrincipalGroup} {
		for _, attached := range []bool{false, true} {
			for _, moment := range logMoments {
				if (moment == "log:owners" || moment == "read:owners") && !attached {
					continue // without a policy there is no such call
				}
				t.Run(fmt.Sprintf("%s policy, attached before=%v, at %s", principal, attached, moment), func(t *testing.T) {
					l := newLogPages(t)
					l.provisioned()
					if attached {
						l.deny("something-else")
					}
					attach := l.denial(principal)
					l.write(l.run1, l.def1, "allowed")
					done := false
					l.once(moment, func() {
						done = true
						attach()
						l.write(l.run1, l.def1, "secret")
						l.write(l.run1, "", "open")
					})
					filter := &api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 5}
					first, calls, _ := l.page(filter)
					second, _, _ := l.page(filter)
					got := append(first, second...)
					if !done {
						t.Fatalf("no call %s in %s", moment, calls)
					}
					// A line from before the denial may be sent or not, depending on
					// the policies the page was decided by.
					got = slices.DeleteFunc(got, func(message string) bool { return message == "allowed" })
					if !same(got, "open") {
						t.Fatalf("got %v, want only the open line", got)
					}
				})
			}
		}
	}
}

// provisioned gives eve an access profile, so the projects she owns count too.
func (l *logPages) provisioned() {
	l.request = l.request.WithContext(auth.WithPrincipal(l.request.Context(), auth.Principal{Subject: "eve", Roles: []string{auth.RoleEngineer}, Provisioned: true, ProjectIDs: []string{l.p1}}))
}

// denial prepares a policy that denies the saved pipeline's logs, and returns
// what attaches it, to eve or to a group she is in.
func (l *logPages) denial(principal string) (attach func()) {
	l.t.Helper()
	createPolicy(l.t, l.iamFixture, `{"name":"hide-saved","statements":[{"sid":"Hide","effect":"deny","actions":["logs:Read"],"resources":["kionga:project/`+l.p1+`/pipeline/`+l.def1+`"]}]}`)
	id := "eve"
	if principal == store.PrincipalGroup {
		id = "readers"
		if _, err := store.SaveGroup(l.repo, store.Group{ID: id, Name: "Readers", Members: []string{"eve"}}, true, "admin"); err != nil {
			l.t.Fatal(err)
		}
	}
	return func() {
		if _, err := store.Attach(l.repo, "hide-saved", principal, id, "admin"); err != nil {
			l.t.Error(err)
		}
	}
}

// What decides a page and cannot be read may be a denial. The page is an error,
// the reader stays where it was, and nothing is lost once the store is back.
func TestLogPageFailsWhenAccessCannotBeRead(t *testing.T) {
	for name, test := range map[string]struct {
		partial int
		what    string
	}{
		"the groups":                      {0, store.GroupKind},
		"the end of the groups":           {1, store.GroupKind},
		"the attachments":                 {0, store.PolicyAttachmentKind},
		"the end of the attachments":      {1, store.PolicyAttachmentKind},
		"the policy":                      {0, store.PolicyKind},
		"the access profile":              {0, "access"},
		"the project a condition is on":   {0, "project"},
		"the runs that entries belong to": {0, "runs"},
		"the owners of the projects":      {0, "owners"},
		"the end of the log":              {0, "log:last"},
		"the owners of the entries":       {0, "log:owners"},
		"the entries":                     {0, "log:query"},
	} {
		for _, principal := range []string{store.PrincipalUser, store.PrincipalGroup} {
			t.Run(name+", "+principal+" policy", func(t *testing.T) {
				l := newLogPages(t)
				l.provisioned()
				l.denial(principal)()
				// Newer records, which a list that ends early still holds.
				time.Sleep(time.Millisecond)
				if _, err := store.SaveGroup(l.repo, store.Group{ID: "others", Name: "Others"}, true, "admin"); err != nil {
					t.Fatal(err)
				}
				l.deny("something-else")
				l.write(l.run1, "", "first")
				filter := &api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 5}
				if got, _, _ := l.page(filter); !same(got, "first") {
					t.Fatalf("before the failure: %v", got)
				}
				start := filter.After
				l.write(l.run1, l.def1, "secret")
				l.write(l.run1, "", "second")

				l.traced.fail(test.partial, test.what)
				entries, next, err := l.server.logPage(l.request, l.traced, *filter)
				if !errors.Is(err, store.ErrUnavailable) || len(entries) != 0 || next != start {
					t.Errorf("page: %+v, position %d after %d, error %v", entries, next, start, err)
				}
				handler := New(l.traced, nil)
				queries := []string{"", "?run_id=" + l.run1}
				if test.what == "access" {
					queries = nil // the sign-in layer reads the profile before the route does
				}
				for _, query := range queries {
					request := newTestRequest(http.MethodGet, "/api/v1/logs"+query, nil)
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request.WithContext(l.request.Context()))
					body := response.Body.String()
					if response.Code != http.StatusServiceUnavailable || response.Header().Get("Cache-Control") != "no-store" || !strings.Contains(body, `"unavailable"`) {
						t.Errorf("logs%s: %d %q %s", query, response.Code, response.Header(), body)
					}
					if strings.Contains(body, "db-7") || strings.Contains(body, "secret") {
						t.Errorf("logs%s tells too much: %s", query, body)
					}
				}

				l.traced.fail(0)
				if got, _, _ := l.page(filter); !same(got, "second") {
					t.Fatalf("after the store came back: %v", got)
				}
			})
		}
	}
}

// A denial that moves from a person to their group, or back, applies all the
// time. It is found at whatever read of a page the move happens.
func TestLogPageFindsADenialThatMoves(t *testing.T) {
	for _, toGroup := range []bool{true, false} {
		for at := 1; ; at++ {
			l := newLogPages(t)
			direct := l.denial(store.PrincipalUser)
			members := func(names ...string) {
				if _, err := store.SaveGroup(l.repo, store.Group{ID: "readers", Name: "Readers", Members: names}, false, "admin"); err != nil {
					t.Error(err)
				}
			}
			if _, err := store.SaveGroup(l.repo, store.Group{ID: "readers", Name: "Readers"}, true, "admin"); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Attach(l.repo, "hide-saved", store.PrincipalGroup, "readers", "admin"); err != nil {
				t.Fatal(err)
			}
			if toGroup {
				direct()
			} else {
				members("eve")
			}
			l.write(l.run1, l.def1, "secret")
			reads, moved := 0, false
			l.traced.before = func(string) {
				if reads++; reads != at {
					return
				}
				moved = true
				if toGroup {
					members("eve")
					if err := store.Detach(l.repo, store.AttachmentID("hide-saved", store.PrincipalUser, "eve"), "admin"); err != nil {
						t.Error(err)
					}
				} else {
					direct()
					members()
				}
			}
			if got, calls, _ := l.page(&api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 5}); len(got) != 0 {
				t.Errorf("to the group=%v, moved at read %d of %s: %v", toGroup, at, calls, got)
			}
			if !moved {
				if at < 4 {
					t.Fatalf("a page took only %d reads", at-1)
				}
				break
			}
		}
	}
}

// A project that eve owns is hers without being assigned. While the owners
// cannot be read, neither a page nor a stream may pass over its lines.
func TestLogsOfAnOwnedProjectAreNotPassedOver(t *testing.T) {
	l := newLogPages(t)
	owned, err := l.repo.CreateProject(api.CreateProjectRequest{Name: "Owned by eve", Template: "none", OwnerSubject: "eve"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{owned.ID, l.p1} {
		if err := l.repo.AppendLogs([]api.LogEntry{{ProjectID: project, PipelineID: "flow", Source: "runner", Severity: "info", Message: "line of " + project}}); err != nil {
			t.Fatal(err)
		}
	}
	principal := auth.Principal{Subject: "eve", Roles: []string{auth.RoleEngineer}, Provisioned: true, ProjectIDs: []string{l.p1}}
	handler := New(l.traced, nil)
	read := func(path string, as auth.Principal) *httptest.ResponseRecorder {
		// A stream that does not refuse would go on for ever.
		ctx, cancel := context.WithTimeout(auth.WithPrincipal(t.Context(), as), 200*time.Millisecond)
		defer cancel()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, newTestRequest(http.MethodGet, path, nil).WithContext(ctx))
		return response
	}
	token := principal
	created, err := l.repo.CreateAPIToken("eve", api.CreateAPITokenRequest{Name: "logs", Services: []string{"pipelines"}, ExpiresInDays: 1})
	if err != nil {
		t.Fatal(err)
	}
	token.Credential, token.TokenID, token.ProjectIDs = "api_token", created.Token.ID, []string{l.p1, owned.ID}
	workspace := principal
	workspace.WorkspaceProjectID = owned.ID
	for name, as := range map[string]auth.Principal{"signed in": principal, "with a token": token, "in a workspace": workspace} {
		paths := []string{"/api/v1/logs", "/api/v1/logs?project_id=" + owned.ID, "/api/v1/logs/stream"}
		for _, path := range paths {
			l.traced.fail(0)
			if response := read(path, as); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "line of "+owned.ID) {
				t.Errorf("%s, %s: %d %s", name, path, response.Code, response.Body)
			}
			l.traced.fail(0, "owners")
			if response := read(path, as); response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "line of") {
				t.Errorf("%s, %s without the owners: %d %s", name, path, response.Code, response.Body)
			}
		}
	}
}

// openStream reads the log stream as eve. next returns what arrives up to and
// with a line that holds marker, or up to the end when marker is empty.
func (l *logPages) openStream(lastEventID string) (next func(marker string) string) {
	l.t.Helper()
	handler := New(l.traced, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "eve", Roles: []string{auth.RoleEngineer}})))
	}))
	l.t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(l.t.Context(), 10*time.Second)
	l.t.Cleanup(cancel)
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/logs/stream", nil)
	request.Header.Set("Last-Event-ID", lastEventID)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { _ = response.Body.Close() })
	lines := bufio.NewScanner(response.Body)
	return func(marker string) string {
		l.t.Helper()
		var text strings.Builder
		for lines.Scan() {
			text.WriteString(lines.Text() + "\n")
			if marker != "" && strings.Contains(lines.Text(), marker) {
				return text.String()
			}
		}
		if marker != "" || ctx.Err() != nil {
			l.t.Fatalf("no %q in %s (%v)", marker, text.String(), ctx.Err())
		}
		return text.String()
	}
}

// An open stream ends with an error and no event id when the policies cannot be
// read. A client that connects again with its last id gets what it missed.
func TestLogStreamEndsWhenPoliciesCannotBeRead(t *testing.T) {
	for _, principal := range []string{store.PrincipalUser, store.PrincipalGroup} {
		for _, kind := range []string{store.GroupKind, store.PolicyAttachmentKind, store.PolicyKind} {
			t.Run(principal+" policy, "+kind+" unreadable", func(t *testing.T) {
				l := newLogPages(t)
				l.denial(principal)()
				l.write(l.run1, "", "first")
				read := l.openStream("")
				text := read("first")
				id, _, _ := strings.Cut(strings.TrimPrefix(text, "id: "), "\n")
				l.traced.fail(0, kind)
				l.write(l.run1, l.def1, "secret")
				l.write(l.run1, "", "second")
				if rest := read(""); !strings.Contains(rest, "event: error") || strings.Contains(rest, "id:") || strings.Contains(rest, "secret") || strings.Contains(rest, "db-7") {
					t.Fatalf("after the failure: %q", rest)
				}
				l.traced.fail(0)
				if text := l.openStream(id)("second"); strings.Contains(text, "secret") || strings.Contains(text, "first") {
					t.Fatalf("connected again: %q", text)
				}
			})
		}
	}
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
					logCalls := 2
					if attached {
						l.deny("hidden-flow")
						logCalls = 3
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

// However many runs there are, they are read in one call.
func TestLogPageDecidesManyRuns(t *testing.T) {
	l := newLogPages(t)
	l.deny("hidden-flow")
	var want []string
	for i := range 60 {
		l.write(l.runOf("hidden-flow"), "", "secret")
		message := fmt.Sprintf("open %d", i)
		l.write(l.runOf("open-flow"), "", message)
		want = append(want, message)
	}
	l.write("run-that-is-gone", "", "secret")
	got, calls, _ := l.page(&api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 200})
	if !slices.Equal(got, want) || calls != "log:last policies log:owners runs log:query" {
		t.Fatalf("%d lines after %s", len(got), calls)
	}
}

// Without a policy the owners are not asked for, and nothing is read when the
// role does not open logs.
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
		{"engineer of the project", auth.Principal{Subject: "eve", Roles: []string{auth.RoleEngineer}, Provisioned: true, ProjectIDs: []string{l.p1}}, []string{l.p1}, 2, []string{"one"}},
		{"every project", auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}, nil, 2, []string{"one"}},
		{"engineer of another project", auth.Principal{Subject: "eve", Roles: []string{auth.RoleEngineer}, Provisioned: true, ProjectIDs: []string{l.p2}}, []string{l.p1}, 1, nil},
		{"no pipelines service", auth.Principal{Subject: "user-2", Roles: []string{auth.RoleUser}, Provisioned: true, ProjectIDs: []string{l.p1}, Services: []string{"projects"}}, []string{l.p1}, 1, nil},
		{"no role", auth.Principal{Subject: "nobody"}, nil, 1, nil},
	} {
		as(test.caller)
		if got, calls, logCalls := l.page(&api.LogFilter{ProjectIDs: test.projects, Limit: 5}); !same(got, test.want...) || logCalls != test.calls {
			t.Errorf("%s: %v after %q", test.name, got, calls)
		}
	}
}

// The request's end reaches every read of the log and of the runs behind it.
func TestLogPageStopsWithItsRequest(t *testing.T) {
	for _, attached := range []bool{false, true} {
		for _, call := range []string{"log:last", "log:owners", "runs", "log:query"} {
			if !attached && (call == "log:owners" || call == "runs") {
				continue
			}
			l := newLogPages(t)
			if attached {
				l.deny("hidden-flow")
			}
			l.write(l.run1, "", "one")
			ctx, cancel := context.WithCancel(l.request.Context())
			l.once(call, cancel)
			l.traced.trace()
			if entries, next, err := l.server.logPage(l.request.WithContext(ctx), l.traced, api.LogFilter{Limit: 5}); !errors.Is(err, context.Canceled) || len(entries) != 0 || next != 0 {
				t.Errorf("policy=%v, ended at %s: %+v, position %d, %v", attached, call, entries, next, err)
			}
			if calls, _ := l.traced.trace(); !strings.HasSuffix(calls, call) {
				t.Errorf("policy=%v, ended at %s, but the page went on: %s", attached, call, calls)
			}
			cancel()
		}
	}
}

// A page that holds everything there is moves the reader to the newest line, also
// past lines it was not asked for, so an idle stream has nothing to search again.
func TestLogPageMovesPastWhatItSearched(t *testing.T) {
	for _, attached := range []bool{false, true} {
		l := newLogPages(t)
		if attached {
			l.deny("hidden-flow")
		}
		l.write(l.run1, "", "one", "two")
		newest, err := l.repo.LastLog(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		filter := &api.LogFilter{ProjectIDs: []string{l.p1}, Query: "one", Limit: 5}
		if got, _, _ := l.page(filter); !same(got, "one") || filter.After != newest {
			t.Errorf("policy=%v: %v up to %d, want %d", attached, got, filter.After, newest)
		}
		if _, err := l.repo.PurgeLogs(time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := l.page(filter); len(got) != 0 || filter.After != newest {
			t.Errorf("policy=%v, after a purge: %v up to %d", attached, got, filter.After)
		}
		// The newest line can also be below a reader's position: PostgreSQL has none
		// after a purge, and the file store counts from the start again.
		filter.After = newest + 5
		if got, _, _ := l.page(filter); len(got) != 0 || filter.After != newest+5 {
			t.Errorf("policy=%v, ahead of the log: %v up to %d, want %d", attached, got, filter.After, newest+5)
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

// overwrite damages a stored record as a failed migration or a manual edit would.
func overwrite(t *testing.T, data store.Documents, kind, id, payload string) {
	t.Helper()
	if _, err := data.UpdateDocument(kind, id, func(json.RawMessage) (any, error) { return json.RawMessage(payload), nil }, "test.damaged", "test"); err != nil {
		t.Fatal(err)
	}
}

// A record that lost what it denies must not open the logs. The caller learns
// nothing about it, and stays where they were.
func TestLogPageFailsForDamagedRecords(t *testing.T) {
	for name, test := range map[string]struct{ principal, kind, payload string }{
		"a group without members":     {store.PrincipalGroup, store.GroupKind, `{}`},
		"a group whose list is null":  {store.PrincipalGroup, store.GroupKind, `{"members":null}`},
		"a policy without statements": {store.PrincipalUser, store.PolicyKind, `{"statements":null}`},
		"a policy of a group":         {store.PrincipalGroup, store.PolicyKind, `{"statements":[]}`},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLogPages(t)
			l.provisioned()
			l.denial(test.principal)()
			l.write(l.run1, "", "first")
			filter := &api.LogFilter{ProjectIDs: []string{l.p1}, Limit: 5}
			if got, _, _ := l.page(filter); !same(got, "first") {
				t.Fatalf("before the damage: %v", got)
			}
			l.write(l.run1, l.def1, "secret")
			records, err := l.repo.ReadDocumentsTogether(test.kind)
			if err != nil || len(records) != 1 {
				t.Fatalf("%v %v", records, err)
			}
			overwrite(t, l.repo, test.kind, records[0].ID, test.payload)

			start := filter.After
			entries, next, err := l.server.logPage(l.request, l.traced, *filter)
			if !errors.Is(err, store.ErrUnavailable) || len(entries) != 0 || next != start {
				t.Errorf("page: %+v, position %d after %d, error %v", entries, next, start, err)
			}
			response := httptest.NewRecorder()
			New(l.traced, nil).ServeHTTP(response, newTestRequest(http.MethodGet, "/api/v1/logs", nil).WithContext(l.request.Context()))
			body := response.Body.String()
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"unavailable"`) {
				t.Errorf("%d %s", response.Code, body)
			}
			if strings.Contains(body, records[0].ID) || strings.Contains(body, "damaged") || strings.Contains(body, "secret") {
				t.Errorf("the answer tells too much: %s", body)
			}
		})
	}
}
