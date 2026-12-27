//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// tokenRace is a store and a second connection that holds locks, so a test
// decides the order in which two store calls finish. Nothing depends on how
// fast either call runs.
type tokenRace struct {
	t    *testing.T
	ctx  context.Context
	db   *store.Postgres
	conn *pgx.Conn
	tx   pgx.Tx
}

func newTokenRace(t *testing.T) *tokenRace {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	db, err := store.OpenPostgres(ctx, url, fmt.Sprintf("token-race-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	r := &tokenRace{t: t, ctx: ctx, db: db, conn: conn}
	r.grant()
	return r
}

func (r *tokenRace) grant() {
	r.t.Helper()
	if _, err := r.db.UpsertUserAccess("owner", api.UpsertUserAccessRequest{Email: "owner@example.com", Role: "viewer", Services: []string{"projects"}}, "admin"); err != nil {
		r.t.Fatal(err)
	}
}

func (r *tokenRace) create() (api.CreatedAPIToken, error) {
	return r.db.CreateAPIToken("owner", api.CreateAPITokenRequest{Name: "laptop", Services: []string{"projects"}, ExpiresInDays: 30, OwnerHasProfile: true})
}

// hold takes a lock that later store calls run into.
func (r *tokenRace) hold(statement string) {
	r.t.Helper()
	tx, err := r.conn.Begin(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := tx.Exec(r.ctx, statement); err != nil {
		r.t.Fatal(err)
	}
	r.tx = tx
}

// start runs call and returns when it waits for a lock (waiting calls in all)
// or has finished.
func (r *tokenRace) start(waiting int, call func() error) <-chan error {
	r.t.Helper()
	done, finished := make(chan error, 1), make(chan struct{})
	go func() { done <- call(); close(finished) }()
	for {
		var blocked int
		if err := r.tx.QueryRow(r.ctx, `SELECT count(DISTINCT pid) FROM pg_locks WHERE NOT granted`).Scan(&blocked); err != nil {
			r.t.Fatal(err)
		}
		if blocked >= waiting {
			return done
		}
		select {
		case <-finished:
			return done
		case <-r.ctx.Done():
			r.t.Fatal("the call neither finished nor waited for a lock")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (r *tokenRace) release() {
	r.t.Helper()
	if err := r.tx.Rollback(r.ctx); err != nil {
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

func (r *tokenRace) expectNoActiveToken() {
	r.t.Helper()
	for _, token := range r.db.APITokensFor("owner") {
		if token.RevokedAt == nil {
			r.t.Errorf("token %s is still active after its owner was removed", token.ID)
		}
	}
}

// A request reads the token, its owner is removed, and only then does the
// request record the token's last use.
func TestPostgresLastUseDoesNotUndoRevocation(t *testing.T) {
	r := newTokenRace(t)
	created, err := r.create()
	if err != nil {
		t.Fatal(err)
	}
	r.hold(`SELECT 1 FROM platform_resources WHERE kind='api_token' AND id='` + created.Token.ID + `' FOR UPDATE`)
	removal := r.start(1, func() error { return r.db.DeleteUserAccess("owner", "admin") })
	use := r.start(2, func() error { _, err := r.db.ResolveAPIToken(created.Secret); return err })
	r.release()
	if err := r.wait(removal); err != nil {
		t.Fatal(err)
	}
	if err := r.wait(use); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a token revoked during the request resolved: %v", err)
	}
	r.expectNoActiveToken()
	if _, err := r.db.ResolveAPIToken(created.Secret); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a revoked token resolves again: %v", err)
	}
}

func TestPostgresLastUseKeepsTheRestOfTheToken(t *testing.T) {
	r := newTokenRace(t)
	created, err := r.create()
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := r.db.ResolveAPIToken(created.Secret)
	if err != nil || resolved.LastUsedAt == nil {
		t.Fatalf("resolve: %+v %v", resolved, err)
	}
	stored := r.db.APITokensFor("owner")
	if len(stored) != 1 || stored[0].LastUsedAt == nil || !stored[0].LastUsedAt.Equal(*resolved.LastUsedAt) {
		t.Fatalf("last use was not recorded: %+v", stored)
	}
	stored[0].LastUsedAt = nil
	if fmt.Sprintf("%+v", stored[0]) != fmt.Sprintf("%+v", created.Token) {
		t.Fatalf("recording the last use changed the token\n got %+v\nwant %+v", stored[0], created.Token)
	}
}

// The token is written but not committed when its owner is removed.
func TestPostgresRemovalRevokesATokenBeingCreated(t *testing.T) {
	r := newTokenRace(t)
	r.hold(`LOCK TABLE audit_events IN SHARE MODE`)
	creation := r.start(1, func() error { _, err := r.create(); return err })
	removal := r.start(2, func() error { return r.db.DeleteUserAccess("owner", "admin") })
	r.release()
	if err := r.wait(creation); err != nil {
		t.Fatal(err)
	}
	if err := r.wait(removal); err != nil {
		t.Fatal(err)
	}
	r.expectNoActiveToken()
}

// The owner is being removed when the token is requested.
func TestPostgresNoTokenForAnOwnerBeingRemoved(t *testing.T) {
	r := newTokenRace(t)
	r.hold(`LOCK TABLE audit_events IN SHARE MODE`)
	removal := r.start(1, func() error { return r.db.DeleteUserAccess("owner", "admin") })
	creation := r.start(2, func() error { _, err := r.create(); return err })
	r.release()
	if err := r.wait(removal); err != nil {
		t.Fatal(err)
	}
	if err := r.wait(creation); !errors.Is(err, store.ErrAccessWithdrawn) {
		t.Errorf("token for a removed owner: %v, want ErrAccessWithdrawn", err)
	}
	r.expectNoActiveToken()
}
