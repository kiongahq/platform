package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/rag"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// limitsFixture has one of everything in the demo project, so whether a
// person may use it depends on the person alone.
type limitsFixture struct {
	t                                         *testing.T
	repo                                      *store.Store
	handler                                   http.Handler
	model, agent, definition, run, connection string
}

const limitsPerson = "pat"

func newLimitsFixture(t *testing.T) *limitsFixture {
	t.Helper()
	repo := store.New()
	f := &limitsFixture{t: t, repo: repo}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	model, err := repo.RegisterModel(api.RegisterModelRequest{ProjectID: "prj-demo", Name: "churn", Version: "1", ArtifactURI: "models:/churn/1"}, "root")
	must(err)
	agent, err := repo.DeployAgent(api.DeployAgentRequest{ProjectID: "prj-demo", OwnerSubject: "root", Name: "helper", Version: "1", Image: "ghcr.io/acme/helper:1", GraphModule: "app.graph:graph"}, "root")
	must(err)
	_, err = repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: "prj-demo", Name: "score", Image: "ghcr.io/acme/score:1"}, "root", "root")
	must(err)
	definition, err := repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: "prj-demo", Name: "flow", Version: "1", ExecutionMode: "prefect", Jobs: []api.PipelineJob{{Name: "a", Kind: "container", Image: "busybox"}},
		Parameters: map[string]any{"a": 0}, Overridable: &api.Overridable{Parameters: []string{"a"}, Image: true, Resources: true}}, "root")
	must(err)
	run, err := repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: "prj-demo", Name: "train"}, "root")
	must(err)
	must(repo.AppendLogs([]api.LogEntry{{Timestamp: time.Now().UTC(), ProjectID: "prj-demo", PipelineID: "train", RunID: run.ID, Source: "pipeline", Severity: "info", Message: "needle"}}))
	_, err = repo.ApplyFeatureView(api.ApplyFeatureViewRequest{Name: "customers", Entity: "customer", Fields: []api.FeatureField{{Name: "total", Type: "float"}}, Source: "s3://bucket/data.parquet", TTLSeconds: 60}, "root")
	must(err)
	connection, err := repo.CreateConnection(api.CreateConnectionRequest{Name: "tracking", Type: "mlflow", Endpoint: "http://127.0.0.1:1", SecretRef: "env:KIONGA_PLATFORM_SECRET_TRACKING"}, "root")
	must(err)
	_, err = store.UpdateDoc(repo, store.StorageConnectionKind, "lake", func(api.StorageConnection, bool) (api.StorageConnection, error) {
		return api.StorageConnection{ID: "lake", Name: "Lake", Endpoint: "http://127.0.0.1:1", Bucket: "finance-private", AllowedProjects: []string{"prj-demo"}}, nil
	}, "test", "root")
	must(err)
	_, err = store.UpdateDoc(repo, ragBaseKind, "local-a", func(knowledgeBase, bool) (knowledgeBase, error) {
		return knowledgeBase{ID: "local-a", Name: "A", ProjectID: "prj-demo", Backend: "local"}, nil
	}, "test", "root")
	must(err)
	_, err = store.UpdateDoc(repo, ragKind, "docs", func(ragDocument, bool) (ragDocument, error) {
		settings := rag.Defaults()
		settings.Mode = "model"
		return ragDocument{ID: "docs", ragConfig: ragConfig{Name: "Docs", ProjectID: "prj-demo", Bases: []string{"local-a"}, Settings: settings, Revision: 1}}, nil
	}, "test", "root")
	must(err)
	_, err = repo.UpsertUserAccess("other", api.UpsertUserAccessRequest{Role: auth.RoleViewer}, "root")
	must(err)
	f.model, f.agent, f.definition, f.run, f.connection = model.ID, agent.ID, definition.ID, run.ID, connection.ID
	static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
	f.handler = New(repo, static)
	return f
}

func (f *limitsFixture) call(subject, role, method, path, body string) *httptest.ResponseRecorder {
	request := newTestRequest(method, path, strings.NewReader(body))
	request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: subject, Roles: []string{role}, Credential: auth.CredentialSSOSession}))
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func (f *limitsFixture) explain(caller, role, about, action, resource string) (accessAnswer, policy.Decision) {
	f.t.Helper()
	return f.explainUnder(nil, caller, role, about, action, resource)
}

// explainUnder asks with simulated conditions: ip, at or resource_profile.
func (f *limitsFixture) explainUnder(conditions url.Values, caller, role, about, action, resource string) (accessAnswer, policy.Decision) {
	f.t.Helper()
	query := url.Values{"action": {action}, "resource": {resource}}
	maps.Copy(query, conditions)
	if about != caller {
		query.Set("principal", about)
	}
	response := f.call(caller, role, http.MethodGet, "/api/v1/iam/explain?"+query.Encode(), "")
	if response.Code != http.StatusOK {
		f.t.Fatalf("explain %s on %s = %d: %s", action, resource, response.Code, response.Body.String())
	}
	value := decodeBody[struct {
		Decision policy.Decision `json:"decision"`
		Access   accessAnswer    `json:"access"`
	}](f.t, response)
	return value.Access, value.Decision
}

func (f *limitsFixture) attach(subject string, effect policy.Effect, actions ...string) {
	f.t.Helper()
	f.attachAll(subject, []policy.Statement{{Sid: "Extra", Effect: effect, Actions: actions, Resources: []string{"*"}}})
}

func (f *limitsFixture) attachAll(subject string, statements []policy.Statement) {
	f.t.Helper()
	p := policy.Policy{ID: "extra", Name: "Extra", Statements: statements}
	if _, err := store.CreatePolicy(f.repo, p, "root"); err != nil {
		f.t.Fatal(err)
	}
	if _, err := store.Attach(f.repo, "extra", store.PrincipalUser, subject, "root"); err != nil {
		f.t.Fatal(err)
	}
}

// limitsRequest is the real request for one route of the simulator. seen is
// text that only an allowed answer has, for routes that leave out what the
// person may not see instead of refusing.
type limitsRequest struct{ method, path, body, seen string }

// limitsDone is what the real route answers once every access check has
// passed, where that is not 200: the status and, for an error of the runtime
// behind the route, its code.
var limitsDone = map[string]string{
	"agent:Deploy, Deploy an agent":                           "202",
	"dataset:Import, Add files to a dataset":                  "415 unsupported_media_type", // the file is looked at last
	"feature:Write, Apply a feature view":                     "201",
	"function:Delete, Delete a function":                      "204",
	"function:Deploy, Deploy a function":                      "202",
	"model:Deploy, Deploy a model":                            "409 not_configured",
	"model:Predict, Model inference":                          "409 not_serving",
	"model:Register, Register a model":                        "201",
	"pipeline:OverrideImage, Start a run with overrides":      "202",
	"pipeline:OverrideParameters, Start a run with overrides": "202",
	"pipeline:OverrideResources, Start a run with overrides":  "202",
	"pipeline:Run, Retry a run":                               "202",
	"pipeline:Run, Start a run":                               "202",
	"policy:Attach, Access administration":                    "201",
	"policy:Write, Access administration":                     "201",
	"project:Create, New project":                             "201",
	"rag:UseKnowledge, Use a base in a RAG":                   "201",
	"storage:List, Registered store Lake":                     "503 connection_unavailable",
	"storage:Read, Registered store Lake":                     "503 connection_unavailable",
}

// allowed reads the answer of the real route. An answer that is neither the
// expected one nor a refusal says nothing about access, so it is an error.
func (r limitsRequest) allowed(done string, response *httptest.ResponseRecorder) (bool, error) {
	if response.Code == http.StatusForbidden || response.Code == http.StatusNotFound {
		return false, nil
	}
	got := strconv.Itoa(response.Code)
	if response.Code >= 400 {
		var failure struct{ Error string }
		if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
			return false, err
		}
		got += " " + failure.Error
	}
	if done == "" {
		done = "200"
	}
	if got != done {
		return false, fmt.Errorf("answers %q, which is neither %q nor a refusal", got, done)
	}
	return r.seen == "" || strings.Contains(response.Body.String(), r.seen), nil
}

var limitsServices = []string{"overview", "projects", "pipelines", "models", "agents", "functions", "storage", "langflow", "catalog", "features", "workbench", "ide"}

// The simulator and the real routes give the same answer, for every action in
// the catalog and every kind of person, with and without a policy that allows
// everything.
func TestSimulatorAnswersLikeTheRoutes(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"objects":[]}`))
	}))
	defer proxy.Close()
	functions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer functions.Close()
	for key, value := range map[string]string{
		"STORAGE_PROXY_URL": proxy.URL, "OIDC_ISSUER": "", "OPENFAAS_URL": functions.URL, "AGENT_RUNTIME_URL": proxy.URL, "PREFECT_API_URL": proxy.URL, "MLFLOW_URL": "",
		"KIONGA_WORKSPACE_NAMESPACE": "", "KIONGA_ENVIRONMENT": "", "KIONGA_LOCAL_USERNAME": "", "KIONGA_LOCAL_LOGIN": "",
		"KIONGA_JUPYTER_UPSTREAM": "http://127.0.0.1:1/{subject}", "KIONGA_IDE_UPSTREAM": "http://127.0.0.1:1/{subject}", "KIONGA_LANGFLOW_UPSTREAM": "http://127.0.0.1:1/{subject}",
	} {
		t.Setenv(key, value)
	}
	const get, post, put, del = http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete
	submit := func(overrides string) string {
		return `{"project_id":"prj-demo","name":"train"` + overrides + `}`
	}
	override := func(field string) func(*limitsFixture) (string, map[string]limitsRequest) {
		return func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.PipelineResource("prj-demo", f.definition), map[string]limitsRequest{"Start a run with overrides": {post, "/api/v1/pipelines/submit", submit(`,"definition_id":"` + f.definition + `","overrides":` + field), ""}}
		}
	}
	model := func(name, action, body string) func(*limitsFixture) (string, map[string]limitsRequest) {
		return func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.ModelResource("prj-demo", f.model), map[string]limitsRequest{name: {post, "/api/v1/models/" + f.model + action, body, ""}}
		}
	}
	ragBody := `{"name":"Docs","project_id":"prj-demo","knowledge_base_ids":["local-a"],"settings":` + mustJSON(t, rag.Defaults()) + `,"revision":`
	ragCase := func(name, method, path, body string) func(*limitsFixture) (string, map[string]limitsRequest) {
		return func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.RAGResource("prj-demo", "docs"), map[string]limitsRequest{name: {method, "/api/v1/rags/docs" + path, body, ""}}
		}
	}
	storage := func(path string, registered string) func(*limitsFixture) (string, map[string]limitsRequest) {
		return func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.BucketResource("finance-private"), map[string]limitsRequest{
				"Storage page":          {get, "/api/v1/storage/" + path + "?bucket=finance-private&key=a", "", ""},
				"Registered store Lake": {get, "/api/v1/registered-storage/lake/" + registered, "", ""},
			}
		}
	}
	admin := func(resource, method, path, body string) func(*limitsFixture) (string, map[string]limitsRequest) {
		return func(*limitsFixture) (string, map[string]limitsRequest) {
			return resource, map[string]limitsRequest{"Access administration": {method, path, body, ""}}
		}
	}
	const grant = `{"id":"more","name":"More","statements":[{"sid":"A","effect":"allow","actions":["catalog:Read"],"resources":["*"]}]}`
	cases := map[string]func(*limitsFixture) (string, map[string]limitsRequest){
		policy.ProjectRead: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.ProjectResource("prj-demo"), map[string]limitsRequest{"Project": {get, "/api/v1/projects/prj-demo", "", ""}}
		},
		policy.ProjectCreate: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.ProjectResource("prj-demo"), map[string]limitsRequest{"New project": {post, "/api/v1/projects", `{"name":"Another","template":"none","requested_profile":"custom"}`, ""}}
		},
		policy.PipelineRead: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.PipelineResource("prj-demo", f.definition), map[string]limitsRequest{"Pipeline": {get, "/api/v1/pipelines/definitions/" + f.definition, "", ""}}
		},
		policy.PipelineWrite: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.PipelineResource("prj-demo", f.definition), map[string]limitsRequest{"Save a pipeline": {put, "/api/v1/pipelines/definitions/" + f.definition,
				`{"project_id":"prj-demo","name":"flow","version":"2","execution_mode":"prefect","jobs":[{"name":"a","kind":"container","image":"busybox","resources":{"cpu":"0","memory":"0"}}]}`, ""}}
		},
		policy.PipelineRun: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.PipelineResource("prj-demo", "train"), map[string]limitsRequest{
				"Start a run":  {post, "/api/v1/pipelines/submit", submit(""), ""},
				"Retry a run":  {post, "/api/v1/pipelines/runs/" + f.run + "/retry", "", ""},
				"Cancel a run": {post, "/api/v1/pipelines/runs/" + f.run + "/cancel", "", ""},
			}
		},
		policy.PipelineOverrideParameters: override(`{"parameters":{"a":1}}`),
		policy.PipelineOverrideResources:  override(`{"nodes":{"a":{"resources":{"cpu":"1"}}}}`),
		policy.PipelineOverrideImage:      override(`{"nodes":{"a":{"image":"busybox@sha256:` + strings.Repeat("0", 64) + `"}}}`),
		policy.LogsRead: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.PipelineResource("prj-demo", "train"), map[string]limitsRequest{
				"Run details": {get, "/api/v1/pipelines/runs/" + f.run, "", `"logs":[`},
				"Log search":  {get, "/api/v1/logs?project_id=prj-demo", "", "needle"},
			}
		},
		policy.ModelRead: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.ModelResource("prj-demo", f.model), map[string]limitsRequest{"Models": {get, "/api/v1/models", "", f.model}}
		},
		policy.ModelRegister: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.ModelResource("prj-demo", f.model), map[string]limitsRequest{"Register a model": {post, "/api/v1/models", `{"project_id":"prj-demo","name":"next","version":"1","artifact_uri":"models:/next/1"}`, ""}}
		},
		policy.ModelPromote: model("Promote a model", "/promote", `{"stage":"staging"}`),
		policy.ModelDeploy:  model("Deploy a model", "/deploy", `{}`),
		policy.ModelPredict: model("Model inference", "/predict", `{}`),
		policy.AgentRead: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.AgentResource("prj-demo", f.agent), map[string]limitsRequest{"Agents": {get, "/api/v1/agents", "", f.agent}}
		},
		policy.AgentDeploy: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.AgentResource("prj-demo", f.agent), map[string]limitsRequest{"Deploy an agent": {post, "/api/v1/agents",
				`{"project_id":"prj-demo","name":"small","version":"1","image":"ghcr.io/acme/small:1","graph_module":"app.graph:graph","llm_backend":"mock","tools":[],"resources":{"cpu":"100m","memory":"64Mi"}}`, ""}}
		},
		policy.AgentTraffic: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.AgentResource("prj-demo", f.agent), map[string]limitsRequest{"Agent traffic": {put, "/api/v1/agents/" + f.agent + "/traffic", `{"canary_weight":10}`, ""}}
		},
		policy.AgentInvoke: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.AgentResource("prj-demo", f.agent), map[string]limitsRequest{"Invoke an agent": {post, "/api/v1/agents/" + f.agent + "/invoke", `{"message":"hello"}`, ""}}
		},
		policy.FunctionRead: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.FunctionResource("prj-demo", "score"), map[string]limitsRequest{"Functions": {get, "/api/v1/functions", "", "score"}}
		},
		policy.FunctionDeploy: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.FunctionResource("prj-demo", "fresh"), map[string]limitsRequest{"Deploy a function": {post, "/api/v1/functions", `{"project_id":"prj-demo","name":"fresh","image":"ghcr.io/acme/fresh:1"}`, ""}}
		},
		policy.FunctionDelete: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.FunctionResource("prj-demo", "score"), map[string]limitsRequest{"Delete a function": {del, "/api/v1/functions/score", "", ""}}
		},
		policy.FunctionInvoke: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.FunctionResource("prj-demo", "score"), map[string]limitsRequest{"Invoke a function": {post, "/api/v1/functions/score/invoke", `{}`, ""}}
		},
		policy.RAGRead:     ragCase("RAG", get, "", ""),
		policy.RAGWrite:    ragCase("Change a RAG", put, "", ragBody+`1}`),
		policy.RAGQuery:    ragCase("Preview evidence", post, "/preview", `{"question":"What is churn?"}`),
		policy.RAGGenerate: ragCase("Answer with a model", post, "/query", `{"question":"What is churn?"}`),
		policy.RAGUseKnowledge: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.KnowledgeResource("prj-demo", "local-a"), map[string]limitsRequest{"Use a base in a RAG": {post, "/api/v1/rags", ragBody + `0}`, ""}}
		},
		policy.StorageList: storage("objects", "objects"),
		policy.StorageRead: storage("object", "object?key=a"),
		policy.DatasetImport: func(f *limitsFixture) (string, map[string]limitsRequest) {
			if _, err := store.UpdateDoc(f.repo, datasetKind, "ds-orders", func(projectDataset, bool) (projectDataset, error) {
				return projectDataset{ID: "ds-orders", ProjectID: "prj-demo", Name: "Orders", Bucket: "finance-private", Prefix: "orders/"}, nil
			}, "test", "root"); err != nil {
				f.t.Fatal(err)
			}
			return policy.DatasetBucketResource("prj-demo", "finance-private"), map[string]limitsRequest{"Add files to a dataset": {post, "/api/v1/datasets/ds-orders/files?name=a.csv", "id\n1\n", ""}}
		},
		policy.CatalogRead: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.CatalogResource("model", "churn"), map[string]limitsRequest{"Catalog": {get, "/api/v1/catalog", "", `"churn"`}}
		},
		policy.WorkspaceOpen: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.WorkspaceResource("", "*"), map[string]limitsRequest{
				"Open workbench": {post, "/api/v1/workspaces/workbench/launch", `{}`, ""},
				"Open ide":       {post, "/api/v1/workspaces/ide/launch", `{}`, ""},
				"Open langflow":  {post, "/api/v1/langflow-workspaces/local/launch", `{}`, ""},
			}
		},
		policy.FeatureRead: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.FeatureResource("customers"), map[string]limitsRequest{"Features": {get, "/api/v1/features", "", "customers"}}
		},
		policy.FeatureWrite: func(*limitsFixture) (string, map[string]limitsRequest) {
			return policy.FeatureResource("orders"), map[string]limitsRequest{"Apply a feature view": {post, "/api/v1/features", `{"name":"orders","entity":"order","fields":[{"name":"total","type":"float"}],"source":"s3://bucket/o.parquet","ttl_seconds":60}`, ""}}
		},
		policy.InfraProvision: func(f *limitsFixture) (string, map[string]limitsRequest) {
			return policy.ConnectionResource(f.connection), map[string]limitsRequest{"Change a connection": {post, "/api/v1/connections/" + f.connection + "/test", "", ""}}
		},
		policy.PolicyRead:   admin(policy.PolicyResource("kionga-user"), get, "/api/v1/admin/iam/policies/kionga-user", ""),
		policy.PolicyWrite:  admin(policy.PolicyResource("more"), post, "/api/v1/admin/iam/policies", grant),
		policy.PolicyAttach: admin(policy.PolicyResource("spare"), post, "/api/v1/admin/iam/attachments", `{"policy_id":"spare","principal_type":"user","principal_id":"other"}`),
		policy.UserManage:   admin(policy.UserResource("other"), put, "/api/v1/admin/users/other", `{"role":"viewer"}`),
	}
	for _, info := range policy.Catalog() {
		if _, ok := cases[info.Action]; !ok && !slices.Contains([]string{policy.SecretRead, policy.BlogWrite, policy.BlogPublish}, info.Action) {
			t.Errorf("%s is not compared with its route", info.Action)
		}
	}

	full := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"},
		Storage: api.StorageGrant{SizeGB: 10, Buckets: []string{"finance-private"}},
		Compute: api.ComputeGrant{Profile: "custom", VCPUs: 8, MemoryGB: 32, MaxVMs: 5, MaxProjects: 5, MaxRuns: 5, MaxFunctions: 5}}
	person := func(change func(*api.UpsertUserAccessRequest)) api.UpsertUserAccessRequest {
		value := full
		change(&value)
		return value
	}
	role := func(name string) api.UpsertUserAccessRequest {
		return person(func(r *api.UpsertUserAccessRequest) { r.Role, r.ProjectIDs = name, nil })
	}
	people := map[string]api.UpsertUserAccessRequest{
		"everything granted": full,
		"no storage service, no buckets": person(func(r *api.UpsertUserAccessRequest) {
			r.Services = []string{"overview", "projects", "pipelines", "models", "agents", "langflow", "catalog"}
			r.Storage = api.StorageGrant{SizeGB: 10}
		}),
		"no buckets":          person(func(r *api.UpsertUserAccessRequest) { r.Storage = api.StorageGrant{SizeGB: 10} }),
		"no storage capacity": person(func(r *api.UpsertUserAccessRequest) { r.Storage.SizeGB = 0 }),
		"no project":          person(func(r *api.UpsertUserAccessRequest) { r.ProjectIDs = nil }),
		"no services":         person(func(r *api.UpsertUserAccessRequest) { r.Services = nil }),
		"no quotas":           person(func(r *api.UpsertUserAccessRequest) { r.Compute = api.ComputeGrant{Profile: "custom"} }),
		"suspended":           person(func(r *api.UpsertUserAccessRequest) { r.Disabled = true }),
		"viewer":              role(auth.RoleViewer),
		"engineer":            role(auth.RoleEngineer),
		"engineer elsewhere": person(func(r *api.UpsertUserAccessRequest) {
			r.Role, r.ProjectIDs = auth.RoleEngineer, []string{"prj-other"}
		}),
		"operator": role(auth.RoleOperator),
		"admin":    role(auth.RoleAdmin),
	}
	outcomes, reached := map[string]int{}, map[string]bool{}
	for name, access := range people {
		for _, extra := range []string{"", "everything", "no reads", "not the resource asked about"} {
			label := name
			if extra != "" {
				label += ", policy: " + extra
			}
			t.Run(label, func(t *testing.T) {
				prepare := func() *limitsFixture {
					f := newLimitsFixture(t)
					if _, err := f.repo.UpsertUserAccess(limitsPerson, access, "root"); err != nil {
						t.Fatal(err)
					}
					if _, err := store.CreatePolicy(f.repo, policy.Policy{ID: "spare", Name: "Spare", Statements: []policy.Statement{{Sid: "A", Effect: policy.Allow, Actions: []string{policy.CatalogRead}, Resources: []string{"*"}}}}, "root"); err != nil {
						t.Fatal(err)
					}
					switch extra {
					case "everything":
						f.attach(limitsPerson, policy.Allow, "*")
					case "no reads":
						f.attach(limitsPerson, policy.Deny, policy.PipelineRead, policy.RAGRead)
					case "not the resource asked about":
						statements := []policy.Statement{}
						for action, build := range cases {
							resource, _ := build(f)
							statements = append(statements, policy.Statement{Sid: "S" + strconv.Itoa(len(statements)), Effect: policy.Deny, Actions: []string{action}, Resources: []string{resource}})
						}
						f.attachAll(limitsPerson, statements)
					}
					return f
				}
				asked := prepare()
				for action, build := range cases {
					resource, requests := build(asked)
					answer, _ := asked.explain("root", auth.RoleAdmin, limitsPerson, action, resource)
					outcomes[answer.Outcome]++
					if len(answer.Routes) != len(requests) {
						t.Errorf("%s: %d routes, want %d: %+v", action, len(answer.Routes), len(requests), answer.Routes)
					}
					open := 0
					for _, route := range answer.Routes {
						fresh := prepare()
						_, requests := build(fresh)
						request, ok := requests[route.Name]
						if !ok {
							t.Errorf("%s: the route %q is not compared", action, route.Name)
							continue
						}
						response := fresh.call(limitsPerson, auth.RoleUser, request.method, request.path, request.body)
						real, err := request.allowed(limitsDone[action+", "+route.Name], response)
						if err != nil {
							t.Errorf("%s, %s: %s %s %v: %.300s", action, route.Name, request.method, request.path, err, response.Body.String())
							continue
						}
						if real {
							reached[action+", "+route.Name] = true
						}
						if real != route.Allowed {
							t.Errorf("%s, %s: the simulator says %v, %s %s answers %d: %.200s\n%+v", action, route.Name, route.Allowed, request.method, request.path, response.Code, response.Body.String(), route.Limits)
						}
						if route.Allowed {
							open++
						}
						for _, limit := range route.Limits {
							if limit.Name == "" || limit.Reason == "" {
								t.Errorf("%s, %s: a limit without a name or a reason: %+v", action, route.Name, limit)
							}
						}
					}
					if (answer.Outcome == outcomeAllowed) != (open == len(answer.Routes)) || (answer.Outcome == outcomePartly) != (open > 0 && open < len(answer.Routes)) || answer.Summary == "" {
						t.Errorf("%s: outcome %q with %d of %d routes open: %s", action, answer.Outcome, open, len(answer.Routes), answer.Summary)
					}
				}
			})
		}
	}
	// A path or body with a mistake in it could be refused for everyone.
	for action, build := range cases {
		_, requests := build(newLimitsFixture(t))
		for name := range requests {
			if !reached[action+", "+name] {
				t.Errorf("%s, %s: nobody got through, so a refusal proves nothing", action, name)
			}
		}
	}
	for _, outcome := range []string{outcomeAllowed, outcomeDenied, outcomeLimited, outcomePartly} {
		if outcomes[outcome] == 0 {
			t.Errorf("no case ended with %q: %v", outcome, outcomes)
		}
	}
}

// The reported case: the policy allows every bucket, the Storage page serves
// granted buckets only. The decision stays, and the answer names the limits.
func TestSimulatorNamesTheLimitThatRefuses(t *testing.T) {
	f := newLimitsFixture(t)
	if _, err := f.repo.UpsertUserAccess(limitsPerson, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: []string{"overview", "projects", "pipelines", "models", "agents", "langflow", "catalog"}, Storage: api.StorageGrant{SizeGB: 10}}, "root"); err != nil {
		t.Fatal(err)
	}
	answer, decision := f.explain("root", auth.RoleAdmin, limitsPerson, policy.StorageRead, policy.BucketResource("finance-private"))
	if !decision.Allowed {
		t.Errorf("the policy decision changed: %+v", decision)
	}
	if answer.Outcome != outcomeLimited || !strings.Contains(answer.Summary, "The storage service is not assigned.") || !strings.Contains(answer.Summary, "finance-private is not in this person's granted buckets") {
		t.Errorf("answer: %+v", answer)
	}
	for _, action := range []string{policy.BlogWrite, policy.SecretRead} {
		if answer, _ := f.explain("root", auth.RoleAdmin, limitsPerson, action, "*"); answer.Outcome != outcomeNotEnforced || answer.Summary == "" {
			t.Errorf("%s: %+v", action, answer)
		}
	}
}

// Asking about oneself does not reveal a registered store that the real list
// hides, or a function in another project, and asking about others still needs an administrator.
func TestSimulatorDoesNotRevealWhatIsHidden(t *testing.T) {
	f := newLimitsFixture(t)
	access := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: []string{"langflow"}}
	save := func() {
		t.Helper()
		if _, err := f.repo.UpsertUserAccess(limitsPerson, access, "root"); err != nil {
			t.Fatal(err)
		}
	}
	save()
	ask := func() string {
		response := f.call(limitsPerson, auth.RoleUser, http.MethodGet, "/api/v1/iam/explain?action=storage:Read&resource="+url.QueryEscape(policy.BucketResource("finance-private")), "")
		if response.Code != http.StatusOK {
			t.Fatalf("explain = %d: %s", response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	if body := ask(); strings.Contains(body, "Lake") || strings.Contains(body, "/lake/") {
		t.Errorf("a hidden store is named: %s", body)
	}
	access.ProjectIDs = []string{"prj-demo"}
	save()
	if body := ask(); !strings.Contains(body, "Lake") {
		t.Errorf("a store the person can open is missing: %s", body)
	}
	access.ProjectIDs = nil
	save()
	deploy := func(function string) string {
		answer, _ := f.explain(limitsPerson, auth.RoleUser, limitsPerson, policy.FunctionDeploy, policy.FunctionResource("prj-demo", function))
		return strings.ReplaceAll(mustJSON(t, answer), function, "NAME")
	}
	if known, unknown := deploy("score"), deploy("nothing"); known != unknown {
		t.Errorf("the answer tells that a function exists in another project:\n%s\n%s", known, unknown)
	}
	if response := f.call(limitsPerson, auth.RoleUser, http.MethodGet, "/api/v1/iam/explain?principal=root&action=storage:Read&resource=*", ""); response.Code != http.StatusForbidden {
		t.Errorf("a user explains another person's access: %d", response.Code)
	}
}

// Registering a model and deploying an agent ask about any model or agent of
// the project, and creating a project about any project. A grant on one of
// them does not open the route, whatever the policies say about that one.
func TestSimulatorAsksAboutTheResourceOfTheRoute(t *testing.T) {
	f := newLimitsFixture(t)
	s := &Server{store: f.repo}
	for action, resources := range map[string][2]string{
		policy.ModelRegister: {policy.ModelResource("prj-demo", "mdl-1"), policy.ModelResource("prj-demo", "*")},
		policy.AgentDeploy:   {policy.AgentResource("prj-demo", "agt-1"), policy.AgentResource("prj-demo", "*")},
		policy.ProjectCreate: {policy.ProjectResource("prj-demo"), policy.ProjectResource("*")},
	} {
		asked, used := resources[0], resources[1]
		// An engineer passes every limit; only the policies differ.
		person := newAuthorizer(f.repo, auth.Principal{Subject: limitsPerson, Roles: []string{auth.RoleEngineer}}, policy.Context{})
		root := newAuthorizer(f.repo, auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}, policy.Context{})
		answer := func(granted, about string) accessAnswer {
			person.bindings = []policy.Binding{{Source: "user:pat", Policy: policy.Policy{ID: "one", Name: "One", Statements: []policy.Statement{{Sid: "One", Effect: policy.Allow, Actions: []string{action}, Resources: []string{granted}}}}}}
			return s.answerAccess(root, person, action, about, person.check(action, about))
		}
		one := answer(asked, asked)
		if one.Outcome != outcomeLimited || one.Routes[0].Allowed || one.Routes[0].Resource != used || !strings.Contains(one.Note, used) || !strings.Contains(one.Summary, "the route needs more") {
			t.Errorf("%s with a grant on %s alone: %+v", action, asked, one)
		}
		if all := answer(used, used); all.Outcome != outcomeAllowed || !all.Routes[0].Allowed || all.Note != "" {
			t.Errorf("%s with a grant on %s: %+v", action, used, all)
		}
		if all := answer(used, asked); all.Outcome != outcomeAllowed || all.Routes[0].Resource != used {
			t.Errorf("%s on %s with a grant on %s: %+v", action, asked, used, all)
		}
	}
}

// For someone the catalog hides an item from, the simulator gives the same
// answer whether the item exists or not.
func TestSimulatorDoesNotTellWhatTheCatalogHides(t *testing.T) {
	const missing = "zzzz"
	same := func(t *testing.T, f *limitsFixture, caller, role, about, action, known, unknown, name string) accessAnswer {
		t.Helper()
		answer, decision := f.explain(caller, role, about, action, known)
		other, otherDecision := f.explain(caller, role, about, action, unknown)
		blank := func(name string, values ...any) string {
			return strings.ReplaceAll(mustJSON(t, values), name, "NAME")
		}
		if got, want := blank(name, answer, decision), blank(missing, other, otherDecision); got != want {
			t.Errorf("the answers differ:\n%s\n%s", got, want)
		}
		return answer
	}
	everything := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"}, Compute: api.ComputeGrant{Profile: "custom", MaxFunctions: 1}}
	churn, unknown := policy.CatalogResource("model", "churn"), policy.CatalogResource("model", missing)
	setup := func(t *testing.T, access api.UpsertUserAccessRequest, deny ...string) *limitsFixture {
		f := newLimitsFixture(t)
		if _, err := f.repo.UpsertUserAccess(limitsPerson, access, "root"); err != nil {
			t.Fatal(err)
		}
		if len(deny) > 0 {
			f.attach(limitsPerson, policy.Deny, deny...)
		}
		return f
	}
	t.Run("the policies deny the catalog", func(t *testing.T) {
		f := setup(t, everything, policy.CatalogRead)
		if answer := same(t, f, limitsPerson, auth.RoleUser, limitsPerson, policy.CatalogRead, churn, unknown, "churn"); answer.Outcome != outcomeDenied {
			t.Errorf("outcome %q", answer.Outcome)
		}
	})
	t.Run("the catalog can be read", func(t *testing.T) {
		f := setup(t, everything)
		if answer, _ := f.explain(limitsPerson, auth.RoleUser, limitsPerson, policy.CatalogRead, churn); answer.Outcome != outcomeAllowed {
			t.Errorf("an item of the person's own catalog: %+v", answer)
		}
		if answer, _ := f.explain(limitsPerson, auth.RoleUser, limitsPerson, policy.CatalogRead, unknown); answer.Outcome != outcomeLimited {
			t.Errorf("an item that does not exist: %+v", answer)
		}
	})
	t.Run("the policies deny deploying functions", func(t *testing.T) {
		same(t, setup(t, everything, policy.FunctionDeploy), limitsPerson, auth.RoleUser, limitsPerson, policy.FunctionDeploy,
			policy.FunctionResource("prj-demo", "score"), policy.FunctionResource("prj-demo", missing), "score")
	})
	// Someone who may explain other people's access, but is no administrator,
	// does not learn more about the catalog than their own shows.
	t.Run("asking about somebody else", func(t *testing.T) {
		f := setup(t, everything)
		if _, err := f.repo.UpsertUserAccess("helpdesk", api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: []string{"overview", "catalog"}}, "root"); err != nil {
			t.Fatal(err)
		}
		f.attach("helpdesk", policy.Allow, policy.PolicyRead)
		same(t, f, "helpdesk", auth.RoleUser, limitsPerson, policy.CatalogRead, churn, unknown, "churn")
		same(t, f, "helpdesk", auth.RoleUser, limitsPerson, policy.FunctionDeploy, policy.FunctionResource("prj-demo", "score"), policy.FunctionResource("prj-demo", missing), "score")
		if answer, _ := f.explain("root", auth.RoleAdmin, limitsPerson, policy.CatalogRead, churn); answer.Outcome != outcomeAllowed {
			t.Errorf("an administrator is not told: %+v", answer)
		}
	})
}

// What the caller is told goes by their real request. A question about another
// address or time, about oneself too, must not open the view that the policies
// close for the caller here and now.
func TestSimulatorShowsOnlyWhatTheCallerSeesNow(t *testing.T) {
	const missing, person = "zzzz", limitsPerson
	hour := time.Now().UTC().Hour()
	later := time.Now().UTC().Add(6 * time.Hour).Format(time.RFC3339)
	access := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"}, Compute: api.ComputeGrant{Profile: "custom"}}
	churn := func(name string) string { return policy.CatalogResource("model", name) }
	score := func(name string) string { return policy.FunctionResource("prj-demo", name) }
	everyone := []string{person, "helpdesk", "root"}
	for name, test := range map[string]struct {
		conditions *policy.Conditions // under which the reads are denied
		simulated  url.Values
		askers     []string // for whom these conditions hold
	}{
		"another address": {&policy.Conditions{IPCIDR: []string{"192.0.2.0/24"}}, url.Values{"ip": {"10.0.0.1"}}, everyone},
		"another time":    {&policy.Conditions{UTCHours: &policy.HourWindow{Start: hour, End: (hour + 2) % 24}}, url.Values{"at": {later}}, everyone},
		// An administrator has no resource profile of their own.
		"another profile": {&policy.Conditions{ResourceProfile: []string{"custom"}}, url.Values{"resource_profile": {"team"}}, []string{person, "helpdesk"}},
		"no condition":    {nil, nil, everyone},
	} {
		for _, asker := range []struct{ subject, role, about string }{{person, auth.RoleUser, person}, {"helpdesk", auth.RoleUser, person}, {"root", auth.RoleAdmin, person}, {"root", auth.RoleAdmin, "root"}} {
			if !slices.Contains(test.askers, asker.subject) {
				continue
			}
			for denied, resources := range map[string][]string{
				"everything": {"*"},
				"the names":  {churn("churn"), churn(missing), score("score"), score(missing)},
			} {
				t.Run(name+", "+asker.subject+" about "+asker.about+", denied "+denied, func(t *testing.T) {
					f := newLimitsFixture(t)
					for _, subject := range []string{person, "helpdesk"} {
						if _, err := f.repo.UpsertUserAccess(subject, access, "root"); err != nil {
							t.Fatal(err)
						}
					}
					statements := []policy.Statement{{Sid: "Hide", Effect: policy.Deny, Actions: []string{policy.CatalogRead, policy.FunctionRead}, Resources: resources, Conditions: test.conditions}}
					if asker.subject == "helpdesk" {
						statements = append(statements, policy.Statement{Sid: "Ask", Effect: policy.Allow, Actions: []string{policy.PolicyRead}, Resources: []string{"*"}})
					}
					f.attachAll(asker.subject, statements)
					for action, resource := range map[string]func(string) string{policy.CatalogRead: churn, policy.FunctionDeploy: score} {
						existing := map[string]string{policy.CatalogRead: "churn", policy.FunctionDeploy: "score"}[action]
						said := func(name string) string {
							answer, decision := f.explainUnder(test.simulated, asker.subject, asker.role, asker.about, action, resource(name))
							if test.conditions != nil && !decision.Allowed {
								t.Errorf("the simulated conditions do not allow %s, so this shows nothing: %+v", action, decision)
							}
							return strings.ReplaceAll(mustJSON(t, []any{answer, decision}), name, "NAME")
						}
						if known, unknown := said(existing), said(missing); known != unknown {
							t.Errorf("%s tells what exists:\n%s\n%s", action, known, unknown)
						}
					}
				})
			}
		}
	}
	// A person who can see these things is told about them, also when they ask
	// about another address.
	t.Run("a real view", func(t *testing.T) {
		f := newLimitsFixture(t)
		if _, err := f.repo.UpsertUserAccess(person, access, "root"); err != nil {
			t.Fatal(err)
		}
		f.attachAll(person, []policy.Statement{{Sid: "Elsewhere", Effect: policy.Deny, Actions: []string{policy.CatalogRead}, Resources: []string{"*"}, Conditions: &policy.Conditions{IPCIDR: []string{"203.0.113.0/24"}}}})
		for address, allowed := range map[string]bool{"": true, "10.0.0.1": true, "203.0.113.7": false} {
			answer, _ := f.explainUnder(url.Values{"ip": {address}}, person, auth.RoleUser, person, policy.CatalogRead, churn("churn"))
			if (answer.Outcome == outcomeAllowed) != allowed {
				t.Errorf("their own item from %q: %+v", address, answer)
			}
		}
		// Without function capacity only a replacement passes the quota.
		if answer, _ := f.explain(person, auth.RoleUser, person, policy.FunctionDeploy, score("score")); answer.Outcome != outcomeAllowed || !strings.Contains(mustJSON(t, answer), "Replacing a function") {
			t.Errorf("replace a function they can see: %+v", answer)
		}
		if answer, _ := f.explain(person, auth.RoleUser, person, policy.FunctionDeploy, score(missing)); answer.Outcome != outcomeLimited {
			t.Errorf("a new function without capacity: %+v", answer)
		}
	})
	// The route decides too: someone without the service cannot open the list.
	t.Run("the service is not assigned", func(t *testing.T) {
		f := newLimitsFixture(t)
		narrow := access
		narrow.Services = []string{"overview"}
		for subject, grant := range map[string]api.UpsertUserAccessRequest{person: access, "helpdesk": narrow} {
			if _, err := f.repo.UpsertUserAccess(subject, grant, "root"); err != nil {
				t.Fatal(err)
			}
		}
		// The policies allow the reads, so only the route refuses them.
		f.attach("helpdesk", policy.Allow, policy.PolicyRead, policy.CatalogRead, policy.FunctionRead)
		for existing, resource := range map[string]func(string) string{"churn": churn, "score": score} {
			action := map[string]string{"churn": policy.CatalogRead, "score": policy.FunctionDeploy}[existing]
			known, _ := f.explain("helpdesk", auth.RoleUser, person, action, resource(existing))
			unknown, _ := f.explain("helpdesk", auth.RoleUser, person, action, resource(missing))
			if a, b := strings.ReplaceAll(mustJSON(t, known), existing, "NAME"), strings.ReplaceAll(mustJSON(t, unknown), missing, "NAME"); a != b {
				t.Errorf("%s tells what exists:\n%s\n%s", action, a, b)
			}
		}
	})
}

// One function, one store and one model are hidden from the person asking, by
// a denial that names them. Nothing about the same names is said when they are
// asked about as something else, which the policies do allow.
func TestSimulatorLooksUpOnlyWhatIsAskedAbout(t *testing.T) {
	const missing, person = "zzzz", limitsPerson
	f := newLimitsFixture(t)
	access := api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"}, Compute: api.ComputeGrant{Profile: "custom"}}
	for _, subject := range []string{person, "helpdesk"} {
		if _, err := f.repo.UpsertUserAccess(subject, access, "root"); err != nil {
			t.Fatal(err)
		}
	}
	f.attachAll("helpdesk", []policy.Statement{
		{Sid: "Ask", Effect: policy.Allow, Actions: []string{policy.PolicyRead}, Resources: []string{"*"}},
		{Sid: "Hide", Effect: policy.Deny, Actions: []string{policy.FunctionRead, policy.StorageList, policy.ModelRead}, Resources: []string{
			policy.FunctionResource("prj-demo", "score"), policy.BucketResource("finance-private"), policy.ModelResource("prj-demo", f.model)}},
	})
	if _, err := store.Attach(f.repo, "extra", store.PrincipalUser, "root", "root"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/functions", "/api/v1/catalog"} {
		if body := f.call("helpdesk", auth.RoleUser, http.MethodGet, path, "").Body.String(); strings.Contains(body, `"score"`) || strings.Contains(body, `"churn"`) {
			t.Fatalf("GET %s shows what this test hides: %s", path, body)
		}
	}
	builders := map[string]func(string) string{
		"function":         func(name string) string { return policy.FunctionResource("prj-demo", name) },
		"model":            func(name string) string { return policy.ModelResource("prj-demo", name) },
		"agent":            func(name string) string { return policy.AgentResource("prj-demo", name) },
		"pipeline":         func(name string) string { return policy.PipelineResource("prj-demo", name) },
		"deeper":           func(name string) string { return policy.FunctionResource("prj-demo", name) + "/" + name },
		"feature":          policy.FeatureResource,
		"bucket":           policy.BucketResource,
		"catalog":          func(name string) string { return policy.CatalogResource("model", name) },
		"connection/model": func(name string) string { return policy.ConnectionResource("model") + "/" + name },
	}
	for action, test := range map[string]struct{ kind, existing string }{
		policy.FunctionDeploy: {"function", "score"},
		policy.StorageRead:    {"bucket", "finance-private"},
		policy.StorageList:    {"bucket", "finance-private"},
		policy.CatalogRead:    {"catalog", "churn"},
	} {
		for _, caller := range []struct{ subject, role string }{{"helpdesk", auth.RoleUser}, {"root", auth.RoleAdmin}} {
			for kind, build := range builders {
				said := func(name string) (string, string) {
					answer, decision := f.explain(caller.subject, caller.role, person, action, build(name))
					return answer.Outcome, strings.ReplaceAll(mustJSON(t, []any{answer, decision}), name, "NAME")
				}
				outcome, known := said(test.existing)
				_, unknown := said(missing)
				if (outcome == outcomeNotEnforced) != (kind != test.kind) {
					t.Errorf("%s asks %s on a %s: outcome %q", caller.subject, action, kind, outcome)
				}
				// Administrators can list every store, whatever the policies say.
				if caller.role == auth.RoleAdmin && kind == "bucket" && test.kind == kind {
					if !strings.Contains(known, "Lake") {
						t.Errorf("an administrator is not told of a store they can list: %s", known)
					}
					continue
				}
				if known != unknown {
					t.Errorf("%s asks %s on a %s and learns what exists:\n%s\n%s", caller.subject, action, kind, known, unknown)
				}
			}
		}
	}
	// Somebody from whom the function is not hidden is still told.
	if answer, _ := f.explain(person, auth.RoleUser, person, policy.FunctionDeploy, builders["function"]("score")); !strings.Contains(mustJSON(t, answer), "Replacing a function") {
		t.Errorf("a function that the person can see: %+v", answer)
	}
}

// The policies can go by the tags of a project. The decision then tells that a
// project exists and what its tags are, so the tags count only for someone who
// can open the project on its own page now.
func TestSimulatorDoesNotTellTheTagsOfAHiddenProject(t *testing.T) {
	const person, missing = limitsPerson, "prj-zzzz"
	tagged := &policy.Conditions{ResourceTags: map[string]string{"owner": "root"}}
	here := &policy.Conditions{IPCIDR: []string{"192.0.2.0/24"}}
	on := func(effect policy.Effect, conditions *policy.Conditions, actions ...string) policy.Statement {
		return policy.Statement{Sid: "S" + strconv.Itoa(len(actions)) + string(effect), Effect: effect, Actions: actions, Resources: []string{"*"}, Conditions: conditions}
	}
	for name, test := range map[string]struct {
		statements []policy.Statement
		services   []string
		simulated  url.Values
		told       bool
	}{
		"denied by a tag":            {[]policy.Statement{on(policy.Deny, tagged, policy.PipelineRun)}, limitsServices, nil, false},
		"allowed by a tag":           {[]policy.Statement{on(policy.Allow, tagged, policy.PipelineRun)}, limitsServices, nil, false},
		"the project hidden by it":   {[]policy.Statement{on(policy.Allow, nil, "*"), on(policy.Deny, tagged, policy.ProjectRead, policy.PipelineRun)}, limitsServices, nil, false},
		"hidden from this address":   {[]policy.Statement{on(policy.Allow, nil, "*"), on(policy.Deny, here, policy.ProjectRead), on(policy.Deny, tagged, policy.PipelineRun, policy.LogsRead)}, limitsServices, url.Values{"ip": {"10.0.0.1"}}, false},
		"no projects service":        {[]policy.Statement{on(policy.Allow, nil, policy.ProjectRead), on(policy.Deny, tagged, policy.PipelineRun)}, []string{"overview"}, nil, false},
		"a project they can open":    {[]policy.Statement{on(policy.Allow, nil, policy.ProjectRead), on(policy.Deny, tagged, policy.PipelineRun)}, limitsServices, nil, true},
		"visible because of its tag": {[]policy.Statement{on(policy.Allow, tagged, policy.ProjectRead, policy.PipelineRun)}, limitsServices, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLimitsFixture(t)
			project, err := f.repo.CreateProject(api.CreateProjectRequest{Name: "Hidden", Template: "none", OwnerSubject: "root"}, "root")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.repo.UpsertUserAccess(person, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: test.services, ProjectIDs: []string{"prj-demo"}, Compute: api.ComputeGrant{Profile: "custom", MaxRuns: 1}}, "root"); err != nil {
				t.Fatal(err)
			}
			f.attachAll(person, test.statements)
			if code := f.call(person, auth.RoleUser, http.MethodGet, "/api/v1/projects/"+project.ID, "").Code; (code == http.StatusOK) != test.told {
				t.Fatalf("the project's own page = %d", code)
			}
			said := func(id string) (accessAnswer, string) {
				answer, decision := f.explainUnder(test.simulated, person, auth.RoleUser, person, policy.PipelineRun, policy.PipelineResource(id, "flow"))
				return answer, strings.ReplaceAll(mustJSON(t, []any{answer, decision}), id, "NAME")
			}
			answer, known := said(project.ID)
			if _, unknown := said(missing); (known != unknown) != test.told {
				t.Errorf("told apart is %v, want %v:\n%s\n%s", known != unknown, test.told, known, unknown)
			}
			if strings.Contains(answer.Note, "conditions on its tags") == test.told {
				t.Errorf("the note: %q", answer.Note)
			}
		})
	}
	// Without a condition on tags there is nothing to say about them.
	f := newLimitsFixture(t)
	if answer, _ := f.explain("root", auth.RoleAdmin, "root", policy.PipelineRun, policy.PipelineResource(missing, "flow")); answer.Note != "" {
		t.Errorf("a note about tags that no policy asks about: %q", answer.Note)
	}
}

// An administrator is told of every registered store because they can list
// them. The token of somebody who is no administrator any more cannot.
func TestSimulatorNamesStoresOnlyToWhoCanListThem(t *testing.T) {
	f := newLimitsFixture(t)
	s := &Server{store: f.repo}
	about := policy.BucketResource("finance-private")
	for name, test := range map[string]struct {
		ownerRoles []string
		told       bool
	}{
		"an administrator's token":        {[]string{auth.RoleAdmin}, true},
		"a former administrator's token":  {[]string{auth.RoleUser}, false},
		"a token of somebody without any": {[]string{}, false},
	} {
		caller := newAuthorizer(f.repo, auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}, OwnerRoles: test.ownerRoles, Credential: "api_token"}, policy.Context{})
		if auth.Allowed(caller.principal, http.MethodGet, "/api/v1/admin/storage-connections") != test.told {
			t.Fatalf("%s: the list of stores is not what this test assumes", name)
		}
		answer := s.answerAccess(caller, caller, policy.StorageRead, about, caller.check(policy.StorageRead, about))
		if told := strings.Contains(mustJSON(t, answer), "Lake"); told != test.told || (answer.Note == "") != test.told {
			t.Errorf("%s: told of the store is %v, want %v: %+v", name, told, test.told, answer)
		}
	}
}

// taggedProject adds a project of owner with one model and one agent.
func (f *limitsFixture) taggedProject(owner, model, agent string) string {
	f.t.Helper()
	project, err := f.repo.CreateProject(api.CreateProjectRequest{Name: "Tagged by " + owner, Template: "none", OwnerSubject: owner}, "root")
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.repo.RegisterModel(api.RegisterModelRequest{ProjectID: project.ID, Name: model, Version: "1", ArtifactURI: "models:/" + model + "/1"}, "root"); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.repo.DeployAgent(api.DeployAgentRequest{ProjectID: project.ID, OwnerSubject: "root", Name: agent, Version: "1", Image: "ghcr.io/acme/a:1", GraphModule: "app.graph:graph"}, "root"); err != nil {
		f.t.Fatal(err)
	}
	return project.ID
}

// The catalog is made with the policies on models and agents, and these can go
// by the tags of projects that the question does not name. Somebody who sees a
// model but cannot open its project does not learn the tags from that.
func TestSimulatorDoesNotTellTagsThroughTheCatalog(t *testing.T) {
	const person = limitsPerson
	for _, opens := range []bool{false, true} {
		for kind, name := range map[string]string{"model": "forecast", "agent": "planner"} {
			t.Run(kind+", the project can be opened: "+strconv.FormatBool(opens), func(t *testing.T) {
				said := func(owner string) (accessAnswer, string) {
					f := newLimitsFixture(t)
					project := f.taggedProject(owner, "forecast", "planner")
					if _, err := f.repo.UpsertUserAccess(person, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{project}}, "root"); err != nil {
						t.Fatal(err)
					}
					statements := []policy.Statement{{Sid: "Tagged", Effect: policy.Deny, Actions: []string{policy.ModelRead, policy.AgentRead}, Resources: []string{"*"},
						Conditions: &policy.Conditions{IPCIDR: []string{"10.0.0.0/8"}, ResourceTags: map[string]string{"owner": "boss"}}}}
					if !opens {
						statements = append(statements, policy.Statement{Sid: "Closed", Effect: policy.Deny, Actions: []string{policy.ProjectRead}, Resources: []string{"*"}})
					}
					f.attachAll(person, statements)
					if body := f.call(person, auth.RoleUser, http.MethodGet, "/api/v1/catalog", "").Body.String(); !strings.Contains(body, `"`+name+`"`) {
						t.Fatalf("the person's own catalog has no %s: %s", name, body)
					}
					if code := f.call(person, auth.RoleUser, http.MethodGet, "/api/v1/projects/"+project, "").Code; (code == http.StatusOK) != opens {
						t.Fatalf("the project's own page = %d", code)
					}
					answer, decision := f.explainUnder(url.Values{"ip": {"10.0.0.1"}}, person, auth.RoleUser, person, policy.CatalogRead, policy.CatalogResource(kind, name))
					return answer, mustJSON(t, []any{answer, decision})
				}
				answer, tagged := said("boss")
				if _, other := said("somebody"); (tagged != other) != opens {
					t.Errorf("told apart is %v, want %v:\n%s\n%s", tagged != other, opens, tagged, other)
				}
				if strings.Contains(answer.Note, "conditions on its tags") == opens {
					t.Errorf("the note: %q", answer.Note)
				}
			})
		}
	}
}

// A model of the same name in a project that the person asking cannot see is
// not counted for the person asked about.
func TestSimulatorDoesNotCountAHiddenItemOfTheSameName(t *testing.T) {
	said := func(model string) string {
		f := newLimitsFixture(t)
		project := f.taggedProject("root", model, "planner")
		for subject, id := range map[string]string{limitsPerson: project, "helpdesk": "prj-demo"} {
			if _, err := f.repo.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{id}}, "root"); err != nil {
				t.Fatal(err)
			}
		}
		f.attach("helpdesk", policy.Allow, policy.PolicyRead)
		answer, _ := f.explain("helpdesk", auth.RoleUser, limitsPerson, policy.CatalogRead, policy.CatalogResource("model", "churn"))
		return mustJSON(t, answer)
	}
	if same, other := said("churn"), said("forecast"); same != other {
		t.Errorf("the answer tells of a hidden model:\n%s\n%s", same, other)
	}
}

// readsStore writes down what is read, without the names.
type readsStore struct {
	*store.Store
	mu    sync.Mutex
	reads []string
}

func (s *readsStore) read(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, what)
}

func (s *readsStore) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	reads := s.reads
	s.reads = nil
	return reads
}

func (s *readsStore) Project(id string) (api.Project, error) {
	s.read("project")
	return s.Store.Project(id)
}
func (s *readsStore) Projects() []api.Project { s.read("projects"); return s.Store.Projects() }
func (s *readsStore) Function(name string) (api.Function, error) {
	s.read("function")
	return s.Store.Function(name)
}
func (s *readsStore) Functions() []api.Function { s.read("functions"); return s.Store.Functions() }
func (s *readsStore) Models() []api.Model       { s.read("models"); return s.Store.Models() }
func (s *readsStore) Agents() []api.Agent       { s.read("agents"); return s.Store.Agents() }
func (s *readsStore) Runs() []api.PipelineRun   { s.read("runs"); return s.Store.Runs() }
func (s *readsStore) ProjectOwners(ctx context.Context) (map[string]string, error) {
	s.read("project owners")
	return s.Store.ProjectOwners(ctx)
}
func (s *readsStore) FunctionsContext(ctx context.Context) ([]api.Function, error) {
	s.read("functions")
	return s.Store.FunctionsContext(ctx)
}
func (s *readsStore) AgentsContext(ctx context.Context) ([]api.Agent, error) {
	s.read("agents")
	return s.Store.AgentsContext(ctx)
}
func (s *readsStore) RunsContext(ctx context.Context) ([]api.PipelineRun, error) {
	s.read("runs")
	return s.Store.RunsContext(ctx)
}
func (s *readsStore) AccessFor(subject string) (api.UserAccess, error) {
	s.read("access")
	return s.Store.AccessFor(subject)
}
func (s *readsStore) GetDocument(kind, id string) (json.RawMessage, error) {
	s.read("one " + kind)
	return s.Store.GetDocument(kind, id)
}
func (s *readsStore) ListDocuments(kind string) []json.RawMessage {
	s.read("all " + kind)
	return s.Store.ListDocuments(kind)
}
func (s *readsStore) ReadDocuments(kind string) ([]json.RawMessage, error) {
	s.read("all " + kind)
	return s.Store.ReadDocuments(kind)
}

// Something hidden takes the same reads as something that does not exist, so
// the time of an answer does not tell them apart by a round trip to the
// database. A question of another kind does not read a project at all.
func TestSimulatorReadsTheSameForHiddenAndMissing(t *testing.T) {
	f := newLimitsFixture(t)
	reads := &readsStore{Store: f.repo}
	static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
	f.handler = New(reads, static)
	hidden := f.taggedProject("root", "forecast", "planner")
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: hidden, Name: "elsewhere", Image: "ghcr.io/acme/e:1"}, "root", "root"); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{limitsPerson, "helpdesk"} {
		if _, err := f.repo.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"}, Compute: api.ComputeGrant{Profile: "custom", MaxFunctions: 1}}, "root"); err != nil {
			t.Fatal(err)
		}
	}
	f.attachAll("helpdesk", []policy.Statement{
		{Sid: "Ask", Effect: policy.Allow, Actions: []string{policy.PolicyRead}, Resources: []string{"*"}},
		{Sid: "Hide", Effect: policy.Deny, Actions: []string{policy.FunctionRead, policy.StorageList, policy.CatalogRead}, Resources: []string{"*"}},
	})
	for name, test := range map[string]struct{ action, hidden, missing string }{
		"a function":                     {policy.FunctionDeploy, policy.FunctionResource("prj-demo", "score"), policy.FunctionResource("prj-demo", "zzzz")},
		"a function of a hidden project": {policy.FunctionDeploy, policy.FunctionResource(hidden, "elsewhere"), policy.FunctionResource("prj-zzzz", "elsewhere")},
		"a function of another project":  {policy.FunctionDeploy, policy.FunctionResource("prj-demo", "elsewhere"), policy.FunctionResource("prj-demo", "zzzz")},
		"a project":                      {policy.PipelineRun, policy.PipelineResource(hidden, "flow"), policy.PipelineResource("prj-zzzz", "flow")},
		"a store":                        {policy.StorageRead, policy.BucketResource("finance-private"), policy.BucketResource("zzzz")},
		"a catalog item":                 {policy.CatalogRead, policy.CatalogResource("model", "churn"), policy.CatalogResource("model", "zzzz")},
		"a model of a hidden project":    {policy.CatalogRead, policy.CatalogResource("model", "forecast"), policy.CatalogResource("model", "zzzz")},
		"another kind":                   {policy.FunctionDeploy, policy.ModelResource(hidden, "score"), policy.ModelResource("prj-zzzz", "score")},
	} {
		for _, caller := range []string{"helpdesk", limitsPerson} {
			if caller == limitsPerson && (name == "a function" || name == "a store" || name == "a catalog item") {
				continue // not hidden from them
			}
			taken := func(resource string) []string {
				reads.taken()
				f.explain(caller, auth.RoleUser, limitsPerson, test.action, resource)
				return reads.taken()
			}
			// The answer is the same too, but for the names in the question.
			answered := func(resource string) string {
				answer, decision := f.explain(caller, auth.RoleUser, limitsPerson, test.action, resource)
				said := mustJSON(t, map[string]any{"answer": answer, "decision": decision})
				for _, name := range []string{resource, hidden, "prj-zzzz", "finance-private", "elsewhere", "forecast", "churn", "score", "zzzz"} {
					said = strings.ReplaceAll(said, name, "X")
				}
				return said
			}
			if known, unknown := answered(test.hidden), answered(test.missing); known != unknown {
				t.Errorf("%s asks about %s: the hidden one answers\n%s\nand the missing one\n%s", caller, name, known, unknown)
			}
			known, unknown := taken(test.hidden), taken(test.missing)
			if !slices.Equal(known, unknown) || len(known) == 0 {
				t.Errorf("%s asks about %s: the hidden one reads\n%v\nand the missing one\n%v", caller, name, known, unknown)
			}
			if slices.Contains(known, "project") == (name == "another kind") && !strings.HasPrefix(test.hidden, "kionga:catalog") && !strings.HasPrefix(test.hidden, "kionga:storage") {
				t.Errorf("%s asks about %s: reads %v", caller, name, known)
			}
		}
	}
}

// Which projects a person reaches is part of their access, owned ones too. The
// answer lists them for everyone who may read that access, so it can say of
// each that it is within reach. It tells nothing else about a project that the
// person asking cannot open.
func TestSimulatorTellsOnlyTheReachOfAnOwnedHiddenProject(t *testing.T) {
	f := newLimitsFixture(t)
	owned, other := f.taggedProject(limitsPerson, "forecast", "planner"), f.taggedProject("root", "forecast", "planner")
	for _, subject := range []string{limitsPerson, "helpdesk"} {
		if _, err := f.repo.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"}}, "root"); err != nil {
			t.Fatal(err)
		}
	}
	f.attach("helpdesk", policy.Allow, policy.PolicyRead)
	for project, reached := range map[string]bool{owned: true, other: false, "prj-zzzz": false} {
		query := url.Values{"action": {policy.PipelineRun}, "resource": {policy.PipelineResource(project, "flow")}, "principal": {limitsPerson}}
		response := f.call("helpdesk", auth.RoleUser, http.MethodGet, "/api/v1/iam/explain?"+query.Encode(), "")
		value := decodeBody[struct {
			Principal struct {
				Scope []string `json:"project_scope"`
			} `json:"principal"`
			Access accessAnswer `json:"access"`
		}](t, response)
		if slices.Contains(value.Principal.Scope, project) != reached {
			t.Errorf("%s: the scope is %v", project, value.Principal.Scope)
		}
		within := strings.Contains(mustJSON(t, value.Access), "The project is within reach.")
		if within != reached {
			t.Errorf("%s: within reach is %v, but the scope says %v", project, within, reached)
		}
		if body := response.Body.String(); strings.Contains(body, "Tagged") || strings.Contains(body, "forecast") || strings.Contains(body, "planner") {
			t.Errorf("%s: the answer tells more than the reach: %s", project, body)
		}
	}
}

// A quota is about the person, but what it counts is in projects. Someone who cannot
// open one of those gets the same answer whether it is owned, busy or neither.
func TestSimulatorQuotasTellNothingAboutHiddenProjects(t *testing.T) {
	ask := func(caller, role string, prepare func(f *limitsFixture, hidden string)) map[string]string {
		f := newLimitsFixture(t)
		hidden := f.taggedProject("root", "forecast", "planner")
		if _, err := f.repo.UpsertUserAccess(limitsPerson, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo", hidden},
			Compute: api.ComputeGrant{Profile: "custom", VCPUs: 1, MemoryGB: 1, MaxVMs: 1, MaxRuns: 2, MaxProjects: 1, MaxFunctions: 1}}, "root"); err != nil {
			t.Fatal(err)
		}
		if caller == "helpdesk" {
			if _, err := f.repo.UpsertUserAccess(caller, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"}}, "root"); err != nil {
				t.Fatal(err)
			}
			f.attach(caller, policy.Allow, policy.PolicyRead)
		}
		prepare(f, hidden)
		said := map[string]string{}
		for action, resource := range map[string]string{
			policy.ProjectCreate:  policy.ProjectResource("*"),
			policy.PipelineRun:    policy.PipelineResource("prj-demo", "flow"),
			policy.FunctionDeploy: policy.FunctionResource("prj-demo", "fresh"),
			policy.AgentDeploy:    policy.AgentResource("prj-demo", "fresh"),
		} {
			answer, _ := f.explain(caller, role, limitsPerson, action, resource)
			said[action] = strings.ReplaceAll(mustJSON(t, answer), hidden, "X")
		}
		return said
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, test := range map[string]struct {
		action  string
		prepare func(f *limitsFixture, hidden string)
	}{
		"a run": {policy.PipelineRun, func(f *limitsFixture, hidden string) {
			for range 2 {
				_, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: hidden, Name: "secret"}, "root")
				must(err)
			}
		}},
		"a function": {policy.FunctionDeploy, func(f *limitsFixture, hidden string) {
			_, err := f.repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: hidden, Name: "secret", Image: "ghcr.io/acme/secret:1"}, limitsPerson, "root")
			must(err)
		}},
		"an agent": {policy.AgentDeploy, func(f *limitsFixture, hidden string) {
			_, err := f.repo.DeployAgent(api.DeployAgentRequest{ProjectID: hidden, OwnerSubject: limitsPerson, Name: "secret", Version: "1", Image: "ghcr.io/acme/secret:1", GraphModule: "app.graph:graph", Replicas: 1}, "root")
			must(err)
		}},
	} {
		idle := func(*limitsFixture, string) {}
		quiet, busy := ask("helpdesk", auth.RoleUser, idle), ask("helpdesk", auth.RoleUser, test.prepare)
		for action := range quiet {
			if quiet[action] != busy[action] {
				t.Errorf("%s in a hidden project changes the answer about %s:\n%s\n%s", name, action, quiet[action], busy[action])
			}
		}
		if !strings.Contains(busy[test.action], "counts only the projects that you can open") {
			t.Errorf("%s: the answer does not say what it leaves out: %s", name, busy[test.action])
		}
		full, freed := ask("root", auth.RoleAdmin, test.prepare)[test.action], ask("root", auth.RoleAdmin, idle)[test.action]
		if full == freed || strings.Contains(full, "counts only") {
			t.Errorf("%s: an administrator gets the full count: %s", name, full)
		}
	}
	// The same scope, once by assignment and once because the project is theirs.
	owned := func(owner string) map[string]string {
		f := newLimitsFixture(t)
		hidden := f.taggedProject(owner, "forecast", "planner")
		for subject, projects := range map[string][]string{limitsPerson: {"prj-demo", hidden}, "helpdesk": {"prj-demo"}} {
			_, err := f.repo.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: projects, Compute: api.ComputeGrant{Profile: "custom", MaxProjects: 1}}, "root")
			must(err)
		}
		f.attach("helpdesk", policy.Allow, policy.PolicyRead)
		answers := map[string]string{}
		for _, caller := range []string{"helpdesk", "root"} {
			role := map[string]string{"helpdesk": auth.RoleUser, "root": auth.RoleAdmin}[caller]
			answer, _ := f.explain(caller, role, limitsPerson, policy.ProjectCreate, policy.ProjectResource("*"))
			answers[caller] = strings.ReplaceAll(mustJSON(t, answer), hidden, "X")
		}
		return answers
	}
	theirs, assigned := owned(limitsPerson), owned("root")
	if theirs["helpdesk"] != assigned["helpdesk"] {
		t.Errorf("the answer tells who owns a hidden project:\n%s\n%s", theirs["helpdesk"], assigned["helpdesk"])
	}
	if !strings.Contains(theirs["root"], "project quota reached") || strings.Contains(assigned["root"], "project quota reached") {
		t.Errorf("an administrator gets the full count:\n%s\n%s", theirs["root"], assigned["root"])
	}
}

// Somebody who opens every project there is gets the same answer after a project
// is created that they cannot open.
func TestSimulatorDoesNotTellOfANewHiddenProject(t *testing.T) {
	for name, test := range map[string]struct {
		caller, role string
		prepare      func(f *limitsFixture)
		partial      bool
	}{
		"a person with every project": {"helpdesk", auth.RoleUser, func(f *limitsFixture) {
			projects := []string{}
			for _, project := range f.repo.Projects() {
				projects = append(projects, project.ID)
			}
			if _, err := f.repo.UpsertUserAccess("helpdesk", api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: projects}, "root"); err != nil {
				t.Fatal(err)
			}
			f.attach("helpdesk", policy.Allow, policy.PolicyRead)
		}, true},
		"an administrator":               {"root", auth.RoleAdmin, func(*limitsFixture) {}, false},
		"an administrator with a policy": {"root", auth.RoleAdmin, func(f *limitsFixture) { f.attach("root", policy.Deny, policy.StorageRead) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLimitsFixture(t)
			if _, err := f.repo.UpsertUserAccess(limitsPerson, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"},
				Compute: api.ComputeGrant{Profile: "custom", VCPUs: 1, MemoryGB: 1, MaxVMs: 1, MaxRuns: 2, MaxProjects: 1, MaxFunctions: 1}}, "root"); err != nil {
				t.Fatal(err)
			}
			test.prepare(f)
			ask := func() string {
				answer, _ := f.explain(test.caller, test.role, limitsPerson, policy.ProjectCreate, policy.ProjectResource("*"))
				return mustJSON(t, answer)
			}
			before := ask()
			f.taggedProject("mallory", "forecast", "planner")
			if after := ask(); after != before {
				t.Errorf("a new hidden project changes the answer:\n%s\n%s", before, after)
			}
			if strings.Contains(before, "counts only the projects that you can open") != test.partial {
				t.Errorf("the note on what is counted: %s", before)
			}
		})
	}
}

// A project that cannot be read is still counted for somebody who opens every
// project. Everybody else is told that the count can be too low.
func TestQuotasCountUnreadableProjectsOrSaySo(t *testing.T) {
	repo := tagStore{newLimitsFixture(t).repo}
	for name, test := range map[string]struct {
		caller auth.Principal
		partly bool
	}{
		"administrator": {auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}, false},
		"operator":      {auth.Principal{Subject: "ops", Roles: []string{auth.RoleOperator}}, false},
		"API token of an administrator": {auth.Principal{Subject: "root", Roles: []string{auth.RoleUser}, OwnerRoles: []string{auth.RoleAdmin},
			Services: []string{"projects"}, Provisioned: true, ProjectIDs: []string{"prj-demo"}, Credential: "api_token"}, true},
	} {
		counted := newCountedFor(repo, newAuthorizer(repo, test.caller, policy.Context{}))
		if counted.partly != test.partly {
			t.Errorf("%s: the count is partial: %v, want %v", name, counted.partly, test.partly)
		}
		if all := len(repo.Projects()); !test.partly && (all == 0 || len(counted.Projects()) != all || len(counted.Runs()) != len(repo.Runs())) {
			t.Errorf("%s: %d of %d projects are counted", name, len(counted.Projects()), all)
		}
	}
}

// A count that could not be made is neither within the quota nor over it: the
// simulator and the routes say so instead of counting fewer.
func TestQuotaIsNotWithinReachWhenItsRecordsCannotBeRead(t *testing.T) {
	f := newLimitsFixture(t)
	if _, err := f.repo.UpsertUserAccess(limitsPerson, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"},
		Compute: api.ComputeGrant{Profile: "custom", VCPUs: 1, MemoryGB: 1, MaxVMs: 1, MaxRuns: 1, MaxProjects: 1, MaxFunctions: 1}}, "root"); err != nil {
		t.Fatal(err)
	}
	f.taggedProject(limitsPerson, "forecast", "planner") // the one project of the quota
	traced := &tracedStore{Store: f.repo}
	server := &Server{store: traced}
	person := auth.Principal{Subject: limitsPerson, Roles: []string{auth.RoleUser}, Services: limitsServices, ProjectIDs: []string{"prj-demo"}, Provisioned: true}
	callers := map[string]auth.Principal{"an administrator": {Subject: "root", Roles: []string{auth.RoleAdmin}}, "the person": person}
	// Everybody's access is read first, so that only the count can fail.
	quota := func(caller auth.Principal, action, resource, name string, lost ...string) accessLimit {
		t.Helper()
		traced.fail(0)
		by, asked := newAuthorizer(traced, caller, policy.Context{}), newAuthorizer(traced, person, policy.Context{})
		decision := asked.check(action, resource)
		traced.fail(0, lost...)
		answer := server.answerAccess(by, asked, action, resource, decision)
		for _, route := range answer.Routes {
			for _, limit := range route.Limits {
				if limit.Name == name {
					return limit
				}
			}
		}
		t.Fatalf("no limit %q in %s", name, mustJSON(t, answer))
		return accessLimit{}
	}
	for _, test := range []struct {
		name, action, resource, lost string
		free                         bool
		refused                      func() error
	}{
		{"Project quota", policy.ProjectCreate, policy.ProjectResource("*"), "owners", false, func() error { return enforceProjectQuota(traced, person) }},
		{"Concurrent runs", policy.PipelineRun, policy.PipelineResource("prj-demo", "fresh"), "runs", false, func() error { return server.enforceRunQuota(person) }},
		{"Function quota", policy.FunctionDeploy, policy.FunctionResource("prj-demo", "fresh"), "functions", true, func() error { return enforceFunctionQuota(traced, person) }},
		{"Agent capacity", policy.AgentDeploy, policy.AgentResource("prj-demo", "fresh"), "agents", true, func() error {
			return enforceAgentResources(traced, person, api.DeployAgentRequest{ProjectID: "prj-demo", Replicas: 1, Resources: api.AgentResources{CPU: "1m", Memory: "1Mi"}})
		}},
	} {
		for who, caller := range callers {
			if limit := quota(caller, test.action, test.resource, test.name); limit.Passed != test.free || strings.Contains(limit.Reason, "Try again") {
				t.Errorf("%s for %s with every record: %+v", test.name, who, limit)
			}
			limit := quota(caller, test.action, test.resource, test.name, test.lost)
			if limit.Passed || !strings.Contains(limit.Reason, "was not checked. Try again.") || strings.Contains(limit.Reason, "db-7") {
				t.Errorf("%s for %s without %s: %+v", test.name, who, test.lost, limit)
			}
		}
		traced.fail(0, test.lost)
		if err := test.refused(); !errors.Is(err, store.ErrUnavailable) {
			t.Errorf("the route counts without %s: %v", test.lost, err)
		}
	}
	traced.fail(0, "owners")
	body := strings.NewReader(`{"name":"Second"}`)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/projects", body)
	r.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.createProject(response, r.WithContext(auth.WithPrincipal(r.Context(), person)))
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "db-7") {
		t.Errorf("creating a project: %d %s", response.Code, response.Body)
	}

	// Nothing is deployed before the functions are counted.
	deployed := 0
	functions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			deployed++
		}
		_, _ = w.Write([]byte("[]"))
	}))
	defer functions.Close()
	t.Setenv("OPENFAAS_URL", functions.URL)
	for _, test := range []struct {
		lost           []string
		code, deployed int
	}{{[]string{"functions"}, http.StatusServiceUnavailable, 0}, {nil, http.StatusAccepted, 1}} {
		traced.fail(0, test.lost...)
		r := httptest.NewRequest(http.MethodPost, "/api/v1/functions", strings.NewReader(`{"project_id":"prj-demo","name":"fresh","image":"example.com/fresh:1"}`))
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.deployFunction(response, r.WithContext(auth.WithPrincipal(r.Context(), person)))
		_, err := f.repo.Function("fresh")
		if response.Code != test.code || deployed != test.deployed || (err == nil) != (test.deployed == 1) || strings.Contains(response.Body.String(), "db-7") {
			t.Errorf("deploying without %v: %d %s, %d deployed, %v", test.lost, response.Code, response.Body, deployed, err)
		}
	}
}

type brokenAgentStore struct{ *store.Store }

func (s brokenAgentStore) AgentsContext(context.Context) ([]api.Agent, error) {
	return []api.Agent{{ID: "agt-hidden", ProjectID: "prj-demo", OwnerSubject: limitsPerson, Replicas: 1, Resources: api.AgentResources{CPU: "many"}}}, nil
}

// The route names a stored agent that it cannot count. The simulator does not:
// the person asking may not be able to see that agent.
func TestSimulatorDoesNotNameAStoredAgent(t *testing.T) {
	f := newLimitsFixture(t)
	if _, err := f.repo.UpsertUserAccess(limitsPerson, api.UpsertUserAccessRequest{Role: auth.RoleUser, Services: limitsServices, ProjectIDs: []string{"prj-demo"}, Compute: api.ComputeGrant{Profile: "custom", VCPUs: 1, MemoryGB: 1, MaxVMs: 1}}, "root"); err != nil {
		t.Fatal(err)
	}
	repository := brokenAgentStore{f.repo}
	s := &Server{store: repository}
	person := newAuthorizer(repository, auth.Principal{Subject: limitsPerson, Roles: []string{auth.RoleUser}, Services: limitsServices, ProjectIDs: []string{"prj-demo"}, Provisioned: true}, policy.Context{})
	about := policy.AgentResource("prj-demo", "*")
	answer := s.answerAccess(person, person, policy.AgentDeploy, about, person.check(policy.AgentDeploy, about))
	if body := mustJSON(t, answer); answer.Outcome != outcomeLimited || strings.Contains(body, "agt-hidden") || !strings.Contains(body, "cannot be read") {
		t.Errorf("the answer: %s", body)
	}
	if err := enforceAgentResources(repository, person.principal, api.DeployAgentRequest{ProjectID: "prj-demo", Replicas: 1}); err == nil || !strings.Contains(err.Error(), "existing agent agt-hidden has invalid resources") {
		t.Errorf("the route no longer names the agent: %v", err)
	}
}

// The simulator asks the policies about the name that the route asks about,
// however the question spells it.
func TestSimulatorSpellsResourcesLikeTheRoutes(t *testing.T) {
	functions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer functions.Close()
	t.Setenv("OPENFAAS_URL", functions.URL)
	f := newLimitsFixture(t)
	f.attachAll("root", []policy.Statement{{Sid: "Protected", Effect: policy.Deny, Actions: []string{policy.UserManage, policy.FunctionDelete}, Resources: []string{policy.UserResource("ada"), policy.FunctionResource("prj-demo", "score")}}})
	for resource, allowed := range map[string]bool{
		"kionga:user/ada": false, "kionga:user/%20ada%20": false, "kionga:user/%61da": false, "kionga:user/%09ada": false,
		"kionga:user/bea": true, "kionga:user/a%20da": true, "kionga:user/*": true,
	} {
		answer, decision := f.explain("root", auth.RoleAdmin, "root", policy.UserManage, resource)
		if decision.Allowed != allowed || (answer.Outcome == outcomeAllowed) != allowed {
			t.Errorf("%s: decision %+v, answer %+v; want allowed %v", resource, decision, answer, allowed)
		}
		if name := strings.TrimPrefix(resource, "kionga:user/"); name != "*" {
			response := f.call("root", auth.RoleAdmin, http.MethodPut, "/api/v1/admin/users/"+name, `{"role":"viewer"}`)
			if (response.Code == http.StatusOK) != allowed {
				t.Errorf("the route for %s = %d: %s", resource, response.Code, response.Body.String())
			}
		}
	}
	for i, test := range []struct {
		name    string
		allowed bool
	}{{"%73core", false}, {"score", false}, {"%73pare", true}, {"spare", true}} {
		if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: "prj-demo", Name: "spare", Image: "ghcr.io/acme/spare:1"}, "root", "root"); err != nil {
			t.Fatal(err)
		}
		project := []string{"prj%2Ddemo", "prj-demo"}[i%2]
		answer, decision := f.explain("root", auth.RoleAdmin, "root", policy.FunctionDelete, "kionga:project/"+project+"/function/"+test.name)
		if decision.Allowed != test.allowed || (answer.Outcome == outcomeAllowed) != test.allowed {
			t.Errorf("function %s: decision %+v, answer %+v; want allowed %v", test.name, decision, answer, test.allowed)
		}
		if response := f.call("root", auth.RoleAdmin, http.MethodDelete, "/api/v1/functions/"+test.name, ""); (response.Code == http.StatusNoContent) != test.allowed || !test.allowed && response.Code != http.StatusForbidden && response.Code != http.StatusNotFound {
			t.Errorf("the route for function %s = %d: %s", test.name, response.Code, response.Body.String())
		}
	}
	for _, resource := range []string{"kionga:user/%20", "kionga:user/"} {
		if response := f.call("root", auth.RoleAdmin, http.MethodGet, "/api/v1/iam/explain?action=user:Manage&resource="+url.QueryEscape(resource), ""); response.Code == http.StatusOK {
			t.Errorf("%q names nobody, but the answer is %s", resource, response.Body.String())
		}
	}
}
