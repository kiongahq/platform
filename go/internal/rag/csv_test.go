package rag

import (
	"strings"
	"testing"
)

func indexed(t *testing.T, name, text string, settings Settings) []Chunk {
	t.Helper()
	chunks, err := Index(Source{ID: "s", Name: name, Text: text, Revision: 2}, settings)
	if err != nil {
		t.Fatal(err)
	}
	return chunks
}

func TestCSVRowsKeepTheirColumns(t *testing.T) {
	const table = "\uFEFFPlan,Monthly price,Note\r\nBasic,10,Email support. No phone.\r\nPremium,45,\"Phone, email\nand chat\"\r\nFormula,=1+1,\r\n"
	settings := Defaults()
	settings.ChunkSize, settings.Overlap = 16, 4
	chunks := indexed(t, "Plans.CSV", table, settings)
	got := []string{}
	for i, chunk := range chunks {
		if chunk.Chunk != i+1 || chunk.SourceID != "s" || chunk.Revision != 2 || len(chunk.Vector) == 0 {
			t.Fatalf("lost provenance: %+v", chunk)
		}
		got = append(got, chunk.Text)
	}
	want := "Plan: Basic; Monthly price: 10; Note: Email support. No phone.|Plan: Premium; Monthly price: 45; Note: Phone, email and chat\nPlan: Formula; Monthly price: =1+1"
	if strings.Join(got, "|") != want {
		t.Fatalf("got %q", got)
	}
	question := "What is the monthly price of the premium plan?"
	if answer := ExtractForQuestion(question, Retrieve(question, chunks, settings)[:1]); answer != "Plan: Premium; Monthly price: 45; Note: Phone, email and chat [1]" {
		t.Fatal(answer)
	}
	// A full stop inside a cell must not separate a value from its row.
	if answer := ExtractForQuestion("Is there phone support in Basic?", []Citation{chunks[0].Citation}); answer != chunks[0].Text+" [1]" {
		t.Fatal(answer)
	}
	if chunks = indexed(t, "plans.csv", "Plan;Price\nBasic;9,50\n", settings); chunks[0].Text != "Plan: Basic; Price: 9,50" {
		t.Fatal(chunks[0].Text)
	}
}

// A source that indexed as text before must never start to fail.
func TestIrregularCSVStaysPlainText(t *testing.T) {
	wide := strings.Repeat("x", 600)
	for name, text := range map[string]string{
		"uneven rows":     "a,b\n1,2,3",
		"broken quotes":   "a,b\n\"1,2",
		"no rows":         "plan,price",
		"repeated names":  "plan,plan\nx,y",
		"empty name":      "plan,\nx,y",
		"no header":       "10,20\n30,40",
		"repeated growth": wide + ",b" + strings.Repeat("\n1,2", 500),
	} {
		chunks := indexed(t, "data.csv", text, Defaults())
		if !strings.HasPrefix(chunks[0].Text, text[:min(5, len(text))]) {
			t.Errorf("%s: %q", name, chunks[0].Text)
		}
	}
	if chunks := indexed(t, "data.txt", "a,b\n1,2", Defaults()); chunks[0].Text != "a,b\n1,2" {
		t.Error("changed a text file")
	}
}
