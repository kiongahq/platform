package httpapi

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func accessServer(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	repository := store.New()
	_, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Email: "user@example.com", Role: "user",
		Services:   []string{"overview", "projects", "pipelines"},
		ProjectIDs: []string{"prj-demo"},
		Storage:    api.StorageGrant{SizeGB: 10, Buckets: []string{"user-data"}},
		Compute:    api.ComputeGrant{VCPUs: 2, MemoryGB: 4, MaxVMs: 1, MaxProjects: 1, MaxRuns: 1},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
	return New(repository, static), repository
}

func userRequest(method, path, body string) *http.Request {
	request := newTestRequest(method, path, strings.NewReader(body))
	principal := auth.Principal{Subject: "user-1", Email: "user@example.com", Roles: []string{auth.RoleUser}}
	return request.WithContext(auth.WithPrincipal(request.Context(), principal))
}

func TestProvisionedUserIsDenyByDefaultOutsideAssignedServices(t *testing.T) {
	server, _ := accessServer(t)
	for _, test := range []struct {
		path string
		want int
	}{
		{"/api/v1/projects", http.StatusOK},
		{"/api/v1/models", http.StatusForbidden},
		{"/api/v1/components", http.StatusForbidden},
		{"/api/v1/admin/users", http.StatusForbidden},
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, userRequest(http.MethodGet, test.path, ""))
		if response.Code != test.want {
			t.Errorf("GET %s = %d, want %d: %s", test.path, response.Code, test.want, response.Body.String())
		}
	}
}

func TestLegacyReadOnlyAndServiceRolesCannotReadAdminProfiles(t *testing.T) {
	for _, role := range []string{auth.RoleViewer, auth.RoleEngineer, auth.RoleService} {
		t.Run(role, func(t *testing.T) {
			if auth.Allowed(auth.Principal{Roles: []string{role}}, http.MethodGet, "/api/v1/admin/users") {
				t.Fatalf("%s must not read user access profiles", role)
			}
		})
	}
}

func TestNormalUserProjectOwnershipAndQuota(t *testing.T) {
	server, repository := accessServer(t)
	_, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Email: "user@example.com", Role: "user",
		Services: []string{"overview", "projects", "pipelines", "git", "workbench"},
		Storage:  api.StorageGrant{SizeGB: 25},
		Compute:  api.ComputeGrant{VCPUs: 2, MemoryGB: 4, MaxVMs: 1, MaxProjects: 1, MaxRuns: 1},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	first := httptest.NewRecorder()
	server.ServeHTTP(first, userRequest(http.MethodPost, "/api/v1/projects", `{"name":"owned project","template":"blank"}`))
	if first.Code != http.StatusCreated || !strings.Contains(first.Body.String(), `"owner_subject":"user-1"`) {
		t.Fatalf("first project: %d %s", first.Code, first.Body.String())
	}
	second := httptest.NewRecorder()
	server.ServeHTTP(second, userRequest(http.MethodPost, "/api/v1/projects", `{"name":"over quota","template":"blank"}`))
	if second.Code != http.StatusForbidden || !strings.Contains(second.Body.String(), "quota") {
		t.Fatalf("second project must be denied: %d %s", second.Code, second.Body.String())
	}
}

func TestNormalUserCannotCreateUnprovisionedAgentOrGPUProject(t *testing.T) {
	server, repository := accessServer(t)
	agent := httptest.NewRecorder()
	server.ServeHTTP(agent, userRequest(http.MethodPost, "/api/v1/projects", `{"name":"support agent","template":"production-agent"}`))
	if agent.Code != http.StatusForbidden || !strings.Contains(agent.Body.String(), "service is required") {
		t.Fatalf("agent template must require its provisioned services: %d %s", agent.Code, agent.Body.String())
	}
	_, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Email: "user@example.com", Role: "user",
		Services: []string{"overview", "projects", "pipelines", "models", "storage", "git", "workbench"},
		Storage:  api.StorageGrant{SizeGB: 10},
		Compute:  api.ComputeGrant{VCPUs: 4, MemoryGB: 16, MaxVMs: 1, MaxProjects: 2, MaxRuns: 1},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	gpu := httptest.NewRecorder()
	server.ServeHTTP(gpu, userRequest(http.MethodPost, "/api/v1/projects", `{"name":"distributed trainer","template":"distributed-training","requested_profile":"custom"}`))
	if gpu.Code != http.StatusForbidden || !strings.Contains(gpu.Body.String(), "provides 0 GPUs") {
		t.Fatalf("GPU template must be constrained by the compute grant: %d %s", gpu.Code, gpu.Body.String())
	}
}

func TestNoTemplateProjectStillEnforcesAllocationsAndQuota(t *testing.T) {
	server, repository := accessServer(t)
	_, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Email: "user@example.com", Role: "user", Services: []string{"overview", "projects"},
		Storage: api.StorageGrant{SizeGB: 25}, Compute: api.ComputeGrant{VCPUs: 2, MemoryGB: 4, MaxProjects: 1},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"name":"custom gpu","template":"none","accelerator":"single-gpu"}`,
		`{"name":"custom power","template":"none","requested_profile":"power"}`,
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, userRequest(http.MethodPost, "/api/v1/projects", body))
		if response.Code != http.StatusForbidden {
			t.Fatalf("allocation bypass: %d %s", response.Code, response.Body.String())
		}
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, userRequest(http.MethodPost, "/api/v1/projects", `{"name":"custom service","template":"none","framework":"Rust"}`))
	if response.Code != http.StatusCreated {
		t.Fatalf("custom project: %d %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	server.ServeHTTP(response, userRequest(http.MethodPost, "/api/v1/projects", `{"name":"over quota","template":"none"}`))
	if response.Code != http.StatusForbidden {
		t.Fatalf("quota bypass: %d %s", response.Code, response.Body.String())
	}
}

func TestPipelineDAGCannotExceedProvisionedConcurrentResources(t *testing.T) {
	server, repository := accessServer(t)
	denied := httptest.NewRecorder()
	server.ServeHTTP(denied, userRequest(http.MethodPost, "/api/v1/pipelines/definitions", `{
		"project_id":"prj-demo","name":"wide-training","version":"1","execution_mode":"prefect","jobs":[
			{"name":"left","kind":"container","image":"trainer:1","resources":{"cpu":"1500m","memory":"1Gi"}},
			{"name":"right","kind":"container","image":"trainer:1","resources":{"cpu":"1500m","memory":"1Gi"}}
		]}`))
	if denied.Code != http.StatusForbidden || !strings.Contains(denied.Body.String(), "provides 2") {
		t.Fatalf("wide DAG must be denied by compute grant: %d %s", denied.Code, denied.Body.String())
	}
	_, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Email: "user@example.com", Role: "user", Services: []string{"projects", "pipelines"}, ProjectIDs: []string{"prj-demo"},
		Storage: api.StorageGrant{SizeGB: 100},
		Compute: api.ComputeGrant{VCPUs: 8, MemoryGB: 32, GPUs: 2, GPUType: "nvidia.com/gpu", MaxProjects: 2, MaxRuns: 2},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	allowed := httptest.NewRecorder()
	server.ServeHTTP(allowed, userRequest(http.MethodPost, "/api/v1/pipelines/definitions", `{
		"project_id":"prj-demo","name":"gpu-training","version":"1","execution_mode":"prefect","jobs":[
			{"name":"train-a","kind":"container","image":"trainer:1","resources":{"cpu":"2","memory":"8Gi","gpu":1}},
			{"name":"train-b","kind":"container","image":"trainer:1","resources":{"cpu":"2","memory":"8Gi","gpu":1}}
		]}`))
	if allowed.Code != http.StatusCreated {
		t.Fatalf("provisioned heavy DAG should be accepted: %d %s", allowed.Code, allowed.Body.String())
	}
}

func TestFunctionResourcesCannotExceedProvisionedCompute(t *testing.T) {
	_, repository := accessServer(t)
	value := auth.Principal{Subject: "user-1", Roles: []string{auth.RoleUser}}
	if err := enforceFunctionResources(repository, value, api.DeployFunctionRequest{CPU: "4", Memory: "1Gi"}); err == nil || !strings.Contains(err.Error(), "provides 2") {
		t.Fatalf("function CPU above grant should be rejected, got %v", err)
	}
	if err := enforceFunctionResources(repository, value, api.DeployFunctionRequest{CPU: "500m", Memory: "2Gi"}); err != nil {
		t.Fatalf("function within grant should be accepted: %v", err)
	}
}

func TestAgentAutoscalingAndResourcesCannotExceedProvisionedCompute(t *testing.T) {
	_, repository := accessServer(t)
	value := auth.Principal{Subject: "user-1", Roles: []string{auth.RoleUser}}
	request := api.DeployAgentRequest{ProjectID: "prj-demo", Name: "support", Version: "1", Image: "support:1", GraphModule: "support:graph", Autoscaling: api.AgentAutoscaling{MinReplicas: 1, MaxReplicas: 2}, Resources: api.AgentResources{CPU: "500m", Memory: "1Gi"}}
	if err := store.NormalizeAgentRequest(&request); err != nil {
		t.Fatal(err)
	}
	if err := enforceAgentResources(repository, value, request); err == nil || !strings.Contains(err.Error(), "workload limit") {
		t.Fatalf("agent autoscaling above grant should be rejected, got %v", err)
	}
	request.Autoscaling.MaxReplicas = 1
	request.Resources.GPU = 1
	if err := enforceAgentResources(repository, value, request); err == nil || !strings.Contains(err.Error(), "grant provides 0") {
		t.Fatalf("agent GPU above grant should be rejected, got %v", err)
	}
	request.Resources.GPU = 0
	if err := enforceAgentResources(repository, value, request); err != nil {
		t.Fatalf("agent inside grant should be allowed: %v", err)
	}
}

func TestAgentCapacityUsesMaximumReplicasAndSidecarOverhead(t *testing.T) {
	_, repository := accessServer(t)
	value := auth.Principal{Subject: "user-1", Roles: []string{auth.RoleUser}}
	_, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Email: "user@example.com", Role: "user", Services: []string{"projects", "agents"}, ProjectIDs: []string{"prj-demo"},
		Compute: api.ComputeGrant{VCPUs: 2, MemoryGB: 8, MaxVMs: 4},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	request := api.DeployAgentRequest{
		ProjectID: "prj-demo", Name: "scaled", Version: "1", Image: "agent:1", GraphModule: "agent:graph",
		Autoscaling: api.AgentAutoscaling{MinReplicas: 1, MaxReplicas: 4},
		Resources:   api.AgentResources{CPU: "500m", Memory: "1Gi"},
	}
	if err := store.NormalizeAgentRequest(&request); err != nil {
		t.Fatal(err)
	}
	if err := enforceAgentResources(repository, value, request); err == nil || !strings.Contains(err.Error(), "including autoscaling and sidecars") {
		t.Fatalf("maximum replica capacity must be enforced, got %v", err)
	}
}

func TestPublishedLangflowCapacityIncludesResourceHelper(t *testing.T) {
	_, repository := accessServer(t)
	value := auth.Principal{Subject: "user-1", Roles: []string{auth.RoleUser}}
	_, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Email: "user@example.com", Role: "user", Services: []string{"projects", "agents", "langflow"}, ProjectIDs: []string{"prj-demo"},
		Compute: api.ComputeGrant{VCPUs: 1, MemoryGB: 2, MaxVMs: 1},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	request := api.DeployAgentRequest{ProjectID: "prj-demo", Name: "published", Version: "r1", Image: "runtime:1", GraphModule: "agents.langflow_adapter:build_langflow", FlowJSON: `{"data":{}}`, Resources: api.AgentResources{CPU: "850m", Memory: "1Gi"}}
	if err := store.NormalizeAgentRequest(&request); err != nil {
		t.Fatal(err)
	}
	if err := enforceAgentResources(repository, value, request); err == nil || !strings.Contains(err.Error(), "CPUs") {
		t.Fatalf("Langflow resource helper must count against CPU grant: %v", err)
	}
	request.FlowJSON = ""
	if err := enforceAgentResources(repository, value, request); err != nil {
		t.Fatalf("same native runtime should fit the grant: %v", err)
	}
}

func TestAgentCapacityAggregatesExistingOwnedAgents(t *testing.T) {
	_, repository := accessServer(t)
	value := auth.Principal{Subject: "user-1", Roles: []string{auth.RoleUser}}
	_, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Email: "user@example.com", Role: "user", Services: []string{"projects", "agents"}, ProjectIDs: []string{"prj-demo"},
		Compute: api.ComputeGrant{VCPUs: 4, MemoryGB: 8, MaxVMs: 1},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	existing := api.DeployAgentRequest{
		ProjectID: "prj-demo", Name: "existing", Version: "1", Image: "agent:1", GraphModule: "agent:graph", OwnerSubject: "user-1",
		Autoscaling: api.AgentAutoscaling{MinReplicas: 1, MaxReplicas: 1}, Resources: api.AgentResources{CPU: "500m", Memory: "1Gi"},
	}
	if _, err := repository.DeployAgent(existing, "user@example.com"); err != nil {
		t.Fatal(err)
	}
	request := api.DeployAgentRequest{
		ProjectID: "prj-demo", Name: "second", Version: "1", Image: "agent:1", GraphModule: "agent:graph", OwnerSubject: "user-1",
		Autoscaling: api.AgentAutoscaling{MinReplicas: 1, MaxReplicas: 1}, Resources: api.AgentResources{CPU: "500m", Memory: "1Gi"},
	}
	if err := store.NormalizeAgentRequest(&request); err != nil {
		t.Fatal(err)
	}
	if err := enforceAgentResources(repository, value, request); err == nil || !strings.Contains(err.Error(), "reserves 2 maximum replicas") {
		t.Fatalf("existing owned agent capacity must be included, got %v", err)
	}
}

// What somebody already uses in a project they own must not be forgotten when
// the owners cannot be read after the request was allowed.
func TestGrantIsNotCountedWithoutOwners(t *testing.T) {
	f := newIAMFixture(t)
	owned, err := f.repo.CreateProject(api.CreateProjectRequest{Name: "Owned", OwnerSubject: "eve"}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.UpsertUserAccess("eve", api.UpsertUserAccessRequest{
		Email: "eve@example.com", Role: "user", Services: []string{"projects", "pipelines", "agents"}, ProjectIDs: []string{f.p1},
		Compute: api.ComputeGrant{VCPUs: 1, MemoryGB: 1, MaxVMs: 1, MaxRuns: 1},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: owned.ID, Name: "running"}, "eve"); err != nil {
		t.Fatal(err)
	}
	deploy := func(project, name string) api.DeployAgentRequest {
		request := api.DeployAgentRequest{
			ProjectID: project, Name: name, Version: "1", Image: "agent:1", GraphModule: "agent:graph",
			Autoscaling: api.AgentAutoscaling{MinReplicas: 1, MaxReplicas: 1}, Resources: api.AgentResources{CPU: "500m", Memory: "512Mi"},
		}
		if err := store.NormalizeAgentRequest(&request); err != nil {
			t.Fatal(err)
		}
		return request
	}
	// An agent of an earlier release has no owner.
	if _, err := f.repo.DeployAgent(deploy(owned.ID, "legacy"), "eve"); err != nil {
		t.Fatal(err)
	}
	eve := auth.Principal{Subject: "eve", Roles: []string{auth.RoleUser}, Services: []string{"projects", "pipelines", "agents"}, ProjectIDs: []string{f.p1}, Provisioned: true}
	traced := &tracedStore{Store: f.repo}
	server := &Server{store: traced}
	checks := map[string]func() error{
		"runs":   func() error { return server.enforceRunQuota(eve) },
		"agents": func() error { return enforceAgentResources(traced, eve, deploy(f.p1, "second")) },
	}
	for name, check := range checks {
		if err := check(); err == nil || errors.Is(err, store.ErrUnavailable) {
			t.Errorf("%s: %v; want a full grant", name, err)
		}
	}
	for _, lost := range []string{"owners", "access", "runs", "agents"} {
		for name, check := range checks {
			if (lost == "runs" || lost == "agents") && lost != name {
				continue
			}
			traced.fail(0, lost)
			err := check()
			if !errors.Is(err, store.ErrUnavailable) {
				t.Errorf("%s without %s: %v; want ErrUnavailable", name, lost, err)
				continue
			}
			response := httptest.NewRecorder()
			if writeOverGrant(response, "quota_exceeded", err); response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "db-7") {
				t.Errorf("%s without %s: %d %s", name, lost, response.Code, response.Body)
			}
		}
	}
}

// Every read that decides about a new run can fail on its own, also after the
// request was allowed. That is no answer about the caller's rights: nothing
// starts, and the caller is told to try again.
func TestRunIsNotRefusedForGoodWhenAReadFails(t *testing.T) {
	f := newIAMFixture(t)
	owned, err := f.repo.CreateProject(api.CreateProjectRequest{Name: "Owned", OwnerSubject: "eve"}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	flow, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: owned.ID, Name: "flow", Version: "1", ExecutionMode: "prefect",
		Jobs: []api.PipelineJob{{Name: "a", Kind: "container", Image: "busybox"}}}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.UpsertUserAccess("eve", api.UpsertUserAccessRequest{
		Email: "eve@example.com", Role: "user", Services: []string{"projects", "pipelines"}, ProjectIDs: []string{f.p1},
		Compute: api.ComputeGrant{VCPUs: 1, MemoryGB: 1, MaxVMs: 1, MaxRuns: 1},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: owned.ID, Name: "running"}, "eve"); err != nil {
		t.Fatal(err)
	}
	eve := auth.Principal{Subject: "eve", Roles: []string{auth.RoleUser}, Services: []string{"projects", "pipelines"}, ProjectIDs: []string{f.p1}, Provisioned: true}
	send := func(path string, handler http.HandlerFunc, request api.SubmitPipelineRequest) (int, string) {
		body, _ := json.Marshal(request)
		r := httptest.NewRequest(http.MethodPost, "/api/v1/pipelines/"+path, strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler(response, r.WithContext(auth.WithPrincipal(r.Context(), eve)))
		return response.Code, response.Body.String()
	}
	before := len(f.repo.Runs())
	for name, request := range map[string]api.SubmitPipelineRequest{
		"assigned project": {ProjectID: f.p1, Name: "next"},
		"own project":      {ProjectID: owned.ID, Name: "next"},
		"flow":             {ProjectID: owned.ID, DefinitionID: flow.ID, Name: "next"},
	} {
		for _, lost := range []string{"owners", "access", "runs", "definition"} {
			// The read fails from its nth time on, until the request has fewer.
			for nth := 1; ; nth++ {
				traced := &tracedStore{Store: f.repo}
				server, count := &Server{store: traced}, 0
				traced.before = func(call string) {
					if call == "read:"+lost {
						if count++; count == nth {
							traced.fail(0, lost)
						}
					}
				}
				status, body := send("submit", server.submitPipeline, request)
				if count < nth {
					if status != http.StatusForbidden || !strings.Contains(body, "quota reached") {
						t.Fatalf("%s with every record: %d %s", name, status, body)
					}
					if nth == 1 && (lost != "definition" || name == "flow") {
						t.Fatalf("%s never reads %s", name, lost)
					}
					break
				}
				if status != http.StatusServiceUnavailable || strings.Contains(body, "db-7") || !strings.Contains(body, "Try again") {
					t.Errorf("%s, read %d of %s failed: %d %s", name, nth, lost, status, body)
				}
			}
		}
	}
	if runs := len(f.repo.Runs()); runs != before {
		t.Fatalf("%d runs started", runs-before)
	}
	// The check before a run answers with the same reason, not with an error.
	for lost, check := range map[string]string{"owners": "project access", "runs": "concurrent runs", "access": "capacity", "definition": "definition"} {
		traced := &tracedStore{Store: f.repo}
		server := &Server{store: traced}
		traced.fail(0, lost)
		status, body := send("preflight", server.preflightRun, api.SubmitPipelineRequest{ProjectID: owned.ID, DefinitionID: flow.ID, Name: "next"})
		var result PreflightResult
		if err := json.Unmarshal([]byte(body), &result); err != nil || status != http.StatusOK || result.Allowed || strings.Contains(body, "db-7") {
			t.Fatalf("check without %s: %d %s", lost, status, body)
		}
		found := false
		for _, item := range result.Checks {
			if item.Name == check {
				found = item.Status == "fail" && strings.HasSuffix(item.Message, "Try again.")
			}
		}
		if !found {
			t.Errorf("check without %s: %+v", lost, result.Checks)
		}
	}
}

func TestNormalUserNeedsGitServiceToCreateConnectedProject(t *testing.T) {
	server, _ := accessServer(t)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, userRequest(http.MethodPost, "/api/v1/projects", `{"name":"connected project","template":"blank","repository_url":"https://github.com/acme/project.git"}`))
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "Git service") {
		t.Fatalf("repository binding must require Git service: %d %s", response.Code, response.Body.String())
	}
}

func TestDisabledUserIsDeniedEvenForAssignedService(t *testing.T) {
	server, repository := accessServer(t)
	_, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{
		Role: "user", Services: []string{"projects"}, Disabled: true,
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, userRequest(http.MethodGet, "/api/v1/projects", ""))
	if response.Code != http.StatusForbidden {
		t.Fatalf("disabled user must be denied, got %d", response.Code)
	}
}

func TestAdminCanProvisionAndRevokeUser(t *testing.T) {
	server := testServer()
	put := httptest.NewRecorder()
	server.ServeHTTP(put, newTestRequest(http.MethodPut, "/api/v1/admin/users/new-user", strings.NewReader(
		`{"email":"new@example.com","role":"user","services":["projects"],"storage":{"size_gb":5},"compute":{"vcpus":1,"memory_gb":2,"max_projects":1}}`,
	)))
	if put.Code != http.StatusOK {
		t.Fatalf("provision failed: %d %s", put.Code, put.Body.String())
	}
	remove := httptest.NewRecorder()
	server.ServeHTTP(remove, newTestRequest(http.MethodDelete, "/api/v1/admin/users/new-user", nil))
	if remove.Code != http.StatusNoContent {
		t.Fatalf("revoke failed: %d %s", remove.Code, remove.Body.String())
	}
}

func TestUserCanRequestAccessAndAdminCanReview(t *testing.T) {
	server, _ := accessServer(t)
	create := httptest.NewRecorder()
	server.ServeHTTP(create, userRequest(http.MethodPost, "/api/v1/access-requests", `{"reason":"Need model registry for churn delivery","requested_services":["models","catalog"]}`))
	if create.Code != http.StatusCreated {
		t.Fatalf("request access failed: %d %s", create.Code, create.Body.String())
	}
	var created api.AccessRequest
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	mine := httptest.NewRecorder()
	server.ServeHTTP(mine, userRequest(http.MethodGet, "/api/v1/access-requests", ""))
	if mine.Code != http.StatusOK || !strings.Contains(mine.Body.String(), created.ID) {
		t.Fatalf("own requests missing: %d %s", mine.Code, mine.Body.String())
	}
	review := httptest.NewRecorder()
	server.ServeHTTP(review, newTestRequest(http.MethodPatch, "/api/v1/admin/access-requests/"+created.ID, strings.NewReader(`{"status":"approved","note":"Capacity confirmed"}`)))
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), `"status":"approved"`) {
		t.Fatalf("review failed: %d %s", review.Code, review.Body.String())
	}
}

func TestPersonalAPITokenAPIHidesHashAndRevokes(t *testing.T) {
	server := testServer()
	create := httptest.NewRecorder()
	server.ServeHTTP(create, newTestRequest(http.MethodPost, "/api/v1/settings/tokens", strings.NewReader(
		`{"name":"laptop CLI","services":["projects"],"project_ids":["prj-demo"],"expires_in_days":30}`,
	)))
	if create.Code != http.StatusCreated || !strings.Contains(create.Body.String(), `"secret":"nxs_`) ||
		strings.Contains(create.Body.String(), "secret_hash") {
		t.Fatalf("create token: %d %s", create.Code, create.Body.String())
	}
	var created api.CreatedAPIToken
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	list := httptest.NewRecorder()
	server.ServeHTTP(list, newTestRequest(http.MethodGet, "/api/v1/settings/tokens", nil))
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), "secret_hash") {
		t.Fatalf("list token: %d %s", list.Code, list.Body.String())
	}
	revoke := httptest.NewRecorder()
	server.ServeHTTP(revoke, newTestRequest(http.MethodDelete, "/api/v1/settings/tokens/"+created.Token.ID, nil))
	if revoke.Code != http.StatusNoContent {
		t.Fatalf("revoke token: %d %s", revoke.Code, revoke.Body.String())
	}
}

// Regression for #33: a personal API token must lose reach as soon as its
// owner does. Removing a project or service from the owner applies to the
// token immediately, and suspension stops it.
func TestAPITokenFollowsOwnerAccessThenStopsOnSuspension(t *testing.T) {
	server, repository := accessServer(t)
	handler := auth.APITokenMiddleware(repository.ResolveAPIToken, server)
	created, err := repository.CreateAPIToken("user-1", api.CreateAPITokenRequest{Name: "laptop CLI", Services: []string{"projects", "pipelines"}, ProjectIDs: []string{"prj-demo"}, ExpiresInDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	call := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+created.Secret)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if response := call("/api/v1/projects/prj-demo"); response.Code != http.StatusOK {
		t.Fatalf("token before any change = %d: %s", response.Code, response.Body.String())
	}
	grant := api.UpsertUserAccessRequest{
		Email: "user@example.com", Role: "user", Services: []string{"overview", "projects"},
		Compute: api.ComputeGrant{VCPUs: 2, MemoryGB: 4, MaxVMs: 1, MaxProjects: 1, MaxRuns: 1},
	}
	if _, err := repository.UpsertUserAccess("user-1", grant, "admin"); err != nil {
		t.Fatal(err)
	}
	if response := call("/api/v1/projects/prj-demo"); response.Code != http.StatusNotFound && response.Code != http.StatusForbidden {
		t.Fatalf("token still reaches a project removed from its owner: %d %s", response.Code, response.Body.String())
	}
	if response := call("/api/v1/pipelines/runs"); response.Code != http.StatusForbidden {
		t.Fatalf("token still reaches a service removed from its owner: %d %s", response.Code, response.Body.String())
	}
	grant.Disabled = true
	if _, err := repository.UpsertUserAccess("user-1", grant, "admin"); err != nil {
		t.Fatal(err)
	}
	if response := call("/api/v1/projects"); response.Code != http.StatusForbidden && response.Code != http.StatusUnauthorized {
		t.Fatalf("suspended owner's token still works: %d %s", response.Code, response.Body.String())
	}
}
