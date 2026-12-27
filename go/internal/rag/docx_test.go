package rag

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const docxTypes = `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/word/document.xml" ContentType="` + docxMain + `"/></Types>`

func docxBytes(t *testing.T, parts ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for i := 0; i < len(parts); i += 2 {
		file, err := archive.Create(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err = file.Write([]byte(parts[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func docxWith(t *testing.T, body string) []byte {
	return docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", docxDocument(body))
}

func docxDocument(body string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><w:body>` + body + `</w:body></w:document>`
}

func docxParagraph(text string) string { return "<w:p><w:r><w:t>" + text + "</w:t></w:r></w:p>" }

func TestDocxText(t *testing.T) {
	cell := func(body string) string { return "<w:tc>" + body + "</w:tc>" }
	raw := docxBytes(t, "[Content_Types].xml", docxTypes, "word/header1.xml", "hidden header", "word/media/image1.png", "\x89PNG",
		"word/document.xml", docxDocument(docxParagraph("Refund policy")+
			`<w:p><w:r><w:t xml:space="preserve">Customers have </w:t></w:r><w:del><w:r><w:t>14</w:t><w:delText>14</w:delText></w:r></w:del><w:ins><w:r><w:t>21</w:t></w:r></w:ins><w:r><w:t xml:space="preserve"> days &amp; free returns.</w:t><w:br/><w:t>Keep</w:t><w:tab/><w:t>receipts.</w:t><w:instrText>HYPERLINK</w:instrText></w:r></w:p>`+
			"<w:tbl><w:tr>"+cell(docxParagraph("Plan"))+cell(docxParagraph("Price"))+"</w:tr><w:tr>"+cell(docxParagraph("Basic")+docxParagraph("yearly"))+cell(docxParagraph("10"))+"</w:tr></w:tbl>"+
			`<mc:AlternateContent><mc:Choice>`+docxParagraph("Box")+`</mc:Choice><mc:Fallback>`+docxParagraph("Box")+`</mc:Fallback></mc:AlternateContent><a:p><a:t>chart label</a:t></a:p>`))
	got, err := DocxText(raw)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(got, "\n")
	for i := range lines {
		lines[i] = strings.Join(strings.Fields(lines[i]), " ")
	}
	want := "Refund policy\nCustomers have 21 days & free returns.\nKeep receipts.\nPlan | Price\nBasic yearly | 10\nBox"
	if strings.Join(lines, "\n") != want {
		t.Fatalf("got %q", lines)
	}
	chunks := indexed(t, "Refunds.docx", got, Defaults())
	if answer := ExtractForQuestion("What is the refund policy?", []Citation{chunks[0].Citation}); answer != "Refund policy\nCustomers have 21 days & free returns. [1]" {
		t.Fatal(answer)
	}
}

func TestDocxLimits(t *testing.T) {
	many := []string{"[Content_Types].xml", docxTypes, "word/document.xml", docxDocument(docxParagraph("x"))}
	for i := range maxDocxEntries {
		many = append(many, fmt.Sprintf("word/media/%d", i), "")
	}
	// Varied words, so that the text limit applies before the expansion limit.
	var long strings.Builder
	for i := range maxSourceBytes / 6 {
		long.WriteString(docxParagraph(fmt.Sprintf("%x", uint32(i)*2654435761)))
	}
	macro := strings.Replace(docxTypes, docxMain, "application/vnd.ms-word.document.macroEnabled.main+xml", 1)
	for name, tc := range map[string]struct {
		raw  []byte
		want error
	}{
		"file size":           {make([]byte, MaxDocxBytes+1), errDocxLimit},
		"entries":             {docxBytes(t, many...), errDocxLimit},
		"expansion":           {docxWith(t, docxParagraph("x")+strings.Repeat(" ", 4<<20)), errDocxLimit},
		"depth":               {docxWith(t, strings.Repeat("<w:p>", maxDocxDepth)+strings.Repeat("</w:p>", maxDocxDepth)), errDocxLimit},
		"text":                {docxWith(t, long.String()), errDocxLimit},
		"not a zip":           {[]byte("%PDF-1.7"), errDocx},
		"empty":               {nil, errDocx},
		"no parts":            {docxBytes(t, "a.txt", "x"), errDocx},
		"macros":              {docxBytes(t, "[Content_Types].xml", macro, "word/document.xml", docxDocument(docxParagraph("x"))), errDocx},
		"missing body":        {docxBytes(t, "[Content_Types].xml", docxTypes), errDocx},
		"two bodies":          {docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", docxDocument(""), "word/document.xml", docxDocument("")), errDocx},
		"broken XML":          {docxWith(t, "<w:p>"), errDocx},
		"plain document type": {docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", "<!DOCTYPE document>"+strings.TrimPrefix(docxDocument(docxParagraph("x")), `<?xml version="1.0" encoding="UTF-8"?>`)), errDocx},
		"external entity":     {docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", `<!DOCTYPE d [<!ENTITY x SYSTEM "file:///etc/passwd">]><d>&x;</d>`), errDocx},
	} {
		if text, err := DocxText(tc.raw); !errors.Is(err, tc.want) || text != "" {
			t.Errorf("%s: %q %v", name, text, err)
		}
	}
	if text, err := DocxText(docxWith(t, "<w:p/>")); err == nil || text != "" {
		t.Error("accepted a document without text")
	}
}
