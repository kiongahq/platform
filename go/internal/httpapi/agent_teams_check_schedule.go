package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// No production constructor installs this driver. The host must obtain an
// immutable definition from trusted storage, separately from model input.
// A batch checks one generation of already frozen candidate references.
type verificationSchedule struct {
	tx      verificationTx
	backend verificationBackend
	load    func(agentteam.Run) ([]scheduledCandidate, bool)
	// The starter profile is locked within each transaction. The pure permit must also
	// check current authority independently on every locked transition,
	// including receipt writes. Reject stale or unavailable grants. Check all
	// grants, workspace immutability, outstanding effects and budget reservations.
	permit func(auth.Principal, agentteam.Run, agentteam.Worker, scheduledCandidate, int) bool
}

type scheduledCandidate struct {
	Step, Worker, Agent, TaskDigest, WorkspaceDigest, OutputRef string
	DependsOn                                                   []string
	Checks                                                      []sandboxVerification
}

type checkBatch struct {
	plan       agentteam.Plan
	candidates []scheduledCandidate
	digest     string
}

func compileChecks(run agentteam.Run, candidates []scheduledCandidate) (checkBatch, error) {
	if run.ID == "" || run.Subject == "" || run.ProjectID == "" || run.Status != agentteam.RunRunning || run.SettledAt != nil || len(candidates) < 1 || len(candidates) > 50 {
		return checkBatch{}, errVerificationFence
	}
	sha, err := agentteam.ContentSHA256(run.Snapshot)
	if err != nil || sha != run.ContentSHA256 {
		return checkBatch{}, errVerificationFence
	}
	specs := make([]agentteam.StepSpec, 0, len(candidates))
	used := map[string]bool{}
	sandboxes := map[string]bool{}
	candidates = slices.Clone(candidates)
	for i, c := range candidates {
		m, ok := run.Snapshot.Member(c.Agent)
		if !ok || m.ID == "" || m.Revision <= 0 || m.Workspace != "sandbox" || c.Agent == "" || len(c.DependsOn) >= len(candidates) {
			return checkBatch{}, errVerificationFence
		}
		if c.Worker == "" || used[c.Worker] || c.Worker == run.CoordinatorID || !slices.Contains(run.WorkerIDs, c.Worker) ||
			!checkDigest(c.TaskDigest) || !checkDigest(c.WorkspaceDigest) || strings.TrimSpace(c.OutputRef) == "" || !utf8.ValidString(c.OutputRef) || len(c.OutputRef) > 512 || len(c.Checks) < 1 || len(c.Checks) > 8 {
			return checkBatch{}, errVerificationFence
		}
		if sandboxes[c.Checks[0].ID] {
			return checkBatch{}, errVerificationFence
		}
		sandboxes[c.Checks[0].ID] = true
		candidates[i].DependsOn = slices.Clone(c.DependsOn)
		candidates[i].Checks = slices.Clone(c.Checks)
		for j := range c.Checks {
			candidates[i].Checks[j].Argv = slices.Clone(c.Checks[j].Argv)
		}
		used[c.Worker] = true
		for _, v := range c.Checks {
			if v.ID != c.Checks[0].ID || !v.valid() {
				return checkBatch{}, errVerificationFence
			}
		}
		specs = append(specs, agentteam.StepSpec{ID: c.Step, DependsOn: c.DependsOn, Checks: len(c.Checks)})
	}
	plan, err := agentteam.NewPlan(specs, true)
	if err != nil {
		return checkBatch{}, err
	}
	raw, err := json.Marshal([]any{run.ID, run.ProjectID, run.Subject, sha, candidates})
	if err != nil {
		return checkBatch{}, err
	}
	return checkBatch{plan, candidates, verificationDigest(raw)}, nil
}

func checkDigest(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}

func (c scheduledCandidate) pin(index int) agentteam.VerificationPin {
	return agentteam.VerificationPin{Worker: c.Worker, Revision: 1, Attempt: 1, Index: index, Candidate: verificationDigest([]byte(c.OutputRef)), Check: c.Checks[index].digest()}
}

// Prepare only on a new, locked run. Never initialize missing receipts
// while resuming. The plan identity covers dependencies and every check.
func prepareChecks(run *agentteam.Run, candidates []scheduledCandidate) error {
	if run.Verification != nil {
		return errVerificationFence
	}
	b, err := compileChecks(*run, candidates)
	if err != nil {
		return err
	}
	run.Verification = make(map[string]agentteam.VerificationSlot, len(candidates))
	for _, c := range b.candidates {
		run.Verification[c.Step] = agentteam.VerificationSlot{Definition: b.digest, VerificationPin: c.pin(0), State: string(checkReady)}
	}
	return nil
}

// A receipt IS the transition. No cached success bit or second write can
// race the receipt. Replay the bounded prefix under lock before every claim.
func (b checkBatch) restore(run agentteam.Run) (agentteam.Plan, error) {
	p := b.plan
	if len(run.Verification) != len(b.candidates) {
		return p, errVerificationFence
	}
	seen := map[string]bool{}
	for _, c := range b.candidates {
		s := run.Verification[c.Step]
		if s.Definition != b.digest || s.Index < 0 || s.Index >= len(c.Checks) || s.VerificationPin != c.pin(s.Index) || len(s.Passed) != s.Index {
			return p, errVerificationFence
		}
		state := verificationResult(s.State)
		switch state {
		case checkReady:
			if s.Intent != "" || s.LeaseDigest != "" {
				return p, errVerificationFence
			}
		case checkOpen, checkPassed, checkFailed, checkUnknown, checkNotDispatched, checkUnavailable:
			if s.Intent == "" || seen[s.Intent] || !checkDigest(s.LeaseDigest) || state == checkUnavailable && c.Checks[s.Index].Path == "" {
				return p, errVerificationFence
			}
			seen[s.Intent] = true
		default:
			return p, errVerificationFence
		}
		if _, err := p.Inputs(c.Step); err != nil {
			if state != checkReady || s.Index != 0 {
				return p, errVerificationFence
			}
			continue
		}
		var err error
		p, err = p.Start(c.Step, c.Worker)
		if err != nil {
			return p, err
		}
		p, err = p.Submit(c.Step, c.Worker, 1, c.OutputRef)
		if err != nil {
			return p, err
		}
		for i, prior := range s.Passed {
			if prior.Check != c.Checks[i].digest() || prior.Intent == "" || seen[prior.Intent] || !checkDigest(prior.LeaseDigest) {
				return p, errVerificationFence
			}
			seen[prior.Intent] = true
			p, err = p.Check(c.Step, 1, i, true)
			if err != nil {
				return p, err
			}
		}
		if state == checkPassed || state == checkFailed {
			p, err = p.Check(c.Step, 1, s.Index, state == checkPassed)
			if err != nil {
				return p, err
			}
		}
	}
	return p, nil
}

func (d *verificationSchedule) batch(run agentteam.Run) (checkBatch, agentteam.Plan, bool) {
	if d == nil || d.tx == nil || d.load == nil || d.permit == nil {
		return checkBatch{}, agentteam.Plan{}, false
	}
	defs, ok := d.load(run)
	if !ok {
		return checkBatch{}, agentteam.Plan{}, false
	}
	b, err := compileChecks(run, defs)
	if err != nil {
		return checkBatch{}, agentteam.Plan{}, false
	}
	p, err := b.restore(run)
	return b, p, err == nil
}

func verificationStarter(pr auth.Principal, run agentteam.Run) bool {
	return pr.Provisioned && !pr.Disabled && pr.Subject == run.Subject &&
		auth.Allowed(pr, http.MethodPost, "/api/v1/team-runs") && (!projectScoped(pr) || slices.Contains(pr.ProjectIDs, run.ProjectID))
}

// Protected by teamEngine.mu alongside active. Keep at least half the
// local pool available for ordinary work when there are multiple slots.
type checkCapacity struct {
	total  int
	perRun map[string]int
}

func (c *checkCapacity) available(run string, limit, pool int) bool {
	return c.total < max(1, pool/2) && c.perRun[run] < limit
}
func (c *checkCapacity) take(run string) {
	if c.perRun == nil {
		c.perRun = make(map[string]int)
	}
	c.perRun[run]++
	c.total++
}
func (c *checkCapacity) release(run string) {
	c.total--
	c.perRun[run]--
	if c.perRun[run] == 0 {
		delete(c.perRun, run)
	}
}

type verificationProfiles interface {
	VerificationProfile() (api.UserAccess, error)
}

// A scan can be stale. Confirm the driver capability and current slot before
// acquiring a lease. The claim transaction still rechecks all authority.
func (d *verificationSchedule) canLease(ctx context.Context, run agentteam.Run, c scheduledCandidate) bool {
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := d.tx(bounded, run.ID, "team_run.verification_observe", run.Subject, func(rows verificationRows) error {
		if _, ok := rows.(verificationProfiles); !ok {
			return errVerificationFence
		}
		_, err := rows.UpdateDocument(teamRunKind, run.ID, func(raw json.RawMessage) (any, error) {
			var current agentteam.Run
			if json.Unmarshal(raw, &current) != nil || current.ID != run.ID || current.ProjectID != run.ProjectID || current.Subject != run.Subject || current.ContentSHA256 != run.ContentSHA256 || current.Status != agentteam.RunRunning || current.SettledAt != nil {
				return nil, errVerificationFence
			}
			original, slot := run.Verification[c.Step], current.Verification[c.Step]
			if original.VerificationPin != slot.VerificationPin || original.State != slot.State || original.Intent != slot.Intent || slot.Definition != original.Definition {
				return nil, errVerificationFence
			}
			return nil, store.ErrSkipWrite
		}, "", "")
		return err
	})
	return err == nil
}

func (e *teamEngine) scheduleChecks(ctx context.Context, run agentteam.Run, workers []agentteam.Worker) {
	b, p, ok := e.verification.batch(run)
	if !ok || ctx.Err() != nil {
		return
	}
	// Prefer the least recently serviced worker. Lease release records
	// UpdatedAt even on policy refusal. This ordering survives restart and
	// does not change the immutable dependency order used for replay.
	serviced := make(map[string]time.Time, len(workers))
	for _, w := range workers {
		serviced[w.ID] = w.UpdatedAt
	}
	order := slices.Clone(b.candidates)
	slices.SortStableFunc(order, func(left, right scheduledCandidate) int {
		return serviced[left.Worker].Compare(serviced[right.Worker])
	})
	for _, c := range order {
		if p.Status(c.Step) != "verifying" {
			continue
		}
		s := run.Verification[c.Step]
		// No continuous retry of an unavailable backend or an uncertain call.
		if e.verification.backend == nil && (s.State == string(checkReady) || s.State == string(checkOpen) && c.Checks[s.Index].Path != "") {
			continue
		}
		command := s.State == string(checkReady) && c.Checks[s.Index].Path == ""
		if command {
			if _, ok := e.verification.backend.(singleAttemptBackend); !ok {
				continue
			}
		}
		switch verificationResult(s.State) {
		case checkOpen, checkReady, checkPassed:
		default:
			continue
		}
		for _, w := range workers {
			if w.ID == c.Worker && w.Agent == c.Agent && w.SandboxID == c.Checks[0].ID && len(w.Inbox) == 0 && w.Role == agentteam.RoleWorker && !w.NotifyPending && (w.Status == agentteam.WorkerRunning || w.Status == agentteam.WorkerQueued) && agentteam.Eligible(w, false, e.now()) {
				e.launchWhen(ctx, run.ID, w.ID, false, run.Snapshot.Team.Limits.MaxConcurrentWorkers, func() bool {
					if !e.verification.canLease(ctx, run, c) {
						return false
					}
					member, _ := run.Snapshot.Member(c.Agent)
					left := int64(member.Limits.MaxSeconds)*1000 - w.ActiveMillis
					if left <= 0 || command && left < 1000 || w.Usage.Total() >= member.Limits.MaxTokens {
						e.failRun(run.ID, agentteam.ErrBudgetExceeded, "The verification worker exhausted its budget.")
						return false
					}
					return true
				})
			}
		}
	}
}

func (e *teamEngine) verifyLeased(ctx context.Context, run agentteam.Run, w agentteam.Worker, l *teamLease, starter auth.Principal) verificationResult {
	d := e.verification
	b, p, ok := d.batch(run)
	if !ok || l == nil || l.workerID != w.ID || starter.Subject != run.Subject || starter.Disabled {
		return checkDenied
	}
	for _, c := range b.candidates {
		if c.Worker != w.ID || p.Status(c.Step) != "verifying" {
			continue
		}
		s := run.Verification[c.Step]
		v := c.Checks[s.Index]
		m, _ := run.Snapshot.Member(c.Agent)
		if w.ActiveSince == nil || w.ActiveMillis < 0 || w.ActiveMillis >= int64(m.Limits.MaxSeconds)*1000 || time.Now().Before(*w.ActiveSince) {
			return checkDenied
		}
		until := w.ActiveSince.Add(time.Duration(int64(m.Limits.MaxSeconds)*1000-w.ActiveMillis) * time.Millisecond)
		bounded, cancel := context.WithDeadline(ctx, until)
		defer cancel()
		ctx = bounded
		if s.State != string(checkReady) && s.State != string(checkOpen) && s.State != string(checkPassed) {
			return checkDenied
		}
		// Read the actual profile under the run and worker locks. There is
		// no fallback to snapshot roles or owner-only project membership.
		refreshed := func(rows verificationRows) error {
			profiles, ok := rows.(verificationProfiles)
			if !ok {
				return errVerificationFence
			}
			access, err := profiles.VerificationProfile()
			if errors.Is(err, store.ErrNotFound) {
				return errVerificationFence
			}
			if err != nil {
				return err
			}
			pr := auth.Principal{Subject: access.Subject, Roles: []string{access.Role}, Services: access.Services, ProjectIDs: access.ProjectIDs, Disabled: access.Disabled, Provisioned: true}
			if !verificationStarter(pr, run) {
				return errVerificationFence
			}
			starter = pr
			return nil
		}
		a := verificationAttempt{scheduled: true, refresh: refreshed, tx: d.tx, run: run.ID, project: run.ProjectID, subject: run.Subject, owner: e.owner, lease: l.token, step: c.Step, pin: s.VerificationPin,
			allowed: func(current agentteam.Run, worker agentteam.Worker, _ sandboxVerification) bool {
				// Renewal rolls active time forward. Check both the original
				// deadline and the remaining locked budget, never extend either.
				now := time.Now()
				if worker.Agent != c.Agent || worker.ActiveSince == nil || worker.ActiveSince.Before(*w.ActiveSince) ||
					now.Before(*worker.ActiveSince) || worker.ActiveMillis < w.ActiveMillis ||
					worker.ActiveMillis >= int64(m.Limits.MaxSeconds)*1000-now.Sub(*worker.ActiveSince).Milliseconds() ||
					!now.Before(until) || worker.Usage.Total() >= m.Limits.MaxTokens {
					return false
				}
				if current.ContentSHA256 != run.ContentSHA256 || current.CoordinatorID == worker.ID || worker.NotifyPending || len(worker.Inbox) > 0 {
					return false
				}
				if _, pending := agentteam.PendingCall(worker); pending {
					return false
				}
				locked, err := b.restore(current)
				if err != nil || locked.Status(c.Step) == "pending" {
					return false
				}
				return d.permit(starter, current, worker, c, s.Index)
			}}
		if s.State == string(checkPassed) {
			// Move to the next check in one fenced write. A lost reply requires
			// a reload, never dispatch from this callback.
			err := a.change(ctx, v, "advance", func(slot *agentteam.VerificationSlot, _ time.Time) error {
				if slot.State != string(checkPassed) || slot.Intent != s.Intent || slot.Index+1 >= len(c.Checks) {
					return errVerificationFence
				}
				slot.Passed = append(slices.Clone(slot.Passed), agentteam.PassedCheck{Check: slot.Check, Intent: slot.Intent, LeaseDigest: slot.LeaseDigest})
				slot.VerificationPin = c.pin(slot.Index + 1)
				slot.State, slot.Intent, slot.LeaseDigest = string(checkReady), "", ""
				return nil
			})
			if err != nil {
				return checkReconcile
			}
			return checkReady
		}
		return a.execute(ctx, v, d.backend)
	}
	return checkDenied
}

func closeVerification(run *agentteam.Run) {
	for id, s := range run.Verification {
		if s.State == string(checkOpen) {
			s.State = string(checkUnknown)
			run.Verification[id] = s
		}
	}
}
