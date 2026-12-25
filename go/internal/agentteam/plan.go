package agentteam

import (
	"errors"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// This is the dependency and attempt state machine only. It has no wire
// representation. The scheduler must fence the read and commit together,
// validate snapshot grants and reserve run budgets before dispatch.
type Plan struct {
	steps         map[string]planStep
	order         []string
	limits        RecoveryBudget
	requireChecks bool
	revision      int
}

type StepSpec struct {
	Report    *ReportCheck // optional single, bound report check
	ID        string
	DependsOn []string
	Checks    int // number of ordered results required, deterministic checks first
}

type planStep struct {
	lastGeneration uint64
	StepSpec
	state, worker, candidate, accepted     string
	attempt, passed, repairs, replacements int
	workers                                []string
}

var (
	ErrStepBlocked = errors.New("step_blocked")
	errInvalidPlan = errors.New("invalid plan")
	errTransition  = errors.New("invalid step transition")
	stepID         = regexp.MustCompile("^[a-z][a-z0-9_-]{0,63}$")
)

func NewPlan(specs []StepSpec, requireChecks bool) (Plan, error) {
	return NewPlanWithLimits(specs, requireChecks, RecoveryBudget{Repairs: 2, Reassignments: 1, Revisions: 2})
}

func NewPlanWithLimits(specs []StepSpec, requireChecks bool, limits RecoveryBudget) (Plan, error) {
	if len(specs) == 0 || len(specs) > 50 || !limits.valid() {
		return Plan{}, errInvalidPlan
	}
	p := Plan{steps: make(map[string]planStep, len(specs)), limits: limits, requireChecks: requireChecks, revision: 1}
	for _, s := range specs {
		if !stepID.MatchString(s.ID) || p.Status(s.ID) != "" || s.Checks < 0 || s.Checks > 8 || requireChecks && s.Checks == 0 || len(s.DependsOn) >= len(specs) {
			return Plan{}, errInvalidPlan
		}
		// Every edge must point backwards. No cycle detection pass is needed.
		for i, d := range s.DependsOn {
			if p.Status(d) == "" || slices.Contains(s.DependsOn[:i], d) {
				return Plan{}, errInvalidPlan
			}
		}
		if s.Report != nil {
			if s.Checks != 1 || len(s.Report.required) == 0 {
				return Plan{}, errInvalidPlan
			}
			copyCheck := *s.Report
			s.Report = &copyCheck
		}
		s.DependsOn = slices.Clone(s.DependsOn)
		p.order = append(p.order, s.ID)
		p.steps[s.ID] = planStep{StepSpec: s, state: "pending"}
	}
	return p, nil
}

func (p Plan) Revision() int { return p.revision }

// Revise preserves history and attempt counters. Only pending nodes may
// change their dependencies or checks. A failed node stays failed and a
// replacement has a new ID. The caller separately fences task and grant data.
func (p Plan) Revise(expected int, specs []StepSpec) (Plan, error) {
	if expected != p.revision || p.limits.Revisions <= 0 {
		return p, errTransition
	}
	next, err := NewPlanWithLimits(specs, p.requireChecks, p.limits)
	if err != nil {
		return p, err
	}
	for id, old := range p.steps {
		updated, exists := next.steps[id]
		if !exists {
			return p, errTransition
		}
		if old.state == "pending" {
			continue
		}
		if !reflect.DeepEqual(old.Report, updated.Report) || old.Checks != updated.Checks || !slices.Equal(old.DependsOn, updated.DependsOn) {
			return p, errTransition
		}
		next.steps[id] = old
	}
	next.limits.Revisions--
	next.revision = p.revision + 1
	return next, nil
}

func (p Plan) Status(id string) string { return p.steps[id].state }

func (p Plan) replace(s planStep) Plan {
	p.steps = maps.Clone(p.steps)
	p.steps[s.ID] = s
	return p
}

// Inputs returns immutable output references in dependency order. A candidate
// under verification, failed attempt or skipped step never supplies an input.
func (p Plan) Inputs(id string) ([]string, error) {
	s, ok := p.steps[id]
	if !ok {
		return nil, errTransition
	}
	refs := make([]string, 0, len(s.DependsOn))
	for _, dep := range s.DependsOn {
		d := p.steps[dep]
		if (d.state != "verified" && d.state != "unverified") || d.accepted == "" {
			return nil, ErrStepBlocked
		}
		refs = append(refs, d.accepted)
	}
	return refs, nil
}

func (p Plan) Start(id, worker string) (Plan, error) {
	s := p.steps[id]
	if strings.TrimSpace(worker) == "" || (s.state != "pending" && s.state != "repairing") || s.worker != "" && s.worker != worker {
		return p, errTransition
	}
	if _, err := p.Inputs(id); err != nil {
		return p, err
	}
	if s.worker == "" {
		for _, other := range p.steps {
			if slices.Contains(other.workers, worker) {
				return p, errTransition
			}
		}
		s.lastGeneration = 0
		s.workers = append(slices.Clone(s.workers), worker)
	}
	s.attempt++
	s.worker, s.state, s.passed = worker, "running", 0
	return p.replace(s), nil
}

// Submit never stores report text. The caller supplies a reference to the
// immutable output for this worker attempt, after redaction.
func (p Plan) Submit(id, worker string, attempt int, ref string) (Plan, error) {
	if p.steps[id].Report != nil {
		return p, errTransition
	}
	return p.submit(id, worker, attempt, ref)
}

func (p Plan) submit(id, worker string, attempt int, ref string) (Plan, error) {
	s := p.steps[id]
	if s.state != "running" || s.worker != worker || s.attempt != attempt || strings.TrimSpace(ref) == "" {
		return p, errTransition
	}
	if s.Checks == 0 {
		s.state, s.accepted = "unverified", ref
	} else {
		s.state, s.candidate = "verifying", ref
	}
	return p.replace(s), nil
}

// Check consumes exactly the next result. An unavailable check cannot pass.
// Only a trusted check runner can supply this result.
func (p Plan) Check(id string, attempt, index int, pass bool) (Plan, error) {
	if p.steps[id].Report != nil {
		return p, errTransition
	}
	return p.check(id, attempt, index, pass)
}

func (p Plan) check(id string, attempt, index int, pass bool) (Plan, error) {
	s := p.steps[id]
	if s.state != "verifying" || s.attempt != attempt || index != s.passed {
		return p, errTransition
	}
	if !pass {
		return p.Fail(id, attempt)
	}
	s.passed++
	if s.passed == s.Checks {
		s.state, s.accepted, s.candidate = "verified", s.candidate, ""
	}
	return p.replace(s), nil
}

func (p Plan) Fail(id string, attempt int) (Plan, error) {
	s := p.steps[id]
	if s.attempt != attempt || (s.state != "running" && s.state != "verifying") {
		return p, errTransition
	}
	s.state, s.candidate = "failed", ""
	return p.replace(s), nil
}

// Recover applies the gateway's classification. It never dispatches a tool
// or grants a worker. Replan and escalation leave the failed step blocked.
func (p Plan) Recover(id string, attempt int, f Failure, swarm bool) (Plan, Rung, error) {
	s := p.steps[id]
	if s.state != "failed" || s.attempt != attempt {
		return p, "", errTransition
	}
	left := p.limits
	if swarm {
		left.Revisions = 0
		left.Reassignments = 0
	}
	left.Repairs -= s.repairs
	left.Reassignments -= s.replacements
	rung := left.Next(f)
	switch rung {
	case RepairStep:
		s.repairs++
	case ReassignStep:
		s.worker = ""
		s.replacements++
	default:
		return p, rung, nil
	}
	s.state = "repairing"
	return p.replace(s), rung, nil
}

func (p Plan) Skip(id string) (Plan, error) {
	s := p.steps[id]
	if s.state != "failed" && s.state != "pending" {
		return p, errTransition
	}
	s.state = "skipped"
	return p.replace(s), nil
}

type Rung string

const (
	WaitProvider   Rung = "wait"
	RepairStep     Rung = "repair"
	ReassignStep   Rung = "reassign"
	RevisePlan     Rung = "replan"
	AskPerson      Rung = "escalate"
	InspectOutcome Rung = "inspect"
	StopRun        Rung = "fail"
)

// Failure is derived from trusted call receipts, lease and budget state.
// Model text cannot specify either a reason or a retry permission.
type Failure struct {
	Code                                        string
	Spent, WorkerLimit, Uncertain, RetryAllowed bool
}

// RecoveryBudget counts remaining automatic actions. Revisions are global,
// repairs and replacements are per step, even across worker changes.
type RecoveryBudget struct {
	Repairs, Reassignments, Revisions int
	FailOnExhaustion                  bool
}

func (b RecoveryBudget) valid() bool {
	return b.Repairs >= 0 && b.Repairs <= 5 && b.Reassignments >= 0 && b.Reassignments <= 5 && b.Revisions >= 0 && b.Revisions <= 5
}
func (b RecoveryBudget) Next(f Failure) Rung {
	if !b.valid() || f.Spent || f.Code == ErrOwnerAccessLost || f.Code == ErrAccessDenied || f.Code == ErrBudgetExceeded && !f.WorkerLimit {
		return StopRun
	}
	if f.Uncertain || f.Code == ErrOutcomeUnknown {
		return InspectOutcome
	}
	switch f.Code {
	case "check_failed":
		if b.Repairs > 0 {
			return RepairStep
		}
		fallthrough
	case ErrTranscriptTooLarge, ErrContextExhausted:
		if b.Reassignments > 0 {
			return ReassignStep
		}
		fallthrough
	case ErrBudgetExceeded, ErrMaxWorkers, ErrApprovalRejected, ErrApprovalExpired:
		if b.Revisions > 0 {
			return RevisePlan
		}
	case "rate_limited", ErrProviderUnavailable:
		if f.RetryAllowed {
			return WaitProvider
		}
	}
	if b.FailOnExhaustion {
		return StopRun
	}
	return AskPerson
}

// ReplacementUnavailable resolves a reserved reassignment when no permitted
// worker can start. Do not use for stale state, revoked authority or expired
// budgets: reject those at the transaction boundary.
func (p Plan) ReplacementUnavailable(id string, revision, attempt int, swarm bool) (Plan, Rung, error) {
	s := p.steps[id]
	if p.revision != revision || s.attempt != attempt || s.state != "repairing" || s.worker != "" || s.replacements == 0 {
		return p, "", errTransition
	}
	s.state = "failed"
	s.replacements = p.limits.Reassignments
	s.repairs = p.limits.Repairs
	remaining := p.limits
	if swarm {
		remaining.Revisions = 0
	}
	return p.replace(s), remaining.Next(Failure{Code: ErrMaxWorkers}), nil
}

// StepProgress is a read-only projection. It carries no tool arguments,
// worker identifiers, grants or output references. Never use it for admission.
type StepProgress struct {
	StepID  string
	Status  string
	Attempt int
}

// Progress follows the current definition order, including after a revision.
// The caller must obtain definitions and progress under the same run lock.
func (p Plan) Progress() []StepProgress {
	result := make([]StepProgress, 0, len(p.order))
	for _, id := range p.order {
		s := p.steps[id]
		result = append(result, StepProgress{id, s.state, s.attempt})
	}
	return result
}
