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
	// RecordSignInFailure counts one failed sign-in for account (a hash,
	// never a name) at now and returns the new count and the time of the
	// latest failure. A counter whose latest failure is more than window
	// before now starts again at 1. The increment is atomic: failures
	// recorded at once through several replicas are all counted.
	RecordSignInFailure(ctx context.Context, account string, now time.Time, window time.Duration) (failures int, last time.Time, err error)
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

func (s *Store) RecordSignInFailure(_ context.Context, account string, now time.Time, window time.Duration) (int, time.Time, error) {
	m := &s.signIn
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failures == nil {
		m.failures = map[string]memoryFailures{}
	}
	failed, found := m.failures[account]
	if !found || failed.expires.Before(now) {
		failed = memoryFailures{count: 1, last: now}
	} else {
		failed.count = min(failed.count+1, MaxSignInFailures)
		if now.After(failed.last) {
			failed.last = now
		}
	}
	failed.expires = failed.last.Add(window)
	m.failures[account] = failed
	m.purgeLocked(now)
	return failed.count, failed.last, nil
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

// RecordSignInFailure is one statement, so the row lock serialises
// replicas counting the same account: none reads a count that another is
// about to replace. A counter past its window restarts at 1 in the same
// statement. last_failure and expires_at never move backwards, so a replica
// whose clock is slightly behind cannot shorten another replica's delay.
func (p *Postgres) RecordSignInFailure(ctx context.Context, account string, now time.Time, window time.Duration) (int, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, signInStateTimeout)
	defer cancel()
	var failures int
	var last time.Time
	err := p.pool.QueryRow(ctx, `INSERT INTO sign_in_failures AS f (tenant_id,account_hash,failures,last_failure,expires_at)
		VALUES ($1,$2,1,$3,$4)
		ON CONFLICT (tenant_id,account_hash) DO UPDATE SET
			failures = CASE WHEN f.expires_at < $3 THEN 1 ELSE LEAST(f.failures+1, $5) END,
			last_failure = CASE WHEN f.expires_at < $3 THEN $3 ELSE GREATEST(f.last_failure, $3) END,
			expires_at = CASE WHEN f.expires_at < $3 THEN $4 ELSE GREATEST(f.expires_at, $4) END
		RETURNING failures, last_failure`,
		p.tenant, account, now, now.Add(window), MaxSignInFailures).Scan(&failures, &last)
	if err != nil {
		return 0, time.Time{}, err
	}
	// Best effort: the count above stands, and the hourly purge reports a
	// store that cannot delete.
	_, _ = p.pool.Exec(ctx, `DELETE FROM sign_in_failures WHERE tenant_id=$1 AND expires_at<$2`, p.tenant, now)
	return failures, last, nil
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
