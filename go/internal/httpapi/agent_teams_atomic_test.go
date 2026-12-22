package httpapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestTeamConcurrentAtomicStart(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, repo store.Repository) {
		h := newTeamHarness(t, repo)
		team := h.team([]string{h.definition("one", nil), h.definition("two", nil)}, swarmTeam)
		body := mustJSON(t, map[string]any{"team_id": team, "input": "Compare options", "idempotency_key": "same"})
		const parallel = 6
		responses := make(chan int, parallel)
		start := make(chan struct{})
		for range parallel {
			go func() {
				<-start
				responses <- h.callAs(h.starter, "POST", "/api/v1/team-runs", body).Code
			}()
		}
		close(start)
		created := 0
		for range parallel {
			status := <-responses
			if status == 202 {
				created++
			} else if status != 200 {
				t.Errorf("retry HTTP %d", status)
			}
		}
		runs := store.ListDocs[agentteam.Run](repo, teamRunKind)
		if created != 1 || len(runs) != 1 || len(repo.ListDocuments(teamWorkerKind)) != 3 {
			t.Fatal("inconsistent run admission")
		}
		run := runs[0]
		if len(h.allEvents(run.ID)) != 4 {
			t.Fatal("wrong initial events")
		}
		index, err := store.GetDoc[teamIndex](repo, teamIndexKind, teamIndexID)
		if err != nil || !index.Runs[run.ID] {
			t.Fatal("missing index", err)
		}
		var audits []api.AuditEvent
		for _, event := range repo.Audit() {
			if event.ResourceID == run.ID {
				audits = append(audits, event)
			}
		}
		if len(audits) != 1 || audits[0].Action != "team_run.started" {
			t.Fatal("start audit count", len(audits))
		}
		var pending []api.AuditEvent
		if pg, ok := repo.(*store.Postgres); ok {
			events, err := pg.PendingOutbox(context.Background(), 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, event := range events {
				if event.Key == run.ID {
					var audit api.AuditEvent
					if event.Topic != "kionga.audit.operations" || json.Unmarshal(event.Payload, &audit) != nil {
						t.Fatal("invalid outbox")
					}
					pending = append(pending, audit)
				}
			}
		} else {
			pending = store.ListDocs[api.AuditEvent](repo, "team_audit_outbox")
		}
		if len(pending) != 1 || pending[0].ID != audits[0].ID {
			t.Fatal("mismatched outbox")
		}
	})
}

// A gateway upgrade may encounter a prior incomplete creation. Retrying
// must fill missing workers without resetting the saved coordinator.
func TestTeamLegacySwarmAdmission(t *testing.T) {
	repo := store.New()
	h := newTeamHarness(t, repo)
	teamID := h.team([]string{h.definition("one", nil), h.definition("two", nil)}, swarmTeam)
	team, err := store.GetDoc[agentTeamDoc](repo, agentTeamKind, teamID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, issues := h.server.buildSnapshot(team)
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	runID := hashedID("atr-", h.starter.Subject, teamID, "legacy")
	lead := hashedID("atw-", runID, agentteam.ReservedName)
	run := agentteam.Run{ID: runID, CoordinatorID: lead, ProjectID: h.project, Subject: h.starter.Subject, TeamID: teamID, WorkerIDs: []string{lead}, Input: "task", Status: agentteam.RunRunning, Snapshot: snapshot, CreatedAt: time.Now().UTC(), IdempotencyKey: "legacy"}
	for _, member := range snapshot.Members {
		run.WorkerIDs = append(run.WorkerIDs, hashedID("atw-", runID, member.ID))
	}
	_, err = store.UpdateDoc(repo, teamRunKind, runID, func(agentteam.Run, bool) (agentteam.Run, error) { return run, nil }, "team_run.started", "alice")
	if err != nil {
		t.Fatal(err)
	}
	h.saveWorker(agentteam.Worker{ID: lead, RunID: runID, Agent: agentteam.ReservedName, ProjectID: h.project, Task: "task", Role: agentteam.RoleCoordinator, Status: agentteam.WorkerRunning, Turns: 3})
	body := mustJSON(t, map[string]any{"team_id": teamID, "input": "task", "idempotency_key": "legacy"})
	h.api("POST", "/api/v1/team-runs", body, 200)
	saved, err := store.GetDoc[agentteam.Worker](repo, teamWorkerKind, lead)
	if err != nil || saved.Turns != 3 || len(repo.ListDocuments(teamWorkerKind)) != 3 || len(h.allEvents(runID)) != 4 {
		t.Fatal("legacy retry failed", err)
	}
}

type failCompletionTail struct{ store.Repository }

func (s failCompletionTail) WithTeamRun(ctx context.Context, run, action, actor string, fn func(store.DocumentUpdater) error) error {
	return s.Repository.WithTeamRun(ctx, run, action, actor, func(tx store.DocumentUpdater) error { return fn(failTailUpdate{tx}) })
}

type failTailUpdate struct{ store.DocumentUpdater }

func (f failTailUpdate) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if kind == teamEventTailKind {
		return nil, store.ErrConflict
	}
	return f.DocumentUpdater.UpdateDocument(kind, id, fn, action, actor)
}

func TestTeamAtomicFinish(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, repo store.Repository) {
		h := newTeamHarness(t, repo)
		team := h.team([]string{h.definition("notes", nil)}, nil)
		run := h.run(h.start(team, false))
		worker, lease, _, _ := h.engine.acquireLease(run, run.CoordinatorID, false)
		if lease == nil {
			t.Fatal("lease unavailable")
		}
		agentteam.Deliver(&worker, randomToken)
		agentteam.ApplyReply(&worker, agentteam.ModelReply{ToolCalls: []agentteam.ModelCall{finishCall("done")}})
		h.saveWorker(worker)
		call, ok := agentteam.PendingCall(worker)
		if !ok {
			t.Fatal("missing finish")
		}
		finish := func() { h.engine.finishTool(run, worker, lease, call, map[string]any{"report": "done"}) }
		unchanged := func() {
			t.Helper()
			if h.run(run.ID).Status != agentteam.RunRunning || h.worker(worker.ID).Status != agentteam.WorkerRunning || len(h.allEvents(run.ID)) != 2 {
				t.Fatal("partial completion")
			}
		}
		h.server.store = failCompletionTail{repo}
		finish()
		h.server.store = repo
		unchanged()
		old := worker
		expired := h.clock.now().Add(-time.Minute)
		old.LeaseExpiresAt = &expired
		h.saveWorker(old)
		finish()
		unchanged()
		h.saveWorker(worker)
		finish()
		finish()
		if h.run(run.ID).Status != agentteam.RunSucceeded || h.worker(worker.ID).CompletionGeneration != 1 || len(h.allEvents(run.ID)) != 3 {
			t.Fatal("completion was not atomic and unique")
		}
	})
}

func TestTeamReceiptBeforeDispatch(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, repo store.Repository) {
		h := newTeamHarness(t, repo)
		team := h.team([]string{h.definition("one", nil)}, nil)
		run := h.run(h.spawnOne(team, false))
		w, lease, _, _ := h.engine.acquireLease(run, h.workerNamed(run.ID, "one").ID, false)
		if lease == nil {
			t.Fatal("lease unavailable")
		}
		agentteam.Deliver(&w, randomToken)
		agentteam.ApplyReply(&w, agentteam.ModelReply{ToolCalls: []agentteam.ModelCall{toolCall(agentteam.ToolSendMessage, map[string]string{"to": "coordinator", "text": "message"})}})
		h.saveWorker(w)
		starter, _, _ := h.server.starterAccess(run)
		dispatch := func() bool {
			_, proceed := h.engine.toolStep(context.Background(), run, w, lease, starter)
			return proceed
		}
		h.server.store = failCompletionTail{repo}
		if dispatch() {
			t.Fatal("dispatched despite failed receipt")
		}
		h.server.store = repo
		call, pending := agentteam.PendingCall(h.worker(w.ID))
		if !pending || call.StartedAt != nil || len(h.worker(run.CoordinatorID).Inbox) != 1 {
			t.Fatal("partial start")
		}
		if !dispatch() || dispatch() || len(h.worker(run.CoordinatorID).Inbox) != 2 {
			t.Fatal("call did not execute exactly once")
		}
	})
}
