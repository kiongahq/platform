package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kiongahq/platform/internal/rag"
)

// The console tells "nothing passed the minimum score" from "the passages do
// not answer the question" by whether an unanswered reply lists passages.
func TestRAGUnansweredReplyKeepsItsPassages(t *testing.T) {
	f := newIAMFixture(t)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"passage\":0,\"quote\":\"\"}"}}]}`)
	}))
	defer model.Close()
	configureRAGTestModel(t, model.URL+"/v1")
	base := decodeBody[knowledgeSummary](t, f.admin("POST", ragPath+"/bases", fmt.Sprintf(`{"name":"b","project_id":%q}`, f.p1))).ID
	path := ragPath + "/" + decodeBody[ragSummary](t, f.admin("POST", ragPath, fmt.Sprintf(`{"name":"r","project_id":%q,"knowledge_base_ids":[%q],"settings":{"mode":"model"}}`, f.p1, base))).ID
	expectStatus(t, f.admin("POST", path+"/sources", fmt.Sprintf(`{"name":"harbor.md","knowledge_base_id":%q,"text":"Harbor returns take 21 days."}`, base)), 201, "source")
	for question, want := range map[string]int{"Who runs the harbor?": 1, "volcano": 0} {
		res := f.admin("POST", path+"/query", ragJSON(t, map[string]string{"question": question}))
		expectStatus(t, res, 200, question)
		got := decodeBody[struct {
			Status, Answer string
			Citations      []rag.Citation
		}](t, res)
		if got.Status != "no_evidence" || got.Answer != "" || len(got.Citations) != want {
			t.Errorf("%s: %+v", question, got)
		}
	}
}
