package httpapi

import (
	"testing"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// The bundled object store is RustFS; generic S3 connections are also valid.
func TestObjectStorageReadinessAcceptsRustFSAndS3(t *testing.T) {
	for _, kind := range []string{"rustfs", "s3"} {
		t.Run(kind, func(t *testing.T) {
			repository := store.New()
			storageStatus := func() string {
				for _, item := range readinessFor(repository).Items {
					if item.Key == "storage" {
						return item.Status
					}
				}
				t.Fatal("no storage readiness item")
				return ""
			}
			if got := storageStatus(); got != "pending" {
				t.Fatalf("before any connection: %q", got)
			}
			connection, err := repository.CreateConnection(api.CreateConnectionRequest{
				Name: "objects-" + kind, Type: kind, Endpoint: "http://objectstore:9000", SecretRef: "secret/objects",
			}, "admin")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repository.UpdateConnectionStatus(connection.ID, "healthy", "", "admin"); err != nil {
				t.Fatal(err)
			}
			if got := storageStatus(); got != "ready" {
				t.Fatalf("healthy %s connection: storage %q, want ready", kind, got)
			}
		})
	}
}

func TestLegacyMinIOConnectionDoesNotMarkBundledStorageReady(t *testing.T) {
	repository := store.New()
	connection, err := repository.CreateConnection(api.CreateConnectionRequest{
		Name: "legacy-store", Type: "minio", Endpoint: "http://objectstore:9000", SecretRef: "secret/objects",
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.UpdateConnectionStatus(connection.ID, "healthy", "", "admin"); err != nil {
		t.Fatal(err)
	}
	for _, item := range readinessFor(repository).Items {
		if item.Key == "storage" && item.Status != "pending" {
			t.Fatalf("legacy connection must not mark RustFS ready: %q", item.Status)
		}
	}
}

// A connection that fails its check is a fault, not missing setup.
func TestReadinessSeparatesMissingUntestedAndFailing(t *testing.T) {
	t.Setenv("KIONGA_RUNTIME", "compose")
	repository := store.New()
	engine := func() string { return readinessFor(repository).Items[1].Status }
	if got := engine(); got != "pending" {
		t.Fatalf("nothing connected: %q", got)
	}
	connect := func(name string) string {
		connection, err := repository.CreateConnection(api.CreateConnectionRequest{Name: name, Type: "prefect", Endpoint: "http://prefect-server:4200/api", SecretRef: "none"}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		return connection.ID
	}
	first := connect("first")
	if got := engine(); got != "untested" {
		t.Fatalf("never checked: %q", got)
	}
	if _, err := repository.UpdateConnectionStatus(first, "unhealthy", "refused", "admin"); err != nil {
		t.Fatal(err)
	}
	if got := engine(); got != "unhealthy" {
		t.Fatalf("failing: %q", got)
	}
	second := connect("second")
	if got := engine(); got != "unhealthy" {
		t.Fatalf("a failing connection was hidden by an untested one: %q", got)
	}
	if _, err := repository.UpdateConnectionStatus(second, "healthy", "", "admin"); err != nil {
		t.Fatal(err)
	}
	if got := readinessFor(repository); got.Items[1].Status != "ready" || got.Runtime != "compose" {
		t.Fatalf("one healthy connection: %+v", got)
	}
}
