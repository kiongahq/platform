package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiongahq/platform/pkg/api"
)

// LogStore persists structured log entries. Both repository backends
// implement it; the HTTP layer reaches it with a type assertion so the
// Repository interface stays focused on resources.
type LogStore interface {
	AppendLogs(entries []api.LogEntry) error
	// AppendLogsContext is AppendLogs that writes nothing once ctx has ended.
	// The file store can still wait for its lock longer than that.
	AppendLogsContext(ctx context.Context, entries []api.LogEntry) error
	QueryLogs(filter api.LogFilter) ([]api.LogEntry, error)
	QueryLogsContext(ctx context.Context, filter api.LogFilter) ([]api.LogEntry, error)
	// LastLog returns a sequence that no stored entry exceeds and that every entry
	// appended later does. It is cheap, whatever the log holds.
	LastLog(ctx context.Context) (int64, error)
	// LogOwners returns each owner that has an entry in the filter's window.
	// Projects, pipeline, run and cursors make the window. What a search looks for
	// (text, node, source, severity, time, page size) is ignored, so the answer
	// says nothing about which entries a search matches. It reads the whole window.
	LogOwners(ctx context.Context, filter api.LogFilter) ([]api.LogOwner, error)
	// PurgeLogs deletes entries older than before and returns the count.
	PurgeLogs(before time.Time) (int64, error)
}

// MaxLogQuery bounds one query page; DefaultLogQuery is its size when the
// filter asks for none, or for more than that.
const (
	MaxLogQuery     = 1000
	DefaultLogQuery = 200
)

func normalizeFilter(filter api.LogFilter) api.LogFilter {
	if filter.Limit <= 0 || filter.Limit > MaxLogQuery {
		filter.Limit = DefaultLogQuery
	}
	return filter
}

// inWindow applies the part of a filter that LogOwners uses too. logWindow is
// the same for PostgreSQL.
func inWindow(entry api.LogEntry, filter api.LogFilter) bool {
	switch {
	case filter.After > 0 && entry.Sequence <= filter.After:
	case filter.Before > 0 && entry.Sequence >= filter.Before:
	case len(filter.ProjectIDs) > 0 && !contains(filter.ProjectIDs, entry.ProjectID):
	case filter.RunID != "" && entry.RunID != filter.RunID:
	case filter.PipelineID != "" && entry.PipelineID != filter.PipelineID:
	default:
		return true
	}
	return false
}

func allowedEntry(entry api.LogEntry, allowed *api.LogAllowance) bool {
	if allowed == nil {
		return true
	}
	_, ok := allowed.Owners[entry.Owner()]
	return ok
}

func matchesFilter(entry api.LogEntry, filter api.LogFilter) bool {
	switch {
	case !inWindow(entry, filter):
	case !allowedEntry(entry, filter.Allowed):
	case filter.Node != "" && entry.Node != filter.Node:
	case len(filter.Sources) > 0 && !contains(filter.Sources, entry.Source):
	case len(filter.Severities) > 0 && !contains(filter.Severities, entry.Severity):
	case filter.Since != nil && entry.Timestamp.Before(*filter.Since):
	case filter.Until != nil && entry.Timestamp.After(*filter.Until):
	case filter.Query != "" && !strings.Contains(strings.ToLower(entry.Message), strings.ToLower(filter.Query)):
	default:
		return true
	}
	return false
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

// memoryLogs backs the file store. Logs are operational data, so they are
// kept in memory with a bound rather than rewritten into the state file.
type memoryLogs struct {
	mu       sync.RWMutex
	entries  []api.LogEntry
	sequence int64
}

const memoryLogLimit = 50000

func (s *Store) logs() *memoryLogs {
	return &s.logBuffer
}

func (s *Store) AppendLogs(entries []api.LogEntry) error {
	return s.AppendLogsContext(context.Background(), entries)
}

func (s *Store) AppendLogsContext(ctx context.Context, entries []api.LogEntry) error {
	logs := s.logs()
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, entry := range entries {
		logs.sequence++
		entry.Sequence = logs.sequence
		logs.entries = append(logs.entries, entry)
	}
	if over := len(logs.entries) - memoryLogLimit; over > 0 {
		logs.entries = append([]api.LogEntry(nil), logs.entries[over:]...)
	}
	return nil
}

func (s *Store) LastLog(ctx context.Context) (int64, error) {
	logs := s.logs()
	logs.mu.RLock()
	defer logs.mu.RUnlock()
	return logs.sequence, ctx.Err()
}

func (s *Store) LogOwners(ctx context.Context, filter api.LogFilter) ([]api.LogOwner, error) {
	logs := s.logs()
	logs.mu.RLock()
	defer logs.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var owners []api.LogOwner
	seen := map[api.LogOwner]bool{}
	for _, entry := range logs.entries {
		if owner := entry.Owner(); inWindow(entry, filter) && !seen[owner] {
			seen[owner] = true
			owners = append(owners, owner)
		}
	}
	return owners, nil
}

func (s *Store) QueryLogs(filter api.LogFilter) ([]api.LogEntry, error) {
	return s.QueryLogsContext(context.Background(), filter)
}

func (s *Store) QueryLogsContext(ctx context.Context, filter api.LogFilter) ([]api.LogEntry, error) {
	filter = normalizeFilter(filter)
	logs := s.logs()
	logs.mu.RLock()
	defer logs.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []api.LogEntry{}
	if filter.Descending {
		for i := len(logs.entries) - 1; i >= 0 && len(out) < filter.Limit; i-- {
			if matchesFilter(logs.entries[i], filter) {
				out = append(out, logs.entries[i])
			}
		}
		return out, nil
	}
	for _, entry := range logs.entries {
		if len(out) >= filter.Limit {
			break
		}
		if matchesFilter(entry, filter) {
			out = append(out, entry)
		}
	}
	return out, nil
}

func (s *Store) PurgeLogs(before time.Time) (int64, error) {
	logs := s.logs()
	logs.mu.Lock()
	defer logs.mu.Unlock()
	kept := logs.entries[:0]
	var purged int64
	for _, entry := range logs.entries {
		if entry.Timestamp.Before(before) {
			purged++
			continue
		}
		kept = append(kept, entry)
	}
	logs.entries = kept
	return purged, nil
}

func (p *Postgres) AppendLogs(entries []api.LogEntry) error {
	return p.AppendLogsContext(context.Background(), entries)
}

// lockLogAppends makes the appends of one tenant take turns. PostgreSQL hands out
// a sequence number before the transaction that uses it commits. Without the
// lock a reader could see 102, move its cursor there, and never return the 101
// that commits later. With it, numbers become visible in order.
//
// The other advisory locks use 32-bit hashes, or a pair of them. The 64-bit hash
// keeps this one from meeting them by chance.
//
// A gateway from before this lock does not take it. While one still runs during
// a rolling upgrade, a line it writes can be missed by an open reader, as before.
// Nothing blocks or fails, and the line shows when the page is loaded again.
const lockLogAppends = `SELECT pg_advisory_xact_lock(hashtextextended($1::text || '/logs', 0))`

func (p *Postgres) AppendLogsContext(ctx context.Context, entries []api.LogEntry) error {
	if len(entries) == 0 {
		return nil
	}
	var values []string
	var args []any
	for i, entry := range entries {
		contextJSON, _ := json.Marshal(entry.Context)
		if entry.Context == nil {
			contextJSON = []byte("{}")
		}
		base := i * 13
		values = append(values, fmt.Sprintf("($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d)", base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8, base+9, base+10, base+11, base+12, base+13))
		args = append(args, p.tenant, entry.Timestamp, entry.ProjectID, entry.PipelineID, entry.RunID, entry.Node, entry.Attempt, entry.WorkloadKind, entry.WorkloadID, entry.Source, entry.Severity, entry.Message, contextJSON)
	}
	// A batch is one transaction that the server runs without waiting for this
	// process in between, so a gateway that stalls does not keep the lock.
	batch := &pgx.Batch{}
	batch.Queue(lockLogAppends, p.tenant)
	batch.Queue(`INSERT INTO log_entries (tenant_id,ts,project_id,pipeline_id,run_id,node,attempt,workload_kind,workload_id,source,severity,message,context) VALUES `+strings.Join(values, ","), args...)
	return p.pool.SendBatch(ctx, batch).Close()
}

// logConditions collects the WHERE clause of a log query and its arguments.
type logConditions struct {
	where []string
	args  []any
}

// add appends a condition that uses value once, as %d.
func (c *logConditions) add(clause string, value any) {
	c.args = append(c.args, value)
	c.where = append(c.where, fmt.Sprintf(clause, len(c.args)))
}

func (c *logConditions) sql() string { return strings.Join(c.where, " AND ") }

// logWindow is inWindow for PostgreSQL.
func (p *Postgres) logWindow(filter api.LogFilter) *logConditions {
	c := &logConditions{}
	c.add("tenant_id = $%d", p.tenant)
	if filter.After > 0 {
		c.add("sequence > $%d", filter.After)
	}
	if filter.Before > 0 {
		c.add("sequence < $%d", filter.Before)
	}
	if len(filter.ProjectIDs) > 0 {
		c.add("project_id = ANY($%d)", filter.ProjectIDs)
	}
	if filter.RunID != "" {
		c.add("run_id = $%d", filter.RunID)
	}
	if filter.PipelineID != "" {
		c.add("pipeline_id = $%d", filter.PipelineID)
	}
	return c
}

// onlyFor is allowedEntry for PostgreSQL. It replaces the conditions from index
// from on, what a search looks for, by one that tries them on an allowed entry
// only. Otherwise the time a query takes could tell whether a search matches
// entries the caller may not read.
//
// PostgreSQL chooses the order of conditions joined by AND, and may compare the
// text of every entry before it looks at the owner. It cannot do that here. CASE
// evaluates THEN only for a row on which WHEN is true, and the planner computes
// ahead only what is constant, which nothing about a row is. The whole CASE is
// one condition: no part of it can become a join or use an index on its own.
//
// The owners travel as columns, so that no separator inside an ID can make two of
// them look alike.
func (c *logConditions) onlyFor(allowed *api.LogAllowance, from int) {
	if allowed == nil {
		return
	}
	projects, pipelines, runs := []string{}, []string{}, []string{}
	for owner := range allowed.Owners {
		projects, pipelines, runs = append(projects, owner.ProjectID), append(pipelines, owner.PipelineID), append(runs, owner.RunID)
	}
	search := "true"
	if from < len(c.where) {
		search = strings.Join(c.where[from:], " AND ")
	}
	n := len(c.args)
	c.args = append(c.args, projects, pipelines, runs)
	c.where = append(c.where[:from], fmt.Sprintf("CASE WHEN (project_id, pipeline_id, "+logOwnerRun+") IN (SELECT * FROM unnest($%d::text[], $%d::text[], $%d::text[])) THEN ", n+1, n+2, n+3)+search+" ELSE false END")
}

// logOwnerRun is api.LogOwner.RunID in SQL.
const logOwnerRun = `CASE WHEN pipeline_id = '' THEN run_id ELSE '' END`

// LastLog reads the end of the primary key. Numbers are given out in ascending
// order, so an entry appended after this read has a higher one.
func (p *Postgres) LastLog(ctx context.Context) (last int64, err error) {
	err = p.pool.QueryRow(ctx, `SELECT COALESCE(max(sequence), 0) FROM log_entries WHERE tenant_id = $1`, p.tenant).Scan(&last)
	return last, unavailable(err)
}

func (p *Postgres) LogOwners(ctx context.Context, filter api.LogFilter) ([]api.LogOwner, error) {
	window := p.logWindow(filter)
	rows, err := p.pool.Query(ctx, `SELECT DISTINCT project_id, pipeline_id, `+logOwnerRun+` FROM log_entries WHERE `+window.sql(), window.args...)
	if err != nil {
		return nil, unavailable(err)
	}
	defer rows.Close()
	var owners []api.LogOwner
	for rows.Next() {
		var owner api.LogOwner
		if err := rows.Scan(&owner.ProjectID, &owner.PipelineID, &owner.RunID); err != nil {
			return nil, unavailable(err)
		}
		owners = append(owners, owner)
	}
	return owners, unavailable(rows.Err())
}

func (p *Postgres) QueryLogs(filter api.LogFilter) ([]api.LogEntry, error) {
	return p.QueryLogsContext(context.Background(), filter)
}

func (p *Postgres) QueryLogsContext(ctx context.Context, filter api.LogFilter) ([]api.LogEntry, error) {
	filter = normalizeFilter(filter)
	query := p.logWindow(filter)
	window, add := len(query.where), query.add
	if filter.Node != "" {
		add("node = $%d", filter.Node)
	}
	if len(filter.Sources) > 0 {
		add("source = ANY($%d)", filter.Sources)
	}
	if len(filter.Severities) > 0 {
		add("severity = ANY($%d)", filter.Severities)
	}
	if filter.Since != nil {
		add("ts >= $%d", *filter.Since)
	}
	if filter.Until != nil {
		add("ts <= $%d", *filter.Until)
	}
	if filter.Query != "" {
		add("message ILIKE $%d", "%"+strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(filter.Query)+"%")
	}
	query.onlyFor(filter.Allowed, window)
	order := "ASC"
	if filter.Descending {
		order = "DESC"
	}
	args := append(query.args, filter.Limit)
	rows, err := p.pool.Query(ctx, `SELECT sequence,ts,project_id,pipeline_id,run_id,node,attempt,workload_kind,workload_id,source,severity,message,context FROM log_entries WHERE `+query.sql()+` ORDER BY sequence `+order+fmt.Sprintf(" LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, unavailable(err)
	}
	defer rows.Close()
	out := []api.LogEntry{}
	for rows.Next() {
		var entry api.LogEntry
		var contextJSON []byte
		if err := rows.Scan(&entry.Sequence, &entry.Timestamp, &entry.ProjectID, &entry.PipelineID, &entry.RunID, &entry.Node, &entry.Attempt, &entry.WorkloadKind, &entry.WorkloadID, &entry.Source, &entry.Severity, &entry.Message, &contextJSON); err != nil {
			return nil, unavailable(err)
		}
		_ = json.Unmarshal(contextJSON, &entry.Context)
		out = append(out, entry)
	}
	return out, unavailable(rows.Err())
}

func (p *Postgres) PurgeLogs(before time.Time) (int64, error) {
	tag, err := p.pool.Exec(context.Background(), `DELETE FROM log_entries WHERE tenant_id=$1 AND ts < $2`, p.tenant, before)
	return tag.RowsAffected(), err
}

// SortLogs orders entries by sequence (used when merging pages).
func SortLogs(entries []api.LogEntry) {
	sort.Slice(entries, func(i, j int) bool { return entries[i].Sequence < entries[j].Sequence })
}
