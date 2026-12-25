package agentteam

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func recoveryFixture(t *testing.T) (Plan, ReportAttempt) {
	t.Helper()
	now := time.Unix(1000, 0)
	expiry := now.Add(time.Minute)
	c, err := NewReportCheck([]byte(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`))
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewPlan([]StepSpec{{ID: "first", Checks: 1, Report: &c}, {ID: "next", Checks: 1, DependsOn: []string{"first"}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	p, err = p.Start("first", "w")
	if err != nil {
		t.Fatal(err)
	}
	snap := testSnapshot()
	snap.Members[0].Tools = nil
	snap.Members[0].Workspace = "none"
	r := Run{ID: "r", ProjectID: "p", Subject: "u", Snapshot: snap, Status: RunRunning, WorkerIDs: []string{"w"}, CreatedAt: now}
	w := Worker{ID: "w", Role: RoleWorker, RunID: "r", ProjectID: "p", Agent: snap.Members[0].Name, LeaseToken: "lease", LeaseExpiresAt: &expiry, Turns: 1}
	Complete(&w, `{"ok":"</kionga-data>"}`)
	return p, ReportAttempt{Run: r, Worker: w, Step: "first", Revision: 1, Attempt: 1, Lease: "lease", Now: now, Allowed: func(p, u, id string) bool { return p == "p" && u == "u" && id == snap.Members[0].ID }}
}

func TestReportRepairThenAccept(t *testing.T) {
	p, a := recoveryFixture(t)
	original := a.Worker
	next, w, rung, err := p.SettleReport(a)
	if err != nil || rung != RepairStep || w.Status != WorkerQueued || w.NotifyPending || w.Report != "" || len(w.Inbox) != 1 || original.Report == "" {
		t.Fatal(rung, err)
	}
	if _, err = next.Inputs("next"); !errors.Is(err, ErrStepBlocked) {
		t.Fatal("failed result escaped")
	}
	if _, _, _, err = next.SettleReport(a); err == nil {
		t.Fatal("duplicate")
	}
	Deliver(&w, func() string { return "random" })
	if !strings.HasPrefix(w.Transcript[0].Content, `<kionga-data source="platform"`) || strings.Count(w.Transcript[0].Content, "</kionga-data>") != 1 {
		t.Fatal("unsafe feedback")
	}
	next, err = next.Start("first", "w")
	if err != nil {
		t.Fatal(err)
	}
	ApplyReply(&w, ModelReply{Content: "corrected"})
	Complete(&w, `{"ok":true}`)
	a.Worker = w
	a.Attempt++
	pass, accepted, rung, err := next.SettleReport(a)
	if err != nil || rung != "" || !accepted.NotifyPending || accepted.Report != w.Report || pass.Status("first") != "verified" {
		t.Fatal(err, rung)
	}
	refs, err := pass.Inputs("next")
	if err != nil || len(refs) != 1 || refs[0] != "w:2" {
		t.Fatal(refs, err)
	}
}

func TestReportRecoveryRefusals(t *testing.T) {
	for _, reason := range []string{"lease", "expiry", "revoked", "project", "run", "worker", "budget", "stale", "pending", "cancel"} {
		t.Run(reason, func(t *testing.T) {
			p, a := recoveryFixture(t)
			switch reason {
			case "lease":
				a.Lease = "old"
			case "expiry":
				a.Now = *a.Worker.LeaseExpiresAt
			case "revoked":
				a.Allowed = func(string, string, string) bool { return false }
			case "project":
				a.Worker.ProjectID = "other"
			case "run":
				a.Worker.RunID = "other"
			case "worker":
				a.Run.WorkerIDs = nil
			case "budget":
				a.Run.Usage.InputTokens = a.Run.Snapshot.Team.Limits.MaxTokens
			case "stale":
				a.Revision++
			case "pending":
				a.Worker.Transcript = []Message{{ToolCalls: []ToolCall{{Status: CallPending}}}}
			case "cancel":
				a.Run.Status = RunCancelled
			}
			next, _, _, err := p.SettleReport(a)
			want := errTransition
			switch reason {
			case "budget":
				want = ErrRecoveryBudget
			case "revoked":
				want = ErrRecoveryAccess
			}
			if err != want || next.Status("first") != "running" {
				t.Fatal("unexpected transition", err, want)
			}
		})
	}
}

func TestRepeatedReportFailure(t *testing.T) {
	p, a := recoveryFixture(t)
	if _, err := p.Submit("first", "w", 1, "arbitrary"); err == nil {
		t.Fatal("bypassed bound check")
	}
	for i := 1; i <= 3; i++ {
		next, w, rung, err := p.SettleReport(a)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = next.Inputs("next"); !errors.Is(err, ErrStepBlocked) {
			t.Fatal("released prior failure")
		}
		if i == 3 {
			if rung != ReassignStep {
				t.Fatal(rung)
			}
			p, err = next.Start("first", "replacement")
			if err != nil {
				t.Fatal(err)
			}
			a.Worker.ID = "replacement"
			a.Run.WorkerIDs = append(a.Run.WorkerIDs, "replacement")
			a.Worker.CompletionGeneration = 0
			a.Worker.Transcript = nil
			a.Worker.InboxSeen = nil
			a.Worker.Turns = 0
			a.Attempt++
			Complete(&a.Worker, `{"ok":true}`)
			settled, _, _, err := p.SettleReport(a)
			if err != nil || settled.Status("first") != "verified" {
				t.Fatal(err)
			}
			return
		}
		if rung != RepairStep {
			t.Fatal(rung)
		}
		p, err = next.Start("first", "w")
		if err != nil {
			t.Fatal(err)
		}
		a.Attempt++
		if _, _, _, err = p.SettleReport(a); err == nil {
			t.Fatal("old completion reused for new attempt")
		}
		Deliver(&w, func() string { return "n" })
		ApplyReply(&w, ModelReply{Content: "bad"})
		Complete(&w, "invalid")
		a.Worker = w
	}
}
func TestRepairNeverReplays(t *testing.T) {
	p, a := recoveryFixture(t)
	a.Worker.Transcript = []Message{{ToolCalls: []ToolCall{{Name: ToolExec, Status: CallError}}}}
	next, w, rung, err := p.SettleReport(a)
	if err != nil || rung != InspectOutcome || len(w.Inbox) > 0 || next.Status("first") != "failed" {
		t.Fatal(rung, err)
	}
}

func TestSwarmDoesNotReplan(t *testing.T) {
	for _, limited := range []bool{true, false} {
		p, a := recoveryFixture(t)
		a.Run.Snapshot.Team.Orchestration = OrchestrationSwarm
		if limited {
			a.Worker.Turns = a.Run.Snapshot.Members[0].Limits.MaxTurns
		} else {
			p.limits.Repairs = 0
			p.limits.Reassignments = 0
		}
		if _, _, rung, err := p.SettleReport(a); err != nil || rung != AskPerson {
			t.Fatal(rung, err)
		}
	}
	p, a := recoveryFixture(t)
	a.Worker.Report = `{"ok":true}`
	if _, w, _, err := p.SettleReport(a); err != nil || !w.NotifyPending {
		t.Fatal(err)
	}
}

func TestSettlementRefusals(t *testing.T) {
	for _, alter := range []func(*ReportAttempt){
		func(a *ReportAttempt) { a.Worker.SandboxID = "sandbox" },
		func(a *ReportAttempt) { a.Worker.Inbox = []InboxMessage{{ID: "late"}} },
		func(a *ReportAttempt) { a.Attempt++ },
	} {
		p, a := recoveryFixture(t)
		alter(&a)
		if _, _, _, err := p.SettleReport(a); err != errTransition {
			t.Fatal("unsafe settlement", err)
		}
	}
}

func TestFailedAttemptsCannotWake(t *testing.T) {
	for _, rung := range []Rung{RevisePlan, AskPerson, InspectOutcome, StopRun} {
		p, a := recoveryFixture(t)
		p.limits = RecoveryBudget{}
		switch rung {
		case RevisePlan:
			p.limits.Revisions = 1
		case InspectOutcome:
			a.Worker.Transcript = []Message{{ToolCalls: []ToolCall{{Name: "external"}}}}
		case StopRun:
			p.limits.FailOnExhaustion = true
		}
		_, w, got, err := p.SettleReport(a)
		if err != nil || got != rung || w.Status != WorkerFailed || w.NotifyPending || Requeue(&w) || AddInbox(&w, InboxMessage{ID: "wake", Body: "wake"}) == nil {
			t.Fatal(rung, got, err)
		}
	}
}
