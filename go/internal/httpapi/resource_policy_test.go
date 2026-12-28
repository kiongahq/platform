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
	for _, about := range []string{`"engine"`, "OpenFaaS", "execution engine"} {
		if strings.Contains(preflight.Body.String(), about) {
			t.Errorf("somebody who may not call the function learns about the engine: %s", preflight.Body)
		}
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

func TestStorageProxyRejectsUpstreamErrors(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "storage")
	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"buckets", 302, "private-store.local"},
		{"buckets", 502, `{"error":"private-store.local"}`},
		{"buckets", 200, `{"buckets":"private-store.local"}`},
		{"objects?bucket=test", 401, `{"error":"private-store.local"}`},
		{"object?bucket=test&key=internal", 500, "private-store.local"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected" {
					t.Error("gateway followed a storage redirect")
					return
				}
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer proxy.Close()
			t.Setenv("STORAGE_PROXY_URL", proxy.URL)
			request := f.admin
			if tc.path == "buckets" {
				request = f.user
			}
			response := request("GET", "/api/v1/storage/"+tc.path, "")
			expectStatus(t, response, 502, "upstream error")
			if body := response.Body.String(); strings.Contains(body, "private-store") || strings.Contains(body, "unmarshal") || !strings.Contains(body, "storage_unreachable") {
				t.Fatalf("expected a safe storage error, got %s", body)
			}
		})
	}
}

func TestFunctionNameCollisionAndUnmanagedAccess(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "functions")
	f.provision("root", "admin", nil)
	t.Setenv("KIONGA_RUNTIME", "compose")
	var mutations atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/system/functions" {
			_, _ = w.Write([]byte(`[{"name":"remote","image":"private:1"},{"name":"occupied","image":"private:1"}]`))
			return
		}
		mutations.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	t.Setenv("OPENFAAS_URL", upstream.URL)
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "occupied", ProjectID: f.p2, Image: "private:1"}, "operator", "root"); err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/functions"
	deploy := func(name string) string {
		return fmt.Sprintf(`{"name":%q,"project_id":%q,"image":"replacement:1"}`, name, f.p1)
	}
	for _, name := range []string{"occupied", "remote", "absent"} {
		for _, route := range []struct{ method, suffix string }{{"POST", "/invoke"}, {"POST", "/invoke-async"}, {"DELETE", ""}} {
			res := f.user(route.method, base+"/"+name+route.suffix, "")
			expectStatus(t, res, 404, "hidden function")
			if decodeBody[deniedBody](t, res).Message != "function not found" {
				t.Fatal(res.Body)
			}
		}
	}
	if got := f.user("GET", base, ""); got.Code != 200 || strings.Contains(got.Body.String(), "private:1") {
		t.Fatal(got.Body)
	}
	for _, name := range []string{"occupied", "remote"} {
		res := f.user("POST", base, deploy(name))
		expectStatus(t, res, 409, "name unavailable")
		if decodeBody[deniedBody](t, res).Message != "workload name unavailable" {
			t.Fatal(res.Body)
		}
	}
	if mutations.Load() != 0 {
		t.Fatal("collision reached runtime")
	}
	stored, err := f.repo.Function("occupied")
	if err != nil || stored.ProjectID != f.p2 || stored.Image != "private:1" {
		t.Fatalf("changed record: %+v %v", stored, err)
	}
	expectStatus(t, f.user("POST", base, deploy("available")), 202, "create in assigned project")
	expectStatus(t, f.user("POST", base, deploy("available")), 202, "same project update")
	expectStatus(t, f.admin("POST", base+"/remote/invoke", "{}"), 200, "operator may invoke unmanaged")
	if got := f.admin("GET", base, ""); !strings.Contains(got.Body.String(), `"status":"unmanaged"`) {
		t.Fatal(got.Body)
	}
	before := mutations.Load()
	createPolicy(t, f, `{"name":"Block unmanaged","statements":[{"effect":"deny","actions":["*"],"resources":["kionga:project/unmanaged/function/*"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"block-unmanaged","principal_type":"user","principal_id":"root"}`), 201, "attach")
	if got := f.admin("GET", base, ""); got.Code != 200 || strings.Contains(got.Body.String(), `"remote"`) || !strings.Contains(got.Body.String(), `"available"`) {
		t.Fatal(got.Body)
	}
	for _, route := range []struct{ method, path string }{{"POST", "/remote/invoke"}, {"POST", "/remote/invoke-async"}, {"DELETE", "/remote"}, {"POST", ""}} {
		res := f.admin(route.method, base+route.path, deploy("remote"))
		expectStatus(t, res, 403, "explicit deny on unmanaged function")
	}
	if mutations.Load() != before {
		t.Fatal("unmanaged denial reached runtime")
	}
}

func TestFunctionNameLookupFailsClosed(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "functions")
	t.Setenv("KIONGA_RUNTIME", "compose")
	for _, body := range []string{"null", "[{}]", "private-error"} {
		t.Run(body, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Error("mutation attempted after an inconclusive lookup")
				}
				if body == "private-error" {
					w.WriteHeader(http.StatusBadGateway)
				}
				_, _ = w.Write([]byte(body))
			}))
			defer provider.Close()
			t.Setenv("OPENFAAS_URL", provider.URL)
			response := f.user("POST", "/api/v1/functions", fmt.Sprintf(`{"name":"check","project_id":%q,"image":"new:1"}`, f.p1))
			expectStatus(t, response, 503, "inconclusive provider lookup")
			if strings.Contains(response.Body.String(), "private-error") || len(f.repo.Functions()) != 0 {
				t.Fatal(response.Body)
			}
		})
	}
}
