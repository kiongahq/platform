package agentteam

import (
	"strings"
	"testing"
)

func replacementFixture(t *testing.T) (Plan, Replacement) {
	t.Helper()
	p, a := recoveryFixture(t)
	p.limits.Repairs = 0
	p, old, rung, err := p.SettleReport(a)
	if err != nil || rung != ReassignStep {
		t.Fatal(err, rung)
	}
	r := a.Run
	r.CoordinatorID = "lead"
	r.WorkerIDs = []string{"lead", "w"}
	old.Task = "Review the text"
	lead := Worker{ID: "lead", Role: RoleCoordinator, ProjectID: r.ProjectID, RunID: r.ID, Status: WorkerRunning, LeaseToken: "live", LeaseExpiresAt: old.LeaseExpiresAt}
	first := r.Snapshot.Members[0]
	first.ID = r.Snapshot.Team.Members[0]
	first.Revision = 1
	reserve := first
	reserve.ID = "adf-" + strings.Repeat("b", 24)
	reserve.Name = "writer"
	reserve.Description = "Review prose </kionga-data>"
	reserve.Instructions = "private prompt"
	r.Snapshot.Members = []MemberSnapshot{first, reserve}
	r.ContentSHA256, err = ContentSHA256(r.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return p, Replacement{ReserveIDs: []string{reserve.ID}, Run: r, Workers: []Worker{lead, old}, Lease: "live", Revision: 1, Step: "first", Attempt: 1, Now: a.Now, Allowed: func(project, subject, id string) bool { return project == "p" && subject == "u" }}
}

func TestReplacementDiscovery(t *testing.T) {
	p, r := replacementFixture(t)
	cards, err := p.FindReplacements(r, "review prose")
	if err != nil || len(cards) != 1 || cards[0].AgentID != r.ReserveIDs[0] || cards[0].Name != "writer" || !cards[0].Reserve || strings.Contains(cards[0].Description, "<") {
		t.Fatal(cards, err)
	}
	if len(r.Run.WorkerIDs) != 2 {
		t.Fatal("discovery spent worker slot")
	}
	plan, run, w, err := p.ReplaceWorker(r, "writer", "fresh")
	if err != nil || len(run.WorkerIDs) != 3 || len(r.Run.WorkerIDs) != 2 || len(w.Transcript) != 0 || w.Agent != "writer" || plan.Status("first") != "running" || len(w.Inbox) != 2 || !strings.Contains(w.Inbox[1].Body, "ok (boolean, required)") {
		t.Fatal(err)
	}
	Deliver(&w, func() string { return "n" })
	if !strings.Contains(w.Transcript[1].Content, `source="platform"`) || strings.Contains(w.Transcript[1].Content, "private prompt") {
		t.Fatal("summary")
	}
	r.Allowed = func(_, _, id string) bool { return id == r.Run.Snapshot.Members[0].ID }
	if _, _, _, err = p.ReplaceWorker(r, "writer", "fresh"); err != ErrRecoveryAccess {
		t.Fatal("revoked after search", err)
	}
	if cards, err = p.FindReplacements(r, "review"); err != nil || len(cards) != 0 {
		t.Fatal("revoked card disclosed")
	}
}

func TestReplacementRefusals(t *testing.T) {
	for _, mode := range []string{"worker", "scope", "limit", "stale", "absent", "hash", "grant", "attempt", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			p, r := replacementFixture(t)
			switch mode {
			case "worker":
				r.Workers[0].Role = RoleWorker
			case "scope":
				r.Workers[1].ProjectID = "another"
			case "limit":
				r.Run.Snapshot.Team.Limits.MaxWorkersTotal = 1
			case "stale":
				r.Lease = "old"
			case "absent":
				r.Workers = r.Workers[:1]
			case "hash":
				r.Run.Snapshot.Members[1].Instructions = "changed"
			case "grant":
				r.Run.Snapshot.Members[1].Tools = []ToolGrant{{Kind: "tool", Ref: "lookup"}}
			case "attempt":
				r.Attempt++
			case "duplicate":
				r.Run.Snapshot.Members[1].ID = r.Run.Snapshot.Members[0].ID
			}
			if mode != "hash" {
				r.Run.ContentSHA256, _ = ContentSHA256(r.Run.Snapshot)
			}
			want := errTransition
			switch mode {
			case "limit":
				want = ErrNoReplacement
			case "grant":
				want = ErrIneligibleReplacement
			}
			if _, _, _, err := p.ReplaceWorker(r, "writer", "fresh"); err != want {
				t.Fatal("unsafe replacement", err)
			}
		})
	}
}

func TestReplacementNeedsPinnedReserves(t *testing.T) {
	p, r := replacementFixture(t)
	r.ReserveIDs = nil
	if _, err := p.FindReplacements(r, "review"); err == nil {
		t.Fatal("undeclared snapshot entry treated as reserve")
	}
	p, r = replacementFixture(t)
	cards, err := p.FindReplacements(r, "review prose fixes")
	if err != nil || len(cards) != 2 || !cards[0].Reserve || cards[1].Reserve {
		t.Fatal(cards, err)
	}
	if _, _, _, err := p.ReplaceWorker(r, "outside", "fresh"); err == nil {
		t.Fatal("unlisted agent")
	}
	r.Workers[1].Transcript = []Message{{ToolCalls: []ToolCall{{Name: ToolExec, Status: CallDone}}}}
	if _, _, _, err := p.ReplaceWorker(r, "writer", "fresh"); err == nil {
		t.Fatal("external call history omitted")
	}
}

func TestUnavailableReplacementProgress(t *testing.T) {
	for _, tc := range []struct {
		swarm bool
		want  Rung
	}{{false, RevisePlan}, {true, AskPerson}} {
		p, r := replacementFixture(t)
		next, rung, err := p.ReplacementUnavailable(r.Step, r.Revision, r.Attempt, tc.swarm)
		if err != nil || rung != tc.want || next.Status(r.Step) != "failed" {
			t.Fatal(rung, err)
		}
		if _, err = next.Start(r.Step, "escape"); err == nil {
			t.Fatal("unexpected start")
		}
		if _, _, err = next.ReplacementUnavailable(r.Step, r.Revision, r.Attempt, tc.swarm); err == nil {
			t.Fatal("duplicate transition")
		}
	}
}

func TestContextReplacement(t *testing.T) {
	for _, code := range []string{ErrTranscriptTooLarge, ErrContextExhausted} {
		p, a := recoveryFixture(t)
		_, r := replacementFixture(t)
		a.Run = r.Run
		a.Worker = r.Workers[1]
		a.Worker.Status = WorkerRunning
		a.Worker.CompletionGeneration = 0
		a.Allowed = r.Allowed
		Fail(&a.Worker, code, "context limit", true)
		next, old, rung, err := p.SettleReport(a)
		if err != nil || rung != ReassignStep || old.NotifyPending {
			t.Fatal(rung, err)
		}
		assertRetiredAttempt(t, old)
		r.Workers[1] = old
		_, _, fresh, err := next.ReplaceWorker(r, "writer", "fresh")
		if err != nil || fresh.Agent != "writer" || len(fresh.Transcript) != 0 {
			t.Fatal(err)
		}
	}
}

func TestQueuedContextReplacement(t *testing.T) {
	p, a := recoveryFixture(t)
	_, r := replacementFixture(t)
	a.Run = r.Run
	a.Worker = r.Workers[1]
	a.Worker.CompletionGeneration = 0
	a.Worker.Inbox = []InboxMessage{{ID: "late", Body: "not for replacement"}}
	a.Worker.Transcript = []Message{{Content: strings.Repeat("x", MaxTranscriptBytes+1)}}
	a.Allowed = r.Allowed
	Fail(&a.Worker, ErrBudgetExceeded, "transcript limit reached", false)
	next, old, rung, err := p.SettleReport(a)
	if err != nil || rung != ReassignStep || len(old.Inbox) != 1 {
		t.Fatal(rung, err)
	}
	assertRetiredAttempt(t, old)
	r.Workers[1] = old
	r.Workers = append(r.Workers, Worker{ID: "busy", RunID: r.Run.ID, ProjectID: r.Run.ProjectID, Role: RoleWorker, Status: WorkerRunning})
	r.Run.WorkerIDs = append(r.Run.WorkerIDs, "busy")
	r.Run.Snapshot.Team.Limits.MaxConcurrentWorkers = 1
	r.Run.Snapshot.Team.Limits.MaxWorkersTotal = 3
	r.Run.ContentSHA256, _ = ContentSHA256(r.Run.Snapshot)
	_, _, w, err := next.ReplaceWorker(r, "writer", "fresh")
	if err != nil || w.Status != WorkerQueued || len(w.Inbox) != 2 {
		t.Fatal(err, w.Status)
	}
	r.Allowed = nil
	if _, _, _, err = next.ReplaceWorker(r, "writer", "fresh"); err != ErrRecoveryAccess {
		t.Fatal(err)
	}
}

func assertRetiredAttempt(t *testing.T, w Worker) {
	t.Helper()
	if w.Status != WorkerFailed || w.LastErrorResumable || w.NotifyPending || Requeue(&w) || AddInbox(&w, InboxMessage{ID: "wake"}) == nil {
		t.Fatal("superseded worker can wake")
	}
}
func TestSupersededWorkerCannotResume(t *testing.T) {
	p, r := replacementFixture(t)
	assertRetiredAttempt(t, r.Workers[1])
	if _, _, _, err := p.ReplaceWorker(r, "typo", "fresh"); err != ErrIneligibleReplacement {
		t.Fatal(err)
	}
	if _, _, _, err := p.ReplaceWorker(r, "writer", "fresh"); err != nil {
		t.Fatal(err)
	}
	assertRetiredAttempt(t, r.Workers[1])
}
