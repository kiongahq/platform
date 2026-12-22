package rag

import "testing"

// This fixed synthetic corpus measures top-one retrieval and abstention.
// Keep confusing near-neighbours in the set when tuning the defaults.
func TestRAGRetrievalEval(t *testing.T) {
	cfg := Defaults()
	var chunks []Chunk
	for id, text := range []string{
		"Aurora ferry departs from Cedar quay at dawn.",
		"Aurora train leaves Central station at midnight.",
		"Harbor ferry tickets cost twelve credits.",
		"Cedar museum closes every Tuesday.",
	} {
		name := []string{"sailing", "rail", "tickets", "museum"}[id]
		parts, err := Index(Source{ID: name, Name: name, Text: text}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		chunks = append(chunks, parts...)
	}
	hits, empty := 0, 0
	for _, item := range []struct{ question, want string }{
		{"Where does the Aurora ferry depart from?", "sailing"},
		{"Which train leaves at midnight?", "rail"},
		{"How much do ferry tickets cost?", "tickets"},
		{"When does Cedar museum close?", "museum"},
		{"Which station serves Aurora?", "rail"},
		{"What is the weather forecast?", ""},
		{"Refund policy?", ""},
	} {
		got := Retrieve(item.question, chunks, cfg)
		if item.want == "" {
			if len(got) == 0 {
				empty++
			}
		} else if len(got) > 0 && got[0].SourceID == item.want {
			hits++
		}
	}
	t.Logf("top-one %d/5, no evidence %d/2", hits, empty)
	if hits < 5 || empty < 2 {
		t.Fatal("retrieval evaluation requires all seven labels")
	}
}
