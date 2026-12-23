package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/store"
)

// Simulate a failure after every provisional document update, just before
// the enclosing transaction would publish its audit and outbox entries.
type abortTeamAction struct {
	store.Repository
	action string
}

func (a abortTeamAction) WithTeamRun(ctx context.Context, id, action, actor string, fn func(store.DocumentUpdater) error) error {
	return a.Repository.WithTeamRun(ctx, id, action, actor, func(tx store.DocumentUpdater) error {
		if err := fn(tx); err != nil {
			return err
		}
		if action == a.action {
			return errors.New("injected rollback")
		}
		return nil
	})
}

func TestTeamFailureAndHandBackAtomic(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, repo store.Repository) {
		h := newTeamHarness(t, repo)
		team := h.team([]string{h.definition("one", nil)}, nil)
		run := h.run(h.spawnOne(team, false))
		w, lease, _, _ := h.engine.acquireLease(run, h.workerNamed(run.ID, "one").ID, false)
		if lease == nil {
			t.Fatal("no lease")
		}
		before := len(h.allEvents(run.ID))
		audit := len(repo.Audit())
		h.server.store = failCompletionTail{repo}
		h.engine.waitOrFail(run, w, lease, "rate_limited", "retry", 2)
		h.engine.failWorker(run, lease, w, "model_error", "failed", true)
		if h.worker(w.ID).Status != agentteam.WorkerRunning || len(h.allEvents(run.ID)) != before || len(repo.Audit()) != audit {
			t.Fatal("partial failure")
		}
		h.server.store = abortTeamAction{repo, "team_run.hand_back"}
		old := len(h.worker(run.CoordinatorID).Inbox)
		saved := h.engine.failWorker(run, lease, w, "model_error", "failed", true)
		if !h.worker(w.ID).NotifyPending || len(h.worker(run.CoordinatorID).Inbox) != old || len(h.allEvents(run.ID)) != before+1 {
			t.Fatal("partial hand-back")
		}
		h.server.store = repo
		h.engine.notifyCoordinator(run, saved)
		h.engine.notifyCoordinator(run, saved)
		if h.worker(w.ID).NotifyPending || len(h.worker(run.CoordinatorID).Inbox) != old+1 || len(h.allEvents(run.ID)) != before+2 {
			t.Fatal("lost or repeated hand-back")
		}
	})
}

func TestTeamStoppedApprovalRollback(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, repo store.Repository) {
		h := newTeamHarness(t, repo)
		connection, hits := h.connectionStub(nil)
		id, a := approvalRun(t, h, connection)
		url := "/api/v1/team-runs/" + id
		decision := "/api/v1/agent-approvals/" + a.ID + "/decision"
		check := func(want string) {
			got, err := store.GetDoc[agentApproval](repo, agentApprovalKind, a.ID)
			if err != nil || got.Status != want || hits.Load() != 0 {
				t.Fatal(got.Status, err)
			}
		}
		h.server.store = abortTeamAction{repo, "team_run.approval_approved"}
		if h.callAs(h.starter, "POST", decision, `{"decision":"approve"}`).Code < 400 {
			t.Fatal("accepted failed write")
		}
		check("pending")
		h.server.store = repo
		h.api("POST", url+"/cancel", "", 202)
		h.api("POST", decision, `{"decision":"approve"}`, 409)
		h.server.store = abortTeamAction{repo, "team_run.cancelled"}
		before := len(h.allEvents(id))
		h.step(h.engine)
		check("pending")
		if h.run(id).SettledAt != nil || len(h.allEvents(id)) != before || h.worker(a.WorkerID).Status != agentteam.WorkerWaitingApproval {
			t.Fatal("partial terminal state")
		}
		h.server.store = repo
		h.step(h.engine)
		check("expired")
		h.step(h.engine)
		finished := 0
		for _, ev := range h.allEvents(id) {
			if ev.Type == "run.finished" {
				finished++
			}
		}
		if finished != 1 || h.run(id).Status != agentteam.RunCancelled {
			t.Fatal("settlement replay", finished)
		}
	})
}

func TestTeamCleanupClaimFencesResume(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, repo store.Repository) {
		h := newTeamHarness(t, repo)
		id := h.start(h.team([]string{h.definition("one", nil)}, nil), false)
		run := h.run(id)
		w := h.worker(run.CoordinatorID)
		w.SandboxID = "synthetic"
		h.saveWorker(w)
		h.engine.retain = time.Minute
		h.engine.failRun(id, agentteam.ErrOwnerAccessLost, "access")
		stopped := h.drive(id)
		h.clock.advance(2 * time.Minute)
		h.server.store = abortTeamAction{repo, "team_run.cleanup_recorded"}
		h.step(h.engine)
		if len(h.sandbox.deleted) != 1 || h.worker(w.ID).SandboxID == "" {
			t.Fatal("cleanup receipt did not roll back")
		}
		h.server.store = repo
		url := "/api/v1/team-runs/" + id + "/resume"
		h.api("POST", url, "", 409)
		h.step(h.engine)
		if h.worker(w.ID).SandboxID != "" {
			t.Fatal("cleanup did not recover")
		}
		h.server.store = failCompletionTail{repo}
		if h.callAs(h.starter, "POST", url, "").Code < 400 || h.run(id).Status != agentteam.RunFailed || h.worker(w.ID).Status != agentteam.WorkerCancelled {
			t.Fatal("partial resume")
		}
		h.server.store = repo
		h.api("POST", url, "", 202)
		h.engine.settleRun(context.Background(), stopped, nil)
		idx, err := store.GetDoc[teamIndex](repo, teamIndexKind, teamIndexID)
		if err != nil || !idx.Runs[id] || idx.Cleaning[id] || h.run(id).Status != agentteam.RunRunning {
			t.Fatal("stale cleanup cleared active index")
		}
	})
}

func TestTeamApprovalRequestRollback(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, repo store.Repository) {
		h := newTeamHarness(t, repo)
		connection, _ := h.connectionStub(nil)
		team := h.team([]string{h.definition("one", func(body map[string]any) {
			body["tools"] = []map[string]any{{"kind": "connection", "ref": connection}}
		})}, nil)
		run := h.run(h.spawnOne(team, true))
		w, lease, _, _ := h.engine.acquireLease(run, h.workerNamed(run.ID, "one").ID, false)
		if lease == nil {
			t.Fatal("lease")
		}
		agentteam.ApplyReply(&w, agentteam.ModelReply{ToolCalls: []agentteam.ModelCall{toolCall("connection_"+connection, map[string]any{"amount": 5})}})
		h.saveWorker(w)
		call, _ := agentteam.PendingCall(w)
		h.server.store = failCompletionTail{repo}
		_, wait, _ := h.engine.gateApproval(run, w, lease, call)
		if !wait || len(repo.ListDocuments(agentApprovalKind)) != 0 || h.worker(w.ID).Status != agentteam.WorkerRunning {
			t.Fatal("approval leaked on rollback")
		}
		h.server.store = repo
		_, wait, _ = h.engine.gateApproval(run, w, lease, call)
		if !wait || len(repo.ListDocuments(agentApprovalKind)) != 1 || h.worker(w.ID).Status != agentteam.WorkerWaitingApproval {
			t.Fatal("approval did not recover")
		}
	})
}

func TestTeamFailedTurnReconciliation(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, repo store.Repository) {
		h := newTeamHarness(t, repo)
		id := h.start(h.team([]string{h.definition("one", nil)}, nil), false)
		run := h.run(id)
		w, lease, _, _ := h.engine.acquireLease(run, run.CoordinatorID, false)
		if lease == nil {
			t.Fatal("lease")
		}
		usage := agentteam.Usage{InputTokens: 8}
		h.runner.set(func(context.Context, turnRequest) (turnResponse, error) {
			return turnResponse{Content: "sensitive", Usage: usage}, nil
		})
		h.server.store = failCompletionTail{repo}
		if _, ok := h.engine.modelStep(context.Background(), run, w, lease); ok {
			t.Fatal("turn escaped")
		}
		h.server.store = repo
		h.engine.recordUncommittedTurn(run, w, lease, usage, "turn_commit_failed")
		saved := h.worker(w.ID)
		if h.run(id).Status != agentteam.RunFailed || saved.Turns != 1 || saved.Usage.Total() != 8 || len(saved.Transcript) != len(w.Transcript) {
			t.Fatal("uncommitted turn not fenced")
		}
	})
}

func TestTeamCallArgumentRoundTrip(t *testing.T) {
	original := json.RawMessage(`{"amount":5,"id":9007199254740993,"nested":[{"z":1,"a":false}]}`)
	if !sameCallArguments(original, json.RawMessage(`{"nested": [{"a": false, "z": 1}], "id": 9007199254740993, "amount": 5}`)) {
		t.Fatal("rejected JSONB formatting")
	}
	if sameCallArguments(original, json.RawMessage(`{"nested": [{"a": false, "z": 1}], "id": 9007199254740992, "amount": 5}`)) {
		t.Fatal("lost integer precision")
	}
	if sameCallArguments(original, append(original, '0')) {
		t.Fatal("trailing data")
	}
}
func TestTeamExpiredLeaseStopsBilling(t *testing.T) {
	start := time.Unix(100, 0)
	expires := start.Add(time.Minute)
	w := agentteam.Worker{ID: "worker", LeaseExpiresAt: &expires, ActiveSince: &start}
	c := teamChange{changed: map[string]bool{}}
	c.stoppedWorker(&w, expires.Add(time.Hour))
	if w.ActiveMillis != 60000 {
		t.Fatal(w.ActiveMillis)
	}
}

type stalledCleanup struct {
	teamSandbox
	calls int
}

func (b *stalledCleanup) Delete(ctx context.Context, _ string) error {
	b.calls++
	<-ctx.Done()
	return ctx.Err()
}

func TestTeamCleanupSharedDeadline(t *testing.T) {
	h := newTeamHarness(t, store.New(""))
	h.engine.retain = time.Minute
	var workers []string
	for _, name := range []string{"one", "two"} {
		id := h.start(h.team([]string{h.definition(name, nil)}, nil), false)
		w := h.worker(h.run(id).CoordinatorID)
		w.SandboxID = "synthetic-" + name
		h.saveWorker(w)
		workers = append(workers, w.ID)
		h.engine.failRun(id, agentteam.ErrOwnerAccessLost, "access")
		h.drive(id)
	}
	h.clock.advance(2 * time.Minute)
	block := &stalledCleanup{teamSandbox: h.sandbox}
	h.server.teamSandboxClient = block
	h.engine.scanEvery = 150 * time.Millisecond
	h.engine.scan(context.Background())
	if block.calls != 1 {
		t.Fatal("cleanup calls", block.calls)
	}
	h.server.teamSandboxClient = h.sandbox
	h.engine.scanEvery = teamScanEvery
	h.step(h.engine)
	if len(h.sandbox.deleted) != 2 {
		t.Fatal("lost pending cleanup")
	}
	for _, id := range workers {
		if h.worker(id).SandboxID != "" {
			t.Fatal("no retry")
		}
	}
}

type resourceWriteFailure struct {
	store.Repository
	failure error
}

func (f resourceWriteFailure) UpdateDocument(string, string, func(json.RawMessage) (any, error), string, string) (json.RawMessage, error) {
	return nil, f.failure
}
func (f resourceWriteFailure) DeleteDocument(string, string, string, string) error { return f.failure }

func TestTeamResourceFailureResponses(t *testing.T) {
	repo := store.New("")
	h := newTeamHarness(t, repo)
	id := h.definition("one", nil)
	url := "/api/v1/agent-definitions"
	for failure, code := range map[error]string{store.ErrTeamOutboxFull: "team_outbox_full", store.ErrCommitUncertain: "commit_uncertain"} {
		h.server.store = resourceWriteFailure{repo, failure}
		for _, c := range [][3]string{
			{"POST", url, mustJSON(t, map[string]any{"project_id": h.project, "name": "two", "description": "d", "instructions": "x"})},
			{"PUT", url + "/" + id, `{"revision":1,"name":"one","description":"d","instructions":"x"}`},
			{"DELETE", url + "/" + id, ""},
		} {
			res := h.callAs(h.starter, c[0], c[1], c[2])
			var body struct {
				Error string `json:"error"`
			}
			if res.Code != 503 || json.Unmarshal(res.Body.Bytes(), &body) != nil || body.Error != code {
				t.Fatal(c[0], res.Code, body.Error)
			}
		}
	}
}

func (f resourceWriteFailure) WithTeamRun(context.Context, string, string, string, func(store.DocumentUpdater) error) error {
	return f.failure
}

func TestTeamRunStorageFailureResponses(t *testing.T) {
	repo := store.New("")
	h := newTeamHarness(t, repo)
	id := h.start(h.team([]string{h.definition("one", nil)}, nil), false)
	for failure, code := range map[error]string{store.ErrTeamOutboxFull: "team_outbox_full", store.ErrCommitUncertain: "commit_uncertain"} {
		h.server.store = resourceWriteFailure{repo, failure}
		for op, request := range map[string]string{"messages": `{"to":"coordinator","text":"x"}`, "cancel": ""} {
			res := h.callAs(h.starter, "POST", "/api/v1/team-runs/"+id+"/"+op, request)
			var body struct {
				Error string `json:"error"`
			}
			if res.Code != 503 || json.Unmarshal(res.Body.Bytes(), &body) != nil || body.Error != code {
				t.Fatal(op, res.Code, body.Error)
			}
		}
	}
}

func TestTeamUncertainApprovalAndResume(t *testing.T) {
	repo := store.New("")
	h := newTeamHarness(t, repo)
	connection, hits := h.connectionStub(nil)
	id, a := approvalRun(t, h, connection)
	check := func(url, request string) {
		for failure, code := range map[error]string{store.ErrTeamOutboxFull: "team_outbox_full", store.ErrCommitUncertain: "commit_uncertain"} {
			h.server.store = resourceWriteFailure{repo, failure}
			res := h.callAs(h.starter, "POST", url, request)
			var body struct {
				Error string `json:"error"`
			}
			if res.Code != 503 || json.Unmarshal(res.Body.Bytes(), &body) != nil || body.Error != code {
				t.Fatal(url, res.Code, body.Error)
			}
			h.server.store = repo
		}
	}
	check("/api/v1/agent-approvals/"+a.ID+"/decision", `{"decision":"approve"}`)
	if hits.Load() != 0 {
		t.Fatal("unexpected call")
	}
	h.engine.failRun(id, agentteam.ErrOwnerAccessLost, "access")
	h.drive(id)
	check("/api/v1/team-runs/"+id+"/resume", "")
}

func TestTeamLateReceipts(t *testing.T) {
	repo := store.New("")
	h := newTeamHarness(t, repo)
	run := h.run(h.spawnOne(h.team([]string{h.definition("one", nil)}, nil), false))
	w, lease, _, _ := h.engine.acquireLease(run, h.workerNamed(run.ID, "one").ID, false)
	if lease == nil {
		t.Fatal("lease")
	}
	h.server.store = resourceWriteFailure{repo, store.ErrCommitUncertain}
	if got := h.engine.sendMessage(run, w, lease, agentteam.ToolCall{ID: "one"}, "coordinator", "hello"); got.code != agentteam.ErrOutcomeUnknown {
		t.Fatal(got.code)
	}
	h.server.store = repo
	h.engine.failRun(run.ID, "stopped", "stopped")
	h.engine.chargeStoppedTurn(run, w, lease, agentteam.Usage{InputTokens: 3})
	if h.run(run.ID).Status != agentteam.RunFailed || h.worker(w.ID).Usage.Total() != 3 {
		t.Fatal("unrecorded late turn")
	}
	id, err := h.engine.ensureSandbox(context.Background(), run, w, lease)
	if err == nil || id != "" || h.worker(w.ID).SandboxID == "" {
		t.Fatal("missing receipt or allowed dispatch")
	}
}

func TestTeamShutdownReplyTakeover(t *testing.T) {
	h := newTeamHarness(t, store.New())
	run := h.run(h.start(h.team([]string{h.definition("one", nil)}, nil), false))
	w, lease, _, _ := h.engine.acquireLease(run, run.CoordinatorID, false)
	if lease == nil {
		t.Fatal("lease")
	}
	parent, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	usage := agentteam.Usage{InputTokens: 7}
	h.runner.set(func(context.Context, turnRequest) (turnResponse, error) {
		shutdown()
		return turnResponse{Content: "discarded", Usage: usage}, nil
	})
	if _, ok := h.engine.modelStep(ctx, run, w, lease); ok {
		t.Fatal("accepted late response")
	}
	h.engine.chargeStoppedTurn(run, w, lease, usage)
	h.engine.stopIfRunEnded(run.ID, lease, w)
	h.engine.release(lease)
	latest := h.run(run.ID)
	if latest.Status != agentteam.RunRunning {
		t.Fatal(latest.Status)
	}
	second := h.newEngine("replacement")
	next, hold, _, _ := second.acquireLease(latest, w.ID, false)
	if hold == nil || next.Turns != 1 || next.Usage.Total() != 7 || len(next.Transcript) != len(w.Transcript) {
		t.Fatal("failed takeover", next.Turns, next.Usage)
	}
}

func TestTeamArgumentDecimal(t *testing.T) {
	a := json.RawMessage(`{"a":[1e2,-0.015E+2,-0,9007199254740993.0]}`)
	if !sameCallArguments(a, json.RawMessage(`{"a":[100,-1.50,0,9007199254740993]}`)) {
		t.Fatal("JSONB normalized values")
	}
	for _, b := range []string{`{"a":[100,-1.50,0,9007199254740992]}`, `{"a":["100",-1.50,0,9007199254740993]}`, `{"a":[1e999999999999,-1.50,0,9007199254740993]}`} {
		if sameCallArguments(a, json.RawMessage(b)) {
			t.Fatal("different values accepted")
		}
	}
}
