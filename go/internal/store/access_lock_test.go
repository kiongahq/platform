package store

import (
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/pkg/api"
)

// LockWaiters counts the goroutines that are blocked on the file store's lock
// inside the named method. A test that needs a call to be waiting asks for this
// rather than for some time to pass.
func LockWaiters(method string) int {
	stacks := make([]byte, 1<<16)
	for {
		if n := runtime.Stack(stacks, true); n < len(stacks) {
			stacks = stacks[:n]
			break
		}
		stacks = make([]byte, 2*len(stacks))
	}
	count := 0
	for _, stack := range strings.Split(string(stacks), "\n\n") {
		// The first line gives the state: "goroutine 7 [sync.RWMutex.Lock]:".
		state, _, _ := strings.Cut(stack, "\n")
		if strings.Contains(state, "[sync.") && strings.Contains(stack, "sync.(*RWMutex).Lock(") && strings.Contains(stack, "(*Store)."+method+"(") {
			count++
		}
	}
	return count
}

// Every change to a profile first takes the lock on all profiles and then the
// lock on the subject; creating a token takes only the second. All do so
// before anything else, also when the subject has no profile.
func TestPostgresAccessChangesTakeTheirLocksFirst(t *testing.T) {
	db, server := newScriptedPostgres(t, nil)
	grant := api.UpsertUserAccessRequest{Email: "owner@example.com", Role: "viewer", Services: []string{"projects"}}
	suspension := grant
	suspension.Disabled = true
	token := api.CreateAPITokenRequest{Name: "laptop", Services: []string{"projects"}, ExpiresInDays: 30}
	changes := map[string]struct {
		run     func(string) error
		profile bool
	}{
		"create a token": {func(subject string) error { _, err := db.CreateAPIToken(subject, token); return err }, false},
		"grant":          {func(subject string) error { _, err := db.UpsertUserAccess(subject, grant, "admin"); return err }, true},
		"suspend":        {func(subject string) error { _, err := db.UpsertUserAccess(subject, suspension, "admin"); return err }, true},
		"remove":         {func(subject string) error { return db.DeleteUserAccess(subject, "admin") }, true},
		// The rule about the last administrator who can sign in needs both.
		"remove a password": {func(subject string) error { return db.DeleteLocalPassword(subject, "admin") }, true},
	}
	shared, locks := map[string]bool{}, map[string]map[string]bool{}
	for _, subject := range []string{"owner", "other"} {
		locks[subject] = map[string]bool{}
		for name, change := range changes {
			server.taken()
			if err := change.run(subject); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			statements := server.taken()
			if len(statements) < 4 {
				t.Fatalf("%s ran only %q", name, statements)
			}
			if statements[0] != "begin isolation level read committed" {
				t.Errorf("%s started with %q, want a read committed transaction", name, statements[0])
			}
			if last := statements[len(statements)-1]; last != "commit" {
				t.Errorf("%s ended with %q, want commit", name, last)
			}
			statements = statements[1:]
			want := 1
			if change.profile {
				shared[statements[0]] = true
				want = 2
			}
			locks[subject][statements[want-1]] = true
			for i, statement := range statements {
				if locking := strings.Contains(statement, "pg_advisory_xact_lock"); locking != (i < want) {
					t.Errorf("%s: statement %d takes an advisory lock: %v, want exactly the first %d to: %q", name, i+1, locking, want, statement)
				}
			}
		}
		if len(locks[subject]) != 1 {
			t.Errorf("the changes to %s take different locks: %v", subject, locks[subject])
		}
	}
	if len(shared) != 1 {
		t.Errorf("changes to different profiles do not share one lock: %v", shared)
	}
	for lock := range locks["owner"] {
		if locks["other"][lock] || shared[lock] {
			t.Errorf("the lock on one person is not their own: %q", lock)
		}
	}
}

// The checks see the profiles and passwords as read after the locks and
// before the write. When they refuse, or these cannot be read, nothing is
// written.
func TestPostgresChecksProfilesUnderTheLocks(t *testing.T) {
	refused := errors.New("the last one")
	const broken = `{"role":7}`
	profile := func(subject string) string { return `{"subject":"` + subject + `","role":"admin"}` }
	listed := func(id, payload string) string { return `{"id":"` + id + `","payload":` + payload + `}` }
	ada, bea := listed("ada", profile("ada")), listed("bea", profile("bea"))
	// Sign-in accepts neither an account without a hash nor a broken one.
	hash, err := bcrypt.GenerateFromPassword([]byte("long-enough-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	accounts := []string{listed("ada", `{"subject":"eve","password_hash":"`+string(hash)+`"}`), listed("bea", `{"subject":"bea"}`), listed("cleo", `{"password_hash":7}`), listed("dora", `{"password_hash":"x"}`),
		// The last character of a checksum is never a B.
		listed("elsa", `{"password_hash":"`+string(hash[:len(hash)-1])+`B"}`)}
	for name, test := range map[string]struct {
		single, list []string
		unreadable   []string
		failure      string
		passwords    string // why these cannot be read
		verdict      error
		want         error
		checked      bool
	}{
		"allowed": {single: []string{profile("ada")}, list: []string{ada, bea}, checked: true},
		// The record's ID is what sign-in finds, whatever the payload says.
		"named by the record": {single: []string{profile("ada")}, list: []string{ada, listed("bea", profile("eve"))}, checked: true},
		"unreadable other":    {single: []string{profile("ada")}, list: []string{ada, bea, listed("cleo", broken)}, unreadable: []string{"cleo"}, checked: true},
		"refused":             {single: []string{profile("ada")}, list: []string{ada}, verdict: refused, want: refused, checked: true},
		"unreadable list":     {single: []string{profile("ada")}, failure: "the database system is shutting down", want: ErrUnavailable},
		"unreadable accounts": {single: []string{profile("ada")}, list: []string{ada, bea}, passwords: "the database system is shutting down", want: ErrUnavailable},
		"unreadable subject":  {single: []string{broken}, list: []string{bea}, want: ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			db, server := newScriptedPostgres(t, func(sql string) ([]string, string) {
				switch {
				case strings.Contains(sql, "jsonb_build_object") && strings.Contains(sql, "'local_account'"):
					return accounts, test.passwords
				case strings.Contains(sql, "jsonb_build_object"):
					return test.list, test.failure
				case strings.Contains(sql, "kind='user_access'") && strings.HasPrefix(sql, "SELECT"):
					return test.single, ""
				}
				return nil, ""
			})
			for what, change := range map[string]func(AccessCheck) error{
				"suspend": func(check AccessCheck) error {
					_, err := db.UpsertUserAccess("ada", api.UpsertUserAccessRequest{Role: "admin", Disabled: true}, "bea", check)
					return err
				},
				"remove":            func(check AccessCheck) error { return db.DeleteUserAccess("ada", "bea", check) },
				"remove a password": func(check AccessCheck) error { return db.DeleteLocalPassword("ada", "bea", check) },
			} {
				server.taken()
				calls, before := 0, []string{}
				err := change(func(profiles StoredProfiles) error {
					calls++
					before = server.taken()
					readable := []string{}
					for _, access := range profiles.Access {
						readable = append(readable, access.Subject)
					}
					if want := []string{"ada", "bea"}[:len(test.list)-len(test.unreadable)]; !slices.Equal(readable, want) || !slices.Equal(profiles.Unreadable, test.unreadable) {
						t.Errorf("%s: the check got %v and unreadable %v, want %v and %v", what, readable, profiles.Unreadable, want, test.unreadable)
					}
					if !slices.Equal(profiles.Passwords, []string{"ada"}) {
						t.Errorf("%s: the check got the passwords of %v, want ada", what, profiles.Passwords)
					}
					return test.verdict
				})
				after := server.taken()
				if test.want == nil && err != nil || test.want != nil && !errors.Is(err, test.want) {
					t.Errorf("%s: %v, want %v", what, err, test.want)
				}
				if test.verdict != nil && errors.Is(err, ErrUnavailable) {
					t.Errorf("%s: a refusal looks like a storage failure: %v", what, err)
				}
				if calls == 1 != test.checked {
					t.Errorf("%s: %d checks", what, calls)
				}
				if test.checked && (len(before) != 6 || !strings.Contains(before[1], "pg_advisory") || !strings.Contains(before[2], "pg_advisory") || !strings.Contains(before[4], "'user_access'") || !strings.Contains(before[5], "'local_account'")) {
					t.Errorf("%s: before the check ran %q, want both locks and then the profiles and the passwords", what, before)
				}
				if test.checked {
					before = nil
				}
				written := false
				for _, statement := range append(before, after...) {
					written = written || strings.HasPrefix(statement, "INSERT") || strings.HasPrefix(statement, "DELETE")
				}
				if last := after[len(after)-1]; written != (test.want == nil) || (last == "commit") != (test.want == nil) {
					t.Errorf("%s: wrote %v and ended with %q", what, written, last)
				}
			}
		})
	}
}

// A rule over all documents of a kind holds because its check runs under a
// lock that every change of the kind takes first.
func TestPostgresChangeDocumentChecksUnderTheLock(t *testing.T) {
	refused := errors.New("the last one")
	for name, update := range map[string]func(json.RawMessage) (any, error){
		"update": func(json.RawMessage) (any, error) { return map[string]string{"role": "author"}, nil },
		"delete": nil,
	} {
		for _, verdict := range []error{nil, refused} {
			db, server := newScriptedPostgres(t, nil)
			var before []string
			_, err := db.ChangeDocument("member", "ada", func([]json.RawMessage) error { before = server.taken(); return verdict }, update, "member.changed", "bea")
			if !errors.Is(err, verdict) {
				t.Errorf("%s: %v, want %v", name, err, verdict)
			}
			if len(before) != 3 || !strings.Contains(before[1], "pg_advisory_xact_lock") || !strings.HasPrefix(before[2], "SELECT payload") {
				t.Errorf("%s: before the check ran %q", name, before)
			}
			after := server.taken()
			if last := after[len(after)-1]; (last == "commit") != (verdict == nil) {
				t.Errorf("%s: ended with %q for verdict %v", name, last, verdict)
			}
		}
		db, _ := newScriptedPostgres(t, func(sql string) ([]string, string) {
			if strings.HasPrefix(sql, "SELECT payload") {
				return nil, "the database system is shutting down"
			}
			return nil, ""
		})
		if _, err := db.ChangeDocument("member", "ada", func([]json.RawMessage) error { t.Error("checked an unreadable list"); return nil }, update, "member.changed", "bea"); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s with an unreadable list: %v, want ErrUnavailable", name, err)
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
		// Both calls wait for the store when it is released, so each round is a
		// real race. The result must hold in either order.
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
		for deadline := time.Now().Add(10 * time.Second); LockWaiters("CreateAPIToken") != 1 || LockWaiters("UpsertUserAccess") != 1; time.Sleep(50 * time.Microsecond) {
			if time.Now().After(deadline) {
				s.mu.Unlock()
				t.Fatalf("round %d: the two calls do not both wait for the store", round)
			}
		}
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
