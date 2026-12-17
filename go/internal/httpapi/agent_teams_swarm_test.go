package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/store"
)

func swarmTeam(body map[string]any) {
	body["orchestration"] = "swarm"
	body["coordinator"] = map[string]any{"instructions": "Reconcile the findings", "persona": map[string]string{"display_name": "Mira", "style": "Lead with the verdict.", "avatar": "orbit", "voice": "steady"}}
	body["limits"] = map[string]int{"max_concurrent_workers": 2, "max_workers_total": 3}
}

// A deterministic runner evaluates the gateway's model inputs and the emitted reports
// at the same boundary used by a provider. No credentials or network calls are needed.
func TestTeamSwarmEval(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, repository store.Repository) {
		h := newTeamHarness(t, repository)
		one := h.definition("research", func(body map[string]any) {
			body["persona"] = map[string]string{"display_name": "Nia", "style": "Cite sources.", "avatar": "wave", "voice": "bright"}
		})
		team := h.team([]string{one, h.definition("review", nil), h.definition("design", nil)}, swarmTeam)
		body := mustJSON(t, map[string]any{"team_id": team, "input": "Compare the options", "idempotency_key": "swarm-start"})
		run := decodeTeam[teamRunView](t, h.api("POST", "/api/v1/team-runs", body, 202))
		replay := decodeTeam[teamRunView](t, h.api("POST", "/api/v1/team-runs", body, 200))
		if replay.ID != run.ID || len(h.workers(run.ID)) != 4 {
			t.Fatalf("workers after replay: %s", h.describeWorkers(run.ID))
		}
		h.api("PUT", "/api/v1/agent-definitions/"+one, mustJSON(t, map[string]any{"revision": 1, "name": "research", "description": "d", "instructions": "Changed"}), 200)
		// Hold the first two slots open. A third specialist must queue and the
		// coordinator must not spend a turn while it waits for the three reports.
		entered := make(chan struct{}, 4)
		release := make(chan struct{})
		h.runner.set(func(_ context.Context, r turnRequest) (turnResponse, error) {
			if isCoordinator(r) {
				return reply("", finishCall("combined report")), nil
			}
			entered <- struct{}{}
			select {
			case <-release:
			case <-time.After(10 * time.Second):
				t.Error("worker ran without an available slot")
			}
			return reply("", finishCall("evidence from "+r.WorkerID)), nil
		})
		h.engine.scan(context.Background())
		for range 2 {
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				close(release)
				h.engine.wg.Wait()
				t.Fatal("specialists did not start in parallel")
			}
		}
		// A second gateway cannot take an occupied slot.
		h.step(h.newEngine("gateway-b"))
		calls := h.runner.requests()
		close(release)
		h.engine.wg.Wait()
		if len(calls) != 2 {
			t.Fatalf("wanted two model calls, got %d", len(calls))
		}
		final := h.drive(run.ID)
		if final.Status != agentteam.RunSucceeded || final.Report != "combined report" {
			t.Fatalf("%+v", final)
		}
		calls = h.runner.requests()
		if len(calls) != 4 || !isCoordinator(calls[3]) {
			t.Fatalf("expected three specialists then one synthesis, got %d calls", len(calls))
		}
		for _, r := range calls {
			validateContract(t, "turn-request", r)
			if _, ok := agentteam.FindTool(r.Tools, agentteam.ToolSpawnWorker); ok {
				t.Error("swarm may not spawn additional workers")
			}
			if !strings.Contains(r.Messages[0].Content, `source="person" kind="task"`) || !strings.Contains(r.Messages[0].Content, "Compare the options") {
				t.Errorf("missing task: %s", r.Messages[0].Content)
			}
			if isCoordinator(r) {
				if !strings.Contains(r.System, "Mira") || !strings.Contains(r.System, "Lead with the verdict.") || strings.Contains(r.System, "Cite sources.") {
					t.Errorf("wrong coordinator persona: %s", r.System)
				}
				continue
			}
			if !strings.Contains(r.System, "Do not wait for a reply") {
				t.Error("specialist needs the swarm hand-back instructions")
			}
			if r.WorkerID == h.workerNamed(run.ID, "research").ID {
				if !strings.Contains(r.System, "Nia") || !strings.Contains(r.System, "Cite sources.") || strings.Contains(r.System, "bright") || strings.Contains(r.System, "wave") {
					t.Errorf("wrong worker persona: %s", r.System)
				}
			} else if strings.Contains(r.System, "Cite sources.") {
				t.Errorf("worker persona leaked: %s", r.System)
			}
			found := false
			for _, m := range calls[3].Messages {
				if strings.Contains(m.Content, `kind="hand-back"`) && strings.Contains(m.Content, "evidence from "+r.WorkerID) {
					found = true
				}
			}
			if !found {
				t.Errorf("missing report from %s", r.WorkerID)
			}
		}
		if n := strings.Count(eventTypes(h.allEvents(run.ID)), "worker.spawned"); n != 4 {
			t.Errorf("spawned %d workers", n)
		}
	})
}

func TestTeamPersonaAndSwarmValidation(t *testing.T) {
	h := newTeamHarness(t, store.New())
	for _, tc := range []struct {
		persona any
		want    int
	}{
		{nil, 400},
		{map[string]any{"style": nil}, 400},
		{map[string]any{"avatar": ""}, 400},
		{map[string]any{"extra": "no"}, 400},
		{map[string]any{"style": " "}, 422},
		{map[string]any{"display_name": strings.Repeat("界", 65)}, 422},
		{map[string]any{"style": strings.Repeat("x", 1201)}, 422},
		{map[string]any{"avatar": "not-supported"}, 422},
		{map[string]any{"voice": "not-supported"}, 422},
	} {
		h.api("POST", "/api/v1/agent-definitions", mustJSON(t, map[string]any{"project_id": h.project, "name": "bad", "instructions": "Test", "description": "Test", "persona": tc.persona}), tc.want)
	}
	one := h.definition("one", nil)
	two := h.definition("two", nil)
	for _, tc := range []struct {
		mode    any
		persona any
		want    int
	}{
		{"adaptive", nil, 400},
		{"adaptive", map[string]string{"style": ""}, 400},
		{"adaptive", map[string]string{"voice": "bad"}, 422},
		{"swarm", map[string]string{"display_name": "Kai"}, 422}, // too few workers
		{"other", map[string]string{}, 422},
		{"", map[string]string{}, 400},
		{nil, map[string]string{}, 400},
		{"adaptive", map[string]string{"style": strings.Repeat("界", 1200)}, 201},
	} {
		h.api("POST", "/api/v1/agent-teams", mustJSON(t, map[string]any{"project_id": h.project, "name": "pair", "coordinator": map[string]any{"instructions": "Lead", "persona": tc.persona}, "members": []string{one, two}, "orchestration": tc.mode, "limits": map[string]int{"max_workers_total": 1, "max_concurrent_workers": 1}}), tc.want)
	}
}

func TestTeamSwarmReportsFailuresWithoutExtraSpawns(t *testing.T) {
	h := newTeamHarness(t, store.New())
	id := h.start(h.team([]string{h.definition("one", nil)}, swarmTeam), false)
	h.runner.set(func(_ context.Context, r turnRequest) (turnResponse, error) {
		if !isCoordinator(r) {
			return turnResponse{Error: &turnError{Code: "invalid_model", Message: "Model unavailable"}}, nil
		}
		if r.Turn == 1 {
			return reply("", toolCall(agentteam.ToolSpawnWorker, map[string]string{"agent": "one", "task": "try again"})), nil
		}
		return reply("one failed"), nil
	})
	final := h.drive(id)
	calls := h.runner.requests()
	if final.Status != agentteam.RunSucceeded || len(calls) != 3 || len(final.WorkerIDs) != 2 || !strings.Contains(lastMessage(calls[1]), "invalid_model") || !strings.Contains(lastMessage(calls[2]), agentteam.ErrUnknownTool) {
		t.Fatalf("expected failure hand-back and denied spawn; got %+v, calls: %+v", final, calls)
	}
}

func TestTeamSwarmWaitsForFollowupReport(t *testing.T) {
	h := newTeamHarness(t, store.New())
	id := h.start(h.team([]string{h.definition("one", nil)}, swarmTeam), false)
	h.runner.set(func(_ context.Context, r turnRequest) (turnResponse, error) {
		if !isCoordinator(r) {
			if r.Turn == 1 {
				return reply("provisional result"), nil
			}
			return reply("confirmed result"), nil
		}
		if r.Turn == 1 {
			return reply("", toolCall(agentteam.ToolSendMessage, map[string]string{"to": "one", "text": "please verify"})), nil
		}
		return reply("summary"), nil
	})
	final := h.drive(id)
	calls := h.runner.requests()
	if final.Report != "summary" || len(calls) != 4 || !isCoordinator(calls[3]) || !strings.Contains(lastMessage(calls[3]), "confirmed result") {
		t.Fatalf("expected a synthesis only after both reports: %s, %d model calls", h.describeWorkers(id), len(calls))
	}
}
