package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// connectionServer serves the connection routes as one principal, through
// the same authorization the gateway applies.
func connectionServer(repository store.Repository, as auth.Principal) http.Handler {
	s := &Server{store: repository}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/connections", s.connections)
	mux.HandleFunc("POST /api/v1/connections", s.createConnection)
	mux.HandleFunc("PUT /api/v1/connections/{id}", s.updateConnection)
	mux.HandleFunc("DELETE /api/v1/connections/{id}", s.removeConnection)
	mux.HandleFunc("POST /api/v1/connections/{id}/test", s.testConnection)
	mux.HandleFunc("POST /api/v1/connections/{id}/activate", s.activateConnection)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), as)))
	})
}

func connectionFixture(t *testing.T, repository store.Repository, name, kind, endpoint string) api.Connection {
	t.Helper()
	item, err := repository.CreateConnection(api.CreateConnectionRequest{Name: name, Type: kind, Endpoint: endpoint, SecretRef: "none"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func storedConnection(t *testing.T, repository store.Repository, id string) api.Connection {
	t.Helper()
	for _, item := range repository.Connections() {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("connection %s not found", id)
	return api.Connection{}
}

// shownPath is the address that edits or removes a connection as the list shows
// it to a person now.
func shownPath(t *testing.T, repository store.Repository, id string) string {
	t.Helper()
	list := decodeInto[struct {
		Items []struct{ ID, Version string }
	}](t, call(t, connectionServer(repository, localAdmin), http.MethodGet, "/api/v1/connections", ""))
	for _, item := range list.Items {
		if item.ID == id {
			return "/api/v1/connections/" + id + "?version=" + item.Version
		}
	}
	t.Fatalf("connection %s is not listed", id)
	return ""
}

func connectionBody(name, kind, endpoint, secretRef string) string {
	return `{"name":"` + name + `","type":"` + kind + `","endpoint":"` + endpoint + `","secret_ref":"` + secretRef + `"}`
}

func TestUpdateConnectionAuthorization(t *testing.T) {
	repository := store.New()
	connection := connectionFixture(t, repository, "tracking", "mlflow", "http://mlflow:5000")
	body := connectionBody("tracking-2", "mlflow", "http://mlflow:5000", "none")
	denied := map[string]auth.Principal{
		"engineer": {Subject: "eng", Roles: []string{auth.RoleEngineer}},
		"viewer":   {Subject: "view", Roles: []string{auth.RoleViewer}},
		"service":  {Subject: "svc", Roles: []string{auth.RoleService}},
		"user":     {Subject: "user", Roles: []string{auth.RoleUser}, Provisioned: true, Services: []string{"platform"}},
		"disabled": {Subject: "gone", Roles: []string{auth.RoleAdmin}, Disabled: true},
		"nobody":   {},
	}
	for name, who := range denied {
		// The same people cannot create a connection either.
		if created := call(t, connectionServer(repository, who), http.MethodPost, "/api/v1/connections", connectionBody("made-by-"+name, "mlflow", "http://x", "none")); created.Code != http.StatusForbidden {
			t.Fatalf("%s create: %d %s", name, created.Code, created.Body.String())
		}
		if response := call(t, connectionServer(repository, who), http.MethodPut, shownPath(t, repository, connection.ID), body); response.Code != http.StatusForbidden {
			t.Fatalf("%s update: %d %s", name, response.Code, response.Body.String())
		}
	}
	if got := storedConnection(t, repository, connection.ID); got.Name != "tracking" {
		t.Fatalf("a refused update changed the connection: %+v", got)
	}
	for index, who := range []auth.Principal{{Subject: "root", Roles: []string{auth.RoleAdmin}}, {Subject: "ops", Roles: []string{auth.RoleOperator}}} {
		name := []string{"tracking-admin", "tracking-operator"}[index]
		response := call(t, connectionServer(repository, who), http.MethodPut, shownPath(t, repository, connection.ID), connectionBody(name, "mlflow", "http://mlflow:5000", "none"))
		if response.Code != http.StatusOK || decodeInto[api.Connection](t, response).Name != name {
			t.Fatalf("%s update: %d %s", who.Subject, response.Code, response.Body.String())
		}
	}
	events := repository.Audit()
	if len(events) == 0 || events[0].Action != "connection.updated" || events[0].ResourceID != connection.ID || events[0].Actor != "ops" {
		t.Fatalf("update was not audited: %+v", events)
	}
}

func TestUpdateConnectionValidationAndUniqueness(t *testing.T) {
	repository := store.New()
	admin := connectionServer(repository, localAdmin)
	connection := connectionFixture(t, repository, "tracking", "mlflow", "http://mlflow:5000")
	connectionFixture(t, repository, "Events", "kafka", "http://kafka-rest:8082")
	cases := []struct {
		name, body string
		status     int
	}{
		{"missing name", connectionBody("", "mlflow", "http://mlflow:5000", "none"), 422},
		{"missing type", connectionBody("tracking", "", "http://mlflow:5000", "none"), 422},
		{"missing secret reference", connectionBody("tracking", "mlflow", "http://mlflow:5000", ""), 422},
		{"unknown field", `{"name":"tracking","type":"mlflow","endpoint":"http://x","secret_ref":"none","status":"healthy"}`, 400},
		{"activation cannot be written", `{"name":"tracking","type":"mlflow","endpoint":"http://x","secret_ref":"none","activated_at":"2026-01-01T00:00:00Z"}`, 400},
		{"name of another connection", connectionBody("Events", "mlflow", "http://mlflow:5000", "none"), 409},
		{"name of another connection in another case", connectionBody("EVENTS", "mlflow", "http://mlflow:5000", "none"), 409},
	}
	for _, tc := range cases {
		if response := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), tc.body); response.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.name, response.Code, response.Body.String())
		}
	}
	if response := call(t, admin, http.MethodPut, "/api/v1/connections/conn-missing", connectionBody("other", "mlflow", "http://x", "none")); response.Code != 404 {
		t.Fatalf("missing connection: %d %s", response.Code, response.Body.String())
	}
	if got := storedConnection(t, repository, connection.ID); got != connection {
		t.Fatalf("refused updates changed the connection: %+v", got)
	}

	// Saving under its own name is not a conflict; a rename keeps the last check.
	if _, err := repository.UpdateConnectionStatus(connection.ID, "healthy", "Connection succeeded", "admin"); err != nil {
		t.Fatal(err)
	}
	renamed := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), connectionBody("Tracking", "mlflow", "http://mlflow:5000", "none"))
	if got := decodeInto[api.Connection](t, renamed); renamed.Code != 200 || got.Name != "Tracking" || got.Status != "healthy" || got.ID != connection.ID {
		t.Fatalf("rename: %d %s", renamed.Code, renamed.Body.String())
	}
	// A new address has not been checked: pending until Test runs.
	moved := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), connectionBody("Tracking", "mlflow", "http://mlflow-2:5000", "none"))
	if got := decodeInto[api.Connection](t, moved); moved.Code != 200 || got.Endpoint != "http://mlflow-2:5000" || got.Status != "pending" || got.CheckedAt != nil {
		t.Fatalf("address change: %d %s", moved.Code, moved.Body.String())
	}
}

func TestUpdateConnectionRefusesGatewaySecret(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://gateway-private")
	t.Setenv("KIONGA_INTERNAL_TOKEN", "gateway-private")
	stub, hits, seen := secretStub(t)
	repository := store.New()
	admin := connectionServer(repository, localAdmin)
	connection := connectionFixture(t, repository, "pipelines", "prefect", stub.URL)
	for _, ref := range []string{"env:DATABASE_URL", "env:KIONGA_INTERNAL_TOKEN", "env:HOME"} {
		response := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), connectionBody("pipelines", "prefect", stub.URL, ref))
		if response.Code != 422 || strings.Contains(response.Body.String(), "gateway-private") {
			t.Fatalf("%s: %d %s", ref, response.Code, response.Body.String())
		}
		// Exactly what create answers for the same reference.
		created := call(t, admin, http.MethodPost, "/api/v1/connections", connectionBody("stolen", "prefect", stub.URL, ref))
		if created.Code != response.Code || created.Body.String() != response.Body.String() {
			t.Fatalf("%s: create answered %d %s, update %d %s", ref, created.Code, created.Body.String(), response.Code, response.Body.String())
		}
	}
	if got := storedConnection(t, repository, connection.ID); got.SecretRef != "none" {
		t.Fatalf("a refused reference was saved: %+v", got)
	}
	if hits.Load() != 0 || seen.Load() != "" {
		t.Fatalf("hits=%d credential=%q", hits.Load(), seen.Load())
	}
	permitted := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), connectionBody("pipelines", "prefect", stub.URL, "env:KIONGA_PLATFORM_SECRET_PREFECT"))
	if permitted.Code != 200 || decodeInto[api.Connection](t, permitted).SecretRef != "env:KIONGA_PLATFORM_SECRET_PREFECT" {
		t.Fatalf("permitted reference: %d %s", permitted.Code, permitted.Body.String())
	}
}

func TestUpdateActiveRuntimeIsVerifiedBeforeItChanges(t *testing.T) {
	var healthy atomic.Bool
	healthy.Store(true)
	var checks atomic.Int64
	upstream := func(token string) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			checks.Add(1)
			if r.URL.Path != "/api/health" || r.Header.Get("Authorization") != token || !healthy.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte("true"))
		}))
		t.Cleanup(server.Close)
		return server
	}
	first, second := upstream(""), upstream("Bearer private-test-token")
	t.Setenv("KIONGA_PLATFORM_SECRET_PREFECT", "private-test-token")
	repository := store.New()
	admin := connectionServer(repository, localAdmin)
	connection := connectionFixture(t, repository, "pipelines", "prefect", first.URL+"/api")
	path := "/api/v1/connections/" + connection.ID
	if activated := call(t, admin, http.MethodPost, path+"/activate", `{}`); activated.Code != 200 {
		t.Fatalf("activate: %d %s", activated.Code, activated.Body.String())
	}
	active := storedConnection(t, repository, connection.ID)
	unchanged := func(reason string) {
		t.Helper()
		got := storedConnection(t, repository, connection.ID)
		if got.Endpoint != active.Endpoint || got.SecretRef != active.SecretRef || got.Type != "prefect" || got.ActivatedAt == nil || got.Status != "healthy" {
			t.Fatalf("%s changed the active runtime: %+v", reason, got)
		}
	}

	// A rename is not a runtime change: no check, activation kept.
	before := checks.Load()
	renamed := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), connectionBody("pipelines-main", "prefect", first.URL+"/api", "none"))
	if got := decodeInto[api.Connection](t, renamed); renamed.Code != 200 || got.Name != "pipelines-main" || got.ActivatedAt == nil || got.Status != "healthy" || checks.Load() != before {
		t.Fatalf("rename: %d %s checks=%d", renamed.Code, renamed.Body.String(), checks.Load()-before)
	}

	// The service of an activated connection is fixed.
	retyped := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), connectionBody("pipelines-main", "openfaas", first.URL+"/api", "none"))
	if retyped.Code != 409 || !strings.Contains(retyped.Body.String(), "active_runtime") {
		t.Fatalf("service change: %d %s", retyped.Code, retyped.Body.String())
	}
	unchanged("a service change")

	// An address that fails its check is refused and nothing is saved.
	unreachable := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), connectionBody("pipelines-main", "prefect", second.URL+"/api", "none"))
	if unreachable.Code != 422 || !strings.Contains(unreachable.Body.String(), "connection_failed") {
		t.Fatalf("failing address: %d %s", unreachable.Code, unreachable.Body.String())
	}
	unchanged("a failing address")

	// A credential the gateway cannot resolve is refused before any request.
	before = checks.Load()
	missing := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), connectionBody("pipelines-main", "prefect", second.URL+"/api", "env:KIONGA_PLATFORM_SECRET_ABSENT"))
	if missing.Code != 422 || !strings.Contains(missing.Body.String(), "credential_unavailable") || checks.Load() != before {
		t.Fatalf("missing credential: %d %s", missing.Code, missing.Body.String())
	}
	unchanged("a missing credential")

	// Runtimes do not change under a pipeline in flight.
	project, err := repository.CreateProject(api.CreateProjectRequest{Name: "Runtime project"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	run, err := repository.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: project.ID, Name: "train"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	good := connectionBody("pipelines-main", "prefect", second.URL+"/api", "env:KIONGA_PLATFORM_SECRET_PREFECT")
	if busy := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), good); busy.Code != 409 || !strings.Contains(busy.Body.String(), "runs_active") {
		t.Fatalf("change under a queued run: %d %s", busy.Code, busy.Body.String())
	}
	unchanged("a change under a queued run")
	if _, err := repository.CancelRun(run.ID, "admin", "admin"); err != nil {
		t.Fatal(err)
	}

	// A verified address and credential are saved and the runtime stays active.
	before = checks.Load()
	moved := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), good)
	got := decodeInto[api.Connection](t, moved)
	if moved.Code != 200 || got.Endpoint != second.URL+"/api" || got.SecretRef != "env:KIONGA_PLATFORM_SECRET_PREFECT" || got.ActivatedAt == nil || got.Status != "healthy" || got.CheckedAt == nil || checks.Load() != before+1 {
		t.Fatalf("verified change: %d %s", moved.Code, moved.Body.String())
	}
	if selected, _ := (&Server{store: repository}).activeConnection("prefect"); selected == nil || selected.Endpoint != second.URL+"/api" {
		t.Fatalf("active runtime: %+v", selected)
	}
	if strings.Contains(moved.Body.String(), "private-test-token") {
		t.Fatalf("response carried the credential: %s", moved.Body.String())
	}
}

// documented reports whether the OpenAPI document lists a method of a path.
func documented(t *testing.T, path, method string) bool {
	t.Helper()
	recorder := httptest.NewRecorder()
	(&Server{}).openapi(recorder, httptest.NewRequest("GET", "/api/openapi.json", nil))
	document := decodeInto[struct {
		Paths map[string]map[string]any `json:"paths"`
	}](t, recorder)
	return document.Paths[path][method] != nil
}

func TestConnectionUpdateIsDocumentedAndRouted(t *testing.T) {
	if !documented(t, "/api/v1/connections/{id}", "put") {
		t.Fatal("openapi lacks PUT /api/v1/connections/{id}")
	}
	// The gateway's own mux serves the route.
	t.Setenv("KIONGA_LOCAL_ROLE", "admin")
	server := testServer()
	created := call(t, server, http.MethodPost, "/api/v1/connections", connectionBody("routed", "mlflow", "http://mlflow:5000", "none"))
	if created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	shown := decodeInto[struct{ ID, Version string }](t, created)
	id := shown.ID
	if updated := call(t, server, http.MethodPut, "/api/v1/connections/"+id+"?version="+shown.Version, connectionBody("routed-2", "mlflow", "http://mlflow:5000", "none")); updated.Code != http.StatusOK {
		t.Fatalf("update: %d %s", updated.Code, updated.Body.String())
	}
	t.Setenv("KIONGA_LOCAL_ROLE", "engineer")
	if denied := call(t, testServer(), http.MethodPut, "/api/v1/connections/"+id, connectionBody("routed-3", "mlflow", "http://mlflow:5000", "none")); denied.Code != http.StatusForbidden {
		t.Fatalf("engineer update: %d %s", denied.Code, denied.Body.String())
	}
}

// An edit that lands while a check is in flight must not be labelled or
// activated by that check: the check saw the previous target.
func TestCheckDoesNotVouchForAConcurrentEdit(t *testing.T) {
	repository := store.New()
	admin := connectionServer(repository, localAdmin)
	var connection api.Connection
	var edit atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if edit.Load() {
			moved := api.CreateConnectionRequest{Name: connection.Name, Type: "prefect", Endpoint: "http://unchecked.example.test/api", SecretRef: "none"}
			if _, err := repository.UpdateConnection(connection.ID, store.ConnectionVersion(connection), moved, false, "someone-else"); err != nil {
				t.Errorf("concurrent edit: %v", err)
			}
		}
		_, _ = w.Write([]byte("true"))
	}))
	defer upstream.Close()
	for _, action := range []string{"activate", "test"} {
		edit.Store(false)
		connection = connectionFixture(t, repository, "pipelines-"+action, "prefect", upstream.URL+"/api")
		edit.Store(true)
		response := call(t, admin, http.MethodPost, "/api/v1/connections/"+connection.ID+"/"+action, `{}`)
		if response.Code != 409 || !strings.Contains(response.Body.String(), "connection_changed") {
			t.Fatalf("%s: %d %s", action, response.Code, response.Body.String())
		}
		got := storedConnection(t, repository, connection.ID)
		if got.Endpoint != "http://unchecked.example.test/api" || got.ActivatedAt != nil || got.Status != "pending" {
			t.Fatalf("%s vouched for an unchecked target: %+v", action, got)
		}
	}
}

// A pipeline submitted while the service is being checked keeps its runtime.
func TestRuntimeDoesNotChangeUnderARunSubmittedDuringTheCheck(t *testing.T) {
	repository := store.New()
	admin := connectionServer(repository, localAdmin)
	project, err := repository.CreateProject(api.CreateProjectRequest{Name: "Runtime project"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	var submit atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if submit.Load() {
			if _, err := repository.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: project.ID, Name: "train"}, "someone-else"); err != nil {
				t.Errorf("submit: %v", err)
			}
		}
		_, _ = w.Write([]byte("true"))
	}))
	defer upstream.Close()
	connection := connectionFixture(t, repository, "pipelines", "prefect", upstream.URL+"/api")
	path := "/api/v1/connections/" + connection.ID
	if activated := call(t, admin, http.MethodPost, path+"/activate", `{}`); activated.Code != 200 {
		t.Fatalf("activate: %d %s", activated.Code, activated.Body.String())
	}
	submit.Store(true)
	moved := call(t, admin, http.MethodPut, shownPath(t, repository, connection.ID), connectionBody("pipelines", "prefect", upstream.URL+"/api/", "none"))
	if moved.Code != 409 || !strings.Contains(moved.Body.String(), "runs_active") {
		t.Fatalf("change under a run submitted during the check: %d %s", moved.Code, moved.Body.String())
	}
	if got := storedConnection(t, repository, connection.ID); got.Endpoint != upstream.URL+"/api" {
		t.Fatalf("runtime changed under a run: %+v", got)
	}
}

// changedAnswer is the refusal of an edit or a removal of a record that changed.
type changedAnswer struct {
	Error, Message string
	Latest         struct{ ID, Name, Endpoint, Status, Version string }
}

// One administrator opens the edit dialog. Another one saves the connection.
// The first one then saves what the dialog held: nothing is overwritten, and
// the answer shows the record as it is, so that the person decides again.
func TestStaleEditKeepsWhatSomebodySaved(t *testing.T) {
	const token = "private-test-token"
	t.Setenv("KIONGA_PLATFORM_SECRET_REPAIRED", token)
	for name, change := range map[string]func(store.Repository, api.Connection) error{
		"address": func(r store.Repository, c api.Connection) error {
			_, err := r.UpdateConnection(c.ID, store.ConnectionVersion(c), api.CreateConnectionRequest{Name: c.Name, Type: c.Type, Endpoint: "http://repaired:5000", SecretRef: "none"}, false, "someone-else")
			return err
		},
		"credential": func(r store.Repository, c api.Connection) error {
			_, err := r.UpdateConnection(c.ID, store.ConnectionVersion(c), api.CreateConnectionRequest{Name: c.Name, Type: c.Type, Endpoint: c.Endpoint, SecretRef: "env:KIONGA_PLATFORM_SECRET_REPAIRED"}, false, "someone-else")
			return err
		},
		"check": func(r store.Repository, c api.Connection) error {
			_, err := r.RecordConnectionCheck(c, "healthy", "Connection succeeded", "someone-else")
			return err
		},
	} {
		repository := store.New()
		admin := connectionServer(repository, localAdmin)
		connection := connectionFixture(t, repository, "tracking", "mlflow", "http://mlflow:5000")
		shown := shownPath(t, repository, connection.ID) // the dialog opens
		if err := change(repository, connection); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		saved := storedConnection(t, repository, connection.ID)
		body := connectionBody("tracking-main", "mlflow", "http://mlflow:5001", "none")
		stale := call(t, admin, http.MethodPut, shown, body)
		answer := decodeInto[changedAnswer](t, stale)
		if stale.Code != http.StatusConflict || answer.Error != "connection_changed" || !strings.Contains(answer.Message, "Nothing was saved") {
			t.Fatalf("%s: a stale edit: %d %s", name, stale.Code, stale.Body.String())
		}
		if answer.Latest.ID != saved.ID || answer.Latest.Endpoint != saved.Endpoint || answer.Latest.Status != saved.Status || strings.Contains(stale.Body.String(), token) {
			t.Fatalf("%s: the refusal does not show the current record: %s", name, stale.Body.String())
		}
		if got := storedConnection(t, repository, connection.ID); got != saved {
			t.Fatalf("%s: a refused edit changed the connection: %+v", name, got)
		}
		for _, event := range repository.Audit() {
			if event.Action == "connection.updated" && event.Actor != "someone-else" {
				t.Fatalf("%s: a refused edit was audited: %+v", name, event)
			}
		}
		// Saving again over what the refusal showed is a decision, and goes through.
		again := call(t, admin, http.MethodPut, "/api/v1/connections/"+connection.ID+"?version="+answer.Latest.Version, body)
		if got := decodeInto[api.Connection](t, again); again.Code != http.StatusOK || got.Name != "tracking-main" || got.Endpoint != "http://mlflow:5001" {
			t.Fatalf("%s: a new decision: %d %s", name, again.Code, again.Body.String())
		}
	}
}

func TestUpdateConnectionNeedsAVersion(t *testing.T) {
	repository := store.New()
	connection := connectionFixture(t, repository, "tracking", "mlflow", "http://mlflow:5000")
	for query, code := range map[string]string{"": "version_required", "?version=": "version_required", "?version=*": "connection_changed", "?version=undefined": "connection_changed"} {
		response := call(t, connectionServer(repository, localAdmin), http.MethodPut, "/api/v1/connections/"+connection.ID+query, connectionBody("other", "mlflow", "http://other:5000", "none"))
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"`+code+`"`) || !strings.Contains(response.Body.String(), "Nothing was saved.") {
			t.Fatalf("%q: %d %s", query, response.Code, response.Body.String())
		}
		if got := storedConnection(t, repository, connection.ID); got != connection {
			t.Fatalf("%q: a refused edit changed the connection: %+v", query, got)
		}
	}
}

// The record can change between the handler's read and its write, also while a
// new address of the active runtime is being checked. The store compares the
// version in the same step as the write. An edit that is already outdated when
// it arrives sends nothing to the address it names.
func TestEditThatIsOvertakenSavesNothing(t *testing.T) {
	var checks atomic.Int64
	var during atomic.Pointer[func()]
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		checks.Add(1)
		if edit := during.Swap(nil); edit != nil {
			(*edit)()
		}
		_, _ = w.Write([]byte("true"))
	}))
	defer upstream.Close()
	base := store.New()
	repository := &changedOnRead{Repository: base}
	admin := connectionServer(repository, localAdmin)
	connection := connectionFixture(t, base, "pipelines", "prefect", upstream.URL+"/api")
	connection, err := base.ActivateConnection(connection, "admin")
	if err != nil {
		t.Fatal(err)
	}
	names := 0
	rename := func() {
		names++
		current := storedConnection(t, base, connection.ID)
		if _, err := base.UpdateConnection(current.ID, store.ConnectionVersion(current), api.CreateConnectionRequest{Name: fmt.Sprintf("renamed-%d", names), Type: "prefect", Endpoint: current.Endpoint, SecretRef: "none"}, false, "someone-else"); err != nil {
			t.Errorf("concurrent edit: %v", err)
		}
	}
	for name, tc := range map[string]struct {
		overtake func()
		checks   int64
	}{
		"before the request":      {rename, 0},
		"after the read":          {func() { repository.edit = rename }, 1},
		"during the health check": {func() { during.Store(&rename) }, 1},
	} {
		shown := shownPath(t, base, connection.ID)
		before := checks.Load()
		tc.overtake()
		response := call(t, admin, http.MethodPut, shown, connectionBody("mine", "prefect", upstream.URL+"/api/", "none"))
		answer := decodeInto[changedAnswer](t, response)
		if response.Code != http.StatusConflict || answer.Error != "connection_changed" || answer.Latest.Name != fmt.Sprintf("renamed-%d", names) {
			t.Fatalf("%s: %d %s", name, response.Code, response.Body.String())
		}
		if got := checks.Load() - before; got != tc.checks {
			t.Fatalf("%s: %d requests to the service, want %d", name, got, tc.checks)
		}
		if got := storedConnection(t, base, connection.ID); got.Name != answer.Latest.Name || got.Endpoint != connection.Endpoint {
			t.Fatalf("%s: overwritten: %+v", name, got)
		}
	}
}

// submitBeforeWrite stands for a pipeline submitted on another replica in the
// instant after the gateway's checks and before its runtime write: every
// runtime write first records a queued run, then proceeds.
type submitBeforeWrite struct {
	store.Repository
	projectID string
	runs      atomic.Int64
}

func (r *submitBeforeWrite) submit() {
	if _, err := r.Repository.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: r.projectID, Name: "train"}, "someone-else"); err != nil {
		panic(err)
	}
	r.runs.Add(1)
}

func (r *submitBeforeWrite) ActivateConnection(verified api.Connection, actor string) (api.Connection, error) {
	r.submit()
	return r.Repository.ActivateConnection(verified, actor)
}

func (r *submitBeforeWrite) UpdateConnection(id, version string, req api.CreateConnectionRequest, verified bool, actor string) (api.Connection, error) {
	r.submit()
	return r.Repository.UpdateConnection(id, version, req, verified, actor)
}

// The check for pipelines in flight and the runtime write are one step: a
// pipeline submitted after the gateway's checks still holds the runtime.
func TestRuntimeDoesNotChangeUnderARunSubmittedBeforeTheWrite(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("true")) }))
	defer upstream.Close()
	base := store.New()
	project, err := base.CreateProject(api.CreateProjectRequest{Name: "Runtime project"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	current := connectionFixture(t, base, "pipelines", "prefect", upstream.URL+"/api")
	if current, err = base.ActivateConnection(current, "admin"); err != nil {
		t.Fatal(err)
	}
	candidate := connectionFixture(t, base, "pipelines-next", "prefect", upstream.URL+"/api/")
	racing := &submitBeforeWrite{Repository: base, projectID: project.ID}
	admin := connectionServer(racing, localAdmin)
	cases := map[string]struct{ method, path, body string }{
		"activation":     {http.MethodPost, "/api/v1/connections/" + candidate.ID + "/activate", `{}`},
		"address change": {http.MethodPut, shownPath(t, base, current.ID), connectionBody("pipelines", "prefect", upstream.URL+"/api/v2", "none")},
	}
	for name, tc := range cases {
		before := racing.runs.Load()
		response := call(t, admin, tc.method, tc.path, tc.body)
		if racing.runs.Load() != before+1 {
			t.Fatalf("%s: the racing submission did not run", name)
		}
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "runs_active") {
			t.Fatalf("%s under a run submitted before the write: %d %s", name, response.Code, response.Body.String())
		}
		selected, _ := (&Server{store: base}).activeConnection("prefect")
		if selected == nil || selected.ID != current.ID || selected.Endpoint != current.Endpoint {
			t.Fatalf("%s changed the runtime under a queued run: %+v", name, selected)
		}
		for _, run := range base.Runs() {
			if run.Status == "queued" {
				if _, err := base.CancelRun(run.ID, "admin", "admin"); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestFailedCheckSaysWhatIsWrongWithoutTheRawError(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	address := strings.TrimPrefix(closed.URL, "http://")
	closed.Close()
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	defer untrusted.Close()
	untrusted.Config.ErrorLog = log.New(io.Discard, "", 0)
	repository := store.New()
	admin := connectionServer(repository, localAdmin)
	for name, tc := range map[string]struct{ endpoint, want string }{
		"nothing listens": {"http://" + address + "/api?key=private-query", "Nothing accepts connections at " + address},
		"loopback":        {"http://" + address, "the gateway's own machine or container"},
		"untrusted TLS":   {untrusted.URL, "does not trust the TLS certificate"},
	} {
		connection := connectionFixture(t, repository, name, "mlflow", tc.endpoint)
		response := call(t, admin, http.MethodPost, "/api/v1/connections/"+connection.ID+"/test", `{}`)
		got := decodeInto[api.Connection](t, response)
		if response.Code != http.StatusOK || got.Status != "unhealthy" || !strings.Contains(got.Message, tc.want) {
			t.Errorf("%s: %d %s", name, response.Code, response.Body.String())
		}
		for _, raw := range []string{"dial tcp", "connect:", "x509", "Get \"", "private-query"} {
			if strings.Contains(got.Message, raw) {
				t.Errorf("%s shows the raw error: %s", name, got.Message)
			}
		}
	}
	for want, err := range map[string]error{
		"cannot find a server with the name prefect-server": &url.Error{Op: "Get", Err: &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "prefect-server"}}},
		"prefect-server:4200 did not answer in time":        &url.Error{Op: "Get", Err: context.DeadlineExceeded},
		"Check the address and that the service is running": &url.Error{Op: "Get", Err: errors.New("EOF")},
	} {
		if got := unreachableService("prefect-server:4200", "prefect-server", err); !strings.Contains(got, want) || strings.Contains(got, "own machine") {
			t.Errorf("%v: %s", err, got)
		}
	}
}
