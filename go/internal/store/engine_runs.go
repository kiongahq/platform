package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/kiongahq/platform/pkg/api"
)

// EngineClose ends a run whose execution engine finished while Kionga still
// shows it unfinished.
type EngineClose struct {
	// EngineRunID and SeenAt (the run's UpdatedAt) identify what the caller
	// decided on. A run that changed since is left alone.
	EngineRunID string
	SeenAt      time.Time
	// Status is failed or cancelled. The engine alone never proves success:
	// only step reports do.
	Status string
	// EngineState is the engine's own word for the outcome, for the audit.
	EngineState string
	// Reason is why the run ended, in the gateway's own words. It is kept on
	// the run and added to the run log.
	Reason string
}

func (c EngineClose) validate() error {
	if c.Status != "failed" && c.Status != "cancelled" {
		return fmt.Errorf("an engine cannot close a run as %q", c.Status)
	}
	if c.EngineRunID == "" || c.Reason == "" {
		return errors.New("engine run id and reason are required")
	}
	return nil
}

const engineClosedAction = "pipeline.engine_closed"

func (c EngineClose) metadata() map[string]any {
	return map[string]any{"status": c.Status, "engine_state": c.EngineState, "engine_run_id": c.EngineRunID}
}

func unfinishedRun(run api.PipelineRun) bool {
	return run.Status == "queued" || run.Status == "running"
}

// markEnded records when a run first reached a final state.
func markEnded(run *api.PipelineRun, at time.Time) {
	if run.EndedAt == nil {
		run.EndedAt = &at
	}
}

// closeEngineRun applies end to run and reports whether it did. The caller
// holds the run's lock. Steps with a result keep it. A step that had started
// becomes failed and one that never reported becomes skipped with no progress,
// so neither reads as success; when the run was cancelled both are skipped. Those
// steps are marked unreported, and a real report that arrives later replaces them.
func closeEngineRun(run *api.PipelineRun, end EngineClose, now time.Time) bool {
	if !unfinishedRun(*run) || run.EngineRunID != end.EngineRunID || !run.UpdatedAt.Equal(end.SeenAt) {
		return false
	}
	for i := range run.Steps {
		step := &run.Steps[i]
		started := step.Status == "running"
		switch step.Status {
		case "succeeded", "failed", "skipped":
			continue
		}
		step.Status, step.Progress, step.Unreported = "skipped", 0, true
		step.Message = "No result for this step reached Kionga before the run ended."
		if started {
			ended := now
			step.EndedAt = &ended
			step.Message = "The run ended before this step reported a result."
			if end.Status == "failed" {
				step.Status = "failed"
			}
		}
	}
	level := "error"
	if end.Status == "cancelled" {
		level = "warning"
	}
	run.Logs = appendBoundedLog(run.Logs, api.RunLog{Timestamp: now, Level: level, Message: end.Reason})
	run.Status, run.UpdatedAt, run.EndReason = end.Status, now, end.Reason
	markEnded(run, now)
	return true
}

// UnfinishedEngineRuns returns the queued and running runs that were handed to
// the pipeline engine, ordered by id.
func (s *Store) UnfinishedEngineRuns(ctx context.Context) ([]api.PipelineRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []api.PipelineRun{}
	for _, run := range s.data.Runs {
		if unfinishedRun(run) && run.EngineRunID != "" && run.ExecutionMode == "prefect" {
			out = append(out, clonePipelineRun(run))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// CloseEngineRun closes a run under the store lock. It returns false, and
// changes nothing, when the run finished or changed since the caller read it.
func (s *Store) CloseEngineRun(ctx context.Context, runID string, end EngineClose, actor string) (api.PipelineRun, bool, error) {
	if err := end.validate(); err != nil {
		return api.PipelineRun{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return api.PipelineRun{}, false, err
	}
	for i := range s.data.Runs {
		if s.data.Runs[i].ID != runID {
			continue
		}
		if !closeEngineRun(&s.data.Runs[i], end, time.Now().UTC()) {
			return clonePipelineRun(s.data.Runs[i]), false, nil
		}
		s.record(engineClosedAction, "pipeline_run", runID, actor, end.metadata())
		err := s.persist()
		return clonePipelineRun(s.data.Runs[i]), true, err
	}
	return api.PipelineRun{}, false, ErrNotFound
}

func (p *Postgres) UnfinishedEngineRuns(ctx context.Context) ([]api.PipelineRun, error) {
	rows, err := p.pool.Query(ctx, `SELECT payload FROM platform_resources
		WHERE tenant_id=$1 AND kind='pipeline_run' AND payload->>'status' IN ('queued','running')
		AND payload->>'execution_mode'='prefect' AND COALESCE(payload->>'engine_run_id','')<>'' ORDER BY id COLLATE "C"`, p.tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.PipelineRun{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		run, err := decodeStoredValue[api.PipelineRun](raw)
		if err != nil {
			continue // one unreadable row must not hide the others
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// CloseEngineRun closes a run under its row lock, with the audit event and
// outbox records in the same transaction. See the file store for the contract.
func (p *Postgres) CloseEngineRun(ctx context.Context, runID string, end EngineClose, actor string) (api.PipelineRun, bool, error) {
	if err := end.validate(); err != nil {
		return api.PipelineRun{}, false, err
	}
	run, err := mutateContext(ctx, p, "pipeline_run", runID, func(run *api.PipelineRun) error {
		if !closeEngineRun(run, end, time.Now().UTC()) {
			return ErrSkipWrite
		}
		return nil
	}, engineClosedAction, actor, end.metadata())
	if errors.Is(err, ErrSkipWrite) {
		return run, false, nil
	}
	return run, err == nil, err
}
