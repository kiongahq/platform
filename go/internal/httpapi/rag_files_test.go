package httpapi

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/rag"
)

func wordFile(t *testing.T, text string) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for name, content := range map[string]string{
		"[Content_Types].xml": `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`,
		"word/document.xml":   `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>` + text + `</w:t></w:r></w:p></w:body></w:document>`,
	} {
		part, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestRAGWordAndCSVSources(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "langflow")
	base := decodeBody[knowledgeSummary](t, f.user("POST", ragPath+"/bases", fmt.Sprintf(`{"name":"files","project_id":%q}`, f.p1))).ID
	path := ragPath + "/" + decodeBody[ragSummary](t, f.user("POST", ragPath, fmt.Sprintf(`{"name":"files","project_id":%q,"knowledge_base_ids":[%q]}`, f.p1, base))).ID
	add := func(name string, body map[string]any, status int) ragSummary {
		t.Helper()
		body["name"], body["knowledge_base_id"] = name, base
		res := f.user("POST", path+"/sources", ragJSON(t, body))
		expectStatus(t, res, status, name)
		return decodeBody[ragSummary](t, res)
	}
	ask := func(question string) string {
		return f.user("POST", path+"/query", ragJSON(t, map[string]string{"question": question})).Body.String()
	}
	v := add("Refunds.docx", map[string]any{"file": wordFile(t, "Refunds take 21 days.")}, 201)
	add("plans.csv", map[string]any{"text": "Plan,Price\nBasic,10\nPremium,45"}, 201)
	if got := ask("How long do refunds take?"); !strings.Contains(got, `"answer":"Refunds take 21 days. [1]"`) || !strings.Contains(got, "Refunds.docx") {
		t.Fatal(got)
	}
	if got := ask("What is the premium price?"); !strings.Contains(got, `"answer":"Plan: Premium; Price: 45 [1]"`) {
		t.Fatal(got)
	}
	// Refused files leave the saved revision and its answers alone.
	source := path + "/sources/" + v.Sources[0]["id"].(string)
	expectStatus(t, f.user("PUT", source, ragJSON(t, map[string]any{"name": "Refunds.docx", "file": []byte("%PDF-1.7"), "revision": 1})), 422, "not a Word file")
	add("report.pdf", map[string]any{"file": []byte("%PDF-1.7")}, 422)
	add("both.docx", map[string]any{"file": wordFile(t, "a"), "text": "b"}, 422)
	add("big.docx", map[string]any{"file": make([]byte, rag.MaxDocxBytes+1)}, 422)
	add("huge.docx", map[string]any{"file": make([]byte, rag.MaxDocxBytes+64<<10)}, 400)
	if got := ask("How long do refunds take?"); !strings.Contains(got, "21 days") {
		t.Fatal(got)
	}
	// Reindexing works from the stored text, without the file.
	expectStatus(t, f.user("PUT", source, ragJSON(t, map[string]any{"name": "Refunds.docx", "file": wordFile(t, "Refunds take 30 days."), "revision": 1})), 200, "replace")
	expectStatus(t, f.user("POST", path+"/reindex", "{}"), 200, "reindex")
	if got := ask("How long do refunds take?"); !strings.Contains(got, "30 days") || strings.Contains(got, "21 days") {
		t.Fatal(got)
	}
}

func TestRAGQueryMarksQuotesAndExplainsCSV(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "langflow")
	base := decodeBody[knowledgeSummary](t, f.user("POST", ragPath+"/bases", fmt.Sprintf(`{"name":"files","project_id":%q}`, f.p1))).ID
	path := ragPath + "/" + decodeBody[ragSummary](t, f.user("POST", ragPath, fmt.Sprintf(`{"name":"files","project_id":%q,"knowledge_base_ids":[%q]}`, f.p1, base))).ID
	add := func(name, text string) {
		t.Helper()
		expectStatus(t, f.user("POST", path+"/sources", ragJSON(t, map[string]any{"name": name, "text": text, "knowledge_base_id": base})), 201, name)
	}
	add("rows.csv", "Plan,Seats\nBasic,")
	add("text.csv", "a,b\n1,2,3")
	add("rules.md", "Café notes.\n\n## Refunds [7]\n\nWithin 21 days. [1]")
	// The notes are read back from the store, not only from the reply.
	notes := map[any]any{}
	for _, source := range decodeBody[ragSummary](t, f.user("GET", path, "")).Sources {
		notes[source["name"]] = source["note"]
	}
	if notes["rows.csv"] != "Indexed by row with column names. Rows: 1." || notes["rules.md"] != "" ||
		notes["text.csv"] != "Indexed as plain text, without column names, because the rows do not all have the same number of fields." {
		t.Fatal(notes)
	}
	type reply struct{ Citations []rag.Citation }
	ask := func() []rag.Citation {
		t.Helper()
		res := f.user("POST", path+"/query", `{"question":"refunds"}`)
		expectStatus(t, res, 200, "query")
		return decodeBody[reply](t, res).Citations
	}
	got := ask()
	if len(got) != 1 || got[0].Quote == nil || *got[0].Quote != (rag.Span{Start: 13, End: 44}) {
		t.Fatalf("%+v", got)
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"passage\":1,\"quote\":\"Within 21 days.\"}"}}]}`)
	}))
	defer model.Close()
	configureRAGTestModel(t, model.URL+"/v1")
	d := decodeBody[ragSummary](t, f.user("GET", path, ""))
	d.Settings.Mode = "model"
	expectStatus(t, f.user("PUT", path, ragJSON(t, d.ragConfig)), 200, "model mode")
	if got = ask(); len(got) != 1 || got[0].Quote == nil || *got[0].Quote != (rag.Span{Start: 29, End: 44}) {
		t.Fatalf("model: %+v", got)
	}
}

func TestRAGReadsFewWordFilesAtOnce(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "langflow")
	base := decodeBody[knowledgeSummary](t, f.user("POST", ragPath+"/bases", fmt.Sprintf(`{"name":"files","project_id":%q}`, f.p1))).ID
	path := ragPath + "/" + decodeBody[ragSummary](t, f.user("POST", ragPath, fmt.Sprintf(`{"name":"files","project_id":%q,"knowledge_base_ids":[%q]}`, f.p1, base))).ID
	send := func(file []byte) *httptest.ResponseRecorder {
		return f.user("POST", path+"/sources", ragJSON(t, map[string]any{"name": "a.docx", "file": file, "knowledge_base_id": base}))
	}
	if cap(wordSlots) != 2 {
		t.Fatalf("%d Word files can be read at once, the memory budget is for 2", cap(wordSlots))
	}
	// One place is taken: the second is free for a file. Both taken: refused.
	take := func() {
		t.Helper()
		select {
		case wordSlots <- struct{}{}:
		case <-time.After(5 * time.Second):
			t.Fatal("a finished read kept its place")
		}
	}
	take()
	expectStatus(t, send(wordFile(t, "Returns")), 201, "second place")
	take()
	res := send(wordFile(t, "Refunds"))
	<-wordSlots
	<-wordSlots
	if res.Code != 503 || res.Header().Get("Retry-After") != "2" || !strings.Contains(res.Body.String(), "Wait a few seconds and try again.") {
		t.Fatal(res.Code, res.Header(), res.Body)
	}
	// Simultaneous requests read a file, wait their turn or lose the revision
	// race. A refused file gives its place back.
	good, bad := wordFile(t, "Refunds"), []byte("%PDF-1.7")
	type answer struct {
		good bool
		code int
	}
	codes := make(chan answer, 14) // the seven good files fit beside the first of eight sources
	var group sync.WaitGroup
	for i := range cap(codes) {
		group.Add(1)
		go func() {
			defer group.Done()
			if i%2 == 0 {
				codes <- answer{true, send(good).Code}
			} else {
				codes <- answer{false, send(bad).Code}
			}
		}()
	}
	group.Wait()
	close(codes)
	accepted := 0
	for got := range codes {
		if got.code == 201 {
			accepted++
		}
		// Only the file decides between 201 or 409, and 422.
		if got.code != 503 && (got.good && got.code != 201 && got.code != 409 || !got.good && got.code != 422) {
			t.Errorf("%+v", got)
		}
	}
	if len(wordSlots) != 0 {
		t.Fatal("a finished read kept its place")
	}
	// The damaged files may have held both places all the time.
	if accepted == 0 {
		expectStatus(t, send(good), 201, "after the others")
	}
	expectStatus(t, f.user("POST", path+"/reindex", "{}"), 200, "still works")
}
