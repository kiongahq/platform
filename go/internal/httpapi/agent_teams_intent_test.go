package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/store"
)

// This draft has no multi-row storage adapter yet. Serialize the real file
// store's single run write for local tests. The same scenarios can be run
// with the gateway's WithTeamRun adapter on file and PostgreSQL.
func TestTeamVerificationJournal(t *testing.T) {
	verificationScenarios(t, func(t *testing.T) (store.Documents, verificationTx) {
		path := filepath.Join(t.TempDir(), "state")
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var lock sync.Mutex
		tx := bindVerification(func(ctx context.Context, run, action, actor string, apply func(store.Documents) error) error {
			lock.Lock()
			defer lock.Unlock()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			current, err := store.Open(path)
			if err != nil {
				return err
			}
			return apply(current)
		})
		return db, tx
	})
}

type checkProbe struct {
	calls       atomic.Int32
	onCommand   func()
	unavailable bool
}

func (p *checkProbe) verifyCommand(context.Context, string, sandboxExecRequest) (commandEvidence, error) {
	p.calls.Add(1)
	if p.onCommand != nil {
		p.onCommand()
	}
	return commandEvidence{Exit: new(int), Timeout: new(bool)}, nil
}
func (p *checkProbe) Files(context.Context, string, string) (sandboxFiles, error) {
	p.calls.Add(1)
	if p.unavailable {
		return sandboxFiles{}, errors.New("listing failed")
	}
	return sandboxFiles{Entries: []sandboxEntry{{Name: "result", Type: "file"}}}, nil
}

type verificationFactory func(*testing.T) (store.Documents, verificationTx)

func verificationSeed(t *testing.T, open verificationFactory, file bool) (verificationAttempt, sandboxVerification, store.Documents) {
	t.Helper()
	db, tx := open(t)
	v := sandboxVerification{ID: "sbx-" + strings.Repeat("a", 24), Argv: []string{"test", "private fixture"}}
	if file {
		v.Argv = nil
		v.Path = "result"
	}
	a := verificationAttempt{tx: tx, run: "run", project: "project", subject: "owner", step: "step", owner: "gateway", lease: "lease", pin: agentteam.VerificationPin{Revision: 2, Attempt: 1, Worker: "worker", Candidate: verificationDigest([]byte("output")), Check: v.digest()},
		allowed: func(agentteam.Run, agentteam.Worker, sandboxVerification) bool { return true }}
	run := agentteam.Run{ID: a.run, ProjectID: a.project, Subject: a.subject, WorkerIDs: []string{a.pin.Worker}, CreatedAt: time.Now().UTC(), Status: agentteam.RunRunning,
		Verification: map[string]agentteam.VerificationSlot{a.step: {VerificationPin: a.pin, State: string(checkReady)}}}
	run.Snapshot.Team.Limits = agentteam.TeamLimits{MaxSeconds: 600, MaxTokens: 100}
	var err error
	run.ContentSHA256, err = agentteam.ContentSHA256(run.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().UTC().Add(time.Minute)
	worker := agentteam.Worker{ID: a.pin.Worker, ProjectID: a.project, Role: agentteam.RoleWorker, RunID: a.run, LeaseOwner: a.owner, LeaseToken: a.lease, LeaseExpiresAt: &expires, Status: agentteam.WorkerRunning, SandboxID: v.ID}
	for kind, item := range map[string]struct {
		id  string
		row any
	}{teamRunKind: {a.run, run}, teamWorkerKind: {worker.ID, worker}} {
		if _, err := db.UpdateDocument(kind, item.id, func(json.RawMessage) (any, error) { return item.row, nil }, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	return a, v, db
}

func takeVerificationLease(t *testing.T, a verificationAttempt) verificationAttempt {
	t.Helper()
	a.lease = randomToken()
	err := a.tx(context.Background(), a.run, "team_run.worker_acquired", a.subject, func(rows verificationRows) error {
		if _, err := rows.UpdateDocument(teamRunKind, a.run, func(json.RawMessage) (any, error) { return nil, store.ErrSkipWrite }, "", ""); err != nil {
			return err
		}
		_, err := rows.UpdateDocument(teamWorkerKind, a.pin.Worker, func(raw json.RawMessage) (any, error) {
			var worker agentteam.Worker
			if err := json.Unmarshal(raw, &worker); err != nil {
				return nil, err
			}
			worker.LeaseToken = a.lease
			return worker, nil
		}, "", "")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

var lostAck = errors.New("commit response lost")

type faultRows struct {
	verificationRows
	rollback bool
	wrote    bool
}

func (f *faultRows) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	return f.verificationRows.UpdateDocument(kind, id, func(raw json.RawMessage) (any, error) {
		row, err := fn(raw)
		if err == nil {
			f.wrote = true
			if f.rollback {
				return nil, lostAck
			}
		}
		return row, err
	}, action, actor)
}

// Inject the same ambiguous error on both sides of the commit boundary.
func faultVerification(tx verificationTx, phase string, rollback bool, remaining int) verificationTx {
	return func(ctx context.Context, run, action, actor string, apply func(verificationRows) error) error {
		if remaining == 0 || action != "team_run.verification_"+phase {
			return tx(ctx, run, action, actor, apply)
		}
		f := &faultRows{rollback: rollback}
		err := tx(ctx, run, action, actor, func(rows verificationRows) error { f.verificationRows = rows; return apply(f) })
		if f.wrote {
			remaining--
			if err == nil {
				return lostAck
			}
		}
		return err
	}
}

func verificationScenarios(t *testing.T, open verificationFactory) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, phase string
		rollback    bool
		want        verificationResult
		calls       int32
	}{
		{"lost intent", "intent", false, checkNotDispatched, 0},
		{"absent intent", "intent", true, checkNotRecorded, 0},
		{"lost receipt", "receipt", false, checkPassed, 1},
		{"absent receipt", "receipt", true, checkPassed, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, v, _ := verificationSeed(t, open, false)
			original := a
			a.tx = faultVerification(a.tx, tc.phase, tc.rollback, 1)
			probe := new(checkProbe)
			if got := a.execute(ctx, v, probe); got != tc.want || probe.calls.Load() != tc.calls {
				t.Fatal(got, probe.calls.Load())
			}
			next := takeVerificationLease(t, original)
			state, _ := next.reconcile(ctx, v)
			if tc.want == checkNotRecorded {
				if state != checkReady {
					t.Fatal(state)
				}
			} else if tc.want == checkNotDispatched {
				if state != tc.want || next.execute(ctx, v, probe) != checkPassed || probe.calls.Load() != 1 {
					t.Fatal("unstarted check stranded", state)
				}
			} else if state != tc.want || next.execute(ctx, v, probe) != state || probe.calls.Load() != tc.calls {
				t.Fatal("non-idempotent recovery", state)
			}
		})
	}
	for _, file := range []bool{false, true} {
		name := "command"
		if file {
			name = "file"
		}
		t.Run(name+" takeover", func(t *testing.T) {
			a, v, _ := verificationSeed(t, open, file)
			if got, err := a.claim(ctx, v, "original"); err != nil || got != checkReady {
				t.Fatal(got, err)
			}
			p := new(checkProbe)
			if a.execute(ctx, v, p) != checkOpen {
				t.Fatal("same lease reentered")
			}
			next := takeVerificationLease(t, a)
			if a.settle(ctx, v, "original", checkPassed) != checkReconcile {
				t.Fatal("late success accepted")
			}
			recovered, _ := next.reconcile(ctx, v)
			if file {
				if recovered != checkUnavailable || next.execute(ctx, v, p) != checkPassed || p.calls.Load() != 1 {
					t.Fatal(recovered, p.calls.Load())
				}
			} else if recovered != checkUnknown || next.execute(ctx, v, p) != checkUnknown || p.calls.Load() != 0 {
				t.Fatal(recovered, p.calls.Load())
			}
		})
	}
	t.Run("listing after intent", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, true)
		p := &checkProbe{unavailable: true}
		if a.execute(ctx, v, p) != checkUnavailable {
			t.Fatal("false evidence")
		}
		if got, _ := a.reconcile(ctx, v); got != checkUnavailable {
			t.Fatal(got)
		}
		p.unavailable = false
		if a.execute(ctx, v, p) != checkPassed || p.calls.Load() != 2 {
			t.Fatal("no pure retry")
		}
	})
	t.Run("no backend no intent", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		if a.execute(ctx, v, defaultTeamSandbox) != checkUnavailable {
			t.Fatal("unsupported manager")
		}
		if got, _ := a.reconcile(ctx, v); got != checkReady {
			t.Fatal(got)
		}
	})
	t.Run("same holder closes after receipt failures", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		a.tx = faultVerification(a.tx, "receipt", true, 2)
		p := new(checkProbe)
		if got := a.execute(ctx, v, p); got != checkPassed || a.execute(ctx, v, p) != got || p.calls.Load() != 1 {
			t.Fatal(got)
		}
	})
	t.Run("final receipt response lost", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		original := a
		a.tx = faultVerification(faultVerification(a.tx, "receipt", true, 2), "receipt", false, 3)
		p := new(checkProbe)
		if got := a.execute(ctx, v, p); got != checkReconcile || takeVerificationLease(t, original).execute(ctx, v, p) != checkPassed || p.calls.Load() != 1 {
			t.Fatal(got)
		}
	})
	t.Run("final file receipt retains listing failure", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, true)
		a.tx = faultVerification(a.tx, "receipt", true, 2)
		p := &checkProbe{unavailable: true}
		if got := a.execute(ctx, v, p); got != checkUnavailable {
			t.Fatal(got)
		}
		if state, _ := a.reconcile(ctx, v); state != checkUnavailable {
			t.Fatal(state)
		}
		p.unavailable = false
		if got := a.execute(ctx, v, p); got != checkPassed || p.calls.Load() != 2 {
			t.Fatal(got)
		}
	})
	t.Run("file not dispatched retries", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, true)
		a.tx = faultVerification(a.tx, "intent", false, 1)
		p := new(checkProbe)
		if got := a.execute(ctx, v, p); got != checkNotDispatched || p.calls.Load() != 0 || a.execute(ctx, v, p) != checkPassed || p.calls.Load() != 1 {
			t.Fatal(got)
		}
	})
	for _, prior := range []verificationResult{checkUnavailable, checkNotDispatched} {
		t.Run("rollback from "+string(prior), func(t *testing.T) {
			a, v, _ := verificationSeed(t, open, prior == checkUnavailable)
			if _, err := a.claim(ctx, v, "previous"); err != nil {
				t.Fatal(err)
			}
			if got := a.settle(ctx, v, "previous", prior); got != prior {
				t.Fatal(got)
			}
			a.tx = faultVerification(a.tx, "intent", true, 1)
			p := new(checkProbe)
			if got := a.execute(ctx, v, p); got != checkNotRecorded || p.calls.Load() != 0 {
				t.Fatal(got)
			}
			if got, _ := a.reconcile(ctx, v); got != prior {
				t.Fatal(got)
			}
			if got := a.execute(ctx, v, p); got != checkPassed || p.calls.Load() != 1 {
				t.Fatal(got)
			}
		})
	}
	t.Run("lost claim and lost close acknowledgements", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		original := a
		fault := faultVerification(faultVerification(a.tx, "intent", false, 1), "receipt", false, 1)
		receipts := 0
		a.tx = func(ctx context.Context, run, action, actor string, apply func(verificationRows) error) error {
			if action == "team_run.verification_receipt" {
				receipts++
				// Initial observation, lost close, two failed retries, then recovered read.
				if receipts == 3 || receipts == 4 {
					return lostAck
				}
			}
			return fault(ctx, run, action, actor, apply)
		}
		p := new(checkProbe)
		if got := a.execute(ctx, v, p); got != checkNotDispatched || receipts != 5 || p.calls.Load() != 0 {
			t.Fatal(got, receipts, p.calls.Load())
		}
		if stored, _ := original.reconcile(ctx, v); stored != checkNotDispatched {
			t.Fatal(stored)
		}
	})
	for _, closed := range []verificationResult{checkUnavailable, checkNotDispatched} {
		t.Run("changed owner same state "+string(closed), func(t *testing.T) {
			a, v, _ := verificationSeed(t, open, closed == checkUnavailable)
			owner := a
			commit := func(id string) {
				if got, err := owner.claim(ctx, v, id); err != nil || got != checkReady {
					t.Fatal(got, err)
				}
				if got := owner.settle(ctx, v, id, closed); got != closed {
					t.Fatal(got)
				}
			}
			commit("before")
			scheduled := a
			scheduled.scheduled = true
			scheduled.refresh = func(verificationRows) error { return nil }
			if _, err := scheduled.claim(ctx, v, "unauthorized"); !errors.Is(err, errVerificationFence) {
				t.Fatal("automatic retry", err)
			}
			fail := faultVerification(a.tx, "intent", true, 1)
			a.tx = func(c context.Context, r, action, actor string, apply func(verificationRows) error) error {
				err := fail(c, r, action, actor, apply)
				if err != nil && action == "team_run.verification_intent" {
					commit("other")
				}
				return err
			}
			probe := new(checkProbe)
			if got := a.execute(ctx, v, probe); got != checkReconcile || probe.calls.Load() != 0 {
				t.Fatal(got)
			}
			if got, _, id := owner.observe(ctx, v); got != closed || id != "other" {
				t.Fatal("competing receipt lost")
			}
		})
	}
	t.Run("receipt store offline", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		original := a
		a.tx = faultVerification(a.tx, "receipt", true, 3)
		p := new(checkProbe)
		if got := a.execute(ctx, v, p); got != checkReconcile {
			t.Fatal(got)
		}
		if takeVerificationLease(t, original).execute(ctx, v, p) != checkUnknown || p.calls.Load() != 1 {
			t.Fatal("command replayed")
		}
	})
	t.Run("lease changes during dispatch", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		var next verificationAttempt
		p := &checkProbe{onCommand: func() { next = takeVerificationLease(t, a) }}
		if got := a.execute(ctx, v, p); got != checkReconcile || next.execute(ctx, v, p) != checkUnknown || p.calls.Load() != 1 {
			t.Fatal(got)
		}
	})
	t.Run("fences", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		p := new(checkProbe)
		for _, alter := range []func(*verificationAttempt){
			func(b *verificationAttempt) { b.project = "other" }, func(b *verificationAttempt) { b.subject = "other" },
			func(b *verificationAttempt) { b.pin.Attempt++ }, func(b *verificationAttempt) { b.pin.Index++ },
			func(b *verificationAttempt) { b.pin.Revision++ }, func(b *verificationAttempt) { b.pin.Candidate = "wrong" },
			func(b *verificationAttempt) { b.lease = "old" }, func(b *verificationAttempt) { b.owner = "other" },
			func(b *verificationAttempt) {
				b.allowed = func(agentteam.Run, agentteam.Worker, sandboxVerification) bool { return false }
			},
		} {
			b := a
			alter(&b)
			if b.execute(ctx, v, p) != checkDenied {
				t.Fatal("fence bypassed")
			}
		}
		v.Argv[0] = "other"
		if a.execute(ctx, v, p) != checkDenied || p.calls.Load() != 0 {
			t.Fatal("changed argument")
		}
	})
	t.Run("lost intent and store unavailable", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		original := a
		fault := faultVerification(a.tx, "intent", false, 1)
		offline := false
		a.tx = func(ctx context.Context, run, action, actor string, apply func(verificationRows) error) error {
			if offline {
				return lostAck
			}
			err := fault(ctx, run, action, actor, apply)
			offline = err != nil
			return err
		}
		p := new(checkProbe)
		if got := a.execute(ctx, v, p); got != checkReconcile || takeVerificationLease(t, original).execute(ctx, v, p) != checkUnknown || p.calls.Load() != 0 {
			t.Fatal(got)
		}
	})
	t.Run("wrong nonce", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		if _, err := a.claim(ctx, v, ""); err == nil {
			t.Fatal("empty nonce")
		}
		if _, err := a.claim(ctx, v, "owner"); err != nil {
			t.Fatal(err)
		}
		if a.settle(ctx, v, "other", checkPassed) != checkReconcile || a.settle(ctx, v, "owner", checkFailed) != checkFailed || a.settle(ctx, v, "owner", checkPassed) != checkReconcile {
			t.Fatal("receipt conflict")
		}
	})
	t.Run("cancel immediately after intent commit", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		original := a
		dispatch, cancel := context.WithCancel(ctx)
		defer cancel()
		a.tx = func(ctx context.Context, run, action, actor string, apply func(verificationRows) error) error {
			err := original.tx(ctx, run, action, actor, apply)
			if action == "team_run.verification_intent" {
				cancel()
			}
			return err
		}
		p := new(checkProbe)
		if got := a.execute(dispatch, v, p); got != checkNotDispatched || p.calls.Load() != 0 || original.execute(ctx, v, p) != checkPassed || p.calls.Load() != 1 {
			t.Fatal(got)
		}
	})
	for _, tc := range []struct {
		name, kind, key string
		value           any
	}{
		{"lease owner", teamWorkerKind, "lease_owner", "other"},
		{"worker role", teamWorkerKind, "role", "coordinator"},
		{"worker membership", teamRunKind, "worker_ids", []string{"other"}},
		{"future run", teamRunKind, "created_at", time.Now().Add(time.Hour)},
		{"worker run", teamWorkerKind, "run_id", "other"},
		{"worker project", teamWorkerKind, "project_id", "other"},
		{"expired", teamWorkerKind, "lease_expires_at", time.Now().Add(-time.Second)},
		{"budget", teamRunKind, "usage", agentteam.Usage{InputTokens: 100}},
		{"settled", teamRunKind, "settled_at", time.Now()},
		{"terminal", teamRunKind, "status", agentteam.RunSucceeded},
		{"worker stopped", teamWorkerKind, "status", agentteam.WorkerCompleted},
		{"sandbox changed", teamWorkerKind, "sandbox_id", "sbx-" + strings.Repeat("b", 24)},
		{"snapshot mismatch", teamRunKind, "content_sha256", "changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, v, db := verificationSeed(t, open, false)
			id := a.run
			if tc.kind == teamWorkerKind {
				id = a.pin.Worker
			}
			_, err := db.UpdateDocument(tc.kind, id, func(raw json.RawMessage) (any, error) {
				var fields map[string]any
				if err := json.Unmarshal(raw, &fields); err != nil {
					return nil, err
				}
				fields[tc.key] = tc.value
				return fields, nil
			}, "", "")
			if err != nil {
				t.Fatal(err)
			}
			p := new(checkProbe)
			if got := a.execute(ctx, v, p); got != checkDenied || p.calls.Load() != 0 {
				t.Fatal(got)
			}
		})
	}
	t.Run("preserve unknown fields", func(t *testing.T) {
		a, v, db := verificationSeed(t, open, false)
		_, err := db.UpdateDocument(teamRunKind, a.run, func(raw json.RawMessage) (any, error) {
			var fields map[string]any
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, err
			}
			fields["future"] = "run"
			slots := fields["verification_slots"].(map[string]any)
			slots[a.step].(map[string]any)["future"] = "slot"
			slots["sibling"] = map[string]any{"future": "sibling"}
			return fields, nil
		}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if got := a.execute(ctx, v, new(checkProbe)); got != checkPassed {
			t.Fatal(got)
		}
		err = a.tx(ctx, a.run, "team_run.verification_receipt", a.subject, func(rows verificationRows) error {
			_, err := rows.UpdateDocument(teamRunKind, a.run, func(raw json.RawMessage) (any, error) {
				var fields map[string]any
				if err := json.Unmarshal(raw, &fields); err != nil {
					return nil, err
				}
				slots := fields["verification_slots"].(map[string]any)
				if fields["future"] != "run" || slots[a.step].(map[string]any)["future"] != "slot" || slots["sibling"].(map[string]any)["future"] != "sibling" {
					return nil, errors.New("lost fields")
				}
				return nil, store.ErrSkipWrite
			}, "", "")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("concurrent claims", func(t *testing.T) {
		a, v, _ := verificationSeed(t, open, false)
		p := new(checkProbe)
		var wg sync.WaitGroup
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res := a.execute(ctx, v, p)
				if res != checkOpen && res != checkPassed {
					t.Error(res)
				}
			}()
		}
		wg.Wait()
		if p.calls.Load() != 1 {
			t.Fatal(p.calls.Load())
		}
	})
}

func TestTeamVerificationPrivacy(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	h := newTeamHarness(t, db)
	team := h.team([]string{h.definition("one", nil)}, nil)
	id := h.start(team, false)
	_, err = store.UpdateDoc(db, teamRunKind, id, func(run agentteam.Run, exists bool) (agentteam.Run, error) {
		run.Verification = map[string]agentteam.VerificationSlot{"step": {Intent: "private-nonce"}}
		return run, nil
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"/messages", "/resume"} {
		raw := h.api("POST", "/api/v1/team-runs/"+id+suffix, "{}", 409)
		if !strings.Contains(string(raw), "verification_locked") {
			t.Fatal("missing freeze")
		}
	}
	for _, suffix := range []string{"/" + id, "?team_id=" + team} {
		raw := string(h.api("GET", "/api/v1/team-runs"+suffix, "", 200))
		if !strings.Contains(raw, id) || strings.Contains(raw, "verification_slots") || strings.Contains(raw, "private-nonce") {
			t.Fatal("checkpoint disclosure or run missing")
		}
	}
}

type freezeAtWrite struct{ store.Repository }

func (s freezeAtWrite) WithTeamRun(ctx context.Context, id, action, actor string, apply func(store.DocumentUpdater) error) error {
	_, err := store.UpdateDoc(s.Repository, teamRunKind, id, func(r agentteam.Run, exists bool) (agentteam.Run, error) {
		r.Verification = map[string]agentteam.VerificationSlot{"step": {State: "working"}}
		return r, nil
	}, "", "")
	if err != nil {
		return err
	}
	return s.Repository.WithTeamRun(ctx, id, action, actor, apply)
}
func TestTeamVerificationConcurrentFreeze(t *testing.T) {
	for _, mode := range []string{"messages", "resume", "finish"} {
		t.Run(mode, func(t *testing.T) {
			db := store.New()
			h := newTeamHarness(t, db)
			id := h.start(h.team([]string{h.definition("one", nil)}, nil), false)
			run := h.run(id)
			w, lease, _, _ := h.engine.acquireLease(run, run.CoordinatorID, false)
			if lease == nil {
				t.Fatal("missing lease")
			}
			w.Inbox = nil
			w.Transcript = nil
			_, err := store.UpdateDoc(db, teamWorkerKind, w.ID, func(agentteam.Worker, bool) (agentteam.Worker, error) { return w, nil }, "", "")
			if err != nil {
				t.Fatal(err)
			}
			h.server.store = freezeAtWrite{db}
			if mode == "finish" {
				if _, err := h.engine.commitFinish(run, w, lease, "", "unchecked"); !errors.Is(err, errLeaseLost) {
					t.Fatal(err)
				}
			} else {
				raw := h.api("POST", "/api/v1/team-runs/"+id+"/"+mode, `{"to":"coordinator","text":"late"}`, 409)
				if !strings.Contains(string(raw), "verification_locked") {
					t.Fatal(string(raw))
				}
			}
			saved, worker := h.run(id), h.worker(w.ID)
			if saved.Verification == nil || saved.Status != agentteam.RunRunning || saved.ResumeCount != run.ResumeCount || worker.Status != w.Status || worker.CompletionGeneration != 0 || len(worker.Inbox) != 0 {
				t.Fatal("unexpected write after verification freeze")
			}
		})
	}
}
