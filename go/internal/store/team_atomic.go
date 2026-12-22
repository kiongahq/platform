package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrCommitUncertain includes an ambiguous PostgreSQL commit or directory sync failure.
// Keep the visible version in memory. Reconcile by ID before retrying.
var ErrCommitUncertain = errors.New("commit durability uncertain")

const teamAuditOutbox = "team_audit_outbox"

// Bound the single-process queue without dropping an unacknowledged entry.
const maxTeamOutbox = 100000

var ErrTeamOutboxFull = errors.New("local team audit outbox full")

// TeamRunTransactions serializes the run first, then its workers, event
// tail and scheduling index. Callers must use only the supplied updater,
// with no external calls or re-entry into the repository.
type TeamRunTransactions interface {
	TeamWriteCapacity() error
	WithTeamRun(context.Context, string, string, string, func(DocumentUpdater) error) error
}

// Copy only touched buckets. Existing document payloads are immutable.
// An in-memory single-document write cannot fail after validation.
func (s *Store) stageDocument(kind string) *Store {
	if s.path == "" {
		return s
	}
	if kind == RAGKind {
		return s.stageBuckets(kind, RAGSummaryKind)
	}
	return s.stageBuckets(kind)
}

func (s *Store) stageBuckets(kinds ...string) *Store {
	stage := &Store{data: s.data}
	stage.data.Documents = maps.Clone(s.data.Documents)
	if stage.data.Documents == nil {
		stage.data.Documents = make(map[string]map[string]storedDocument)
	}
	for _, kind := range kinds {
		stage.data.Documents[kind] = maps.Clone(s.data.Documents[kind])
	}
	return stage
}

func (s *Store) publishDocuments(stage *Store) error {
	if s == stage {
		return nil
	}
	stage.path = s.path
	err := stage.persist()
	if err == nil || errors.Is(err, ErrCommitUncertain) {
		s.data = stage.data
	}
	return err
}

type teamUpdate struct {
	run                        string
	started, changed, existing bool
	phase                      int
	lastWorker                 string
	failed                     error
	write                      func(string, string, func(json.RawMessage) (any, error)) (json.RawMessage, error)
}

var errTeamTransaction = errors.New("invalid team run transaction")

func (t *teamUpdate) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if t.failed != nil {
		return nil, t.failed
	}
	// Impose one global order across all transactions, including retries.
	valid := false
	switch kind {
	case "team_run":
		valid = t.phase == 0 && id == t.run
		t.phase = 1
	case "team_worker":
		valid = t.phase == 1 && id > t.lastWorker
		t.lastWorker = id
	case "team_run_event_tail":
		valid = t.phase == 1 && id == t.run
		t.phase = 2
	case "team_run_index":
		valid = (t.phase == 1 || t.phase == 2) && id == "active"
		t.phase = 3
	}
	if !valid || action != "" || actor != "" || fn == nil || t.write == nil {
		t.failed = errTeamTransaction
		return nil, t.failed
	}
	t.started = true
	absentSkip := false
	raw, err := t.write(kind, id, func(current json.RawMessage) (any, error) {
		if kind == "team_run" {
			t.existing = current != nil
		}
		value, err := fn(current)
		absentSkip = kind == "team_worker" && current == nil && errors.Is(err, ErrSkipWrite)
		if err == nil {
			t.changed = true
		}
		return value, err
	})
	if !absentSkip || !errors.Is(err, ErrNotFound) {
		t.failed = err
	}
	return raw, err
}

func (t *teamUpdate) auditAction(action string) string {
	if t.existing && action == "team_run.started" {
		return "team_run.reconciled"
	}
	return action
}

func (t *teamUpdate) apply(ctx context.Context, action, actor string, fn func(DocumentUpdater) error) error {
	defer func() { t.write = nil }()
	if t.run == "" || !strings.HasPrefix(action, "team_run.") || strings.TrimSpace(actor) == "" || fn == nil {
		return errTeamTransaction
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := fn(t); err != nil {
		return err
	}
	if t.failed != nil {
		return t.failed
	}
	if !t.started {
		return errTeamTransaction
	}
	return ctx.Err()
}

// TeamWriteCapacity is an early refusal, not a reservation. A concurrent
// writer can consume the last slot before a reply is ready.
func (s *Store) TeamWriteCapacity() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.data.Documents[teamAuditOutbox]) >= maxTeamOutbox {
		return ErrTeamOutboxFull
	}
	return nil
}

func (*Postgres) TeamWriteCapacity() error { return nil }

func (s *Store) WithTeamRun(ctx context.Context, run, action, actor string, fn func(DocumentUpdater) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stage := s.stageBuckets("team_run", "team_worker", "team_run_event_tail", "team_run_index", teamAuditOutbox)
	t := teamUpdate{run: run, write: func(kind, id string, change func(json.RawMessage) (any, error)) (json.RawMessage, error) {
		return stage.UpdateDocument(kind, id, change, "", "")
	}}
	if err := t.apply(ctx, action, actor, fn); err != nil || !t.changed {
		return err
	}
	if len(stage.data.Documents[teamAuditOutbox]) >= maxTeamOutbox {
		return ErrTeamOutboxFull
	}
	stage.record(t.auditAction(action), "team_run", run, actor, nil)
	event := stage.data.Audit[0]
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if stage.data.Documents[teamAuditOutbox] == nil {
		stage.data.Documents[teamAuditOutbox] = map[string]storedDocument{}
	}
	stage.data.Documents[teamAuditOutbox][event.ID] = storedDocument{Payload: payload, CreatedAt: event.CreatedAt}
	return s.publishDocuments(stage)
}

func (p *Postgres) WithTeamRun(ctx context.Context, run, action, actor string, fn func(DocumentUpdater) error) error {
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	t := teamUpdate{run: run, write: func(kind, id string, change func(json.RawMessage) (any, error)) (json.RawMessage, error) {
		return p.updateDocumentTx(ctx, tx, kind, id, change, "", "")
	}}
	if err := t.apply(ctx, action, actor, fn); err != nil {
		return err
	}
	if t.changed {
		if err := auditTx(ctx, tx, p.tenant, t.auditAction(action), "team_run", run, actor); err != nil {
			return err
		}
	}
	return classifyTeamCommit(tx.Commit(ctx))
}

func classifyTeamCommit(err error) error {
	if err != nil && !errors.Is(err, pgx.ErrTxCommitRollback) {
		return errors.Join(ErrCommitUncertain, err)
	}
	return err
}
