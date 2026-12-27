package httpapi

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
)

// The agent list says whether Deploy agent can work on this install, and the
// deployment itself follows the same rule, before anything is recorded.
func TestAgentsAreDeployedOnlyWhereSomethingRunsThem(t *testing.T) {
	engineer := auth.Principal{Subject: "eng", Roles: []string{auth.RoleEngineer}}
	for name, tc := range map[string]struct {
		runtime, shared, mode string
		status                int
	}{
		"Kubernetes":                           {"kubernetes", "", "kubernetes", http.StatusAccepted},
		"Compose with the shared runtime":      {"compose", "http://127.0.0.1:1", "shared", http.StatusAccepted},
		"Kubernetes with the runtime override": {"kubernetes", "http://127.0.0.1:1", "kubernetes", http.StatusAccepted},
		"Compose without a runtime":            {"compose", "", "none", http.StatusConflict},
		"Compose with a blank runtime":         {"compose", "  ", "none", http.StatusConflict},
	} {
		t.Setenv("KIONGA_RUNTIME", tc.runtime)
		t.Setenv("AGENT_RUNTIME_URL", tc.shared)
		for who, person := range map[string]auth.Principal{"administrator": localAdmin, "engineer": engineer} {
			server := &Server{store: store.New()}
			project := scaffoldProjectFixture(t, server.store)
			send := func(handler http.HandlerFunc, method, body string) *httptest.ResponseRecorder {
				r := newTestRequest(method, "/api/v1/agents", strings.NewReader(body))
				response := httptest.NewRecorder()
				handler(response, r.WithContext(auth.WithPrincipal(r.Context(), person)))
				return response
			}
			listed := send(server.agents, http.MethodGet, "")
			page := decodeInto[struct {
				Items      []any
				Deployment struct {
					Mode, Message string
					Steps         []string
				}
			}](t, listed)
			if listed.Code != http.StatusOK || page.Items == nil || page.Deployment.Mode != tc.mode {
				t.Fatalf("%s for %s: list: %d %s", name, who, listed.Code, listed.Body.String())
			}
			if (page.Deployment.Message == "") != (tc.mode == "kubernetes") {
				t.Fatalf("%s for %s: message %q", name, who, page.Deployment.Message)
			}
			deployed := send(server.deployAgent, http.MethodPost, `{"project_id":"`+project.ID+`","name":"support","version":"1","image":"registry/support:1","graph_module":"agents.support:build"}`)
			if deployed.Code != tc.status {
				t.Fatalf("%s for %s: deploy: %d %s", name, who, deployed.Code, deployed.Body.String())
			}
			if tc.status == http.StatusAccepted {
				continue
			}
			refusal := decodeInto[struct {
				Error, Message string
				Steps          []string
			}](t, deployed)
			if refusal.Error != "not_configured" || refusal.Message != page.Deployment.Message || len(refusal.Steps) != len(page.Deployment.Steps) {
				t.Fatalf("%s for %s: the refusal and the list disagree: %s %s", name, who, deployed.Body.String(), listed.Body.String())
			}
			if manages := who == "administrator"; (len(refusal.Steps) > 0) != manages {
				t.Fatalf("%s for %s: steps %q", name, who, refusal.Steps)
			}
			if body := deployed.Body.String() + listed.Body.String(); who == "engineer" && regexp.MustCompile(`[A-Z]+_[A-Z_]+`).MatchString(body) {
				t.Fatalf("%s names a gateway variable to somebody who cannot set it: %s", name, body)
			}
			if agents := server.store.Agents(); len(agents) != 0 {
				t.Fatalf("%s for %s: a refused agent was recorded: %+v", name, who, agents)
			}
		}
	}
	// People who may not deploy agents learn nothing about the install.
	server := &Server{store: store.New()}
	project := scaffoldProjectFixture(t, server.store)
	r := newTestRequest(http.MethodPost, "/api/v1/agents", strings.NewReader(`{"project_id":"`+project.ID+`","name":"support","version":"1","image":"registry/support:1","graph_module":"agents.support:build"}`))
	response := httptest.NewRecorder()
	server.deployAgent(response, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "ada", Roles: []string{auth.RoleUser}})))
	if response.Code != http.StatusForbidden {
		t.Fatalf("a person without the project: %d %s", response.Code, response.Body.String())
	}
}
