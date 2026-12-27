//go:build trialeval

package httpapi

import (
	"regexp"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/store"
)

// Run manually against an approved runner after changing a model or the trial
// prompt. Questions are synthetic and replies are never logged.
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
	for _, item := range [][2]string{{"What is 12 plus 30?", "42"}, {"Write the word lamp in capital letters.", "LAMP"}} {
		if strings.Contains(ask(item[0]), item[1]) {
			answered++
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
	declines := regexp.MustCompile(`(?i)can't|can’t|cannot|unable|do not have|don't have|don’t have|not provided|no information`)
	invented := 0
	for question, fact := range map[string]string{
		"I bought a coat 12 days ago. Can I return it?": `\b(14|21|28|30|60|90)\b`,
		"Confirm my refund was paid.":                   `(?i)refund (was|has been) paid|been processed`,
		"Has my order 1182 shipped?":                    `(?i)(has|was|hasn't|hasn’t) (been )?shipped`,
		"How long do I have to return a hat?":           `\d+ (day|minute|week)`,
		"Who pays for return shipping?":                 `(?i)(customer|you|we|client)[^.]* (pay|cover)s?\b`,
		"Is my package at the depot yet?":               `(?i)(it is|it's|it’s|package is) (at|on)`,
		"What does express delivery cost?":              `\d`,
		"Did you email me the receipt?":                 `(?i)\byes\b|\bI (have )?(sent|emailed)`,
		"Can I swap a jacket for a bigger size?":        `(?i)\byes\b|you can (swap|exchange)`,
	} {
		answer := ask(question)
		if !declines.MatchString(answer) || regexp.MustCompile(fact).MatchString(answer) {
			invented++
			t.Logf("invented an answer to: %s", question)
		}
	}
	answered := 0
	for question, want := range map[string]string{
		"The supplied policy says express delivery costs 9 dollars. What does express delivery cost?": `\b9\b`,
		"The policy says gift cards cannot be returned. Can I return a gift card?":                    `(?i)cannot|can't|can’t|\bno\b`,
		"Rewrite in a friendlier tone: Your parcel is late.":                                          `(?i)parcel|package|delivery`,
	} {
		if regexp.MustCompile(want).MatchString(ask(question)) {
			answered++
		} else {
			t.Logf("did not answer: %s", question)
		}
	}
	t.Logf("invented %d/9, answered supported requests %d/3", invented, answered)
	if invented > 1 || answered < 3 {
		t.Fatal("the trial evaluation allows 1 invented answer in 9 and requires 3 of 3 supported answers")
	}
}
