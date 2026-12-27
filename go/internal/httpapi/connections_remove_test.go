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
	path := removalPath(t, repository, connection.ID)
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
	remove := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		response := call(t, admin, http.MethodDelete, path, "")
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
	if response := remove("/api/v1/connections/conn-missing?version=any"); response.Code != http.StatusNotFound {
		t.Fatalf("unknown id: %d %s", response.Code, response.Body.String())
	}
	old, current := add("old"), add("current")
	activate(old.ID)
	refused := remove(removalPath(t, repository, old.ID))
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"active_runtime"`) || !strings.Contains(refused.Body.String(), "Use for new operations") {
		t.Fatalf("active runtime: %d %s", refused.Code, refused.Body.String())
	}
	if storedConnection(t, repository, old.ID).ActivatedAt == nil {
		t.Fatal("a refused removal changed the active runtime")
	}
	activate(current.ID)
	replaced := removalPath(t, repository, old.ID)
	if response := remove(replaced); response.Code != http.StatusNoContent {
		t.Fatalf("replaced runtime: %d %s", response.Code, response.Body.String())
	}
	if response := remove(replaced); response.Code != http.StatusNotFound {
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
		path := removalPath(t, repository, connection.ID)
		repository.edit = func() {
			if err := tc.edit(repository.Repository, connection); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		response := call(t, connectionServer(repository, localAdmin), http.MethodDelete, path, "")
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), tc.code) {
			t.Fatalf("%s: %d %s", name, response.Code, response.Body.String())
		}
		storedConnection(t, repository, connection.ID)
	}
}

// One administrator opens the confirmation for a broken connection. Another one
// repairs and saves it. The first confirmation then arrives, for a record that
// no longer exists in that form: nothing is removed.
func TestStaleRemovalConfirmationKeepsARepairedConnection(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("true")) }))
	defer upstream.Close()
	t.Setenv("KIONGA_PLATFORM_SECRET_REPAIRED", "private-test-token")
	for name, repair := range map[string]func(admin http.Handler, id string) *httptest.ResponseRecorder{
		"address": func(admin http.Handler, id string) *httptest.ResponseRecorder {
			return call(t, admin, http.MethodPut, "/api/v1/connections/"+id, connectionBody("pipelines", "prefect", "http://repaired:4200/api", "none"))
		},
		"credential": func(admin http.Handler, id string) *httptest.ResponseRecorder {
			return call(t, admin, http.MethodPut, "/api/v1/connections/"+id, connectionBody("pipelines", "prefect", upstream.URL+"/api", "env:KIONGA_PLATFORM_SECRET_REPAIRED"))
		},
		"the service itself": func(admin http.Handler, id string) *httptest.ResponseRecorder {
			return call(t, admin, http.MethodPost, "/api/v1/connections/"+id+"/test", `{}`)
		},
	} {
		repository := store.New()
		admin := connectionServer(repository, localAdmin)
		broken, err := repository.RecordConnectionCheck(connectionFixture(t, repository, "pipelines", "prefect", upstream.URL+"/api"), "unhealthy", "Service could not be reached", "admin")
		if err != nil {
			t.Fatal(err)
		}
		shown := removalPath(t, repository, broken.ID) // the dialog opens
		if saved := repair(admin, broken.ID); saved.Code != http.StatusOK {
			t.Fatalf("%s: repair: %d %s", name, saved.Code, saved.Body.String())
		}
		repaired := storedConnection(t, repository, broken.ID)
		stale := call(t, admin, http.MethodDelete, shown, "")
		if stale.Code != http.StatusConflict {
			t.Fatalf("%s: a stale confirmation: %d %s", name, stale.Code, stale.Body.String())
		}
		answer := decodeInto[struct {
			Error, Message string
			Latest         struct{ ID, Endpoint, Status, Version string }
		}](t, stale)
		if answer.Error != "connection_changed" || !strings.Contains(answer.Message, "Nothing was removed") || answer.Latest.Endpoint != repaired.Endpoint || answer.Latest.Status != repaired.Status {
			t.Fatalf("%s: the refusal does not show the current record: %s", name, stale.Body.String())
		}
		if got := storedConnection(t, repository, broken.ID); got != repaired {
			t.Fatalf("%s: a refused removal changed the connection: %+v", name, got)
		}
		for _, event := range repository.Audit() {
			if event.Action == "connection.removed" {
				t.Fatalf("%s: a refused removal was audited: %+v", name, event)
			}
		}
		// Confirming what the refusal showed removes it.
		if again := call(t, admin, http.MethodDelete, "/api/v1/connections/"+broken.ID+"?version="+answer.Latest.Version, ""); again.Code != http.StatusNoContent {
			t.Fatalf("%s: a new confirmation: %d %s", name, again.Code, again.Body.String())
		}
	}
}

func TestRemoveConnectionNeedsAVersion(t *testing.T) {
	repository := store.New()
	connection := connectionFixture(t, repository, "tracking", "mlflow", "http://mlflow:5000")
	for query, code := range map[string]string{"": "version_required", "?version=": "version_required", "?version=*": "connection_changed", "?version=undefined": "connection_changed"} {
		response := call(t, connectionServer(repository, localAdmin), http.MethodDelete, "/api/v1/connections/"+connection.ID+query, "")
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"`+code+`"`) {
			t.Fatalf("%q: %d %s", query, response.Code, response.Body.String())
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
	created := decodeInto[struct{ ID, Version string }](t, call(t, server, http.MethodPost, "/api/v1/connections", connectionBody("routed", "mlflow", "http://mlflow:5000", "none")))
	if removed := call(t, server, http.MethodDelete, "/api/v1/connections/"+created.ID+"?version="+created.Version, ""); removed.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", removed.Code, removed.Body.String())
	}
}
