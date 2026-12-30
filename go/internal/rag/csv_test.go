package rag

import (
	"fmt"
	"runtime"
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
	want := "Plan: Basic; Monthly price: 10; Note: Email support. No phone.|Plan: Premium; Monthly price: 45; Note: Phone, email and chat|Plan: Formula; Monthly price: =1+1; Note: (empty)"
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

func TestCSVSeparatorComesFromParsedRecords(t *testing.T) {
	for name, tc := range map[string][2]string{
		"line break in a name": {"\"Refund\npolicy\",Plan\nnever,Basic", "Refund policy: never; Plan: Basic"},
		"commas in a name":     {"\"Price, tax, fees\";Plan\n9;Basic", "Price, tax, fees: 9; Plan: Basic"},
		"semicolons in a name": {"\"a;b;c\",Plan\n9,Basic", "a;b;c: 9; Plan: Basic"},
		"regular commas too":   {"Price, EUR;Plan;Seats\n9,50;Basic;3", "Price, EUR: 9,50; Plan: Basic; Seats: 3"},
		"tabs":                 {"Plan\tNote\nBasic\ta, b; c", "Plan: Basic; Note: a, b; c"},
	} {
		if got := indexed(t, "a.csv", tc[0], Defaults())[0].Text; got != tc[1] {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestCSVKeepsEmptyColumnsFindable(t *testing.T) {
	chunks, note, err := IndexWithNote(Source{ID: "s", Name: "a.csv", Text: "Plan,Refund policy\nBasic,\n,\n"}, Defaults())
	if err != nil || note != "Indexed by row with column names. Rows: 1. Empty rows left out: 1." {
		t.Fatal(note, err)
	}
	question := "What is the refund policy?"
	if got := ExtractForQuestion(question, Retrieve(question, chunks, Defaults())); got != "Plan: Basic; Refund policy: (empty) [1]" {
		t.Fatal(got)
	}
}

// A source that indexed as text before must never start to fail.
func TestIrregularCSVStaysPlainText(t *testing.T) {
	wide := strings.Repeat("x", 600)
	for name, tc := range map[string]struct{ text, reason string }{
		"uneven rows":     {"a,b\n1,2,3", "the rows do not all have the same number of fields"},
		"broken quotes":   {"a,b\n\"1,2", "it is not valid CSV"},
		"no rows":         {"plan,price", "it has no rows below the first one"},
		"empty rows":      {"plan,price\n,\n", "all rows are empty"},
		"repeated names":  {"plan,plan\nx,y", "the first row does not hold a different name for each column"},
		"empty name":      {"plan,\nx,y", "the first row does not hold a different name for each column"},
		"no header":       {"10,20\n30,40", "the first row does not hold a different name for each column"},
		"repeated growth": {wide + ",b" + strings.Repeat("\n1,2", 500), "repeating the column names on every row makes it larger than 256 KiB"},
		"long row":        {"a,b\n1," + strings.Repeat("word ", 4000), "a row is longer than 16 KiB or the rows need more than 512 passages"},
	} {
		chunks, note, err := IndexWithNote(Source{Name: "data.csv", Text: tc.text}, Defaults())
		if err != nil {
			t.Fatal(name, err)
		}
		if !strings.HasPrefix(tc.text, chunks[0].Text) || note != "Indexed as plain text, without column names, because "+tc.reason+"." {
			t.Errorf("%s: %q %q", name, chunks[0].Text, note)
		}
	}
	if chunks := indexed(t, "data.txt", "a,b\n1,2", Defaults()); chunks[0].Text != "a,b\n1,2" {
		t.Error("changed a text file")
	}
}

// Long column names must not be copied for rows that are empty or do not fit.
func TestCSVMemory(t *testing.T) {
	long := strings.Repeat("x", 128<<10)
	// The rows are read: 60,000 are left out, or the reason is their size.
	want := map[string]string{"empty rows": "1 60000 ", "rows too long": "0 0 repeating the column names on every row makes it larger than 256 KiB"}
	for name, text := range map[string]string{
		"empty rows":    long + ",B" + strings.Repeat("\n,", 60000) + "\n1,2\n",
		"rows too long": long + ",B" + strings.Repeat("\n1,2", 30000) + "\n",
	} {
		if len(text) > maxSourceBytes {
			t.Fatalf("%s: the test file has %d bytes", name, len(text))
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		rows, blank, problem := csvRows(text)
		runtime.ReadMemStats(&after)
		if got := fmt.Sprint(len(rows), " ", blank, " ", problem); got != want[name] {
			t.Errorf("%s: %s", name, got)
		}
		used := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s: %d KiB allocated", name, used>>10)
		if used > 64<<20 {
			t.Errorf("%s: %d KiB allocated for a file of %d KiB", name, used>>10, len(text)>>10)
		}
	}
}

// The limit counts what is indexed: one line for each row, names repeated.
func TestCSVSizeLimitIsExact(t *testing.T) {
	for extra, want := range map[int]string{0: "", 1: "repeating the column names on every row makes it larger than 256 KiB"} {
		text := "A" + strings.Repeat("\n"+strings.Repeat("x", 1020), 255) + "\n" + strings.Repeat("x", 1020+extra)
		rows, _, problem := csvRows(text)
		if problem != want || problem == "" && len(strings.Join(rows, "\n"))+1 != maxSourceBytes {
			t.Errorf("%d bytes above the limit: %d rows, %q", extra, len(rows), problem)
		}
	}
	// Separators stand between cells only.
	cell := strings.Repeat("y", 507)
	if rows, _, problem := csvRows("A,B" + strings.Repeat("\n"+cell+","+cell+"y", 256)); problem != "" || len(strings.Join(rows, "\n"))+1 != maxSourceBytes {
		t.Error(problem)
	}
}
