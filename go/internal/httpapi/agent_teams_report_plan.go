package httpapi

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	team "github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
)

// Internal only. The host supplies a transaction, current grants and a
// reservation policy. No coordinator or runner can supply these bindings.
type reportDriver struct {
	drain                                       context.Context
	tx                                          verificationTx
	run, project, subject, owner, lease, worker string
	permit                                      func(auth.Principal, team.Run, team.ReportDefinition) bool
	runner                                      teamRunner
}

type lockedReports struct {
	run     team.Run
	workers map[string]*team.Worker
	now     time.Time
}

func reportText(s string, limit int) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && len(s) <= limit
}

func (l *lockedReports) validate(defs []team.ReportDefinition, initial bool) (string, error) {
	r := l.run
	sha, err := team.ContentSHA256(r.Snapshot)
	limits := r.Snapshot.Team.Limits
	if err != nil || sha != r.ContentSHA256 || len(defs) < 1 || len(defs) > 50 || len(defs)+1 != len(r.WorkerIDs) || len(defs) > limits.MaxWorkersTotal || limits.MaxConcurrentWorkers < 1 {
		return "", errVerificationFence
	}
	swarm := r.Snapshot.Team.Orchestration == team.OrchestrationSwarm
	if swarm && len(defs) != len(r.Snapshot.Members) || !swarm && r.Snapshot.Team.Orchestration != "" && r.Snapshot.Team.Orchestration != team.OrchestrationAdaptive {
		return "", errVerificationFence
	}
	specs := make([]team.StepSpec, 0, len(defs))
	seen := map[string]bool{}
	remaining := limits.MaxTokens - r.Usage.Total()
	for i, d := range defs {
		w := l.workers[d.Worker]
		m, ok := r.Snapshot.Member(d.Agent)
		if !ok || m.ID == "" || m.Revision < 1 || m.Workspace != "none" || len(m.Tools) != 0 || w == nil || seen[d.Worker] || w.Role != team.RoleWorker || w.Agent != d.Agent || w.Task != d.Task || w.SandboxID != "" || !reportText(d.Task, 4000) || !reportText(d.Schema, 16384) {
			return "", errVerificationFence
		}
		if swarm && (len(d.DependsOn) > 0 || r.Snapshot.Members[i].Name != d.Agent) {
			return "", errVerificationFence
		}
		if initial && (w.NotifyPending || w.Turns != 0 || w.CompletionGeneration != 0 || len(w.Transcript)+len(w.Inbox)+len(w.InboxSeen) != 0 || w.Status != team.WorkerQueued || w.LeaseToken != "" || w.Report != "" || w.Usage.Total() != 0 || w.ActiveMillis != 0) {
			return "", errVerificationFence
		}
		if _, err := team.NewReportCheck([]byte(d.Schema)); err != nil {
			return "", errVerificationFence
		}
		seen[d.Worker] = true
		checks := 1
		if j := d.Judge; j != nil {
			if !reportText(j.Rubric, 2000) || !reportText(j.Model, 120) || !(j.Threshold > 0 && j.Threshold <= 1) || j.TokenReserve < 32 || j.TokenReserve > limits.MaxTokens {
				return "", errVerificationFence
			}
			checks++
			if initial {
				remaining -= 3 * j.TokenReserve
			}
		}
		if initial {
			remaining -= m.Limits.MaxTokens
		}
		specs = append(specs, team.StepSpec{ID: d.ID, DependsOn: d.DependsOn, Checks: checks})
	}
	if initial && remaining <= 0 {
		return "", errVerificationFence
	}
	if _, err := team.NewPlan(specs, true); err != nil {
		return "", err
	}
	raw, err := json.Marshal([]any{r.ID, r.ProjectID, r.Subject, r.CoordinatorID, r.CreatedAt, sha, defs, r.Input, r.ReportPlan})
	if err != nil {
		return "", err
	}
	return verificationDigest(raw), nil
}

// Lock all preallocated workers in storage order before the starter profile.
// Re-read the complete sealed definition on every transition, including
// receipts after external work. Only changed top-level keys are replaced.
func (d reportDriver) change(ctx context.Context, action string, initial []team.ReportDefinition, apply func(*lockedReports) error) error {
	if d.tx == nil || d.permit == nil || d.run == "" || d.project == "" || d.subject == "" || d.owner == "" || d.lease == "" {
		return errVerificationFence
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return d.tx(ctx, d.run, "team_run.verification_"+action, d.subject, func(rows verificationRows) error {
		read := func(kind, id string, dst any) error {
			_, err := rows.UpdateDocument(kind, id, func(raw json.RawMessage) (any, error) {
				if json.Unmarshal(raw, dst) != nil {
					return nil, errVerificationFence
				}
				return nil, store.ErrSkipWrite
			}, "", "")
			return err
		}
		l := lockedReports{workers: map[string]*team.Worker{}}
		r := &l.run
		if err := read(teamRunKind, d.run, r); err != nil {
			return err
		}
		if r.ID != d.run || r.ProjectID != d.project || r.Subject != d.subject || r.Status != team.RunRunning || r.SettledAt != nil || len(r.WorkerIDs) > 51 || (initial != nil) != (r.Verification == nil) {
			return errVerificationFence
		}
		ids := slices.Clone(r.WorkerIDs)
		slices.Sort(ids)
		for _, id := range ids {
			if id == "" || l.workers[id] != nil {
				return errVerificationFence
			}
			w := new(team.Worker)
			if err := read(teamWorkerKind, id, w); err != nil {
				return err
			}
			if w.ID != id || w.RunID != r.ID || w.ProjectID != r.ProjectID {
				return errVerificationFence
			}
			l.workers[id] = w
		}
		var usage team.Usage
		for _, v := range l.workers {
			if v.Usage.InputTokens < 0 || v.Usage.OutputTokens < 0 || v.Usage.InputTokens > r.Snapshot.Team.Limits.MaxTokens || v.Usage.OutputTokens > r.Snapshot.Team.Limits.MaxTokens {
				return errVerificationFence
			}
			usage = usage.Add(v.Usage)
		}
		if usage.Total() < r.Usage.Total() {
			return errVerificationFence
		}
		r.Usage = usage
		p, ok := rows.(verificationProfiles)
		if !ok {
			return errVerificationFence
		}
		a, err := p.VerificationProfile()
		if err != nil {
			return err
		}
		pr := auth.Principal{Subject: a.Subject, Roles: []string{a.Role}, Services: a.Services, ProjectIDs: a.ProjectIDs, Disabled: a.Disabled, Provisioned: true}
		l.now = time.Now().UTC()
		coord, w := l.workers[r.CoordinatorID], l.workers[d.worker]
		if !verificationStarter(pr, *r) || coord == nil || coord.Role != team.RoleCoordinator || coord.Status == team.WorkerCompleted || coord.Status == team.WorkerCancelled || coord.Status == team.WorkerFailed || w == nil || w.NotifyPending || w.LeaseOwner != d.owner || w.LeaseToken != d.lease || w.LeaseExpiresAt == nil || !l.now.Before(*w.LeaseExpiresAt) || l.now.Before(r.CreatedAt) || team.TeamBudget(r.Snapshot, r.Usage, r.CreatedAt, l.now) != "" {
			return errVerificationFence
		}
		defs := initial
		if initial == nil {
			if len(r.Verification) > 50 {
				return errVerificationFence
			}
			defs = make([]team.ReportDefinition, len(r.Verification))
			for id, s := range r.Verification {
				b := s.ReportStep
				if b == nil || b.Order < 0 || b.Order >= len(defs) || id != b.Step.ID || s.Worker != b.Step.Worker || s.Revision != 1 || s.Attempt < 0 || s.Attempt > 3 {
					return errVerificationFence
				}
				defs[b.Order] = b.Step
			}
		} else if w != coord || coord.Status != team.WorkerRunning || coord.Turns != 0 || len(coord.Inbox)+len(coord.Transcript)+len(coord.InboxSeen) > 0 {
			return errVerificationFence
		}
		digest, err := l.validate(defs, initial != nil)
		if err != nil {
			return err
		}
		if initial != nil {
			r.Verification = map[string]team.VerificationSlot{}
		}
		for i, def := range defs {
			if !d.permit(pr, *r, def) {
				return errVerificationFence
			}
			if initial != nil {
				r.Verification[def.ID] = team.VerificationSlot{Definition: digest, VerificationPin: team.VerificationPin{Worker: def.Worker, Revision: 1}, ReportStep: &team.ReportStepRecord{Order: i, Step: def}, State: "awaiting_worker"}
			} else if r.Verification[def.ID].Definition != digest {
				return errVerificationFence
			}
		}
		if apply != nil {
			if err := apply(&l); err != nil {
				return err
			}
		}
		if action == "prepare_report" {
			return nil
		}
		r.UpdatedAt = l.now
		save := func(kind, id string, obj any, keys ...string) error {
			data, err := json.Marshal(obj)
			if err != nil {
				return err
			}
			var patch map[string]json.RawMessage
			if err = json.Unmarshal(data, &patch); err != nil {
				return err
			}
			_, err = rows.UpdateDocument(kind, id, func(raw json.RawMessage) (any, error) {
				var fields map[string]json.RawMessage
				if json.Unmarshal(raw, &fields) != nil {
					return nil, errVerificationFence
				}
				for _, k := range keys {
					if v, ok := patch[k]; ok {
						fields[k] = v
					} else {
						delete(fields, k)
					}
				}
				return fields, nil
			}, "", "")
			return err
		}
		if initial == nil {
			for _, v := range slices.Compact([]*team.Worker{w, coord}) {
				v.UpdatedAt = l.now
				if err := save(teamWorkerKind, v.ID, v, "turns", "last_input_tokens", "usage", "status", "report", "completion_generation", "notify_pending", "inbox", "inbox_seen", "transcript", "updated_at", "next_attempt_at", "last_error", "last_error_message", "last_error_resumable"); err != nil {
					return err
				}
			}
		}
		r.Usage = team.Usage{}
		for _, worker := range l.workers {
			r.Usage = r.Usage.Add(worker.Usage)
		}
		if err := save(teamRunKind, r.ID, r, "verification_slots", "updated_at", "usage", "status", "report", "finished_at"); err != nil {
			return err
		}
		if r.ReportPlan != "" {
			return reportEvents(rows, *r, w.ID, action)
		}
		return nil
	})
}

func (d reportDriver) admit(ctx context.Context, defs []team.ReportDefinition) error {
	if len(defs) == 0 {
		return errVerificationFence
	}
	return d.change(ctx, "admit", defs, nil)
}
