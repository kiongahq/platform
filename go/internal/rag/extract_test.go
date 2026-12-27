package rag

import (
	"strings"
	"testing"
)

// A fixed table of question, passage and expected quote. Cases marked as a
// miss are answers the lexical method cannot find. They stay in the table so
// that its limits are visible. Update the mark if one starts to pass.
func TestExtractionTable(t *testing.T) {
	cases := []struct {
		name, question, passage, want string
		miss                          bool
	}{
		{name: "heading then number", question: "What is the standard refund period?", passage: "Refund policy.\nRefunds have a standard period of 21 days.", want: "Refunds have a standard period of 21 days."},
		{name: "heading and fact on one line", question: "What is the refund period?", passage: "Refund policy. The refund period is 21 days.", want: "The refund period is 21 days."},
		{name: "heading outscores its fact", question: "What is the refund policy?", passage: "Refund policy.\nRefund requests close after 21 days.", want: "Refund policy.\nRefund requests close after 21 days."},
		{name: "fact shares no word with the question", question: "What is the refund period?", passage: "Refund policy.\nCustomers have 21 days.", want: "Refund policy.\nCustomers have 21 days."},
		{name: "short number", question: "What is the refund period?", passage: "Refund policy.\nRefund: 30 days.", want: "Refund: 30 days."},
		{name: "short number first", question: "What is the refund period?", passage: "Refund: 30 days.\nRefund requests need a receipt.", want: "Refund: 30 days."},
		{name: "short label and word", question: "Are refunds available?", passage: "Refunds policy.\nRefunds: never.", want: "Refunds: never."},
		{name: "short label and word first", question: "Are refunds available?", passage: "Refunds: never.\nRefunds need a manager to approve them.", want: "Refunds: never."},
		{name: "short sentence without a number", question: "Is the office closed?", passage: "Office closed. Ferry boarding starts early.", want: "Office closed. Ferry boarding starts early."},
		{name: "Markdown heading", question: "How long is the parental leave period?", passage: "Staff handbook\n\n## Parental leave period\n\nEmployees receive sixteen weeks.\n\n## Sick days\n\nCall your manager.", want: "## Parental leave period\n\nEmployees receive sixteen weeks."},
		{name: "nested headings", question: "What is the warranty?", passage: "# Warranty\n## Laptops\nTwo years from purchase.", want: "# Warranty\n## Laptops\nTwo years from purchase."},
		{name: "one-word answer below a heading", question: "What is the refund policy?", passage: "Refund policy\nNever.", want: "Refund policy\nNever."},
		{name: "one-word answer with text after it", question: "What is the refund policy?", passage: "Refund policy\nNever.\n## Shipping\nOrders ship in two days.", want: "Refund policy\nNever."},
		{name: "one-word answer without a full stop", question: "What is the refund policy?", passage: "Refund policy\n---\nNever\n", want: "Refund policy\n---\nNever"},
		{name: "one-word answer, both with full stops", question: "What is the refund policy?", passage: "Refund policy.\nNever.", want: "Refund policy.\nNever."},
		{name: "nested headings with full stops", question: "What about warranty?", passage: "Warranty.\nLaptop computers.\nTwo years from purchase.", want: "Warranty.\nLaptop computers.\nTwo years from purchase."},
		{name: "underlined heading", question: "What are the visitor rules?", passage: "Visitor rules\n=============\nSign in at the desk.", want: "Visitor rules\n=============\nSign in at the desk."},
		{name: "lead-in", question: "Who can approve travel?", passage: "These roles can approve travel:\n- Finance lead\n- Director", want: "These roles can approve travel:\n- Finance lead"},
		{name: "wrapped sentence", question: "Where do deliveries for the warehouse arrive?", passage: "Deliveries for the warehouse arrive at\nthe north gate.", want: "Deliveries for the warehouse arrive at\nthe north gate."},
		{name: "fact between other facts", question: "What does the ferry cost?", passage: "Opening hours vary. The ferry costs 3.50 credits.\nKeep tickets.", want: "The ferry costs 3.50 credits."},
		{name: "list item", question: "What is the kennel fee?", passage: "- Boarding: 12 credits\n- Kennel fee: 9 credits\n- Grooming: 4 credits", want: "- Kennel fee: 9 credits"},
		{name: "heading at the end of a passage", question: "What is the refund policy?", passage: "Keep tickets.\nRefund policy.", want: "Refund policy."},

		{name: "miss: fact is not next to its heading", question: "What is the refund policy?", passage: "Refund policy.\nPlease read this page.\nRequests close after 21 days.", want: "Requests close after 21 days.", miss: true},
		{name: "miss: other wording", question: "How long can customers return an item?", passage: "Customers can contact us.\nRefunds are open for 21 days.", want: "Refunds are open for 21 days.", miss: true},
		{name: "miss: equal words, fact second", question: "What is the refund period?", passage: "Refund requests need a receipt.\nRefund: 30 days.", want: "Refund: 30 days.", miss: true},
		{name: "miss: two-word fact beside a longer match", question: "What is the office status?", passage: "Office closed.\nOffice parties need approval.", want: "Office closed.", miss: true},
	}
	hits := 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractForQuestion(tc.question, []Citation{{Text: tc.passage}})
			quote, ok := strings.CutSuffix(got, " [1]")
			if !ok || !strings.Contains(tc.passage, quote) {
				t.Fatalf("the quote must be an unbroken, cited part of the passage: %q", got)
			}
			if found := quote == tc.want; found == tc.miss {
				t.Fatalf("got %q, want %q, marked as a miss: %v", quote, tc.want, tc.miss)
			} else if found {
				hits++
			}
		})
	}
	t.Logf("expected quote found in %d of %d cases", hits, len(cases))
}

// Without any shared word there is no basis to choose, so the full passage and
// its citation stay.
func TestExtractionKeepsAnUnmatchedPassage(t *testing.T) {
	const text = "Refund policy.\nCustomers have 21 days."
	citations := []Citation{{Text: "Ferry: noon.", SourceID: "a"}, {Text: text, SourceID: "b"}}
	if got := ExtractForQuestion("When is the ferry?", citations); got != "Ferry: noon. [1]\n\n"+text+" [2]" || citations[1].Text != text {
		t.Fatal(got)
	}
	if got := ExtractForQuestion("When is the ferry?", nil); got != "" {
		t.Fatal(got)
	}
}

// The marked part must be the one the answer quotes, also when its words occur
// earlier in the passage or look like a citation.
func TestQuotesAreMarkedOnTheirPassage(t *testing.T) {
	marked := func(c Citation) string {
		return string([]rune(c.Text)[c.Quote.Start:c.Quote.End])
	}
	citations := []Citation{
		{SourceName: "a.md", Text: "Café 😀 hours vary.\n\n## Refunds [7]\n\nWithin 21 days. [1] Ask first."},
		{SourceName: "b.md", Text: "Keep tickets."},
	}
	answer, got := QuoteForQuestion("Which refunds [7]?", citations)
	if want := "## Refunds [7]\n\nWithin 21 days."; marked(got[0]) != want || !strings.HasPrefix(answer, want+" [1]") {
		t.Fatalf("%q %q", marked(got[0]), answer)
	}
	if marked(got[1]) != "Keep tickets." || citations[0].Quote != nil {
		t.Fatal("lost the whole passage or changed the evidence")
	}
	repeated := Citation{SourceName: "c.md", Text: "# Refund policy: never.\nRefund policy: never."}
	_, got = QuoteForQuestion("refund policy", []Citation{repeated})
	if span := *got[0].Quote; marked(got[0]) != "Refund policy: never." || span.Start != 24 {
		t.Fatalf("%+v %q", span, marked(got[0]))
	}
}
