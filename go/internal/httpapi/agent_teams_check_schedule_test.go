package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

type profileFixture struct {
	verificationRows
	read func() (api.UserAccess, error)
}

func (f profileFixture) VerificationProfile() (api.UserAccess, error) { return f.read() }
func (f *faultRows) VerificationProfile() (api.UserAccess, error) {
	return f.verificationRows.(interface {
		VerificationProfile() (api.UserAccess, error)
	}).VerificationProfile()
}

func TestTeamVerificationScheduler(t *testing.T) {
	schedulerScenarios(t, func(t *testing.T) (store.Documents, verificationTx) {
		db := store.New()
		// Single scheduled worker per tick. The storage draft supplies the
		// transaction in the joined file and PostgreSQL tests.
		return db, func(ctx context.Context, run, action, actor string, apply func(verificationRows) error) error {
			return apply(profileFixture{db, func() (api.UserAccess, error) { return db.AccessFor(actor) }})
		}
	})
}

func schedulerScenarios(t *testing.T, open verificationFactory) {
	ctx := context.Background()
	for _, mode := range []string{"fair", "single pool", "short file", "stale budget", "no command support", "subsecond", "token limit", "preflight error", "no reader", "member", "nonmember", "owner only", "membership revoked", "no file backend", "transient profile", "missing profile", "file takeover", "access loss", "cancel", "completed coordinator", "stale unavailable", "stale undispatched", "no backend", "ordered", "renew", "exhausted", "denied", "failed", "takeover", "lost advance", "deadline", "disabled", "tampered", "revoked during call"} {
		t.Run(mode, func(t *testing.T) {
			docs, tx := open(t)
			db := docs.(store.Repository)
			run := agentteam.Run{ID: "batch", Subject: "person", Roles: []string{auth.RoleAdmin}, ProjectID: "prj-demo", CoordinatorID: "coordinator", WorkerIDs: []string{"coordinator", "one", "two"}, Status: agentteam.RunRunning, CreatedAt: time.Now().UTC()}
			if mode == "member" || mode == "nonmember" || mode == "owner only" || mode == "membership revoked" {
				if mode == "owner only" {
					project, err := db.CreateProject(api.CreateProjectRequest{Name: "Owned fixture", OwnerSubject: run.Subject}, "admin")
					if err != nil {
						t.Fatal(err)
					}
					run.ProjectID = project.ID
				}
				project := run.ProjectID
				if mode == "nonmember" || mode == "owner only" {
					project = "other"
				}
				if _, err := db.UpsertUserAccess(run.Subject, api.UpsertUserAccessRequest{Role: auth.RoleEngineer, Services: []string{"agents"}, ProjectIDs: []string{project}}, "admin"); err != nil {
					t.Fatal(err)
				}
			} else if mode != "missing profile" {
				if _, err := db.UpsertUserAccess(run.Subject, api.UpsertUserAccessRequest{Role: auth.RoleAdmin}, "admin"); err != nil {
					t.Fatal(err)
				}
			}
			run.Snapshot.Team.Limits = agentteam.TeamLimits{MaxSeconds: 600, MaxTokens: 100, MaxConcurrentWorkers: 1}
			for _, name := range []string{"one", "two"} {
				run.Snapshot.Members = append(run.Snapshot.Members, agentteam.MemberSnapshot{ID: name, Revision: 1, DefinitionContent: agentteam.DefinitionContent{Name: name, Workspace: "sandbox", Limits: agentteam.DefinitionLimits{MaxTurns: 3, MaxSeconds: 120, MaxTokens: 50}}})
			}
			run.ContentSHA256, _ = agentteam.ContentSHA256(run.Snapshot)
			hash := verificationDigest([]byte("task"))
			first := "sbx-" + strings.Repeat("a", 24)
			second := "sbx-" + strings.Repeat("b", 24)
			defs := []scheduledCandidate{
				{Step: "build", Worker: "one", Agent: "one", TaskDigest: hash, WorkspaceDigest: hash, OutputRef: "ref-1", Checks: []sandboxVerification{{ID: first, Argv: []string{"test", "output"}}, {ID: first, Path: "result"}}},
				{Step: "publish", DependsOn: []string{"build"}, Worker: "two", Agent: "two", TaskDigest: hash, WorkspaceDigest: hash, OutputRef: "ref-2", Checks: []sandboxVerification{{ID: second, Path: "result"}}},
			}
			if mode == "short file" || mode == "no file backend" || mode == "file takeover" || mode == "stale unavailable" {
				defs[0].Checks[0] = sandboxVerification{ID: first, Path: "result"}
			}
			if mode == "fair" || mode == "single pool" {
				defs[1].DependsOn = nil
			}
			if mode == "stale budget" {
				defs[0].Checks = defs[0].Checks[:1]
			}
			if mode == "failed" {
				defs[0].Checks[1].Path = "missing"
			}
			if err := prepareChecks(&run, defs); err != nil {
				t.Fatal(err)
			}
			if prepareChecks(&run, defs) == nil {
				t.Fatal("reinitialized")
			}
			if mode == "no file backend" || mode == "file takeover" || mode == "takeover" || mode == "deadline" || mode == "cancel" || mode == "stale unavailable" || mode == "stale undispatched" {
				slot := run.Verification["build"]
				slot.State, slot.Intent, slot.LeaseDigest = string(checkOpen), "old", hash
				if mode == "stale unavailable" {
					slot.State = string(checkUnavailable)
				}
				if mode == "stale undispatched" {
					slot.State = string(checkNotDispatched)
				}
				if mode == "cancel" {
					run.Status = agentteam.RunCancelling
				}
				run.Verification["build"] = slot
			}
			if mode == "deadline" {
				run.CreatedAt = run.CreatedAt.Add(-time.Hour)
			}
			if mode == "tampered" {
				defs[0].Checks[0].Argv[0] = "changed"
			}
			put := func(kind, id string, item any) {
				t.Helper()
				if _, err := db.UpdateDocument(kind, id, func(json.RawMessage) (any, error) { return item, nil }, "", ""); err != nil {
					t.Fatal(err)
				}
			}
			put(teamRunKind, run.ID, run)
			coord := agentteam.Worker{ID: run.CoordinatorID, RunID: run.ID, ProjectID: run.ProjectID, Role: agentteam.RoleCoordinator, Status: agentteam.WorkerQueued}
			if mode == "completed coordinator" {
				coord.Status = agentteam.WorkerCompleted
			}
			put(teamWorkerKind, coord.ID, coord)
			for _, c := range defs {
				put(teamWorkerKind, c.Worker, agentteam.Worker{ID: c.Worker, Agent: c.Agent, RunID: run.ID, ProjectID: run.ProjectID, Role: agentteam.RoleWorker, Status: agentteam.WorkerQueued, SandboxID: c.Checks[0].ID})
			}
			if mode == "short file" || mode == "subsecond" || mode == "token limit" {
				_, err := store.UpdateDoc(db, teamWorkerKind, "one", func(w agentteam.Worker, exists bool) (agentteam.Worker, error) {
					if mode == "short file" || mode == "subsecond" {
						w.ActiveMillis = 119010
					} else {
						w.Usage.InputTokens = 50
					}
					return w, nil
				}, "", "")
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "preflight error" {
				original := tx
				fail := true
				tx = func(ctx context.Context, id, action, actor string, f func(verificationRows) error) error {
					if action == "team_run.verification_observe" && fail {
						fail = false
						return lostAck
					}
					return original(ctx, id, action, actor, f)
				}
			}
			probe := new(checkProbe)
			allow := mode != "denied"
			if mode == "renew" || mode == "exhausted" {
				probe.onCommand = func() {
					_, err := store.UpdateDoc(db, teamWorkerKind, "one", func(w agentteam.Worker, exists bool) (agentteam.Worker, error) {
						now := time.Now().UTC()
						w.ActiveMillis += now.Sub(*w.ActiveSince).Milliseconds()
						if mode == "exhausted" {
							w.ActiveMillis = 120000
						}
						w.ActiveSince = &now
						return w, nil
					}, "", "")
					if err != nil {
						t.Error(err)
					}
				}
			}
			if mode == "no reader" {
				original := tx
				tx = func(ctx context.Context, id, action, actor string, apply func(verificationRows) error) error {
					return original(ctx, id, action, actor, func(rows verificationRows) error { return apply(struct{ verificationRows }{rows}) })
				}
			}
			if mode == "membership revoked" {
				probe.onCommand = func() {
					if _, err := db.UpsertUserAccess(run.Subject, api.UpsertUserAccessRequest{Role: auth.RoleEngineer, Services: []string{"agents"}, ProjectIDs: []string{"other"}}, "admin"); err != nil {
						t.Error(err)
					}
				}
			}
			if mode == "access loss" {
				probe.onCommand = func() {
					if _, err := db.UpsertUserAccess(run.Subject, api.UpsertUserAccessRequest{Role: auth.RoleEngineer, Disabled: true}, "admin"); err != nil {
						t.Error(err)
					}
				}
			}
			if mode == "revoked during call" {
				probe.onCommand = func() { allow = false }
			}
			if mode == "transient profile" {
				original := tx
				failures := 0
				tx = func(ctx context.Context, id, action, actor string, f func(verificationRows) error) error {
					return original(ctx, id, action, actor, func(rows verificationRows) error {
						if probe.calls.Load() == 1 && failures == 0 {
							return f(profileFixture{rows, func() (api.UserAccess, error) { failures++; return api.UserAccess{}, lostAck }})
						}
						return f(rows)
					})
				}
			}
			if mode == "lost advance" {
				tx = faultVerification(tx, "advance", false, 1)
			}
			driver := &verificationSchedule{tx: tx, backend: probe, load: func(agentteam.Run) ([]scheduledCandidate, bool) { return defs, true }, permit: func(pr auth.Principal, r agentteam.Run, w agentteam.Worker, c scheduledCandidate, index int) bool {
				if (mode == "fair" || mode == "single pool") && c.Worker == "one" {
					return false
				}
				return allow && pr.Subject == run.Subject && w.ID == c.Worker
			}}
			read := func() agentteam.Run {
				r, err := store.GetDoc[agentteam.Run](db, teamRunKind, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			tick := func() agentteam.Run {
				// Recreate the engine each time to exclude process-local progress.
				e := newTeamEngine(&Server{store: db}, randomToken())
				if mode != "disabled" {
					e.verification = driver
				}
				r := read()
				if mode == "no command support" {
					driver.backend = struct{ verificationBackend }{probe}
				}
				if mode == "no file backend" || mode == "no backend" {
					driver.backend = nil
				}
				switch mode {
				case "cancel":
					e.settleRun(ctx, r, teamWorkers(db, r))
				case "stale unavailable", "stale undispatched":
					e.runWorker(ctx, r.ID, "one", false)
				default:
					e.driveRun(ctx, r, teamWorkers(db, r))
				}
				e.wg.Wait()
				for _, w := range teamWorkers(db, r) {
					if w.LeaseToken != "" || w.LeaseOwner != "" || w.Turns != 0 {
						t.Fatal("lease retained or model invoked", w.ID)
					}
				}
				return read()
			}
			if mode == "fair" || mode == "single pool" {
				// Keep the first preflight in the pool until the scan has
				// offered both workers. No sleeps or goroutine ordering needed.
				original := driver.tx
				gate := make(chan struct{})
				driver.tx = func(ctx context.Context, id, action, actor string, f func(verificationRows) error) error {
					if action == "team_run.verification_observe" {
						select {
						case <-gate:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return original(ctx, id, action, actor, f)
				}
				scan := func() {
					e := newTeamEngine(&Server{store: db}, randomToken())
					e.verification = driver
					n := 4
					if mode == "single pool" {
						n = 1
					}
					e.sem = make(chan struct{}, n)
					r := read()
					e.driveRun(ctx, r, teamWorkers(db, r))
					active := len(e.sem)
					close(gate)
					e.wg.Wait()
					if active != 1 {
						t.Fatal("wrong number admitted", active)
					}
					gate = make(chan struct{})
				}
				scan()
				if probe.calls.Load() != 0 {
					t.Fatal("denied worker ran")
				}
				scan()
				scan()
				r := read()
				if r.Verification["publish"].State != string(checkPassed) || r.Verification["build"].State != string(checkReady) || probe.calls.Load() != 1 {
					t.Fatal("independent sibling starved")
				}
				return
			}
			r := tick()
			slot := r.Verification["build"]
			if r.Verification["publish"].State != string(checkReady) {
				t.Fatal("early dependency")
			}
			switch mode {
			case "cancel":
				if r.Status != agentteam.RunCancelled || r.SettledAt == nil || slot.State != string(checkUnknown) || probe.calls.Load() != 0 {
					t.Fatal(r.Status, slot.State)
				}
				return
			case "completed coordinator":
				e := newTeamEngine(&Server{store: db}, "other")
				e.finishRun(r.ID, "premature")
				if r.Status != agentteam.RunRunning || read().Status != agentteam.RunRunning || probe.calls.Load() != 1 {
					t.Fatal("premature completion or skipped verification")
				}
				return
			case "stale unavailable", "stale undispatched":
				if slot.Intent != "old" || slot.State != run.Verification["build"].State || probe.calls.Load() != 0 {
					t.Fatal("stale retry")
				}
				return
			case "missing profile", "nonmember", "owner only":
				if r.Status != agentteam.RunFailed || r.Error != agentteam.ErrOwnerAccessLost || tick().Status != agentteam.RunFailed || probe.calls.Load() != 0 {
					t.Fatal("authorization failure not terminal", r.Status, r.Error)
				}
				return
			case "stale budget":
				if slot.State != string(checkPassed) {
					t.Fatal(slot.State)
				}
				e := newTeamEngine(&Server{store: db}, "stale")
				e.verification = driver
				workers := teamWorkers(db, r)
				for i := range workers {
					if workers[i].ID == "one" {
						workers[i].ActiveMillis = 120000
					}
				}
				e.driveRun(ctx, run, workers)
				e.wg.Wait()
				if read().Status != agentteam.RunRunning || probe.calls.Load() != 1 {
					t.Fatal("stale scan terminated verified run")
				}
				return
			case "preflight error":
				if slot.State != string(checkReady) || probe.calls.Load() != 0 || tick().Verification["build"].State != string(checkPassed) || probe.calls.Load() != 1 {
					t.Fatal("bad preflight recovery")
				}
				return
			case "short file":
				if slot.State != string(checkPassed) || r.Status != agentteam.RunRunning || probe.calls.Load() != 1 {
					t.Fatal("short file refused", slot.State)
				}
				return
			case "subsecond", "token limit":
				if r.Error != agentteam.ErrBudgetExceeded || tick().Status != agentteam.RunFailed || probe.calls.Load() != 0 {
					t.Fatal("spent budget not stopped", r.Error)
				}
				return
			case "no command support", "no reader", "no file backend", "no backend":
				again := tick()
				workers := teamWorkers(db, again)
				for _, w := range workers {
					if !w.UpdatedAt.IsZero() {
						t.Fatal("leased without backend")
					}
				}
				if probe.calls.Load() != 0 || again.Verification["build"].State != run.Verification["build"].State {
					t.Fatal("changed without backend")
				}
				return
			case "disabled", "denied", "tampered":
				if probe.calls.Load() != 0 || slot.State != string(checkReady) {
					t.Fatal("fail open", slot.State)
				}
				return
			case "deadline", "takeover":
				if slot.State != string(checkUnknown) || probe.calls.Load() != 0 || mode == "deadline" && r.Error != agentteam.ErrBudgetExceeded {
					t.Fatal(slot.State, r.Error)
				}
				return
			case "membership revoked", "access loss":
				if slot.State != string(checkOpen) || probe.calls.Load() != 1 {
					t.Fatal("recorded after access loss", slot.State)
				}
				stopped := tick()
				if stopped.Error != agentteam.ErrOwnerAccessLost || stopped.Verification["build"].State != string(checkUnknown) || probe.calls.Load() != 1 {
					t.Fatal("lost access did not stop run", stopped.Error)
				}
				return
			case "exhausted":
				if slot.State != string(checkOpen) || probe.calls.Load() != 1 {
					t.Fatal("accepted late receipt", slot.State)
				}
				stopped := tick()
				if stopped.Status != agentteam.RunFailed || stopped.Error != agentteam.ErrBudgetExceeded || stopped.Verification["build"].State != string(checkUnknown) || probe.calls.Load() != 1 {
					t.Fatal("exhaustion did not seal intent", stopped.Error)
				}
				return
			case "revoked during call":
				if slot.State != string(checkOpen) || probe.calls.Load() != 1 {
					t.Fatal(slot.State)
				}
				allow = true
				if tick().Verification["build"].State != string(checkUnknown) || probe.calls.Load() != 1 {
					t.Fatal("replayed")
				}
				return
			}
			if slot.State != string(checkPassed) || probe.calls.Load() != 1 {
				t.Fatal("first check", slot.State, probe.calls.Load())
			}
			r = tick()
			slot = r.Verification["build"]
			if slot.Index != 1 || len(slot.Passed) != 1 || slot.State != string(checkReady) || probe.calls.Load() != 1 {
				t.Fatal("advance", slot.Index, slot.State)
			}
			malformed := read()
			bad := malformed.Verification["build"]
			bad.Passed[0].Check = "bad"
			malformed.Verification["build"] = bad
			if _, _, ok := driver.batch(malformed); ok {
				t.Fatal("accepted forged prefix")
			}
			r = tick()
			_, p, ok := driver.batch(r)
			if !ok {
				t.Fatal("bad restored plan")
			}
			if mode == "failed" {
				if p.Status("build") != "failed" || tick().Verification["publish"].State != string(checkReady) || probe.calls.Load() != 2 {
					t.Fatal("failure bypass")
				}
				return
			}
			refs, err := p.Inputs("publish")
			if err != nil || len(refs) != 1 || refs[0] != "ref-1" || probe.calls.Load() != 2 {
				t.Fatal("dependency not unlocked", refs, err)
			}
			r = tick()
			_, p, ok = driver.batch(r)
			if !ok || p.Status("publish") != "verified" {
				t.Fatal("missing result")
			}
			tick()
			if probe.calls.Load() != 3 {
				t.Fatal("duplicate dispatch")
			}
		})
	}
}

func TestTeamVerificationPool(t *testing.T) {
	h := newTeamHarness(t, store.New())
	e := h.engine
	e.sem = make(chan struct{}, 4)
	id := h.start(h.team([]string{h.definition("one", nil)}, nil), false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer func() { cancel(); e.wg.Wait() }()
	entered := make(chan string, 4)
	block := func(run string) func() bool {
		return func() bool {
			entered <- run
			<-ctx.Done()
			return false
		}
	}
	e.launchWhen(ctx, "a", "a1", false, 1, block("a"))
	e.launchWhen(ctx, "a", "a2", false, 1, block("a"))
	e.launchWhen(ctx, "b", "b1", false, 4, block("b"))
	e.launchWhen(ctx, "b", "b2", false, 4, block("b"))
	seen := map[string]bool{}
	for range 2 {
		select {
		case run := <-entered:
			seen[run] = true
		case <-ctx.Done():
			t.Fatal("admission blocked")
		}
	}
	if !seen["a"] || !seen["b"] || len(e.sem) != 2 {
		t.Fatal("preflight capacity exceeded")
	}
	started := make(chan struct{}, 1)
	h.runner.set(func(context.Context, turnRequest) (turnResponse, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		return reply("", finishCall("done")), nil
	})
	e.launch(ctx, id, h.run(id).CoordinatorID, false)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("ordinary worker starved")
	}
	cancel()
	e.wg.Wait()
	if e.checks.total != 0 || len(e.checks.perRun) != 0 || len(e.sem) != 0 {
		t.Fatal("pool capacity leaked")
	}
}
