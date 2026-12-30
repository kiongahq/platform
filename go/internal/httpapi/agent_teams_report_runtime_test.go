package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	team "github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

type reportLostAck struct {
	store.Repository
	action string
	commit bool
}

func (s reportLostAck) WithTeamRun(ctx context.Context, id, action, actor string, fn func(store.DocumentUpdater) error) error {
	if action != "team_run.verification_"+s.action {
		return s.Repository.WithTeamRun(ctx, id, action, actor, fn)
	}
	if s.commit {
		if err := s.Repository.WithTeamRun(ctx, id, action, actor, fn); err != nil {
			return err
		}
	}
	return store.ErrCommitUncertain
}

func TestTeamReportRuntime(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, db store.Repository) {
		h := newTeamHarness(t, db)
		h.server.teamRunnerClient = nil
		var calls, judges atomic.Int32
		var mode atomic.Value
		mode.Store("repair")
		drain, shutdown := context.WithCancel(context.Background())
		defer shutdown()
		runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req turnRequest
			if r.URL.Path != "/agent-turns" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "llm" {
				t.Error("unexpected runner request")
				w.WriteHeader(400)
				return
			}
			reply := turnResponse{Model: "fixture-v1", Usage: team.Usage{InputTokens: 50, OutputTokens: 5}}
			if len(req.Tools) == 0 {
				n := judges.Add(1)
				if mode.Load() == "repair" && ((n == 1 && !strings.Contains(req.System, "attempt 2 (repair")) || (n == 2 && !strings.Contains(req.System, "attempt 3 (repair"))) {
					t.Error("missing repair context")
				}
				if !strings.Contains(req.Messages[0].Content, "Reply") || !strings.Contains(req.Messages[0].Content, "Answer with evidence") || req.MaxOutputTokens != 16 || req.Turn != 1 || len(req.Messages) != 1 || strings.Contains(req.System, "fixture evidence") || !strings.Contains(req.Messages[0].Content, "fixture evidence") {
					t.Error("judge isolation")
				}
				reply.Content = "0.95"
				if n == 1 && (mode.Load() == "repair" || mode.Load() == "repeat") {
					reply.Content = "0.1"
				}
				if mode.Load() == "wrong" {
					reply.Model = "mock"
				}
				if mode.Load() == "lost" {
					w.WriteHeader(503)
					return
				}
			} else {
				calls.Add(1)
				if strings.Contains(mustJSON(t, req), "Answer with evidence") {
					t.Error("private rubric sent to worker")
				}
				if len(req.Tools) != 1 || req.Tools[0].Name != team.ToolFinish || !strings.Contains(mustJSON(t, req.Messages), "user question") {
					t.Error("unexpected tool access or missing input")
				}
				report := `{"answer":"fixture evidence"}`
				if mode.Load() == "repair" && req.Turn == 2 {
					report = `{"answer":"initial fixture evidence"}`
				}
				if mode.Load() == "oversize" {
					report = `{"answer":"` + strings.Repeat("<", 30000) + `"}`
				}
				if mode.Load() == "bad" || mode.Load() == "repair" && req.Turn == 1 {
					report = `{}`
				}
				args, _ := json.Marshal(map[string]string{"report": report})
				reply.ToolCalls = []team.ModelCall{{Name: team.ToolFinish, Arguments: args}}
				if mode.Load() == "unexpected" {
					reply.ToolCalls[0].Name = "execute"
				}
			}
			if mode.Load() == "drain" && len(req.Tools) > 0 {
				shutdown()
			}
			_ = json.NewEncoder(w).Encode(reply)
		}))
		defer runner.Close()
		t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_TOKEN", "")
		t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_URL", runner.URL)
		t.Setenv("KIONGA_TEAM_JUDGE_MODEL", "fixture-v1")
		t.Setenv("KIONGA_TEAM_REPORTS", "false")
		member := h.definition("writer", nil)
		id := h.team([]string{member}, func(m map[string]any) { m["orchestration"] = "adaptive" })
		const path = "/api/v1/team-runs"
		request := map[string]any{"recovery": map[string]string{"on_exhausted": "fail"}, "team_id": id, "idempotency_key": "report", "input": "user question", "plan": []any{map[string]any{"id": "answer", "title": "Answer", "agent_id": member, "task": "Reply", "depends_on": []string{}, "checks": []any{map[string]any{"kind": "report_schema", "schema": json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`)}, map[string]any{"kind": "judge", "threshold": 0.7, "rubric": "Answer with evidence"}}}}}
		body := mustJSON(t, request)
		h.api("POST", path, body, 503)
		t.Setenv("KIONGA_TEAM_REPORTS", "true")
		if _, err := db.UpsertUserAccess(h.starter.Subject, api.UpsertUserAccessRequest{Role: auth.RoleAdmin}, "admin"); err != nil {
			t.Fatal(err)
		}
		h.api("POST", path, strings.Replace(body, "report_schema", "command", 1), 422)
		h.api("POST", path, body[:len(body)-1]+`,"allow_side_effects":true}`, 422)
		start := func(raw string) string {
			result := decodeTeam[team.Run](t, h.api("POST", path, raw, 202))
			if result.Verification != nil {
				t.Fatal("private ledger leaked")
			}
			return result.ID
		}
		t.Setenv("KIONGA_TEAM_RUNNER_FINISH_ONLY", "true")
		h.api("POST", path, mustJSON(t, map[string]any{"team_id": id, "input": "regular"}), 409)
		run := start(body)
		t.Setenv("KIONGA_TEAM_REPORTS", "false")
		h.api("POST", path, body, 200)
		t.Setenv("KIONGA_TEAM_REPORTS", "true")
		h.api("POST", path, strings.Replace(body, "Reply", "Changed", 1), 409)
		// A later team edit must not invalidate retries of an admitted plan.
		other := h.definition("editor", nil)
		edit := func(memberID string) {
			_, err := store.UpdateDoc(db, agentTeamKind, id, func(item agentTeamDoc, exists bool) (agentTeamDoc, error) {
				item.Content.Members = []string{memberID}
				item.Revision++
				return item, nil
			}, "", "")
			if err != nil {
				t.Fatal(err)
			}
		}
		edit(other)
		if replay := decodeTeam[team.Run](t, h.api("POST", path, body, 200)); replay.ID != run {
			t.Fatal("lost idempotent run")
		}
		edit(member)
		h.step(h.engine)
		h.engine = h.newEngine("restarted")
		done := h.drive(run)
		if done.Usage.Total() != 275 {
			t.Fatalf("expected real worker and judge tokens, got %+v", done.Usage)
		}
		if done.Status != team.RunSucceeded || calls.Load() != 3 || judges.Load() != 2 || !strings.Contains(done.Report, "fixture evidence") || done.Verification["answer"].Attempt != 3 {
			t.Fatalf("status=%s error=%s slot=%+v calls=%d judges=%d", done.Status, done.ErrorMessage, done.Verification["answer"], calls.Load(), judges.Load())
		}
		view := decodeTeam[teamRunView](t, h.api("GET", path+"/"+run, "", 200))
		if len(view.Judgments) != 2 || view.Judgments[0].Score != 0.1 || view.Judgments[0].Tokens != 55 || view.Judgments[1].Threshold != 0.7 || view.Judgments[1].Outcome != "passed" {
			t.Fatalf("judgments %+v", view.Judgments)
		}
		events := mustJSON(t, h.allEvents(run))
		if strings.Count(events, "step.repairing") != 2 || !strings.Contains(events, "step.verified") || strings.Contains(events, "fixture evidence") {
			t.Fatalf("events %s", events)
		}
		mode.Store("repeat")
		calls.Store(0)
		judges.Store(0)
		request["idempotency_key"] = randomToken()
		repeated := h.drive(start(mustJSON(t, request)))
		if repeated.Status != team.RunFailed || repeated.Report != "" || judges.Load() != 3 {
			t.Fatal("unchanged rejected evidence accepted")
		}
		// A receipt actually committed before losing its acknowledgement
		// is safe to consume. An unresolved intent must never be sent again.
		for _, tc := range []struct {
			action          string
			commit          bool
			workers, judges int32
			success         bool
		}{
			{"worker_intent", true, 0, 0, false},
			{"worker_receipt", false, 1, 0, false},
			{"worker_receipt", true, 1, 1, true},
			{"finish_report", true, 1, 0, false},
			{"judge_receipt", false, 1, 1, false},
			{"judge_receipt", true, 1, 1, true},
		} {
			mode.Store("interruption")
			calls.Store(0)
			judges.Store(0)
			request["idempotency_key"] = randomToken()
			run = start(mustJSON(t, request))
			h.server.store = reportLostAck{db, tc.action, tc.commit}
			h.step(h.engine)
			h.server.store = db
			checkpoint := h.run(run)
			charge := checkpoint.Usage.Total()
			if charge == 0 || !tc.success && checkpoint.Verification["answer"].State != string(checkOpen) {
				t.Fatalf("missing charge or open intent %+v", tc)
			}
			h.engine = h.newEngine(randomToken())
			done = h.drive(run)
			if calls.Load() != tc.workers || judges.Load() != tc.judges || done.Usage.Total() < charge || tc.success != (done.Status == team.RunSucceeded) {
				t.Fatalf("takeover %+v status %s workers %d judges %d charge %d -> %d", tc, done.Status, calls.Load(), judges.Load(), charge, done.Usage.Total())
			}
			if !tc.success && (done.Status != team.RunFailed || done.Verification["answer"].State != string(checkUnknown) || !strings.Contains(mustJSON(t, h.allEvents(run)), "step.failed")) {
				t.Fatalf("unresolved intent not stopped %+v", tc)
			}
		}
		mode.Store("drain")
		calls.Store(0)
		judges.Store(0)
		request["idempotency_key"] = "drain"
		run = start(mustJSON(t, request))
		h.engine.scan(context.WithValue(drain, drainContextKey{}, context.Background()))
		h.engine.wg.Wait()
		if calls.Load() != 1 || judges.Load() != 0 || h.run(run).Verification["answer"].State != "working" {
			t.Fatal("shutdown did not record exactly the worker receipt")
		}
		h.engine = h.newEngine("after-drain")
		if h.drive(run).Status != team.RunSucceeded || calls.Load() != 1 || judges.Load() != 1 {
			t.Fatal("drained turn was repeated or not verified")
		}
		for _, m := range []string{"wrong", "lost", "unexpected", "oversize", "bad", "revoked"} {
			mode.Store(m)
			calls.Store(0)
			judges.Store(0)
			request["idempotency_key"] = m
			run = start(mustJSON(t, request))
			if m == "revoked" {
				if _, err := db.UpsertUserAccess(h.starter.Subject, api.UpsertUserAccessRequest{Role: auth.RoleAdmin, Disabled: true}, "admin"); err != nil {
					t.Fatal(err)
				}
			}
			done = h.drive(run)
			if m == "unexpected" || m == "oversize" {
				if done.Status != team.RunFailed || calls.Load() != 1 || judges.Load() != 0 {
					t.Fatalf("%s dispatched unsafe call", m)
				}
				continue
			}
			if done.Status != team.RunFailed || done.Report != "" || judges.Load() > 1 || m == "bad" && calls.Load() != 3 || m == "revoked" && calls.Load() != 0 || m != "bad" && m != "revoked" && (judges.Load() != 1 || calls.Load() != 1) {
				t.Fatalf("%s status=%s calls=%d judges=%d", m, done.Status, calls.Load(), judges.Load())
			}
		}
	})
}
