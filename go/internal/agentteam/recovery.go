package agentteam

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

var (
	ErrRecoveryAccess = errors.New(ErrOwnerAccessLost)
	ErrRecoveryBudget = errors.New(ErrBudgetExceeded)
)

func contextFailure(w Worker) bool {
	return w.Status == WorkerFailed && (w.LastError == ErrContextExhausted || w.LastError == ErrTranscriptTooLarge || (w.LastError == ErrBudgetExceeded && TranscriptBytes(w) > MaxTranscriptBytes))
}

func externalHistory(w Worker) bool {
	for _, m := range w.Transcript {
		for _, c := range m.ToolCalls {
			if c.Name != ToolFinish || (c.Status != CallDone && c.Status != CallError) {
				return true
			}
		}
	}
	return false
}

// ReportAttempt must come from the locked run and worker, never a runner
// payload. Usage includes the finishing turn. Verify the lease again on
// commit and save accepted content by reference in that same transaction.
type ReportAttempt struct {
	Run               Run
	Worker            Worker
	Step, Lease       string
	Revision, Attempt int
	Now               time.Time
	Allowed           func(project, subject, definitionID string) bool
}

// SettleReport runs the bound report check and handles one recovery decision.
// The caller must intercept completion before any hand-back is published.
// No tool execution, persistence or access to a failed report by dependents.
func (p Plan) SettleReport(a ReportAttempt) (Plan, Worker, Rung, error) {
	r, w := a.Run, a.Worker
	reject := func(err error) (Plan, Worker, Rung, error) { return p, Worker{}, "", err }
	step := p.steps[a.Step]
	if step.Report == nil || a.Revision != p.revision || r.Status != RunRunning || r.ID == "" || r.ID != w.RunID ||
		r.ProjectID == "" || r.ProjectID != w.ProjectID || !slices.Contains(r.WorkerIDs, w.ID) ||
		w.Role != RoleWorker || (w.Status != WorkerCompleted && !contextFailure(w)) || w.CompletionGeneration <= step.lastGeneration ||
		a.Lease == "" || a.Lease != w.LeaseToken || w.LeaseExpiresAt == nil || !a.Now.Before(*w.LeaseExpiresAt) || a.Now.Before(r.CreatedAt) ||
		(len(w.Inbox) > 0 && !contextFailure(w)) || w.SandboxID != "" {
		return reject(errTransition)
	}
	if _, pending := PendingCall(w); pending {
		return reject(errTransition)
	}
	member, ok := r.Snapshot.Member(w.Agent)
	if !ok || member.ID == "" || r.Subject == "" || a.Allowed == nil || !a.Allowed(r.ProjectID, r.Subject, member.ID) {
		return reject(ErrRecoveryAccess)
	}
	if TeamBudget(r.Snapshot, r.Usage, r.CreatedAt, a.Now) != "" {
		return reject(ErrRecoveryBudget)
	}
	if step.state != "running" || step.worker != w.ID || step.attempt != a.Attempt {
		return reject(errTransition)
	}
	step.lastGeneration = w.CompletionGeneration
	checked := p.replace(step)
	fault := Failure{Code: "check_failed", Uncertain: externalHistory(w)}
	if contextFailure(w) {
		fault.Code = w.LastError
		if fault.Code == ErrBudgetExceeded {
			fault.Code = ErrTranscriptTooLarge
		}
		checked, _ = checked.Fail(a.Step, a.Attempt)
	} else {
		ref := fmt.Sprintf("%s:%d", w.ID, w.CompletionGeneration)
		candidate, err := checked.submit(a.Step, w.ID, a.Attempt, ref)
		if err != nil {
			return reject(err)
		}
		pass := step.Report.Pass([]byte(w.Report))
		checked, err = candidate.check(a.Step, a.Attempt, 0, pass)
		if err != nil {
			return reject(err)
		}
		if pass {
			w.NotifyPending = true
			return checked, w, "", nil
		}
		if TranscriptBytes(w) > MaxTranscriptBytes {
			fault.Code = ErrTranscriptTooLarge
		} else if WorkerBudget(w, r.Snapshot) != "" {
			fault.Code = ErrBudgetExceeded
			fault.WorkerLimit = true
		}
	}
	w.NotifyPending = false
	next, rung, err := checked.Recover(a.Step, a.Attempt, fault, r.Snapshot.Team.Orchestration == OrchestrationSwarm)
	if err != nil {
		return reject(err)
	}
	w.Report = ""
	if rung != RepairStep {
		// Retire the abandoned attempt without incrementing its generation
		// again. AddInbox refuses failed workers and Requeue needs consent.
		w.Status = WorkerFailed
		w.LastError = fault.Code
		w.LastErrorResumable = false
		w.NextAttemptAt = nil
	}
	if rung == RepairStep {
		feedback := step.Report.feedback()
		id := fmt.Sprintf("%s:%s:repair:%d", w.RunID, a.Step, a.Attempt)
		if slices.Contains(w.InboxSeen, id) {
			return reject(errTransition)
		}
		w.InboxSeen = slices.Clone(w.InboxSeen)
		w.Inbox = nil
		if err := AddInbox(&w, InboxMessage{ID: id, Source: "platform", Kind: "message", Body: feedback}); err != nil {
			return reject(err)
		}
	}
	return next, w, rung, nil
}

func (c ReportCheck) feedback() string {
	// Use trusted schema fields only, never raw validation errors.
	fields := []string{}
	for _, key := range slices.Sorted(maps.Keys(c.fields)) {
		label := "optional"
		if slices.Contains(c.required, key) {
			label = "required"
		}
		fields = append(fields, fmt.Sprintf("%s (%s, %s)", key, c.fields[key], label))
	}
	return "Report failed the closed JSON object schema. Check missing, extra, duplicate or mistyped fields. Return only JSON. Fields: " + strings.Join(fields, ", ") + "."
}
