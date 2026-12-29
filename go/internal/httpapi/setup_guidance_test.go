package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/k8sexec"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// asAdmin serves one handler to the local administrator.
func asAdmin(handler http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(auth.WithPrincipal(r.Context(), localAdmin)))
	})
}

func dashboardStatus(t *testing.T, s *Server) string {
	t.Helper()
	return decodeInto[api.Dashboard](t, call(t, asAdmin(s.dashboard), http.MethodGet, "/api/v1/dashboard", "")).PipelineStatus
}

// A healthy connection starts nothing until it is activated, so the dashboard
// must not report the engine as ready before that.
func TestDashboardSeparatesAHealthyConnectionFromAnActiveEngine(t *testing.T) {
	for _, name := range []string{"PREFECT_API_URL", "KIONGA_EXECUTOR", "KIONGA_RUNTIME"} {
		t.Setenv(name, "")
	}
	repository := store.New()
	server := &Server{store: repository}
	connection := connectionFixture(t, repository, "engine", "prefect", "http://prefect:4200/api")
	for _, check := range []string{"unhealthy", "healthy"} {
		checked, err := repository.RecordConnectionCheck(connection, check, "checked", "admin")
		if err != nil {
			t.Fatal(err)
		}
		connection = checked
		if got, want := dashboardStatus(t, server), choose(check == "healthy", "inactive", "unhealthy"); got != want {
			t.Errorf("a %s connection that is not in use: %q, want %q", check, got, want)
		}
	}
	if _, err := repository.ActivateConnection(connection, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := dashboardStatus(t, server); got != "healthy" {
		t.Errorf("active engine: %q", got)
	}
}

// The status describes the engine that runs use. Another connection that
// answers does not make it healthy, and the component grid, the dashboard and
// the readiness list agree.
func TestEngineStatusDescribesTheEngineInUse(t *testing.T) {
	// "never" is a connection that nobody has tested.
	type connection struct{ kind, endpoint, check string }
	prefect := func(check string) connection { return connection{"prefect", "http://prefect:4200/api", check} }
	other := func(check string) connection { return connection{"prefect", "http://other:4200/api", check} }
	cluster := func(check string) connection { return connection{"kubernetes", "https://cluster", check} }
	for name, tc := range map[string]struct {
		active         *connection
		others         []connection
		address        string
		executor       string
		clusterFails   bool
		want, prefect  string
		missingInSetup bool
		description    string
	}{
		"nothing connected":                          {want: "not_configured", prefect: "pending", missingInSetup: true},
		"connected, never tested":                    {others: []connection{prefect("never")}, want: "not_configured", prefect: "untested", missingInSetup: true},
		"connected, never tested and down":           {others: []connection{prefect("never"), other("unhealthy")}, want: "unhealthy", prefect: "unhealthy"},
		"connected, not in use":                      {others: []connection{prefect("healthy")}, want: "inactive", prefect: "ready"},
		"active and healthy":                         {active: &connection{"prefect", "http://prefect:4200/api", "healthy"}, want: "healthy", prefect: "ready"},
		"active and healthy, another one down":       {active: &connection{"prefect", "http://prefect:4200/api", "healthy"}, others: []connection{other("unhealthy")}, want: "healthy", prefect: "ready"},
		"active one down, another one healthy":       {active: &connection{"prefect", "http://prefect:4200/api", "unhealthy"}, others: []connection{other("healthy")}, want: "unhealthy", prefect: "unhealthy"},
		"active one down, a cluster healthy":         {active: &connection{"prefect", "http://prefect:4200/api", "unhealthy"}, others: []connection{cluster("healthy")}, want: "unhealthy", prefect: "unhealthy"},
		"only a cluster, which starts nothing here":  {others: []connection{cluster("healthy")}, want: "not_configured", prefect: "pending", missingInSetup: true},
		"gateway address, never checked":             {address: "http://prefect:4200/api", want: "configured", prefect: "pending"},
		"gateway address, its connection healthy":    {address: "http://prefect:4200/api/", others: []connection{prefect("healthy")}, want: "healthy", prefect: "ready"},
		"gateway address, its connection down":       {address: "http://prefect:4200/api", others: []connection{prefect("unhealthy"), other("healthy")}, want: "unhealthy", prefect: "unhealthy"},
		"gateway address, its connection not tested": {address: "http://prefect:4200/api", others: []connection{prefect("never")}, want: "configured", prefect: "untested"},
		"gateway address, a failure after a success": {address: "http://prefect:4200/api", others: []connection{prefect("healthy"), prefect("unhealthy")}, want: "unhealthy", prefect: "unhealthy"},
		"gateway address, a success after a failure": {address: "http://prefect:4200/api", others: []connection{prefect("unhealthy"), prefect("healthy"), prefect("never")}, want: "healthy", prefect: "ready"},
		"cluster executor, another engine connected": {executor: "kubernetes", others: []connection{prefect("healthy")}, want: "configured", prefect: "ready", description: "Built-in training needs Prefect, and none is in use."},
		"cluster executor, a gateway answers":        {executor: "kubernetes", others: []connection{{"kubernetes", "http://gateway:8080/api/v1/health", "healthy"}}, want: "configured", prefect: "pending"},
		"cluster executor, a gateway is down":        {executor: "kubernetes", others: []connection{{"kubernetes", "http://gateway:8080/api/v1/health", "unhealthy"}}, want: "configured", prefect: "pending"},
		"cluster executor without a cluster":         {executor: "kubernetes", clusterFails: true, others: []connection{cluster("healthy"), prefect("healthy")}, want: "unhealthy", prefect: "ready"},
		"both engines, Prefect healthy":              {executor: "kubernetes", address: "http://prefect:4200/api", others: []connection{prefect("healthy")}, want: "configured", prefect: "ready", description: "Built-in training runs on Prefect (healthy). Container flows run as Kubernetes Jobs (not checked)."},
		"both engines, Prefect down":                 {executor: "kubernetes", address: "http://prefect:4200/api", others: []connection{prefect("unhealthy")}, want: "unhealthy", prefect: "unhealthy", description: "Prefect (unhealthy). Container flows run as Kubernetes Jobs (not checked)."},
		"both engines, no cluster":                   {executor: "kubernetes", clusterFails: true, address: "http://prefect:4200/api", others: []connection{prefect("healthy")}, want: "unhealthy", prefect: "ready", description: "Prefect (healthy). Container flows run as Kubernetes Jobs (unhealthy)."},
	} {
		t.Setenv("KIONGA_RUNTIME", "")
		t.Setenv("PREFECT_API_URL", tc.address)
		t.Setenv("KIONGA_EXECUTOR", tc.executor)
		useKubernetesExecutor(t, tc.clusterFails)
		repository := store.New()
		add := func(label string, c connection, activate bool) {
			item := connectionFixture(t, repository, label, c.kind, c.endpoint)
			if activate {
				activated, err := repository.ActivateConnection(item, "admin")
				if err != nil {
					t.Fatal(err)
				}
				item = activated
			}
			if c.check == "never" {
				return
			}
			if _, err := repository.RecordConnectionCheck(item, c.check, "checked", "admin"); err != nil {
				t.Fatal(err)
			}
		}
		if tc.active != nil {
			add("active", *tc.active, true)
		}
		for i, c := range tc.others {
			add("other-"+string(rune('a'+i)), c, false)
		}
		server := &Server{store: repository}
		dashboard := decodeInto[api.Dashboard](t, call(t, asAdmin(server.dashboard), http.MethodGet, "/api/v1/dashboard", ""))
		if dashboard.PipelineStatus != tc.want || slices.Contains(dashboard.MissingConnections, "Pipeline Engine") != tc.missingInSetup {
			t.Errorf("%s: dashboard says %q, missing %v; want %q", name, dashboard.PipelineStatus, dashboard.MissingConnections, tc.want)
		}
		components := decodeInto[[]api.Component](t, call(t, asAdmin(server.components), http.MethodGet, "/api/v1/components", ""))
		engine := slices.IndexFunc(components, func(c api.Component) bool { return c.Name == "Pipeline Engine" })
		if engine < 0 || components[engine].Status != tc.want || components[engine].Description == "" || !strings.Contains(components[engine].Description, tc.description) {
			t.Errorf("%s: components %+v, want %q", name, components, tc.want)
		}
		items := readinessFor(repository).Items
		setup := slices.IndexFunc(items, func(item api.ReadinessItem) bool { return item.Key == "prefect" })
		if setup < 0 || items[setup].Status != tc.prefect {
			t.Errorf("%s: readiness %+v, want %q", name, items, tc.prefect)
		}
	}
}

// useKubernetesExecutor replaces the gateway's cluster client for one test.
func useKubernetesExecutor(t *testing.T, fails bool) {
	t.Helper()
	k8sOnce, k8sExecutor, k8sErr = sync.Once{}, nil, nil
	k8sOnce.Do(func() {
		if k8sExecutor = (&k8sexec.Executor{}); fails {
			k8sExecutor, k8sErr = nil, errors.New("no cluster")
		}
	})
	t.Cleanup(func() { k8sOnce, k8sExecutor, k8sErr = sync.Once{}, nil, nil })
}

// Storage that was never set up is not a fault. A set address that does not
// answer is, and only administrators read which variable to check.
func TestStorageSeparatesMissingSetupFromAFault(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/storage/buckets", nil)
	admin := r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}))
	user := r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "ada", Roles: []string{auth.RoleUser}}))
	for name, tc := range map[string]struct {
		address  string
		request  *http.Request
		status   int
		code     string
		variable bool
	}{
		"never set up":         {"", admin, http.StatusConflict, "not_configured", true},
		"never set up, user":   {"", user, http.StatusConflict, "not_configured", false},
		"fault, administrator": {"http://127.0.0.1:1", admin, http.StatusBadGateway, "storage_unreachable", true},
		"fault, ordinary user": {"http://127.0.0.1:1", user, http.StatusBadGateway, "storage_unreachable", false},
	} {
		t.Setenv("STORAGE_PROXY_URL", tc.address)
		response := httptest.NewRecorder()
		writeStorageUnreachable(response, tc.request)
		body := response.Body.String()
		if response.Code != tc.status || !strings.Contains(body, tc.code) || strings.Contains(body, "STORAGE_PROXY_URL") != tc.variable {
			t.Errorf("%s: %d %s", name, response.Code, body)
		}
	}
}

// The gateway sends setup steps and variable names only to people who can
// follow them. Hiding them in the console would not be enough.
func TestSetupStepsReachOnlyPeopleWhoCanFollowThem(t *testing.T) {
	for _, name := range []string{"KIONGA_RUNTIME", "KIONGA_APPLICATIONS_BASE_DOMAIN", "KIONGA_WORKSPACE_NAMESPACE", "SERVING_MANAGER_URL", "MLFLOW_URL", "STORAGE_PROXY_URL", "OPENFAAS_URL"} {
		t.Setenv(name, "")
	}
	server := &Server{store: store.New()}
	project := scaffoldProjectFixture(t, server.store)
	model, err := server.store.RegisterModel(api.RegisterModelRequest{ProjectID: project.ID, Name: "churn", Version: "1", ArtifactURI: "models:/churn/1"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		runtime, method, body string
		handler               http.HandlerFunc
		values                map[string]string
		// reader is somebody who may call the route but not manage connections.
		reader auth.Principal
	}{
		"applications on Compose":     {handler: server.applications, method: http.MethodGet, reader: auth.Principal{Subject: "ada", Roles: []string{auth.RoleUser}, Services: []string{"applications"}}},
		"applications without domain": {handler: server.applications, method: http.MethodGet, runtime: "kubernetes", reader: auth.Principal{Subject: "ada", Roles: []string{auth.RoleUser}, Services: []string{"applications"}}},
		"storage":                     {handler: func(w http.ResponseWriter, r *http.Request) { writeStorageUnreachable(w, r) }, method: http.MethodGet, reader: auth.Principal{Subject: "ada", Roles: []string{auth.RoleUser}, Services: []string{"storage"}}},
		"model serving":               {handler: server.deployModel, method: http.MethodPost, body: `{"canary_weight":0}`, values: map[string]string{"id": model.ID}, reader: auth.Principal{Subject: "eng", Roles: []string{auth.RoleEngineer}}},
		"model input example":         {handler: server.modelInputExample, method: http.MethodGet, values: map[string]string{"id": model.ID}, reader: auth.Principal{Subject: "eng", Roles: []string{auth.RoleEngineer}}},
		"function deployment":         {handler: server.deployFunction, method: http.MethodPost, body: `{"project_id":"` + project.ID + `","name":"score","image":"registry/score:1"}`, reader: auth.Principal{Subject: "eng", Roles: []string{auth.RoleEngineer}}},
		"workspace start":             {handler: server.startWorkspace, method: http.MethodPost, values: map[string]string{"kind": "workbench"}, reader: auth.Principal{Subject: "eng", Roles: []string{auth.RoleEngineer}}},
	} {
		t.Setenv("KIONGA_RUNTIME", tc.runtime)
		for who, person := range map[string]auth.Principal{"administrator": localAdmin, "reader": tc.reader} {
			r := newTestRequest(tc.method, "/api/v1/workspaces/workbench/start", strings.NewReader(tc.body))
			for key, value := range tc.values {
				r.SetPathValue(key, value)
			}
			response := httptest.NewRecorder()
			tc.handler(response, r.WithContext(auth.WithPrincipal(r.Context(), person)))
			answer := decodeInto[struct {
				Error, Message string
				Steps          []string
			}](t, response)
			if response.Code != http.StatusConflict || answer.Error != "not_configured" || answer.Message == "" || answer.Steps == nil {
				t.Errorf("%s for %s: %d %s", name, who, response.Code, response.Body.String())
			}
			if manages := who == "administrator"; (len(answer.Steps) > 0) != manages {
				t.Errorf("%s for %s: steps %q", name, who, answer.Steps)
			}
			if body := response.Body.String(); who == "reader" && regexp.MustCompile(`[A-Z]+_[A-Z_]+`).MatchString(body) {
				t.Errorf("%s names a gateway variable to somebody who cannot set it: %s", name, body)
			}
		}
	}
}

// A workspace that nobody has set up is not a fault. The list and the launch say
// so with a state of their own, and send the steps only to people who can follow
// them.
func TestWorkspaceThatIsNotSetUpNamesTheNextStep(t *testing.T) {
	clean := func() {
		for _, name := range []string{"KIONGA_ENVIRONMENT", "KIONGA_RUNTIME", "KUBERNETES_SERVICE_HOST", "KIONGA_WORKSPACE_NAMESPACE", "KIONGA_WORKSPACE_BASE_DOMAIN", "KIONGA_TRUSTED_WORKSPACE_PROXY", "KIONGA_JUPYTER_UPSTREAM", "KIONGA_IDE_UPSTREAM", "KIONGA_LANGFLOW_UPSTREAM"} {
			t.Setenv(name, "")
		}
	}
	variable := regexp.MustCompile(`[A-Z]+_[A-Z_]+`)
	for name, tc := range map[string]struct {
		env  map[string]string
		step map[string]string
	}{
		"Compose":    {nil, map[string]string{"workbench": "make -C deploy local-up", "ide": "make -C deploy ide-up"}},
		"Kubernetes": {map[string]string{"KIONGA_RUNTIME": "kubernetes"}, map[string]string{"workbench": "KIONGA_WORKSPACE_NAMESPACE", "ide": "KIONGA_WORKSPACE_NAMESPACE"}},
		"production without isolation": {map[string]string{"KIONGA_ENVIRONMENT": "production", "KIONGA_RUNTIME": "kubernetes", "KIONGA_WORKSPACE_NAMESPACE": "workspaces"},
			map[string]string{"workbench": "KIONGA_WORKSPACE_BASE_DOMAIN", "ide": "KIONGA_WORKSPACE_BASE_DOMAIN"}},
	} {
		clean()
		for key, value := range tc.env {
			t.Setenv(key, value)
		}
		for role, manages := range map[string]bool{auth.RoleAdmin: true, auth.RoleOperator: true, auth.RoleEngineer: false} {
			person := auth.Principal{Subject: "someone", Roles: []string{role}}
			server := &Server{store: store.New()}
			for kind, step := range tc.step {
				item := listedWorkspace(t, server, person, kind)
				if item.State != "not_configured" || item.Available || item.Setup == nil || item.Setup.Message == "" {
					t.Fatalf("%s %s for %s: %+v", name, kind, role, item)
				}
				r := newTestRequest(http.MethodPost, "/api/v1/workspaces/"+kind+"/launch", strings.NewReader(`{"project_id":""}`))
				r.SetPathValue("kind", kind)
				launched := httptest.NewRecorder()
				server.launchWorkspace(launched, r.WithContext(auth.WithPrincipal(r.Context(), person)))
				answer := decodeInto[struct {
					Error, Message string
					Steps          []string
				}](t, launched)
				if launched.Code != http.StatusConflict || answer.Error != "not_configured" || answer.Message != item.Setup.Message || !slices.Equal(answer.Steps, item.Setup.Steps) {
					t.Fatalf("%s %s for %s: launch: %d %s", name, kind, role, launched.Code, launched.Body.String())
				}
				all := strings.Join(answer.Steps, " ")
				if manages && !strings.Contains(all, step) {
					t.Fatalf("%s %s for %s: steps %q", name, kind, role, answer.Steps)
				}
				if !manages && (len(answer.Steps) > 0 || variable.MatchString(launched.Body.String()+item.Message) || !strings.Contains(item.Message, "Ask an administrator")) {
					t.Fatalf("%s %s for %s: %s %q", name, kind, role, launched.Body.String(), item.Message)
				}
			}
		}
	}
}

type workspaceItem struct {
	ID, State, Message string
	Available          bool
	Setup              *struct {
		Message string
		Steps   []string
	}
}

// listedWorkspace is one entry of GET /api/v1/workspaces, as person gets it.
func listedWorkspace(t *testing.T, server *Server, person auth.Principal, kind string) workspaceItem {
	t.Helper()
	r := newTestRequest(http.MethodGet, "/api/v1/workspaces", nil)
	response := httptest.NewRecorder()
	server.workspaces(response, r.WithContext(auth.WithPrincipal(r.Context(), person)))
	for _, item := range decodeInto[struct{ Items []workspaceItem }](t, response).Items {
		if item.ID == kind {
			return item
		}
	}
	t.Fatalf("no %s entry: %s", kind, response.Body.String())
	return workspaceItem{}
}

// A workspace that is set up but refused or failing stays a fault. Only people
// who can repair the install read how.
func TestWorkspaceFaultsAreNotSetupGaps(t *testing.T) {
	rejecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer rejecting.Close()
	for _, name := range []string{"KIONGA_ENVIRONMENT", "KIONGA_RUNTIME", "KIONGA_WORKSPACE_NAMESPACE", "KIONGA_JUPYTER_TOKEN", "KIONGA_IDE_PASSWORD"} {
		t.Setenv(name, "")
	}
	server := &Server{store: store.New()}
	engineer := auth.Principal{Subject: "eng", Roles: []string{auth.RoleEngineer}}
	for name, tc := range map[string]struct {
		kind, upstream, state, repair string
	}{
		"rejected":  {"workbench", rejecting.URL + "/{subject}", workspaceUnauthorized, "KIONGA_JUPYTER_TOKEN"},
		"offline":   {"ide", "http://127.0.0.1:1/{subject}", workspaceOffline, "make -C deploy ide-up"},
		"bad entry": {"ide", "ftp://ide/{subject}", workspaceUnavailable, ""},
	} {
		t.Setenv(map[string]string{"workbench": "KIONGA_JUPYTER_UPSTREAM", "ide": "KIONGA_IDE_UPSTREAM"}[tc.kind], tc.upstream)
		for _, person := range []auth.Principal{localAdmin, engineer} {
			item := listedWorkspace(t, server, person, tc.kind)
			if item.State != tc.state || item.Setup != nil || item.Message == "" {
				t.Fatalf("%s for %s: %+v", name, person.Subject, item)
			}
			manages := person.Subject == localAdmin.Subject
			if manages && !strings.Contains(item.Message, tc.repair) {
				t.Fatalf("%s: an administrator is not told how to repair it: %q", name, item.Message)
			}
			if !manages && regexp.MustCompile(`[A-Z]+_[A-Z_]+|make -C|docker`).MatchString(item.Message) {
				t.Fatalf("%s: a person who cannot repair it is told to: %q", name, item.Message)
			}
		}
	}
	// The shared Compose workspace belongs to the local administrator. For
	// others this is a refusal, not a missing setup.
	t.Setenv("KIONGA_IDE_UPSTREAM", "http://ide:8080")
	if item := listedWorkspace(t, server, engineer, "ide"); item.State != workspaceUnavailable || item.Setup != nil {
		t.Fatalf("a refused workspace: %+v", item)
	}
}

func TestResourceProfilesOfferTheSignupServices(t *testing.T) {
	got := decodeInto[struct {
		Services []string `json:"default_services"`
	}](t, call(t, asAdmin((&Server{store: store.New()}).resourceProfiles), http.MethodGet, "/api/v1/admin/resource-profiles", ""))
	if !slices.Equal(got.Services, DefaultSignupServices) || slices.Contains(got.Services, "platform") {
		t.Fatalf("suggested services: %v", got.Services)
	}
}
