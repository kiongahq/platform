package storetest

import (
	"sync"
	"testing"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// EngineRuns checks that a run its engine finished is closed exactly once, that
// a run which finished or moved on is never overwritten, and that steps without
// a result never read as success.
func EngineRuns(t *testing.T, repo store.Repository, projectID string) {
	t.Helper()
	submit := func(engineID string) api.PipelineRun {
		t.Helper()
		run, err := repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: projectID, Name: "engine run"}, "tester")
		if err != nil {
			t.Fatal(err)
		}
		if engineID != "" {
			if run, err = repo.SetRunEngine(run.ID, engineID); err != nil {
				t.Fatal(err)
			}
		}
		return run
	}
	report := func(runID, step, status string) api.PipelineRun {
		t.Helper()
		run, err := repo.UpdateRunStep(runID, api.UpdateRunStepRequest{Step: step, Status: status}, "engine")
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	end := func(run api.PipelineRun, status string) store.EngineClose {
		return store.EngineClose{EngineRunID: run.EngineRunID, SeenAt: run.UpdatedAt, Status: status, EngineState: "FAILED", Reason: "the engine gave up"}
	}
	unfinished := func() map[string]bool {
		t.Helper()
		runs, err := repo.UnfinishedEngineRuns(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for i, run := range runs {
			out[run.ID] = true
			if i > 0 && runs[i-1].ID >= run.ID {
				t.Fatalf("runs are not ordered by id: %s before %s", runs[i-1].ID, run.ID)
			}
		}
		return out
	}
	audited := func(runID string) (count int) {
		for _, event := range repo.Audit() {
			if event.ResourceID == runID && event.Action == "pipeline.engine_closed" {
				count++
			}
		}
		return count
	}
	steps := func(run api.PipelineRun) map[string]api.PipelineStep {
		out := map[string]api.PipelineStep{}
		for _, step := range run.Steps {
			out[step.Name] = step
		}
		return out
	}

	// Several replicas decide at once: one closes the run.
	run := submit("flow-1")
	local := submit("")
	report(run.ID, "validate-data", "succeeded")
	run = report(run.ID, "train-model", "running")
	if ids := unfinished(); !ids[run.ID] || ids[local.ID] {
		t.Fatalf("unfinished engine runs: %v", ids)
	}
	var wg sync.WaitGroup
	won := make(chan api.PipelineRun, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			closed, ok, err := repo.CloseEngineRun(t.Context(), run.ID, end(run, "failed"), "watch")
			if err != nil {
				t.Error(err)
			}
			if ok {
				won <- closed
			}
		}()
	}
	wg.Wait()
	close(won)
	if len(won) != 1 || audited(run.ID) != 1 {
		t.Fatalf("closed %d times with %d audit events, want once", len(won), audited(run.ID))
	}
	closed := <-won
	if closed.Status != "failed" || closed.EndedAt == nil || closed.Progress != 25 {
		t.Fatalf("closed run: status %s ended %v progress %d", closed.Status, closed.EndedAt, closed.Progress)
	}
	if last := closed.Logs[len(closed.Logs)-1]; last.Level != "error" || last.Message != "the engine gave up" || closed.EndReason != last.Message {
		t.Fatalf("run log: %+v", last)
	}
	got := steps(closed)
	if got["validate-data"].Status != "succeeded" || got["train-model"].Status != "failed" || got["train-model"].EndedAt == nil || got["train-model"].Message == "" {
		t.Fatalf("reported steps: %+v", got)
	}
	for _, name := range []string{"evaluate", "register-model"} {
		if step := got[name]; step.Status != "skipped" || step.Progress != 0 || step.Message == "" || !step.Unreported {
			t.Fatalf("a step without a result: %+v", step)
		}
	}
	if unfinished()[run.ID] {
		t.Fatal("a closed run is still listed as unfinished")
	}

	// The rule for finished runs: a late report updates its step, never the
	// run's outcome, and steps closed without a result do not count as done.
	late := report(run.ID, "evaluate", "succeeded")
	if late.Status != "failed" || steps(late)["evaluate"].Status != "succeeded" || late.Progress != 50 || !late.EndedAt.Equal(*closed.EndedAt) {
		t.Fatalf("after a late report: status %s progress %d ended %v", late.Status, late.Progress, late.EndedAt)
	}

	// A retry starts clean, also after a run that never reached its engine.
	report(run.ID, "submit-to-engine", "failed")
	retry, err := repo.RetryRun(run.ID, "tester", "tester")
	if err != nil {
		t.Fatal(err)
	}
	if len(retry.Steps) != 4 || retry.EndedAt != nil || retry.EndReason != "" {
		t.Fatalf("retry: %+v", retry)
	}
	for _, step := range retry.Steps {
		if step.Status != "pending" || step.Message != "" || step.StartedAt != nil || step.EndedAt != nil || step.Unreported || step.ReportedAt != nil || step.Image == "" {
			t.Fatalf("retry kept the previous outcome: %+v", step)
		}
	}

	// A run cancelled, finished or reported on after the caller read it stays.
	for name, change := range map[string]func(string){
		"cancelled": func(id string) {
			if _, err := repo.CancelRun(id, "tester", "tester"); err != nil {
				t.Fatal(err)
			}
		},
		"succeeded": func(id string) {
			for _, step := range []string{"validate-data", "train-model", "evaluate", "register-model"} {
				report(id, step, "succeeded")
			}
		},
		"running": func(id string) { report(id, "validate-data", "running") },
	} {
		read := submit("flow-" + name)
		change(read.ID)
		after, ok, err := repo.CloseEngineRun(t.Context(), read.ID, end(read, "failed"), "watch")
		stored, _ := repo.Run(read.ID)
		if err != nil || ok || after.Status != name || stored.Status != name || audited(read.ID) != 0 {
			t.Fatalf("a run that became %s was overwritten: %s %v %v", name, stored.Status, ok, err)
		}
		if (stored.EndedAt != nil) != (name != "running") {
			t.Fatalf("%s run ended at %v", name, stored.EndedAt)
		}
		// Even a caller that read the finished run may not reopen the question.
		if name != "running" {
			if _, ok, _ := repo.CloseEngineRun(t.Context(), read.ID, end(stored, "failed"), "watch"); ok {
				t.Fatalf("a %s run was closed again", name)
			}
		}
	}

	// Cancelled in the engine: nothing reads as failed or succeeded.
	run = submit("flow-cancel")
	run = report(run.ID, "validate-data", "running")
	cancelled, ok, err := repo.CloseEngineRun(t.Context(), run.ID, end(run, "cancelled"), "watch")
	if err != nil || !ok || cancelled.Status != "cancelled" {
		t.Fatalf("cancelled in the engine: %s %v %v", cancelled.Status, ok, err)
	}
	for _, step := range cancelled.Steps {
		if step.Status != "skipped" || step.Progress != 0 {
			t.Fatalf("step of a cancelled run: %+v", step)
		}
	}

	// An engine cannot declare success, and must match the run it was given.
	run = submit("flow-last")
	if _, ok, err := repo.CloseEngineRun(t.Context(), run.ID, end(run, "succeeded"), "watch"); ok || err == nil {
		t.Fatal("an engine state closed a run as succeeded")
	}
	other := end(run, "failed")
	other.EngineRunID = "flow-other"
	if _, ok, err := repo.CloseEngineRun(t.Context(), run.ID, other, "watch"); ok || err != nil {
		t.Fatalf("closed for another engine run: %v %v", ok, err)
	}
	if _, _, err := repo.CloseEngineRun(t.Context(), "run-missing", end(run, "failed"), "watch"); err != store.ErrNotFound {
		t.Fatalf("missing run: %v", err)
	}
}
