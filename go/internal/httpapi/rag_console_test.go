//go:build ragconsole

package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
)

// This opt-in integration test needs the console development dependencies.
// The gateway listens on loopback for the lifetime of the synthetic project.
func TestRAGConsoleThroughGateway(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "langflow")
	t.Setenv("KIONGA_RAG_MODEL_ENABLED", "false")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}}
		f.handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--import", "tsx", "tests/rags.gateway.tsx", server.URL, f.p1)
	cmd.Dir = "../../../frontend"
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("console flow: %v\n%s", err, out)
	}
	t.Log(string(out))
}
