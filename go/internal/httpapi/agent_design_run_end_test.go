package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kiongahq/platform/internal/agentgraph"
	"github.com/kiongahq/platform/internal/store"
)

const runEnded = "agent_design_run.finished"

// endingRuns executes runs against a runner without a network, so that a test
// can run on the clock of testing/synctest, where waiting takes no time.
type endingRuns struct {
	*designerKnowledge
	server *Server
	caller runCaller
	design agentDesign
	graph  agentgraph.Graph
	hold   atomic.Pointer[func()] // called before the runner ends a run
}

func (f *endingRuns) RoundTrip(r *http.Request) (*http.Response, error) {
	_ = r.Body.Close()
	reader, writer := io.Pipe()
	go func() {
		_, _ = io.WriteString(writer, `{"seq":0,"type":"run.started"}`+"\n")
		if hold := f.hold.Load(); hold != nil {
			(*hold)()
		}
		_, _ = io.WriteString(writer, `{"seq":1,"type":"run.completed","output":"Monday","usage":{"input_tokens":3,"output_tokens":2,"cost_usd":0.5}}`+"\n")
		_ = writer.Close()
	}()
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: reader, Request: r}, nil
}

func newEndingRuns(t *testing.T) *endingRuns {
	t.Helper()
	f := &endingRuns{designerKnowledge: newDesignerKnowledge(t)}
	f.server = &Server{store: f.faults}
	person, _, _ := f.server.principalForSubject(f.userName)
	f.caller = runCaller{principal: person, actor: f.userName}
	var err error
	f.design, err = store.GetDoc[agentDesign](f.repo, agentDesignKind, strings.TrimPrefix(f.save(f.designerKnowledge.design(f.p1, f.ref)), "/api/v1/agent-designs/"))
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	if f.graph, _, found = designRevisionGraph(f.design, f.design.Revision); !found {
		t.Fatal("no graph")
	}
	client := runner.client
	runner.client = &http.Client{Transport: f}
	t.Cleanup(func() { runner.client = client })
	return f
}

func (f *endingRuns) runSync() (designRun, error) {
	return f.server.runSync(context.Background(), f.caller, f.design, f.graph, f.design.Revision, runRequest{Input: "When?"}, "evaluation", "", "")
}

func (f *endingRuns) stored(t *testing.T, id string) designRun {
	t.Helper()
	run, err := store.GetDoc[designRun](f.repo, designRunKind, id)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// The caller of a run gets what is stored, also when the end is written again.
func TestSynchronousRunReturnsWhatIsStored(t *testing.T) {
	for name, tc := range map[string]struct {
		stage string // what fails
		lost  int    // how many times
		tries int
	}{
		"stored at once":           {tries: 1},
		"nothing stored":           {stage: "update ", lost: 2, tries: 3},
		"stored, reply lost":       {stage: "updated ", lost: 1, tries: 2},
		"stored, every reply lost": {stage: "updated ", lost: 1000, tries: 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newEndingRuns(t)
			synctest.Test(t, func(t *testing.T) {
				tries := 0
				f.faults.fail(func(kind, _ string) bool {
					if kind == "update "+runEnded {
						tries++
					}
					return kind == tc.stage+runEnded && tries <= tc.lost
				})
				work := func() { time.Sleep(time.Second) }
				f.hold.Store(&work)
				run, err := f.runSync()
				if err != nil {
					t.Fatal(err)
				}
				stored := f.stored(t, run.ID)
				got, _ := json.Marshal(run)
				want, _ := json.Marshal(stored)
				if string(got) != string(want) {
					t.Errorf("returned %s\nstored   %s", got, want)
				}
				finished := 0
				for _, event := range f.repo.Audit() {
					if event.Action == runEnded && event.ResourceID == run.ID {
						finished++
					}
				}
				if tries != tc.tries || finished != 1 {
					t.Errorf("%d tries, want %d; the run finished %d times in the audit log", tries, tc.tries, finished)
				}
				if stored.Status != "succeeded" || stored.FinishedAt == nil || stored.DurationMS < 1000 || len(stored.Events) != 2 {
					t.Errorf("stored: %+v", stored)
				}
			})
		})
	}
}

// Storing the end of a run takes 15 seconds at most, whatever holds it up, and a
// run without a stored end is an error for its caller.
func TestEndOfRunIsStoredInLimitedTime(t *testing.T) {
	const limit = 15 * time.Second // written out, so that a longer time is noticed
	for name, tc := range map[string]struct {
		down   bool          // every write of the end fails
		hangs  time.Duration // a write of events that ignores its deadline
		gone   bool          // the run is deleted before its end is written
		stored bool
	}{
		"the database is away":         {down: true},
		"another write hangs too long": {hangs: time.Minute},
		"another write hangs a while":  {hangs: 8 * time.Second, stored: true},
		"the run was deleted":          {gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newEndingRuns(t)
			stuck := time.AfterFunc(time.Minute, func() { panic("the end of a run waits for a write that hangs") }) // on the real clock
			defer stuck.Stop()
			synctest.Test(t, func(t *testing.T) {
				defer time.Sleep(tc.hangs) // the write that hangs ends before the test
				var ending time.Time
				tries := 0
				f.faults.fail(func(kind, _ string) bool {
					if kind != "update "+runEnded {
						return false
					}
					tries++
					return tc.down
				})
				hanging := make(chan struct{})
				var once atomic.Bool
				before := func(_ context.Context, action, id string) {
					switch {
					case action == "" && tc.hangs > 0 && once.CompareAndSwap(false, true):
						close(hanging)
						time.Sleep(tc.hangs)
					case action == runEnded && tc.gone:
						_ = f.repo.DeleteDocument(designRunKind, id, "", "test")
					}
				}
				f.faults.before.Store(&before)
				hold := func() {
					if tc.hangs > 0 {
						<-hanging
					}
					ending = time.Now()
				}
				f.hold.Store(&hold)
				run, err := f.runSync()
				if took := time.Since(ending); took > limit {
					t.Errorf("the end of the run took %s", took)
				}
				if tc.down && tries < 3 {
					t.Errorf("%d tries", tries)
				}
				if tc.stored {
					if stored := f.stored(t, run.ID); err != nil || stored.Status != "succeeded" || len(stored.Events) != 2 {
						t.Errorf("run: %+v %v", stored, err)
					}
					return
				}
				if !errors.Is(err, errEndNotStored) || run.ID == "" {
					t.Errorf("run %q without a stored end: %v", run.ID, err)
				}
				if !tc.gone && f.stored(t, run.ID).Status != "running" {
					t.Errorf("stored: %+v", f.stored(t, run.ID))
				}
			})
		})
	}
}

// The database is away until the retries for the first case are used up, and
// back when its result is saved.
func TestEvaluationFailsACaseWhoseRunHasNoStoredEnd(t *testing.T) {
	f := newEndingRuns(t)
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		f.faults.fail(func(kind, _ string) bool {
			return kind == "update "+runEnded && time.Since(began) < runSaveTime
		})
		cases := []evaluationCase{}
		for _, id := range []string{"away", "back"} {
			item := evaluationCase{Status: "pending"}
			if err := json.Unmarshal([]byte(`{"id":"`+id+`","input":"When?","expected":{"contains":["monday"]}}`), &item.fixtureCase); err != nil {
				t.Fatal(err)
			}
			cases = append(cases, item)
		}
		evaluation := agentEvaluation{ID: "age-" + strings.Repeat("a", 24), DesignID: f.design.ID, ProjectID: f.p1, Status: "running", Gate: 1, Cases: cases, CreatedAt: began}
		if _, err := store.UpdateDoc(f.repo, agentEvaluationKind, evaluation.ID, func(agentEvaluation, bool) (agentEvaluation, error) { return evaluation, nil }, "", "test"); err != nil {
			t.Fatal(err)
		}
		f.server.executeEvaluation(context.Background(), f.caller, f.design, f.graph, f.design.Revision, evaluation)
		got, err := store.GetDoc[agentEvaluation](f.repo, agentEvaluationKind, evaluation.ID)
		if err != nil || got.Status != "completed" || got.Passed || got.CostUSD != 1 {
			t.Fatalf("evaluation: %+v %v", got, err)
		}
		away, back := got.Cases[0], got.Cases[1]
		if away.Passed || away.Status != "failed" || strings.Join(away.Failures, "") != "run_failed: "+errEndNotStored.Error() || got.FailureReasons["run_failed"] != 1 {
			t.Errorf("a case without a stored end: %+v", away)
		}
		if run := f.stored(t, away.RunID); run.Status != "running" || run.FinishedAt != nil {
			t.Errorf("the run of that case: %+v", run)
		}
		if run := f.stored(t, back.RunID); !back.Passed || run.Status != "succeeded" {
			t.Errorf("the next case: %+v, its run: %+v", back, run)
		}
	})
}
