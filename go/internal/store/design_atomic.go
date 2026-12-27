package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// DesignTransactions runs changes to the versions, evaluations and runs of
// one agent design one after the other, on every gateway. A version cites an
// evaluation and retention deletes evaluations, so both decide and write in
// here. Either everything fn wrote is saved, or nothing.
//
// The wait for the design, each call of the DesignTx and the commit end with
// ctx. nil means that everything was saved, also when ctx ended meanwhile. An
// error means that nothing was, except ErrCommitUncertain: then the changes
// may have been saved. fn must use only the DesignTx: calling the repository
// would wait for itself.
type DesignTransactions interface {
	WithDesign(ctx context.Context, designID string, fn func(DesignTx) error) error
}

// DesignTx reads and changes the records of a design. AllDocuments returns
// those of other designs too.
type DesignTx interface {
	DocumentUpdater
	GetDocument(kind, id string) (json.RawMessage, error)
	AllDocuments(kind string) ([]json.RawMessage, error)
	DeleteDocument(kind, id, action, actor string) error
}

var designKinds = []string{"agent_version", "agent_evaluation", "agent_design_run"}

func designKind(kind string) error {
	if !slices.Contains(designKinds, kind) {
		return fmt.Errorf("%s is not a record of an agent design", kind)
	}
	return nil
}

// --- file/memory backend ---

type fileDesignTx struct {
	ctx     context.Context
	stage   *Store
	changed bool
}

func (t *fileDesignTx) check(kind string) error {
	if err := t.ctx.Err(); err != nil {
		return err
	}
	return designKind(kind)
}

func (t *fileDesignTx) GetDocument(kind, id string) (json.RawMessage, error) {
	if err := t.check(kind); err != nil {
		return nil, err
	}
	return t.stage.GetDocument(kind, id)
}

func (t *fileDesignTx) AllDocuments(kind string) ([]json.RawMessage, error) {
	if err := t.check(kind); err != nil {
		return nil, err
	}
	return t.stage.AllDocuments(kind)
}

func (t *fileDesignTx) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if err := t.check(kind); err != nil {
		return nil, err
	}
	return t.stage.UpdateDocument(kind, id, func(current json.RawMessage) (any, error) {
		value, err := fn(current)
		t.changed = t.changed || err == nil
		return value, err
	}, action, actor)
}

func (t *fileDesignTx) DeleteDocument(kind, id, action, actor string) error {
	if err := t.check(kind); err != nil {
		return err
	}
	err := t.stage.DeleteDocument(kind, id, action, actor)
	t.changed = t.changed || err == nil
	return err
}

func (s *Store) WithDesign(ctx context.Context, _ string, fn func(DesignTx) error) error {
	for !s.mu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	tx := &fileDesignTx{ctx: ctx, stage: s.stageBuckets(designKinds...)}
	if err := fn(tx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil || !tx.changed {
		return err
	}
	// Writing the file can take long. Until the new one is in place, ctx can
	// still stop it.
	tx.stage.mayReplace = ctx.Err
	return s.publishDocuments(tx.stage)
}

// --- PostgreSQL backend ---

type postgresDesignTx struct {
	ctx context.Context
	p   *Postgres
	tx  pgx.Tx
}

func (t postgresDesignTx) GetDocument(kind, id string) (json.RawMessage, error) {
	if err := designKind(kind); err != nil {
		return nil, err
	}
	var raw []byte
	err := t.tx.QueryRow(t.ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3`, t.p.tenant, kind, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return raw, err
}

func (t postgresDesignTx) AllDocuments(kind string) ([]json.RawMessage, error) {
	if err := designKind(kind); err != nil {
		return nil, err
	}
	rows, err := t.tx.Query(t.ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind=$2 ORDER BY created_at DESC`, t.p.tenant, kind)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (json.RawMessage, error) {
		var raw []byte
		err := row.Scan(&raw)
		return raw, err
	})
}

func (t postgresDesignTx) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if err := designKind(kind); err != nil {
		return nil, err
	}
	return t.p.updateDocumentTx(t.ctx, t.tx, kind, id, fn, action, actor)
}

func (t postgresDesignTx) DeleteDocument(kind, id, action, actor string) error {
	if err := designKind(kind); err != nil {
		return err
	}
	tag, err := t.tx.Exec(t.ctx, `DELETE FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3`, t.p.tenant, kind, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return auditTx(t.ctx, t.tx, t.p.tenant, action, kind, id, actor)
}

// WithDesign takes the lock of the design before the lock of any document.
// Nothing that holds a document waits for a design. In READ COMMITTED every
// later statement sees what the previous holder of the lock committed.
func (p *Postgres) WithDesign(ctx context.Context, designID string, fn func(DesignTx) error) error {
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1 || '/agent_design_records/' || $2))`, p.tenant, designID); err != nil {
		return err
	}
	if err := fn(postgresDesignTx{ctx: ctx, p: p, tx: tx}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return classifyTeamCommit(tx.Commit(ctx))
}
