package storetest

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// StepReports checks that a report which arrives late, twice or out of order
// never replaces a newer one, before and after the gateway closed the run, and
// that a real report does replace the end the gateway made up.
func StepReports(t *testing.T, repo store.Repository, projectID string) {
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	const step = "train-model"
	report := func(status string, attempt, minute int, message string) api.UpdateRunStepRequest {
		req := api.UpdateRunStepRequest{Step: step, Status: status, Attempt: attempt, Message: message}
		if minute > 0 {
			at := start.Add(time.Duration(minute) * time.Minute)
			req.At = &at
		}
		return req
	}
	const failed, cancelled = "close as failed", "close as cancelled"
	for _, test := range []struct {
		name string
		// before are accepted reports; end closes the run afterwards.
		before []api.UpdateRunStepRequest
		end    string
		late   api.UpdateRunStepRequest
		stale  bool
		// The step after the late report.
		status, message string
		run             string
	}{
		{"an older start after the end", []api.UpdateRunStepRequest{report("running", 1, 1, "started"), report("succeeded", 1, 2, "done")}, "", report("running", 1, 1, "started"), true, "succeeded", "done", "running"},
		{"an older start after the run was closed", []api.UpdateRunStepRequest{report("running", 1, 1, "started"), report("succeeded", 1, 2, "done")}, failed, report("running", 1, 1, "started"), true, "succeeded", "done", "failed"},
		{"an older start after the run was cancelled", []api.UpdateRunStepRequest{report("succeeded", 1, 2, "done")}, cancelled, report("running", 1, 1, "started"), true, "succeeded", "done", "cancelled"},
		{"an older start without attempt or time", []api.UpdateRunStepRequest{report("running", 0, 0, ""), report("succeeded", 0, 0, "done")}, failed, report("running", 0, 0, "started"), true, "succeeded", "done", "failed"},
		{"the failure of an earlier attempt", []api.UpdateRunStepRequest{report("running", 2, 3, "second try")}, "", report("failed", 1, 2, "first try"), true, "running", "second try", "running"},
		{"an earlier attempt with a later clock", []api.UpdateRunStepRequest{report("running", 2, 3, "second try")}, "", report("failed", 1, 9, "first try"), true, "running", "second try", "running"},
		{"an earlier attempt without a time", []api.UpdateRunStepRequest{report("running", 2, 0, "second try")}, "", report("failed", 1, 0, "first try"), true, "running", "second try", "running"},
		{"an older result by time only", []api.UpdateRunStepRequest{report("succeeded", 0, 5, "done")}, "", report("failed", 0, 4, "old"), true, "succeeded", "done", "running"},
		{"a start by a faster clock after the end", []api.UpdateRunStepRequest{report("succeeded", 1, 4, "done")}, "", report("running", 1, 5, "started"), true, "succeeded", "done", "running"},
		{"a start by a faster clock after the run was closed", []api.UpdateRunStepRequest{report("succeeded", 1, 4, "done")}, failed, report("running", 1, 5, "started"), true, "succeeded", "done", "failed"},
		{"a start by a faster clock after a failure", []api.UpdateRunStepRequest{report("failed", 1, 4, "out of memory")}, "", report("running", 1, 5, "started"), true, "failed", "out of memory", "failed"},
		{"the same start twice without a time", []api.UpdateRunStepRequest{report("running", 1, 0, "started")}, "", report("running", 1, 0, "started"), true, "running", "started", "running"},
		{"the same start twice without attempt, time or message", []api.UpdateRunStepRequest{report("running", 0, 0, "")}, "", report("running", 0, 0, ""), true, "running", "", "running"},
		{"the same result twice", []api.UpdateRunStepRequest{report("succeeded", 1, 2, "done")}, "", report("succeeded", 1, 2, "done"), true, "succeeded", "done", "running"},
		{"the same result twice without a time", []api.UpdateRunStepRequest{report("succeeded", 0, 0, "done")}, failed, report("succeeded", 0, 0, "done"), true, "succeeded", "done", "failed"},

		{"news from a running step without a time", []api.UpdateRunStepRequest{report("running", 1, 0, "started")}, "", report("running", 1, 0, "epoch 2"), false, "running", "epoch 2", "running"},
		{"the next attempt", []api.UpdateRunStepRequest{report("running", 1, 1, "first try")}, "", report("running", 2, 2, "second try"), false, "running", "second try", "running"},
		{"the end by a slower clock", []api.UpdateRunStepRequest{report("running", 1, 5, "started")}, "", report("succeeded", 1, 4, "done"), false, "succeeded", "done", "running"},
		{"a newer start without attempts", []api.UpdateRunStepRequest{report("succeeded", 0, 2, "done")}, "", report("running", 0, 3, "again"), false, "running", "again", "running"},

		// Ends the gateway made up.
		{"the start again after a made-up end", []api.UpdateRunStepRequest{report("running", 1, 1, "started")}, failed, report("running", 1, 1, "started"), true, "failed", "made up", "failed"},
		{"the start again without a time", []api.UpdateRunStepRequest{report("running", 0, 0, "started")}, failed, report("running", 0, 0, "started"), true, "failed", "made up", "failed"},
		{"an earlier attempt after a made-up end", []api.UpdateRunStepRequest{report("running", 2, 3, "second try")}, failed, report("failed", 1, 2, "first try"), true, "failed", "made up", "failed"},
		{"the start by a faster clock after a made-up end", []api.UpdateRunStepRequest{report("running", 1, 1, "started")}, failed, report("running", 1, 5, "started"), true, "failed", "made up", "failed"},
		{"a result by a slower clock after a made-up end", []api.UpdateRunStepRequest{report("running", 1, 5, "started")}, failed, report("succeeded", 1, 4, "done"), false, "succeeded", "done", "failed"},
		{"the next attempt after a made-up end", []api.UpdateRunStepRequest{report("running", 1, 1, "started")}, failed, report("running", 2, 5, "second try"), false, "running", "second try", "failed"},
		{"a result without a message", []api.UpdateRunStepRequest{report("running", 1, 1, "started")}, failed, report("succeeded", 1, 2, ""), false, "succeeded", "", "failed"},
		{"a result for a step never heard of", nil, failed, report("succeeded", 0, 0, ""), false, "succeeded", "", "failed"},
		{"a real skip", nil, failed, report("skipped", 0, 0, "condition not met"), false, "skipped", "condition not met", "failed"},
		{"a result after the engine cancelled", []api.UpdateRunStepRequest{report("running", 1, 1, "started")}, cancelled, report("failed", 1, 2, "stopped"), false, "failed", "stopped", "cancelled"},
		{"a first start", nil, failed, report("running", 1, 1, ""), false, "running", "", "failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			run, err := repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: projectID, Name: "step reports"}, "tester")
			if err != nil {
				t.Fatal(err)
			}
			if run, err = repo.SetRunEngine(run.ID, "flow-"+run.ID); err != nil {
				t.Fatal(err)
			}
			for _, req := range test.before {
				if run, err = repo.UpdateRunStep(run.ID, req, "engine"); err != nil {
					t.Fatalf("%s attempt %d: %v", req.Status, req.Attempt, err)
				}
			}
			if test.end != "" {
				status := map[string]string{failed: "failed", cancelled: "cancelled"}[test.end]
				var ok bool
				if run, ok, err = repo.CloseEngineRun(t.Context(), run.ID, store.EngineClose{EngineRunID: run.EngineRunID, SeenAt: run.UpdatedAt, Status: status, EngineState: "FAILED", Reason: "ended"}, "watch"); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			before, events := encoded(t, repo, run.ID), runEvents(repo, run.ID)
			madeUp := stepNamed(run, step)
			got, err := repo.UpdateRunStep(run.ID, test.late, "engine")
			if errors.Is(err, store.ErrStaleReport) != test.stale || (err != nil && !test.stale) {
				t.Fatalf("late report: %v, want stale %v", err, test.stale)
			}
			after := stepNamed(got, step)
			want := test.message
			if want == "made up" {
				if want = madeUp.Message; !madeUp.Unreported || want == "" {
					t.Fatalf("the gateway's own end is not marked: %+v", madeUp)
				}
			}
			if after.Status != test.status || after.Message != want || got.Status != test.run {
				t.Fatalf("run %s, step %s %q, want %s, %s %q", got.Status, after.Status, after.Message, test.run, test.status, want)
			}
			if test.stale {
				if now := encoded(t, repo, run.ID); now != before || runEvents(repo, run.ID) != events {
					t.Fatalf("a stale report left a trace:\n%s\n%s", before, now)
				}
				return
			}
			if runEvents(repo, run.ID) != events+1 {
				t.Fatal("an accepted report must leave one audit event")
			}
			if after.Unreported || (after.Status == "running") != (after.EndedAt == nil) {
				t.Fatalf("a real report kept the gateway's end: %+v", after)
			}
		})
	}
}

// RetryProvenance checks that a run and its retry never share a record: an
// image digest reported for one must not appear on the other.
func RetryProvenance(t *testing.T, repo store.Repository, projectID string) {
	t.Helper()
	retries := 2
	run, err := repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: projectID, Name: "retry provenance", Overrides: &api.RunOverrides{
		Parameters: map[string]any{"rate": "0.1"},
		Nodes:      map[string]api.NodeOverride{"train-model": {Retries: &retries, Environment: map[string]string{"MODE": "parent"}}},
	}}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	report := func(id, step, digest string, attempt int) api.PipelineRun {
		t.Helper()
		got, err := repo.UpdateRunStep(id, api.UpdateRunStepRequest{Step: step, Status: "running", Attempt: attempt, ImageDigest: digest}, "engine")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	digest := func(id, step string) string {
		t.Helper()
		got, err := repo.Run(id)
		if err != nil || got.Provenance == nil {
			t.Fatalf("%+v %v", got.Provenance, err)
		}
		return got.Provenance.ImageDigests[step]
	}
	report(run.ID, "train-model", "sha256:parent", 1)
	retry, err := repo.RetryRun(run.ID, "tester", "tester")
	if err != nil {
		t.Fatal(err)
	}
	returned := report(retry.ID, "train-model", "sha256:retry", 1)
	if got := digest(run.ID, "train-model"); got != "sha256:parent" {
		t.Fatalf("the retry changed its parent's digest to %q", got)
	}
	report(run.ID, "train-model", "sha256:parent-late", 2)
	report(run.ID, "evaluate", "sha256:parent-evaluate", 1)
	if train, evaluate := digest(retry.ID, "train-model"), digest(retry.ID, "evaluate"); train != "sha256:retry" || evaluate != "" {
		t.Fatalf("a late parent report changed the retry's digests to %q and %q", train, evaluate)
	}
	// What a caller holds is a copy as well.
	returned.Provenance.ImageDigests["train-model"] = "sha256:caller"
	if o := returned.Provenance.Overrides; o != nil {
		o.Parameters["rate"] = "9"
		o.Nodes["train-model"].Environment["MODE"] = "caller"
		*o.Nodes["train-model"].Retries = 9
	}
	raw := encoded(t, repo, retry.ID)
	parent := encoded(t, repo, run.ID)
	for _, text := range []string{raw, parent} {
		var kept api.PipelineRun
		if err := json.Unmarshal([]byte(text), &kept); err != nil {
			t.Fatal(err)
		}
		o := kept.Provenance.Overrides
		if kept.Provenance.ImageDigests["train-model"] == "sha256:caller" || o == nil || o.Parameters["rate"] != "0.1" || o.Nodes["train-model"].Environment["MODE"] != "parent" || *o.Nodes["train-model"].Retries != 2 {
			t.Fatalf("a caller changed the stored provenance: %s", text)
		}
	}
}

// CancelRuns checks that a run ends once: a second cancel, also after the
// engine cancelled it, is refused and leaves the first outcome and reason.
func CancelRuns(t *testing.T, repo store.Repository, projectID string) {
	t.Helper()
	for name, end := range map[string]func(api.PipelineRun) error{
		"by a person": func(run api.PipelineRun) error {
			_, err := repo.CancelRun(run.ID, "first", "first")
			return err
		},
		"by the engine": func(run api.PipelineRun) error {
			_, _, err := repo.CloseEngineRun(t.Context(), run.ID, store.EngineClose{EngineRunID: run.EngineRunID, SeenAt: run.UpdatedAt, Status: "cancelled", EngineState: "CANCELLED", Reason: "ended by the engine"}, "watch")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			run, err := repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: projectID, Name: "cancel once"}, "tester")
			if err != nil {
				t.Fatal(err)
			}
			if run, err = repo.SetRunEngine(run.ID, "flow-"+run.ID); err != nil {
				t.Fatal(err)
			}
			if err := end(run); err != nil {
				t.Fatal(err)
			}
			before, events := encoded(t, repo, run.ID), runEvents(repo, run.ID)
			if _, err := repo.CancelRun(run.ID, "second", "second"); err == nil {
				t.Error("a cancelled run was cancelled again")
			}
			if after := encoded(t, repo, run.ID); after != before || runEvents(repo, run.ID) != events {
				t.Fatalf("the second cancel left a trace:\n%s\n%s", before, after)
			}
			if got, _ := repo.Run(run.ID); got.Status != "cancelled" || got.EndReason == "" {
				t.Fatalf("status %s reason %q", got.Status, got.EndReason)
			}
		})
	}
}

func stepNamed(run api.PipelineRun, name string) api.PipelineStep {
	for _, step := range run.Steps {
		if step.Name == name {
			return step
		}
	}
	return api.PipelineStep{}
}

func encoded(t *testing.T, repo store.Repository, id string) string {
	t.Helper()
	run, err := repo.Run(id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func runEvents(repo store.Repository, id string) (count int) {
	for _, event := range repo.Audit() {
		if event.ResourceID == id {
			count++
		}
	}
	return count
}
