package storetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// ConnectionRemoval checks which connections a repository removes, and that a
// removal never takes away the active runtime, whatever happens at the same
// time.
func ConnectionRemoval(t *testing.T, repository store.Repository) {
	t.Helper()
	suffix := fmt.Sprint(time.Now().UnixNano())
	const secretRef = "env:KIONGA_PLATFORM_SECRET_REMOVAL"
	create := func(name, kind string) api.Connection {
		t.Helper()
		item, err := repository.CreateConnection(api.CreateConnectionRequest{Name: name + "-" + suffix, Type: kind, Endpoint: "http://" + name + ":4200/api", SecretRef: secretRef}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	listed := func(id string) bool {
		return slices.ContainsFunc(repository.Connections(), func(c api.Connection) bool { return c.ID == id })
	}

	// remove asks for the removal of the record as it was read.
	remove := func(seen api.Connection, actor string) error {
		return repository.RemoveConnection(seen.ID, store.ConnectionVersion(seen), actor)
	}

	// A connection that failed its check goes, and only that one.
	kept := create("kept", "mlflow")
	failed, err := repository.RecordConnectionCheck(create("failed", "mlflow"), "unhealthy", "Service could not be reached", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := remove(api.Connection{ID: "conn-missing-" + suffix}, "admin"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("removal of an unknown connection: %v", err)
	}
	if err := remove(failed, "operator"); err != nil {
		t.Fatalf("removal of a failed connection: %v", err)
	}
	if listed(failed.ID) || !listed(kept.ID) {
		t.Fatalf("after the removal: removed listed=%v, other listed=%v", listed(failed.ID), listed(kept.ID))
	}
	if err := remove(failed, "operator"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second removal: %v", err)
	}
	if _, err := repository.RecordConnectionCheck(failed, "healthy", "late result", "admin"); !errors.Is(err, store.ErrNotFound) || listed(failed.ID) {
		t.Fatalf("a late check result brought the connection back: %v", err)
	}
	removals := 0
	for _, event := range repository.Audit() {
		if event.Action != "connection.removed" || event.ResourceID != failed.ID {
			continue
		}
		removals++
		if event.Actor != "operator" || event.Metadata["name"] != failed.Name || event.Metadata["type"] != "mlflow" {
			t.Fatalf("removal audit: %+v", event)
		}
		if raw, _ := json.Marshal(event); strings.Contains(string(raw), "KIONGA_PLATFORM_SECRET") || strings.Contains(string(raw), failed.Endpoint) {
			t.Fatalf("removal audit carries the credential reference or address: %s", raw)
		}
	}
	if removals != 1 {
		t.Fatalf("%d audited removals, want 1", removals)
	}
	// Its name is free again.
	create("failed", "mlflow")

	// A connection that somebody edited, renamed or repaired is not the one
	// the caller read, and neither is one read without a version.
	if err := repository.RemoveConnection(kept.ID, "", "admin"); !errors.Is(err, store.ErrConnectionChanged) || !listed(kept.ID) {
		t.Fatalf("removal without a version: %v", err)
	}
	update := func(req api.CreateConnectionRequest) func() (api.Connection, error) {
		return func() (api.Connection, error) {
			return repository.UpdateConnection(kept.ID, store.ConnectionVersion(kept), req, false, "someone-else")
		}
	}
	for _, change := range []struct {
		name string
		make func() (api.Connection, error)
	}{
		{"address", update(api.CreateConnectionRequest{Name: kept.Name, Type: kept.Type, Endpoint: "http://moved:5000", SecretRef: secretRef})},
		{"credential", update(api.CreateConnectionRequest{Name: kept.Name, Type: kept.Type, Endpoint: "http://moved:5000", SecretRef: "none"})},
		{"name", update(api.CreateConnectionRequest{Name: kept.Name + "-renamed", Type: kept.Type, Endpoint: "http://moved:5000", SecretRef: "none"})},
		{"passing check", func() (api.Connection, error) {
			return repository.UpdateConnectionStatus(kept.ID, "healthy", "Connection succeeded", "someone-else")
		}},
	} {
		seen := kept
		if kept, err = change.make(); err != nil {
			t.Fatal(err)
		}
		if err := remove(seen, "admin"); !errors.Is(err, store.ErrConnectionChanged) || !listed(kept.ID) {
			t.Fatalf("removal after somebody changed the %s: %v", change.name, err)
		}
	}
	// The same check result again changes nothing a person was shown.
	if _, err := repository.UpdateConnectionStatus(kept.ID, "healthy", "Connection succeeded", "someone-else"); err != nil {
		t.Fatal(err)
	}
	if err := remove(kept, "admin"); err != nil || listed(kept.ID) {
		t.Fatalf("removal of the record as it is: %v", err)
	}

	// The active runtime stays until another one replaces it.
	first, second := create("runtime-first", "openfaas"), create("runtime-second", "openfaas")
	if first, err = repository.ActivateConnection(first, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := remove(first, "admin"); !errors.Is(err, store.ErrConnectionActive) || !listed(first.ID) {
		t.Fatalf("removal of the active runtime: %v", err)
	}
	if second, err = repository.ActivateConnection(second, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := remove(second, "admin"); !errors.Is(err, store.ErrConnectionActive) {
		t.Fatalf("removal of the new active runtime: %v", err)
	}
	if err := remove(first, "admin"); err != nil {
		t.Fatalf("removal of a replaced runtime: %v", err)
	}
	if active := store.ActiveRuntime(repository.Connections(), "openfaas"); active == nil || active.ID != second.ID {
		t.Fatalf("active runtime after the removal: %+v", active)
	}

	// A removal and an activation of one connection at the same time: exactly
	// one wins, so an activated runtime is never missing.
	for i := range 10 {
		contended := create(fmt.Sprintf("contended-%d", i), "openfaas")
		var removed, activated error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); removed = remove(contended, "admin") }()
		go func() { defer wg.Done(); _, activated = repository.ActivateConnection(contended, "admin") }()
		wg.Wait()
		switch {
		case removed == nil && errors.Is(activated, store.ErrNotFound) && !listed(contended.ID):
		case activated == nil && errors.Is(removed, store.ErrConnectionActive) && listed(contended.ID):
		default:
			t.Fatalf("removal: %v, activation: %v, listed: %v", removed, activated, listed(contended.ID))
		}
	}
}
