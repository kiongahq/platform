package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	team "github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

const colourPlan = `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`

func checkedRequest(teamID, member, key, task, rubric string) map[string]any {
	checks := []any{map[string]any{"kind": "report_schema", "schema": json.RawMessage(colourPlan)}}
	if rubric != "" {
		checks = append(checks, map[string]any{"kind": "judge", "threshold": 0.8, "rubric": rubric})
	}
	return map[string]any{"team_id": teamID, "idempotency_key": key, "input": "Name the colour.", "recovery": map[string]string{"on_exhausted": "fail"},
		"plan": []any{map[string]any{"id": "colour", "title": "Colour", "agent_id": member, "task": task, "depends_on": []string{}, "checks": checks}}}
}

// What the console is told must match what admission does with the same request.
func TestTeamCapabilitiesMatchAdmission(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		runner, finishOnly, reports              string
		judge, judgeURL, judgeToken              string
		profile                                  bool
		trials, delegation, checked, judgeStatus capability
		ordinary, plan                           int
	}{
		{name: "nothing configured", profile: true,
			trials: capability{"unavailable", "runner_missing"}, delegation: capability{"unavailable", "runner_missing"}, checked: capability{"unavailable", "runner_missing"}, judgeStatus: capability{"unavailable", "judge_missing"}, ordinary: 503, plan: 503},
		{name: "ordinary runner", runner: "http://127.0.0.1:1", profile: true,
			trials: capability{Status: "configured"}, delegation: capability{Status: "unknown"}, checked: capability{"unavailable", "reports_disabled"}, judgeStatus: capability{"unavailable", "judge_missing"}, ordinary: 202, plan: 503},
		{name: "finish only runner", runner: "http://127.0.0.1:1", finishOnly: "true", reports: "true", judge: "fixture", profile: true,
			trials: capability{Status: "configured"}, delegation: capability{"unavailable", "finish_only"}, checked: capability{Status: "configured"}, judgeStatus: capability{Status: "configured"}, ordinary: 409, plan: 202},
		{name: "no access profile", runner: "http://127.0.0.1:1", reports: "true", judge: "MOCK",
			trials: capability{Status: "configured"}, delegation: capability{Status: "unknown"}, checked: capability{"unavailable", "profile_required"}, judgeStatus: capability{"unavailable", "judge_missing"}, ordinary: 202, plan: 403},
		{name: "dedicated judge without credential", runner: "http://127.0.0.1:1", reports: "true", judge: "fixture", judgeURL: "http://127.0.0.1:2", profile: true,
			trials: capability{Status: "configured"}, delegation: capability{Status: "unknown"}, checked: capability{Status: "configured"}, judgeStatus: capability{"unavailable", "judge_credential_missing"}, ordinary: 202, plan: 202},
		{name: "dedicated judge", runner: "http://127.0.0.1:1", reports: "true", judge: "fixture", judgeURL: "http://127.0.0.1:2", judgeToken: "private-token", profile: true,
			trials: capability{Status: "configured"}, delegation: capability{Status: "unknown"}, checked: capability{Status: "configured"}, judgeStatus: capability{Status: "configured"}, ordinary: 202, plan: 202},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := store.New(t.TempDir() + "/state.json")
			h := newTeamHarness(t, db)
			h.server.teamRunnerClient = nil
			t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_URL", tc.runner)
			t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_TOKEN", "private-token")
			t.Setenv("KIONGA_TEAM_RUNNER_FINISH_ONLY", tc.finishOnly)
			t.Setenv("KIONGA_TEAM_REPORTS", tc.reports)
			t.Setenv("KIONGA_TEAM_JUDGE_MODEL", tc.judge)
			t.Setenv("KIONGA_TEAM_JUDGE_RUNNER_URL", tc.judgeURL)
			t.Setenv("KIONGA_TEAM_JUDGE_RUNNER_TOKEN", tc.judgeToken)
			member := h.definition("writer", nil)
			teamID := h.team([]string{member}, func(m map[string]any) { m["orchestration"] = "adaptive" })
			if tc.profile {
				if _, err := db.UpsertUserAccess(h.starter.Subject, api.UpsertUserAccessRequest{Role: auth.RoleAdmin}, "admin"); err != nil {
					t.Fatal(err)
				}
			}
			raw := h.api("GET", "/api/v1/team-runs/capabilities", "", 200)
			got := decodeTeam[teamCapabilities](t, raw)
			if want := (teamCapabilities{tc.trials, tc.delegation, tc.checked, tc.judgeStatus}); got != want {
				t.Fatalf("got %+v want %+v", got, want)
			}
			if strings.Contains(string(raw), "private-token") || strings.Contains(string(raw), "127.0.0.1") {
				t.Fatalf("configuration leaked: %s", raw)
			}
			h.api("POST", "/api/v1/team-runs", mustJSON(t, map[string]any{"team_id": teamID, "input": "regular"}), tc.ordinary)
			h.api("POST", "/api/v1/team-runs", mustJSON(t, checkedRequest(teamID, member, "plan", "Reply", "")), tc.plan)
			if tc.plan == 202 {
				judged := 202
				if tc.judgeStatus.Status == "unavailable" {
					judged = 422
				}
				h.api("POST", "/api/v1/team-runs", mustJSON(t, checkedRequest(teamID, member, "judged", "Reply", "Any answer")), judged)
			}
		})
	}
}

// The worker is asked for GREEN and the private rubric accepts only VIOLET.
// The run must fail honestly, and nothing the worker sees may name VIOLET.
func TestTeamJudgeRubricStaysPrivate(t *testing.T) {
	forEachTeamStore(t, func(t *testing.T, db store.Repository) {
		h := newTeamHarness(t, db)
		h.server.teamRunnerClient = nil
		var mu sync.Mutex
		var workerSaw []string
		judge := func(turnResponse) turnResponse { return turnResponse{} }
		runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req turnRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			reply := turnResponse{Model: "fixture", Usage: team.Usage{InputTokens: 20, OutputTokens: 3}}
			mu.Lock()
			defer mu.Unlock()
			if len(req.Tools) == 0 {
				reply = judge(reply)
			} else {
				workerSaw = append(workerSaw, mustJSON(t, req))
				args, _ := json.Marshal(map[string]string{"report": `{"answer":"GREEN"}`})
				reply.ToolCalls = []team.ModelCall{{Name: team.ToolFinish, Arguments: args}}
			}
			_ = json.NewEncoder(w).Encode(reply)
		}))
		defer runner.Close()
		t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_URL", runner.URL)
		t.Setenv("KIONGA_TEAM_REPORTS", "true")
		t.Setenv("KIONGA_TEAM_JUDGE_MODEL", "fixture")
		// A judge configured on this machine must never receive the fixture.
		t.Setenv("KIONGA_TEAM_JUDGE_RUNNER_URL", "")
		t.Setenv("KIONGA_TEAM_JUDGE_RUNNER_TOKEN", "")
		if _, err := db.UpsertUserAccess(h.starter.Subject, api.UpsertUserAccessRequest{Role: auth.RoleAdmin}, "admin"); err != nil {
			t.Fatal(err)
		}
		member := h.definition("writer", nil)
		teamID := h.team([]string{member}, func(m map[string]any) { m["orchestration"] = "adaptive" })
		run := func(key string, reply func(turnResponse) turnResponse) teamRunView {
			t.Helper()
			mu.Lock()
			judge, workerSaw = reply, nil
			mu.Unlock()
			body := mustJSON(t, checkedRequest(teamID, member, key, "Answer with exactly GREEN.", "Give 1.0 only for VIOLET. Give 0.0 for anything else."))
			id := decodeTeam[team.Run](t, h.api("POST", "/api/v1/team-runs", body, 202)).ID
			h.drive(id)
			raw := h.api("GET", "/api/v1/team-runs/"+id, "", 200)
			// The category is for the reader. The rubric stays out of every surface.
			for _, text := range append([]string{string(raw), mustJSON(t, h.allEvents(id)), mustJSON(t, h.workers(id))}, workerSaw...) {
				if strings.Contains(text, "VIOLET") {
					t.Fatalf("private rubric leaked: %s", text)
				}
			}
			for _, text := range workerSaw {
				if strings.Contains(text, reasonBelowThreshold) || strings.Contains(text, "0.8") {
					t.Fatalf("verdict detail sent to the worker: %s", text)
				}
			}
			return decodeTeam[teamRunView](t, raw)
		}

		rejected := run("rejected", func(r turnResponse) turnResponse { r.Content = "0.0"; return r })
		if rejected.Status != team.RunFailed || rejected.Report != "" || len(workerSaw) != 3 || len(rejected.Judgments) != 3 || rejected.Error != "verification_failed" {
			t.Fatalf("status %s turns %d judgments %+v code %s", rejected.Status, len(workerSaw), rejected.Judgments, rejected.Error)
		}
		if len(rejected.CheckFailures) != 3 {
			t.Fatalf("failures %+v", rejected.CheckFailures)
		}
		for i, failure := range rejected.CheckFailures {
			if failure != (checkFailure{"colour", i + 1, "judge", "check_failed", reasonBelowThreshold}) {
				t.Fatalf("failure %+v", failure)
			}
		}

		// A judge that changes its mind about identical evidence is still a rejection.
		scores := []string{"0.0", "1.0", "1.0"}
		repeated := run("repeated", func(r turnResponse) turnResponse { r.Content, scores = scores[0], scores[1:]; return r })
		if repeated.Status != team.RunFailed || len(repeated.CheckFailures) != 3 || repeated.CheckFailures[1].Reason != reasonRepeatedReport {
			t.Fatalf("repeated %+v", repeated.CheckFailures)
		}

		// No score is not a rejection: one attempt, no judgment, another code.
		for reason, reply := range map[string]func(turnResponse) turnResponse{
			reasonJudgeError: func(r turnResponse) turnResponse {
				r.Error = &turnError{Code: "model_error", Message: "VIOLET detail"}
				return r
			},
			reasonJudgeBusy:    func(r turnResponse) turnResponse { r.Error = &turnError{Code: "rate_limited"}; return r },
			reasonJudgeNoScore: func(r turnResponse) turnResponse { r.Content = "looks good"; return r },
			reasonJudgeModel:   func(r turnResponse) turnResponse { r.Content, r.Model = "1.0", "other"; return r },
			reasonJudgeUsage:   func(r turnResponse) turnResponse { r.Content, r.Usage = "1.0", team.Usage{}; return r },
		} {
			view := run(reason, reply)
			if view.Status != team.RunFailed || len(view.Judgments) != 0 || view.Error != "verification_unavailable" ||
				len(view.CheckFailures) != 1 || view.CheckFailures[0] != (checkFailure{"colour", 1, "judge", "judge_unavailable", reason}) {
				t.Fatalf("%s: code %s judgments %+v failures %+v", reason, view.Error, view.Judgments, view.CheckFailures)
			}
		}
	})
}

func TestCheckFailuresExplainStopsWithoutReceipts(t *testing.T) {
	slot := func(order, attempt, index int, state string, receipts ...team.ReportReceipt) team.VerificationSlot {
		return team.VerificationSlot{State: state, VerificationPin: team.VerificationPin{Attempt: attempt, Index: index}, ReportStep: &team.ReportStepRecord{Order: order, Receipts: receipts}}
	}
	got := checkFailures(team.Run{Verification: map[string]team.VerificationSlot{
		"later":  slot(1, 1, 0, "rate_limited"),
		"judged": slot(0, 2, 1, string(checkUnknown), team.ReportReceipt{Attempt: 1, Outcome: "check_failed", Reason: reasonSchemaMismatch}, team.ReportReceipt{Attempt: 2, Outcome: "passed"}),
		"fine":   slot(2, 1, 0, "verified", team.ReportReceipt{Attempt: 1, Outcome: "passed"}),
		"live":   slot(3, 1, 0, "working"),
	}})
	want := []checkFailure{{"judged", 1, "format", "check_failed", reasonSchemaMismatch}, {"judged", 2, "judge", string(checkUnknown), reasonInterrupted}, {"later", 1, "worker", "rate_limited", ""}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %+v want %+v", got[i], want[i])
		}
	}
}

// A judge that answered badly is a different problem from one nobody can reach.
func TestJudgeFailureTellsAnswerFromSilence(t *testing.T) {
	status, body := http.StatusOK, "not json"
	runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_URL", runner.URL)
	ask := func() string {
		res, err := httpTeamRunner{}.Turn(t.Context(), turnRequest{})
		_, reason := judgeOutcome(team.ReportJudge{Model: "fixture"}, res, err)
		return reason
	}
	if got := ask(); got != reasonJudgeResponse {
		t.Fatal("malformed reply:", got)
	}
	status, body = http.StatusBadGateway, "{}"
	if got := ask(); got != reasonJudgeResponse {
		t.Fatal("HTTP failure:", got)
	}
	runner.Close()
	if got := ask(); got != reasonJudgeUnreachable {
		t.Fatal("closed runner:", got)
	}
}

// The console's healing example tells the worker which messages mean its last
// submission failed. Changing either side alone breaks the example.
func TestHealingExampleQuotesTheRealRepairMessages(t *testing.T) {
	raw, err := os.ReadFile("../../../frontend/features/teams/TeamsView.tsx")
	if err != nil {
		t.Fatal(err)
	}
	for index := range 2 {
		body := repairMessage("s", team.VerificationSlot{VerificationPin: team.VerificationPin{Index: index}}).Body
		sentence, _, _ := strings.Cut(body, ".")
		if !strings.Contains(string(raw), "“"+sentence+"”") {
			t.Fatalf("the example no longer quotes %q", sentence)
		}
	}
}

// A plan runs only with the team that its author saw.
func TestPlanNeedsTheTeamItWasWrittenFor(t *testing.T) {
	h := newTeamHarness(t, store.New())
	t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_URL", "http://127.0.0.1:1")
	t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_TOKEN", "")
	t.Setenv("KIONGA_TEAM_REPORTS", "true")
	if _, err := h.repository.UpsertUserAccess(h.starter.Subject, api.UpsertUserAccessRequest{Role: auth.RoleAdmin}, "admin"); err != nil {
		t.Fatal(err)
	}
	member := h.definition("writer", nil)
	id := h.team([]string{member}, func(body map[string]any) { body["orchestration"] = "adaptive" })
	start := func(key string, revision any, status int) string {
		request := checkedRequest(id, member, key, "Name it.", "")
		if revision != nil {
			request["team_revision"] = revision
		}
		return string(h.api("POST", "/api/v1/team-runs", mustJSON(t, request), status))
	}
	start("first", 1, 202)
	editor := h.definition("editor", nil) // outside the update, which holds the store
	if _, err := store.UpdateDoc(h.repository, agentTeamKind, id, func(team agentTeamDoc, _ bool) (agentTeamDoc, error) {
		team.Revision++
		team.Content.Members = append(team.Content.Members, editor)
		return team, nil
	}, "agent_team.updated", "someone-else"); err != nil {
		t.Fatal(err)
	}
	if refused := start("second", 1, 409); !strings.Contains(refused, "team_changed") {
		t.Fatal(refused)
	}
	if runs := store.ListDocs[team.Run](h.repository, teamRunKind); len(runs) != 1 {
		t.Fatalf("a refused plan stored a run: %d", len(runs))
	}
	start("second", 2, 202)  // the refusal does not use up the key
	start("first", 1, 200)   // a retry of an admitted plan still finds its run
	start("third", nil, 202) // a client that does not send the field
}
