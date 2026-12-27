package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestRemoveConnectionAuthorization(t *testing.T) {
	repository := store.New()
	connection := connectionFixture(t, repository, "tracking", "mlflow", "http://mlflow:5000")
	path := "/api/v1/connections/" + connection.ID
	for name, who := range map[string]auth.Principal{
		"engineer": {Subject: "eng", Roles: []string{auth.RoleEngineer}},
		"viewer":   {Subject: "view", Roles: []string{auth.RoleViewer}},
		"service":  {Subject: "svc", Roles: []string{auth.RoleService}},
		"user":     {Subject: "user", Roles: []string{auth.RoleUser}, Provisioned: true, Services: []string{"platform"}},
		"disabled": {Subject: "gone", Roles: []string{auth.RoleAdmin}, Disabled: true},
		"nobody":   {},
	} {
		if response := call(t, connectionServer(repository, who), http.MethodDelete, path, ""); response.Code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", name, response.Code, response.Body.String())
		}
	}
	if got := storedConnection(t, repository, connection.ID); got != connection {
		t.Fatalf("a refused removal changed the connection: %+v", got)
	}
	ops := auth.Principal{Subject: "ops", Roles: []string{auth.RoleOperator}}
	if response := call(t, connectionServer(repository, ops), http.MethodDelete, path, ""); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("operator: %d %s", response.Code, response.Body.String())
	}
	if events := repository.Audit(); events[0].Action != "connection.removed" || events[0].ResourceID != connection.ID || events[0].Actor != "ops" {
		t.Fatalf("removal was not audited: %+v", events[0])
	}
}

func TestRemoveConnectionRefusesWhatIsInUse(t *testing.T) {
	const token = "private-test-token"
	t.Setenv("KIONGA_PLATFORM_SECRET_PREFECT", token)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("true")) }))
	defer upstream.Close()
	path := filepath.Join(t.TempDir(), "state.json")
	repository := store.New(path)
	admin := connectionServer(repository, localAdmin)
	add := func(name string) api.Connection {
		t.Helper()
		created := call(t, admin, http.MethodPost, "/api/v1/connections", connectionBody(name, "prefect", upstream.URL+"/api", "env:KIONGA_PLATFORM_SECRET_PREFECT"))
		if created.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", created.Code, created.Body.String())
		}
		return decodeInto[api.Connection](t, created)
	}
	remove := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		response := call(t, admin, http.MethodDelete, "/api/v1/connections/"+id, "")
		if body := response.Body.String(); strings.Contains(body, token) || strings.Contains(body, "KIONGA_PLATFORM_SECRET") {
			t.Fatalf("response names the credential: %s", body)
		}
		return response
	}
	activate := func(id string) {
		t.Helper()
		if response := call(t, admin, http.MethodPost, "/api/v1/connections/"+id+"/activate", `{}`); response.Code != http.StatusOK {
			t.Fatalf("activate: %d %s", response.Code, response.Body.String())
		}
	}
	if response := remove("conn-missing"); response.Code != http.StatusNotFound {
		t.Fatalf("unknown id: %d %s", response.Code, response.Body.String())
	}
	old, current := add("old"), add("current")
	activate(old.ID)
	refused := remove(old.ID)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"active_runtime"`) || !strings.Contains(refused.Body.String(), "Use for new operations") {
		t.Fatalf("active runtime: %d %s", refused.Code, refused.Body.String())
	}
	if storedConnection(t, repository, old.ID).ActivatedAt == nil {
		t.Fatal("a refused removal changed the active runtime")
	}
	activate(current.ID)
	if response := remove(old.ID); response.Code != http.StatusNoContent {
		t.Fatalf("replaced runtime: %d %s", response.Code, response.Body.String())
	}
	if response := remove(old.ID); response.Code != http.StatusNotFound {
		t.Fatalf("second removal: %d %s", response.Code, response.Body.String())
	}
	// The gateway keeps using the active one, and a restart brings nothing back.
	for _, reopened := range []store.Repository{repository, store.New(path)} {
		if active := (&Server{store: reopened}).activeConnection("prefect"); active == nil || active.ID != current.ID || len(reopened.Connections()) != 1 {
			t.Fatalf("connections after the removal: %+v", reopened.Connections())
		}
	}
	// The stored reference is gone with the record; the variable is not ours.
	if raw, _ := json.Marshal(repository.Audit()); strings.Contains(string(raw), "KIONGA_PLATFORM_SECRET") {
		t.Fatal("the audit log names the credential reference")
	}
}

// changedOnRead edits a connection right after the handler has read it.
type changedOnRead struct {
	store.Repository
	edit func()
}

func (c *changedOnRead) Connections() []api.Connection {
	items := c.Repository.Connections()
	if edit := c.edit; edit != nil {
		c.edit = nil
		edit()
	}
	return items
}

func TestRemoveConnectionThatChangedMeanwhile(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(store.Repository, api.Connection) error
		code string
	}{
		"edited": {func(r store.Repository, c api.Connection) error {
			_, err := r.UpdateConnection(c.ID, api.CreateConnectionRequest{Name: c.Name, Type: c.Type, Endpoint: "http://repaired:4200/api", SecretRef: "none"}, false, "someone-else")
			return err
		}, "connection_changed"},
		"activated": {func(r store.Repository, c api.Connection) error {
			_, err := r.ActivateConnection(c, "someone-else")
			return err
		}, "active_runtime"},
	} {
		repository := &changedOnRead{Repository: store.New()}
		connection := connectionFixture(t, repository, "pipelines", "prefect", "http://prefect:4200/api")
		repository.edit = func() {
			if err := tc.edit(repository.Repository, connection); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		response := call(t, connectionServer(repository, localAdmin), http.MethodDelete, "/api/v1/connections/"+connection.ID, "")
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), tc.code) {
			t.Fatalf("%s: %d %s", name, response.Code, response.Body.String())
		}
		storedConnection(t, repository, connection.ID)
	}
}

func TestConnectionRemovalIsDocumentedAndRouted(t *testing.T) {
	if !documented(t, "/api/v1/connections/{id}", "delete") {
		t.Fatal("openapi lacks DELETE /api/v1/connections/{id}")
	}
	for _, action := range policy.Catalog() {
		if action.Action == policy.InfraProvision && !strings.Contains(action.Enforced, "DELETE connections/{id}") {
			t.Fatalf("the policy catalog does not say the action covers removal: %+v", action)
		}
	}
	t.Setenv("KIONGA_LOCAL_ROLE", "admin")
	server := testServer()
	id := decodeInto[api.Connection](t, call(t, server, http.MethodPost, "/api/v1/connections", connectionBody("routed", "mlflow", "http://mlflow:5000", "none"))).ID
	if removed := call(t, server, http.MethodDelete, "/api/v1/connections/"+id, ""); removed.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", removed.Code, removed.Body.String())
	}
}
