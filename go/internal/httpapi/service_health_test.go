package httpapi

import (
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestServiceHealth(t *testing.T) {
	const path = "/api/v1/components/health"
	t.Setenv("KIONGA_FEATURE_GATEWAY_URL", "")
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
		if len(want) > 0 {
			t.Fatalf("missing %v", want)
		}
	})
}
