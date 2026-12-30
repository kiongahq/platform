package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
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
	"github.com/kiongahq/platform/internal/policy"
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
	if result := server.preflight(caller(server, f.person), request(previous.ID)); !result.Allowed || !slices.Equal(result.ReusedNodes, []string{"a"}) {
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
		result := server.preflight(caller(server, f.person), request(previous.ID))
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
	result := server.preflight(caller(server, f.person), request(previous.ID))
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

	// A step that its condition skips reads no input either.
	mu.Lock()
	broken = true
	mu.Unlock()
	skipped := []api.PipelineJob{jobs[0], jobs[1], {Name: "c", Kind: "function", Function: "score"}}
	skipped[1].When = &api.NodeCondition{Param: "day", Equals: "monday"}
	if flow, err = f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "three", Version: "1", ExecutionMode: "functions", Jobs: skipped, Overridable: &api.Overridable{Nodes: true}}, "eve"); err != nil {
		t.Fatal(err)
	}
	previous, _ = run("")
	server.keepOutput(previous, "a", strings.Repeat("x", maxFunctionOutputBytes), kept(previous.ID).Deployed["a"])
	if outputs := kept(previous.ID); previous.Status != "failed" || len(outputs.Steps) != 0 || outputs.Deployed["a"].IsZero() {
		t.Fatalf("the run with a skipped step: %+v, kept %+v", previous, outputs)
	}
	mu.Lock()
	broken = false
	mu.Unlock()
	if result := server.preflight(caller(server, f.person), request(previous.ID)); !result.Allowed {
		t.Errorf("Check run with a skipped step: %s", failures(result))
	}
	if rerun, calls := run(previous.ID); rerun.Status != "succeeded" || len(calls["extract"]) != 0 || len(calls["score"]) != 1 {
		t.Errorf("the rerun with a skipped step: %+v, calls %v", rerun, calls)
	}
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
			result := server.preflight(caller(server, f.person), submit)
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

// rerunChain records runs that continue each other. Each step is "name status"; what
// it returns says which run did it.
func (f lostRecords) rerunChain(t *testing.T, flow api.PipelineDefinition, from string, steps ...string) api.PipelineRun {
	t.Helper()
	request := api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: flow.ID}
	if from != "" {
		request.Overrides = &api.RunOverrides{RerunFromRunID: from}
	}
	run, err := f.repo.SubmitPipeline(request, "eve")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range steps {
		step, status, _ := strings.Cut(text, " ")
		if status == "succeeded" && flow.ExecutionMode == "functions" {
			function, err := f.repo.Function(step)
			if err != nil {
				t.Fatal(err)
			}
			(&Server{store: f.repo}).keepOutput(run, step, run.ID, function.UpdatedAt)
		}
		if run, err = f.repo.UpdateRunStep(run.ID, api.UpdateRunStepRequest{Step: step, Status: status, Message: strconv.Quote(run.ID)}, "system"); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

// unreadRun cannot read one run.
type unreadRun struct {
	*store.Store
	id string
}

func (u unreadRun) Run(id string) (api.PipelineRun, error) {
	if id == u.id {
		return api.PipelineRun{}, store.ErrUnavailable
	}
	return u.Store.Run(id)
}

// damagedRun reads one run whose record makes no sense.
type damagedRun struct {
	*store.Store
	id string
}

func (d damagedRun) Run(id string) (api.PipelineRun, error) {
	if id == d.id {
		return api.PipelineRun{}, fmt.Errorf("%w: the stored pipeline_run %q is %w", store.ErrUnavailable, id, store.ErrDamaged)
	}
	return d.Store.Run(id)
}

// What a rerun took over is still there for the next one, but never the result of a
// step without the result that it was made from.
func TestRerunOfARerunUsesResultsThatBelongTogether(t *testing.T) {
	f := newLostRecords(t)
	server := &Server{store: f.repo}
	request := api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "chain", Version: "1", Overridable: &api.Overridable{Nodes: true}, Jobs: []api.PipelineJob{
		{Name: "c", Kind: "container", Image: "busybox", DependsOn: []string{"b"}}, {Name: "b", Kind: "container", Image: "busybox", DependsOn: []string{"a"}},
		{Name: "a", Kind: "container", Image: "busybox"}, {Name: "idle", Kind: "container", Image: "busybox", When: &api.NodeCondition{Param: "day", Equals: "friday"}},
		{Name: "d", Kind: "container", Image: "busybox", DependsOn: []string{"idle"}},
	}}
	save := func(id, description string) api.PipelineDefinition {
		t.Helper()
		saved := request
		saved.Description, saved.Jobs = description, slices.Clone(request.Jobs) // the store keeps the list it gets
		flow, err := f.repo.UpsertPipelineDefinition(id, saved, "eve")
		if err != nil {
			t.Fatal(err)
		}
		return flow
	}
	expect := func(name string, server *Server, previous api.PipelineRun, want map[string]any, changed ...string) {
		t.Helper()
		out, again, err := server.finishedSteps(previous, request.Jobs, nil)
		if err != nil || !reflect.DeepEqual(out, want) || !slices.Equal(again, changed) {
			t.Errorf("%s: %v, changed %v, %v; want %v, changed %v", name, out, again, err, want, changed)
		}
	}
	flow := save("", "first")
	first := f.rerunChain(t, flow, "", "a succeeded", "idle skipped", "d succeeded", "c skipped", "b failed")
	if flow = save(flow.ID, "second"); flow.Revision != 2 { // the same work in another revision
		t.Fatalf("revision %d", flow.Revision)
	}
	second := f.rerunChain(t, flow, first.ID, "a skipped", "idle skipped", "d skipped", "b succeeded", "c failed")
	third := f.rerunChain(t, flow, second.ID, "a skipped", "b skipped", "idle skipped", "d skipped", "c failed")
	all := map[string]any{"a": first.ID, "b": second.ID, "d": first.ID}
	expect("the first rerun", server, second, all)
	expect("the second rerun", server, third, all)
	if result := server.preflight(caller(server, f.person), api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: flow.ID, Overrides: &api.RunOverrides{RerunFromRunID: third.ID}}); !result.Allowed || !slices.Equal(result.ReusedNodes, []string{"a", "b", "d"}) {
		t.Errorf("Check run: %v %s", result.ReusedNodes, failures(result))
	}

	// A release that did not know this ran a again and kept the result of the old one.
	mixed := f.rerunChain(t, flow, second.ID, "a succeeded", "b skipped", "idle skipped", "d skipped", "c failed")
	expect("a result that is older than its input", server, mixed, map[string]any{"a": mixed.ID, "d": first.ID}, "b")

	mixed = f.rerunChain(t, flow, second.ID, "a succeeded", "b skipped", "c succeeded", "idle skipped", "d failed")
	expect("what came from such a result", server, mixed, map[string]any{"a": mixed.ID}, "b", "c")

	gone := f.rerunChain(t, flow, "run-gone", "a skipped", "b succeeded", "idle skipped", "d succeeded", "c failed")
	expect("the run before is gone", server, gone, map[string]any{"d": gone.ID})
	for _, id := range []string{first.ID, second.ID} {
		if out, _, err := (&Server{store: unreadRun{f.repo, id}}).finishedSteps(third, request.Jobs, nil); !errors.Is(err, store.ErrUnavailable) {
			t.Errorf("a run before cannot be read: %v %v", out, err)
		}
	}

	request.Jobs[2].Image = "other"
	expect("the first step has changed", server, third, map[string]any{"d": first.ID}, "a", "b")
	whole := f.rerunChain(t, flow, "", "a succeeded", "b succeeded", "c succeeded", "idle skipped", "d failed")
	expect("everything behind the first step", server, whole, map[string]any{}, "a", "b", "c")
	request.Jobs[2].Image = "busybox"
	request.Jobs[2].When = &api.NodeCondition{Param: "day", Equals: "friday"}
	expect("the first step no longer runs", server, third, map[string]any{"d": first.ID}, "a", "b")
	expect("everything behind a step that no longer runs", server, whole, map[string]any{}, "a", "b", "c")
	request.Jobs[2].When = nil
	if err := f.repo.DeleteDocument(store.PipelineRevisionKind, flow.ID+"@1", "", "system"); err != nil {
		t.Fatal(err)
	}
	expect("nobody recorded the flow of the first run", server, third, map[string]any{})
}

func TestFunctionRerunOfARerunFollowsADeployment(t *testing.T) {
	f := newLostRecords(t)
	server := &Server{store: f.repo}
	deploy := func(name string) {
		t.Helper()
		if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: f.p1, Name: name, Image: "registry.example/x:1"}, "eve", "eve"); err != nil {
			t.Fatal(err)
		}
	}
	jobs := []api.PipelineJob{{Name: "a", Kind: "function", Function: "a"}, {Name: "b", Kind: "function", Function: "b", DependsOn: []string{"a"}}, {Name: "c", Kind: "function", Function: "c", DependsOn: []string{"b"}}}
	for _, job := range jobs {
		deploy(job.Name)
	}
	flow, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "three", Version: "1", ExecutionMode: "functions", Jobs: jobs, Overridable: &api.Overridable{Nodes: true}}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	first := f.rerunChain(t, flow, "", "a succeeded", "c skipped", "b failed")
	second := f.rerunChain(t, flow, first.ID, "a skipped", "b succeeded", "c failed")
	if out, again, err := server.finishedSteps(second, jobs, nil); err != nil || len(again) != 0 || !reflect.DeepEqual(out, map[string]any{"a": first.ID, "b": second.ID}) {
		t.Errorf("nothing was deployed: %v %v %v", out, again, err)
	}
	deploy("a")
	if out, again, err := server.finishedSteps(second, jobs, nil); err != nil || len(out) != 0 || !slices.Equal(again, []string{"a", "b"}) {
		t.Errorf("the first function was deployed: %v %v %v", out, again, err)
	}

	// An output that was lost two runs ago is missed as soon as a step needs it.
	first = f.rerunChain(t, flow, "", "a succeeded", "c skipped", "b failed")
	second = f.rerunChain(t, flow, first.ID, "a skipped", "b succeeded", "c failed")
	if _, err := store.UpdateDoc(f.repo, functionOutputsKind, first.ID, func(kept functionOutputs, _ bool) (functionOutputs, error) {
		delete(kept.Steps, "a")
		return kept, nil
	}, "", "system"); err != nil {
		t.Fatal(err)
	}
	if out, _, err := server.finishedSteps(second, jobs, nil); err != nil || out["b"] != second.ID {
		t.Errorf("no step needs the lost output: %v %v", out, err)
	}
	deploy("b")
	var refusal rerunRefusal
	if _, _, err := server.finishedSteps(second, jobs, nil); !errors.As(err, &refusal) || !strings.Contains(err.Error(), "The output of a was not kept") {
		t.Errorf("a step needs the lost output: %v", err)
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

// A rerun names an earlier run. Someone who may start the flow but not read its
// runs gets the same answer for every run, also for one that does not exist.
func TestRerunTellsNothingAboutARunThatTheCallerMayNotRead(t *testing.T) {
	f := newLostRecords(t)
	flow, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "weekly", Version: "1", Parameters: map[string]any{"day": "monday"},
		Overridable: &api.Overridable{Nodes: true, Parameters: []string{"day"}},
		Jobs:        []api.PipelineJob{{Name: "secret-step", Kind: "container", Image: "busybox"}, {Name: "last", Kind: "container", Image: "busybox", DependsOn: []string{"secret-step"}}}}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	run := func(definition string, steps ...string) string {
		run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: definition}, "eve")
		if err != nil {
			t.Fatal(err)
		}
		for i, status := range steps {
			if run, err = f.repo.UpdateRunStep(run.ID, api.UpdateRunStepRequest{Step: flow.Jobs[i].Name, Status: status, Message: "{}"}, "system"); err != nil {
				t.Fatal(err)
			}
		}
		return run.ID
	}
	failed := run(flow.ID, "succeeded", "failed")
	hidden := map[string]string{"failed": failed, "succeeded": run(flow.ID, "succeeded", "succeeded"), "another flow": f.failed.ID}
	ask := func(path, previous, day string) (int, string) {
		w := f.as("eve", []string{auth.RoleUser}, http.MethodPost, path, fmt.Sprintf(`{"project_id":%q,"definition_id":%q,"overrides":{"rerun_from_run_id":%q,"parameters":{"day":%q}}}`, f.p1, flow.ID, previous, day))
		return w.Code, w.Body.String()
	}
	const check, start = "/api/v1/pipelines/preflight", "/api/v1/pipelines/submit"
	if code, body := ask(check, failed, "monday"); code != http.StatusOK || !strings.Contains(body, `"reused_nodes":["secret-step"]`) {
		t.Fatalf("a reader: %d %s", code, body)
	}
	if code, body := ask(check, failed, "tuesday"); code != http.StatusOK || !strings.Contains(body, "used other parameters") {
		t.Fatalf("a reader with other parameters: %d %s", code, body)
	}

	hide := func(id, resource string) {
		statements := []policy.Statement{{Sid: "Hide", Effect: policy.Deny, Actions: []string{policy.PipelineRead}, Resources: []string{resource}}}
		if _, err := store.CreatePolicy(f.repo, policy.Policy{ID: id, Name: id, Statements: statements}, "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Attach(f.repo, id, store.PrincipalUser, "eve", "admin"); err != nil {
			t.Fatal(err)
		}
	}
	// Nobody can tell which flow a damaged run belongs to, so it is missing for
	// everybody, on every route that takes the id of a run.
	named := func(server *Server, id string) map[string]string {
		answers := map[string]string{}
		for route, handle := range map[string]http.HandlerFunc{"open": server.run, "retry": server.retryRun, "cancel": server.cancelRun, "check": server.preflightRun, "start": server.submitPipeline} {
			method, path := http.MethodPost, "/api/v1/pipelines/runs/"+id+"/"+route
			if route == "open" {
				method, path = http.MethodGet, "/api/v1/pipelines/runs/"+id
			}
			r := httptest.NewRequest(method, path, strings.NewReader(fmt.Sprintf(`{"project_id":%q,"definition_id":%q,"overrides":{"rerun_from_run_id":%q}}`, f.p1, flow.ID, id)))
			r.Header.Set("Content-Type", "application/json")
			r.SetPathValue("id", id)
			w := httptest.NewRecorder()
			handle(w, r.WithContext(auth.WithPrincipal(r.Context(), f.person)))
			answers[route] = strconv.Itoa(w.Code) + " " + w.Body.String()
		}
		return answers
	}
	broken := &Server{store: damagedRun{f.repo, f.failed.ID}}
	if answers, missing := named(broken, f.failed.ID), named(broken, "run-not-there"); !reflect.DeepEqual(answers, missing) || !strings.HasPrefix(missing["open"], "404 ") || !strings.HasPrefix(missing["start"], "422 ") {
		t.Errorf("a damaged run: %v, want %v", answers, missing)
	}
	// This flow can be read, the flow of the run that is named cannot.
	if _, body := ask(check, f.failed.ID, "monday"); !strings.Contains(body, "used a different flow") {
		t.Fatalf("a reader of both flows: %s", body)
	}
	hide("hide-other", policy.PipelineResource(f.p1, f.flow.ID))
	_, other := ask(check, f.failed.ID, "monday")
	if _, missing := ask(check, "run-not-there", "monday"); other != missing || !strings.Contains(missing, "was not found in this project") {
		t.Errorf("a run of a hidden flow: %s, want %s", other, missing)
	}
	hide("hide-all", "*")
	before := len(f.repo.Runs())
	for path, want := range map[string]int{check: http.StatusOK, start: http.StatusUnprocessableEntity} {
		for _, day := range []string{"monday", "tuesday"} {
			code, missing := ask(path, "run-not-there", day)
			if code != want || !strings.Contains(missing, "The previous run was not found in this project.") {
				t.Fatalf("%s for a missing run: %d %s", path, code, missing)
			}
			for name, id := range hidden {
				if code, body := ask(path, id, day); code != want || body != missing {
					t.Errorf("%s, a run that is hidden (%s, %s): %d %s, want %s", path, name, day, code, body, missing)
				}
			}
		}
	}
	if after := len(f.repo.Runs()); after != before {
		t.Errorf("%d runs were started", after-before)
	}

	// The hidden run is not even read: one whose record is damaged is missing too.
	traced := &tracedStore{Store: f.repo}
	traced.fail(0, "run")
	damaged := &Server{store: traced}
	if result := damaged.preflight(caller(damaged, f.person), api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: flow.ID, Overrides: &api.RunOverrides{RerunFromRunID: failed}}); failures(result) != "rerun from failure: The previous run was not found in this project." {
		t.Errorf("a damaged run that is hidden: %s", failures(result))
	}

	// A decision that could not be made is no answer about the run.
	server := &Server{store: f.repo}
	for _, id := range []string{failed, "run-not-there"} {
		unsure := caller(server, f.person)
		unsure.unavailable = true
		result := server.preflight(unsure, api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: flow.ID, Overrides: &api.RunOverrides{RerunFromRunID: id}})
		if result.Allowed || result.unavailable == nil || len(result.ReusedNodes) != 0 || failures(result) != "rerun from failure: The platform could not check your access to the previous run. Try again." {
			t.Errorf("%s without a decision: %v %s", id, result.ReusedNodes, failures(result))
		}
	}
}
