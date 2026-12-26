package httpapi

import (
	"context"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/store"
)

var errTeamRecord = errors.New("inconsistent team record")

// The run lock serializes transitions. Read the required workers under
// their own locks first, then save only changed rows. No repository
// re-entry, runner calls or sandbox I/O inside change.
type teamChange struct {
	tx      store.DocumentUpdater
	run     agentteam.Run
	workers map[string]*agentteam.Worker
	changed map[string]bool
	saveRun bool
	events  []teamEvent
	index   func(*teamIndex) error
}

func lockedDoc[T any](tx store.DocumentUpdater, kind, id string) (T, error) {
	return store.UpdateDoc(tx, kind, id, func(v T, _ bool) (T, error) { return v, store.ErrSkipWrite }, "", "")
}
func replaceLocked[T any](tx store.DocumentUpdater, kind, id string, v T) error {
	_, err := store.UpdateDoc(tx, kind, id, func(_ T, exists bool) (T, error) {
		if !exists {
			return v, store.ErrNotFound
		}
		return v, nil
	}, "", "")
	return err
}
func (s *Server) changeTeam(ctx context.Context, id, action, actor string, ids []string, change func(*teamChange) error) error {
	var tail teamEventTail
	err := s.store.WithTeamRun(ctx, id, action, actor, func(tx store.DocumentUpdater) error {
		r, err := lockedDoc[agentteam.Run](tx, teamRunKind, id)
		if err != nil {
			return err
		}
		if r.ID != id {
			return store.ErrConflict
		}
		c := teamChange{tx: tx, run: r, workers: map[string]*agentteam.Worker{}, changed: map[string]bool{}}
		all := ids == nil
		if all {
			ids = r.WorkerIDs
		}
		sorted := slices.Clone(ids)
		slices.Sort(sorted)
		for _, wid := range slices.Compact(sorted) {
			if !slices.Contains(r.WorkerIDs, wid) {
				return store.ErrConflict
			}
			w, err := lockedDoc[agentteam.Worker](tx, teamWorkerKind, wid)
			if all && errors.Is(err, store.ErrNotFound) && wid != r.CoordinatorID && r.Snapshot.Team.Orchestration != agentteam.OrchestrationSwarm {
				continue
			}
			if err != nil {
				return err
			}
			if w.ID != wid || w.RunID != id || w.ProjectID != r.ProjectID {
				return errTeamRecord
			}
			c.workers[wid] = &w
		}
		if err := change(&c); err != nil {
			return err
		}
		if c.saveRun {
			if err := replaceLocked(tx, teamRunKind, id, c.run); err != nil {
				return err
			}
		}
		for wid := range c.changed {
			if err := replaceLocked(tx, teamWorkerKind, wid, *c.workers[wid]); err != nil {
				return err
			}
		}
		for _, event := range c.events {
			if event.RunID != id {
				return store.ErrConflict
			}
			tail, err = appendEventTail(tx, event, event.Type == "run.finished")
			if err != nil {
				return err
			}
		}
		if c.index != nil {
			_, err = store.UpdateDoc(tx, teamIndexKind, teamIndexID, func(idx teamIndex, _ bool) (teamIndex, error) {
				if idx.Runs == nil {
					idx.Runs = map[string]bool{}
				}
				err := c.index(&idx)
				return idx, err
			}, "", "")
		}
		return err
	})
	if err == nil && tail.RunID != "" {
		_ = sealTeamPage(s.store, id, tail)
	}
	return err
}

func (c *teamChange) leased(lease *teamLease, owner string, now time.Time) (*agentteam.Worker, error) {
	w := c.workers[lease.workerID]
	if w == nil || lease.token == "" || w.LeaseToken != lease.token || w.LeaseOwner != owner || w.LeaseExpiresAt == nil || !now.Before(*w.LeaseExpiresAt) || w.Status != agentteam.WorkerRunning {
		return nil, errLeaseLost
	}
	return w, nil
}
func (c *teamChange) save(w *agentteam.Worker, now time.Time) {
	if w.ActiveSince != nil {
		until := now
		if w.LeaseExpiresAt != nil && until.After(*w.LeaseExpiresAt) {
			until = *w.LeaseExpiresAt
		}
		if until.After(*w.ActiveSince) {
			w.ActiveMillis += until.Sub(*w.ActiveSince).Milliseconds()
		}
		w.ActiveSince = &now
	}
	w.UpdatedAt = now
	c.changed[w.ID] = true
}
func (e *teamEngine) transition(id, action string, ids []string, fn func(*teamChange) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), e.leaseTTL)
	defer cancel()
	return e.s.changeTeam(ctx, id, action, teamSchedulerSystem, ids, fn)
}

func (c *teamChange) stoppedWorker(w *agentteam.Worker, now time.Time) {
	c.save(w, now)
	w.Status, w.NotifyPending = agentteam.WorkerCancelled, false
	w.LeaseOwner, w.LeaseToken, w.LeaseExpiresAt, w.ActiveSince = "", "", nil, nil
	c.events = append(c.events, teamEvent{Type: "worker.finished", RunID: c.run.ID, WorkerID: w.ID, Agent: w.Agent, Role: w.Role, Status: w.Status})
}

func (e *teamEngine) cancelLeased(run agentteam.Run, lease *teamLease, worker agentteam.Worker) {
	_ = e.transition(run.ID, "team_run.worker_cancelled", []string{worker.ID}, func(c *teamChange) error {
		if c.run.Status == agentteam.RunRunning || c.run.SettledAt != nil {
			return errLeaseLost
		}
		now := e.now()
		w, err := c.leased(lease, e.owner, now)
		if err != nil {
			return err
		}
		c.stoppedWorker(w, now)
		return nil
	})
}

// Worker failure, any coordinator failure and the corresponding event
// commit together. An owed notification is itself a durable retry marker.
func (e *teamEngine) recordFailure(run agentteam.Run, worker agentteam.Worker, lease *teamLease, code, message string, retryAfter int, change func(*agentteam.Worker)) agentteam.Worker {
	var saved agentteam.Worker
	err := e.transition(run.ID, "team_run.worker_failure", []string{worker.ID}, func(c *teamChange) error {
		now := e.now()
		w, err := c.leased(lease, e.owner, now)
		if err != nil || c.run.Status != agentteam.RunRunning || w.Turns != worker.Turns {
			return errLeaseLost
		}
		change(w)
		c.save(w, now)
		saved = *w
		event := teamEvent{Type: "worker.finished", RunID: run.ID, WorkerID: w.ID, Agent: w.Agent, Role: w.Role, Status: w.Status, Error: eventError(code, message)}
		if w.Status == agentteam.WorkerFailed {
			if w.ID == c.run.CoordinatorID {
				c.run.Status, c.run.Error, c.run.ErrorMessage = agentteam.RunFailed, code, previewText(message, 500)
				c.run.FinishedAt, c.run.UpdatedAt = &now, now
				c.saveRun = true
			}
		} else {
			event.Type, event.Attempt, event.NextAttemptAt = "worker.retrying", w.RetryAttempts, w.NextAttemptAt
			if retryAfter > 0 {
				event.RetryAfterSeconds = &retryAfter
			}
		}
		c.events = []teamEvent{event}
		return nil
	})
	if err != nil {
		return worker
	}
	if saved.NotifyPending {
		e.notifyCoordinator(run, saved)
	}
	return saved
}

func (e *teamEngine) failWorker(run agentteam.Run, lease *teamLease, worker agentteam.Worker, code, message string, resumable bool) agentteam.Worker {
	return e.recordFailure(run, worker, lease, code, message, 0, func(w *agentteam.Worker) { agentteam.Fail(w, code, previewText(message, 500), resumable) })
}

func (e *teamEngine) waitOrFail(run agentteam.Run, worker agentteam.Worker, lease *teamLease, code, message string, retryAfter int) (agentteam.Worker, bool) {
	jitter := e.jitter()
	return e.recordFailure(run, worker, lease, code, message, retryAfter, func(w *agentteam.Worker) {
		if code == "rate_limited" {
			agentteam.ApplyRateLimit(w, retryAfter, jitter, e.now())
		} else {
			agentteam.ApplyProviderFailure(w, previewText(message, 500), jitter, e.now())
		}
	}), false
}

// Settle from locked state, never the scanner's partial worker list. Leave
// live leases alone until their final usage and receipts have landed.
func (e *teamEngine) settleRun(ctx context.Context, run agentteam.Run, _ []agentteam.Worker) {
	if run.SettledAt != nil {
		e.cleanupRun(ctx, run)
		return
	}
	action := "team_run.settled"
	if run.Status == agentteam.RunCancelling {
		action = "team_run.cancelled"
	}
	err := e.transition(run.ID, action, nil, func(c *teamChange) error {
		r := &c.run
		if r.Status == agentteam.RunRunning || r.Status != run.Status || r.ResumeCount != run.ResumeCount || r.SettledAt != nil {
			return store.ErrConflict
		}
		now := e.now()
		preserve := r.Status == agentteam.RunFailed && r.Snapshot.Team.Orchestration == agentteam.OrchestrationSwarm
		for _, w := range c.workers {
			if !w.Terminal() && w.LeaseOwner != "" && w.LeaseExpiresAt != nil && w.LeaseExpiresAt.After(now) {
				return store.ErrConflict
			}
		}
		var total agentteam.Usage
		var approvals []string
		sandboxes := false
		for _, id := range r.WorkerIDs {
			w := c.workers[id]
			if w == nil {
				continue
			}
			if !w.Terminal() {
				c.stoppedWorker(w, now)
			}
			if w.NotifyPending && !preserve {
				w.NotifyPending = false
				c.changed[id] = true
			}
			total = total.Add(w.Usage)
			sandboxes = sandboxes || w.SandboxID != ""
			for _, m := range w.Transcript {
				for _, call := range m.ToolCalls {
					if call.Status == agentteam.CallWaitingApproval && call.ApprovalID != "" {
						if hashedID("apr-", r.ID, w.ID, call.ID) != call.ApprovalID {
							return errTeamRecord
						}
						approvals = append(approvals, call.ApprovalID)
					}
				}
			}
		}
		slices.Sort(approvals)
		for _, id := range slices.Compact(approvals) {
			_, err := store.UpdateDoc(c.tx, agentApprovalKind, id, func(a agentApproval, exists bool) (agentApproval, error) {
				if !exists || a.Source != "team_run" || a.RunID != r.ID || a.ProjectID != r.ProjectID || a.ID != id {
					return a, errTeamRecord
				}
				if a.Status != "pending" {
					return a, store.ErrSkipWrite
				}
				a.Status = "expired"
				return a, nil
			}, "agent_approval.expired", "")
			if err != nil {
				return err
			}
		}
		if r.Status == agentteam.RunCancelling {
			r.Status = agentteam.RunCancelled
			r.FinishedAt = &now
		}
		closeVerification(r)
		r.SettledAt, r.UpdatedAt, r.Usage = &now, now, total
		c.saveRun = true
		c.events = append(c.events, teamEvent{Type: "run.finished", RunID: r.ID, Status: r.Status, Usage: &total, Error: runEventError(*r)})
		c.index = func(idx *teamIndex) error {
			if sandboxes {
				idx.Runs[r.ID] = true
			} else {
				delete(idx.Runs, r.ID)
			}
			return nil
		}
		run = *r
		return nil
	})
	if err == nil {
		e.cleanupRun(ctx, run)
	} else if errors.Is(err, errTeamRecord) {
		log.Printf("team run %s: inconsistent worker or approval, settlement deferred", run.ID)
	} else if !errors.Is(err, store.ErrConflict) {
		log.Printf("team run %s: settlement deferred (%T)", run.ID, err)
	}
}

// The index holds a restartable cleanup intent. Resume checks it under
// the same run lock. Retrying a completed DELETE treats not_found as success.
func (e *teamEngine) cleanupRun(ctx context.Context, run agentteam.Run) {
	if ctx.Err() != nil || run.SettledAt == nil || e.now().Sub(*run.SettledAt) < e.retain {
		return
	}
	matches := func(r agentteam.Run) bool {
		return r.Terminal() && r.ResumeCount == run.ResumeCount && r.SettledAt != nil && r.SettledAt.Equal(*run.SettledAt)
	}
	targets := map[string]string{}
	err := e.transition(run.ID, "team_run.cleanup_started", nil, func(c *teamChange) error {
		if !matches(c.run) {
			return store.ErrConflict
		}
		for id, w := range c.workers {
			if w.SandboxID != "" {
				targets[id] = w.SandboxID
			}
		}
		c.index = func(idx *teamIndex) error {
			if !idx.Runs[run.ID] {
				return store.ErrConflict
			}
			if len(targets) == 0 {
				delete(idx.Runs, run.ID)
				delete(idx.Cleaning, run.ID)
				return nil
			}
			if idx.Cleaning[run.ID] {
				return store.ErrSkipWrite
			}
			if idx.Cleaning == nil {
				idx.Cleaning = map[string]bool{}
			}
			idx.Cleaning[run.ID] = true
			return nil
		}
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		log.Printf("team run %s: cleanup claim deferred (%T)", run.ID, err)
	}
	if err != nil || len(targets) == 0 {
		return
	}
	cleanup, cancel := context.WithTimeout(ctx, teamScanEvery)
	defer cancel()
	removed := map[string]string{}
	for id, sandbox := range targets {
		if cleanup.Err() != nil {
			break
		}
		if err := e.s.teamSandbox().Delete(cleanup, sandbox); err != nil {
			var failure *sandboxError
			if !errors.As(err, &failure) || failure.Code != "not_found" {
				log.Printf("team run %s: sandbox cleanup deferred (%T)", run.ID, err)
				continue
			}
		}
		removed[id] = sandbox
	}
	// Keep an unresolved intent indexed. Dropping it could let a resumed
	// worker use a sandbox whose deletion acknowledgement was lost.
	if len(removed) == 0 {
		return
	}
	err = e.transition(run.ID, "team_run.cleanup_recorded", nil, func(c *teamChange) error {
		if !matches(c.run) {
			return store.ErrConflict
		}
		pending := false
		for id, w := range c.workers {
			if w.SandboxID == "" {
				continue
			}
			if removed[id] != w.SandboxID {
				pending = true
				continue
			}
			w.SandboxID = ""
			w.UpdatedAt = e.now()
			c.changed[id] = true
		}
		c.index = func(idx *teamIndex) error {
			if !idx.Cleaning[run.ID] {
				return store.ErrConflict
			}
			if pending {
				return store.ErrSkipWrite
			}
			delete(idx.Cleaning, run.ID)
			delete(idx.Runs, run.ID)
			return nil
		}
		return nil
	})
	if err != nil {
		log.Printf("team run %s: cleanup receipt deferred (%T)", run.ID, err)
	}
}
