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
)

func TestTeamVerificationScheduler(t *testing.T) {
	schedulerScenarios(t, func(t *testing.T) (store.Documents, verificationTx) {
		db := store.New()
		// Single scheduled worker per tick. The storage draft supplies the
		// transaction in the joined file and PostgreSQL tests.
		return db, bindVerification(func(ctx context.Context, run, action, actor string, apply func(store.Documents) error) error {
			return apply(db)
		})
	})
}

func schedulerScenarios(t *testing.T, open verificationFactory) {
	ctx := context.Background()
	for _, mode := range []string{"ordered", "renew", "exhausted", "denied", "failed", "takeover", "lost advance", "deadline", "disabled", "tampered", "revoked during call"} {
		t.Run(mode, func(t *testing.T) {
			docs, tx := open(t)
			db := docs.(store.Repository)
			run := agentteam.Run{ID: "batch", Subject: "person", Roles: []string{auth.RoleAdmin}, ProjectID: "prj-demo", CoordinatorID: "coordinator", WorkerIDs: []string{"one", "two"}, Status: agentteam.RunRunning, CreatedAt: time.Now().UTC()}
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
			if mode == "failed" {
				defs[0].Checks[1].Path = "missing"
			}
			if err := prepareChecks(&run, defs); err != nil {
				t.Fatal(err)
			}
			if prepareChecks(&run, defs) == nil {
				t.Fatal("reinitialized")
			}
			if mode == "takeover" || mode == "deadline" {
				slot := run.Verification["build"]
				slot.State, slot.Intent, slot.LeaseDigest = string(checkOpen), "old", hash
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
			for _, c := range defs {
				put(teamWorkerKind, c.Worker, agentteam.Worker{ID: c.Worker, Agent: c.Agent, RunID: run.ID, ProjectID: run.ProjectID, Role: agentteam.RoleWorker, Status: agentteam.WorkerQueued, SandboxID: c.Checks[0].ID})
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
			if mode == "revoked during call" {
				probe.onCommand = func() { allow = false }
			}
			if mode == "lost advance" {
				tx = faultVerification(tx, "advance", false, 1)
			}
			driver := &verificationSchedule{tx: tx, backend: probe, load: func(agentteam.Run) ([]scheduledCandidate, bool) { return defs, true }, permit: func(pr auth.Principal, r agentteam.Run, w agentteam.Worker, c scheduledCandidate, index int) bool {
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
				e.driveRun(ctx, r, teamWorkers(db, r))
				e.wg.Wait()
				for _, w := range teamWorkers(db, r) {
					if w.LeaseToken != "" || w.LeaseOwner != "" || w.Turns != 0 {
						t.Fatal("lease retained or model invoked", w.ID)
					}
				}
				return read()
			}
			r := tick()
			slot := r.Verification["build"]
			if r.Verification["publish"].State != string(checkReady) {
				t.Fatal("early dependency")
			}
			switch mode {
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
			case "exhausted":
				if slot.State != string(checkOpen) || probe.calls.Load() != 1 {
					t.Fatal("accepted late receipt", slot.State)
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
