package store

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/pkg/api"
)

// Creating a token and every change to a profile start by taking the same
// lock on the subject, also when the subject has no profile.
func TestPostgresAccessChangesLockTheSubjectFirst(t *testing.T) {
	db, server := newScriptedPostgres(t, nil)
	grant := api.UpsertUserAccessRequest{Email: "owner@example.com", Role: "viewer", Services: []string{"projects"}}
	suspension := grant
	suspension.Disabled = true
	token := api.CreateAPITokenRequest{Name: "laptop", Services: []string{"projects"}, ExpiresInDays: 30}
	changes := map[string]func(string) error{
		"create a token": func(subject string) error { _, err := db.CreateAPIToken(subject, token); return err },
		"grant":          func(subject string) error { _, err := db.UpsertUserAccess(subject, grant, "admin"); return err },
		"suspend":        func(subject string) error { _, err := db.UpsertUserAccess(subject, suspension, "admin"); return err },
		"remove":         func(subject string) error { return db.DeleteUserAccess(subject, "admin") },
	}
	locks := map[string]map[string]bool{}
	for _, subject := range []string{"owner", "other"} {
		locks[subject] = map[string]bool{}
		for name, change := range changes {
			server.taken()
			if err := change(subject); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			statements := server.taken()
			if len(statements) < 3 {
				t.Fatalf("%s ran only %q", name, statements)
			}
			if statements[0] != "begin isolation level read committed" {
				t.Errorf("%s started with %q, want a read committed transaction", name, statements[0])
			}
			if !strings.Contains(statements[1], "pg_advisory_xact_lock") {
				t.Errorf("%s did not lock the subject before anything else: %q", name, statements[1])
			}
			if last := statements[len(statements)-1]; last != "commit" {
				t.Errorf("%s ended with %q, want commit", name, last)
			}
			locks[subject][statements[1]] = true
			for _, statement := range statements[2:] {
				if strings.Contains(statement, "pg_advisory") {
					t.Errorf("%s took a second advisory lock: %q", name, statement)
				}
			}
		}
		if len(locks[subject]) != 1 {
			t.Errorf("the changes to %s take different locks: %v", subject, locks[subject])
		}
	}
	for lock := range locks["owner"] {
		if locks["other"][lock] {
			t.Errorf("two people share the lock %q", lock)
		}
	}
}

// The file store holds one lock over the check and the write, so an owner who
// had no profile when they asked for a token cannot keep it past their first
// suspension.
func TestFileStoreFirstSuspensionRevokesATokenBeingCreated(t *testing.T) {
	s := New()
	for round := 0; round < 100; round++ {
		subject := id("directory-admin")
		// Both calls are normally waiting for the store when it is released, so
		// each round is a real race. The result must hold in either order.
		s.mu.Lock()
		var created api.CreatedAPIToken
		var createErr, suspendErr error
		var calls sync.WaitGroup
		calls.Add(2)
		go func() {
			defer calls.Done()
			created, createErr = s.CreateAPIToken(subject, api.CreateAPITokenRequest{Name: "laptop", Services: []string{"projects"}, ExpiresInDays: 30})
		}()
		go func() {
			defer calls.Done()
			_, suspendErr = s.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Role: "admin", Disabled: true}, "admin")
		}()
		time.Sleep(time.Millisecond)
		s.mu.Unlock()
		calls.Wait()
		if suspendErr != nil {
			t.Fatal(suspendErr)
		}
		if createErr != nil && !errors.Is(createErr, ErrAccessWithdrawn) {
			t.Fatal(createErr)
		}
		if _, err := s.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Role: "admin"}, "admin"); err != nil {
			t.Fatal(err)
		}
		if createErr != nil {
			continue
		}
		if _, err := s.ResolveAPIToken(created.Secret); !errors.Is(err, ErrNotFound) {
			t.Fatalf("round %d: the token works again after the account was restored: %v", round, err)
		}
	}
}
