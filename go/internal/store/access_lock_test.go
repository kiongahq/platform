package store

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/policy"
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

// A failed read is an error that says so, never an empty list or a missing
// record: callers decide access on these answers.
func TestPostgresFailedAccessReadsAreErrors(t *testing.T) {
	db, server := newScriptedPostgres(t, nil)
	for name, read := range map[string]func() (int, error){
		"tokens":          func() (int, error) { items, err := db.APITokensFor("owner"); return len(items), err },
		"profiles":        func() (int, error) { items, err := db.UserAccess(); return len(items), err },
		"requests":        func() (int, error) { items, err := db.AccessRequests(); return len(items), err },
		"a user's own":    func() (int, error) { items, err := db.AccessRequestsFor("owner"); return len(items), err },
		"documents":       func() (int, error) { items, err := db.ReadDocuments(PolicyAttachmentKind); return len(items), err },
		"attached policy": func() (int, error) { _, items, err := AttachedBindings(db, "owner"); return len(items), err },
	} {
		server.answer = nil
		if count, err := read(); err != nil || count != 0 {
			t.Errorf("%s: %d, %v; want none", name, count, err)
		}
		server.answer = func(sql string) ([]string, string) {
			if strings.HasPrefix(sql, "SELECT") {
				return nil, "the database system is shutting down"
			}
			return nil, ""
		}
		if _, err := read(); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrUnavailable", name, err)
		}
	}
	for name, change := range map[string]func() error{
		"resolve": func() error { _, err := db.ResolveAPIToken("nxs_00000000_secret"); return err },
		"revoke":  func() error { return db.RevokeAPIToken("owner", "tok-1") },
		"create": func() error {
			_, err := db.CreateAPIToken("owner", api.CreateAPITokenRequest{Name: "laptop", Services: []string{"projects"}, ExpiresInDays: 30})
			return err
		},
	} {
		if err := change(); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrUnavailable", name, err)
		}
	}
}

// Recording the last use sends only the time. Sending the record as it was
// read would undo whatever changed it in between.
func TestPostgresLastUseSendsOnlyTheTime(t *testing.T) {
	tokenID, prefix, secret, hash, err := generateAPIToken()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(api.APIToken{ID: tokenID, Subject: "owner", Name: "laptop", Prefix: prefix, SecretHash: hash, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	db, server := newScriptedPostgres(t, func(sql string) ([]string, string) {
		if strings.HasPrefix(sql, "SELECT") {
			return []string{string(raw)}, ""
		}
		return nil, ""
	})
	if _, err := db.ResolveAPIToken(secret); err != nil {
		t.Fatal(err)
	}
	updates := 0
	for _, statement := range server.taken() {
		if strings.HasPrefix(statement, "UPDATE") {
			updates++
			if strings.Contains(statement, "laptop") || strings.Contains(statement, hash) {
				t.Errorf("recording the last use rewrote the record: %s", statement)
			}
		}
	}
	if updates != 1 {
		t.Errorf("%d updates, want 1", updates)
	}
}

type unreadableDocs struct{ Documents }

func (unreadableDocs) ReadDocuments(string) ([]json.RawMessage, error) { return nil, ErrUnavailable }

// Groups and policies in use stay when their attachments cannot be read.
func TestGroupsAndPoliciesInUseAreNotDeletedUnchecked(t *testing.T) {
	docs := New()
	if _, err := SaveGroup(docs, Group{ID: "team", Name: "Team", Members: []string{"alice"}}, true, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := CreatePolicy(docs, policy.Policy{ID: "no-runs", Name: "No runs", Statements: []policy.Statement{{Effect: policy.Deny, Actions: []string{policy.PipelineRun}, Resources: []string{"*"}}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteGroup(unreadableDocs{docs}, "team", "admin"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("delete a group: %v, want ErrUnavailable", err)
	}
	if err := DeletePolicy(unreadableDocs{docs}, "no-runs", "admin"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("delete a policy: %v, want ErrUnavailable", err)
	}
	if groups, policies := Groups(docs), Policies(docs); len(groups) != 1 || len(policies) != 1 {
		t.Errorf("deleted without the check: %d groups and %d policies left", len(groups), len(policies))
	}
}
