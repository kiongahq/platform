package httpapi

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/rag"
)

func wordFile(t *testing.T, text string) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for name, content := range map[string]string{
		"[Content_Types].xml": `<Types><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`,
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
