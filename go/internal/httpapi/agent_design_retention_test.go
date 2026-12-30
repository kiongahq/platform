package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kiongahq/platform/internal/agentgraph"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// gatedDocs watches the design transactions of one operation.
type gatedDocs struct {
	store.Repository
	// instead replaces the transaction.
	instead func(context.Context) error
	// before runs ahead of the transaction and returns its context.
	before func(context.Context) context.Context
	// entered runs when the transaction is open.
	entered func()
	// decided runs once, between the decision and the write that follows it.
	decided func()
	// kind of the document whose read (retention) or write (publishing) ends
	// the decision.
	afterReading, beforeWriting string
}

func (g *gatedDocs) WithDesign(ctx context.Context, designID string, fn func(store.DesignTx) error) error {
	if g.instead != nil {
		return g.instead(ctx)
	}
	if g.before != nil {
		ctx = g.before(ctx)
	}
	return g.Repository.WithDesign(ctx, designID, func(tx store.DesignTx) error {
		if g.entered != nil {
			g.entered()
		}
		return fn(gatedTx{tx, g})
	})
}

func (g *gatedDocs) decide() {
	if hook := g.decided; hook != nil {
		g.decided = nil
		hook()
	}
}

type gatedTx struct {
	store.DesignTx
	docs *gatedDocs
}

func (t gatedTx) AllDocuments(kind string) ([]json.RawMessage, error) {
	rows, err := t.DesignTx.AllDocuments(kind)
	if kind == t.docs.afterReading {
		t.docs.decide()
	}
	return rows, err
}

func (t gatedTx) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if kind == t.docs.beforeWriting {
		t.docs.decide()
	}
	return t.DesignTx.UpdateDocument(kind, id, fn, action, actor)
}

// noticedWait reports when somebody waits for the context to end. The file
// store does so only while another caller holds the design.
type noticedWait struct {
	context.Context
	waits func()
}

func (n noticedWait) Done() <-chan struct{} {
	n.waits()
	return n.Context.Done()
}

// waitsForLock returns a function that reports whether a transaction waits
// for this design.
func waitsForLock(t *testing.T, repository store.Repository, designID string, noticed *atomic.Bool) func() bool {
	t.Helper()
	if _, ok := repository.(*store.Postgres); !ok {
		return noticed.Load
	}
	db, err := pgx.Connect(t.Context(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		// The key of the lock is a hash of the tenant and the design. PostgreSQL
		// shows the two halves of a 64-bit key as classid and objid.
		var waiting int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND NOT granted AND objsubid=1
			AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
			AND ((classid::bigint << 32) | objid::bigint) = hashtext((SELECT tenant_id FROM platform_resources WHERE kind='agent_design' AND id=$1) || '/agent_design_records/' || $1)::bigint`, designID).Scan(&waiting); err != nil {
			t.Error(err)
		}
		return waiting > 0
	}
}

// Publishing cites the oldest evaluation while retention wants to delete it.
// Whichever starts first, the other must see what it did: a version never
// cites an evaluation that is gone.
//
// The second operation first comes up to its transaction. Then the first one
// opens its own and decides. Only then the second one asks for the design, and
// the first one goes on to write when the second one is seen waiting.
func TestPublishingAndRetentionNeverInterleave(t *testing.T) {
	const patience = 20 * time.Second
	for _, first := range []string{"retention", "publishing"} {
		t.Run(first+" first", func(t *testing.T) {
			forEachTeamStore(t, func(t *testing.T, repository store.Repository) {
				ahead, behind := &gatedDocs{Repository: repository}, &gatedDocs{Repository: repository}
				// Only the file store starts with a demo project.
				project, err := repository.CreateProject(api.CreateProjectRequest{Name: "Retention"}, "admin")
				if err != nil {
					t.Fatal(err)
				}
				post := func(docs store.Repository, path, body string) *httptest.ResponseRecorder {
					response := httptest.NewRecorder()
					request := newTestRequest(http.MethodPost, path, strings.NewReader(strings.ReplaceAll(body, "prj-demo", project.ID)))
					request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "user-1", Roles: []string{auth.RoleUser}, Provisioned: true, Services: []string{"agents"}, ProjectIDs: []string{project.ID}}))
					New(docs, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}).ServeHTTP(response, request)
					return response
				}
				if _, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{Email: "user@example.com", Role: "user", Services: []string{"agents"}, ProjectIDs: []string{project.ID}}, "admin"); err != nil {
					t.Fatal(err)
				}
				created := post(repository, "/api/v1/agent-designs", runnableDesign)
				if created.Code != 201 {
					t.Fatalf("create: %d %s", created.Code, created.Body.String())
				}
				design := decodeInto[agentDesign](t, created)
				graph, _, _ := designRevisionGraph(design, 0)
				graph.Name, graph.Description = design.Name, design.Description
				hash, err := agentgraph.Hash(graph)
				if err != nil {
					t.Fatal(err)
				}
				for index := range 22 {
					item := agentEvaluation{ID: fmt.Sprintf("age-%024d", index), DesignID: design.ID, ProjectID: design.ProjectID, Status: "completed", Passed: true, ContentSHA256: hash,
						Cases: []evaluationCase{{Status: "completed", Passed: true}}, CreatedAt: time.Now().Add(time.Duration(index) * time.Minute)}
					if _, err := repository.UpdateDocument(agentEvaluationKind, item.ID, func(json.RawMessage) (any, error) { return item, nil }, "", "test"); err != nil {
						t.Fatal(err)
					}
				}
				oldest := fmt.Sprintf("age-%024d", 0)

				var published *httptest.ResponseRecorder
				operations := map[string]func(*gatedDocs){
					"publishing": func(docs *gatedDocs) {
						docs.beforeWriting = agentVersionKind
						published = post(docs, "/api/v1/agent-designs/"+design.ID+"/publish", fmt.Sprintf(`{"revision":1,"evaluation_id":%q}`, oldest))
					},
					"retention": func(docs *gatedDocs) {
						docs.afterReading = agentVersionKind
						(&Server{store: docs}).pruneEvaluations(context.Background(), design.ID, "test")
					},
				}
				second := "publishing"
				if first == second {
					second = "retention"
				}

				ready, open, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
				var waits, entered atomic.Bool
				waiting := waitsForLock(t, repository, design.ID, &waits)
				behind.before = func(ctx context.Context) context.Context {
					close(ready)
					select {
					case <-open:
					case <-ctx.Done():
					}
					return noticedWait{ctx, func() { waits.Store(true) }}
				}
				behind.entered = func() { entered.Store(true) }
				go func() { defer close(finished); operations[second](behind) }()
				select {
				case <-ready:
				case <-finished:
					t.Fatalf("%s did not ask for the design", second)
				case <-time.After(patience):
					t.Fatalf("%s did not come up to its transaction", second)
				}

				decided := false
				ahead.decided = func() {
					decided = true
					close(open)
					for deadline := time.Now().Add(patience / 4); !waiting(); time.Sleep(time.Millisecond) {
						if entered.Load() {
							t.Errorf("%s got the design while %s had it", second, first)
							return
						}
						if time.Now().After(deadline) {
							t.Errorf("%s was not seen waiting for the design", second)
							return
						}
					}
				}
				operations[first](ahead)
				if !decided {
					close(open)
					t.Errorf("%s did not decide in a transaction of the design", first)
				}
				select {
				case <-finished:
				case <-time.After(patience):
					t.Fatalf("%s did not finish", second)
				}

				evaluations, versions := storedIDs(t, repository, agentEvaluationKind), storedIDs(t, repository, agentVersionKind)
				kept := evaluations[0] == oldest
				// The second oldest is cited by nothing, so retention deletes it either way.
				if slices.Contains(evaluations, fmt.Sprintf("age-%024d", 1)) {
					t.Error("retention kept an old evaluation that no version cites")
				}
				if len(versions) == 1 && !kept {
					t.Errorf("a version cites %s, which was deleted", oldest)
				}
				if first == "retention" && (kept || len(versions) != 0 || published.Code != 404) {
					t.Errorf("retention came first: evaluation kept=%v, %d versions, publish answered %d %s", kept, len(versions), published.Code, published.Body.String())
				}
				if first == "publishing" && (!kept || len(versions) != 1 || published.Code != 201) {
					t.Errorf("publishing came first: evaluation kept=%v, %d versions, publish answered %d %s", kept, len(versions), published.Code, published.Body.String())
				}
			})
		})
	}
}

// A publish that waits for the store ends with the caller, and in any case
// before the server stops writing the answer.
func TestPublishingDoesNotWaitForEver(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	waiting := make(chan context.Context, 1)
	docs := &gatedDocs{Repository: s.repo, instead: func(ctx context.Context) error {
		waiting <- ctx
		<-ctx.Done()
		return ctx.Err()
	}}
	s.api = New(docs, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
	caller, leave := context.WithCancel(context.Background())
	defer leave()
	request := designRequest("POST", "/api/v1/agent-designs/"+design.ID+"/publish", `{"revision":1}`, auth.RoleUser)
	request = request.WithContext(auth.WithPrincipal(caller, principal(request)))
	response, done := httptest.NewRecorder(), make(chan struct{})
	go func() { defer close(done); s.api.ServeHTTP(response, request) }()
	select {
	case ctx := <-waiting:
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 15*time.Second {
			t.Errorf("the wait for the store has deadline %v (%v)", deadline, ok)
		}
	case <-done:
		t.Fatalf("publishing did not use a transaction that can be stopped: %d %s", response.Code, response.Body.String())
	}
	leave()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publishing still waits after its caller left")
	}
	if response.Code != 503 || !strings.Contains(response.Body.String(), "versions_unavailable") {
		t.Errorf("publish: %d %s", response.Code, response.Body.String())
	}

	for name, test := range map[string]struct {
		err  error
		code string
	}{
		"nothing was saved": {errors.New("password=hunter2"), "versions_unavailable"},
		"not known":         {errors.Join(store.ErrCommitUncertain, errors.New("password=hunter2")), "publish_unconfirmed"},
	} {
		docs.instead = func(context.Context) error { return test.err }
		failed := s.do("POST", "/api/v1/agent-designs/"+design.ID+"/publish", `{"revision":1}`)
		if failed.Code != 503 || !strings.Contains(failed.Body.String(), test.code) || strings.Contains(failed.Body.String(), "hunter2") {
			t.Errorf("%s: %d %s", name, failed.Code, failed.Body.String())
		}
	}
}

// Cleanup after an evaluation starts belongs to the request: it ends with the
// caller and with the time limit. The evaluation itself goes on.
func TestEvaluationCleanupEndsWithItsCaller(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	caller, leave := context.WithCancel(context.Background())
	defer leave()
	asked := false
	s.api = New(&gatedDocs{Repository: s.repo, instead: func(ctx context.Context) error {
		asked = true
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > designStoreTimeout {
			t.Errorf("cleanup has deadline %v (%v)", deadline, ok)
		}
		leave()
		if ctx.Err() == nil {
			t.Error("cleanup goes on after its caller left")
		}
		return ctx.Err()
	}}, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
	request := designRequest("POST", "/api/v1/agent-designs/"+design.ID+"/evaluations", `{"cases":[{"id":"greets","input":"hello","expected":{}}]}`, auth.RoleUser)
	response := httptest.NewRecorder()
	s.api.ServeHTTP(response, request.WithContext(auth.WithPrincipal(caller, principal(request))))
	if !asked || response.Code != 202 {
		t.Fatalf("evaluate: asked=%v, %d %s", asked, response.Code, response.Body.String())
	}
	s.waitEvaluation(decodeInto[agentEvaluation](t, response).ID)
}

// failingWrites refuses to save one kind, with an error that must stay private.
type failingWrites struct {
	store.Repository
	kind string
}

func (f failingWrites) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if kind == f.kind {
		return nil, errors.New("failed to connect to user=kionga host=10.0.0.7")
	}
	return f.Repository.UpdateDocument(kind, id, fn, action, actor)
}

func TestDesignerDoesNotDiscloseStorageErrors(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	path := "/api/v1/agent-designs/" + design.ID
	now, running := time.Now(), "agr-"+strings.Repeat("e", 24)
	s.put(agentEvaluationKind, "age-1", agentEvaluation{ID: "age-1", DesignID: design.ID, ProjectID: design.ProjectID, Status: "running", Cases: []evaluationCase{{fixtureCase: fixtureCase{ID: "greets"}}}, CreatedAt: now})
	s.put(designRunKind, running, designRun{ID: running, DesignID: design.ID, ProjectID: design.ProjectID, Subject: "user-1", Status: "running", CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	for name, test := range map[string]struct{ kind, method, path, body, code string }{
		"start an evaluation":  {agentEvaluationKind, "POST", path + "/evaluations", `{"cases":[{"id":"greets","input":"hello","expected":{}}]}`, "evaluation_failed"},
		"cancel an evaluation": {agentEvaluationKind, "POST", "/api/v1/agent-evaluations/age-1/cancel", "", "cancel_failed"},
		"review a case":        {agentEvaluationKind, "POST", "/api/v1/agent-evaluations/age-1/cases/greets/review", `{"status":"accepted"}`, "save_failed"},
		"save test cases":      {agentFixturesKind, "PUT", path + "/fixtures", `{"revision":0,"cases":[{"id":"greets","input":"hello","expected":{}}]}`, "save_failed"},
		"start a run":          {designRunKind, "POST", path + "/runs", `{"input":"hello"}`, "run_failed"},
		"cancel a run":         {designRunKind, "POST", path + "/runs/" + running + "/cancel", "", "cancel_failed"},
		"create a design":      {agentDesignKind, "POST", "/api/v1/agent-designs", runnableDesign, "save_failed"},
		"save a design":        {agentDesignKind, "PUT", path, strings.Replace(runnableDesign, `"revision":0`, `"revision":1`, 1), "save_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			s.api = New(failingWrites{s.repo, test.kind}, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
			response := s.do(test.method, test.path, test.body)
			if response.Code != 500 || !strings.Contains(response.Body.String(), test.code) || !strings.Contains(response.Body.String(), "Try again.") {
				t.Errorf("%d %s", response.Code, response.Body.String())
			}
			if strings.Contains(response.Body.String(), "10.0.0.7") {
				t.Errorf("the response discloses the storage error: %s", response.Body.String())
			}
		})
	}

	// An evaluation whose runs cannot be saved keeps the reason of each case.
	s.api = New(failingWrites{s.repo, designRunKind}, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
	evaluation := s.evaluate(design.ID, `{"cases":[{"id":"greets","input":"hello","expected":{"calls":["model"]}},{"id":"free","input":"hello","expected":{}}]}`)
	if evaluation.ToolAccuracy == nil || *evaluation.ToolAccuracy != 0 || evaluation.FailureReasons["missing_call"] != 1 || evaluation.Cases[1].ToolAccuracy != nil {
		t.Errorf("a run that did not start has calls: %+v", evaluation)
	}
	result, _ := json.Marshal(evaluation)
	if !strings.Contains(string(result), "run_failed: "+runNotStarted) || strings.Contains(string(result), "10.0.0.7") {
		t.Errorf("evaluation: %s", result)
	}
	if !strings.Contains(string(result), `"p95_latency_ms":null`) {
		t.Errorf("a run that did not start has a latency: %s", result)
	}
}

// A cost of 0 means that nothing was priced, so a small cost must not become 0.
func TestATinyCostIsKept(t *testing.T) {
	const tiny = 0.0000004
	evaluation := agentEvaluation{Cases: []evaluationCase{{Status: "succeeded", Usage: designRunUsage{CostUSD: tiny}}, {Status: "succeeded"}}}
	if evaluation.summarize(); evaluation.CostUSD != tiny {
		t.Errorf("the evaluation: %v", evaluation.CostUSD)
	}
	sum := 0.0
	for _, usd := range []float64{0.1, 0.2, tiny} { // added as the server does, not by the compiler
		sum += usd
	}
	if got := totalCost(sum); sum == 0.3000004 || got != 0.3000004 {
		t.Errorf("a sum of %v: %v", sum, got)
	}

	s := newStudio(t)
	run := designRun{ID: "agr-tiny", ProjectID: "prj-demo", DesignID: s.create(runnableDesign).ID, Status: "succeeded", CreatedAt: time.Now().UTC(), Usage: designRunUsage{CostUSD: tiny}}
	if _, err := store.UpdateDoc(s.repo, designRunKind, run.ID, func(designRun, bool) (designRun, error) { return run, nil }, "", "test"); err != nil {
		t.Fatal(err)
	}
	overview := decodeInto[struct {
		Runs    int     `json:"runs"`
		CostUSD float64 `json:"cost_usd"`
	}](t, s.do("GET", "/api/v1/agent-designs/overview?project_id=prj-demo", ""))
	if overview.Runs != 1 || overview.CostUSD != tiny {
		t.Errorf("the overview: %+v", overview)
	}

	agent, err := s.repo.DeployAgent(api.DeployAgentRequest{ProjectID: "prj-demo", Name: "tiny", Version: "1", Image: "registry.example/agent:1", GraphModule: "agent:build", LLMBackend: "mock"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.repo.RecordTrace(api.RecordTraceRequest{AgentID: agent.ID, SessionID: "s", Status: "succeeded", CostUSD: tiny}); err != nil {
		t.Fatal(err)
	}
	operations := decodeInto[struct {
		Totals opsBucket   `json:"totals"`
		Series []opsBucket `json:"series"`
	}](t, s.do("GET", "/api/v1/agents/"+agent.ID+"/operations?hours=6", ""))
	if operations.Totals.CostUSD != tiny || len(operations.Series) != 24 || operations.Series[23].CostUSD != tiny {
		t.Errorf("the operations: %+v", operations)
	}
}

// An earlier release rounded the figures that it stored. They are measured again,
// and whether the evaluation passed stays as it was decided.
func TestAnEvaluationFromAnEarlierReleaseShowsWhatItsCasesGive(t *testing.T) {
	s := newStudio(t)
	const tiny = 0.0000004
	design, share, rounded := s.create(runnableDesign), 2.0/3, 0.6667
	score := map[string]judgeScore{"tone": {Score: 0.69999}}
	stored := func(id, status string) agentEvaluation {
		return agentEvaluation{ID: id, ProjectID: "prj-demo", DesignID: design.ID, Status: status, Gate: 0.5, PassRate: 0.9, Passed: true, CreatedAt: time.Now().UTC(),
			P95LatencyMS: pointer(3), JudgeScores: map[string]float64{"tone": 0.7}, ToolAccuracy: &rounded, Cases: []evaluationCase{
				{fixtureCase: fixtureCase{ID: "a"}, RunID: "agr-1", Status: "succeeded", Passed: true, DurationMS: 640, Judge: score, ToolAccuracy: &share, Usage: designRunUsage{CostUSD: tiny, InputTokens: 7, OutputTokens: 2}},
				{fixtureCase: fixtureCase{ID: "b"}, Status: "failed", Failures: []string{"run_failed: x"}}}}
	}
	for id, status := range map[string]string{"age-old": "completed", "age-running": "running"} {
		if _, err := store.UpdateDoc(s.repo, agentEvaluationKind, id, func(agentEvaluation, bool) (agentEvaluation, error) { return stored(id, status), nil }, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(where string, got agentEvaluation) {
		t.Helper()
		if got.CostUSD != tiny || got.InputTokens != 7 || got.OutputTokens != 2 || got.CaseCount != 2 || got.Completed != 2 || got.P95LatencyMS == nil || *got.P95LatencyMS != 640 ||
			got.JudgeScores["tone"] != 0.6999 || got.ToolAccuracy == nil || *got.ToolAccuracy != 0.6666 {
			t.Errorf("%s: %+v", where, got)
		}
		if got.PassRate != 0.9 || !got.Passed {
			t.Errorf("%s decided again whether the evaluation passed: %+v", where, got)
		}
	}
	list := decodeInto[struct {
		Items []agentEvaluation `json:"items"`
	}](t, s.do("GET", "/api/v1/agent-designs/"+design.ID+"/evaluations", ""))
	if len(list.Items) != 2 {
		t.Fatalf("%+v", list)
	}
	for _, item := range list.Items {
		check("the list", item)
	}
	check("the evaluation", decodeInto[agentEvaluation](t, s.do("GET", "/api/v1/agent-evaluations/age-old", "")))
	check("a cancelled one", decodeInto[agentEvaluation](t, s.do("POST", "/api/v1/agent-evaluations/age-running/cancel", "")))
	check("a finished one that is cancelled", decodeInto[agentEvaluation](t, s.do("POST", "/api/v1/agent-evaluations/age-old/cancel", "")))
	check("a reviewed one", decodeInto[agentEvaluation](t, s.do("POST", "/api/v1/agent-evaluations/age-old/cases/a/review", `{"status":"accepted"}`)))
}

func TestEvaluationMeasuresOnlyRunsThatStarted(t *testing.T) {
	refused, instant, slow := evaluationCase{Status: "failed"}, evaluationCase{Status: "succeeded", RunID: "agr-1"}, evaluationCase{Status: "succeeded", RunID: "agr-2", DurationMS: 640}
	for name, test := range map[string]struct {
		cases []evaluationCase
		want  *int64
	}{
		"none started":         {[]evaluationCase{refused, {Status: "pending"}}, nil},
		"faster than measured": {[]evaluationCase{refused, instant}, pointer(0)},
		"one of two started":   {[]evaluationCase{refused, slow}, pointer(640)},
	} {
		evaluation := agentEvaluation{Cases: test.cases}
		evaluation.summarize()
		if got := evaluation.P95LatencyMS; (got == nil) != (test.want == nil) || got != nil && *got != *test.want {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
	}
}
