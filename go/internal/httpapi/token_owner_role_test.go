package httpapi

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// tokenWrites are ordinary write requests a token with every matching service
// scope may make when its owner may.
var tokenWrites = []struct{ method, path, body string }{
	{http.MethodPost, "/api/v1/projects", `{"name":"token project","template":"blank"}`},
	{http.MethodPut, "/api/v1/projects/prj-demo/repository", `{"url":"https://github.com/acme/project.git","default_branch":"main"}`},
	{http.MethodPost, "/api/v1/pipelines/definitions", `{"project_id":"prj-demo","name":"token flow","version":"1","execution_mode":"prefect","jobs":[{"name":"train","kind":"container","image":"ghcr.io/acme/train:1"}]}`},
	{http.MethodPost, "/api/v1/features", `{"name":"token_features","entity":"customer","fields":[{"name":"total","type":"float"}],"source":"s3://bucket/data.parquet","ttl_seconds":3600}`},
	{http.MethodPost, "/api/v1/models", `{"project_id":"prj-demo","name":"token-model","version":"1","artifact_uri":"models:/token-model/1","metrics":{"accuracy":0.9}}`},
	{http.MethodPost, "/api/v1/tools", `{"name":"token_tool","version":"1.0.0","description":"A tool registered through a token","input_schema":{"type":"object"}}`},
}

var tokenServices = []string{"projects", "git", "pipelines", "features", "models", "catalog"}

type tokenFixture struct {
	t          *testing.T
	repository *store.Store
	handler    http.Handler
}

// newTokenFixture serves the API as the gateway does: API token resolution in
// front of the router with its role middleware.
func newTokenFixture(t *testing.T) tokenFixture {
	t.Helper()
	repository := store.New()
	static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
	return tokenFixture{t, repository, auth.APITokenMiddleware(repository.ResolveAPIToken, New(repository, static))}
}

func (f tokenFixture) setRole(role string) {
	f.t.Helper()
	if _, err := f.repository.UpsertUserAccess("owner", api.UpsertUserAccessRequest{
		Email: "owner@example.com", Role: role, Services: append([]string{"workbench"}, tokenServices...), ProjectIDs: []string{"prj-demo"},
		Storage: api.StorageGrant{SizeGB: 100},
		Compute: api.ComputeGrant{VCPUs: 8, MemoryGB: 32, MaxVMs: 4, MaxProjects: 5, MaxRuns: 5},
	}, "admin"); err != nil {
		f.t.Fatal(err)
	}
}

// createToken makes the key through the API as its signed-in owner.
func (f tokenFixture) createToken() string {
	f.t.Helper()
	body, _ := json.Marshal(api.CreateAPITokenRequest{Name: "laptop CLI", Services: tokenServices, ProjectIDs: []string{"prj-demo"}, ExpiresInDays: 30})
	request := newTestRequest(http.MethodPost, "/api/v1/settings/tokens", strings.NewReader(string(body)))
	request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "owner", Roles: []string{auth.RoleUser}}))
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	var created api.CreatedAPIToken
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || response.Code != http.StatusCreated {
		f.t.Fatalf("create token = %d: %s", response.Code, response.Body.String())
	}
	return created.Secret
}

func (f tokenFixture) call(secret, method, path, body string) *httptest.ResponseRecorder {
	request := newTestRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+secret)
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func (f tokenFixture) expectWrites(secret string, allowed bool) {
	f.t.Helper()
	for _, write := range tokenWrites {
		response := f.call(secret, write.method, write.path, write.body)
		if succeeded := response.Code >= 200 && response.Code < 300; succeeded != allowed || (!allowed && response.Code != http.StatusForbidden) {
			f.t.Errorf("%s %s = %d, want allowed=%v: %s", write.method, write.path, response.Code, allowed, response.Body.String())
		}
	}
}

func (f tokenFixture) expectReads(secret string) {
	f.t.Helper()
	for _, path := range []string{"/api/v1/me", "/api/v1/projects/prj-demo", "/api/v1/pipelines/definitions", "/api/v1/features", "/api/v1/models", "/api/v1/catalog"} {
		if response := f.call(secret, http.MethodGet, path, ""); response.Code != http.StatusOK {
			f.t.Errorf("GET %s = %d, want 200: %s", path, response.Code, response.Body.String())
		}
	}
	// The token's own service list still limits reads, whatever the role.
	if response := f.call(secret, http.MethodGet, "/api/v1/agents", ""); response.Code != http.StatusForbidden {
		f.t.Errorf("GET /api/v1/agents outside the token's services = %d, want 403", response.Code)
	}
}

func TestAPITokenOfViewerIsReadOnly(t *testing.T) {
	f := newTokenFixture(t)
	f.setRole(auth.RoleViewer)
	secret := f.createToken()
	f.expectReads(secret)
	f.expectWrites(secret, false)
}

func TestAPITokenLosesWritesWhenOwnerBecomesViewer(t *testing.T) {
	for _, role := range []string{auth.RoleUser, auth.RoleEngineer, auth.RoleOperator, auth.RoleAdmin} {
		t.Run(role, func(t *testing.T) {
			f := newTokenFixture(t)
			f.setRole(role)
			secret := f.createToken()
			f.expectReads(secret)
			f.expectWrites(secret, true)
			f.setRole(auth.RoleViewer)
			f.expectReads(secret)
			f.expectWrites(secret, false)
		})
	}
}

// The same key writes again once its owner may write again.
func TestAPITokenWritesAgainWhenViewerBecomesWriter(t *testing.T) {
	for _, role := range []string{auth.RoleUser, auth.RoleEngineer, auth.RoleOperator, auth.RoleAdmin} {
		t.Run(role, func(t *testing.T) {
			f := newTokenFixture(t)
			f.setRole(auth.RoleViewer)
			secret := f.createToken()
			f.expectWrites(secret, false)
			f.setRole(role)
			f.expectReads(secret)
			f.expectWrites(secret, true)
		})
	}
}

// A viewer may ask for access when signed in, so their key may too.
func TestAPITokenOfViewerMayRequestAccess(t *testing.T) {
	f := newTokenFixture(t)
	f.setRole(auth.RoleViewer)
	response := f.call(f.createToken(), http.MethodPost, "/api/v1/access-requests", `{"reason":"Need model registry access","requested_services":["models"]}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("access request = %d, want 201: %s", response.Code, response.Body.String())
	}
}

// The bootstrap administrator signs in, has no profile, and makes a key. The
// whole sign-in chain of the gateway is in front of the API.
func TestBootstrapAdministratorTokenAndServiceCredential(t *testing.T) {
	t.Setenv("KIONGA_LOCAL_ROLE", "")
	t.Setenv("KIONGA_INTERNAL_TOKEN", "test-internal-token")
	f, lookup := newLookupFixture(t)
	static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
	signIn, err := auth.NewAuthenticator(nil, nil, auth.NewLocalSessionManager("admin", "test-password", f.repository), nil)
	if err != nil {
		t.Fatal(err)
	}
	f.handler = auth.APITokenMiddleware(f.repository.ResolveAPIToken, signIn.Handler(New(lookup, static)))
	login := httptest.NewRequest(http.MethodPost, "/auth/local/login", strings.NewReader("username=admin&password=test-password"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	signedIn := httptest.NewRecorder()
	f.handler.ServeHTTP(signedIn, login)
	cookies := signedIn.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("sign-in = %d without a session: %s", signedIn.Code, signedIn.Header().Get("Location"))
	}
	request := newTestRequest(http.MethodPost, "/api/v1/settings/tokens", strings.NewReader(`{"name":"automation","services":["catalog"],"expires_in_days":30}`))
	request.AddCookie(cookies[0])
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	var created api.CreatedAPIToken
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || response.Code != http.StatusCreated {
		t.Fatalf("create token = %d: %s", response.Code, response.Body.String())
	}
	registerTool := func(secret, name string, want int) {
		t.Helper()
		body := `{"name":"` + name + `","version":"1.0.0","description":"A tool registered through a token","input_schema":{"type":"object"}}`
		if response := f.call(secret, http.MethodPost, "/api/v1/tools", body); response.Code != want {
			t.Errorf("register %s = %d, want %d: %s", name, response.Code, want, response.Body.String())
		}
	}
	registerTool(created.Secret, "bootstrap_tool", http.StatusCreated)
	if response := f.call(created.Secret, http.MethodGet, "/api/v1/models", ""); response.Code != http.StatusForbidden {
		t.Errorf("GET models outside the token's services = %d, want 403", response.Code)
	}

	// Platform services have no profile and are never looked up.
	lookup.err = errLookup
	registerTool("test-internal-token", "service_tool", http.StatusForbidden)
	if response := f.call("test-internal-token", http.MethodPost, "/api/v1/models", `{"project_id":"prj-demo","name":"trained-model","version":"1","artifact_uri":"models:/trained-model/1","metrics":{"accuracy":0.9}}`); response.Code != http.StatusCreated {
		t.Errorf("service registers a model = %d, want 201: %s", response.Code, response.Body.String())
	}
	lookup.err = nil

	// Giving the bootstrap administrator a viewer profile limits the key.
	if _, err := f.repository.UpsertUserAccess("admin", api.UpsertUserAccessRequest{Email: "admin@example.com", Role: auth.RoleViewer, Services: []string{"catalog"}}, "root"); err != nil {
		t.Fatal(err)
	}
	registerTool(created.Secret, "late_tool", http.StatusForbidden)
}

// The policy layer agrees with the role gate: a viewer's token does not hold
// write actions in the access explanation either, and keeps its reads.
func TestAPITokenPolicyFollowsOwnerRole(t *testing.T) {
	f := newTokenFixture(t)
	f.setRole(auth.RoleUser)
	secret := f.createToken()
	explain := func(action string) bool {
		t.Helper()
		response := f.call(secret, http.MethodGet, "/api/v1/iam/explain?action="+action+"&resource="+policy.PipelineResource("prj-demo", "flow"), "")
		var body struct {
			Decision policy.Decision `json:"decision"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusOK {
			t.Fatalf("explain %s = %d: %s", action, response.Code, response.Body.String())
		}
		return body.Decision.Allowed
	}
	for _, step := range []struct {
		role  string
		write bool
	}{{auth.RoleUser, true}, {auth.RoleEngineer, true}, {auth.RoleOperator, true}, {auth.RoleAdmin, true}, {auth.RoleViewer, false}} {
		f.setRole(step.role)
		if !explain(policy.PipelineRead) || !explain(policy.LogsRead) {
			t.Errorf("%s: token lost a read action its owner has", step.role)
		}
		for _, action := range []string{policy.PipelineWrite, policy.PipelineRun} {
			if got := explain(action); got != step.write {
				t.Errorf("%s: %s allowed = %v, want %v", step.role, action, got, step.write)
			}
		}
	}
}

// Every role that may write leaves the token's own baseline unchanged, so a
// token of such an owner keeps exactly the actions it had.
func TestOwnerRoleLimitKeepsBaselineOfWritingRoles(t *testing.T) {
	repository := store.New()
	services := append([]string{"agents", "functions", "langflow", "storage", "overview"}, tokenServices...)
	token := auth.Principal{Subject: "owner", Roles: []string{auth.RoleUser}, Services: services, ProjectIDs: []string{"prj-demo"}, Provisioned: true, Credential: "api_token"}
	scope := token.ProjectIDs
	unlimited := baselineBindings(token, scope)
	for _, role := range []string{auth.RoleUser, auth.RoleEngineer, auth.RoleOperator, auth.RoleAdmin} {
		if _, err := repository.UpsertUserAccess("owner", api.UpsertUserAccessRequest{Email: "owner@example.com", Role: role, Services: services, ProjectIDs: token.ProjectIDs}, "admin"); err != nil {
			t.Fatal(err)
		}
		token.OwnerRoles = []string{role}
		if limited := baselineBindings(token, scope); !reflect.DeepEqual(limited, unlimited) {
			t.Errorf("%s: baseline changed\n got %+v\nwant %+v", role, limited, unlimited)
		}
	}
	token.OwnerRoles = []string{}
	if bindings := baselineBindings(token, scope); len(bindings) != 1 || len(bindings[0].Policy.Statements) != 0 {
		t.Errorf("an owner without any role must leave no allowed action: %+v", bindings)
	}
}

// An owner without a profile is an identity-provider or bootstrap
// administrator; their token keeps its own scopes.
func TestAPITokenOfOwnerWithoutProfileKeepsItsScopes(t *testing.T) {
	f := newTokenFixture(t)
	created, err := f.repository.CreateAPIToken("directory-admin", api.CreateAPITokenRequest{Name: "automation", Services: []string{"features", "catalog"}, ExpiresInDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	for _, write := range tokenWrites {
		want := http.StatusForbidden
		if write.path == "/api/v1/features" || write.path == "/api/v1/tools" {
			want = http.StatusCreated
		}
		if response := f.call(created.Secret, write.method, write.path, write.body); response.Code != want {
			t.Errorf("%s %s = %d, want %d: %s", write.method, write.path, response.Code, want, response.Body.String())
		}
	}
}
