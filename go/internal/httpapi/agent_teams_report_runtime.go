package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"time"

	team "github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/redact"
	"github.com/kiongahq/platform/internal/store"
)

// Only the reporting subset of the released step contract is executable here.
type requestedReport struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	AgentID   string   `json:"agent_id"`
	Task      string   `json:"task"`
	DependsOn []string `json:"depends_on"`
	Checks    []struct {
		Kind      string          `json:"kind"`
		Schema    json.RawMessage `json:"schema"`
		Rubric    *string         `json:"rubric"`
		Threshold *float64        `json:"threshold"`
	} `json:"checks"`
}

func reportsEnabled() bool { return os.Getenv("KIONGA_TEAM_REPORTS") == "true" && runnerURL() != "" }

func reportPermit(p auth.Principal, r team.Run, d team.ReportDefinition) bool {
	m, ok := r.Snapshot.Member(d.Agent)
	return reportsEnabled() && verificationStarter(p, r) && !r.AllowSideEffects && ok && m.Model == team.PlatformModel &&
		(d.Judge == nil || (d.Judge.Model == os.Getenv("KIONGA_TEAM_JUDGE_MODEL") && !strings.EqualFold(d.Judge.Model, "mock") && d.Judge.TokenReserve == 72000))
}

func reportWorkers(r team.Run) map[string]*team.Worker {
	out := map[string]*team.Worker{}
	add := func(id, role, name, task string) {
		out[id] = &team.Worker{ID: id, RunID: r.ID, ProjectID: r.ProjectID, Role: role, Agent: name, Task: task, Status: team.WorkerQueued, Transcript: []team.Message{}, CreatedAt: r.CreatedAt, UpdatedAt: r.CreatedAt}
	}
	add(r.CoordinatorID, team.RoleCoordinator, team.ReservedName, r.Input)
	for _, s := range r.Verification {
		d := s.ReportStep.Step
		add(d.Worker, team.RoleWorker, d.Agent, d.Task)
	}
	return out
}

func sealReports(r *team.Run, p auth.Principal, raw json.RawMessage) error {
	var steps []requestedReport
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&steps) != nil || len(steps) == 0 || len(steps) > 50 {
		return errVerificationFence
	}
	defs := make([]team.ReportDefinition, 0, len(steps))
	r.Verification = map[string]team.VerificationSlot{}
	for i, s := range steps {
		if !reportText(s.Title, 120) || len(s.Checks) < 1 || len(s.Checks) > 2 {
			return errVerificationFence
		}
		c := s.Checks[0]
		if c.Kind != "report_schema" || c.Rubric != nil || c.Threshold != nil || len(c.Schema) == 0 || redact.String(string(c.Schema)) != string(c.Schema) {
			return errVerificationFence
		}
		d := team.ReportDefinition{ID: s.ID, Task: redact.String(s.Task), Worker: hashedID("atw-", r.ID, "report", s.ID), DependsOn: s.DependsOn, Schema: string(c.Schema)}
		for _, m := range r.Snapshot.Members {
			if m.ID == s.AgentID {
				d.Agent = m.Name
			}
		}
		if len(s.Checks) == 2 {
			j := s.Checks[1]
			if j.Kind != "judge" || j.Threshold == nil || j.Rubric == nil || j.Schema != nil {
				return errVerificationFence
			}
			d.Judge = &team.ReportJudge{Model: os.Getenv("KIONGA_TEAM_JUDGE_MODEL"), Rubric: redact.String(*j.Rubric), Threshold: *j.Threshold, TokenReserve: 72000}
		}
		if !reportPermit(p, *r, d) {
			return errVerificationFence
		}
		defs = append(defs, d)
		r.WorkerIDs = append(r.WorkerIDs, d.Worker)
		r.Verification[d.ID] = team.VerificationSlot{VerificationPin: team.VerificationPin{Worker: d.Worker, Revision: 1}, ReportStep: &team.ReportStepRecord{Order: i, Step: d}, State: "awaiting_worker"}
	}
	data, _ := json.Marshal(steps)
	r.ReportPlan = verificationDigest(data)
	l := lockedReports{run: *r, workers: reportWorkers(*r)}
	digest, err := l.validate(defs, true)
	if err != nil {
		return err
	}
	for id, s := range r.Verification {
		s.Definition = digest
		r.Verification[id] = s
	}
	return nil
}

func createReportWorkers(tx store.DocumentUpdater, r team.Run) error {
	ids := slices.Clone(r.WorkerIDs)
	slices.Sort(ids)
	roster := reportWorkers(r)
	for _, id := range ids {
		_, err := tx.UpdateDocument(teamWorkerKind, id, func(raw json.RawMessage) (any, error) {
			if len(raw) > 0 {
				return nil, store.ErrConflict
			}
			return roster[id], nil
		}, "", "")
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *teamEngine) scheduleReports(ctx context.Context, r team.Run, workers []team.Worker, p auth.Principal) {
	if len(r.Verification) == 0 || len(r.WorkerIDs) != len(r.Verification)+1 || len(workers) != len(r.WorkerIDs) {
		e.failRun(r.ID, "verification_failed", "Incomplete report roster.")
		return
	}
	ready := map[string]bool{}
	all := true
	for _, s := range r.Verification {
		if s.ReportStep == nil || !reportPermit(p, r, s.ReportStep.Step) {
			e.failRun(r.ID, "verification_unavailable", "Check the report runner and configured judge model.")
			return
		}
		switch s.State {
		case "verified":
			continue
		case "awaiting_worker", "repairing", "working", string(checkOpen):
			all = false
			eligible := true
			for _, id := range s.ReportStep.Step.DependsOn {
				if r.Verification[id].State != "verified" {
					eligible = false
				}
			}
			ready[s.Worker] = eligible
		default:
			e.failRun(r.ID, "verification_failed", "Report verification stopped ("+s.State+"). Inspect the run before starting another.")
			return
		}
	}
	ready[r.CoordinatorID] = all
	for _, w := range workers {
		if ready[w.ID] && team.Eligible(w, false, e.now()) {
			if w.ID != r.CoordinatorID {
				for _, s := range r.Verification {
					if s.Worker == w.ID && (s.State == "awaiting_worker" || s.State == "repairing" || s.State == "working" && w.Turns == s.ReportStep.StartTurn) && team.WorkerBudget(w, r.Snapshot) != "" {
						e.failRun(r.ID, team.ErrBudgetExceeded, "Report worker budget exhausted.")
						return
					}
				}
			}
			e.launch(ctx, r.ID, w.ID, false)
		}
	}
}

func (e *teamEngine) executeReport(ctx context.Context, r team.Run, w team.Worker, lease *teamLease) {
	d := reportDriver{tx: bindVerification(e.s.store.WithTeamRun), run: r.ID, project: r.ProjectID, subject: r.Subject, owner: e.owner, worker: w.ID, lease: lease.token, permit: reportPermit, runner: e.s.teamRunnerFor()}
	if w.ID == r.CoordinatorID {
		if err := d.finalize(ctx); err == errReportAggregate {
			e.failRun(r.ID, "verification_failed", "Combined report exceeds 64 KiB.")
		}
		return
	}
	for id, s := range r.Verification {
		if s.Worker != w.ID || s.ReportStep == nil {
			continue
		}
		attempt := s.Attempt
		switch s.State {
		case string(checkOpen):
			// Only a new lease can reach this branch. Never replay a lost acknowledgement.
			_ = d.change(ctx, "interrupted", nil, func(l *lockedReports) error {
				v := l.run.Verification[id]
				if v.State != string(checkOpen) || v.LeaseDigest == verificationDigest([]byte(d.lease)) {
					return errVerificationFence
				}
				v.State = string(checkUnknown)
				l.run.Verification[id] = v
				return nil
			})
			return
		case "working":
			if d.rebind(ctx, id, attempt) != nil {
				return
			}
		case "awaiting_worker", "repairing":
			attempt++
			if d.start(ctx, id, attempt) != nil {
				return
			}
		default:
			return
		}
		if w.Turns == s.ReportStep.StartTurn || s.State == "repairing" {
			req, err := d.prepare(ctx, id, attempt)
			if err != nil {
				return
			}
			if d.submit(ctx, id, attempt, req) != nil {
				return
			}
		}
		_ = d.finish(ctx, id, attempt)
		return
	}
}

// Reserve before dispatch. A lost response or acknowledgement leaves an open
// intent and its charge. A replacement lease may stop it, never send it again.
func (d reportDriver) submit(ctx context.Context, id string, attempt int, req turnRequest) error {
	intent, err := newOpaqueID("worker-")
	if err != nil {
		return err
	}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	input := len(data) + 1024
	var reserve int
	var before, deadline time.Time
	lease := verificationDigest([]byte(d.lease))
	err = d.change(ctx, "worker_intent", nil, func(l *lockedReports) error {
		s, w := l.run.Verification[id], l.workers[d.worker]
		if s.State != "working" || s.Worker != w.ID || s.Attempt != attempt || s.LeaseDigest != lease || s.Intent != "" || w.Turns != s.ReportStep.StartTurn || w.Status != team.WorkerRunning || team.WorkerBudget(*w, l.run.Snapshot) != "" || w.ActiveSince == nil {
			return errVerificationFence
		}
		m, _ := l.run.Snapshot.Member(w.Agent)
		deadline = w.ActiveSince.Add(time.Duration(int64(m.Limits.MaxSeconds)*1000-w.ActiveMillis) * time.Millisecond)
		if l.run.Deadline().Before(deadline) {
			deadline = l.run.Deadline()
		}
		before = *w.LeaseExpiresAt
		req.MaxOutputTokens = min(req.MaxOutputTokens, m.Limits.MaxTokens-w.Usage.Total()-input, l.run.Snapshot.Team.Limits.MaxTokens-l.run.Usage.Total()-input-1)
		if req.MaxOutputTokens < 1 || deadline.Sub(l.now) < time.Second {
			s.State = "budget_exceeded"
			l.run.Verification[id] = s
			return nil
		}
		reserve = input + req.MaxOutputTokens
		w.Usage.InputTokens += reserve
		s.State, s.Intent = string(checkOpen), intent
		l.run.Verification[id] = s
		return nil
	})
	if err != nil {
		return err
	}
	if reserve == 0 || !time.Now().Before(before) || ctx.Err() != nil {
		return errVerificationFence
	}
	call, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	res, callErr := d.runner.Turn(call, req)
	return d.change(ctx, "worker_receipt", nil, func(l *lockedReports) error {
		s, w := l.run.Verification[id], l.workers[d.worker]
		if s.State != string(checkOpen) || s.Worker != w.ID || s.LeaseDigest != lease || s.Intent != intent || s.Attempt != attempt || w.Turns != s.ReportStep.StartTurn || w.Usage.InputTokens < reserve {
			return errVerificationFence
		}
		u := res.Usage
		if callErr != nil || !l.now.Before(deadline) || res.Error != nil || (s.ReportStep.Step.Judge != nil && strings.EqualFold(res.Model, "mock")) || strings.TrimSpace(res.Model) == "" || u.InputTokens < 1 || u.InputTokens > input || u.OutputTokens < 1 || u.OutputTokens > req.MaxOutputTokens {
			s.State = "worker_unavailable"
			if callErr != nil {
				s.State = string(checkUnknown)
			}
			l.run.Verification[id] = s
			return nil
		}
		for _, tool := range res.ToolCalls {
			if tool.Name != team.ToolFinish {
				s.State = "unexpected_tool"
				l.run.Verification[id] = s
				return nil
			}
		}
		reply := team.ModelReply{Usage: u, Content: "No valid report submitted."}
		if len(res.ToolCalls) == 1 && res.ToolCalls[0].Name == team.ToolFinish {
			if report, ok := team.FinishReport(res.ToolCalls[0].Arguments); ok {
				args, _ := json.Marshal(map[string]string{"report": redact.String(report)})
				reply.Content = ""
				reply.ToolCalls = []team.ModelCall{{Name: team.ToolFinish, Arguments: args}}
			}
		}
		w.Usage.InputTokens -= reserve
		team.ApplyReply(w, reply)
		if c, ok := team.PendingCall(*w); ok && !team.ApplyResult(w, c.ID, "Submitted for verification.", randomToken(), false) {
			return errVerificationFence
		}
		s.State, s.Intent = "working", ""
		l.run.Verification[id] = s
		return nil
	})
}

func reportEvents(rows verificationRows, r team.Run, worker, action string) error {
	for id, s := range r.Verification {
		if s.Worker != worker {
			continue
		}
		emit := func(kind string, idx *int, failed bool) error {
			ev := teamEvent{RunID: r.ID, Type: "step." + kind, PlanRevision: 1, StepID: id, WorkerID: worker, Attempt: s.Attempt, CheckIndex: idx}
			if failed {
				ev.Error = eventError("verification_failed", "Report verification did not pass.")
			}
			_, err := appendEventTail(rows, ev, false)
			return err
		}
		switch action {
		case "start_report":
			return emit("started", nil, false)
		case "finish_report":
			if err := emit("verifying", nil, false); err != nil {
				return err
			}
			if s.Index == 1 {
				zero := 0
				if err := emit("check_passed", &zero, false); err != nil {
					return err
				}
			}
		case "judge_receipt", "worker_receipt", "interrupted", "worker_intent":
		default:
			return nil
		}
		switch s.State {
		case "working", string(checkOpen):
			return nil
		case "verified":
			if err := emit("check_passed", &s.Index, false); err != nil {
				return err
			}
			return emit("verified", nil, false)
		case "repairing", "check_failed":
			if err := emit("verify_failed", &s.Index, true); err != nil {
				return err
			}
			if s.State == "repairing" {
				return emit("repairing", nil, false)
			}
		}
		return emit("failed", nil, true)
	}
	return nil
}
