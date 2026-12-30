package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiongahq/platform/pkg/api"
)

// ErrConnectionChanged is returned when a connection no longer points at the
// service, address and credential the caller checked.
var ErrConnectionChanged = errors.New("the connection changed while it was being checked; try again")

// ErrConnectionTypeLocked is returned when an update would change the service
// of a connection that has been activated as a runtime.
var ErrConnectionTypeLocked = errors.New("an activated runtime connection cannot change its service; create a new connection instead")

// ErrConnectionUnverified is returned when an update would change the address
// or credential of an activated runtime connection without a passing check.
var ErrConnectionUnverified = errors.New("an activated runtime connection must pass its check before its address or credential changes")

// ErrRunsActive is returned when a write would change the active runtime
// while a pipeline is queued or running.
var ErrRunsActive = errors.New("wait for running and queued pipelines to finish before changing runtimes")

// ErrConnectionActive is returned when a removal would take away the runtime
// that new operations use.
var ErrConnectionActive = errors.New("this connection is the active runtime for new operations; select Use for new operations on another connection of this service first, then remove this one")

// ActiveRuntime returns the connection new operations of a service use, which
// is the one activated last, or nil when none was activated.
func ActiveRuntime(connections []api.Connection, kind string) *api.Connection {
	var selected *api.Connection
	for _, c := range connections {
		if c.Type == kind && c.ActivatedAt != nil && (selected == nil || c.ActivatedAt.After(*selected.ActivatedAt)) {
			copy := c
			selected = &copy
		}
	}
	return selected
}

// runsInFlight reports whether any run is queued or running.
func runsInFlight(runs []api.PipelineRun) bool {
	for _, run := range runs {
		if run.Status == "queued" || run.Status == "running" {
			return true
		}
	}
	return false
}

// changesRuntime reports whether writing next over previous (nil for a new
// record) changes a runtime that new operations use: it activates a
// connection, deactivates one, or moves an active one to another service,
// address or credential. Such a write must not land while a pipeline is
// queued or running, or the run would see its runtime change under it.
func changesRuntime(previous *api.Connection, next api.Connection) bool {
	wasActive := previous != nil && previous.ActivatedAt != nil
	switch {
	case next.ActivatedAt == nil:
		return wasActive
	case !wasActive || !previous.ActivatedAt.Equal(*next.ActivatedAt):
		return true
	default:
		return !sameConnectionTarget(*previous, next)
	}
}

// ValidateConnectionRequest holds the rules create and update share.
func ValidateConnectionRequest(req api.CreateConnectionRequest) error {
	if req.Name == "" || req.Type == "" || req.SecretRef == "" {
		return errors.New("name, type and secret_ref are required")
	}
	return nil
}

// connectionNameTaken reports whether another connection already uses name.
func connectionNameTaken(items []api.Connection, name, exceptID string) bool {
	for _, item := range items {
		if item.ID != exceptID && strings.EqualFold(item.Name, name) {
			return true
		}
	}
	return false
}

// ConnectionTargetChanged reports whether req points the connection at a
// different service, address or credential. A rename alone does not.
func ConnectionTargetChanged(current api.Connection, req api.CreateConnectionRequest) bool {
	return current.Type != req.Type || current.Endpoint != req.Endpoint || current.SecretRef != req.SecretRef
}

// applyConnectionUpdate is the update rule both stores share. The ID, creation
// time and activation are kept. When the target changes the last check no
// longer describes the connection: verified records the caller's passing
// check, otherwise the connection returns to pending until it is tested. An
// activated connection keeps its service and only accepts a verified target,
// so the active runtime never points at an address nobody checked.
func applyConnectionUpdate(current api.Connection, req api.CreateConnectionRequest, verified bool, now time.Time) (api.Connection, []string, error) {
	changed := []string{}
	if current.Name != req.Name {
		changed = append(changed, "name")
	}
	if current.Type != req.Type {
		changed = append(changed, "type")
	}
	if current.Endpoint != req.Endpoint {
		changed = append(changed, "endpoint")
	}
	if current.SecretRef != req.SecretRef {
		changed = append(changed, "secret_ref")
	}
	target := ConnectionTargetChanged(current, req)
	if current.ActivatedAt != nil && target {
		if current.Type != req.Type {
			return current, nil, ErrConnectionTypeLocked
		}
		if !verified {
			return current, nil, ErrConnectionUnverified
		}
	}
	current.Name, current.Type, current.Endpoint, current.SecretRef = req.Name, req.Type, req.Endpoint, req.SecretRef
	switch {
	case !target:
	case verified:
		current.Status, current.CheckedAt, current.Message = "healthy", &now, "Verified after the change"
		if current.ActivatedAt != nil {
			current.Message = "Verified after the change and still active for new operations"
		}
	default:
		current.Status, current.CheckedAt, current.Message = "pending", nil, "Configuration changed. Run Test to check it."
	}
	return current, changed, nil
}

// UpdateConnection replaces the name, service, address and credential
// reference of a connection while it still has the version the caller was
// shown (ConnectionVersion). An empty or older version is refused with
// ErrConnectionChanged, so an edit never overwrites what somebody saved since.
// See applyConnectionUpdate for the other rules.
func (s *Store) UpdateConnection(connectionID, version string, req api.CreateConnectionRequest, verified bool, actor string) (api.Connection, error) {
	if err := ValidateConnectionRequest(req); err != nil {
		return api.Connection{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Connections {
		if s.data.Connections[i].ID != connectionID {
			continue
		}
		current := s.data.Connections[i]
		if ConnectionVersion(current) != version {
			return api.Connection{}, ErrConnectionChanged
		}
		if !strings.EqualFold(current.Name, req.Name) && connectionNameTaken(s.data.Connections, req.Name, connectionID) {
			return api.Connection{}, ErrConflict
		}
		updated, changed, err := applyConnectionUpdate(current, req, verified, time.Now().UTC())
		if err != nil {
			return api.Connection{}, err
		}
		// Submission appends runs under the same mutex, so this check and the
		// write below are one step for it.
		if changesRuntime(&current, updated) && runsInFlight(s.data.Runs) {
			return api.Connection{}, ErrRunsActive
		}
		s.data.Connections[i] = updated
		s.record("connection.updated", "connection", connectionID, actor, map[string]any{"changed": changed})
		return updated, s.persist()
	}
	return api.Connection{}, ErrNotFound
}

// UpdateConnection follows the rules of the file store. The version is
// compared under the lock that every connection write on any replica takes.
func (p *Postgres) UpdateConnection(connectionID, version string, req api.CreateConnectionRequest, verified bool, actor string) (api.Connection, error) {
	if err := ValidateConnectionRequest(req); err != nil {
		return api.Connection{}, err
	}
	return p.connectionWrite("connection.updated", actor, func(existing []api.Connection) (api.Connection, map[string]any, error) {
		current, err := findConnection(existing, connectionID)
		if err != nil {
			return current, nil, err
		}
		if ConnectionVersion(current) != version {
			return current, nil, ErrConnectionChanged
		}
		if !strings.EqualFold(current.Name, req.Name) && connectionNameTaken(existing, req.Name, connectionID) {
			return current, nil, ErrConflict
		}
		next, changed, err := applyConnectionUpdate(current, req, verified, time.Now().UTC())
		return next, map[string]any{"changed": changed}, err
	})
}

// CreateConnection adds a connection. The file store has always refused a
// second connection with a used name; this store now does too, or a rename
// could not keep names unique.
func (p *Postgres) CreateConnection(req api.CreateConnectionRequest, actor string) (api.Connection, error) {
	if err := ValidateConnectionRequest(req); err != nil {
		return api.Connection{}, err
	}
	return p.connectionWrite("connection.created", actor, func(existing []api.Connection) (api.Connection, map[string]any, error) {
		if connectionNameTaken(existing, req.Name, "") {
			return api.Connection{}, nil, ErrConflict
		}
		return api.Connection{ID: id("conn"), Name: req.Name, Type: req.Type, Endpoint: req.Endpoint, SecretRef: req.SecretRef, Status: "pending", CreatedAt: time.Now().UTC()}, nil, nil
	})
}

// UpdateConnectionStatus records a check. It takes the same lock as the other
// connection writes, so it cannot write back a record read before an update.
func (p *Postgres) UpdateConnectionStatus(connectionID, status, message, actor string) (api.Connection, error) {
	return p.connectionWrite("connection.checked", actor, func(existing []api.Connection) (api.Connection, map[string]any, error) {
		current, err := findConnection(existing, connectionID)
		if err != nil {
			return current, nil, err
		}
		now := time.Now().UTC()
		current.Status, current.Message, current.CheckedAt = status, message, &now
		return current, map[string]any{"status": status}, nil
	})
}

// sameConnectionTarget reports whether two records point at the same
// service, address and credential.
func sameConnectionTarget(a, b api.Connection) bool {
	return a.Type == b.Type && a.Endpoint == b.Endpoint && a.SecretRef == b.SecretRef
}

// ConnectionVersion identifies what a person sees of a connection: its name,
// service, address, credential reference, state and activation. It is derived
// from the record, so every write that changes one of them changes it, also
// for records stored before versions existed. A repeated check with the same
// result does not.
func ConnectionVersion(c api.Connection) string {
	fields := []string{c.ID, c.Name, c.Type, c.Endpoint, c.SecretRef, c.Status, ""}
	if c.ActivatedAt != nil {
		fields[len(fields)-1] = c.ActivatedAt.UTC().Format(time.RFC3339Nano)
	}
	raw, _ := json.Marshal(fields) // strings always marshal
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func activated(c api.Connection, now time.Time) api.Connection {
	c.ActivatedAt = &now
	c.Status, c.CheckedAt, c.Message = "healthy", &now, "Verified and activated for new operations"
	return c
}

func findConnection(items []api.Connection, id string) (api.Connection, error) {
	for _, item := range items {
		if item.ID == id {
			return item, nil
		}
	}
	return api.Connection{}, ErrNotFound
}

// ActivateConnection activates the connection the caller verified. If its
// service, address or credential changed since, nothing is activated and
// ErrConnectionChanged is returned, so an unchecked target never becomes the
// runtime. While a pipeline is queued or running it returns ErrRunsActive.
func (s *Store) ActivateConnection(verified api.Connection, actor string) (api.Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Connections {
		c := &s.data.Connections[i]
		if c.ID != verified.ID {
			continue
		}
		if !sameConnectionTarget(*c, verified) {
			return api.Connection{}, ErrConnectionChanged
		}
		if runsInFlight(s.data.Runs) {
			return api.Connection{}, ErrRunsActive
		}
		*c = activated(*c, time.Now().UTC())
		s.record("connection.activated", "connection", c.ID, actor, nil)
		return *c, s.persist()
	}
	return api.Connection{}, ErrNotFound
}

func (p *Postgres) ActivateConnection(verified api.Connection, actor string) (api.Connection, error) {
	return p.connectionWrite("connection.activated", actor, func(existing []api.Connection) (api.Connection, map[string]any, error) {
		current, err := findConnection(existing, verified.ID)
		if err != nil {
			return current, nil, err
		}
		if !sameConnectionTarget(current, verified) {
			return current, nil, ErrConnectionChanged
		}
		return activated(current, time.Now().UTC()), nil, nil
	})
}

// removableConnection is the removal rule both stores share. The active
// runtime is the only connection another part of the platform uses: pipelines
// and functions look it up by service. Every other connection only reports
// whether a service answers, and no stored record names a connection by ID.
//
// version is the ConnectionVersion of the record the person confirmed. An
// empty or older one is refused, so a confirmation never removes a record that
// person has not seen.
func removableConnection(existing []api.Connection, connectionID, version string) (api.Connection, error) {
	current, err := findConnection(existing, connectionID)
	if err != nil {
		return current, err
	}
	if active := ActiveRuntime(existing, current.Type); active != nil && active.ID == current.ID {
		return current, ErrConnectionActive
	}
	if ConnectionVersion(current) != version {
		return current, ErrConnectionChanged
	}
	return current, nil
}

// removedConnection is what the audit log keeps of a removed connection. It
// leaves out the address and the credential reference.
func removedConnection(c api.Connection) map[string]any {
	return map[string]any{"name": c.Name, "type": c.Type}
}

// RemoveConnection removes a connection while it still has the version the
// caller was shown. It refuses the active runtime (ErrConnectionActive) and a
// connection with another version (ErrConnectionChanged). The stored credential
// reference goes with the record. The gateway variable it names is untouched.
func (s *Store) RemoveConnection(connectionID, version, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := removableConnection(s.data.Connections, connectionID, version)
	if err != nil {
		return err
	}
	s.data.Connections = slices.DeleteFunc(s.data.Connections, func(c api.Connection) bool { return c.ID == current.ID })
	s.record("connection.removed", "connection", current.ID, actor, removedConnection(current))
	return s.persist()
}

// RemoveConnection holds the same lock as the other connection writes, so an
// activation or edit on any replica lands either before the rule is checked,
// or after the record is gone and finds nothing. On Kubernetes the queued
// command also removes the cluster's copy (integrations.Dispatcher).
func (p *Postgres) RemoveConnection(connectionID, version, actor string) error {
	ctx := context.Background()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	existing, err := p.lockConnections(ctx, tx)
	if err != nil {
		return err
	}
	current, err := removableConnection(existing, connectionID, version)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM platform_resources WHERE tenant_id=$1 AND kind='connection' AND id=$2`, p.tenant, current.ID); err != nil {
		return err
	}
	payload, err := json.Marshal(current)
	if err != nil {
		return err
	}
	if err = p.recordTx(ctx, tx, "connection", current.ID, payload, "connection.removed", actor, removedConnection(current)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockConnections takes the tenant's connection lock for the rest of tx and
// returns every stored connection.
func (p *Postgres) lockConnections(ctx context.Context, tx pgx.Tx) ([]api.Connection, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1::text || '/connections'))`, p.tenant); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind='connection' ORDER BY created_at DESC`, p.tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	existing := []api.Connection{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		value, decodeErr := decodeStoredValue[api.Connection](raw)
		if decodeErr != nil {
			return nil, decodeErr
		}
		existing = append(existing, value)
	}
	return existing, rows.Err()
}

// connectionWrite runs one change to the tenant's connections under a
// transaction-scoped advisory lock. decide sees every stored connection and
// returns the record to write, so name uniqueness and the activation rules
// hold across concurrent requests and gateway replicas. Connections are
// documents, so there is no index to enforce this.
//
// A write that changes the runtime (changesRuntime) also takes the runtime
// lock exclusively and refuses with ErrRunsActive while a run is queued or
// running. Run inserts hold the same lock shared (insertRun), so on every
// replica a run is either committed before this check, and seen by it, or
// inserted after this write commits, and dispatched to the new runtime.
func (p *Postgres) connectionWrite(action, actor string, decide func([]api.Connection) (api.Connection, map[string]any, error)) (api.Connection, error) {
	ctx := context.Background()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return api.Connection{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	existing, err := p.lockConnections(ctx, tx)
	if err != nil {
		return api.Connection{}, err
	}
	next, metadata, err := decide(existing)
	if err != nil {
		return api.Connection{}, err
	}
	var previous *api.Connection
	if found, findErr := findConnection(existing, next.ID); findErr == nil {
		previous = &found
	}
	if changesRuntime(previous, next) {
		if err = p.lockRuntime(ctx, tx, true); err != nil {
			return api.Connection{}, err
		}
		// Read committed: this statement starts after the lock is held, so
		// it sees every run whose insert committed before.
		var busy bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM platform_resources WHERE tenant_id=$1 AND kind='pipeline_run' AND payload->>'status' IN ('queued','running'))`, p.tenant).Scan(&busy); err != nil {
			return api.Connection{}, err
		}
		if busy {
			return api.Connection{}, ErrRunsActive
		}
	}
	if err = p.writeTx(ctx, tx, "connection", next.ID, next, action, actor, metadata); err != nil {
		return api.Connection{}, err
	}
	return next, tx.Commit(ctx)
}

// lockRuntime takes the tenant's runtime lock for the rest of tx: exclusive
// for a runtime change, shared for a run insert, so inserts do not wait for
// each other.
func (p *Postgres) lockRuntime(ctx context.Context, tx pgx.Tx, exclusive bool) error {
	statement := `SELECT pg_advisory_xact_lock_shared(hashtext($1::text || '/runtime'))`
	if exclusive {
		statement = `SELECT pg_advisory_xact_lock(hashtext($1::text || '/runtime'))`
	}
	_, err := tx.Exec(ctx, statement, p.tenant)
	return err
}

// insertRun records a new queued run under the shared runtime lock, so a
// runtime change on any replica either sees this run and refuses, or commits
// before it. See connectionWrite. A run is checked before this, so whatever
// fails here is the storage.
func (p *Postgres) insertRun(run api.PipelineRun, action, actor string, metadata map[string]any) error {
	ctx := context.Background()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return unavailable(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = p.lockRuntime(ctx, tx, false); err != nil {
		return unavailable(err)
	}
	if err = p.writeTx(ctx, tx, "pipeline_run", run.ID, run, action, actor, metadata); err != nil {
		return unavailable(err)
	}
	return unavailable(tx.Commit(ctx))
}

// RecordConnectionCheck stores the result of a check of the given record. The
// result describes the service, address and credential that were checked, so
// it is refused with ErrConnectionChanged when the stored target differs.
func (s *Store) RecordConnectionCheck(checked api.Connection, status, message, actor string) (api.Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Connections {
		c := &s.data.Connections[i]
		if c.ID != checked.ID {
			continue
		}
		if !sameConnectionTarget(*c, checked) {
			return api.Connection{}, ErrConnectionChanged
		}
		now := time.Now().UTC()
		c.Status, c.Message, c.CheckedAt = status, message, &now
		s.record("connection.checked", "connection", c.ID, actor, map[string]any{"status": status})
		return *c, s.persist()
	}
	return api.Connection{}, ErrNotFound
}

func (p *Postgres) RecordConnectionCheck(checked api.Connection, status, message, actor string) (api.Connection, error) {
	return p.connectionWrite("connection.checked", actor, func(existing []api.Connection) (api.Connection, map[string]any, error) {
		current, err := findConnection(existing, checked.ID)
		if err != nil {
			return current, nil, err
		}
		if !sameConnectionTarget(current, checked) {
			return current, nil, ErrConnectionChanged
		}
		now := time.Now().UTC()
		current.Status, current.Message, current.CheckedAt = status, message, &now
		return current, map[string]any{"status": status}, nil
	})
}
