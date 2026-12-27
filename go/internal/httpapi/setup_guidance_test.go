package httpapi

import (
	"net/http"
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
