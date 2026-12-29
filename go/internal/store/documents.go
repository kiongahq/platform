package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiongahq/platform/pkg/api"
)

// Documents is the generic, tenant-scoped resource API that newer domains
// (policies, groups, revisions, schedules, media, local accounts) build on.
// Both backends implement it once, so a new resource kind needs no new
// Repository methods. Every mutation writes an audit event in the same
// transaction as the change.
type Documents interface {
	DocumentUpdater
	// GetDocument returns the stored JSON or ErrNotFound.
	GetDocument(kind, id string) (json.RawMessage, error)
	// ListDocuments returns every document of a kind, newest first. A failed
	// read looks like an empty list; use ReadDocuments to decide access.
	ListDocuments(kind string) []json.RawMessage
	// AllDocuments returns every document of a kind, newest first, or an
	// error. Use it wherever a missing document changes what is written or
	// deleted.
	AllDocuments(kind string) ([]json.RawMessage, error)
	// ReadDocuments is ListDocuments, but returns ErrUnavailable when the
	// documents could not all be read.
	ReadDocuments(kind string) ([]json.RawMessage, error)
	// ReadDocumentsTogether returns every document of the kinds as they were at
	// one moment, or ErrUnavailable. Use it when a decision depends on several
	// kinds: read one after the other, they can miss what moved between them.
	ReadDocumentsTogether(kinds ...string) ([]Document, error)
	// DeleteDocument removes a document or returns ErrNotFound.
	DeleteDocument(kind, id, action, actor string) error
	// ChangeDocument is UpdateDocument, or DeleteDocument when fn is nil, for
	// a rule over all documents of a kind. check gets them as stored; its
	// error is returned as it is and nothing is written. Changes of one kind
	// made with ChangeDocument run one after the other, so every change that
	// can break the rule has to use it. check must not call the store.
	ChangeDocument(kind, id string, check func([]json.RawMessage) error, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error)
	// DeleteDocumentIf also asks still, with the current value and while the
	// row is locked. When that returns an error, nothing is deleted.
	DeleteDocumentIf(kind, id string, still func(current json.RawMessage) error, action, actor string) error
}

// Document is a stored document with its place. Unlike a field of the payload,
// Kind and ID are always what it is stored under.
type Document struct {
	Kind    string          `json:"kind"`
	ID      string          `json:"id"`
	Payload json.RawMessage `json:"payload"`
}

// DocumentUpdater permits only transactional read-modify-write operations.
type DocumentUpdater interface {
	// UpdateDocument runs fn on the current value (nil when absent) while
	// holding a row lock, and stores what fn returns. Returning
	// ErrSkipWrite leaves the document unchanged without error. An empty
	// action skips the audit record; use it only for internal bookkeeping
	// such as leases, never for user-visible changes.
	UpdateDocument(kind, id string, fn func(current json.RawMessage) (any, error), action, actor string) (json.RawMessage, error)
}

// ContextDocumentUpdater is DocumentUpdater for work that must end by a
// deadline: nothing is written once ctx has ended. The file store can still wait
// for its lock longer than that.
type ContextDocumentUpdater interface {
	UpdateDocumentContext(ctx context.Context, kind, id string, fn func(current json.RawMessage) (any, error), action, actor string) (json.RawMessage, error)
}

// ErrSkipWrite lets an UpdateDocument callback decline to write.
var ErrSkipWrite = errors.New("skip write")

// GetDoc decodes one document. One that is damaged is as unreadable as one that
// the storage does not give.
func GetDoc[T any](docs Documents, kind, id string) (T, error) {
	var value T
	raw, err := docs.GetDocument(kind, id)
	if err != nil {
		return value, err
	}
	return value, unavailable(json.Unmarshal(raw, &value))
}

// ListDocs decodes every document of a kind, skipping undecodable rows. It must
// not decide access: what it skips may be a denial.
func ListDocs[T any](docs Documents, kind string) []T {
	return decodeDocs[T](docs.ListDocuments(kind))
}

// ReadDocs is ListDocs, but returns the error of a failed read.
func ReadDocs[T any](docs Documents, kind string) ([]T, error) {
	raws, err := docs.ReadDocuments(kind)
	if err != nil {
		return nil, err
	}
	return decodeDocs[T](raws), nil
}

func decodeDocs[T any](raws []json.RawMessage) []T {
	out := []T{}
	for _, raw := range raws {
		var value T
		if json.Unmarshal(raw, &value) == nil {
			out = append(out, value)
		}
	}
	return out
}

// UpdateDoc is the typed form of UpdateDocument. exists reports whether a
// current value was found.
func UpdateDoc[T any](docs DocumentUpdater, kind, id string, fn func(current T, exists bool) (T, error), action, actor string) (T, error) {
	return updateDoc(docs.UpdateDocument, kind, id, fn, action, actor)
}

// UpdateDocContext is UpdateDoc for a ContextDocumentUpdater.
func UpdateDocContext[T any](ctx context.Context, docs ContextDocumentUpdater, kind, id string, fn func(current T, exists bool) (T, error), action, actor string) (T, error) {
	return updateDoc(func(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
		return docs.UpdateDocumentContext(ctx, kind, id, fn, action, actor)
	}, kind, id, fn, action, actor)
}

func updateDoc[T any](update func(string, string, func(json.RawMessage) (any, error), string, string) (json.RawMessage, error), kind, id string, fn func(current T, exists bool) (T, error), action, actor string) (T, error) {
	var result T
	raw, err := update(kind, id, func(current json.RawMessage) (any, error) {
		var value T
		exists := current != nil
		if exists {
			if err := json.Unmarshal(current, &value); err != nil {
				return nil, unavailable(err)
			}
		}
		return fn(value, exists)
	}, action, actor)
	if err != nil {
		return result, err
	}
	return result, unavailable(json.Unmarshal(raw, &result))
}

// --- file/memory backend ---

type storedDocument struct {
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

func (s *Store) GetDocumentContext(ctx context.Context, kind, id string) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := s.GetDocument(kind, id)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return raw, err
}

func (s *Store) GetDocument(kind, id string) (json.RawMessage, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	doc, ok := s.data.Documents[kind][id]
	if !ok {
		return nil, ErrNotFound
	}
	return append(json.RawMessage(nil), doc.Payload...), nil
}

func (s *Store) ReadDocuments(kind string) ([]json.RawMessage, error) {
	return s.ListDocuments(kind), nil
}

func (s *Store) ReadDocumentsTogether(kinds ...string) ([]Document, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []Document{}
	for _, kind := range kinds {
		for id, doc := range s.data.Documents[kind] {
			out = append(out, Document{Kind: kind, ID: id, Payload: append(json.RawMessage(nil), doc.Payload...)})
		}
	}
	return out, nil
}

func (s *Store) ListDocuments(kind string) []json.RawMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listDocuments(kind)
}

// listDocuments requires s.mu.
func (s *Store) listDocuments(kind string) []json.RawMessage {
	docs := make([]storedDocument, 0, len(s.data.Documents[kind]))
	for _, doc := range s.data.Documents[kind] {
		docs = append(docs, doc)
	}
	sort.SliceStable(docs, func(i, j int) bool { return docs[i].CreatedAt.After(docs[j].CreatedAt) })
	out := make([]json.RawMessage, len(docs))
	for i, doc := range docs {
		out[i] = append(json.RawMessage(nil), doc.Payload...)
	}
	return out
}

// AllDocuments cannot fail: the file backend holds every document in memory.
func (s *Store) AllDocuments(kind string) ([]json.RawMessage, error) {
	return s.ListDocuments(kind), nil
}

func (s *Store) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	return s.UpdateDocumentContext(context.Background(), kind, id, fn, action, actor)
}

func (s *Store) UpdateDocumentContext(ctx context.Context, kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.updateDocument(ctx, kind, id, fn, action, actor)
}

func (s *Store) ChangeDocument(kind, id string, check func([]json.RawMessage) error, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := check(s.listDocuments(kind)); err != nil {
		return nil, err
	}
	if fn == nil {
		return nil, s.deleteDocument(kind, id, action, actor)
	}
	return s.updateDocument(context.Background(), kind, id, fn, action, actor)
}

// updateDocument requires s.mu.
func (s *Store) updateDocument(ctx context.Context, kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	existing, ok := s.data.Documents[kind][id]
	var current json.RawMessage
	if ok {
		current = append(json.RawMessage(nil), existing.Payload...)
	}
	value, err := fn(current)
	if errors.Is(err, ErrSkipWrite) {
		if !ok {
			return nil, ErrNotFound
		}
		return current, nil
	}
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var meta ragMetadata
	if kind == RAGKind {
		meta, err = ragMetadataFor(value, payload)
		if err != nil {
			return nil, err
		}
		if !ok {
			count := 0
			for _, doc := range s.data.Documents[RAGSummaryKind] {
				var item ragMetadata
				if err = json.Unmarshal(doc.Payload, &item); err != nil {
					return nil, unavailable(err)
				}
				if item.Project == meta.Project {
					count++
				}
			}
			if count >= MaxProjectRAGs {
				return nil, ErrRAGLimit
			}
		}
		ids := meta.localBases()
		for _, base := range ids {
			if _, ok := s.data.Documents[RAGBaseKind][base]; !ok {
				return nil, ErrNotFound
			}
		}
	}
	if err := ctx.Err(); err != nil { // it may have ended while fn ran
		return nil, err
	}
	stage := s.stageDocument(kind)
	if stage.data.Documents == nil {
		stage.data.Documents = map[string]map[string]storedDocument{}
	}
	if stage.data.Documents[kind] == nil {
		stage.data.Documents[kind] = map[string]storedDocument{}
	}
	created := time.Now().UTC()
	if ok {
		created = existing.CreatedAt
	}
	if kind == RAGKind {
		if stage.data.Documents[RAGSummaryKind] == nil {
			stage.data.Documents[RAGSummaryKind] = map[string]storedDocument{}
		}
		stage.data.Documents[RAGSummaryKind][id] = storedDocument{Payload: meta.summary, CreatedAt: created}
	}
	stage.data.Documents[kind][id] = storedDocument{Payload: slices.Clone(payload), CreatedAt: created}
	if action != "" {
		if err := stage.documentAudit(action, kind, id, actor); err != nil {
			return nil, err
		}
	}
	if err := s.publishDocuments(stage); err != nil {
		return nil, err
	}
	return payload, nil
}

func (s *Store) DeleteDocument(kind, id, action, actor string) error {
	return s.DeleteDocumentIf(kind, id, func(json.RawMessage) error { return nil }, action, actor)
}

func (s *Store) DeleteDocumentIf(kind, id string, still func(current json.RawMessage) error, action, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.data.Documents[kind][id]
	if !ok {
		return ErrNotFound
	}
	if err := still(slices.Clone(current.Payload)); err != nil {
		return err
	}
	return s.deleteDocument(kind, id, action, actor)
}

// deleteDocument requires s.mu.
func (s *Store) deleteDocument(kind, id, action, actor string) error {
	if _, ok := s.data.Documents[kind][id]; !ok {
		return ErrNotFound
	}
	if kind == RAGBaseKind {
		for _, d := range s.data.Documents[RAGSummaryKind] {
			var item ragMetadata
			if err := json.Unmarshal(d.Payload, &item); err != nil {
				return unavailable(err)
			}
			if slices.Contains(item.IDs, id) {
				return ErrBaseInUse
			}
		}
	}
	stage := s.stageDocument(kind)
	if kind == RAGKind {
		delete(stage.data.Documents[RAGSummaryKind], id)
	}
	delete(stage.data.Documents[kind], id)
	if err := stage.documentAudit(action, kind, id, actor); err != nil {
		return err
	}
	return s.publishDocuments(stage)
}

// --- PostgreSQL backend ---

func (p *Postgres) GetDocument(kind, resourceID string) (json.RawMessage, error) {
	return p.GetDocumentContext(context.Background(), kind, resourceID)
}

func (p *Postgres) GetDocumentContext(ctx context.Context, kind, resourceID string) (json.RawMessage, error) {
	var raw []byte
	err := p.pool.QueryRow(ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3`, p.tenant, kind, resourceID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return raw, unavailable(err)
}

func (p *Postgres) ListDocuments(kind string) []json.RawMessage {
	out, err := p.ReadDocuments(kind)
	if err != nil {
		return nil
	}
	return out
}

// AllDocuments is ReadDocuments.
func (p *Postgres) AllDocuments(kind string) ([]json.RawMessage, error) { return p.ReadDocuments(kind) }

func (p *Postgres) ReadDocuments(kind string) ([]json.RawMessage, error) {
	return p.readDocuments(context.Background(), p.pool, kind)
}

func (p *Postgres) readDocuments(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, kind string) ([]json.RawMessage, error) {
	return readJSON(ctx, db, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind=$2 ORDER BY created_at DESC`, p.tenant, kind)
}

// ReadDocumentsTogether is one statement, because PostgreSQL gives each
// statement one moment of the whole database.
func (p *Postgres) ReadDocumentsTogether(kinds ...string) ([]Document, error) {
	rows, err := readJSON(context.Background(), p.pool, `SELECT jsonb_build_object('kind', kind, 'id', id, 'payload', payload) FROM platform_resources WHERE tenant_id=$1 AND kind = ANY($2)`, p.tenant, kinds)
	if err != nil {
		return nil, err
	}
	out := make([]Document, len(rows))
	for i, row := range rows {
		if err := json.Unmarshal(row, &out[i]); err != nil {
			return nil, unavailable(err)
		}
	}
	return out, nil
}

// readJSON returns the rows of a query with one JSON column. Part of the rows is
// ErrUnavailable, not a shorter list.
func readJSON(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string, args ...any) ([]json.RawMessage, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, unavailable(err)
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, unavailable(err)
		}
		out = append(out, raw)
	}
	// The connection may also fail part way through the list.
	if err := rows.Err(); err != nil {
		return nil, unavailable(err)
	}
	return out, nil
}

func (p *Postgres) UpdateDocument(kind, resourceID string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	return p.UpdateDocumentContext(context.Background(), kind, resourceID, fn, action, actor)
}

func (p *Postgres) UpdateDocumentContext(ctx context.Context, kind, resourceID string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, err
	}
	defer rollback(ctx, tx)
	payload, err := p.updateDocumentTx(ctx, tx, kind, resourceID, fn, action, actor)
	if err != nil {
		return nil, err
	}
	return payload, classifyDocumentCommit(kind, tx.Commit(ctx))
}

// ChangeDocument takes the lock on the kind before the document's own lock
// and rows. Nothing that holds a document waits for the lock on a kind.
func (p *Postgres) ChangeDocument(kind, resourceID string, check func([]json.RawMessage) error, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	ctx := context.Background()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, unavailable(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := p.lockTx(ctx, tx, "/documents/"+kind); err != nil {
		return nil, unavailable(err)
	}
	current, err := readJSON(ctx, tx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind=$2 ORDER BY created_at DESC`, p.tenant, kind)
	if err != nil {
		return nil, err
	}
	if err := check(current); err != nil {
		return nil, err
	}
	var payload json.RawMessage
	if fn == nil {
		err = p.deleteDocumentTx(ctx, tx, kind, resourceID, action, actor)
	} else {
		payload, err = p.updateDocumentTx(ctx, tx, kind, resourceID, fn, action, actor)
	}
	if err != nil {
		return nil, err
	}
	return payload, classifyDocumentCommit(kind, tx.Commit(ctx))
}

func (p *Postgres) updateDocumentTx(ctx context.Context, tx pgx.Tx, kind, resourceID string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	var err error
	// Serialize concurrent creators of the same id as well as updaters: a
	// row lock alone cannot lock a row that does not exist yet.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1 || '/' || $2 || '/' || $3))`, p.tenant, kind, resourceID); err != nil {
		return nil, err
	}
	var current json.RawMessage
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3 FOR UPDATE`, p.tenant, kind, resourceID).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		current = raw
	}
	value, err := fn(current)
	if errors.Is(err, ErrSkipWrite) {
		if current == nil {
			return nil, ErrNotFound
		}
		return current, nil
	}
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if kind == RAGKind {
		meta, err := ragMetadataFor(value, payload)
		if err != nil {
			return nil, err
		}
		if current == nil {
			// Serialize quota decisions across gateway processes.
			if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1),hashtext($2))`, p.tenant, meta.Project); err != nil {
				return nil, err
			}
			var count int
			if err = tx.QueryRow(ctx, `SELECT count(*) FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND payload->>'project_id'=$3`, p.tenant, RAGSummaryKind, meta.Project).Scan(&count); err != nil {
				return nil, err
			}
			if count >= MaxProjectRAGs {
				return nil, ErrRAGLimit
			}
		}
		for _, base := range meta.localBases() {
			var held string
			err = tx.QueryRow(ctx, `SELECT id FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3 FOR KEY SHARE`, p.tenant, RAGBaseKind, base).Scan(&held)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrNotFound
			}
			if err != nil {
				return nil, err
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO platform_resources (tenant_id,kind,id,payload) VALUES ($1,$2,$3,$4)
 ON CONFLICT (tenant_id,kind,id) DO UPDATE SET payload=EXCLUDED.payload, updated_at=now()`, p.tenant, RAGSummaryKind, resourceID, meta.summary); err != nil {
			return nil, err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO platform_resources (tenant_id,kind,id,payload) VALUES ($1,$2,$3,$4)
		ON CONFLICT (tenant_id,kind,id) DO UPDATE SET payload=EXCLUDED.payload, updated_at=now()`, p.tenant, kind, resourceID, payload); err != nil {
		return nil, err
	}
	if action != "" {
		if err = auditTx(ctx, tx, p.tenant, action, kind, resourceID, actor); err != nil {
			return nil, err
		}
	}
	return payload, nil
}

func (p *Postgres) DeleteDocument(kind, resourceID, action, actor string) error {
	return p.deleteDocument(kind, resourceID, nil, action, actor)
}

func (p *Postgres) DeleteDocumentIf(kind, resourceID string, still func(current json.RawMessage) error, action, actor string) error {
	return p.deleteDocument(kind, resourceID, still, action, actor)
}

func (p *Postgres) deleteDocument(kind, resourceID string, still func(current json.RawMessage) error, action, actor string) error {
	ctx := context.Background()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if still != nil {
		var current []byte
		err = tx.QueryRow(ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3 FOR UPDATE`, p.tenant, kind, resourceID).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err = still(current); err != nil {
			return err
		}
	}
	if err := p.deleteDocumentTx(ctx, tx, kind, resourceID, action, actor); err != nil {
		return err
	}
	return classifyDocumentCommit(kind, tx.Commit(ctx))
}

func (p *Postgres) deleteDocumentTx(ctx context.Context, tx pgx.Tx, kind, resourceID, action, actor string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3`, p.tenant, kind, resourceID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if kind == RAGKind {
		if _, err = tx.Exec(ctx, `DELETE FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND id=$3`, p.tenant, RAGSummaryKind, resourceID); err != nil {
			return err
		}
	}
	// DELETE waits for any referencing writer's key-share lock. A new
	// statement in READ COMMITTED then sees that writer's committed references.
	if kind == RAGBaseKind {
		var used bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM platform_resources WHERE tenant_id=$1 AND kind=$2 AND (payload->'knowledge_base_ids') ? $3)`, p.tenant, RAGSummaryKind, resourceID).Scan(&used); err != nil {
			return err
		}
		if used {
			return ErrBaseInUse
		}
	}
	return auditTx(ctx, tx, p.tenant, action, kind, resourceID, actor)
}

func classifyDocumentCommit(kind string, err error) error {
	if teamResource(kind) {
		return classifyTeamCommit(err)
	}
	return err
}

func auditTx(ctx context.Context, tx pgx.Tx, tenant, action, kind, resourceID, actor string) error {
	event := api.AuditEvent{ID: id("evt"), Action: action, Resource: kind, ResourceID: resourceID, Actor: actorOrAnonymous(actor), CreatedAt: time.Now().UTC()}
	payload, _ := json.Marshal(event)
	if _, err := tx.Exec(ctx, `INSERT INTO audit_events (tenant_id,id,action,resource,resource_id,actor,metadata,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		tenant, event.ID, event.Action, event.Resource, event.ResourceID, event.Actor, event.Metadata, event.CreatedAt); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO outbox_events (tenant_id,id,topic,event_key,payload) VALUES ($1,$2,$3,$4,$5)`,
		tenant, id("out"), "kionga.audit.operations", resourceID, payload)
	return err
}
