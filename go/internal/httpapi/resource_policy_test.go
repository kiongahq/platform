package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestResourcePolicies(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "models", "agents", "functions", "catalog")
	model, err := f.repo.RegisterModel(api.RegisterModelRequest{ProjectID: f.p1, Name: "private-model", Version: "1", ArtifactURI: "models:/m-abc"}, "root")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := f.repo.DeployAgent(api.DeployAgentRequest{ProjectID: f.p1, Name: "private-agent", Version: "1", Image: "support:1", GraphModule: "support:graph", Autoscaling: api.AgentAutoscaling{MinReplicas: 1, MaxReplicas: 2}, Resources: api.AgentResources{CPU: "500m", Memory: "1Gi"}}, "root")
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "private-fn", ProjectID: f.p1, Image: "support:1"}, f.userName, "root")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENFAAS_URL", "")
	for _, endpoint := range []string{"models", "agents", "functions", "catalog"} {
		response := f.user("GET", "/api/v1/"+endpoint, "")
		expectStatus(t, response, 200, endpoint)
		if !strings.Contains(response.Body.String(), "private-") {
			t.Fatalf("baseline missing for %s: %s", endpoint, response.Body)
		}
	}
	project := "kionga:project/" + f.p1
	createPolicy(t, f, fmt.Sprintf(`{"name":"Restricted assets","statements":[
 {"sid":"Model","effect":"deny","actions":["model:Read","model:Deploy","model:Predict"],"resources":["%s/model/%s"]},
 {"sid":"Agent","effect":"deny","actions":["agent:*"],"resources":["%s/agent/%s"]},
 {"sid":"Function","effect":"deny","actions":["function:*"],"resources":["%s/function/private-fn"]},
 {"sid":"Catalog","effect":"deny","actions":["catalog:Read"],"resources":["kionga:catalog/tool/*"]}
 ]}`, project, model.ID, project, agent.ID, project))
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"restricted-assets","principal_type":"user","principal_id":"user-1"}`), 201, "attach")
	for _, endpoint := range []string{"models", "agents", "functions", "catalog"} {
		response := f.user("GET", "/api/v1/"+endpoint, "")
		expectStatus(t, response, 200, endpoint)
		if strings.Contains(response.Body.String(), "private-") || strings.Contains(response.Body.String(), `"kind":"tool"`) {
			t.Fatalf("leak on %s: %s", endpoint, response.Body)
		}
	}
	for _, test := range []struct{ method, path, action string }{
		{"POST", "models/" + model.ID + "/deploy", "model:Deploy"},
		{"POST", "models/" + model.ID + "/predict", "model:Predict"},
		{"GET", "models/" + model.ID + "/input-example", "model:Read"},
		{"GET", "agents/" + agent.ID + "/operations", "agent:Read"},
		{"PUT", "agents/" + agent.ID + "/traffic", "agent:Traffic"},
		{"POST", "agents/" + agent.ID + "/invoke", "agent:Invoke"},
		{"POST", "functions/private-fn/invoke", "function:Invoke"},
		{"POST", "functions/private-fn/invoke-async", "function:Invoke"},
		{"DELETE", "functions/private-fn", "function:Delete"},
	} {
		response := f.user(test.method, "/api/v1/"+test.path, "{}")
		expectStatus(t, response, 403, test.path)
		if decision := decodeBody[deniedBody](t, response).Decision; decision.Action != test.action || !strings.HasPrefix(decision.DecidedBy, "restricted-assets@") {
			t.Fatalf("%s: %+v", test.path, decision)
		}
	}
	expectStatus(t, f.user("POST", "/api/v1/functions", `{"project_id":"`+f.p1+`","name":"private-fn","image":"fn:2"}`), 403, "denied function replacement")
	expectStatus(t, f.user("POST", "/api/v1/models/"+model.ID+"/promote", `{"stage":"staging"}`), 200, "independent promotion")
}

func TestStorageResourcePolicy(t *testing.T) {
	f := newIAMFixture(t)
	f.provision("root", "admin", nil)
	var calls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"buckets":[{"name":"restricted"},{"name":"visible"}]}`))
	}))
	defer proxy.Close()
	t.Setenv("STORAGE_PROXY_URL", proxy.URL)
	createPolicy(t, f, `{"name":"Block storage","statements":[{"effect":"deny","actions":["storage:*"],"resources":["kionga:storage/bucket/restricted"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"block-storage","principal_type":"user","principal_id":"root"}`), 201, "attach")
	buckets := f.admin("GET", "/api/v1/storage/buckets", "")
	expectStatus(t, buckets, 200, "bucket list")
	if strings.Contains(buckets.Body.String(), "restricted") || !strings.Contains(buckets.Body.String(), "visible") {
		t.Fatal(buckets.Body)
	}
	for _, path := range []string{"objects?bucket=restricted", "object?bucket=restricted&key=sample"} {
		expectStatus(t, f.admin("GET", "/api/v1/storage/"+path, ""), 403, path)
	}
	if calls.Load() != 1 {
		t.Fatal("denied request reached storage")
	}
}

func TestStorageProxyFailureGuidance(t *testing.T) {
	f := newIAMFixture(t)
	t.Setenv("STORAGE_PROXY_URL", "http://invalid%secret")
	response := f.admin("GET", "/api/v1/storage/object?bucket=training&key=private-filename", "")
	expectStatus(t, response, 502, "misconfigured storage")
	if body := response.Body.String(); !strings.Contains(body, "STORAGE_PROXY_URL") || strings.Contains(body, "private-filename") || strings.Contains(body, "secret") {
		t.Fatal(body)
	}
}

func TestReadinessEngineMatchesRuntime(t *testing.T) {
	f := newIAMFixture(t)
	for _, runtime := range []string{"compose", "kubernetes"} {
		t.Setenv("KIONGA_RUNTIME", runtime)
		expected := "prefect"
		if runtime == "kubernetes" {
			expected = runtime
		}
		actual := readinessFor(f.repo).Items[1]
		if actual.Key != expected || actual.Status != "pending" {
			t.Fatalf("%s: %+v", runtime, actual)
		}
	}
}

func TestResourcePolicyServiceAndScope(t *testing.T) {
	f := newIAMFixture(t)
	createPolicy(t, f, `{"name":"Model grant","statements":[{"effect":"allow","actions":["model:*"],"resources":["*"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"model-grant","principal_type":"user","principal_id":"user-1"}`), 201, "attach grant")
	expectStatus(t, f.user("GET", "/api/v1/models", ""), 403, "policy cannot open a service")
	f.provision(f.userName, "user", []string{f.p1}, "models", "catalog")
	body := fmt.Sprintf(`{"project_id":"%s","name":"adjacent","version":"7","artifact_uri":"models:/m-abc"}`, f.p2)
	expectStatus(t, f.user("POST", "/api/v1/models", body), 403, "policy cannot add a project")
	result := f.as("pipeline-engine", []string{auth.RoleService}, "POST", "/api/v1/models", body)
	expectStatus(t, result, 201, "runner can register")
	id := decodeBody[api.Model](t, result).ID
	expectStatus(t, f.user("POST", "/api/v1/models/"+id+"/deploy", "{}"), 404, "conceal other project")
	createPolicy(t, f, `{"name":"No creation","statements":[{"effect":"deny","actions":["model:Register"],"resources":["kionga:project/`+f.p1+`/model/*"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"no-creation","principal_type":"user","principal_id":"user-1"}`), 201, "attach deny")
	expectStatus(t, f.user("POST", "/api/v1/models", strings.ReplaceAll(body, f.p2, f.p1)), 403, "deny registry write")
	expectStatus(t, f.user("POST", "/api/v1/models/huggingface/import", `{"project_id":"`+f.p1+`","repo_id":"org/model"}`), 403, "deny import before network")
}

func TestFunctionPolicyOnDelegatedCalls(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "pipelines", "functions")
	t.Setenv("OPENFAAS_URL", "http://127.0.0.1:1")
	def, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "scoring", Version: "1", ExecutionMode: "functions", Jobs: []api.PipelineJob{{Kind: "function", Name: "score", Function: "score-fn"}}}, f.userName)
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: def.ID}, f.userName)
	if err != nil {
		t.Fatal(err)
	}
	createPolicy(t, f, `{"name":"No scoring","statements":[{"effect":"deny","actions":["function:Invoke"],"resources":["kionga:project/`+f.p1+`/function/score-fn"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"no-scoring","principal_type":"user","principal_id":"user-1"}`), 201, "attach")
	body := fmt.Sprintf(`{"project_id":"%s","definition_id":"%s"}`, f.p1, def.ID)
	preflight := f.user("POST", "/api/v1/pipelines/preflight", body)
	if !strings.Contains(preflight.Body.String(), "function access") || decodeBody[PreflightResult](t, preflight).Allowed {
		t.Fatal(preflight.Body)
	}
	expectStatus(t, f.user("POST", "/api/v1/pipelines/submit", body), 403, "function pipeline")
	expectStatus(t, f.user("POST", "/api/v1/pipelines/runs/"+run.ID+"/retry", ""), 403, "retry")
	def.OwnerSubject = f.userName
	if _, err := f.server.submitScheduledRun(t.Context(), def, time.Now()); err == nil || !strings.Contains(err.Error(), "Explicit deny") {
		t.Fatalf("schedule: %v", err)
	}
	user, err := ownerPrincipal(f.repo, f.userName)
	if err != nil {
		t.Fatal(err)
	}
	request := newTestRequest("GET", "/", nil)
	if f.server.workloadAccess(request, user, edgeWorkload{Kind: workloadFunction, Name: "score-fn", ProjectID: f.p1}) || !f.server.workloadAccess(request, user, edgeWorkload{Kind: workloadFunction, Name: "other", ProjectID: f.p1}) {
		t.Fatal("SSO must check the selected function")
	}
}

func TestRegisteredStorageReadDenial(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "langflow")
	_, err := store.SaveStorageConnection(f.repo, api.StorageConnection{ID: "st-demo", Name: "reports", Endpoint: "http://127.0.0.1:1", Bucket: "reports", Region: "us-east-1", PathStyle: true, SecretRef: "env:KIONGA_STORAGE_SECRET_TEST", AllowedProjects: []string{f.p1}}, true, "admin")
	if err != nil {
		t.Fatal(err)
	}
	createPolicy(t, f, `{"name":"No reads","statements":[{"effect":"deny","actions":["storage:Read"],"resources":["kionga:storage/bucket/reports"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"no-reads","principal_type":"user","principal_id":"user-1"}`), 201, "attach")
	if resp := f.user("GET", "/api/v1/registered-storage", ""); !strings.Contains(resp.Body.String(), "st-demo") {
		t.Fatal(resp.Body)
	}
	expectStatus(t, f.user("GET", "/api/v1/registered-storage/st-demo/object?key=example", ""), 403, "deny before resolving credentials")
}

func TestResourcePolicyChecksRoutedVersion(t *testing.T) {
	h := newKubeHarness(t)
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "models")
	stable := registerModelVersion(t, f.handler, f.p1, "3")
	canary := registerModelVersion(t, f.handler, f.p1, "4")
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1) }))
	defer backend.Close()
	name := api.ModelDeploymentDNSName(f.p1, "churn-classifier")
	expectStatus(t, f.admin("POST", "/api/v1/models/"+stable+"/deploy", `{"canary_weight":0}`), 202, "deploy stable")
	h.setStatus(t, modelDeploymentsGVR, name, map[string]any{"phase": "Ready", "url": backend.URL, "conditions": []any{readyCondition("Ready", "True", "", "")}})
	// Refresh the registry so the last known stable endpoint survives rollout.
	expectStatus(t, f.admin("GET", "/api/v1/models", ""), 200, "refresh stable status")
	expectStatus(t, f.admin("POST", "/api/v1/models/"+canary+"/deploy", `{"canary_weight":20}`), 202, "deploy canary")
	// Until the canary is ready, both IDs route to the stable model.
	h.setStatus(t, modelDeploymentsGVR, name, map[string]any{"phase": "Progressing", "url": backend.URL, "canaryWeight": int64(20), "conditions": []any{readyCondition("Ready", "False", "InferenceServiceProgressing", "stable: ready; canary: loading")}})
	createPolicy(t, f, `{"name":"Hold stable","statements":[{"effect":"deny","actions":["model:Predict"],"resources":["kionga:project/`+f.p1+`/model/`+stable+`"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"hold-stable","principal_type":"user","principal_id":"user-1"}`), 201, "attach")
	expectStatus(t, f.user("POST", "/api/v1/models/"+canary+"/predict", "{}"), 403, "alternate route")
	if calls.Load() != 0 {
		t.Fatal("prediction reached denied model")
	}
}

func TestResourcePolicyCatalogOnly(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "catalog")
	for _, name := range []string{"discover", "hidden"} {
		if _, err := f.repo.RegisterModel(api.RegisterModelRequest{ProjectID: f.p1, Name: name, Version: "1", ArtifactURI: "models:/m-example"}, "root"); err != nil {
			t.Fatal(err)
		}
	}
	createPolicy(t, f, `{"name":"Hide item","statements":[{"effect":"deny","actions":["catalog:Read"],"resources":["kionga:catalog/model/hidden"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"hide-item","principal_type":"user","principal_id":"user-1"}`), 201, "attach")
	items := decodeBody[[]api.CatalogItem](t, f.user("GET", "/api/v1/catalog?kind=model", ""))
	if len(items) != 1 || items[0].Name != "discover" {
		t.Fatalf("catalog-only grant: %+v", items)
	}
	expectStatus(t, f.user("GET", "/api/v1/models", ""), 403, "catalog cannot open registry")
}
