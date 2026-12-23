package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/store"
)

// The scheduler must supply WithTeamRun. There is no fall back to separate
// run and worker updates. This adapter keeps the new writer dormant until
// compatible readers and transactional storage have both shipped.
type verificationRows interface {
	UpdateDocument(string, string, func(json.RawMessage) (any, error), string, string) (json.RawMessage, error)
}

// Implementations audit mutations only. Locked observations produce no audit or outbox row.
type verificationTx func(context.Context, string, string, string, func(verificationRows) error) error

func bindVerification[T verificationRows](withRun func(context.Context, string, string, string, func(T) error) error) verificationTx {
	return func(ctx context.Context, id, action, actor string, f func(verificationRows) error) error {
		return withRun(ctx, id, action, actor, func(rows T) error { return f(rows) })
	}
}

const (
	checkReady       verificationResult = "ready"
	checkOpen        verificationResult = "pending"
	checkReconcile   verificationResult = "reconcile_required"
	checkNotRecorded verificationResult = "intent_not_recorded"
)

var errVerificationFence = errors.New("verification authority changed")

type verificationAttempt struct {
	refresh                                   func(verificationRows) error
	scheduled                                 bool // automatic scans cannot authorize retries of closed checks
	tx                                        verificationTx
	run, project, subject, step, owner, lease string
	pin                                       agentteam.VerificationPin
	// Pure, locked recheck of plan, policy, budget and workspace immutability.
	// No repository re-entry or external calls.
	allowed func(agentteam.Run, agentteam.Worker, sandboxVerification) bool
}

func verificationDigest(b []byte) string {
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

func (v sandboxVerification) digest() string {
	raw, _ := json.Marshal(v)
	return verificationDigest(raw)
}

type verificationChange func(*agentteam.VerificationSlot, time.Time) error

// Always read the authoritative rows under the same locks, even on recovery.
// Only a confirmed write may authorize a dispatch. Never leak a callback
// result as success after a rollback or an ambiguous commit.
func (a verificationAttempt) change(ctx context.Context, v sandboxVerification, action string, change verificationChange) error {
	if a.tx == nil || a.allowed == nil || a.run == "" || a.project == "" || a.subject == "" ||
		a.step == "" || a.owner == "" || a.lease == "" || a.pin.Worker == "" ||
		a.pin.Revision < 1 || a.pin.Attempt < 1 || a.pin.Index < 0 || a.pin.Index >= 8 ||
		a.pin.Candidate == "" || a.pin.Check != v.digest() || !checkSandboxID.MatchString(v.ID) {
		return errVerificationFence
	}
	return a.tx(ctx, a.run, "team_run.verification_"+action, a.subject, func(rows verificationRows) error {
		var run agentteam.Run
		_, err := rows.UpdateDocument(teamRunKind, a.run, func(raw json.RawMessage) (any, error) {
			if json.Unmarshal(raw, &run) != nil {
				return nil, errVerificationFence
			}
			return nil, store.ErrSkipWrite
		}, "", "")
		if err != nil {
			return err
		}
		slot, exists := run.Verification[a.step]
		digest, err := agentteam.ContentSHA256(run.Snapshot)
		if err != nil || digest != run.ContentSHA256 || !exists || slot.VerificationPin != a.pin ||
			run.ID != a.run || run.ProjectID != a.project || run.Subject != a.subject ||
			run.Status != agentteam.RunRunning || run.SettledAt != nil || !slices.Contains(run.WorkerIDs, a.pin.Worker) {
			return errVerificationFence
		}
		var worker agentteam.Worker
		_, err = rows.UpdateDocument(teamWorkerKind, a.pin.Worker, func(raw json.RawMessage) (any, error) {
			if json.Unmarshal(raw, &worker) != nil {
				return nil, errVerificationFence
			}
			return nil, store.ErrSkipWrite
		}, "", "")
		if err != nil {
			return err
		}
		if a.scheduled {
			if a.refresh == nil {
				return errVerificationFence
			}
			if err := a.refresh(rows); err != nil {
				return err
			}
		}
		now := time.Now()
		// Keep policy evaluation separate from the persisted row and request.
		policyCheck := v
		policyCheck.Argv = slices.Clone(v.Argv)
		if worker.ID != a.pin.Worker || worker.RunID != run.ID || worker.ProjectID != run.ProjectID ||
			worker.Role != agentteam.RoleWorker || worker.Status != agentteam.WorkerRunning || worker.SandboxID != v.ID ||
			worker.LeaseToken != a.lease || worker.LeaseOwner != a.owner || worker.LeaseExpiresAt == nil || !now.Before(*worker.LeaseExpiresAt) ||
			now.Before(run.CreatedAt) || agentteam.TeamBudget(run.Snapshot, run.Usage, run.CreatedAt, now) != "" || !a.allowed(run, worker, policyCheck) {
			return errVerificationFence
		}
		deadline := run.Deadline()
		if worker.LeaseExpiresAt.Before(deadline) {
			deadline = *worker.LeaseExpiresAt
		}
		if err := change(&slot, deadline); err != nil {
			if errors.Is(err, store.ErrSkipWrite) {
				return nil
			}
			return err
		}

		_, err = rows.UpdateDocument(teamRunKind, a.run, func(raw json.RawMessage) (any, error) {
			// Preserve fields owned by other writers, even across rolling upgrades.
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil || fields == nil {
				return nil, errVerificationFence
			}
			var slots map[string]json.RawMessage
			if json.Unmarshal(fields["verification_slots"], &slots) != nil || slots == nil {
				return nil, errVerificationFence
			}
			var current map[string]json.RawMessage
			if json.Unmarshal(slots[a.step], &current) != nil || current == nil {
				return nil, errVerificationFence
			}
			// Update only journal-owned fields. Never overwrite a future pin.
			for key, value := range map[string]string{"state": slot.State, "intent": slot.Intent, "lease_digest": slot.LeaseDigest} {
				current[key], err = json.Marshal(value)
				if err != nil {
					return nil, err
				}
			}
			if slot.Index != a.pin.Index {
				for key, value := range map[string]any{"index": slot.Index, "check": slot.Check, "passed": slot.Passed} {
					current[key], err = json.Marshal(value)
					if err != nil {
						return nil, err
					}
				}
			}
			value, err := json.Marshal(current)
			if err != nil {
				return nil, err
			}
			slots[a.step] = value
			fields["verification_slots"], err = json.Marshal(slots)
			return fields, err
		}, "", "")
		return err
	})
}

func (a verificationAttempt) claim(ctx context.Context, v sandboxVerification, id string) (verificationResult, error) {
	if id == "" {
		return checkDenied, errVerificationFence
	}
	state := checkDenied
	lease := verificationDigest([]byte(a.lease))
	err := a.change(ctx, v, "intent", func(s *agentteam.VerificationSlot, _ time.Time) error {
		prior := verificationResult(s.State)
		switch prior {
		case checkReady:
			if s.Intent != "" || s.LeaseDigest != "" {
				return errVerificationFence
			}
		case checkOpen:
			if s.Intent == "" || s.LeaseDigest == "" {
				return errVerificationFence
			}
			if s.LeaseDigest == lease {
				state = checkOpen
				return store.ErrSkipWrite
			}
			if v.Path == "" {
				s.State = string(checkUnknown)
				state = checkUnknown
				return nil
			}
			// Only pending immutable reads can be taken over here.
		case checkUnavailable, checkNotDispatched:
			if a.scheduled {
				return errVerificationFence
			}
			// Explicit retries may replace a failed listing or proven non-dispatch.
			if (prior == checkUnavailable && v.Path == "") || id == s.Intent || s.Intent == "" || s.LeaseDigest == "" {
				return errVerificationFence
			}
		case checkPassed, checkFailed, checkUnknown:
			if s.Intent == "" || s.LeaseDigest == "" {
				return errVerificationFence
			}
			state = prior
			return store.ErrSkipWrite
		default:
			return errVerificationFence
		}
		s.Intent, s.LeaseDigest, s.State = id, lease, string(checkOpen)
		state = checkReady
		return nil
	})
	if err != nil {
		return checkReconcile, err
	}
	return state, nil
}

// Retry only the fenced receipt transaction. On acknowledgement loss the
// second transaction sees either the same intent or the terminal receipt.
// A different nonce (even for the same candidate) cannot be settled.
func (a verificationAttempt) settle(ctx context.Context, v sandboxVerification, id string, out verificationResult) verificationResult {
	switch out {
	case checkPassed, checkFailed, checkNotDispatched, checkUnknown:
	case checkUnavailable:
		if v.Path == "" {
			return checkReconcile
		}
	default:
		return checkReconcile
	}
	// Keep the observed result through both retries. A new lease cannot
	// recover this local evidence and must treat a pending command as unknown.
	for i := 0; i < 3; i++ {
		err := a.change(ctx, v, "receipt", func(s *agentteam.VerificationSlot, _ time.Time) error {
			if id == "" || s.Intent != id || s.LeaseDigest != verificationDigest([]byte(a.lease)) {
				return errVerificationFence
			}
			if s.State == string(out) {
				return store.ErrSkipWrite
			}
			if s.State != string(checkOpen) {
				return errVerificationFence
			}
			s.State = string(out)
			return nil
		})
		if err == nil {
			return out
		}
		if errors.Is(err, errVerificationFence) || ctx.Err() != nil {
			break
		}
	}
	return checkReconcile
}

// Recover without a backend. Even a disabled manager must not turn a
// previously recorded command into a fresh dispatch. A new lease can
// invalidate the old executor but cannot establish a missing outcome.
func (a verificationAttempt) reconcile(ctx context.Context, v sandboxVerification) (verificationResult, time.Time) {
	state, deadline, _ := a.observe(ctx, v)
	return state, deadline
}

// Read the nonce and state in one transaction so a previous receipt
// cannot be mistaken for this invocation after lost acknowledgements.
func (a verificationAttempt) observe(ctx context.Context, v sandboxVerification) (verificationResult, time.Time, string) {
	var nonce string
	var deadline time.Time
	state := checkReconcile
	err := a.change(ctx, v, "receipt", func(s *agentteam.VerificationSlot, until time.Time) error {
		deadline = until
		nonce = s.Intent
		state = verificationResult(s.State)
		if state == checkReady {
			if s.Intent != "" || s.LeaseDigest != "" {
				return errVerificationFence
			}
			return store.ErrSkipWrite
		}
		if s.Intent == "" || s.LeaseDigest == "" {
			return errVerificationFence
		}
		switch state {
		case checkOpen:
			if s.LeaseDigest == verificationDigest([]byte(a.lease)) {
				return store.ErrSkipWrite
			}
			// A scheduled immutable read can replace a stale open nonce
			// directly under the claim lock. Never reopen a closed failure.
			if a.scheduled && v.Path != "" {
				return store.ErrSkipWrite
			}
			state = checkUnknown
			if v.Path != "" {
				state = checkUnavailable
			}
			s.State = string(state)
			return nil
		case checkUnavailable:
			if v.Path == "" {
				return errVerificationFence
			}
		case checkPassed, checkFailed, checkUnknown, checkNotDispatched:
		default:
			return errVerificationFence
		}
		return store.ErrSkipWrite
	})
	if errors.Is(err, errVerificationFence) {
		return checkDenied, time.Time{}, ""
	}
	if err != nil {
		return checkReconcile, time.Time{}, ""
	}
	return state, deadline, nonce
}

// execute is internal to verification and has no public route. begin
// may return false on either a refusal or a lost acknowledgement. Keep
// the transaction outcome separate from the raw verifier's result.
func (a verificationAttempt) execute(ctx context.Context, v sandboxVerification, b verificationBackend) verificationResult {
	v.Argv = slices.Clone(v.Argv)
	state, deadline, prior := a.observe(ctx, v)
	resumeRead := a.scheduled && v.Path != "" && state == checkOpen
	if !resumeRead && state != checkReady && state != checkUnavailable && state != checkNotDispatched {
		return state
	}
	if a.scheduled && !resumeRead && state != checkReady {
		return state
	}
	ctx, cancelDispatch := context.WithDeadline(ctx, deadline)
	defer cancelDispatch()
	id := randomToken()
	var claimed verificationResult
	var beginErr error
	outcome := v.run(ctx, b, func(check sandboxVerification) bool {
		claimed, beginErr = a.claim(ctx, check, id)
		return beginErr == nil && claimed == checkReady
	})
	if claimed == "" {
		return outcome
	}
	if errors.Is(beginErr, errVerificationFence) {
		return checkDenied
	}
	// The dispatch context may be cancelled. A short independent cleanup
	// context still requires the same current authority inside the transaction.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if beginErr != nil {
		// We know this invocation never called the backend. Close only our
		// own nonce, never an earlier in-flight command.
		result := a.settle(cleanup, v, id, checkNotDispatched)
		if result == checkReconcile {
			// Rollback, concurrent ownership or another receipt. Reread even
			// when begin failed before invoking its callback.
			current, _, nonce := a.observe(cleanup, v)
			if current == checkNotDispatched && nonce == id {
				return checkNotDispatched
			}
			if current == state && nonce == prior {
				return checkNotRecorded
			}
		}
		return result
	}
	if claimed != checkReady {
		return claimed
	}
	return a.settle(cleanup, v, id, outcome)
}
