package store

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// SignInState is the short-lived sign-in state every gateway replica must
// agree on: which single-use tokens were already redeemed, which local
// (password) sessions are live, and how many local sign-ins failed recently
// for each account. PostgreSQL shares it between replicas; the
// file store keeps it in the one process that can serve that store.
//
// Callers treat every error as a refusal: a store that cannot answer never
// lets a sign-in through.
type SignInState interface {
	// RedeemOnce records that the token id was used for purpose. The first
	// call returns nil; every later call, on any replica, returns
	// ErrAlreadyRedeemed until the record expires. expires must be later
	// than the token's own expiry, or a replay could outlive the record.
	RedeemOnce(ctx context.Context, purpose, id string, expires time.Time) error
	// CreateLocalSession stores a session under the hash of its token.
	CreateLocalSession(ctx context.Context, tokenHash, subject string, expires time.Time) error
	// LocalSession returns the session's subject and expiry. found is false
	// for an unknown or revoked session. The caller checks the expiry.
	LocalSession(ctx context.Context, tokenHash string) (subject string, expires time.Time, found bool, err error)
	// RevokeLocalSession removes a session; an unknown hash is not an error.
	RevokeLocalSession(ctx context.Context, tokenHash string) error
	// ReserveSignInAttempt decides whether a sign-in attempt for account (a
	// hash, never a name) may go ahead, and counts it, in one step that no
	// other replica can interleave with. admit is called with the account's
	// failure count and latest failure; a counter whose latest failure is
	// more than window before now is passed as zero values. If admit returns
	// true the attempt is counted as a failure at now before the caller
	// checks the password, and the caller clears the count when the
	// password is right. The returned count and latest failure are those
	// after the reservation, or the unchanged ones when it was refused.
	// admit must be a pure function: it may run inside a transaction.
	ReserveSignInAttempt(ctx context.Context, account string, now time.Time, window time.Duration, admit func(failures int, last time.Time) bool) (admitted bool, failures int, last time.Time, err error)
	// SignInFailures returns the account's counter; zero values if none.
	SignInFailures(ctx context.Context, account string) (failures int, last time.Time, err error)
	// ClearSignInFailures drops the account's counter after a sign-in.
	ClearSignInFailures(ctx context.Context, account string) error
	// PurgeExpiredSignInState drops expired redemption records, sessions
	// and failure counters. The write paths also purge, so no set grows
	// without bound.
	PurgeExpiredSignInState(ctx context.Context) error
}

// MaxSignInFailures caps a failure counter. Throttling reaches its longest
// delay long before this; the cap only keeps a counter under attack from
// overflowing.
const MaxSignInFailures = 1_000_000

// ErrAlreadyRedeemed reports a second use of a single-use token.
var ErrAlreadyRedeemed = errors.New("token already redeemed")

const signInStateTimeout = 5 * time.Second

// --- file/memory backend ---

// signInMemory is the file store's sign-in state. It is never written to the
// data file: the file store serves one gateway process. A restart of that
// process ends its local sessions (as before) and forgets which tokens were
// redeemed, so a token could be replayed after a restart until its own signed
// expiry. PostgreSQL has neither limit.
type signInMemory struct {
	mu       sync.Mutex
	redeemed map[string]time.Time
	sessions map[string]memorySession
	failures map[string]memoryFailures
}

type memoryFailures struct {
	count   int
	last    time.Time
	expires time.Time
}

type memorySession struct {
	subject string
	expires time.Time
}

// purgeLocked drops expired entries. The caller holds m.mu.
func (m *signInMemory) purgeLocked(now time.Time) {
	for key, expires := range m.redeemed {
		if now.After(expires) {
			delete(m.redeemed, key)
		}
	}
	for key, session := range m.sessions {
		if now.After(session.expires) {
			delete(m.sessions, key)
		}
	}
	for key, failed := range m.failures {
		if now.After(failed.expires) {
			delete(m.failures, key)
		}
	}
}

func (s *Store) RedeemOnce(_ context.Context, purpose, id string, expires time.Time) error {
	m := &s.signIn
	m.mu.Lock()
	defer m.mu.Unlock()
	key := purpose + "\x00" + id
	_, used := m.redeemed[key]
	if !used {
		if m.redeemed == nil {
			m.redeemed = map[string]time.Time{}
		}
		m.redeemed[key] = expires
	}
	m.purgeLocked(time.Now())
	if used {
		return ErrAlreadyRedeemed
	}
	return nil
}

func (s *Store) CreateLocalSession(_ context.Context, tokenHash, subject string, expires time.Time) error {
	m := &s.signIn
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked(time.Now())
	if m.sessions == nil {
		m.sessions = map[string]memorySession{}
	}
	m.sessions[tokenHash] = memorySession{subject: subject, expires: expires}
	return nil
}

func (s *Store) LocalSession(_ context.Context, tokenHash string) (string, time.Time, bool, error) {
	m := &s.signIn
	m.mu.Lock()
	defer m.mu.Unlock()
	session, found := m.sessions[tokenHash]
	return session.subject, session.expires, found, nil
}

func (s *Store) RevokeLocalSession(_ context.Context, tokenHash string) error {
	m := &s.signIn
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, tokenHash)
	return nil
}

func (s *Store) ReserveSignInAttempt(_ context.Context, account string, now time.Time, window time.Duration, admit func(int, time.Time) bool) (bool, int, time.Time, error) {
	m := &s.signIn
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked(now)
	failed := m.failures[account]
	if failed.expires.Before(now) {
		failed = memoryFailures{}
	}
	if !admit(failed.count, failed.last) {
		return false, failed.count, failed.last, nil
	}
	failed.count = min(failed.count+1, MaxSignInFailures)
	if now.After(failed.last) {
		failed.last = now
	}
	failed.expires = failed.last.Add(window)
	if m.failures == nil {
		m.failures = map[string]memoryFailures{}
	}
	m.failures[account] = failed
	return true, failed.count, failed.last, nil
}

func (s *Store) SignInFailures(_ context.Context, account string) (int, time.Time, error) {
	m := &s.signIn
	m.mu.Lock()
	defer m.mu.Unlock()
	failed := m.failures[account]
	return failed.count, failed.last, nil
}

func (s *Store) ClearSignInFailures(_ context.Context, account string) error {
	m := &s.signIn
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.failures, account)
	return nil
}

func (s *Store) PurgeExpiredSignInState(context.Context) error {
	m := &s.signIn
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked(time.Now())
	return nil
}

// --- PostgreSQL backend ---

// RedeemOnce relies on the primary key: of two replicas inserting the same
// id at once, one waits for the other's commit and then inserts nothing.
func (p *Postgres) RedeemOnce(ctx context.Context, purpose, id string, expires time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, signInStateTimeout)
	defer cancel()
	tag, err := p.pool.Exec(ctx, `INSERT INTO redeemed_tokens (tenant_id,purpose,token_id,expires_at)
		VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, p.tenant, purpose, id, expires)
	if err != nil {
		return err
	}
	// Best effort: the decision above stands, and the hourly purge reports
	// a store that cannot delete.
	_, _ = p.pool.Exec(ctx, `DELETE FROM redeemed_tokens WHERE tenant_id=$1 AND expires_at<now()`, p.tenant)
	if tag.RowsAffected() == 0 {
		return ErrAlreadyRedeemed
	}
	return nil
}

func (p *Postgres) CreateLocalSession(ctx context.Context, tokenHash, subject string, expires time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, signInStateTimeout)
	defer cancel()
	_, _ = p.pool.Exec(ctx, `DELETE FROM local_sessions WHERE tenant_id=$1 AND expires_at<now()`, p.tenant)
	_, err := p.pool.Exec(ctx, `INSERT INTO local_sessions (tenant_id,token_hash,subject,expires_at)
		VALUES ($1,$2,$3,$4)`, p.tenant, tokenHash, subject, expires)
	return err
}

func (p *Postgres) LocalSession(ctx context.Context, tokenHash string) (string, time.Time, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, signInStateTimeout)
	defer cancel()
	var subject string
	var expires time.Time
	err := p.pool.QueryRow(ctx, `SELECT subject,expires_at FROM local_sessions WHERE tenant_id=$1 AND token_hash=$2`,
		p.tenant, tokenHash).Scan(&subject, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, err
	}
	return subject, expires, true, nil
}

func (p *Postgres) RevokeLocalSession(ctx context.Context, tokenHash string) error {
	ctx, cancel := context.WithTimeout(ctx, signInStateTimeout)
	defer cancel()
	_, err := p.pool.Exec(ctx, `DELETE FROM local_sessions WHERE tenant_id=$1 AND token_hash=$2`, p.tenant, tokenHash)
	return err
}

// ReserveSignInAttempt runs in one transaction holding the account's row
// lock, so replicas deciding about the same account take turns: of many
// attempts sent at once, only as many are admitted as the throttle allows.
// The row is created first (ON CONFLICT DO NOTHING waits for a concurrent
// creator) so there is always a row to lock. last_failure and expires_at
// never move backwards, so a replica whose clock is slightly behind cannot
// shorten another replica's delay.
func (p *Postgres) ReserveSignInAttempt(ctx context.Context, account string, now time.Time, window time.Duration, admit func(int, time.Time) bool) (bool, int, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, signInStateTimeout)
	defer cancel()
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, 0, time.Time{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }() // a no-op after Commit
	if _, err := tx.Exec(ctx, `INSERT INTO sign_in_failures (tenant_id,account_hash,failures,last_failure,expires_at)
		VALUES ($1,$2,0,$3,$3) ON CONFLICT DO NOTHING`, p.tenant, account, now); err != nil {
		return false, 0, time.Time{}, err
	}
	var failures int
	var last, expires time.Time
	if err := tx.QueryRow(ctx, `SELECT failures,last_failure,expires_at FROM sign_in_failures
		WHERE tenant_id=$1 AND account_hash=$2 FOR UPDATE`, p.tenant, account).Scan(&failures, &last, &expires); err != nil {
		return false, 0, time.Time{}, err
	}
	if failures == 0 || expires.Before(now) {
		failures, last, expires = 0, time.Time{}, time.Time{}
	}
	if !admit(failures, last) {
		// Rolling back also drops a row created above for a fresh account.
		return false, failures, last, nil
	}
	failures = min(failures+1, MaxSignInFailures)
	if now.After(last) {
		last = now
	}
	if until := last.Add(window); until.After(expires) {
		expires = until
	}
	if _, err := tx.Exec(ctx, `UPDATE sign_in_failures SET failures=$3,last_failure=$4,expires_at=$5
		WHERE tenant_id=$1 AND account_hash=$2`, p.tenant, account, failures, last, expires); err != nil {
		return false, 0, time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, time.Time{}, err
	}
	// Bounded: drop counters past their window. After the commit, holding no
	// lock, so two replicas purging cannot deadlock on each other's rows; a
	// row another replica is renewing is re-checked after its commit and
	// kept. Best effort: the hourly purge reports a store that cannot delete.
	_, _ = p.pool.Exec(ctx, `DELETE FROM sign_in_failures WHERE tenant_id=$1 AND expires_at<$2`, p.tenant, now)
	return true, failures, last, nil
}

func (p *Postgres) SignInFailures(ctx context.Context, account string) (int, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, signInStateTimeout)
	defer cancel()
	var failures int
	var last time.Time
	err := p.pool.QueryRow(ctx, `SELECT failures,last_failure FROM sign_in_failures WHERE tenant_id=$1 AND account_hash=$2`,
		p.tenant, account).Scan(&failures, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, nil
	}
	if err != nil {
		return 0, time.Time{}, err
	}
	return failures, last, nil
}

func (p *Postgres) ClearSignInFailures(ctx context.Context, account string) error {
	ctx, cancel := context.WithTimeout(ctx, signInStateTimeout)
	defer cancel()
	_, err := p.pool.Exec(ctx, `DELETE FROM sign_in_failures WHERE tenant_id=$1 AND account_hash=$2`, p.tenant, account)
	return err
}

func (p *Postgres) PurgeExpiredSignInState(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, signInStateTimeout)
	defer cancel()
	for _, statement := range []string{
		`DELETE FROM redeemed_tokens WHERE tenant_id=$1 AND expires_at<now()`,
		`DELETE FROM local_sessions WHERE tenant_id=$1 AND expires_at<now()`,
		`DELETE FROM sign_in_failures WHERE tenant_id=$1 AND expires_at<now()`,
	} {
		if _, err := p.pool.Exec(ctx, statement, p.tenant); err != nil {
			return err
		}
	}
	return nil
}
