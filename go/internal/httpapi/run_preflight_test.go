package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

const goodDigest = "registry.example/team/train@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func preflightFixture(t *testing.T, overridable *api.Overridable) (*Server, api.PipelineDefinition) {
	t.Helper()
	t.Setenv("PREFECT_API_URL", "http://prefect.invalid/api")
	data := store.New()
	project, err := data.CreateProject(api.CreateProjectRequest{Name: "Preflight project"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	definition, err := data.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{
		ProjectID: project.ID, Name: "train", Version: "1", Overridable: overridable,
		Parameters: map[string]any{"window": "daily", "dataset_version": "v3", "seed": 7},
		Jobs: []api.PipelineJob{
			{Name: "extract", Kind: "container", Image: "busybox"},
			{Name: "train", Kind: "container", Image: "busybox", DependsOn: []string{"extract"}},
			{Name: "report", Kind: "container", Image: "busybox", DependsOn: []string{"train"}},
		},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return &Server{store: data}, definition
}

var admin = auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}}

// caller is what a request of this person would decide with.
func caller(s *Server, person auth.Principal) *authorizer {
	return newAuthorizer(s.store, person, policy.Context{})
}

func failures(result PreflightResult) string {
	var out []string
	for _, check := range result.Checks {
		if check.Status == "fail" {
			out = append(out, check.Name+": "+check.Message)
		}
	}
	return strings.Join(out, " | ")
}

func TestPreflightAppliesOnlyOverridableParameters(t *testing.T) {
	s, definition := preflightFixture(t, &api.Overridable{Parameters: []string{"window", "dataset_version"}})
	result := s.preflight(caller(s, admin), api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID,
		Overrides: &api.RunOverrides{Parameters: map[string]any{"window": "weekly"}}})
	if !result.Allowed || result.Parameters["window"] != "weekly" || result.Parameters["dataset_version"] != "v3" {
		t.Fatalf("allowed override: %v %v", result.Parameters, failures(result))
	}
	result = s.preflight(caller(s, admin), api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID,
		Overrides: &api.RunOverrides{Parameters: map[string]any{"seed": 1}}})
	if result.Allowed || !strings.Contains(failures(result), `"seed" cannot be overridden`) {
		t.Fatalf("locked parameter accepted: %s", failures(result))
	}
	result = s.preflight(caller(s, admin), api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID,
		Overrides: &api.RunOverrides{Parameters: map[string]any{"undeclared": 1}}})
	if result.Allowed {
		t.Fatal("undeclared parameter accepted")
	}
	for _, field := range result.Fields {
		if field.Field == "parameters.seed" && (!field.Locked || field.Reason == "") {
			t.Fatalf("seed must be shown as locked with a reason: %+v", field)
		}
	}
}

func TestPreflightImageRules(t *testing.T) {
	s, definition := preflightFixture(t, &api.Overridable{Image: true})
	submit := func(image string) PreflightResult {
		return s.preflight(caller(s, admin), api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID,
			Overrides: &api.RunOverrides{Nodes: map[string]api.NodeOverride{"train": {Image: image}}}})
	}
	if result := submit("registry.example/team/train:latest"); result.Allowed || !strings.Contains(failures(result), "pinned by digest") {
		t.Fatalf("tag accepted: %s", failures(result))
	}
	if result := submit(goodDigest); !result.Allowed {
		t.Fatalf("digest rejected: %s", failures(result))
	}
	t.Setenv("KIONGA_IMAGE_REGISTRIES", "ghcr.io/approved")
	if result := submit(goodDigest); result.Allowed || !strings.Contains(failures(result), "not approved") {
		t.Fatalf("unapproved registry accepted: %s", failures(result))
	}
	s2, d2 := preflightFixture(t, nil)
	result := s2.preflight(caller(s2, admin), api.SubmitPipelineRequest{ProjectID: d2.ProjectID, DefinitionID: d2.ID,
		Overrides: &api.RunOverrides{Nodes: map[string]api.NodeOverride{"train": {Image: goodDigest, Resources: &api.JobResources{CPU: "2"}}}}})
	if result.Allowed || !strings.Contains(failures(result), "does not allow image") || !strings.Contains(failures(result), "does not allow resource") {
		t.Fatalf("locked node fields accepted: %s", failures(result))
	}
}

func TestPreflightCapacityAndUnsupportedPriority(t *testing.T) {
	s, definition := preflightFixture(t, &api.Overridable{Resources: true})
	if _, err := s.store.UpsertUserAccess("alice", api.UpsertUserAccessRequest{Role: "user", Services: []string{"pipelines"}, ProjectIDs: []string{definition.ProjectID},
		Compute: api.ComputeGrant{VCPUs: 2, MemoryGB: 4, MaxRuns: 2}}, "admin"); err != nil {
		t.Fatal(err)
	}
	alice := auth.Principal{Subject: "alice", Roles: []string{auth.RoleUser}, Services: []string{"pipelines"}, ProjectIDs: []string{definition.ProjectID}, Provisioned: true}
	result := s.preflight(caller(s, alice), api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID,
		Overrides: &api.RunOverrides{Nodes: map[string]api.NodeOverride{"train": {Resources: &api.JobResources{CPU: "16", Memory: "64Gi"}}}}})
	if result.Allowed || !strings.Contains(failures(result), "capacity") {
		t.Fatalf("over-quota override accepted: %s", failures(result))
	}
	result = s.preflight(caller(s, admin), api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID, Overrides: &api.RunOverrides{Priority: "high"}})
	if result.Allowed {
		t.Fatal("unsupported priority accepted")
	}
}

func TestRerunFromFailureReusesSucceededNodes(t *testing.T) {
	s, definition := preflightFixture(t, &api.Overridable{Nodes: true})
	previous, err := s.store.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.store.UpdateRunStep(previous.ID, api.UpdateRunStepRequest{Step: "extract", Status: "succeeded", Message: "loading\n{\"rows\": 12}"}, "engine")
	_, _ = s.store.UpdateRunStep(previous.ID, api.UpdateRunStepRequest{Step: "train", Status: "failed", Message: "oom"}, "engine")
	result := s.preflight(caller(s, admin), api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID, Overrides: &api.RunOverrides{RerunFromRunID: previous.ID}})
	if !result.Allowed || len(result.ReusedNodes) != 1 || result.ReusedNodes[0] != "extract" {
		t.Fatalf("rerun: %v %s", result.ReusedNodes, failures(result))
	}
	run, _ := s.store.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID, Overrides: &api.RunOverrides{RerunFromRunID: previous.ID}}, "admin")
	reuse, err := s.priorOutputs(run, definition.Jobs)
	if err != nil {
		t.Fatal(err)
	}
	if rows, _ := reuse["extract"].(map[string]any)["rows"].(float64); rows != 12 || len(reuse) != 1 {
		t.Fatalf("prior outputs: %#v", reuse)
	}
	// Selecting a node also runs everything it depends on.
	jobs := ApplyNodeOverrides(definition.Jobs, &api.RunOverrides{SelectedNodes: []string{"train"}})
	if len(jobs) != 2 || jobs[0].Name != "extract" || jobs[1].Name != "train" {
		t.Fatalf("selected closure: %+v", jobs)
	}
}

func TestSubmitEnforcesPreflightAndRecordsOverrides(t *testing.T) {
	var dispatched map[string]any
	prefect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/deployments/name/"):
			w.Write([]byte(`{"id":"dep-1"}`))
		case strings.HasSuffix(r.URL.Path, "/create_flow_run"):
			_ = json.NewDecoder(r.Body).Decode(&dispatched)
			w.Write([]byte(`{"id":"flow-run-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer prefect.Close()
	t.Setenv("PREFECT_API_URL", prefect.URL)
	data := store.New()
	project, _ := data.CreateProject(api.CreateProjectRequest{Name: "Submit project"}, "admin")
	definition, _ := data.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: project.ID, Name: "f", Version: "1",
		Overridable: &api.Overridable{Parameters: []string{"window"}}, Parameters: map[string]any{"window": "daily"},
		Jobs: []api.PipelineJob{{Name: "a", Kind: "container", Image: "busybox"}}}, "admin")
	handler := New(data, nil)
	body := `{"project_id":"` + project.ID + `","definition_id":"` + definition.ID + `","overrides":{"nodes":{"a":{"image":"evil:latest"}}}}`
	response := do(t, handler, "POST", "/api/v1/pipelines/submit", body)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "image overrides") {
		t.Fatalf("crafted override accepted: %d %s", response.Code, response.Body)
	}
	body = `{"project_id":"` + project.ID + `","definition_id":"` + definition.ID + `","trigger":"schedule","overrides":{"parameters":{"window":"weekly"}}}`
	response = do(t, handler, "POST", "/api/v1/pipelines/submit", body)
	var run api.PipelineRun
	_ = json.Unmarshal(response.Body.Bytes(), &run)
	if response.Code != http.StatusAccepted || run.EngineRunID != "flow-run-1" {
		t.Fatalf("submit: %d %s", response.Code, response.Body)
	}
	parameters, _ := dispatched["parameters"].(map[string]any)
	pinned, _ := parameters["definition"].(map[string]any)
	if pinned["revision"] != float64(1) || pinned["sha256"] != definition.SHA256 {
		t.Fatalf("engine did not receive the pinned revision: %#v", parameters)
	}
	if run.Trigger != "manual" || run.Parameters["window"] != "weekly" || run.Provenance == nil ||
		run.Provenance.Overrides.Parameters["window"] != "weekly" || run.Provenance.DefinitionRevision != 1 || run.Provenance.PolicyDecision == "" {
		t.Fatalf("run record: %d %+v %+v", response.Code, run, run.Provenance)
	}
}

// The bundled trainer generates its own rows and discards parameters, so a run
// must not look as if it used a dataset.
func TestPreflightSaysTheBuiltInPipelineUsesSampleData(t *testing.T) {
	s, definition := preflightFixture(t, nil)
	warnings := func(req api.SubmitPipelineRequest) map[string]string {
		result, out := s.preflight(caller(s, admin), req), map[string]string{}
		if !result.Allowed {
			t.Fatalf("refused: %s", failures(result))
		}
		for _, check := range result.Checks {
			if check.Status == "warn" {
				out[check.Name] = check.Message
			}
		}
		return out
	}
	plain := warnings(api.SubmitPipelineRequest{ProjectID: definition.ProjectID})
	if !strings.Contains(plain["training data"], "sample data") || plain["parameters"] != "" {
		t.Fatalf("%v", plain)
	}
	given := warnings(api.SubmitPipelineRequest{ProjectID: definition.ProjectID, Parameters: map[string]any{"dataset": "ds-1"}})
	if !strings.Contains(given["parameters"], "ignores") {
		t.Fatalf("%v", given)
	}
	if own := warnings(api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definition.ID}); own["training data"] != "" {
		t.Fatalf("a defined flow was called sample data: %v", own)
	}
}

// The setup step for a missing runtime is shown only to people who can do it.
func TestPreflightTellsOnlyOperatorsHowToConnectAnEngine(t *testing.T) {
	s, flow := preflightFixture(t, nil)
	for _, name := range []string{"PREFECT_API_URL", "OPENFAAS_URL", "KIONGA_EXECUTOR", "KIONGA_RUNTIME"} {
		t.Setenv(name, "")
	}
	functions, err := s.store.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: flow.ProjectID, Name: "scoring", Version: "1", ExecutionMode: "functions",
		Jobs: []api.PipelineJob{{Kind: "function", Name: "score", Function: "score"}}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	const prefect, openfaas = "set PREFECT_API_URL or activate a Prefect connection on the Platform page", "set OPENFAAS_URL or activate an OpenFaaS connection on the Platform page"
	for path, tc := range map[string]struct{ definition, operator, others string }{
		"built-in pipeline": {"", prefect, "No pipeline engine is configured. Ask an administrator to connect one."},
		"container flow":    {flow.ID, prefect, "No pipeline engine is configured. Ask an administrator to connect one."},
		"function flow":     {functions.ID, openfaas, "OpenFaaS is not configured. Ask an administrator to connect it."},
	} {
		for role, want := range map[string]string{auth.RoleAdmin: tc.operator, auth.RoleOperator: tc.operator, auth.RoleUser: tc.others, auth.RoleEngineer: tc.others} {
			who := auth.Principal{Subject: "someone", Roles: []string{role}, Provisioned: true, Services: []string{"pipelines"}, ProjectIDs: []string{flow.ProjectID}}
			result := s.preflight(caller(s, who), api.SubmitPipelineRequest{ProjectID: flow.ProjectID, DefinitionID: tc.definition})
			message := failures(result)
			if result.Allowed || !strings.Contains(message, want) {
				t.Errorf("%s for %s: %s", path, role, message)
			}
			if want == tc.others && (strings.Contains(message, "_URL") || strings.Contains(message, "Platform page")) {
				t.Errorf("%s tells %s to do an administrator's step: %s", path, role, message)
			}
		}
	}
}

// A retry does not go through the preflight. Its steps are read by everyone who
// may read the run, so they say what is missing without naming variables.
func TestRunsWithoutAnEngineNameNoVariables(t *testing.T) {
	s, flow := preflightFixture(t, nil)
	for _, name := range []string{"PREFECT_API_URL", "OPENFAAS_URL", "KIONGA_EXECUTOR", "KIONGA_RUNTIME"} {
		t.Setenv(name, "")
	}
	functions, err := s.store.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: flow.ProjectID, Name: "scoring", Version: "1", ExecutionMode: "functions",
		Jobs: []api.PipelineJob{{Kind: "function", Name: "score", Function: "score"}}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for path, tc := range map[string]struct{ definition, step, want string }{
		"built-in pipeline": {"", "submit-to-engine", noPipelineEngine},
		"container flow":    {flow.ID, "submit-to-engine", noPipelineEngine},
		"function flow":     {functions.ID, "score", noFunctionRuntime},
	} {
		run, err := s.store.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: flow.ProjectID, Name: "train", DefinitionID: tc.definition}, "someone", "someone")
		if err != nil {
			t.Fatal(err)
		}
		run = s.dispatchPipeline(t.Context(), run)
		step := slices.IndexFunc(run.Steps, func(step api.PipelineStep) bool { return step.Name == tc.step })
		if run.Status != "failed" || step < 0 || run.Steps[step].Message != tc.want {
			t.Errorf("%s: %s, steps %+v", path, run.Status, run.Steps)
		}
		if raw, _ := json.Marshal(run); strings.Contains(string(raw), "_URL") {
			t.Errorf("%s names a gateway variable: %s", path, raw)
		}
	}
}

// An engine that is only configured accepts a run and leaves it waiting, so the
// summary before a run says whether a runner is there.
func TestPreflightSaysWhetherARunnerIsConnected(t *testing.T) {
	previous := runnerCheckTimeout
	t.Cleanup(func() { runnerCheckTimeout = previous })
	runnerCheckTimeout = 200 * time.Millisecond
	s, definition := preflightFixture(t, nil)
	// The engine answers in its own goroutine, and a silent one is still busy
	// when the gateway has stopped waiting.
	var lock sync.Mutex
	var questions []string
	var answer func(http.ResponseWriter, *http.Request)
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		questions = append(questions, r.Method+" "+r.URL.Path)
		reply := answer
		lock.Unlock()
		reply(w, r)
	}))
	// asked is what the engine was asked since the last call.
	asked := func() []string {
		lock.Lock()
		defer lock.Unlock()
		since := questions
		questions = nil
		return since
	}
	defer engine.Close()
	t.Setenv("PREFECT_API_URL", engine.URL+"/api")
	say := func(status int, body string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	summary := func(definitionID string) PreflightCheck {
		t.Helper()
		body, _ := json.Marshal(api.SubmitPipelineRequest{ProjectID: definition.ProjectID, DefinitionID: definitionID, Name: "run"})
		request := httptest.NewRequest(http.MethodPost, "/api/v1/pipelines/preflight", strings.NewReader(string(body)))
		recorder := httptest.NewRecorder()
		s.preflightRun(recorder, request.WithContext(auth.WithPrincipal(request.Context(), admin)))
		var result PreflightResult
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || recorder.Code != http.StatusOK {
			t.Fatalf("%d %s", recorder.Code, recorder.Body.String())
		}
		if !result.Allowed {
			t.Fatalf("the runner never decides whether a run may start: %s", failures(result))
		}
		for _, check := range result.Checks {
			if check.Name == "engine" {
				return check
			}
		}
		t.Fatal("no engine check")
		return PreflightCheck{}
	}
	for _, test := range []struct {
		name, status, message string
		answer                func(http.ResponseWriter, *http.Request)
	}{
		{"polled", "pass", "A pipeline runner is connected.", say(200, `{"id":"d","status":"READY"}`)},
		{"not polled", "warn", "No pipeline runner is asking for work", say(200, `{"id":"d","status":"NOT_READY"}`)},
		{"an engine that does not say", "pass", "It does not say whether a runner is connected.", say(200, `{"id":"d"}`)},
		{"never registered", "warn", "does not know this kind of run", say(404, `{"detail":"secret"}`)},
		{"broken", "warn", "did not answer", say(500, `{"detail":"secret"}`)},
		{"silent", "warn", "did not answer", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second): // nobody waited that long
				say(200, `{"id":"d","status":"READY"}`)(w, r)
			}
		}},
	} {
		lock.Lock()
		answer = test.answer
		lock.Unlock()
		for id, path := range map[string]string{definition.ID: "/api/deployments/name/pipeline-definition/kionga", "": "/api/deployments/name/training-pipeline/kionga"} {
			check := summary(id)
			if check.Status != test.status || !strings.Contains(check.Message, test.message) || strings.Contains(check.Message, "secret") || strings.Contains(check.Message, engine.URL) {
				t.Fatalf("%s: %+v", test.name, check)
			}
			if got := asked(); !slices.Equal(got, []string{"GET " + path}) {
				t.Fatalf("%s: asked %v, want one read of %s", test.name, got, path)
			}
		}
	}
	// Kubernetes runs saved flows itself, and nobody without access learns about the engine.
	t.Setenv("KIONGA_EXECUTOR", "kubernetes")
	check := summary(definition.ID)
	if got := asked(); check.Status != "pass" || len(got) != 0 {
		t.Fatalf("a flow on Kubernetes needs no Prefect runner: %+v, asked %v", check, got)
	}
	t.Setenv("KIONGA_EXECUTOR", "")
	stranger := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"project_id":"`+definition.ProjectID+`","definition_id":"`+definition.ID+`"}`))
	answered := httptest.NewRecorder()
	s.preflightRun(answered, stranger.WithContext(auth.WithPrincipal(stranger.Context(), auth.Principal{Subject: "eve", Roles: []string{auth.RoleUser}})))
	if got := asked(); len(got) != 0 || !strings.Contains(answered.Body.String(), `"allowed":false`) {
		t.Fatalf("a refused person made the gateway ask %v: %s", got, answered.Body.String())
	}
}

func TestPreflightRefusesWhatSubmissionRefuses(t *testing.T) {
	f := newIAMFixture(t)
	grant := func(runs int) {
		t.Helper()
		if _, err := f.repo.UpsertUserAccess(f.userName, api.UpsertUserAccessRequest{Email: "user-1@example.com", Role: "user", Services: []string{"pipelines"},
			ProjectIDs: []string{f.p1}, Compute: api.ComputeGrant{VCPUs: 4, MemoryGB: 8, MaxVMs: 1, MaxRuns: runs}}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	grant(5)
	flow := func(id, name, cpu string) string {
		t.Helper()
		saved, err := f.repo.UpsertPipelineDefinition(id, api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: name, Version: "2", ExecutionMode: "prefect",
			Parameters: map[string]any{"epochs": 1, "seed": 7}, Overridable: &api.Overridable{Parameters: []string{"epochs"}},
			Jobs: []api.PipelineJob{{Name: "a", Kind: "container", Image: "busybox", Resources: api.JobResources{CPU: cpu}}}}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		return saved.ID
	}
	flow(f.def1, "flow", "1")
	wide := flow("", "wide", "16")
	var asked atomic.Int32
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = w.Write([]byte(`{"id":"d","status":"READY"}`))
	}))
	defer engine.Close()
	t.Setenv("PREFECT_API_URL", engine.URL+"/api")
	saved := `{"project_id":"` + f.p1 + `","definition_id":"` + f.def1 + `"`
	parameters := saved + `,"overrides":{"parameters":{"epochs":2}}}`
	saved += "}"
	built := `{"project_id":"` + f.p1 + `","name":"training"}`
	check := func(body string) (PreflightResult, string) {
		t.Helper()
		answer := f.user("POST", "/api/v1/pipelines/preflight", body)
		expectStatus(t, answer, 200, "check run")
		text := answer.Body.String()
		return decodeBody[PreflightResult](t, answer), text
	}
	for _, body := range []string{saved, built, parameters} {
		asked.Store(0)
		if _, text := check(body); asked.Load() != 1 || strings.Contains(text, "pipeline access") {
			t.Fatalf("without a denial the engine is asked once, not %d times: %s", asked.Load(), text)
		}
	}
	for project, want := range map[string]string{"": "Choose a project.", "prj-gone": "This project does not exist."} {
		body := `{"project_id":"` + project + `","name":"training"}`
		for path, status := range map[string]int{"preflight": 200, "submit": 422} {
			asked.Store(0)
			answer := f.admin("POST", "/api/v1/pipelines/"+path, body)
			expectStatus(t, answer, status, path+" for project "+project)
			if text := answer.Body.String(); !strings.Contains(text, want) || strings.Contains(text, "You can open") || strings.Contains(text, `"allowed":true`) || asked.Load() != 0 {
				t.Fatalf("%s for project %q asked %d times: %s", path, project, asked.Load(), text)
			}
		}
	}
	// A project that is not there and one of somebody else look the same.
	for _, body := range []string{`{"project_id":"%s","name":"training"}`, `{"project_id":"%s","definition_id":"` + f.def1 + `"}`} {
		var seen []string
		for _, project := range []string{f.p2, "prj-gone"} {
			asked.Store(0)
			result, text := check(strings.Replace(body, "%s", project, 1))
			if result.Allowed || !strings.Contains(text, "This project is not assigned to you.") || strings.Contains(text, `"name":"engine"`) || asked.Load() != 0 {
				t.Fatalf("project %s, asked %d times: %s", project, asked.Load(), text)
			}
			answer := f.user("POST", "/api/v1/pipelines/submit", strings.Replace(body, "%s", project, 1))
			expectStatus(t, answer, 403, "submission for "+project)
			seen = append(seen, text+strings.ReplaceAll(answer.Body.String(), project, "it"))
		}
		if seen[0] != seen[1] {
			t.Fatalf("the answers tell which project exists:\n%s\n%s", seen[0], seen[1])
		}
	}
	for path, status := range map[string]int{"preflight": 200, "submit": 422} {
		answer := f.user("POST", "/api/v1/pipelines/"+path, `{"name":"training"}`)
		expectStatus(t, answer, status, path+" without a project")
		if text := answer.Body.String(); !strings.Contains(text, "Choose a project.") {
			t.Fatalf("%s without a project: %s", path, text)
		}
	}
	// A run that would be refused anyway is no reason to ask the engine.
	for name, body := range map[string]string{
		"parameters":      strings.Replace(parameters, "epochs", "seed", 1),
		"capacity":        `{"project_id":"` + f.p1 + `","definition_id":"` + wide + `"}`,
		"concurrent runs": saved,
	} {
		if name == "concurrent runs" {
			grant(1) // the project has a queued run
		}
		asked.Store(0)
		result, text := check(body)
		if failed := failures(result); !strings.HasPrefix(failed, name+": ") || strings.Contains(failed, " | ") || asked.Load() != 0 {
			t.Fatalf("%s: asked %d times: %s", name, asked.Load(), text)
		}
		grant(5)
	}
	asked.Store(0)
	if result, text := check(`{"project_id":"` + f.p1 + `","definition_id":"gone"}`); result.Allowed || asked.Load() != 0 || !strings.Contains(text, `"name":"project access","status":"pass"`) {
		t.Fatalf("for a flow that is not there the engine is asked %d times: %s", asked.Load(), text)
	}
	deny := func(name, action, pipeline string) {
		t.Helper()
		createPolicy(t, f, `{"name":"`+name+`","statements":[{"effect":"deny","actions":["`+action+`"],"resources":["kionga:project/`+f.p1+`/pipeline/`+pipeline+`"]}]}`)
		expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"`+strings.ToLower(name)+`","principal_type":"user","principal_id":"user-1"}`), 201, "attach")
	}
	refused := func(body string) {
		t.Helper()
		asked.Store(0)
		result, text := check(body)
		if result.Allowed || !strings.Contains(text, "pipeline access") || strings.Contains(text, `"name":"engine"`) || asked.Load() != 0 {
			t.Fatalf("asked %d times: %s", asked.Load(), text)
		}
		expectStatus(t, f.user("POST", "/api/v1/pipelines/submit", body), 403, "submission")
	}
	deny("overrides", "pipeline:OverrideParameters", "*")
	refused(parameters)
	if _, text := check(saved); strings.Contains(text, "pipeline access") {
		t.Fatalf("a run without overrides is still allowed: %s", text)
	}
	deny("training", "pipeline:Run", "training")
	refused(built)
	deny("saved", "pipeline:Run", f.def1)
	refused(saved)
	refused(strings.Replace(saved, "{", `{"name":"another",`, 1)) // the flow counts, not the name of the run
}
