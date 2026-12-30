package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestServiceHealth(t *testing.T) {
	const path = "/api/v1/components/health"
	t.Setenv("KIONGA_FEATURE_GATEWAY_URL", "")
	t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_URL", "")
	if newIAMFixture(t).user("GET", path, "").Code != 403 {
		t.Fatal("unassigned user saw system health")
	}
	forEachTeamStore(t, func(t *testing.T, db store.Repository) {
		h := newTeamHarness(t, db)
		h.mux.HandleFunc("GET "+path, h.server.serviceHealth)
		for _, state := range []string{"healthy", "unhealthy", "pending"} {
			c, err := db.CreateConnection(api.CreateConnectionRequest{Type: "mlflow", Name: "tracker-" + state, Endpoint: "https://private.invalid", SecretRef: "private-key"}, "admin")
			if err != nil {
				t.Fatal(err)
			}
			if state != "pending" {
				if _, err := db.RecordConnectionCheck(c, state, "private-error", "admin"); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := store.SaveStorageConnection(db, api.StorageConnection{ID: "storage-1", Name: "archive", SecretRef: "private-storage", Health: api.ConnectionHealth{State: "degraded", Detail: "private-detail"}}, true, "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SaveFeatureStoreConnection(db, api.FeatureStoreConnection{ID: "store-1", Name: "feature-bank", Config: map[string]string{"secret": "private"}, Health: api.ConnectionHealth{State: "configured"}}, true, "admin"); err != nil {
			t.Fatal(err)
		}
		standard := h.api("GET", path, "", 200)
		if strings.Contains(string(standard), "private") || len(decodeTeam[[]store.ServiceHealth](t, standard)) != 4 {
			t.Fatal("wrong public inventory")
		}
		h.starter.Roles = []string{auth.RoleAdmin}
		data := h.api("GET", path, "", 200)
		if strings.Contains(string(data), "private") {
			t.Fatal("health projection exposed private fields")
		}
		rows := decodeTeam[[]store.ServiceHealth](t, data)
		want := map[string]string{"API Gateway": "healthy", "tracker-healthy": "healthy", "tracker-unhealthy": "unhealthy", "tracker-pending": "pending", "archive": "degraded", "feature-bank": "configured"}
		for _, row := range rows {
			if want[row.Name] != row.Status {
				t.Fatalf("unexpected health %q %q", row.Name, row.Status)
			}
			delete(want, row.Name)
		}
		t.Setenv("KIONGA_FEATURE_GATEWAY_URL", "https://fixture.invalid")
		checkBuiltin := func(want string) {
			t.Helper()
			for _, row := range decodeTeam[[]store.ServiceHealth](t, h.api("GET", path, "", 200)) {
				if row.Name == "kionga-internal" && row.Status == want {
					return
				}
			}
			t.Fatalf("expected built-in health %s", want)
		}
		checkBuiltin("configured")
		save := func(value any) {
			_, err := db.UpdateDocument(featureStoreHealthKind, builtinStoreID, func(json.RawMessage) (any, error) { return value, nil }, "", "")
			if err != nil {
				t.Fatal(err)
			}
		}
		save(api.ConnectionHealth{State: "healthy"})
		checkBuiltin("unknown")
		save(api.ConnectionHealth{State: "unavailable"})
		checkBuiltin("unavailable")
		cancelled, stop := context.WithCancel(context.Background())
		stop()
		if _, err := db.UpdateDocumentContext(cancelled, featureStoreHealthKind, "late", func(json.RawMessage) (any, error) { return map[string]string{}, nil }, "", ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("a write after its deadline: %v", err)
		}
		if _, err := db.GetDocument(featureStoreHealthKind, "late"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a late write was stored: %v", err)
		}
		if _, err := db.GetDocumentContext(cancelled, featureStoreHealthKind, builtinStoreID); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled lookup: %v", err)
		}
		save("invalid")
		h.api("GET", path, "", 503)
		if len(want) > 0 {
			t.Fatalf("missing %v", want)
		}
	})
}

func TestRunnerProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credential sent")
		}
		switch r.URL.Path {
		case "/healthz":
			w.Write([]byte(`{"status":"ok","private":"hidden"}`))
		case "/redirect/healthz":
			http.Redirect(w, r, "/healthz", 302)
		default:
			w.Write([]byte("failed"))
		}
	}))
	defer server.Close()
	for path, want := range map[string]string{"": "healthy", "/redirect": "unavailable", "/bad": "unavailable"} {
		row := runnerHealth(context.Background(), server.URL+path)
		if row.Status != want || row.CheckedAt == nil || strings.Contains(mustJSON(t, row), "hidden") {
			t.Fatal(row)
		}
	}
}
