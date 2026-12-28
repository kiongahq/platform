//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// What a blocked session waits for, as pg_stat_activity names it.
const (
	waitSubject = "advisory" // another change to the same person's access
	waitTable   = "relation" // the paused audit write, see pauseAudit
)

// tokenRace is a store and a second connection that holds locks, so a test
// decides the order in which two store calls finish. Nothing depends on how
// fast either call runs. The store's sessions carry a name of their own, so
// the test never counts a session of another test or program.
type tokenRace struct {
	t        *testing.T
	ctx      context.Context
	db       *store.Postgres
	name     string
	holder   *pgx.Conn
	observer *pgx.Conn
	tx       pgx.Tx
}

func newTokenRace(t *testing.T) *tokenRace {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	r := &tokenRace{t: t, ctx: ctx, name: fmt.Sprintf("token-race-%d", time.Now().UnixNano())}
	named, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("TEST_DATABASE_URL is not a URL")
	}
	query := named.Query()
	query.Set("application_name", r.name)
	named.RawQuery = query.Encode()
	if r.db, err = store.OpenPostgres(ctx, named.String(), r.name); err != nil {
		t.Fatal(err)
	}
	// Closed last: it waits for calls that the holder's locks may block.
	t.Cleanup(r.db.Close)
	for _, conn := range []**pgx.Conn{&r.observer, &r.holder} {
		if *conn, err = pgx.Connect(ctx, databaseURL); err != nil {
			t.Fatal(err)
		}
		opened := *conn
		t.Cleanup(func() { _ = opened.Close(context.Background()) })
	}
	return r
}

func (r *tokenRace) access(disabled bool) error {
	_, err := r.db.UpsertUserAccess("owner", api.UpsertUserAccessRequest{Email: "owner@example.com", Role: "viewer", Services: []string{"projects"}, Disabled: disabled}, "admin")
	return err
}

func (r *tokenRace) grant() {
	r.t.Helper()
	if err := r.access(false); err != nil {
		r.t.Fatal(err)
	}
}

func (r *tokenRace) create(hasProfile bool) (api.CreatedAPIToken, error) {
	return r.db.CreateAPIToken("owner", api.CreateAPITokenRequest{Name: "laptop", Services: []string{"projects"}, ExpiresInDays: 30, OwnerHasProfile: hasProfile})
}

// hold takes a lock that later store calls run into.
func (r *tokenRace) hold(statement string, args ...any) {
	r.t.Helper()
	tx, err := r.holder.Begin(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := tx.Exec(r.ctx, statement, args...); err != nil {
		r.t.Fatal(err)
	}
	r.tx = tx
}

// pauseAudit stops every store write at its audit record: the change is
// written but not committed, and keeps the locks it took.
func (r *tokenRace) pauseAudit() {
	r.t.Helper()
	r.hold(`LOCK TABLE audit_events IN SHARE MODE`)
}

// holdToken locks one token's record.
func (r *tokenRace) holdToken(tokenID string) {
	r.t.Helper()
	r.hold(`SELECT 1 FROM platform_resources WHERE tenant_id=$1 AND kind='api_token' AND id=$2 FOR UPDATE`, r.name, tokenID)
}

// blocked returns what each blocked session of this test's store waits for,
// sorted. It runs outside a transaction: inside one, PostgreSQL keeps showing
// the first answer.
func (r *tokenRace) blocked() []string {
	r.t.Helper()
	rows, err := r.observer.Query(r.ctx, `SELECT wait_event FROM pg_stat_activity WHERE datname=current_database() AND application_name=$1 AND wait_event_type='Lock'`, r.name)
	if err != nil {
		r.t.Fatal(err)
	}
	waits, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(waits)
	return waits
}

// start runs call and returns once ready accepts what the store's sessions
// wait for. It fails when the call ends first: then nothing made it wait.
func (r *tokenRace) start(what string, call func() error, ready func(waits []string) bool) <-chan error {
	r.t.Helper()
	done, finished := make(chan error, 1), make(chan error, 1)
	go func() { err := call(); done <- err; finished <- err }()
	deadline := time.After(10 * time.Second)
	for {
		waits := r.blocked()
		if ready(waits) {
			return done
		}
		select {
		case err := <-finished:
			r.t.Fatalf("%s did not wait for the change before it (err=%v)", what, err)
		case <-deadline:
			r.t.Fatalf("%s: the store's sessions wait for %v", what, waits)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// waitsFor is met when the blocked sessions wait for exactly these locks.
func waitsFor(want ...string) func([]string) bool {
	slices.Sort(want)
	return func(waits []string) bool { return slices.Equal(waits, want) }
}

// sessions is met when this many sessions are blocked, on any lock.
func sessions(count int) func([]string) bool {
	return func(waits []string) bool { return len(waits) == count }
}

func (r *tokenRace) release() {
	r.t.Helper()
	if err := r.tx.Commit(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

func (r *tokenRace) wait(done <-chan error) error {
	r.t.Helper()
	select {
	case err := <-done:
		return err
	case <-r.ctx.Done():
		r.t.Fatal("the call did not finish")
		return nil
	}
}

// tokens returns the owner's tokens and fails unless there are want of them,
// so a list that is empty by mistake never passes a check on its tokens.
func (r *tokenRace) tokens(want int) []api.APIToken {
	r.t.Helper()
	tokens, err := r.db.APITokensFor("owner")
	if err != nil {
		r.t.Fatal(err)
	}
	if len(tokens) != want {
		r.t.Fatalf("the owner has %d tokens, want %d: %+v", len(tokens), want, tokens)
	}
	return tokens
}

// expectRevoked checks that the owner's one token is revoked, and stays so
// when the owner gets access back.
func (r *tokenRace) expectRevoked(secret string) {
	r.t.Helper()
	if token := r.tokens(1)[0]; token.RevokedAt == nil {
		r.t.Errorf("token %s is still active after its owner lost access", token.ID)
	}
	r.grant()
	if _, err := r.db.ResolveAPIToken(secret); !errors.Is(err, store.ErrNotFound) {
		r.t.Errorf("a revoked token resolves once its owner is back: %v", err)
	}
}

// A request reads the token, its owner is removed, and only then does the
// request record the token's last use.
func TestPostgresLastUseDoesNotUndoRevocation(t *testing.T) {
	r := newTokenRace(t)
	r.grant()
	created, err := r.create(true)
	if err != nil {
		t.Fatal(err)
	}
	r.holdToken(created.Token.ID)
	removal := r.start("removal", func() error { return r.db.DeleteUserAccess("owner", "admin") }, sessions(1))
	use := r.start("use", func() error { _, err := r.db.ResolveAPIToken(created.Secret); return err }, sessions(2))
	r.release()
	if err := r.wait(removal); err != nil {
		t.Fatal(err)
	}
	if err := r.wait(use); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a token revoked during the request resolved: %v", err)
	}
	r.expectRevoked(created.Secret)
}

// The token's record changes after a request read it and before the request
// records the last use. Writing back the record as it was read would undo
// that change.
func TestPostgresLastUseKeepsTheRestOfTheToken(t *testing.T) {
	r := newTokenRace(t)
	r.grant()
	created, err := r.create(true)
	if err != nil {
		t.Fatal(err)
	}
	r.holdToken(created.Token.ID)
	var resolved api.APIToken
	use := r.start("use", func() (err error) { resolved, err = r.db.ResolveAPIToken(created.Secret); return err }, sessions(1))
	if _, err := r.tx.Exec(r.ctx, `UPDATE platform_resources SET payload=jsonb_set(payload,'{name}','"renamed"') WHERE tenant_id=$1 AND kind='api_token' AND id=$2`, r.name, created.Token.ID); err != nil {
		t.Fatal(err)
	}
	r.release()
	if err := r.wait(use); err != nil {
		t.Fatal(err)
	}
	stored := r.tokens(1)[0]
	if stored.LastUsedAt == nil || resolved.LastUsedAt == nil || !stored.LastUsedAt.Equal(*resolved.LastUsedAt) {
		t.Fatalf("last use was not recorded: %+v", stored)
	}
	want := created.Token
	want.Name = "renamed"
	stored.LastUsedAt = nil
	if fmt.Sprintf("%+v", stored) != fmt.Sprintf("%+v", want) {
		t.Fatalf("recording the last use changed the token\n got %+v\nwant %+v", stored, want)
	}
}

// The token is written but not committed when its owner loses access. An
// administrator known only to the identity provider has no profile yet, so
// there is no record that either change could lock.
func TestPostgresWithdrawalRevokesATokenBeingCreated(t *testing.T) {
	for name, test := range map[string]struct {
		profile  bool
		withdraw func(*tokenRace) error
	}{
		"removed":                 {true, func(r *tokenRace) error { return r.db.DeleteUserAccess("owner", "admin") }},
		"suspended":               {true, func(r *tokenRace) error { return r.access(true) }},
		"first profile suspended": {false, func(r *tokenRace) error { return r.access(true) }},
		"first profile suspended then removed": {false, func(r *tokenRace) error {
			if err := r.access(true); err != nil {
				return err
			}
			return r.db.DeleteUserAccess("owner", "admin")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTokenRace(t)
			if test.profile {
				r.grant()
			}
			r.pauseAudit()
			var created api.CreatedAPIToken
			creation := r.start("creation", func() (err error) { created, err = r.create(test.profile); return err }, waitsFor(waitTable))
			withdrawal := r.start("withdrawal", func() error { return test.withdraw(r) }, waitsFor(waitSubject, waitTable))
			r.release()
			if err := r.wait(creation); err != nil {
				t.Fatal(err)
			}
			if err := r.wait(withdrawal); err != nil {
				t.Fatal(err)
			}
			r.expectRevoked(created.Secret)
		})
	}
}

// The owner is losing access when the token is requested.
func TestPostgresNoTokenForAnOwnerLosingAccess(t *testing.T) {
	for name, test := range map[string]struct {
		profile  bool
		withdraw func(*tokenRace) error
	}{
		"removed":                 {true, func(r *tokenRace) error { return r.db.DeleteUserAccess("owner", "admin") }},
		"suspended":               {true, func(r *tokenRace) error { return r.access(true) }},
		"first profile suspended": {false, func(r *tokenRace) error { return r.access(true) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTokenRace(t)
			if test.profile {
				r.grant()
			}
			r.pauseAudit()
			withdrawal := r.start("withdrawal", func() error { return test.withdraw(r) }, waitsFor(waitTable))
			creation := r.start("creation", func() error { _, err := r.create(test.profile); return err }, waitsFor(waitSubject, waitTable))
			r.release()
			if err := r.wait(withdrawal); err != nil {
				t.Fatal(err)
			}
			if err := r.wait(creation); !errors.Is(err, store.ErrAccessWithdrawn) {
				t.Errorf("token for an owner who lost access: %v, want ErrAccessWithdrawn", err)
			}
			r.tokens(0)
		})
	}
}
