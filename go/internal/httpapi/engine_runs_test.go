package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/integrations"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// stubEngine answers GET /api/flow_runs/{id} like a Prefect server.
type stubEngine struct {
	*httptest.Server
	mu      sync.Mutex
	state   string
	message string
	status  int
	asked   []string
	stateID string // identifies this occurrence of the state
	answers string // the flow run id in the answer, when not the one asked for
	during  func() // runs while the gateway waits for the answer
}

func newStubEngine(t *testing.T, state, message string) *stubEngine {
	t.Helper()
	engine := &stubEngine{state: state, stateID: "state-1", message: message, status: http.StatusOK}
	engine.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		engine.mu.Lock()
		state, stateID, message, status, during := engine.state, engine.stateID, engine.message, engine.status, engine.during
		id := strings.TrimPrefix(r.URL.Path, "/api/flow_runs/")
		engine.asked = append(engine.asked, id)
		if engine.answers != "" {
			id = engine.answers
		}
		engine.mu.Unlock()
		if r.Method != http.MethodGet {
			t.Errorf("the engine watch must only read, got %s %s", r.Method, r.URL.Path)
		}
		if during != nil {
			during()
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "detail": "secret-looking body", "state": map[string]any{"type": state, "id": stateID, "timestamp": "2026-01-01T00:00:00Z", "message": message}})
	}))
	t.Cleanup(engine.Close)
	t.Setenv("PREFECT_API_URL", engine.URL+"/api")
	return engine
}

func (e *stubEngine) set(state string, status int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state, e.status = state, status
}

func (e *stubEngine) questions() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.asked)
}

type watchClock struct{ at time.Time }

func testWatch(repo store.Repository, holder string, clock *watchClock) *engineWatch {
	watch := newEngineWatch(&Server{store: repo}, holder)
	watch.now = func() time.Time { return clock.at }
	return watch
}

// tickFor runs ticks at the real interval for a span of the test's clock.
func (c *watchClock) tickFor(span time.Duration, watches ...*engineWatch) {
	for end := c.at.Add(span); ; c.at = c.at.Add(engineCheckEvery) {
		for _, watch := range watches {
			watch.tick(context.Background())
		}
		if !c.at.Before(end) {
			return
		}
	}
}

func engineRun(t *testing.T, repo store.Repository, flowRunID string, reports ...string) api.PipelineRun {
	t.Helper()
	run, err := repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: "prj-demo"}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if run, err = repo.SetRunEngine(run.ID, flowRunID); err != nil {
		t.Fatal(err)
	}
	for _, report := range reports {
		step, status, _ := strings.Cut(report, "=")
		if run, err = repo.UpdateRunStep(run.ID, api.UpdateRunStepRequest{Step: step, Status: status}, "engine"); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

func stored(t *testing.T, repo store.Repository, id string) api.PipelineRun {
	t.Helper()
	run, err := repo.Run(id)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func stepStatuses(run api.PipelineRun) string {
	var out []string
	for _, step := range run.Steps {
		out = append(out, step.Status)
	}
	return strings.Join(out, " ")
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &out
}

func TestEngineStatesDecideUnfinishedRuns(t *testing.T) {
	all := []string{"validate-data=succeeded", "train-model=succeeded", "evaluate=succeeded", "register-model=succeeded"}
	for _, test := range []struct {
		name, state string
		reports     []string
		status      string
		steps       string
		reason      []string
	}{
		{"scheduled", "SCHEDULED", nil, "queued", "pending pending pending pending", nil},
		{"pending", "PENDING", nil, "queued", "pending pending pending pending", nil},
		{"running", "RUNNING", nil, "queued", "pending pending pending pending", nil},
		{"paused", "PAUSED", nil, "queued", "pending pending pending pending", nil},
		{"cancelling", "CANCELLING", nil, "queued", "pending pending pending pending", nil},
		{"unknown state", "SOMETHING", nil, "queued", "pending pending pending pending", nil},
		{"failed before any report", "FAILED", nil, "failed", "skipped skipped skipped skipped", []string{"reported that this run failed", "KIONGA_TOKEN", "in Prefect"}},
		{"failed between steps", "FAILED", all[:2], "failed", "succeeded succeeded skipped skipped", []string{"reported that this run failed", "in Prefect"}},
		{"crashed during a step", "CRASHED", []string{all[0], "train-model=running"}, "failed", "succeeded failed skipped skipped", []string{"crashed", "in Prefect"}},
		{"cancelled in the engine", "CANCELLED", []string{all[0], "train-model=running"}, "cancelled", "succeeded skipped skipped skipped", []string{"cancelled in the pipeline engine", "in Prefect"}},
		{"completed without results", "COMPLETED", nil, "failed", "skipped skipped skipped skipped", []string{"finished this run", "never reached Kionga", "KIONGA_TOKEN", "in Prefect"}},
		{"completed with some results", "COMPLETED", all[:3], "failed", "succeeded succeeded succeeded skipped", []string{"never reached Kionga"}},
		{"completed with all results", "COMPLETED", all, "succeeded", "succeeded succeeded succeeded succeeded", nil},
		{"failed after all results", "FAILED", all, "succeeded", "succeeded succeeded succeeded succeeded", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			engine := newStubEngine(t, test.state, "engine says no")
			repo := store.New()
			run := engineRun(t, repo, "flow-1", test.reports...)
			before := len(run.Logs)
			clock := &watchClock{time.Now().UTC()}
			clock.tickFor(10*time.Minute, testWatch(repo, "a", clock))
			got := stored(t, repo, run.ID)
			if got.Status != test.status || stepStatuses(got) != test.steps {
				t.Fatalf("run %s with steps %q, want %s with %q", got.Status, stepStatuses(got), test.status, test.steps)
			}
			entries, err := repo.QueryLogs(api.LogFilter{RunID: run.ID, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			if test.reason == nil {
				if test.status == "succeeded" && engine.questions() != 0 {
					t.Fatalf("the engine was asked %d times about a finished run", engine.questions())
				}
				if len(got.Logs) != before || len(entries) != 0 || got.EndReason != "" {
					t.Fatalf("an unchanged run was logged: %+v %+v", got.Logs, entries)
				}
				return
			}
			if got.EndedAt == nil || got.Progress == 100 || engine.questions() == 0 {
				t.Fatalf("ended %v progress %d", got.EndedAt, got.Progress)
			}
			// One line in the run's own log and one in the log the run page reads.
			if len(got.Logs) != before+1 || len(entries) != 1 || entries[0].Message != got.Logs[before].Message || got.EndReason != entries[0].Message || entries[0].ProjectID != "prj-demo" {
				t.Fatalf("the end must be logged once: %+v %+v", got.Logs, entries)
			}
			for _, want := range test.reason {
				if !strings.Contains(entries[0].Message, want) {
					t.Errorf("reason %q does not mention %q", entries[0].Message, want)
				}
			}
			if strings.Contains(entries[0].Message, "KIONGA_TOKEN") && test.state != "COMPLETED" && len(test.reports) > 0 {
				t.Errorf("a runner that reported steps can sign in: %q", entries[0].Message)
			}
		})
	}
}

func TestEngineEndWaitsForTheRunnersLastReports(t *testing.T) {
	for state, grace := range map[string]time.Duration{"FAILED": engineFailedGrace, "COMPLETED": engineCompletedGrace} {
		t.Run(state, func(t *testing.T) {
			newStubEngine(t, state, "")
			repo := store.New()
			run := engineRun(t, repo, "flow-1")
			clock := &watchClock{time.Now().UTC()}
			watch := testWatch(repo, "a", clock)
			watch.tick(context.Background())
			clock.at = clock.at.Add(grace - time.Second)
			watch.tick(context.Background())
			if got := stored(t, repo, run.ID); got.Status != "queued" {
				t.Fatalf("closed as %s before the grace period", got.Status)
			}
			// A report restarts the wait: the runner is still delivering.
			if _, err := repo.UpdateRunStep(run.ID, api.UpdateRunStepRequest{Step: "validate-data", Status: "succeeded"}, "engine"); err != nil {
				t.Fatal(err)
			}
			clock.at = clock.at.Add(2 * time.Second)
			watch.tick(context.Background())
			clock.at = clock.at.Add(grace - time.Second)
			watch.tick(context.Background())
			if got := stored(t, repo, run.ID); got.Status != "running" {
				t.Fatalf("closed as %s while reports were arriving", got.Status)
			}
			clock.at = clock.at.Add(time.Second)
			watch.tick(context.Background())
			if got := stored(t, repo, run.ID); got.Status != "failed" {
				t.Fatalf("still %s after the grace period", got.Status)
			}
		})
	}
	// The runner resends undelivered reports every minute.
	if engineCompletedGrace <= 80*time.Second {
		t.Fatal("a completed run must wait longer than one resend by the runner")
	}
}

func TestEngineRetryRestartsTheWait(t *testing.T) {
	engine := newStubEngine(t, "FAILED", "")
	repo := store.New()
	run := engineRun(t, repo, "flow-1")
	clock := &watchClock{time.Now().UTC()}
	watch := testWatch(repo, "a", clock)
	watch.tick(context.Background())
	engine.set("RUNNING", http.StatusOK)
	clock.tickFor(10*time.Minute, watch)
	engine.set("FAILED", http.StatusOK)
	watch.tick(context.Background())
	if got := stored(t, repo, run.ID); got.Status != "queued" {
		t.Fatalf("a run the engine retried was closed as %s without a new wait", got.Status)
	}
	// The next retry starts and fails between two ticks: only the state's own
	// identity tells the two failures apart.
	clock.at = clock.at.Add(engineFailedGrace - time.Second)
	engine.mu.Lock()
	engine.stateID = "state-2"
	engine.mu.Unlock()
	watch.tick(context.Background())
	clock.at = clock.at.Add(2 * time.Second)
	watch.tick(context.Background())
	if got := stored(t, repo, run.ID); got.Status != "queued" {
		t.Fatalf("a new failure was closed as %s on the wait of the old one", got.Status)
	}
	clock.at = clock.at.Add(engineFailedGrace)
	watch.tick(context.Background())
	if got := stored(t, repo, run.ID); got.Status != "failed" {
		t.Fatalf("still %s after the new failure's own wait", got.Status)
	}
}

// An already finished run is never asked about, and a replica that still holds
// an old copy of it cannot close it.
func TestEngineCloseFromAnOldCopyIsRefused(t *testing.T) {
	last := api.UpdateRunStepRequest{Step: "register-model", Status: "succeeded"}
	for name, finish := range map[string]func(store.Repository, string) error{
		"succeeded": func(repo store.Repository, id string) error {
			_, err := repo.UpdateRunStep(id, last, "engine")
			return err
		},
		"failed": func(repo store.Repository, id string) error {
			failed := last
			failed.Status = "failed"
			_, err := repo.UpdateRunStep(id, failed, "engine")
			return err
		},
		"cancelled": func(repo store.Repository, id string) error {
			_, err := repo.CancelRun(id, "tester", "tester")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			newStubEngine(t, "CRASHED", "")
			repo := &countedCloses{Store: store.New()}
			old := engineRun(t, repo, "flow-1", "validate-data=succeeded", "train-model=succeeded", "evaluate=succeeded")
			if err := finish(repo, old.ID); err != nil {
				t.Fatal(err)
			}
			before, _ := json.Marshal(stored(t, repo, old.ID))
			clock := &watchClock{time.Now().UTC()}
			watch := testWatch(repo, "a", clock)
			for range 2 {
				watch.check(context.Background(), watch.s.prefectClient(), old)
				clock.at = clock.at.Add(time.Hour)
			}
			after, _ := json.Marshal(stored(t, repo, old.ID))
			if repo.closes != 1 {
				t.Fatalf("%d attempts to close the run, want one that is refused", repo.closes)
			}
			if string(before) != string(after) || stored(t, repo, old.ID).Status != name {
				t.Fatalf("a finished run was changed:\n%s\n%s", before, after)
			}
		})
	}
}

func TestEngineAnswerForAnotherRunIsIgnored(t *testing.T) {
	engine := newStubEngine(t, "FAILED", "")
	engine.answers = "flow-other"
	out := captureLog(t)
	repo := store.New()
	run := engineRun(t, repo, "flow-1")
	clock := &watchClock{time.Now().UTC()}
	clock.tickFor(10*time.Minute, testWatch(repo, "a", clock))
	if got := stored(t, repo, run.ID); got.Status != "queued" || engine.questions() == 0 {
		t.Fatalf("another run's state closed this one as %s", got.Status)
	}
	if strings.Count(out.String(), "\n") != 1 || strings.Contains(out.String(), "flow-other") {
		t.Fatalf("want one plain line: %s", out)
	}
}

// The user cancels, or the last report lands, while the engine is answering.
func TestEngineEndNeverOverwritesAFinishedRun(t *testing.T) {
	for name, finish := range map[string]func(store.Repository, string) error{
		"cancelled": func(repo store.Repository, id string) error {
			_, err := repo.CancelRun(id, "tester", "tester")
			return err
		},
		"succeeded": func(repo store.Repository, id string) error {
			_, err := repo.UpdateRunStep(id, api.UpdateRunStepRequest{Step: "register-model", Status: "succeeded"}, "engine")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			engine := newStubEngine(t, "FAILED", "")
			repo := store.New()
			run := engineRun(t, repo, "flow-1", "validate-data=succeeded", "train-model=succeeded", "evaluate=succeeded")
			clock := &watchClock{time.Now().UTC()}
			watch := testWatch(repo, "a", clock)
			watch.tick(context.Background())
			clock.at = clock.at.Add(engineFailedGrace)
			var once sync.Once
			engine.mu.Lock()
			engine.during = func() {
				once.Do(func() {
					if err := finish(repo, run.ID); err != nil {
						t.Error(err)
					}
				})
			}
			engine.mu.Unlock()
			watch.tick(context.Background())
			clock.tickFor(10*time.Minute, watch)
			got := stored(t, repo, run.ID)
			if got.Status != name {
				t.Fatalf("a %s run became %s", name, got.Status)
			}
			if entries, _ := repo.QueryLogs(api.LogFilter{RunID: run.ID, Limit: 10}); len(entries) != 0 {
				t.Fatalf("the watch logged an end it did not write: %+v", entries)
			}
		})
	}
}

func TestEngineTroubleLeavesRunsAloneAndLogsOnce(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusUnauthorized, http.StatusInternalServerError, http.StatusBadGateway, 0} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			engine := newStubEngine(t, "FAILED", "")
			engine.set("FAILED", status)
			if status == 0 {
				engine.set("FAILED", http.StatusOK)
				engine.Close() // connection refused
			}
			out := captureLog(t)
			repo := store.New()
			first, second := engineRun(t, repo, "flow-1"), engineRun(t, repo, "flow-2")
			clock := &watchClock{time.Now().UTC()}
			watch := testWatch(repo, "a", clock)
			clock.tickFor(engineRemindEvery-engineCheckEvery, watch)
			for _, run := range []api.PipelineRun{first, second} {
				if got := stored(t, repo, run.ID); got.Status != "queued" || !got.UpdatedAt.Equal(run.UpdatedAt) {
					t.Fatalf("an unanswered question changed run %s to %s", run.ID, got.Status)
				}
			}
			want := 1
			if status == http.StatusNotFound {
				want = 2 // once for each run the engine does not know
			}
			if lines := strings.Count(out.String(), "\n"); lines != want {
				t.Fatalf("%d log lines, want %d:\n%s", lines, want, out)
			}
			if strings.Contains(out.String(), "secret-looking body") {
				t.Fatalf("the engine's answer was logged: %s", out)
			}
			if status == 0 {
				return
			}
			// Once the engine answers, the run is closed as usual.
			engine.set("FAILED", http.StatusOK)
			clock.tickFor(2*time.Minute, watch)
			if got := stored(t, repo, first.ID); got.Status != "failed" {
				t.Fatalf("run still %s after the engine recovered", got.Status)
			}
		})
	}
}

func TestEngineTimeoutIsBoundedAndEndsOnShutdown(t *testing.T) {
	if engineLeaseTTL <= engineTickBudget+engineRequestTimeout || engineTickBudget < engineRequestTimeout {
		t.Fatal("the lease must outlive a tick")
	}
	engine := newStubEngine(t, "FAILED", "")
	asked, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	engine.mu.Lock()
	engine.during = func() {
		select {
		case asked <- struct{}{}:
		default:
		}
		<-release
	}
	engine.mu.Unlock()
	repo := store.New()
	run := engineRun(t, repo, "flow-1")
	clock := &watchClock{time.Now().UTC()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); testWatch(repo, "a", clock).run(ctx, time.Millisecond) }()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("the engine was never asked")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the watch kept waiting for the engine after shutdown")
	}
	// One hanging question ends long before the tick's own deadline.
	out := captureLog(t)
	watch := testWatch(repo, "a", clock)
	watch.request = 20 * time.Millisecond
	started := time.Now()
	watch.tick(context.Background())
	if took := time.Since(started); took > engineTickBudget/2 || !strings.Contains(out.String(), "no answer in time") {
		t.Fatalf("one question took %s: %s", took, out)
	}
	if got := stored(t, repo, run.ID); got.Status != "queued" {
		t.Fatalf("a hanging engine changed the run to %s", got.Status)
	}
}

// slowStore hangs in one call until that call's context ends, like a database
// that stopped answering.
type slowStore struct {
	*store.Store
	hang  string
	hangs chan string
}

func (s *slowStore) wait(ctx context.Context, call string) error {
	if s.hang != call {
		return nil
	}
	select {
	case s.hangs <- call:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

func (s *slowStore) UnfinishedEngineRuns(ctx context.Context) ([]api.PipelineRun, error) {
	if err := s.wait(ctx, "list"); err != nil {
		return nil, err
	}
	return s.Store.UnfinishedEngineRuns(ctx)
}

func (s *slowStore) ConnectionsContext(ctx context.Context) ([]api.Connection, error) {
	if err := s.wait(ctx, "connections"); err != nil {
		return nil, err
	}
	return s.Store.ConnectionsContext(ctx)
}

func (s *slowStore) UpdateDocumentContext(ctx context.Context, kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if err := s.wait(ctx, "lease"); err != nil {
		return nil, err
	}
	return s.Store.UpdateDocumentContext(ctx, kind, id, fn, action, actor)
}

func (s *slowStore) CloseEngineRun(ctx context.Context, id string, end store.EngineClose, actor string) (api.PipelineRun, bool, error) {
	if err := s.wait(ctx, "close"); err != nil {
		return api.PipelineRun{}, false, err
	}
	return s.Store.CloseEngineRun(ctx, id, end, actor)
}

func (s *slowStore) AppendLogsContext(ctx context.Context, entries []api.LogEntry) error {
	if err := s.wait(ctx, "log"); err != nil {
		return err
	}
	return s.Store.AppendLogsContext(ctx, entries)
}

// countedCloses counts the attempts to close a run.
type countedCloses struct {
	*store.Store
	closes int
}

func (c *countedCloses) CloseEngineRun(ctx context.Context, id string, end store.EngineClose, actor string) (api.PipelineRun, bool, error) {
	c.closes++
	return c.Store.CloseEngineRun(ctx, id, end, actor)
}

func TestEngineTickEndsWhenTheStoreHangs(t *testing.T) {
	for _, call := range []string{"list", "connections", "lease", "close", "log"} {
		t.Run(call, func(t *testing.T) {
			newStubEngine(t, "FAILED", "")
			out := captureLog(t)
			repo := &slowStore{Store: store.New(), hang: call, hangs: make(chan string, 1)}
			run := engineRun(t, repo.Store, "flow-1")
			clock := &watchClock{time.Now().UTC()}
			prepared := func() *engineWatch {
				watch := testWatch(repo, "a", clock)
				watch.ended[run.ID] = engineEnd{state: integrations.FlowRunState{Type: "FAILED", ID: "state-1", Timestamp: "2026-01-01T00:00:00Z"}, updatedAt: run.UpdatedAt, since: clock.at.Add(-time.Hour)}
				return watch
			}
			// started runs once the tick waits in the call under test.
			ends := func(tick, started func(), why string) {
				t.Helper()
				done := make(chan struct{})
				go func() { defer close(done); tick() }()
				select {
				case <-repo.hangs:
				case <-time.After(10 * time.Second):
					t.Fatalf("the tick never reached the %s call", call)
				}
				started()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Fatalf("the tick outlived %s", why)
				}
			}
			if call != "log" { // a closed run is not looked at twice
				stopped, stop := context.WithCancel(context.Background())
				ends(func() { prepared().tick(stopped) }, stop, "the shutdown")
				if text := out.String(); call != "close" && text != "" {
					t.Fatalf("a shutdown is not a problem to log: %s", text)
				}
			}
			watch := prepared()
			watch.budget = time.Second
			ends(func() { watch.tick(context.Background()) }, func() {}, "its deadline")
			want := "queued"
			if call == "log" {
				want = "failed"
			}
			if got := stored(t, repo, run.ID); got.Status != want || out.Len() == 0 {
				t.Fatalf("run is %s, want %s, log %q", got.Status, want, out)
			}
		})
	}
}

func TestTwoReplicasCloseARunOnce(t *testing.T) {
	engine := newStubEngine(t, "FAILED", "")
	repo := store.New()
	run := engineRun(t, repo, "flow-1")
	clock := &watchClock{time.Now().UTC()}
	a, b := testWatch(repo, "a", clock), testWatch(repo, "b", clock)
	a.tick(context.Background())
	b.tick(context.Background())
	if engine.questions() != 1 {
		t.Fatalf("the engine was asked %d times, want only the lease holder's question", engine.questions())
	}
	// Without the lease's help: both replicas decided on the same run.
	for _, watch := range []*engineWatch{a, b} {
		watch.ended[run.ID] = engineEnd{state: integrations.FlowRunState{Type: "FAILED", ID: "state-1", Timestamp: "2026-01-01T00:00:00Z"}, updatedAt: run.UpdatedAt, since: clock.at.Add(-time.Hour)}
	}
	var wg sync.WaitGroup
	for _, watch := range []*engineWatch{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			watch.check(context.Background(), watch.s.prefectClient(), run)
		}()
	}
	wg.Wait()
	ended := 0
	for _, event := range repo.Audit() {
		if event.ResourceID == run.ID && event.Action == "pipeline.engine_closed" {
			ended++
		}
	}
	entries, _ := repo.QueryLogs(api.LogFilter{RunID: run.ID, Limit: 10})
	if got := stored(t, repo, run.ID); got.Status != "failed" || ended != 1 || len(entries) != 1 || len(got.Logs) != len(run.Logs)+1 {
		t.Fatalf("status %s, %d audit events, %d log entries, %d run log lines", got.Status, ended, len(entries), len(got.Logs))
	}
	// The other replica takes over when the holder is gone.
	next := engineRun(t, repo, "flow-2")
	clock.at = clock.at.Add(engineLeaseTTL + time.Second)
	clock.tickFor(time.Minute, b)
	if got := stored(t, repo, next.ID); got.Status != "failed" {
		t.Fatalf("no replica took over: run is %s", got.Status)
	}
}

func TestEngineTickIsBoundedAndReachesEveryRun(t *testing.T) {
	engine := newStubEngine(t, "RUNNING", "")
	repo := store.New()
	total := engineRunsPerTick + 10
	for i := range total {
		engineRun(t, repo, fmt.Sprintf("flow-%d", i))
	}
	clock := &watchClock{time.Now().UTC()}
	watch := testWatch(repo, "a", clock)
	watch.tick(context.Background())
	if engine.questions() != engineRunsPerTick {
		t.Fatalf("asked about %d runs in one tick", engine.questions())
	}
	watch.tick(context.Background())
	seen := map[string]bool{}
	for _, id := range engine.asked {
		seen[id] = true
	}
	if len(seen) != total {
		t.Fatalf("two ticks reached %d of %d runs", len(seen), total)
	}
}

// The engine's text comes from the flow's own code. None of it may reach the run,
// the logs, the audit trail or the gateway's log, whatever it looks like.
func TestEngineTextIsNeverStored(t *testing.T) {
	message := "Authorization: Basic YWxhZGRpbjpvcGVuc2VzYW1l from db-7.corp.internal for Jane Customer"
	parts := []string{"YWxhZGRpbjpvcGVuc2VzYW1l", "db-7.corp.internal", "Jane Customer", "Authorization"}
	for _, state := range []string{"FAILED", "CRASHED", "CANCELLED", "COMPLETED"} {
		t.Run(state, func(t *testing.T) {
			newStubEngine(t, state, message)
			out := captureLog(t)
			repo := store.New()
			run := engineRun(t, repo, "flow-1", "validate-data=running")
			clock := &watchClock{time.Now().UTC()}
			clock.tickFor(5*time.Minute, testWatch(repo, "a", clock))
			got := stored(t, repo, run.ID)
			entries, err := repo.QueryLogs(api.LogFilter{RunID: run.ID, Limit: 10})
			if err != nil || got.EndedAt == nil || len(entries) != 1 {
				t.Fatalf("run %s with %d entries, %v", got.Status, len(entries), err)
			}
			raw, _ := json.Marshal([]any{got, entries, repo.Audit()})
			for _, part := range parts {
				if strings.Contains(string(raw), part) || strings.Contains(out.String(), part) {
					t.Fatalf("the engine's text %q was kept: %s\n%s", part, raw, out)
				}
			}
		})
	}
	// An unreadable answer is not quoted in the gateway's log either.
	t.Run("not HTTP", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				// Answer only what was asked. Text that arrives before the request
				// is written to the log by net/http itself, out of our hands.
				_, _ = http.ReadRequest(bufio.NewReader(conn))
				_, _ = conn.Write([]byte(parts[0] + "\r\n\r\n"))
				_ = conn.Close()
			}
		}()
		t.Setenv("PREFECT_API_URL", "http://"+listener.Addr().String()+"/api")
		out := captureLog(t)
		repo := store.New()
		engineRun(t, repo, "flow-1")
		testWatch(repo, "a", &watchClock{time.Now().UTC()}).tick(context.Background())
		for _, part := range parts {
			if out.Len() == 0 || strings.Contains(out.String(), part) {
				t.Fatalf("log: %q", out)
			}
		}
	})
}

// Kubernetes, function and local runs have no engine run to ask about.
func TestEngineWatchIgnoresOtherRuns(t *testing.T) {
	engine := newStubEngine(t, "FAILED", "")
	repo := store.New()
	run, err := repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: "prj-demo"}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	clock := &watchClock{time.Now().UTC()}
	clock.tickFor(5*time.Minute, testWatch(repo, "a", clock))
	if got := stored(t, repo, run.ID); got.Status != "queued" || engine.questions() != 0 {
		t.Fatalf("run without an engine id: %s after %d questions", got.Status, engine.questions())
	}
	if _, err := repo.GetDocument("scheduler_lease", engineLeaseID); err != store.ErrNotFound {
		t.Fatalf("an idle watch must not write a lease: %v", err)
	}
}

// The engine's answer to a submission or a cancellation is not logged either.
func TestEngineAnswersToSubmitAndCancelAreNotLogged(t *testing.T) {
	const secret = "password=hunter2hunter2 for db-7.corp.internal"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(secret))
	}))
	defer server.Close()
	t.Setenv("PREFECT_API_URL", server.URL+"/api")
	repo := store.New()
	run := engineRun(t, repo, "flow-1")
	handler, out := New(repo, nil), captureLog(t)
	root := auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}
	for _, request := range []struct {
		path, body, line string
		status           int
	}{
		{"/api/v1/pipelines/submit", `{"project_id":"prj-demo","name":"training-pipeline"}`, "submitting training-pipeline to the engine failed: it answered 500", http.StatusAccepted},
		{"/api/v1/pipelines/runs/" + run.ID + "/cancel", "", "prefect cancel failed for run " + run.ID + " (flow-1): it answered 500", http.StatusOK},
	} {
		out.Reset()
		response := as(root, http.MethodPost, request.path, request.body, handler)
		expectStatus(t, response, request.status, request.path)
		if !strings.Contains(out.String(), request.line) || strings.Contains(out.String()+response.Body.String(), "hunter2") || strings.Contains(out.String(), "corp.internal") {
			t.Fatalf("%s: log %q, answer %s", request.path, out, response.Body)
		}
	}
}
