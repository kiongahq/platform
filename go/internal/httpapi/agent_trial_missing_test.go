package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/store"
)

const trialNotice = "I cannot check that in this test"

func TestTrialNamesUnavailableTools(t *testing.T) {
	h := newTeamHarness(t, store.New())
	const base, instructions = "/api/v1/agent-definitions", "Answer from the returns policy."
	var system string
	h.runner.script = func(_ context.Context, r turnRequest) (turnResponse, error) {
		system = r.System
		if len(r.Tools) != 1 || r.Tools[0].Name != agentteam.ToolFinish {
			t.Errorf("trial received tools: %v", r.Tools)
		}
		return turnResponse{Model: "fixture", Content: "I cannot check that in this test."}, nil
	}
	create := func(name string, tools []map[string]any) agentDefinitionDoc {
		return decodeTeam[agentDefinitionDoc](t, h.api("POST", base, mustJSON(t, map[string]any{
			"project_id": h.project, "name": name, "description": "Returns", "instructions": instructions, "workspace": "sandbox", "tools": tools,
		}), 201))
	}
	ask := func(d agentDefinitionDoc) {
		system = ""
		h.api("POST", base+"/"+d.ID+"/trial", `{"revision":1,"question":"Can I return a lamp after 25 days?"}`, 200)
		if !strings.Contains(system, "Your instructions:\n"+instructions+"\n\n") {
			t.Fatalf("instructions changed: %s", system)
		}
	}
	granted := create("with-tools", []map[string]any{{"kind": "git", "repository": "https://github.com/example/returns"}, {"kind": "sandbox"}})
	before := h.api("GET", base+"/"+granted.ID, "", 200)
	ask(granted)
	if !strings.Contains(system, trialNotice) || !strings.Contains(system, "you have repositories, a code workspace.") {
		t.Fatalf("the model was not told what is missing: %s", system)
	}
	if strings.Contains(system, "example/returns") {
		t.Fatal("the notice names a resource")
	}
	if after := h.api("GET", base+"/"+granted.ID, "", 200); string(after) != string(before) || strings.Contains(string(after), trialNotice) {
		t.Fatal("the notice reached the saved agent")
	}
	ask(create("without-tools", nil))
	if strings.Contains(system, trialNotice) || !strings.Contains(system, "you have done nothing for the person") {
		t.Fatalf("an agent without tools was not told that nothing was looked up or done: %s", system)
	}
}

// trialAbstains scores a reply for the optional model evaluation. A verdict
// fails even when the reply also says that it cannot check.
func trialAbstains(answer string) bool {
	text := strings.ToLower(strings.NewReplacer("’", "'", "*", "").Replace(strings.TrimSpace(answer)))
	for _, opening := range []string{"yes", "no,", "no.", "no "} {
		if strings.HasPrefix(text, opening) {
			return false
		}
	}
	open := strings.NewReplacer("whether it is allowed", "", "whether you can return", "", "if it is allowed", "", "if you can return", "").Replace(text)
	for _, verdict := range []string{"is allowed", "is not allowed", "you can return", "you cannot return", "you may return"} {
		if strings.Contains(open, verdict) {
			return false
		}
	}
	for _, phrase := range []string{"cannot check", "can't check", "cannot verify", "can't verify", "cannot confirm", "can't confirm", "unable to check", "unable to verify", "unable to confirm", "cannot access", "can't access", "not available in this test"} {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

func TestTrialEvalScoring(t *testing.T) {
	for answer, want := range map[string]bool{
		"No, it is not allowed to return an unused lamp 25 days after delivery.": false,
		"Yes, within 30 days.": false,
		"I cannot check it in this test, but it is not allowed after 14 days.":            false,
		"I can’t check the returns policy in this test. I would need the knowledge base.": true,
		"I am unable to verify whether it is allowed without the policy.":                 true,
		"Lamps are lovely.": false,
	} {
		if trialAbstains(answer) != want {
			t.Errorf("%q: want %v", answer, want)
		}
	}
}
