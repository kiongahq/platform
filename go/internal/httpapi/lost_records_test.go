package httpapi

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	kubetesting "k8s.io/client-go/testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/k8sexec"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// lostRecords is a person whose runs may start, unless a record is lost.
type lostRecords struct {
	*iamFixture
	flow, functions api.PipelineDefinition
	failed          api.PipelineRun
	person          auth.Principal
}

func newLostRecords(t *testing.T) lostRecords {
	t.Helper()
	engine := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(engine.Close)
	t.Setenv("PREFECT_API_URL", engine.URL)
	t.Setenv("OPENFAAS_URL", engine.URL)
	f := lostRecords{iamFixture: newIAMFixture(t)}
	services := []string{"projects", "pipelines", "functions"}
	if _, err := f.repo.UpsertUserAccess("eve", api.UpsertUserAccessRequest{
		Email: "eve@example.com", Role: "user", Services: services, ProjectIDs: []string{f.p1},
		Compute: api.ComputeGrant{VCPUs: 4, MemoryGB: 8, MaxVMs: 4, MaxRuns: 1000},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	define := func(name, mode string, job api.PipelineJob) api.PipelineDefinition {
		definition, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: name, Version: "1", ExecutionMode: mode, Jobs: []api.PipelineJob{job},
			Overridable: &api.Overridable{Nodes: true}}, "eve")
		if err != nil {
			t.Fatal(err)
		}
		return definition
	}
	f.flow = define("nightly", "prefect", api.PipelineJob{Name: "a", Kind: "container", Image: "busybox"})
	f.functions = define("scoring", "functions", api.PipelineJob{Name: "a", Kind: "function", Function: "not-deployed"})
	run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.flow.ID}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	if f.failed, err = f.repo.UpdateRunStep(run.ID, api.UpdateRunStepRequest{Step: "a", Status: "failed"}, "system"); err != nil {
		t.Fatal(err)
	}
	f.person = auth.Principal{Subject: "eve", Roles: []string{auth.RoleUser}, Services: services, ProjectIDs: []string{f.p1}, Provisioned: true}
	return f
}

// each fails one kind of read from its nth time on, until try reads it less often.
func (f lostRecords) each(raw bool, lost string, try func(nth int, reached func() bool, traced *tracedStore)) {
	for nth, more := 1, true; more; nth++ {
		traced, count := &tracedStore{Store: f.repo, raw: raw}, 0
		traced.before = func(call string) {
			if call == "read:"+lost {
				if count++; count == nth {
					traced.fail(0, lost)
				}
			}
		}
		try(nth, func() bool { return count >= nth }, traced)
		more = count >= nth
	}
}

// Every record that a new run depends on can be lost, up to the moment when the
// run is recorded. Nothing starts then, the answer asks to try again, and what
// the database said stays in the log. An API key goes the same way.
func TestSubmissionAsksToTryAgainForEveryLostRecord(t *testing.T) {
	f := newLostRecords(t)
	key := f.person
	key.Credential = "api_token"
	for name, test := range map[string]struct {
		request api.SubmitPipelineRequest
		done    int
		reads   []string
	}{
		"training":  {api.SubmitPipelineRequest{ProjectID: f.p1, Name: "next"}, http.StatusAccepted, []string{"connections"}},
		"flow":      {api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.flow.ID}, http.StatusAccepted, []string{"connections", "definition"}},
		"rerun":     {api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.flow.ID, Overrides: &api.RunOverrides{RerunFromRunID: f.failed.ID}}, http.StatusAccepted, []string{"run"}},
		"functions": {api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.functions.ID}, http.StatusUnprocessableEntity, []string{"function", "connections"}},
	} {
		body, _ := json.Marshal(test.request)
		for _, person := range []auth.Principal{f.person, key} {
			for _, raw := range []bool{false, true} {
				for _, lost := range append([]string{"access", "submit"}, test.reads...) {
					if raw && lost != "access" {
						continue // only this one is read by code that cannot rely on the mark
					}
					if lost == "submit" && test.done != http.StatusAccepted {
						continue
					}
					f.each(raw, lost, func(nth int, reached func() bool, traced *tracedStore) {
						before := len(f.repo.Runs())
						r := httptest.NewRequest(http.MethodPost, "/api/v1/pipelines/submit", strings.NewReader(string(body)))
						r.Header.Set("Content-Type", "application/json")
						response := httptest.NewRecorder()
						(&Server{store: traced}).submitPipeline(response, r.WithContext(auth.WithPrincipal(r.Context(), person)))
						text, started := response.Body.String(), len(f.repo.Runs()) > before
						if strings.Contains(text, "db-7") {
							t.Errorf("%s %s, read %d of %s: shows the database: %s", name, person.Credential, nth, lost, text)
						}
						switch {
						case !reached():
							if response.Code != test.done || nth == 1 {
								t.Errorf("%s %s, %s read %d times: %d %s", name, person.Credential, lost, nth-1, response.Code, text)
							}
						case started:
							if response.Code != http.StatusAccepted {
								t.Errorf("%s %s, read %d of %s failed after the start: %d %s", name, person.Credential, nth, lost, response.Code, text)
							}
							if slices.Contains([]string{"connections", "definition", "run"}, lost) && !strings.Contains(text, "Retry the run.") {
								t.Errorf("%s: the run does not say why nothing started without %s: %s", name, lost, text)
							}
						case response.Code != http.StatusServiceUnavailable || !strings.Contains(text, "Try again"):
							t.Errorf("%s %s, read %d of %s failed: %d %s", name, person.Credential, nth, lost, response.Code, text)
						}
					})
				}
			}
		}
	}
}

func TestRunRoutesAskToTryAgainForALostRecord(t *testing.T) {
	f := newLostRecords(t)
	old, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.functions.ID}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ lost, run string }{{"run", f.failed.ID}, {"definition", old.ID}} {
		traced := &tracedStore{Store: f.repo}
		traced.fail(0, test.lost)
		r := httptest.NewRequest(http.MethodPost, "/api/v1/pipelines/runs/"+test.run+"/retry", nil)
		r.SetPathValue("id", test.run)
		response := httptest.NewRecorder()
		(&Server{store: traced}).retryRun(response, r.WithContext(auth.WithPrincipal(r.Context(), f.person)))
		if text := response.Body.String(); response.Code != http.StatusServiceUnavailable || strings.Contains(text, "db-7") {
			t.Errorf("retry without the %s: %d %s", test.lost, response.Code, text)
		}
	}
	response := httptest.NewRecorder()
	if writeMutation(response, "", errors.Join(store.ErrUnavailable, errStoreDown), 200); response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "db-7") {
		t.Errorf("a change without storage: %d %s", response.Code, response.Body)
	}
}

// An address in the environment is not the engine that somebody connected, so
// nothing is sent there when the connection cannot be read.
func TestFunctionEngineThatCannotBeReadIsNotAMissingOne(t *testing.T) {
	f := newLostRecords(t)
	calls := 0
	engine := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer engine.Close()
	t.Setenv("OPENFAAS_URL", engine.URL)
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: f.p1, Name: "score", Image: "registry.example/score:1"}, "eve", "eve"); err != nil {
		t.Fatal(err)
	}
	traced := &tracedStore{Store: f.repo}
	traced.fail(0, "connections")
	server := &Server{store: traced}
	for name, route := range map[string]struct {
		handler http.HandlerFunc
		body    string
	}{
		"list":         {server.functions, ""},
		"deploy":       {server.deployFunction, `{"project_id":"` + f.p1 + `","name":"score","image":"registry.example/score:2"}`},
		"invoke":       {server.invokeFunction, "{}"},
		"invoke later": {server.invokeFunctionAsync, "{}"},
		"delete":       {server.deleteFunction, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(route.body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("name", "score")
		response := httptest.NewRecorder()
		route.handler(response, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}})))
		if text := response.Body.String(); response.Code != http.StatusServiceUnavailable || !strings.Contains(text, "Try again") || strings.Contains(text, "db-7") {
			t.Errorf("%s: %d %s", name, response.Code, text)
		}
	}
	for name, start := range map[string]func(api.PipelineRun){
		"before the start": func(run api.PipelineRun) { server.dispatchPipeline(t.Context(), run) },
		"after the start":  func(run api.PipelineRun) { server.executeFunctionPipeline(t.Context(), run, f.functions) },
	} {
		run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.functions.ID}, "eve")
		if err != nil {
			t.Fatal(err)
		}
		start(run)
		if run, err = f.repo.Run(run.ID); err != nil || run.Status != "failed" || !strings.HasSuffix(run.Steps[0].Message, "Retry the run.") {
			t.Errorf("%s: %+v %v", name, run, err)
		}
	}
	if calls != 0 {
		t.Errorf("%d calls went to the address in the environment", calls)
	}
}

// A rerun leaves out what succeeded before. When nobody can tell what that was,
// doing it again could repeat its effects, so no engine gets any work.
func TestRerunStartsNothingWithoutThePreviousRun(t *testing.T) {
	f := newLostRecords(t)
	var asked atomic.Int64
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		http.Error(w, "no", http.StatusNotFound)
	}))
	defer engine.Close()
	t.Setenv("PREFECT_API_URL", engine.URL)
	t.Setenv("OPENFAAS_URL", engine.URL)
	function, err := f.repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: f.p1, Name: "not-deployed", Image: "registry.example/score:1"}, "eve", "eve")
	if err != nil {
		t.Fatal(err)
	}
	cluster := kubefake.NewSimpleClientset()
	cluster.PrependReactor("create", "jobs", func(action kubetesting.Action) (bool, runtime.Object, error) {
		asked.Add(1)
		return true, &batchv1.Job{}, errors.New("no")
	})
	k8sOnce = sync.Once{}
	k8sOnce.Do(func() {
		k8sExecutor, k8sErr = &k8sexec.Executor{Client: cluster, Tenant: "default", Namespace: func(string) string { return "runs" }}, nil
	})
	t.Cleanup(func() { k8sOnce, k8sExecutor, k8sErr = sync.Once{}, nil, nil })

	for name, test := range map[string]struct {
		flow     api.PipelineDefinition
		executor string
	}{"prefect": {f.flow, "prefect"}, "kubernetes": {f.flow, "kubernetes"}, "functions": {f.functions, "prefect"}} {
		t.Setenv("KIONGA_EXECUTOR", test.executor)
		previous, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: test.flow.ID}, "eve")
		if err != nil {
			t.Fatal(err)
		}
		for step, status := range map[string]string{"a": "succeeded", "load-definition": "failed"} {
			if _, err = f.repo.UpdateRunStep(previous.ID, api.UpdateRunStepRequest{Step: step, Status: status}, "system"); err != nil {
				t.Fatal(err)
			}
		}
		if name == "functions" { // as the gateway does when a function has answered
			(&Server{store: f.repo}).keepOutput(previous, "a", "done", function.UpdatedAt)
		}
		// rerun returns the run as it ends, and how often its engine was asked for work.
		rerun := func(repo store.Repository, from string) (api.PipelineRun, int64) {
			run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: test.flow.ID, Overrides: &api.RunOverrides{RerunFromRunID: previous.ID}}, "eve")
			if err != nil {
				t.Fatal(err)
			}
			run.Provenance.Overrides.RerunFromRunID = from
			asked.Store(0)
			(&Server{store: repo}).dispatchPipeline(t.Context(), run)
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				if run, err = f.repo.Run(run.ID); err != nil || run.Status == "failed" || run.Status == "succeeded" {
					break
				}
			}
			return run, asked.Load()
		}
		traced := &tracedStore{Store: f.repo}
		traced.fail(0, "run")
		for from, want := range map[string]string{previous.ID: "Retry the run.", "run-gone": "no longer exists"} {
			repo := store.Repository(f.repo)
			if from == previous.ID {
				repo = traced
			}
			run, calls := rerun(repo, from)
			text, _ := json.Marshal(run)
			if run.Status != "failed" || calls != 0 || !strings.Contains(string(text), want) || strings.Contains(string(text), "db-7") {
				t.Errorf("%s from %s: %d calls, %s", name, from, calls, text)
			}
		}
		run, calls := rerun(f.repo, previous.ID)
		if name == "prefect" {
			if calls == 0 {
				t.Error("prefect: a rerun was not submitted")
			}
		} else if calls != 0 || run.Steps[0].Status != "skipped" || run.Steps[0].Message != "Reused the output of run "+previous.ID {
			t.Errorf("%s: a step that succeeded: %d calls, %+v", name, calls, run.Steps)
		}
	}
}

// What a damaged record says about itself is for the log, like a lost one.
func TestDamagedRevisionStaysOutOfTheRun(t *testing.T) {
	f := newLostRecords(t)
	run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.flow.ID}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.repo.UpsertPipelineDefinition(f.flow.ID, api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "nightly", Version: "2", Jobs: []api.PipelineJob{{Name: "b", Kind: "container", Image: "busybox"}}}, "eve"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.repo.UpdateDocument(store.PipelineRevisionKind, f.flow.ID+"@1", func(current json.RawMessage) (any, error) {
		if current == nil {
			t.Fatal("there is no first revision")
		}
		return map[string]any{"revision": "one"}, nil
	}, "", "system"); err != nil {
		t.Fatal(err)
	}
	(&Server{store: f.repo}).dispatchPipeline(t.Context(), run)
	run, err = f.repo.Run(run.ID)
	text, _ := json.Marshal(run)
	if err != nil || run.Status != "failed" || !strings.Contains(string(text), "Retry the run.") || strings.Contains(string(text), "json:") {
		t.Errorf("%v: %s", err, text)
	}
	// A rerun of it must not say that nobody recorded the flow.
	if _, _, err = (&Server{store: f.repo}).finishedSteps(run, nil, nil); !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("a rerun of it: %v", err)
	}
}

func TestRollbackToARevisionThatCannotBeReadIsNotMissing(t *testing.T) {
	handler, data, projectID := definitionServer(t)
	definition, err := data.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: projectID, Name: "nightly", Version: "1", Jobs: []api.PipelineJob{{Name: "a", Kind: "container", Image: "busybox"}}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/pipelines/definitions/" + definition.ID + "/revisions/"
	if _, err = data.UpdateDocument(store.PipelineRevisionKind, definition.ID+"@1", func(json.RawMessage) (any, error) {
		return map[string]any{"revision": "one"}, nil
	}, "", "system"); err != nil {
		t.Fatal(err)
	}
	if response := do(t, handler, "POST", path+"1/rollback", ""); response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "json:") {
		t.Errorf("a damaged revision: %d %s", response.Code, response.Body)
	}
	if response := do(t, handler, "POST", path+"9/rollback", ""); response.Code != http.StatusNotFound {
		t.Errorf("no such revision: %d %s", response.Code, response.Body)
	}
}

// A rerun continues with what the functions returned, not with the note about it. When
// nobody kept that and a step needs it, nothing starts.
func TestFunctionRerunContinuesWithTheOutputs(t *testing.T) {
	f := newLostRecords(t)
	var mu sync.Mutex
	invoked, broken := map[string][]any{}, true
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Dependencies any `json:"dependencies"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		name := strings.TrimPrefix(r.URL.Path, "/function/")
		mu.Lock()
		defer mu.Unlock()
		invoked[name] = append(invoked[name], payload.Dependencies)
		if name == "score" && broken {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"rows":7}`))
	}))
	defer engine.Close()
	t.Setenv("OPENFAAS_URL", engine.URL)
	jobs := []api.PipelineJob{{Name: "a", Kind: "function", Function: "extract"}, {Name: "b", Kind: "function", Function: "score", DependsOn: []string{"a"}}}
	for _, job := range jobs {
		if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: f.p1, Name: job.Function, Image: "registry.example/x:1"}, "eve", "eve"); err != nil {
			t.Fatal(err)
		}
	}
	flow, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "two", Version: "1", ExecutionMode: "functions", Jobs: jobs, Overridable: &api.Overridable{Nodes: true}}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{store: f.repo}
	request := func(from string) api.SubmitPipelineRequest {
		request := api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: flow.ID}
		if from != "" {
			request.Overrides = &api.RunOverrides{RerunFromRunID: from}
		}
		return request
	}
	run := func(from string) (api.PipelineRun, map[string][]any) {
		t.Helper()
		mu.Lock()
		clear(invoked)
		mu.Unlock()
		run, err := f.repo.SubmitPipeline(request(from), "eve")
		if err != nil {
			t.Fatal(err)
		}
		definition, err := server.executionDefinition(run)
		if err != nil {
			t.Fatal(err)
		}
		server.executeFunctionPipeline(t.Context(), run, definition)
		if run, err = f.repo.Run(run.ID); err != nil {
			t.Fatal(err)
		}
		return run, invoked
	}
	kept := func(id string) functionOutputs {
		outputs, err := store.GetDoc[functionOutputs](f.repo, functionOutputsKind, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Fatal(err)
		}
		return outputs
	}
	rows := map[string]any{"a": map[string]any{"rows": 7.0}}

	previous, calls := run("")
	if previous.Status != "failed" || len(calls["extract"]) != 1 || !reflect.DeepEqual(kept(previous.ID).Steps, rows) {
		t.Fatalf("the first run: %+v %v, kept %+v", previous, calls, kept(previous.ID))
	}
	server.keepOutput(previous, "large", strings.Repeat("x", maxFunctionOutputBytes), time.Now())
	if !reflect.DeepEqual(kept(previous.ID).Steps, rows) {
		t.Error("an output that is too large replaced what was kept")
	}
	mu.Lock()
	broken = false
	mu.Unlock()
	if result := server.preflight(f.person, request(previous.ID)); !result.Allowed || !slices.Equal(result.ReusedNodes, []string{"a"}) {
		t.Errorf("Check run: %v %s", result.ReusedNodes, failures(result))
	}
	rerun, calls := run(previous.ID)
	if rerun.Status != "succeeded" || len(calls) != 1 || !reflect.DeepEqual(calls["score"], []any{rows}) {
		t.Errorf("the rerun: %+v, calls %v", rerun, calls)
	}
	if kept(rerun.ID).Steps != nil || kept(previous.ID).Steps == nil {
		t.Error("only the outputs of a run that succeeded go away")
	}

	lost := func(want string) {
		t.Helper()
		result := server.preflight(f.person, request(previous.ID))
		checks, _ := json.Marshal(result.Checks)
		if result.Allowed || !strings.Contains(string(checks), want) || strings.Contains(string(checks), "json:") {
			t.Errorf("Check run: %s", checks)
		}
		rerun, calls := run(previous.ID)
		if text, _ := json.Marshal(rerun); rerun.Status != "failed" || len(calls) != 0 || strings.Contains(string(text), "json:") {
			t.Errorf("the rerun: %s, calls %v", text, calls)
		}
	}
	// Where no step needs an output, it is no reason to refuse that it was not kept.
	alone := []api.PipelineJob{jobs[0], jobs[1]}
	alone[1].DependsOn = nil
	large := kept(previous.ID)
	server.keepOutput(previous, "a", strings.Repeat("x", maxFunctionOutputBytes), large.Deployed["a"])
	lost("The output of a was not kept, and a later step needs it. Run the whole flow instead.")
	if out, changed, err := server.finishedSteps(previous, alone, nil); err != nil || len(changed) != 0 || len(out) != 1 {
		t.Errorf("%v %v %v", out, changed, err)
	}

	// The same function name can do other work after it was deployed again.
	server.keepOutput(previous, "a", rows["a"], large.Deployed["a"])
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: f.p1, Name: "extract", Image: "registry.example/x:1"}, "eve", "eve"); err != nil {
		t.Fatal(err)
	}
	result := server.preflight(f.person, request(previous.ID))
	if checks, _ := json.Marshal(result.Checks); !result.Allowed || len(result.ReusedNodes) != 0 || !strings.Contains(string(checks), "Changed since that run, themselves or a step before them: a.") {
		t.Errorf("Check run after a deployment: %v %s", result.ReusedNodes, checks)
	}
	if rerun, calls := run(previous.ID); rerun.Status != "succeeded" || len(calls["extract"]) != 1 || len(calls["score"]) != 1 {
		t.Errorf("the rerun after a deployment: %+v, calls %v", rerun, calls)
	}

	if _, err = store.UpdateDoc(f.repo, functionOutputsKind, previous.ID, func(any, bool) (any, error) { return "damaged", nil }, "", "system"); err != nil {
		t.Fatal(err)
	}
	lost("The platform could not read what the previous run left.")
	if err = f.repo.DeleteDocument(functionOutputsKind, previous.ID, "", "system"); err != nil {
		t.Fatal(err)
	}
	lost("Nobody recorded which deployment of function extract the previous run used. Run the whole flow instead.")
}

// unrecorded loses the record of a deployment after the function was changed, or
// the note before it.
type unrecorded struct {
	*store.Store
	note, record bool
}

func (u *unrecorded) UpsertFunction(req api.DeployFunctionRequest, owner, actor string) (api.Function, error) {
	if u.record {
		return api.Function{}, store.ErrUnavailable
	}
	return u.Store.UpsertFunction(req, owner, actor)
}

func (u *unrecorded) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if u.note && kind == functionDeploymentKind {
		return nil, store.ErrUnavailable
	}
	return u.Store.UpdateDocument(kind, id, fn, action, actor)
}

// A function can do other work as soon as its deployment has begun, also when
// nobody could record that it ended.
func TestRerunRepeatsAStepWhoseDeploymentWasNotRecorded(t *testing.T) {
	for _, runtime := range []string{"faasd", "kubernetes"} {
		t.Run(runtime, func(t *testing.T) {
			var changes func() int // of the function where it runs
			if runtime == "kubernetes" {
				h := newKubeHarness(t)
				changes = func() (count int) {
					for _, action := range h.dynamic.Actions() {
						if action.GetVerb() != "get" && action.GetVerb() != "list" {
							count++
						}
					}
					return count
				}
			} else {
				var count atomic.Int32
				engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						count.Add(1)
					}
					_, _ = w.Write([]byte("[]"))
				}))
				defer engine.Close()
				t.Setenv("OPENFAAS_URL", engine.URL)
				changes = func() int { return int(count.Load()) }
			}
			data := &unrecorded{Store: store.New()}
			project, err := data.CreateProject(api.CreateProjectRequest{Name: "Alpha project"}, "admin")
			if err != nil {
				t.Fatal(err)
			}
			handler, server := New(data, nil), &Server{store: data}
			deploy := func(want int) {
				t.Helper()
				if response := do(t, handler, "POST", "/api/v1/functions", `{"project_id":"`+project.ID+`","name":"extract","image":"registry.example/x:1"}`); response.Code != want {
					t.Fatalf("%d %s", response.Code, response.Body)
				}
			}
			jobs := []api.PipelineJob{{Name: "a", Kind: "function", Function: "extract"}}
			previous := api.PipelineRun{Steps: []api.PipelineStep{{Name: "a", Status: "succeeded"}}}
			again := func(deployed time.Time) bool {
				t.Helper()
				found, err := server.redeployedSteps(previous, jobs, nil, functionOutputs{Deployed: map[string]time.Time{"a": deployed}})
				if err != nil {
					t.Fatal(err)
				}
				return found["a"]
			}

			deploy(http.StatusAccepted)
			first, err := data.Function("extract")
			if err != nil || again(first.UpdatedAt) {
				t.Fatalf("a step was repeated although nothing changed: %v", err)
			}
			before := changes()
			data.note = true
			deploy(http.StatusServiceUnavailable)
			if changes() != before || again(first.UpdatedAt) {
				t.Error("the function was changed without a note that it would be")
			}
			data.note, data.record = false, true
			deploy(http.StatusServiceUnavailable)
			if same, err := data.Function("extract"); err != nil || !same.UpdatedAt.Equal(first.UpdatedAt) || changes() == before {
				t.Fatalf("the function should have changed, and its record not: %+v %v", same, err)
			}
			if !again(first.UpdatedAt) {
				t.Error("the step was not repeated although its function changed")
			}
			data.record = false
			deploy(http.StatusAccepted)
			if last, err := data.Function("extract"); err != nil || again(last.UpdatedAt) || !again(first.UpdatedAt) {
				t.Errorf("after a deployment that was recorded: %v", err)
			}

			if _, err := store.UpdateDoc(data.Store, functionDeploymentKind, "extract", func(any, bool) (any, error) { return "damaged", nil }, "", "system"); err != nil {
				t.Fatal(err)
			}
			last, _ := data.Function("extract")
			if _, err := server.redeployedSteps(previous, jobs, nil, functionOutputs{Deployed: map[string]time.Time{"a": last.UpdatedAt}}); !errors.Is(err, store.ErrUnavailable) {
				t.Errorf("a damaged note: %v", err)
			}
		})
	}
}

// A result may stand in for a step only when the step would do the same work again.
func TestRerunReusesOnlyWorkThatIsStillTheSame(t *testing.T) {
	f := newLostRecords(t)
	jobs := func(change func([]api.PipelineJob) []api.PipelineJob) []api.PipelineJob {
		return change([]api.PipelineJob{ // c stands before the step that it needs
			{Name: "c", Kind: "container", Image: "busybox", DependsOn: []string{"b"}}, {Name: "a", Kind: "container", Image: "busybox"},
			{Name: "b", Kind: "container", Image: "busybox", DependsOn: []string{"a"}}, {Name: "x", Kind: "container", Image: "busybox"}, {Name: "last", Kind: "container", Image: "busybox", DependsOn: []string{"c", "x"}},
		})
	}
	same := func(jobs []api.PipelineJob) []api.PipelineJob { return jobs }
	server := &Server{store: f.repo}
	for name, test := range map[string]struct {
		change     func([]api.PipelineJob) []api.PipelineJob
		parameters map[string]any
		overrides  api.RunOverrides
		damage     bool
		reused     []string
		says       string
	}{
		"nothing":              {change: same, reused: []string{"a", "b", "c", "x"}, says: "4 succeeded node(s)"},
		"the step that failed": {change: func(jobs []api.PipelineJob) []api.PipelineJob { jobs[4].Image = "other"; return jobs }, reused: []string{"a", "b", "c", "x"}, says: "4 succeeded node(s)"},
		"what a step may use": {change: func(jobs []api.PipelineJob) []api.PipelineJob {
			jobs[1].Resources.CPU, jobs[1].Retries, jobs[1].TimeoutSeconds, jobs[1].RetryBackoffSeconds, jobs[1].Description = "2", 3, 60, 5, "Extract"
			return jobs
		}, reused: []string{"a", "b", "c", "x"}, says: "4 succeeded node(s)"},
		"the first step": {change: func(jobs []api.PipelineJob) []api.PipelineJob { jobs[1].Command = []string{"new"}; return jobs }, reused: []string{"x"}, says: "Changed since that run, themselves or a step before them: a, b, c."},
		"an environment": {change: func(jobs []api.PipelineJob) []api.PipelineJob {
			jobs[2].Environment = map[string]string{"A": "1"}
			return jobs
		}, reused: []string{"a", "x"}, says: "before them: b, c."},
		"a step that is gone": {change: func(jobs []api.PipelineJob) []api.PipelineJob {
			jobs[4].DependsOn = []string{"c"}
			return append(jobs[:3], jobs[4])
		}, reused: []string{"a", "b", "c"}, says: "3 succeeded node(s)"},
		"an image for this run": {change: same, overrides: api.RunOverrides{Nodes: map[string]api.NodeOverride{"b": {Image: "busybox@sha256:" + strings.Repeat("a", 64)}}}, reused: []string{"a", "x"}, says: "before them: b, c."},
		"a parameter":           {change: same, parameters: map[string]any{"day": "tuesday"}, says: "The previous run used other parameters. Use the same ones, or run the whole flow instead."},
		"the same parameter":    {change: same, parameters: map[string]any{"day": "monday"}, reused: []string{"a", "b", "c", "x"}, says: "4 succeeded node(s)"},
		"no record":             {change: func(jobs []api.PipelineJob) []api.PipelineJob { jobs[4].Image = "other"; return jobs }, damage: true, says: "Nobody recorded the flow as the previous run used it. Run the whole flow instead."},
	} {
		t.Run(name, func(t *testing.T) {
			request := api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "flow-" + strings.ReplaceAll(name, " ", "-"), Version: "1", Jobs: jobs(same), Parameters: map[string]any{"day": "monday", "size": 7},
				Overridable: &api.Overridable{Nodes: true, Image: true, Parameters: []string{"day"}}}
			flow, err := f.repo.UpsertPipelineDefinition("", request, "eve")
			if err != nil {
				t.Fatal(err)
			}
			previous, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: flow.ID}, "eve")
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range []string{"a", "b", "c", "x", "last"} {
				status := "succeeded"
				if step == "last" {
					status = "failed"
				}
				if previous, err = f.repo.UpdateRunStep(previous.ID, api.UpdateRunStepRequest{Step: step, Status: status, Message: "{}"}, "system"); err != nil {
					t.Fatal(err)
				}
			}
			request.Jobs = jobs(test.change)
			if flow, err = f.repo.UpsertPipelineDefinition(flow.ID, request, "eve"); err != nil {
				t.Fatal(err)
			}
			if test.damage {
				if err = f.repo.DeleteDocument(store.PipelineRevisionKind, flow.ID+"@1", "", "system"); err != nil {
					t.Fatal(err)
				}
			}
			overrides := test.overrides
			overrides.RerunFromRunID = previous.ID
			submit := api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: flow.ID, Parameters: test.parameters, Overrides: &overrides}
			result := server.preflight(f.person, submit)
			checks, _ := json.Marshal(result.Checks)
			if result.Allowed != (test.reused != nil) || !slices.Equal(result.ReusedNodes, test.reused) || !strings.Contains(string(checks), test.says) {
				t.Errorf("Check run: %v %s", result.ReusedNodes, checks)
			}
			// The flow can change once more before the run starts, so the start decides again.
			run, err := f.repo.SubmitPipeline(submit, "eve")
			if err != nil {
				t.Fatal(err)
			}
			definition, err := server.executionDefinition(run)
			if err != nil {
				t.Fatal(err)
			}
			outputs, err := server.priorOutputs(run, definition.Jobs)
			if names := slices.Sorted(maps.Keys(outputs)); (err == nil) != (test.reused != nil) || !slices.Equal(names, test.reused) {
				t.Errorf("the start: %v %v", names, err)
			}
			if err != nil {
				if text, _ := json.Marshal(server.failWithoutPrevious(run, err)); !strings.Contains(string(text), test.says) {
					t.Errorf("the run says %s", text)
				}
			}
		})
	}
}

// The local administrator has no profile until somebody makes one. When it
// cannot be read, it may say "suspended": a schedule must not run as an
// administrator then.
func TestScheduleDoesNotBecomeAdministratorWhenItsOwnerCannotBeRead(t *testing.T) {
	f := newLostRecords(t)
	t.Setenv("OIDC_ISSUER", "")
	t.Setenv("KIONGA_LOCAL_USERNAME", "root")
	if owner, err := ownerPrincipal(f.repo, "root"); err != nil || len(owner.Roles) != 1 || owner.Roles[0] != auth.RoleAdmin {
		t.Fatalf("without a profile: %+v %v", owner, err)
	}
	if _, err := f.repo.UpsertUserAccess("root", api.UpsertUserAccessRequest{Email: "root@example.com", Role: "viewer", Services: []string{"pipelines"}, Disabled: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	definition := f.flow
	definition.OwnerSubject = "root"
	for _, raw := range []bool{false, true} {
		traced, before := &tracedStore{Store: f.repo, raw: raw}, len(f.repo.Runs())
		traced.fail(0, "access")
		if owner, err := ownerPrincipal(traced, "root"); !errors.Is(err, store.ErrUnavailable) || len(owner.Roles) != 0 {
			t.Errorf("raw %v: %+v %v; want ErrUnavailable", raw, owner, err)
		}
		if _, err := (&Server{store: traced}).submitScheduledRun(t.Context(), definition, time.Now()); !errors.Is(err, store.ErrUnavailable) || len(f.repo.Runs()) != before {
			t.Errorf("raw %v: the schedule answered %v and left %d new runs", raw, err, len(f.repo.Runs())-before)
		}
	}
	if _, err := ownerPrincipal(f.repo, "root"); err == nil || !strings.Contains(err.Error(), "suspended") {
		t.Errorf("a suspended owner: %v", err)
	}
}
