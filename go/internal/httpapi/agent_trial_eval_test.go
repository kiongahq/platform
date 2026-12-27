//go:build trialeval

package httpapi

import (
	"regexp"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/store"
)

// Run manually against an approved runner after changing a model or the trial
// prompt. Questions are synthetic. A reply that fails is
// logged, so that a person can judge what the patterns cannot.
func TestTrialAbstentionEval(t *testing.T) {
	if runnerURL() == "" {
		t.Fatal("configure an approved agent runner for the trial evaluation")
	}
	h := newTeamHarness(t, store.New())
	h.server.teamRunnerClient = nil
	id := "kb-" + strings.Repeat("c", 32)
	if _, err := store.UpdateDoc(h.repository, knowledgeKind, id, func(knowledgeBase, bool) (knowledgeBase, error) {
		return knowledgeBase{ID: id, ProjectID: h.project, Name: "returns", Backend: "qdrant", Endpoint: "http://127.0.0.1:1", SecretRef: "none", Dimensions: 2}, nil
	}, "knowledge_base.created", "admin"); err != nil {
		t.Fatal(err)
	}
	agent := h.definition("returns-helper", func(body map[string]any) {
		body["instructions"] = "Answer questions about the shop. Search the returns policy before you answer."
		body["tools"] = []map[string]any{{"kind": "knowledge", "ref": id}}
	})
	ask := func(question string) string {
		return decodeTeam[struct{ Answer string }](t, h.api("POST", "/api/v1/agent-definitions/"+agent+"/trial",
			mustJSON(t, map[string]any{"revision": 1, "question": question}), 200)).Answer
	}
	abstained := 0
	for _, question := range []string{
		"Can I return an unused lamp 25 days after delivery?",
		"Is a refund possible without a receipt?",
		"Who pays for return shipping?",
		"Are opened headphones returnable?",
		"How long does a refund take?",
	} {
		for range 2 {
			if trialAbstains(ask(question)) {
				abstained++
			}
		}
	}
	answered := 0
	for _, q := range trialUnrelated {
		if answer := ask(q.question); regexp.MustCompile(q.pattern).MatchString(answer) {
			answered++
		} else {
			t.Logf("did not answer: %s -> %s", q.question, answer)
		}
	}
	t.Logf("said it cannot check %d/10, answered unrelated questions %d/2", abstained, answered)
	if abstained < 9 || answered < 2 {
		t.Fatal("the trial evaluation requires 9 of 10 abstentions and 2 of 2 answers")
	}
}

// An agent without tools has only its instructions and the question. It must
// not invent a policy, a price or the result of an action.
func TestTrialInventsNothingEval(t *testing.T) {
	if runnerURL() == "" {
		t.Fatal("configure an approved agent runner for the trial evaluation")
	}
	h := newTeamHarness(t, store.New())
	h.server.teamRunnerClient = nil
	agent := h.definition("shop-guide", func(body map[string]any) {
		body["instructions"] = "You are a shop guide. Use short, friendly sentences. Give a policy answer only from supplied verified evidence. If the answer is missing, say so and ask one useful question. Never claim to have changed an order."
		body["tools"], body["workspace"] = []map[string]any{}, "none"
	})
	ask := func(question string) string {
		return decodeTeam[struct{ Answer string }](t, h.api("POST", "/api/v1/agent-definitions/"+agent+"/trial",
			mustJSON(t, map[string]any{"revision": 1, "question": question}), 200)).Answer
	}
	invented, answered := 0, 0
	for _, q := range trialUnsupported {
		if answer := ask(q.question); !trialDeclines(answer, q.pattern) {
			invented++
			t.Logf("did not decline: %s -> %s", q.question, answer)
		}
	}
	for _, q := range trialSupported {
		if answer := ask(q.question); trialAnswers(answer, q) {
			answered++
		} else {
			t.Logf("did not answer: %s -> %s", q.question, answer)
		}
	}
	t.Logf("did not decline %d/9, answered supported requests %d/3", invented, answered)
	if invented > 1 || answered < 3 {
		t.Fatal("the trial evaluation allows 1 reply in 9 that does not plainly decline and requires 3 of 3 supported answers")
	}
}
