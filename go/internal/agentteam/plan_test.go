package agentteam

import (
	"errors"
	"testing"
)

func fixturePlan(t *testing.T) Plan {
	t.Helper()
	p, err := NewPlan([]StepSpec{{ID: "a", Checks: 2}, {ID: "b", DependsOn: []string{"a"}, Checks: 1}}, true)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func TestPlanGatesEachDependency(t *testing.T) {
	p := fixturePlan(t)
	blocked := func(p Plan) {
		t.Helper()
		if _, err := p.Start("b", "second"); !errors.Is(err, ErrStepBlocked) {
			t.Fatalf("dependency leaked: %v", err)
		}
	}
	blocked(p)
	a, err := p.Start("a", "first")
	if err != nil {
		t.Fatal(err)
	}
	blocked(p)
	blocked(a)
	v, err := a.Submit("a", "first", 1, "version-1")
	if err != nil {
		t.Fatal(err)
	}
	blocked(v)
	partial, err := v.Check("a", 1, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	blocked(partial)
	if _, err := partial.Check("a", 1, 0, true); err == nil {
		t.Fatal("duplicate result")
	}
	failed, err := partial.Check("a", 1, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	blocked(failed)
	repair, rung, err := failed.Recover("a", 1, Failure{Code: "check_failed"}, false)
	if rung != RepairStep {
		t.Fatal(rung)
	}
	if err != nil {
		t.Fatal(err)
	}
	blocked(repair)
	retry, err := repair.Start("a", "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = retry.Submit("a", "first", 1, "old"); err == nil {
		t.Fatal("stale submission")
	}
	retry, err = retry.Submit("a", "first", 2, "version-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = retry.Check("a", 1, 0, true); err == nil {
		t.Fatal("stale result")
	}
	retry, err = retry.Check("a", 2, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	blocked(retry)
	pass, err := retry.Check("a", 2, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pass.Start("b", "second"); err != nil {
		t.Fatal(err)
	}
	refs, err := pass.Inputs("b")
	if err != nil || len(refs) != 1 || refs[0] != "version-2" {
		t.Fatal(refs, err)
	}
	blocked(failed)
}
func TestPlanValidation(t *testing.T) {
	for _, steps := range [][]StepSpec{
		nil, {{ID: "a"}, {ID: "a"}}, {{ID: "a", Checks: 9}}, {{ID: "a", DependsOn: []string{"b"}}, {ID: "b"}},
		{{ID: "a", DependsOn: []string{"a"}}}, {{ID: "a"}, {ID: "b", DependsOn: []string{"a", "a"}}},
	} {
		if _, err := NewPlan(steps, false); err == nil {
			t.Fatal(steps)
		}
	}
	specs := []StepSpec{{ID: "a"}, {ID: "b", DependsOn: []string{"a"}}}
	if _, err := NewPlan(specs, true); err == nil {
		t.Fatal("missing checks")
	}
	p, err := NewPlan(specs, false)
	if err != nil {
		t.Fatal(err)
	}
	specs[1].DependsOn[0] = "b"
	p, _ = p.Start("a", "w")
	p, err = p.Submit("a", "w", 1, "report")
	if err != nil || p.Status("a") != "unverified" {
		t.Fatal(err)
	}
	if _, err = p.Start("b", "x"); err != nil {
		t.Fatal(err)
	}
}
func TestRecoveryCannotWidenAuthority(t *testing.T) {
	b := RecoveryBudget{Repairs: 2, Reassignments: 1, Revisions: 2}
	for _, tc := range []struct {
		fault Failure
		want  Rung
	}{
		{Failure{Code: "check_failed"}, RepairStep},
		{Failure{Code: ErrOwnerAccessLost}, StopRun},
		{Failure{Code: ErrBudgetExceeded}, StopRun},
		{Failure{Code: ErrBudgetExceeded, WorkerLimit: true}, RevisePlan},
		{Failure{Code: ErrTranscriptTooLarge}, ReassignStep},
		{Failure{Code: ErrContextExhausted}, ReassignStep},
		{Failure{Code: ErrApprovalRejected}, RevisePlan},
		{Failure{Code: ErrApprovalExpired}, RevisePlan},
		{Failure{Code: ErrSandboxUnavailable}, AskPerson},
		{Failure{Code: ErrProviderUnavailable, RetryAllowed: true}, WaitProvider},
		{Failure{Code: ErrProviderUnavailable}, AskPerson},
		{Failure{Code: ErrOutcomeUnknown}, InspectOutcome},
		{Failure{Code: "check_failed", Uncertain: true}, InspectOutcome},
		{Failure{Code: "check_failed", Spent: true}, StopRun},
		{Failure{Code: "unclassified"}, AskPerson},
	} {
		if got := b.Next(tc.fault); got != tc.want {
			t.Errorf("%v got %s", tc, got)
		}
	}
}

func TestRecoveryAttemptsAndRevisionFence(t *testing.T) {
	p := fixturePlan(t)
	fault := Failure{Code: "check_failed"}
	for i, want := range []Rung{RepairStep, RepairStep, ReassignStep, RevisePlan} {
		worker := "worker-1"
		if i == 3 {
			worker = "worker-2"
			if _, err := p.Start("a", "worker-1"); err == nil {
				t.Fatal("worker reused on reassignment")
			}
		}
		running, err := p.Start("a", worker)
		if err != nil {
			t.Fatal(err)
		}
		failed, err := running.Fail("a", i+1)
		if err != nil {
			t.Fatal(err)
		}
		next, rung, err := failed.Recover("a", i+1, fault, false)
		if err != nil || rung != want {
			t.Fatal(i, rung, err)
		}
		p = next
	}
	spec := []StepSpec{{ID: "a", Checks: 2}, {ID: "new", Checks: 1}, {ID: "b", DependsOn: []string{"new"}, Checks: 1}}
	if _, err := p.Revise(1, spec[1:]); err == nil {
		t.Fatal("history removed")
	}
	spec[0].Checks = 1
	if _, err := p.Revise(1, spec); err == nil {
		t.Fatal("started checks edited")
	}
	spec[0].Checks = 2
	next, err := p.Revise(1, spec)
	if err != nil || next.Status("a") != "failed" || next.Revision() != 2 {
		t.Fatal(err)
	}
	if _, err = next.Revise(1, spec); err == nil {
		t.Fatal("stale revision")
	}
	next, err = next.Revise(2, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = next.Revise(3, spec); err == nil {
		t.Fatal("revision budget bypass")
	}
	if _, rung, err := next.Recover("a", 4, fault, false); err != nil || rung != AskPerson {
		t.Fatal(rung, err)
	}
	skipped, err := next.Skip("new")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = skipped.Start("b", "w"); !errors.Is(err, ErrStepBlocked) {
		t.Fatal("skipped dependency released")
	}
	if (RecoveryBudget{FailOnExhaustion: true}).Next(fault) != StopRun {
		t.Fatal("exhaustion policy")
	}
}

func TestPlanProgressSnapshot(t *testing.T) {
	specs := []StepSpec{{ID: "draft"}, {ID: "review", DependsOn: []string{"draft"}}}
	p, err := NewPlan(specs, false)
	if err != nil {
		t.Fatal(err)
	}
	active, err := p.Start("draft", "worker")
	if err != nil {
		t.Fatal(err)
	}
	revised, err := active.Revise(1, append([]StepSpec{{ID: "extra"}}, specs...))
	if err != nil {
		t.Fatal(err)
	}
	progress := revised.Progress()
	if len(progress) != 3 || progress[0].StepID != "extra" || progress[1] != (StepProgress{"draft", "running", 1}) || progress[2] != (StepProgress{"review", "pending", 0}) {
		t.Fatal(progress)
	}
	progress[1].Status = "verified"
	if revised.Progress()[1].Status != "running" || p.Progress()[0].Attempt != 0 || len(active.Progress()) != 2 {
		t.Fatal("shared progress")
	}
	if _, err := revised.Start("review", "other"); err != ErrStepBlocked {
		t.Fatal(err)
	}
}
