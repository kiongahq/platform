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
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// denyOn attaches a policy that denies one action on one pipeline to a user.
func denyOn(t *testing.T, f *iamFixture, name, action, resource, subject string) {
	t.Helper()
	createPolicy(t, f, `{"name":"`+name+`","statements":[{"sid":"Hide","effect":"deny","actions":["`+action+`"],"resources":["`+resource+`"]}]}`)
	expectStatus(t, f.admin(http.MethodPost, "/api/v1/admin/iam/attachments", `{"policy_id":"`+name+`","principal_type":"user","principal_id":"`+subject+`"}`), http.StatusCreated, "attach deny")
}

// streamed returns what the log stream sends until the marker entry, which the
// caller may read, has arrived.
func streamed(t *testing.T, f *iamFixture, subject, path, marker string) (int, string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: subject, Roles: []string{auth.RoleEngineer}})))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var out strings.Builder
	for lines := bufio.NewScanner(response.Body); lines.Scan(); {
		out.WriteString(lines.Text() + "\n")
		if strings.Contains(lines.Text(), marker) {
			return response.StatusCode, out.String()
		}
	}
	if response.StatusCode == http.StatusOK {
		t.Fatalf("the stream ended before %q: %s", marker, out.String())
	}
	return response.StatusCode, out.String()
}

// What the run page hides stays hidden everywhere else. Each deny is tried on a
// run of a saved pipeline and on one without, which is protected by its name.
func TestLogsAndStepAnswersHideWhatTheRunPageHides(t *testing.T) {
	const secret = "loss of the hidden run"
	for _, action := range []string{"pipeline:Read", "logs:Read"} {
		for _, saved := range []bool{true, false} {
			name := action + " on an unsaved pipeline"
			if saved {
				name = action + " on a saved pipeline"
			}
			t.Run(name, func(t *testing.T) {
				t.Setenv("PREFECT_API_URL", "http://127.0.0.1:1")
				f := newIAMFixture(t)
				f.provision("eve", "engineer", []string{f.p1})
				request := api.SubmitPipelineRequest{ProjectID: f.p1, Name: "hidden-flow"}
				pipeline := "hidden-flow"
				if saved {
					request.DefinitionID, pipeline = f.def1, f.def1
				}
				run, err := f.repo.SubmitPipeline(request, "admin")
				if err != nil {
					t.Fatal(err)
				}
				if saved != (run.DefinitionID != "") {
					t.Fatalf("definition %q", run.DefinitionID)
				}
				line := api.LogEntry{ProjectID: run.ProjectID, PipelineID: run.DefinitionID, RunID: run.ID, Source: "runner", Severity: "info", Message: secret}
				other := api.LogEntry{ProjectID: f.p1, RunID: f.run1, Source: "runner", Severity: "info", Message: "open line"}
				if err := f.repo.AppendLogs([]api.LogEntry{line, other}); err != nil {
					t.Fatal(err)
				}
				eve := func(method, path, body string) *httptest.ResponseRecorder {
					return f.as("eve", []string{auth.RoleEngineer}, method, path, body)
				}
				page, logs := "/api/v1/pipelines/runs/"+run.ID, "/api/v1/logs?run_id="+run.ID
				if before := eve(http.MethodGet, logs, ""); !strings.Contains(before.Body.String(), secret) {
					t.Fatalf("readable before the deny: %d %s", before.Code, before.Body)
				}
				denyOn(t, f, "hide-it", action, "kionga:project/"+f.p1+"/pipeline/"+pipeline, "eve")

				hidden := action == "pipeline:Read"
				want := http.StatusOK
				if hidden {
					want = http.StatusNotFound
				}
				expectStatus(t, eve(http.MethodGet, page, ""), want, "run page")
				one := eve(http.MethodGet, logs, "")
				expectStatus(t, one, want, "logs of the run")
				all := eve(http.MethodGet, "/api/v1/logs", "")
				if strings.Contains(one.Body.String()+all.Body.String(), secret) || !strings.Contains(all.Body.String(), "open line") {
					t.Fatalf("log query: %s\n%s", one.Body, all.Body)
				}
				if _, text := streamed(t, f, "eve", "/api/v1/logs/stream", "open line"); strings.Contains(text, secret) {
					t.Fatalf("log stream: %s", text)
				}
				if hidden {
					if status, _ := streamed(t, f, "eve", "/api/v1/logs/stream?run_id="+run.ID, "never sent"); status != http.StatusNotFound {
						t.Fatalf("stream of the hidden run: %d", status)
					}
				}

				// Changing a run answers with the run: the same rule applies.
				check := func(what string, response *httptest.ResponseRecorder) {
					t.Helper()
					var got map[string]json.RawMessage
					if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					if logs := string(got["logs"]); logs != "null" && logs != "" {
						t.Fatalf("%s answered with logs: %s", what, response.Body)
					}
					if hidden && (string(got["steps"]) != "[]" || got["provenance"] != nil) {
						t.Fatalf("%s answered with the hidden run: %s", what, response.Body)
					}
				}
				for _, change := range []struct {
					path, body string
					status     int
				}{
					{"/steps", `{"step":"first","status":"running","message":"` + secret + `"}`, http.StatusOK},
					{"/retry", "", http.StatusAccepted},
					{"/cancel", "", http.StatusOK},
				} {
					response := eve(http.MethodPost, page+change.path, change.body)
					if hidden {
						expectStatus(t, response, http.StatusNotFound, change.path)
						continue
					}
					expectStatus(t, response, change.status, change.path)
					check(change.path, response)
				}
				// Submitting needs only pipeline:Run. The engine refuses it here.
				body, _ := json.Marshal(request)
				submitted := eve(http.MethodPost, "/api/v1/pipelines/submit", string(body))
				expectStatus(t, submitted, http.StatusAccepted, "submit")
				check("submit", submitted)
				// The runner itself is not limited by a person's policy.
				report := f.as("pipeline-engine", []string{auth.RoleService}, http.MethodPost, page+"/steps", `{"step":"other","status":"running"}`)
				expectStatus(t, report, http.StatusOK, "the runner's report")
			})
		}
	}
}

// tracedStore records the store calls behind one answer, and can fail them.
type tracedStore struct {
	*store.Store
	mu    sync.Mutex
	calls []string
	after []int64 // where each LogOwners call started
	// before, when set, runs ahead of each log call and each list of documents,
	// which it gets as "read:" and the kind.
	before func(call string)
	// failing holds what cannot be read: "runs", "access", "project", "owners" of
	// projects, "log:last", "log:owners", "log:query" or a kind of document. A failed list ends after partial documents, which is all that a
	// caller of ListDocuments can see of it.
	failing map[string]bool
	partial int
	raw     bool // failures are the database's own, without ErrUnavailable
}

var errRunStoreDown = errors.New("connection to db-7.internal lost")

func (c *tracedStore) fail(partial int, what ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.partial, c.failing = partial, map[string]bool{}
	for _, name := range what {
		c.failing[name] = true
	}
}

func (c *tracedStore) failure(what string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failing[what] && c.raw {
		return errStoreDown
	}
	if c.failing[what] {
		return fmt.Errorf("%w: %w", store.ErrUnavailable, errRunStoreDown)
	}
	return nil
}

func (c *tracedStore) note(call string) {
	c.mu.Lock()
	c.calls = append(c.calls, call)
	before := c.before
	c.mu.Unlock()
	if before != nil {
		before(call)
	}
}

// trace returns the calls since the last one, and how many read the log.
func (c *tracedStore) trace() (string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	calls := strings.Join(c.calls, " ")
	c.calls = nil
	return calls, strings.Count(calls, "log:")
}

func (c *tracedStore) reading(kind string) {
	if kind == store.GroupKind {
		c.note("policies") // the first of the reads that load them
	}
	c.mu.Lock()
	before := c.before
	c.mu.Unlock()
	if before != nil {
		before("read:" + kind)
	}
}

func (c *tracedStore) ReadDocuments(kind string) ([]json.RawMessage, error) {
	c.reading(kind)
	if err := c.failure(kind); err != nil {
		return nil, err
	}
	return c.Store.ReadDocuments(kind)
}

func (c *tracedStore) ReadDocumentsTogether(kinds ...string) ([]store.Document, error) {
	if slices.Contains(kinds, store.GroupKind) {
		c.note("policies")
	}
	c.reading("together")
	for _, kind := range kinds {
		if err := c.failure(kind); err != nil {
			return nil, err
		}
	}
	return c.Store.ReadDocumentsTogether(kinds...)
}

func (c *tracedStore) ProjectOwners(ctx context.Context) (map[string]string, error) {
	c.reading("owners")
	owners, err := c.Store.ProjectOwners(ctx)
	if failure := c.failure("owners"); failure != nil {
		return nil, failure
	}
	return owners, err
}

// Projects shows a failure only as a shorter list.
func (c *tracedStore) Projects() []api.Project {
	if c.failure("owners") != nil {
		return nil
	}
	return c.Store.Projects()
}

func (c *tracedStore) ListDocuments(kind string) []json.RawMessage {
	c.reading(kind)
	items := c.Store.ListDocuments(kind)
	if c.failure(kind) != nil {
		return items[:min(c.partial, len(items))]
	}
	return items
}

func (c *tracedStore) GetDocument(kind, id string) (json.RawMessage, error) {
	if err := c.failure(kind); err != nil {
		return nil, err
	}
	return c.Store.GetDocument(kind, id)
}

func (c *tracedStore) AccessFor(subject string) (api.UserAccess, error) {
	c.reading("access")
	if err := c.failure("access"); err != nil {
		return api.UserAccess{}, err
	}
	return c.Store.AccessFor(subject)
}

func (c *tracedStore) Project(id string) (api.Project, error) {
	if err := c.failure("project"); err != nil {
		return api.Project{}, err
	}
	return c.Store.Project(id)
}

func (c *tracedStore) LastLog(ctx context.Context) (int64, error) {
	c.note("log:last")
	if err := c.failure("log:last"); err != nil {
		return 0, err
	}
	return c.Store.LastLog(ctx)
}

func (c *tracedStore) LogOwners(ctx context.Context, filter api.LogFilter) ([]api.LogOwner, error) {
	c.mu.Lock()
	c.after = append(c.after, filter.After)
	c.mu.Unlock()
	c.note("log:owners")
	if err := c.failure("log:owners"); err != nil {
		return nil, err
	}
	return c.Store.LogOwners(ctx, filter)
}

func (c *tracedStore) QueryLogs(filter api.LogFilter) ([]api.LogEntry, error) {
	return c.QueryLogsContext(context.Background(), filter)
}

func (c *tracedStore) QueryLogsContext(ctx context.Context, filter api.LogFilter) ([]api.LogEntry, error) {
	c.note("log:query")
	if err := c.failure("log:query"); err != nil {
		return nil, err
	}
	return c.Store.QueryLogsContext(ctx, filter)
}

func (c *tracedStore) RunsContext(ctx context.Context) ([]api.PipelineRun, error) {
	c.reading("runs")
	if err := c.failure("runs"); err != nil {
		return nil, err
	}
	return c.Store.RunsContext(ctx)
}

func (c *tracedStore) FunctionsContext(ctx context.Context) ([]api.Function, error) {
	c.reading("functions")
	if err := c.failure("functions"); err != nil {
		return nil, err
	}
	return c.Store.FunctionsContext(ctx)
}

func (c *tracedStore) AgentsContext(ctx context.Context) ([]api.Agent, error) {
	c.reading("agents")
	if err := c.failure("agents"); err != nil {
		return nil, err
	}
	return c.Store.AgentsContext(ctx)
}

func (c *tracedStore) PipelineDefinition(id string) (api.PipelineDefinition, error) {
	c.reading("definition")
	if err := c.failure("definition"); err != nil {
		return api.PipelineDefinition{}, err
	}
	return c.Store.PipelineDefinition(id)
}

func (c *tracedStore) Run(id string) (api.PipelineRun, error) {
	c.reading("run")
	if err := c.failure("run"); err != nil {
		return api.PipelineRun{}, err
	}
	return c.Store.Run(id)
}

func (c *tracedStore) Function(name string) (api.Function, error) {
	c.reading("function")
	if err := c.failure("function"); err != nil {
		return api.Function{}, err
	}
	return c.Store.Function(name)
}

func (c *tracedStore) ConnectionsContext(ctx context.Context) ([]api.Connection, error) {
	c.reading("connections")
	if err := c.failure("connections"); err != nil {
		return nil, err
	}
	return c.Store.ConnectionsContext(ctx)
}

func (c *tracedStore) SubmitPipeline(request api.SubmitPipelineRequest, actors ...string) (api.PipelineRun, error) {
	c.reading("submit")
	if err := c.failure("submit"); err != nil {
		return api.PipelineRun{}, err
	}
	return c.Store.SubmitPipeline(request, actors...)
}

func (c *tracedStore) RunsByID(ctx context.Context, ids []string) ([]api.PipelineRun, error) {
	c.note("runs")
	if err := c.failure("runs"); err != nil {
		return nil, err
	}
	return c.Store.RunsByID(ctx, ids)
}

// A search must not tell whether a hidden line matches, by its cursor, its size
// or the readable lines around it.
func TestLogPagesDoNotRevealHiddenLines(t *testing.T) {
	for _, action := range []string{"pipeline:Read", "logs:Read"} {
		for _, saved := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s saved=%v", action, saved), func(t *testing.T) {
				f := newIAMFixture(t)
				counted := &tracedStore{Store: f.repo}
				f.handler = New(counted, nil)
				f.provision("eve", "engineer", []string{f.p1})
				request := api.SubmitPipelineRequest{ProjectID: f.p1, Name: "hidden-flow"}
				pipeline := "hidden-flow"
				if saved {
					request.DefinitionID, pipeline = f.def1, f.def1
				}
				var hidden []api.LogEntry
				run := ""
				for range 5 {
					submitted, err := f.repo.SubmitPipeline(request, "admin")
					if err != nil {
						t.Fatal(err)
					}
					run = submitted.ID
					for range 300 {
						hidden = append(hidden, api.LogEntry{ProjectID: f.p1, PipelineID: submitted.DefinitionID, RunID: run, Source: "runner", Severity: "info", Message: "needle for customer-name"})
					}
				}
				line := func(text string) api.LogEntry {
					return api.LogEntry{ProjectID: f.p1, RunID: f.run1, Source: "runner", Severity: "info", Message: text}
				}
				entries := append([]api.LogEntry{line("needle first")}, hidden...)
				entries = append(entries, line("needle last"))
				if err := f.repo.AppendLogs(entries); err != nil {
					t.Fatal(err)
				}
				denyOn(t, f, "hide-it", action, "kionga:project/"+f.p1+"/pipeline/"+pipeline, "eve")
				work := "" // the store calls behind the last answer
				ask := func(query string) string {
					t.Helper()
					counted.trace()
					response := f.as("eve", []string{auth.RoleEngineer}, http.MethodGet, "/api/v1/logs?"+query, "")
					calls, logCalls := counted.trace()
					if response.Code == http.StatusOK && logCalls != 3 {
						t.Errorf("%s: store calls %q", query, calls)
					}
					work = calls
					return response.Body.String()
				}
				for _, scope := range []string{"run_id=" + run, "pipeline_id=" + pipeline, "project_id=" + f.p1, ""} {
					for _, page := range []string{"", "&limit=1", "&limit=200", "&limit=1000", "&limit=1&order=desc", "&limit=5000"} {
						matching := ask(scope + page + "&q=customer-name")
						matchingWork := work
						if other := ask(scope + page + "&q=absent"); matching != other || matchingWork != work {
							t.Errorf("%s%s: a hidden match shows:\n%.300s\n%.300s\n%s\n%s", scope, page, matching, other, matchingWork, work)
						}
					}
				}
				// Readable lines before and after the hidden ones are all reached.
				type answer struct {
					Items  []api.LogEntry `json:"items"`
					After  int64          `json:"next_after"`
					Before int64          `json:"next_before"`
				}
				read := func(query string) (got answer) {
					t.Helper()
					if err := json.Unmarshal([]byte(ask(query)), &got); err != nil {
						t.Fatal(err)
					}
					return got
				}
				first := read("q=needle&limit=1")
				if len(first.Items) != 1 || first.Items[0].Message != "needle first" || first.After != first.Items[0].Sequence {
					t.Fatalf("first page: %+v", first)
				}
				next := read(fmt.Sprintf("q=needle&limit=1&after=%d", first.After))
				if len(next.Items) != 1 || next.Items[0].Message != "needle last" {
					t.Fatalf("second page: %+v", next)
				}
				if rest := read(fmt.Sprintf("q=needle&limit=1&after=%d", next.After)); len(rest.Items) != 0 || rest.After != 0 {
					t.Fatalf("last page: %+v", rest)
				}
				newest := read("q=needle&limit=1&order=desc")
				if older := read(fmt.Sprintf("q=needle&limit=1&order=desc&before=%d", newest.Before)); len(older.Items) != 1 || older.Items[0].Message != "needle first" {
					t.Fatalf("older page: %+v", older)
				}
				// The stream's event id is the cursor a client reconnects with. The
				// first event holds both readable lines and none of the 1500 between.
				_, text := streamed(t, f, "eve", "/api/v1/logs/stream?q=needle", "needle first")
				if want := fmt.Sprintf("id: %d\n", next.After); !strings.HasPrefix(text, want) {
					t.Fatalf("stream starts with %.80q, want %q", text, want)
				}
			})
		}
	}
}
