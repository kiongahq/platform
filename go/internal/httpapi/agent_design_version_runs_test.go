package httpapi

import (
	"fmt"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
)

func (s *studio) keepRun(run designRun) {
	s.t.Helper()
	if _, err := store.UpdateDoc(s.repo, designRunKind, run.ID, func(designRun, bool) (designRun, error) { return run, nil }, "", "test"); err != nil {
		s.t.Fatal(err)
	}
}

// A run of a published version appears beside the runs of the draft, and says
// which version it used. The runs of an evaluation stay in its report.
func TestRunsOfAPublishedVersionAreListed(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	path := "/api/v1/agent-designs/" + design.ID
	version := decodeInto[agentVersion](t, s.do("POST", path+"/publish", `{"revision":1}`))
	draft := decodeInto[designRun](t, s.do("POST", path+"/runs", `{"input":"draft"}`))
	s.waitRun(design.ID, draft.ID)
	published := decodeInto[designRun](t, s.do("POST", "/api/v1/agent-versions/"+version.ID+"/runs", `{"input":"published"}`))
	s.waitRun(design.ID, published.ID)
	s.keepRun(designRun{ID: "agr-evaluation", DesignID: design.ID, Mode: "evaluation", Status: "succeeded", CreatedAt: time.Now()})

	list := decodeInto[struct{ Items []designRun }](t, s.do("GET", path+"/runs", ""))
	versions := map[string]string{}
	for _, run := range list.Items {
		versions[run.ID] = run.VersionID
	}
	if len(versions) != 2 || versions[published.ID] != version.ID {
		t.Fatalf("listed runs and their versions: %v", versions)
	}
	if of, listed := versions[draft.ID]; !listed || of != "" {
		t.Fatalf("the draft run: listed %v, version %q", listed, of)
	}
}

// Runs of a version count towards the same limit as runs of the draft, so
// neither kind can fill the store.
func TestRunsOfAPublishedVersionArePruned(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	version := decodeInto[agentVersion](t, s.do("POST", "/api/v1/agent-designs/"+design.ID+"/publish", `{"revision":1}`))
	for index := range maxRunsPerDesign {
		mode := []string{"version", "playground"}[index%2]
		s.keepRun(designRun{ID: fmt.Sprintf("agr-old-%02d", index), DesignID: design.ID, Mode: mode, Status: "succeeded",
			CreatedAt: time.Now().Add(time.Duration(index-100) * time.Minute)})
	}
	run := decodeInto[designRun](t, s.do("POST", "/api/v1/agent-versions/"+version.ID+"/runs", `{"input":"one more"}`))
	s.waitRun(design.ID, run.ID)
	kept := map[string]bool{}
	for _, item := range store.ListDocs[designRun](s.repo, designRunKind) {
		kept[item.ID] = true
	}
	if len(kept) != maxRunsPerDesign || kept["agr-old-00"] || !kept["agr-old-01"] || !kept[run.ID] {
		t.Fatalf("%d runs kept, oldest kept %v, newest kept %v", len(kept), kept["agr-old-00"], kept[run.ID])
	}
}

// Someone who stops a run has not seen the agent fail.
func TestACancelledRunLeavesTheSuccessRateAlone(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	type overview struct {
		Runs        int      `json:"runs"`
		SuccessRate *float64 `json:"success_rate"`
		P95         *int64   `json:"p95_latency_ms"`
		Cost        float64  `json:"cost_usd"`
	}
	read := func() overview {
		return decodeInto[overview](t, s.do("GET", "/api/v1/agent-designs/overview?project_id=prj-demo", ""))
	}
	add := func(id, status string, duration int64) {
		s.keepRun(designRun{ID: id, DesignID: design.ID, Mode: "playground", Status: status, CreatedAt: time.Now(),
			DurationMS: duration, Usage: designRunUsage{CostUSD: 0.01}})
	}
	add("agr-stopped", "cancelled", 90_000)
	if got := read(); got.Runs != 1 || got.SuccessRate != nil || got.P95 != nil || got.Cost != 0.01 {
		t.Fatalf("only a cancelled run: %+v", got)
	}
	add("agr-good", "succeeded", 100)
	add("agr-bad", "failed", 200)
	got := read()
	if got.Runs != 3 || got.SuccessRate == nil || *got.SuccessRate != 0.5 || got.P95 == nil || *got.P95 != 200 || got.Cost != 0.03 {
		t.Fatalf("with one good and one bad run: %+v", got)
	}
}
