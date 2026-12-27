package httpapi

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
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

func TestWorkspaceThatIsNotSetUpNamesTheNextStep(t *testing.T) {
	for _, name := range []string{"KIONGA_ENVIRONMENT", "KIONGA_WORKSPACE_NAMESPACE", "KIONGA_JUPYTER_UPSTREAM", "KIONGA_IDE_UPSTREAM"} {
		t.Setenv(name, "")
	}
	for kind, variable := range map[string]string{"workbench": "KIONGA_JUPYTER_UPSTREAM", "ide": "KIONGA_IDE_UPSTREAM"} {
		for role, want := range map[string]string{auth.RoleAdmin: "Set " + variable + " on the gateway", auth.RoleOperator: "Set " + variable, auth.RoleUser: "Ask an administrator", auth.RoleEngineer: "Ask an administrator"} {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces", nil)
			_, err := workspaceTarget(kind, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "someone", Roles: []string{role}})))
			if err == nil || !strings.Contains(err.Error(), want) || (want == "Ask an administrator" && strings.Contains(err.Error(), "KIONGA_")) {
				t.Errorf("%s for %s: %v", kind, role, err)
			}
		}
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
