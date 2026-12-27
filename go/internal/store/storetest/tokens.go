package storetest

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// TokenRevocation checks that suspending or removing a user revokes every
// API token they hold, with an api_token.revoked audit event per token, and
// leaves other users' tokens alone.
func TokenRevocation(t *testing.T, repo store.Repository, suffix string) {
	t.Helper()
	suspended, removed, other := "suspended-"+suffix, "removed-"+suffix, "other-"+suffix
	grant := api.UpsertUserAccessRequest{Email: "user@example.com", Role: "user", Services: []string{"projects"}}
	tokens := map[string][]string{}
	for _, subject := range []string{suspended, removed, other} {
		if _, err := repo.UpsertUserAccess(subject, grant, "admin"); err != nil {
			t.Fatalf("grant %s: %v", subject, err)
		}
		for _, name := range []string{"laptop", "ci-runner"} {
			created, err := repo.CreateAPIToken(subject, api.CreateAPITokenRequest{Name: name, Services: []string{"projects"}, ExpiresInDays: 30})
			if err != nil {
				t.Fatalf("create token for %s: %v", subject, err)
			}
			tokens[subject] = append(tokens[subject], created.Secret)
		}
	}
	auditBefore := len(repo.Audit())
	disabled := grant
	disabled.Disabled = true
	if _, err := repo.UpsertUserAccess(suspended, disabled, "admin"); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if err := repo.DeleteUserAccess(removed, "admin"); err != nil {
		t.Fatalf("delete access: %v", err)
	}
	for _, subject := range []string{suspended, removed} {
		for _, secret := range tokens[subject] {
			if _, err := repo.ResolveAPIToken(secret); err == nil {
				t.Errorf("token of %s still resolves after access was withdrawn", subject)
			}
		}
		listed, err := repo.APITokensFor(subject)
		if err != nil || len(listed) != len(tokens[subject]) {
			t.Fatalf("tokens of %s = %d (%v), want %d", subject, len(listed), err, len(tokens[subject]))
		}
		for _, token := range listed {
			if token.RevokedAt == nil {
				t.Errorf("token %s of %s was not marked revoked", token.ID, subject)
			}
		}
	}
	for _, secret := range tokens[other] {
		if _, err := repo.ResolveAPIToken(secret); err != nil {
			t.Errorf("an unrelated user's token was revoked: %v", err)
		}
	}
	for _, subject := range []string{suspended, removed} {
		if _, err := repo.CreateAPIToken(subject, api.CreateAPITokenRequest{Name: "too late", Services: []string{"projects"}, ExpiresInDays: 30, OwnerHasProfile: true}); !errors.Is(err, store.ErrAccessWithdrawn) {
			t.Errorf("new token for %s = %v, want ErrAccessWithdrawn", subject, err)
		}
	}
	// An identity-provider administrator has no profile and may hold tokens.
	directory, err := repo.CreateAPIToken("directory-"+suffix, api.CreateAPITokenRequest{Name: "automation", Services: []string{"projects"}, ExpiresInDays: 30})
	if err != nil {
		t.Fatalf("token for an owner without a profile: %v", err)
	}
	if _, err := repo.ResolveAPIToken(directory.Secret); err != nil {
		t.Errorf("token of an owner without a profile does not resolve: %v", err)
	}
	revocations := 0
	for _, event := range repo.Audit()[:len(repo.Audit())-auditBefore] {
		if event.Action == "api_token.revoked" && event.Actor == "admin" {
			revocations++
		}
	}
	if revocations != 4 {
		t.Errorf("api_token.revoked audit events = %d, want 4", revocations)
	}
}

// AccessChecks checks that a check on a profile change gets the profiles as
// stored, that its refusal comes back unchanged with nothing written, and
// that of many people who each suspend the next one at the same moment, a
// rule that one must remain is never broken.
//
// waiting reports whether one other change is blocked on the store's lock at
// this moment. Only the caller can tell: it depends on the store.
func AccessChecks(t *testing.T, repo store.Repository, suffix string, waiting func() bool) {
	t.Helper()
	const people = 6
	names := make([]string, people)
	grant := api.UpsertUserAccessRequest{Email: "admin@example.com", Role: "admin"}
	for i := range names {
		names[i] = fmt.Sprintf("ring-%d-%s", i, suffix)
		if _, err := repo.UpsertUserAccess(names[i], grant, "setup"); err != nil {
			t.Fatal(err)
		}
	}
	enabled := func(profiles []api.UserAccess) int {
		count := 0
		for _, access := range profiles {
			if slices.Contains(names, access.Subject) && !access.Disabled {
				count++
			}
		}
		return count
	}
	refused := errors.New("one must remain")
	keepOne := func(profiles store.StoredProfiles) error {
		if enabled(profiles.Access) < 2 {
			return refused
		}
		return nil
	}
	suspension := grant
	suspension.Disabled = true
	// Spaces around a subject do not make a second profile.
	if access, err := repo.UpsertUserAccess(" "+names[0]+" ", grant, "ring"); err != nil || access.Subject != names[0] {
		t.Errorf("a padded subject is stored as %q: %v", access.Subject, err)
	}
	profiles, err := repo.UserAccess()
	if err != nil || enabled(profiles) != people {
		t.Errorf("%d profiles after a write with a padded subject (%v), want %d", enabled(profiles), err, people)
	}
	// Another change waits until the checked one is written.
	other := make(chan error, 1)
	if _, err := repo.UpsertUserAccess(names[0], grant, "ring", func(store.StoredProfiles) error {
		go func() { _, err := repo.UpsertUserAccess(names[1], grant, "ring"); other <- err }()
		deadline := time.After(10 * time.Second)
		for !waiting() {
			select {
			case err := <-other:
				other <- err
				t.Error("a profile changed between the check and the write of another change")
				return nil
			case <-deadline:
				t.Error("the other change neither finished nor waits for this one")
				return nil
			case <-time.After(time.Millisecond):
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-other; err != nil {
		t.Fatal(err)
	}
	done := make(chan error, people)
	for _, name := range names {
		go func() {
			_, err := repo.UpsertUserAccess(name, suspension, "ring", keepOne)
			done <- err
		}()
	}
	refusals := 0
	for range names {
		if err := <-done; err == refused {
			refusals++
		} else if err != nil {
			t.Errorf("suspend: %v", err)
		}
	}
	profiles, err = repo.UserAccess()
	if err != nil || enabled(profiles) != 1 || refusals != 1 {
		t.Fatalf("%d enabled after %d refusals (%v), want 1 and 1", enabled(profiles), refusals, err)
	}
	for _, name := range names {
		access, err := repo.AccessFor(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.DeleteUserAccess(name, "ring", func(store.StoredProfiles) error { return refused }); err != refused {
			t.Errorf("refused removal: %v", err)
		}
		if after, err := repo.AccessFor(name); err != nil || after.Disabled != access.Disabled || !after.UpdatedAt.Equal(access.UpdatedAt) {
			t.Errorf("a refused removal changed %s: %+v %v", name, after, err)
		}
	}
	missing := "missing-" + suffix
	if err := repo.DeleteUserAccess(missing, "ring", func(store.StoredProfiles) error { return refused }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("remove a missing profile: %v, want ErrNotFound", err)
	}
	// The subject is stored trimmed, so it must be found trimmed.
	if _, err := repo.UpsertUserAccess(" "+missing+" ", grant, "ring"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpsertUserAccess("  "+missing, suspension, "ring"); err != nil {
		t.Fatal(err)
	}
	if access, err := repo.AccessFor(missing); err != nil || !access.Disabled {
		t.Errorf("profile of a padded subject: %+v %v", access, err)
	}
	if err := repo.DeleteUserAccess(" "+missing+" ", "ring"); err != nil {
		t.Errorf("remove the profile of a padded subject: %v", err)
	}
	for _, name := range names {
		if err := repo.DeleteUserAccess(name, "cleanup"); err != nil {
			t.Error(err)
		}
	}
}

// PasswordChecks checks that removing a password is decided like a change to a
// profile: the check gets the profiles and passwords as stored, no profile
// changes until the removal is written, a refusal writes nothing, and of many
// people whose password or profile goes at the same moment, a rule that one of
// them must be able to sign in is never broken. waiting is as for AccessChecks.
func PasswordChecks(t *testing.T, repo store.Repository, suffix string, waiting func() bool) {
	t.Helper()
	const people, password = 6, "a-long-enough-password"
	names := make([]string, people)
	grant := api.UpsertUserAccessRequest{Role: "admin"}
	for i := range names {
		names[i] = fmt.Sprintf("login-%d-%s", i, suffix)
		if _, err := repo.UpsertUserAccess(names[i], grant, "setup"); err != nil {
			t.Fatal(err)
		}
		if err := store.SetLocalPassword(repo, names[i], password, "setup"); err != nil {
			t.Fatal(err)
		}
	}
	refused := errors.New("one must remain")
	usable := func(profiles store.StoredProfiles) int {
		count := 0
		for _, access := range profiles.Access {
			if slices.Contains(names, access.Subject) && !access.Disabled && slices.Contains(profiles.Passwords, access.Subject) {
				count++
			}
		}
		return count
	}
	if err := repo.DeleteLocalPassword(names[0], "setup", func(profiles store.StoredProfiles) error {
		if got := usable(profiles); got != people {
			t.Errorf("the check sees %d people who can sign in, want %d", got, people)
		}
		return refused
	}); err != refused {
		t.Errorf("refused removal: %v", err)
	}
	if !store.VerifyLocalPassword(repo, names[0], password) {
		t.Error("a refused removal took the password away")
	}
	// A change to somebody else's profile waits until the removal is written.
	other := make(chan error, 1)
	if err := repo.DeleteLocalPassword(" "+names[0]+" ", "setup", func(store.StoredProfiles) error {
		go func() { _, err := repo.UpsertUserAccess(names[1], grant, "setup"); other <- err }()
		deadline := time.After(10 * time.Second)
		for !waiting() {
			select {
			case err := <-other:
				other <- err
				t.Error("a profile changed between the check and the removal of a password")
				return nil
			case <-deadline:
				t.Error("the other change neither finished nor waits for this one")
				return nil
			case <-time.After(time.Millisecond):
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-other; err != nil {
		t.Fatal(err)
	}
	if store.LocalAccountExists(repo, names[0]) {
		t.Error("the password is still there")
	}
	if event := repo.Audit()[0]; !slices.ContainsFunc(repo.Audit(), func(event api.AuditEvent) bool {
		return event.Action == "local_account.deleted" && event.ResourceID == names[0] && event.Actor == "setup"
	}) {
		t.Errorf("the removal is not in the audit log, the latest event is %+v", event)
	}
	if err := repo.DeleteLocalPassword(names[0], "setup", func(store.StoredProfiles) error { return nil }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("remove a missing password: %v, want ErrNotFound", err)
	}
	keepOne := func(profiles store.StoredProfiles) error {
		if usable(profiles) < 2 {
			return refused
		}
		return nil
	}
	suspension := grant
	suspension.Disabled = true
	done := make(chan error, people)
	for i, name := range names[1:] {
		go func() {
			if i%2 == 0 {
				done <- repo.DeleteLocalPassword(name, "race", keepOne)
				return
			}
			_, err := repo.UpsertUserAccess(name, suspension, "race", keepOne)
			done <- err
		}()
	}
	refusals := 0
	for range names[1:] {
		if err := <-done; err == refused {
			refusals++
		} else if err != nil {
			t.Errorf("withdraw: %v", err)
		}
	}
	left := 0
	for _, name := range names {
		if access, err := repo.AccessFor(name); err != nil {
			t.Error(err)
		} else if !access.Disabled && store.VerifyLocalPassword(repo, name, password) {
			left++
		}
	}
	if left != 1 || refusals != 1 {
		t.Errorf("%d people can sign in after %d refusals, want 1 and 1", left, refusals)
	}
	for _, name := range names {
		if err := repo.DeleteLocalPassword(name, "cleanup"); err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Error(err)
		}
		if err := repo.DeleteUserAccess(name, "cleanup"); err != nil {
			t.Error(err)
		}
	}
}
