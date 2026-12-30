package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiongahq/platform/pkg/api"
)

// ErrCommitUncertain includes an ambiguous PostgreSQL commit or directory sync failure.
// Keep the visible version in memory. Reconcile by ID before retrying.
var ErrCommitUncertain = errors.New("commit durability uncertain")

const teamAuditOutbox = "team_audit_outbox"

// Bound the single-process queue without dropping an unacknowledged entry.
const maxTeamOutbox = 100000

// Reserve a bounded emergency margin for stopping work and recording
// already incurred costs after normal admission closes.
const teamStopReserve = 1024

func teamOutboxLimit(action string) int {
	switch action {
	case "team_run.verification_worker_receipt", "team_run.verification_judge_receipt", "team_run.verification_receipt", "team_run.sandbox_recorded", "team_run.slot_released", "team_run.worker_released", "team_run.failed", "team_run.stopped_usage", "team_run.settled", "team_run.cancel_requested", "team_run.cancelled", "team_run.worker_cancelled", "team_run.tool_result":
		return maxTeamOutbox
	default:
		return maxTeamOutbox - teamStopReserve
	}
}

var ErrTeamOutboxFull = errors.New("local team audit outbox full")

// TeamRunTransactions serializes the run first, then its workers, event
// tail and scheduling index. Callers must use only the supplied updater,
// with no external calls or re-entry into the repository.
type TeamRunTransactions interface {
	TeamWriteCapacity() error
	WithTeamRun(context.Context, string, string, string, func(DocumentUpdater) error) error
}

func teamResource(kind string) bool {
	return kind == "agent_definition" || kind == "agent_team"
}

func (stage *Store) documentAudit(action, kind, id, actor string) error {
	if teamResource(kind) {
		if len(stage.data.Documents[teamAuditOutbox]) >= maxTeamOutbox-teamStopReserve {
			return ErrTeamOutboxFull
		}
		return stage.teamAudit(action, kind, id, actor)
	}
	stage.record(action, kind, id, actor, nil)
	return nil
}

func (s *Store) stageDocument(kind string) *Store {
	if teamResource(kind) {
		return s.stageBuckets(kind, teamAuditOutbox)
	}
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
		s.unconfirmed = stage.unconfirmed
	}
	return err
}

// VerificationProfile reads only the transaction actor, never an arbitrary
// subject. The run and worker must already be locked. Missing profiles
// cannot authorize a check. A suspended profile has Disabled=true and
// callers must refuse it even when the read succeeds.
// A failed read poisons the transaction.
func (t *teamUpdate) VerificationProfile() (api.UserAccess, error) {
	if t.failed != nil {
		return api.UserAccess{}, t.failed
	}
	if t.profile == nil || !t.existing || !t.hasWorker || t.phase != 1 || t.changed || t.write == nil {
		t.failed = errTeamTransaction
		return api.UserAccess{}, t.failed
	}
	profile, err := t.profile()
	t.failed = err
	return profile, err
}

type teamUpdate struct {
	hasWorker                  bool
	profile                    func() (api.UserAccess, error)
	run                        string
	started, changed, existing bool
	phase                      int
	lastWorker, lastApproval   string
	locked                     map[string]bool
	approvals                  []struct{ action, id string }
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
	key := kind + "/" + id
	if t.locked == nil {
		t.locked = map[string]bool{}
	}
	// A read-for-update may be followed by a write on the same locked
	// row. Only first acquisitions participate in lock ordering.
	if t.phase <= 2 && t.locked[key] {
		valid = true
	} else {
		switch kind {
		case "team_run":
			valid = t.phase == 0 && id == t.run
			t.phase = 1
		case "team_worker":
			valid = t.phase == 1 && id > t.lastWorker
			t.lastWorker = id
		case "team_run_slots":
			valid = t.phase == 1 && t.lastWorker == "" && id == t.run
			t.phase = 4
		case "agent_approval":
			valid = (t.phase == 1 || t.phase == 2) && strings.HasPrefix(id, "apr-") && id > t.lastApproval
			t.lastApproval = id
			t.phase = 2
		case "team_run_event_tail":
			valid = t.phase >= 1 && t.phase <= 3 && id == t.run
			t.phase = 3
		case "team_run_index":
			valid = t.phase >= 1 && t.phase <= 3 && id == "active"
			t.phase = 4
		}
		if valid && t.phase <= 2 {
			t.locked[key] = true
		}
	}
	approvalAudit := kind == "agent_approval" && strings.HasPrefix(action, "agent_approval.")
	if !valid || (action != "" && !approvalAudit) || actor != "" || fn == nil || t.write == nil {
		t.failed = errTeamTransaction
		return nil, t.failed
	}
	t.started = true
	absentSkip := false
	raw, err := t.write(kind, id, func(current json.RawMessage) (any, error) {
		if kind == "team_run" {
			t.existing = current != nil
		}
		if kind == "team_worker" {
			t.hasWorker = current != nil
		}
		value, err := fn(current)
		absentSkip = kind == "team_worker" && current == nil && errors.Is(err, ErrSkipWrite)
		if err == nil {
			t.changed = true
			if approvalAudit {
				t.approvals = append(t.approvals, struct{ action, id string }{action, id})
			}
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
	defer func() { t.write = nil; t.profile = nil }()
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
	if len(s.data.Documents[teamAuditOutbox]) >= maxTeamOutbox-teamStopReserve {
		return ErrTeamOutboxFull
	}
	return nil
}

func (*Postgres) TeamWriteCapacity() error { return nil }

func (s *Store) WithTeamRun(ctx context.Context, run, action, actor string, fn func(DocumentUpdater) error) error {
	verifying := strings.HasPrefix(action, "team_run.verification_")
	if verifying && ctx.Done() != nil {
		for !s.mu.TryLock() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	} else {
		s.mu.Lock()
	}

	defer s.mu.Unlock()
	stage := s.stageBuckets("team_run", "team_worker", "team_run_event_tail", "team_run_index", "team_run_slots", "agent_approval", teamAuditOutbox)
	t := teamUpdate{run: run, write: func(kind, id string, change func(json.RawMessage) (any, error)) (json.RawMessage, error) {
		return stage.UpdateDocument(kind, id, change, "", "")
	}}
	if verifying {
		t.profile = func() (api.UserAccess, error) {
			if err := ctx.Err(); err != nil {
				return api.UserAccess{}, err
			}
			for _, value := range stage.data.UserAccess {
				if value.Subject == actor {
					raw, err := json.Marshal(value)
					if err != nil {
						return api.UserAccess{}, err
					}
					return decodeStoredValue[api.UserAccess](raw)
				}
			}
			return api.UserAccess{}, ErrNotFound
		}
	}
	if err := t.apply(ctx, action, actor, fn); err != nil {
		return err
	}
	if !t.changed {
		// A visible receipt can come from a rename whose directory sync
		// failed. Re-establish the file before acknowledging a replay.
		// Do not emit a second audit or consume another queue slot.
		if s.path != "" && strings.HasPrefix(action, "team_run.verification_") {
			if err := s.confirmVerification(); err != nil {
				return errors.Join(ErrCommitUncertain, err)
			}
		}
		return ctx.Err()
	}
	if len(stage.data.Documents[teamAuditOutbox])+len(t.approvals) >= teamOutboxLimit(action) {
		return ErrTeamOutboxFull
	}
	for _, a := range t.approvals {
		if err := stage.teamAudit(a.action, "agent_approval", a.id, actor); err != nil {
			return err
		}
	}
	if err := stage.teamAudit(t.auditAction(action), "team_run", run, actor); err != nil {
		return err
	}
	return s.publishDocuments(stage)
}

func (stage *Store) teamAudit(action, kind, id, actor string) error {
	stage.record(action, kind, id, actor, nil)
	event := stage.data.Audit[0]
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if stage.data.Documents[teamAuditOutbox] == nil {
		stage.data.Documents[teamAuditOutbox] = map[string]storedDocument{}
	}
	stage.data.Documents[teamAuditOutbox][event.ID] = storedDocument{Payload: payload, CreatedAt: event.CreatedAt}
	return nil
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
	if strings.HasPrefix(action, "team_run.verification_") {
		t.profile = func() (api.UserAccess, error) {
			var raw []byte
			err := tx.QueryRow(ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind='user_access' AND id=$2 FOR SHARE`, p.tenant, actor).Scan(&raw)
			if errors.Is(err, pgx.ErrNoRows) {
				return api.UserAccess{}, ErrNotFound
			}
			if err != nil {
				return api.UserAccess{}, err
			}
			return decodeStoredValue[api.UserAccess](raw)
		}
	}
	if err := t.apply(ctx, action, actor, fn); err != nil {
		return err
	}
	if t.changed {
		for _, a := range t.approvals {
			if err := auditTx(ctx, tx, p.tenant, a.action, "agent_approval", a.id, actor); err != nil {
				return err
			}
		}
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
