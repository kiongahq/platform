package agentteam

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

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
		w.Role != RoleWorker || w.Status != WorkerCompleted || w.CompletionGeneration <= step.lastGeneration ||
		a.Lease == "" || a.Lease != w.LeaseToken || w.LeaseExpiresAt == nil || !a.Now.Before(*w.LeaseExpiresAt) || a.Now.Before(r.CreatedAt) ||
		len(w.Inbox) > 0 || w.SandboxID != "" {
		return reject(errTransition)
	}
	if _, pending := PendingCall(w); pending {
		return reject(errTransition)
	}
	member, ok := r.Snapshot.Member(w.Agent)
	if !ok || member.ID == "" || r.Subject == "" || a.Allowed == nil || !a.Allowed(r.ProjectID, r.Subject, member.ID) {
		return reject(errors.New(ErrOwnerAccessLost))
	}
	if TeamBudget(r.Snapshot, r.Usage, r.CreatedAt, a.Now) != "" {
		return reject(errors.New(ErrBudgetExceeded))
	}
	ref := fmt.Sprintf("%s:%d", w.ID, w.CompletionGeneration)
	candidate, err := p.submit(a.Step, w.ID, a.Attempt, ref)
	if err != nil {
		return reject(err)
	}
	record := candidate.steps[a.Step]
	record.lastGeneration = w.CompletionGeneration
	candidate = candidate.replace(record)
	pass := step.Report.Pass([]byte(w.Report))
	checked, err := candidate.check(a.Step, a.Attempt, 0, pass)
	if err != nil {
		return reject(err)
	}
	w.NotifyPending = false
	if pass {
		return checked, w, "", nil
	}
	// Block all automatic recovery around external tools until a durable
	// receipt ledger can distinguish known from uncertain effects.
	fault := Failure{Code: "check_failed"}
	for _, message := range w.Transcript {
		for _, call := range message.ToolCalls {
			if call.Name != ToolFinish || call.Status != CallDone {
				fault.Uncertain = true
			}
		}
	}
	if WorkerBudget(w, r.Snapshot) != "" {
		fault.Code = ErrBudgetExceeded
		fault.WorkerLimit = true
	}
	next, rung, err := checked.Recover(a.Step, a.Attempt, fault)
	if err != nil {
		return reject(err)
	}
	w.Report = ""
	if rung == RepairStep {
		// Include field names only. Never echo untrusted report text or raw
		// validator errors into the next prompt.
		feedback := "Report validation failed. Return a closed JSON object. Required fields: " + strings.Join(step.Report.required, ", ") + "."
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
