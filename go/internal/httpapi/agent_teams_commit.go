package httpapi

import (
	"context"
	"errors"
	"log"
	"slices"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/store"
)

var (
	errFinishBusy  = errors.New("Workers are still live. Wait for their reports before finishing.")
	errFinishInbox = errors.New("New messages arrived. Read them before finishing.")
)

// commitFinish settles either finish or end-of-turn completion. A rejected
// worker transition rolls back the provisional run result and vice versa.
func (e *teamEngine) commitFinish(run agentteam.Run, observed agentteam.Worker, lease *teamLease, callID, report string) (agentteam.Worker, error) {
	coordinator := observed.ID == run.CoordinatorID
	action := "team_run.worker_finished"
	if coordinator {
		action = "team_run.succeeded"
	}
	event := teamEvent{Type: "worker.finished", RunID: run.ID, WorkerID: observed.ID, Agent: observed.Agent, Role: observed.Role, Status: agentteam.WorkerCompleted, OutputPreview: preview(report)}
	saved, err := e.commitWorkerEvent(run, observed, lease, action, event, report, func(w *agentteam.Worker) error {
		if len(w.Inbox) > 0 {
			return errFinishInbox
		}
		if callID != "" {
			pending, ok := agentteam.PendingCall(*w)
			if !ok || pending.Name != agentteam.ToolFinish || pending.ID != callID || !agentteam.ApplyResult(w, callID, `{"status":"finished"}`, randomToken(), false) {
				return errLeaseLost
			}
		} else if agentteam.NextStep(*w) != agentteam.StepEnd {
			return errLeaseLost
		}
		agentteam.Complete(w, report)

		return nil
	})
	if err == nil && !coordinator {
		e.notifyCoordinator(run, saved)
	}
	return saved, err
}

// commitWorkerEvent holds the run lock through the worker change, event,
// audit and outbox insert. Never perform a tool or model call under lock.
func (e *teamEngine) commitWorkerEvent(run agentteam.Run, observed agentteam.Worker, lease *teamLease, action string, event teamEvent, result string, change func(*agentteam.Worker) error) (agentteam.Worker, error) {
	finishRun := action == "team_run.succeeded"
	var saved agentteam.Worker
	var tail teamEventTail
	ctx, cancel := context.WithTimeout(context.Background(), e.leaseTTL)
	defer cancel()
	err := e.s.store.WithTeamRun(ctx, run.ID, action, teamSchedulerSystem, func(tx store.DocumentUpdater) error {
		current, err := store.UpdateDoc(tx, teamRunKind, run.ID, func(r agentteam.Run, exists bool) (agentteam.Run, error) {
			// A completed tool may race with cancellation. Preserve a known
			// result under the original lease before final settlement.
			lateReceipt := event.Type == "worker.tool_result" && event.DurationMS != nil && (r.Status == agentteam.RunCancelling || r.Status == agentteam.RunFailed)
			if !exists || r.ID != run.ID || r.ProjectID != run.ProjectID || r.CoordinatorID != run.CoordinatorID || (r.Status != agentteam.RunRunning && !lateReceipt) || r.ContentSHA256 != run.ContentSHA256 || !slices.Contains(r.WorkerIDs, observed.ID) {
				return r, errLeaseLost
			}
			if r.Verification != nil && (finishRun || event.Type == "worker.turn" || action == "team_run.worker_finished") {
				return r, errLeaseLost
			}
			if !finishRun {
				return r, store.ErrSkipWrite
			}
			now := e.now()
			r.Status, r.Report, r.UpdatedAt, r.FinishedAt = agentteam.RunSucceeded, result, now, &now
			r.Error, r.ErrorMessage = "", ""
			return r, nil
		}, "", "")
		if err != nil {
			return err
		}
		ids := []string{observed.ID}
		if finishRun {
			ids = slices.Clone(current.WorkerIDs)
			slices.Sort(ids)
		}
		for _, id := range ids {
			item, err := store.UpdateDoc(tx, teamWorkerKind, id, func(w agentteam.Worker, exists bool) (agentteam.Worker, error) {
				if !exists && id != observed.ID && current.Snapshot.Team.Orchestration != agentteam.OrchestrationSwarm {
					// Older adaptive runs could reserve a worker without creating it.
					return w, store.ErrSkipWrite
				}
				if !exists || w.ID != id || w.RunID != run.ID || w.ProjectID != run.ProjectID {
					return w, errLeaseLost
				}
				if id != observed.ID {
					if w.Live() {
						return w, errFinishBusy
					}
					return w, store.ErrSkipWrite
				}
				now := e.now()
				if w.Status != agentteam.WorkerRunning || w.Role != observed.Role || w.Agent != observed.Agent || (observed.ID == run.CoordinatorID) != (w.Role == agentteam.RoleCoordinator) ||
					lease.workerID != id || lease.token == "" || w.LeaseToken != lease.token || w.LeaseOwner != e.owner || w.LeaseExpiresAt == nil || !now.Before(*w.LeaseExpiresAt) ||
					w.Turns != observed.Turns || w.CompletionGeneration != observed.CompletionGeneration {
					return w, errLeaseLost
				}
				if err := change(&w); err != nil {
					return w, err
				}
				redactSettledArguments(&w)
				if w.ActiveSince != nil {
					w.ActiveMillis += now.Sub(*w.ActiveSince).Milliseconds()
					w.ActiveSince = &now
				}
				w.UpdatedAt = now
				return w, nil
			}, "", "")
			if errors.Is(err, store.ErrNotFound) && id != observed.ID && current.Snapshot.Team.Orchestration != agentteam.OrchestrationSwarm {
				continue
			}
			if err != nil {
				return err
			}
			if id == observed.ID {
				saved = item
			}
		}
		tail, err = appendEventTail(tx, event, false)
		if err != nil {
			return err
		}
		if saved.LeaseExpiresAt == nil || !e.now().Before(*saved.LeaseExpiresAt) {
			return errLeaseLost
		}
		return nil
	})
	if err != nil {
		return observed, err
	}
	e.pageCommittedEvents(run.ID, tail)
	return saved, nil
}
func (e *teamEngine) pageCommittedEvents(runID string, tail teamEventTail) {
	if err := sealTeamPage(e.docs(), runID, tail); err != nil {
		log.Printf("team run %s: could not page committed events", runID)
	}

}
