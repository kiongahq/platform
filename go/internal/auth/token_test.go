package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestAPITokenMiddlewareCreatesScopedPrincipal(t *testing.T) {
	resolver := func(secret string) (api.APIToken, error) {
		if secret != "nxs_test_secret" {
			return api.APIToken{}, errors.New("invalid")
		}
		return api.APIToken{ID: "tok-1", Subject: "user-1", Services: []string{"projects"}, ProjectIDs: []string{"prj-one"}, ExpiresAt: time.Now().Add(time.Hour)}, nil
	}
	handler := APITokenMiddleware(resolver, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFrom(r.Context())
		if !ok || principal.Credential != "api_token" || principal.TokenID != "tok-1" || principal.Subject != "user-1" {
			t.Fatalf("unexpected principal: %+v", principal)
		}
		w.WriteHeader(http.StatusOK)
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	request.Header.Set("Authorization", "Bearer nxs_test_secret")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
}

// A token whose owner is suspended is refused by RBAC even before the store
// marks the token revoked.
func TestRBACRefusesTokenOfSuspendedOwnerAndNarrowsServices(t *testing.T) {
	disabled := false
	resolver := func(Principal) ([]string, []string, []string, bool, bool, error) {
		return []string{RoleUser}, []string{"projects"}, nil, disabled, true, nil
	}
	var seen Principal
	handler := RBACWithResolver(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = PrincipalFrom(r.Context())
	}), resolver)
	token := Principal{Subject: "alice", Roles: []string{RoleUser}, Services: []string{"projects", "pipelines"}, Provisioned: true, Credential: "api_token"}
	serve := func(path string) int {
		request := httptest.NewRequest(http.MethodGet, path, nil).WithContext(WithPrincipal(context.Background(), token))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Code
	}
	if code := serve("/api/v1/projects"); code != http.StatusOK || len(seen.Services) != 1 || seen.Services[0] != "projects" {
		t.Fatalf("token services must be narrowed to the owner's: %d %v", code, seen.Services)
	}
	if code := serve("/api/v1/pipelines/runs"); code != http.StatusForbidden {
		t.Fatalf("service the owner lost = %d, want 403", code)
	}
	disabled = true
	if code := serve("/api/v1/projects"); code != http.StatusForbidden {
		t.Fatalf("suspended owner's token = %d, want 403", code)
	}
}

// A token may do exactly what both its own scopes and its owner's current
// roles allow, on every kind of route: it is never wider than before the owner
// limit and never wider than the owner.
func TestTokenIsLimitedToOwnerRoles(t *testing.T) {
	services := []string{"overview", "projects", "git", "pipelines", "models", "agents", "features", "functions", "applications", "langflow", "catalog", "storage", "platform", "realtime"}
	paths := []string{
		"/api/v1/me", "/api/v1/dashboard", "/api/v1/access-requests", "/api/v1/settings/tokens", "/api/v1/iam/explain", "/api/v1/admin/users", "/api/v1/audit",
		"/api/v1/projects", "/api/v1/projects/p/repository", "/api/v1/pipelines/definitions", "/api/v1/pipelines/submit", "/api/v1/pipelines/runs/r/steps", "/api/v1/logs",
		"/api/v1/models", "/api/v1/models/m/deploy", "/api/v1/agents", "/api/v1/agents/a/invoke", "/api/v1/agent-designs", "/api/v1/agent-teams", "/api/v1/team-runs", "/api/v1/traces",
		"/api/v1/features", "/api/v1/features/f/materialized", "/api/v1/functions", "/api/v1/functions/f/invoke", "/api/v1/applications", "/api/v1/tools", "/api/v1/catalog",
		"/api/v1/knowledge-bases", "/api/v1/rags", "/api/v1/langflow-snapshots/s/invoke", "/api/v1/langflow-snapshots/s/publish", "/api/v1/storage/buckets", "/api/v1/connections",
		"/api/v1/realtime/demo", "/api/v1/editorial/posts", "/api/v1/workspaces/langflow/start", "/workspaces/langflow/",
	}
	scopes := [][]string{services, {"projects"}, {}}
	for _, roles := range [][]string{{RoleUser}, {RoleViewer}, {RoleEngineer}, {RoleOperator}, {RoleAdmin}, {RoleViewer, RoleEngineer}, {RoleViewer, RoleUser}, {""}, {}, nil} {
		for _, scope := range scopes {
			token := Principal{Subject: "alice", Roles: []string{RoleUser}, Services: scope, Provisioned: true, Credential: "api_token"}
			owner := Principal{Subject: "alice", Roles: roles, Services: services, Provisioned: true}
			reached := false
			handler := RBACWithResolver(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }),
				func(Principal) ([]string, []string, []string, bool, bool, error) {
					return roles, services, nil, false, true, nil
				})
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
				for _, path := range paths {
					reached = false
					request := httptest.NewRequest(method, path, nil)
					handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(WithPrincipal(context.Background(), token)))
					if want := Allowed(token, method, path) && Allowed(owner, method, path); reached != want {
						t.Errorf("owner %q, scope %v: %s %s allowed = %v, want %v", roles, scope, method, path, reached, want)
					}
				}
			}
		}
	}
}

// Only a key that is certainly unknown is an invalid key. When the keys cannot
// be read the caller is asked to try again, without the cause.
func TestAPITokenMiddlewareTellsAFailedLookupFromAnInvalidToken(t *testing.T) {
	for _, test := range []struct {
		err  error
		want int
	}{{store.ErrNotFound, http.StatusUnauthorized}, {errors.New("dial db.internal: connection refused"), http.StatusServiceUnavailable}} {
		handler := APITokenMiddleware(func(string) (api.APIToken, error) { return api.APIToken{}, test.err },
			http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the request went through") }))
		request := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
		request.Header.Set("Authorization", "Bearer nxs_test_secret")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.want || strings.Contains(response.Body.String(), "db.internal") {
			t.Errorf("%v: %d %s, want %d without the cause", test.err, response.Code, response.Body.String(), test.want)
		}
	}
}

// A public read looks nobody up, and the handler gets no identity whose role
// was not checked.
func TestPublicReadsSkipTheProfileLookup(t *testing.T) {
	lookups, reached := 0, 0
	var seen Principal
	handler := RBACWithResolver(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		reached++
		seen, _ = PrincipalFrom(r.Context())
	}), func(Principal) ([]string, []string, []string, bool, bool, error) {
		lookups++
		return nil, nil, nil, false, false, errors.New("connection refused")
	})
	serve := func(principal Principal, method, path string) int {
		request := httptest.NewRequest(method, path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(WithPrincipal(request.Context(), principal)))
		return response.Code
	}
	for _, principal := range []Principal{
		{Subject: "alice", Roles: []string{RoleAdmin}},
		{Subject: "alice", Roles: []string{RoleUser}, Credential: "api_token"},
	} {
		for _, path := range []string{"/api/v1/blogs", "/api/v1/blogs/article"} {
			if code := serve(principal, http.MethodGet, path); code != http.StatusOK || lookups != 0 {
				t.Errorf("GET %s = %d after %d lookups, want 200 after none", path, code, lookups)
			}
			if seen.Subject != "" || len(seen.Roles) != 0 {
				t.Errorf("GET %s passed on an unchecked identity: %+v", path, seen)
			}
		}
		served := reached
		for _, call := range [][2]string{{http.MethodPost, "/api/v1/blogs"}, {http.MethodPut, "/api/v1/blogs/article"}, {http.MethodDelete, "/api/v1/blogs/article"}, {http.MethodGet, "/api/v1/blogsx"}, {http.MethodGet, "/api/v1/projects"}, {http.MethodGet, "/api/v1/editorial/posts"}} {
			if code := serve(principal, call[0], call[1]); code != http.StatusServiceUnavailable {
				t.Errorf("%s %s = %d, want 503", call[0], call[1], code)
			}
		}
		if reached != served {
			t.Error("a protected route was served without a profile")
		}
		lookups = 0
	}
}
