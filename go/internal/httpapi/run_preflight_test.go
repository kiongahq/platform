package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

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
