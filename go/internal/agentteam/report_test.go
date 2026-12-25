package agentteam

import (
	"strings"
	"testing"
)

func TestReportCheck(t *testing.T) {
	const spec = `{"type":"object","properties":{"answer":{"type":"string"},"count":{"type":"integer"},"ok":{"type":"boolean"},"ratio":{"type":"number"}},"required":["answer","count"],"additionalProperties":false}`
	check, err := NewReportCheck([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		input string
		pass  bool
	}{
		{`{"answer":"yes","count":2,"ratio":0.5,"ok":true}`, true},
		{`{"answer":"","count":1.20e1}`, true},
		{`{"answer":"","count":0.000}`, true},
		{`{"answer":"","count":0.1}`, false},
		{`{"answer":"","count":9007199254740992.1}`, false},
		{`{"answer":"","count":1e-1000000000}`, false},
		{`{"answer":"","count":1,"ok":"true"}`, false},
		{`{"answer":null,"count":0}`, false},
		{`{"answer":"yes","count":1,"unknown":true}`, false},
		{`{"answer":"yes","count":1,"count":2}`, false},
		{`{"answer":"yes"}`, false},
		{`{"answer":"yes","count":1}{}`, false},
		{`{"answer":"yes","count":1,"ratio":[]}`, false},
		{`{"answer":"` + strings.Repeat("a", 65536) + `","count":1}`, false},
	} {
		if check.Pass([]byte(tc.input)) != tc.pass {
			t.Errorf("unexpected decision on %.80s", tc.input)
		}
	}
	if (ReportCheck{}).Pass([]byte("{}")) {
		t.Fatal("zero value passed")
	}
	for _, bad := range []string{
		strings.Replace(spec, "false", "true", 1),
		strings.Replace(spec, `"required"`, `"Required"`, 1),
		strings.Replace(spec, `"integer"`, `"any"`, 1),
		strings.Replace(spec, `"type":"integer"`, `"type":"integer","$ref":"https://invalid.example"`, 1),
		strings.Replace(spec, `"count"]`, `"missing"]`, 1),
		strings.Replace(spec, `"count"]`, `"answer"]`, 1),
		strings.Replace(spec, `"answer":`, `"answer":{"type":"string"},"answer":`, 1),
		spec + "{}",
	} {
		if _, err := NewReportCheck([]byte(bad)); err == nil {
			t.Fatal("invalid schema admitted")
		}
	}
}

func TestFinishReportEnvelope(t *testing.T) {
	for _, raw := range []string{`{}`, `{"report":"ok","report":"other"}`, `{"report":"ok","extra":true}`, `{"report":42}`, `{"report":"ok"} {}`, `{"report":"` + strings.Repeat("a", 65537) + `"}`} {
		if _, ok := FinishReport([]byte(raw)); ok {
			t.Fatal("accepted bad envelope")
		}
	}
	if s, ok := FinishReport([]byte(`{"report":"` + strings.Repeat(`\u0061`, 65536) + `"}`)); !ok || len(s) != 65536 {
		t.Fatal("rejected boundary")
	}
}
