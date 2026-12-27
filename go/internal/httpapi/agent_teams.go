package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/redact"
	"github.com/kiongahq/platform/internal/store"
)

// Team runs: the gateway is the authority for state, RBAC and tool dispatch. The
// scheduler (agent_teams_scheduler.go) does the work; these routes record intent.
const (
	teamRunKind    = "team_run"
	teamWorkerKind = "team_worker"
	teamIndexKind  = "team_run_index"
	teamIndexID    = "active"
)

var (
	teamRunID    = regexp.MustCompile(`^atr-[a-f0-9]{24}$`)
	teamWorkerID = regexp.MustCompile(`^atw-[a-f0-9]{24}$`)
)

// teamIndex names runs the scheduler still has to look at, so a scan does not
// read every run ever started.
type teamIndex struct {
	Runs     map[string]bool `json:"runs"`
	Cleaning map[string]bool `json:"cleaning,omitempty"`
}

func teamIndexSet(docs store.DocumentUpdater, runID string, active bool) error {
	_, err := store.UpdateDoc(docs, teamIndexKind, teamIndexID, func(current teamIndex, exists bool) (teamIndex, error) {
		if exists && current.Runs[runID] == active {
			return current, store.ErrSkipWrite
		}
		if current.Runs == nil {
			current.Runs = map[string]bool{}
		}
		if active {
			current.Runs[runID] = true
		} else {
			delete(current.Runs, runID)
		}
		return current, nil
	}, "", "")
	return err
}

func hashedID(prefix string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return prefix + hex.EncodeToString(sum[:12])
}

func (s *Server) teamSandbox() teamSandbox {
	if s.teamSandboxClient != nil {
		return s.teamSandboxClient
	}
	return defaultTeamSandbox
}

func (s *Server) teamRunnerFor() teamRunner {
	if s.teamRunnerClient != nil {
		return s.teamRunnerClient
	}
	return httpTeamRunner{}
}

// teamRunFor loads a run the caller may see.
func (s *Server) teamRunFor(r *http.Request) (agentteam.Run, bool) {
	id := r.PathValue("id")
	if !teamRunID.MatchString(id) {
		return agentteam.Run{}, false
	}
	run, err := store.GetDoc[agentteam.Run](s.store, teamRunKind, id)
	if err != nil || !s.canReadRun(r, run) {
		return agentteam.Run{}, false
	}
	return run, true
}

// teamWorkers loads a run's workers. A reserved ID whose document was never
// written (a crash inside spawn_worker) is skipped.
func teamWorkers(docs store.Documents, run agentteam.Run) []agentteam.Worker {
	workers := make([]agentteam.Worker, 0, len(run.WorkerIDs))
	for _, id := range run.WorkerIDs {
		if worker, err := store.GetDoc[agentteam.Worker](docs, teamWorkerKind, id); err == nil {
			workers = append(workers, worker)
		}
	}
	return workers
}

func sumUsage(workers []agentteam.Worker) agentteam.Usage {
	total := agentteam.Usage{}
	for _, worker := range workers {
		total = total.Add(worker.Usage)
	}
	return total
}

// buildSnapshot copies a team and its members. Names must be unique inside a
// snapshot, because a model addresses members by name.
func (s *Server) buildSnapshot(team agentTeamDoc) (agentteam.Snapshot, []string) {
	snapshot := agentteam.Snapshot{TeamID: team.ID, TeamRevision: team.Revision, Team: team.Content}
	issues := []string{}
	names := map[string]bool{}
	for _, id := range team.Content.Members {
		member, err := store.GetDoc[agentDefinitionDoc](s.store, agentDefinitionKind, id)
		if err != nil || member.ProjectID != team.ProjectID {
			issues = append(issues, "member "+id+" no longer exists in this project")
			continue
		}
		if names[member.Content.Name] {
			issues = append(issues, "member name "+member.Content.Name+" appears twice")
		}
		names[member.Content.Name] = true
		snapshot.Members = append(snapshot.Members, agentteam.MemberSnapshot{ID: member.ID, Revision: member.Revision, DefinitionContent: member.Content})
	}
	return snapshot, issues
}

type judgeResult struct {
	Step      string  `json:"step"`
	Attempt   int     `json:"attempt"`
	Score     float64 `json:"score"`
	Threshold float64 `json:"threshold"`
	Outcome   string  `json:"outcome"`
	Tokens    int     `json:"tokens"`
}
type teamRunView struct {
	Judgments     []judgeResult  `json:"judgments,omitempty"`
	CheckFailures []checkFailure `json:"check_failures,omitempty"`
	agentteam.Run
	Sandbox *sandboxStatus `json:"sandbox,omitempty"`
}

func (s *Server) createTeamRun(w http.ResponseWriter, r *http.Request) {
	caller := principal(r)
	if machineCredential(caller) {
		writeError(w, 403, "access_denied", "Team runs are started by people.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	var req struct {
		Recovery *struct {
			OnExhausted string `json:"on_exhausted"`
		} `json:"recovery"`
		Plan             json.RawMessage `json:"plan"`
		TeamID           string          `json:"team_id"`
		TeamRevision     *int            `json:"team_revision"`
		Input            string          `json:"input"`
		AllowSideEffects bool            `json:"allow_side_effects"`
		IdempotencyKey   string          `json:"idempotency_key"`
	}
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if !agentTeamID.MatchString(req.TeamID) {
		writeError(w, 404, "not_found", "team not found")
		return
	}
	team, err := store.GetDoc[agentTeamDoc](s.store, agentTeamKind, req.TeamID)
	if err != nil || !projectAllowed(s.store, caller, team.ProjectID) {
		writeError(w, 404, "not_found", "team not found")
		return
	}
	if strings.TrimSpace(req.Input) == "" || utf8.RuneCountInString(req.Input) > 64000 || len(req.IdempotencyKey) > 200 {
		writeError(w, 422, "validation_error", "Send input of at most 64000 characters and an idempotency key of at most 200.")
		return
	}
	if req.Recovery != nil && req.Plan == nil || req.Plan != nil && (req.Recovery == nil || req.Recovery.OnExhausted != "fail") {
		writeError(w, 422, "invalid_recovery", "A report plan requires recovery.on_exhausted set to fail.")
		return
	}
	// Resolve saved plans before checking mutable team definitions or flags.
	// A retry only returns the original document and cannot restart a worker.
	if req.Plan != nil && req.IdempotencyKey != "" {
		id := hashedID("atr-", caller.Subject, team.ID, req.IdempotencyKey)
		if prior, getErr := store.GetDoc[agentteam.Run](s.store, teamRunKind, id); getErr == nil {
			if prior.ID != id || prior.Subject != caller.Subject || prior.ProjectID != team.ProjectID || prior.TeamID != team.ID || prior.Input != redact.String(req.Input) || prior.ReportPlan != reportRequestDigest(req.Plan) || prior.AllowSideEffects != req.AllowSideEffects {
				writeError(w, 409, "idempotency_conflict", "This idempotency key was used for a different request.")
				return
			}
			if !s.canReadRun(r, prior) {
				writeError(w, 404, "not_found", "run not found")
				return
			}
			writeJSON(w, 200, s.teamRunDetail(r, prior))
			return
		}
	}
	// A plan names members. Its author must have seen the team it runs with.
	if req.TeamRevision != nil && *req.TeamRevision != team.Revision {
		writeError(w, 409, "team_changed", "This team was changed since you opened it. Check its members and your plan, then start again.")
		return
	}
	snapshot, issues := s.buildSnapshot(team)
	if len(issues) > 0 {
		writeTeamIssues(w, issues)
		return
	}
	if !s.canReadRun(r, agentteam.Run{ProjectID: team.ProjectID, Snapshot: snapshot}) {
		writeError(w, 403, "access_denied", "Check the team's project knowledge permissions and indexes.")
		return
	}
	digest, err := agentteam.ContentSHA256(snapshot)
	if err != nil {
		writeError(w, 500, "internal_error", "could not hash the team snapshot")
		return
	}
	var runID string
	if req.IdempotencyKey != "" {
		runID = hashedID("atr-", caller.Subject, team.ID, req.IdempotencyKey)
	} else if runID, err = newOpaqueID("atr-"); err != nil {
		writeError(w, 500, "internal_error", "could not create a run ID")
		return
	}
	coordinatorID := hashedID("atw-", runID, agentteam.ReservedName)
	now := time.Now().UTC()
	_, profileErr := s.store.AccessFor(caller.Subject)
	run := agentteam.Run{
		ID: runID, ProjectID: team.ProjectID, TeamID: team.ID, Input: redact.String(req.Input), AllowSideEffects: req.AllowSideEffects,
		IdempotencyKey: req.IdempotencyKey, Subject: caller.Subject, Roles: caller.Roles, HadProfile: profileErr == nil,
		Status: agentteam.RunRunning, Snapshot: snapshot, ContentSHA256: digest, CoordinatorID: coordinatorID,
		WorkerIDs: []string{coordinatorID}, CreatedAt: now, UpdatedAt: now,
	}
	// Reserve every swarm slot in the same write as the immutable snapshot.
	// Replays use that saved roster even if someone has since edited the team.
	if req.Plan != nil {
		if !reportsEnabled() {
			writeError(w, 503, "reports_disabled", "Configure the team runner and enable KIONGA_TEAM_REPORTS first.")
			return
		}
		p, lost, err := s.starterAccess(run)
		if err != nil || lost || !verificationStarter(p, run) {
			writeError(w, 403, "access_denied", "Report runs require a provisioned starter with project access.")
			return
		}
		if sealReports(&run, p, req.Plan) != nil {
			writeError(w, 422, "invalid_plan", "Use a bounded plan of tool-free members with report_schema, optional configured judge, no side effects and sufficient budget.")
			return
		}
	} else if snapshot.Team.Orchestration == agentteam.OrchestrationSwarm {
		for _, member := range snapshot.Members {
			run.WorkerIDs = append(run.WorkerIDs, hashedID("atw-", runID, member.ID))
		}
	}
	// Lock the run before materializing any workers. A retry must use
	// the saved snapshot even if the team has since changed.
	blocked := s.delegationBlocked()
	errNeedsDelegation := errors.New("runner cannot delegate")
	replay := false
	var saved agentteam.Run
	err = s.store.WithTeamRun(r.Context(), runID, "team_run.started", actor(r), func(tx store.DocumentUpdater) error {
		var saveErr error
		saved, saveErr = store.UpdateDoc(tx, teamRunKind, runID, func(current agentteam.Run, exists bool) (agentteam.Run, error) {
			if !exists {
				if blocked != "" && req.Plan == nil {
					return current, errNeedsDelegation
				}
				return run, nil
			}
			if current.ReportPlan != run.ReportPlan || current.ID != run.ID || current.ProjectID != run.ProjectID || current.Subject != run.Subject || current.TeamID != run.TeamID || (current.Input != run.Input && redact.String(current.Input) != run.Input) || current.AllowSideEffects != run.AllowSideEffects {
				return current, store.ErrConflict
			}
			replay = true
			return current, store.ErrSkipWrite
		}, "", "")
		if saveErr != nil {
			return saveErr
		}
		if replay && (saved.SettledAt != nil || saved.ReportPlan != "") {
			return nil
		}
		if saved.Status == agentteam.RunRunning {
			saved.Input = run.Input
			if err := prepareTeamWorkers(tx, saved); err != nil {
				return err
			}
		}
		if err := appendTeamStart(tx, saved); err != nil {
			return err
		}
		return teamIndexSet(tx, runID, !saved.Terminal() || saved.SettledAt == nil)
	})
	if errors.Is(err, errNeedsDelegation) {
		if blocked == reasonRunnerMissing {
			writeError(w, 503, "runner_unavailable", "No agent runner is configured. An operator must connect one before teams can run.")
			return
		}
		writeError(w, 409, "delegation_unavailable", "This runner only supports individual agent trials and checked plans. Enable Checked plan with automatic healing or configure a runner with delegation tools.")
		return
	}
	if errors.Is(err, store.ErrTeamOutboxFull) {
		writeError(w, 503, "team_outbox_full", "Team audit storage is full. Contact the operator.")
		return
	}
	if errors.Is(err, store.ErrCommitUncertain) {
		writeError(w, http.StatusServiceUnavailable, "commit_uncertain", "Run "+runID+" may have started. Check that run before retrying with the same idempotency key.")
		return
	}
	if errors.Is(err, store.ErrConflict) {
		writeError(w, 409, "idempotency_conflict", "This idempotency key was used for a different request.")
		return
	}
	if err != nil {
		writeError(w, 500, "save_failed", "could not save the run")
		return
	}
	status := 202
	if replay {
		if !s.canReadRun(r, saved) {
			writeError(w, 404, "not_found", "run not found")
			return
		}
		status = 200
	}
	kickTeamScheduler()
	writeJSON(w, status, s.teamRunDetail(r, saved))
}

// Acquire workers in stable ID order. Never rewrite a worker on retry.
func prepareTeamWorkers(tx store.DocumentUpdater, run agentteam.Run) error {
	if len(run.WorkerIDs) == 0 || run.WorkerIDs[0] != run.CoordinatorID {
		return store.ErrConflict
	}
	if run.ReportPlan != "" {
		return createReportWorkers(tx, run)
	}
	roster := map[string]string{run.CoordinatorID: agentteam.ReservedName}
	if run.Snapshot.Team.Orchestration == agentteam.OrchestrationSwarm {
		if len(run.WorkerIDs) < len(run.Snapshot.Members)+1 {
			return store.ErrConflict
		}
		for i, member := range run.Snapshot.Members {
			id := run.WorkerIDs[i+1]
			if _, exists := roster[id]; exists {
				return store.ErrConflict
			}
			roster[id] = member.Name
		}
	}
	ids := make([]string, 0, len(roster))
	for id := range roster {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		role, note := agentteam.RoleWorker, id+":input"
		if id == run.CoordinatorID {
			role, note = agentteam.RoleCoordinator, run.ID+":input"
		}
		_, err := store.UpdateDoc(tx, teamWorkerKind, id, func(current agentteam.Worker, exists bool) (agentteam.Worker, error) {
			if exists {
				if current.ID != id || current.RunID != run.ID || current.ProjectID != run.ProjectID || current.Role != role || current.Agent != roster[id] || (current.Task != run.Input && redact.String(current.Task) != run.Input) {
					return current, store.ErrConflict
				}
				return current, store.ErrSkipWrite
			}
			worker := agentteam.Worker{ID: id, RunID: run.ID, ProjectID: run.ProjectID, Role: role, Agent: roster[id], Task: run.Input, Status: agentteam.WorkerQueued, Transcript: []agentteam.Message{}, CreatedAt: run.CreatedAt, UpdatedAt: run.CreatedAt}
			err := agentteam.AddInbox(&worker, agentteam.InboxMessage{ID: note, Source: "person", Kind: "task", Body: run.Input})
			return worker, err
		}, "", "")
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) teamRunDetail(r *http.Request, run agentteam.Run) teamRunView {
	var judgments []judgeResult
	for id, slot := range run.Verification {
		if slot.ReportStep == nil || slot.ReportStep.Step.Judge == nil {
			continue
		}
		for _, receipt := range slot.ReportStep.Receipts {
			if receipt.Score != nil {
				judgments = append(judgments, judgeResult{id, receipt.Attempt, *receipt.Score, slot.ReportStep.Step.Judge.Threshold, receipt.Outcome, receipt.JudgeUsage.Total()})
			}
		}
	}
	sort.SliceStable(judgments, func(i, j int) bool {
		if judgments[i].Step == judgments[j].Step {
			return judgments[i].Attempt < judgments[j].Attempt
		}
		left, right := run.Verification[judgments[i].Step].ReportStep.Order, run.Verification[judgments[j].Step].ReportStep.Order
		if left != right {
			return left < right
		}
		return judgments[i].Step < judgments[j].Step
	})
	failures := checkFailures(run)
	run.Verification = nil
	run.ReportPlan = ""
	run.Input = redact.String(run.Input)
	if !run.Terminal() {
		run.Usage = sumUsage(teamWorkers(s.store, run))
	}
	view := teamRunView{Run: run, Judgments: judgments, CheckFailures: failures}
	if run.Snapshot.UsesSandbox() {
		status := s.teamHealth.status(r.Context(), s.teamSandbox())
		view.Sandbox = &status
	}
	return view
}

const teamRunListLimit = 200

// hiddenRuns says how many runs of one project a list left out because the
// caller may not search a knowledge base they use. It never says which.
type hiddenRuns struct {
	ProjectID string `json:"project_id"`
	Count     int    `json:"count"`
}

func (s *Server) teamRuns(w http.ResponseWriter, r *http.Request) {
	teamID, projectID := r.URL.Query().Get("team_id"), r.URL.Query().Get("project_id")
	items, unreadable := []agentteam.Run{}, []agentteam.Run{}
	for _, run := range store.ListDocs[agentteam.Run](s.store, teamRunKind) {
		if (teamID != "" && run.TeamID != teamID) || (projectID != "" && run.ProjectID != projectID) {
			continue
		}
		if !s.canReadRun(r, run) {
			unreadable = append(unreadable, run)
			continue
		}
		run.Verification = nil
		run.ReportPlan = ""
		run.Input = redact.String(run.Input)
		items = append(items, run)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	// Runs older than a full list are left out because of its length, not
	// because of their knowledge, so they are not counted as hidden.
	var oldest time.Time
	if len(items) > teamRunListLimit {
		items = items[:teamRunListLimit]
		oldest = items[teamRunListLimit-1].CreatedAt
	}
	for i := range items {
		if !items[i].Terminal() {
			items[i].Usage = sumUsage(teamWorkers(s.store, items[i]))
		}
	}
	writeJSON(w, 200, map[string]any{"items": items, "hidden": s.countHiddenRuns(principal(r), teamID, unreadable, oldest)})
}

// countHiddenRuns covers only projects the caller can see. With a team filter
// the caller must also be able to read that team, so an unreadable team answers
// like one that does not exist.
func (s *Server) countHiddenRuns(p auth.Principal, teamID string, runs []agentteam.Run, oldest time.Time) []hiddenRuns {
	hidden := []hiddenRuns{}
	if teamID != "" {
		team, err := store.GetDoc[agentTeamDoc](s.store, agentTeamKind, teamID)
		if err != nil || !projectAllowed(s.store, p, team.ProjectID) {
			return hidden
		}
	}
	counts := map[string]int{}
	for _, run := range runs {
		if projectAllowed(s.store, p, run.ProjectID) && !run.CreatedAt.Before(oldest) {
			counts[run.ProjectID]++
		}
	}
	for project, count := range counts {
		hidden = append(hidden, hiddenRuns{project, count})
	}
	sort.Slice(hidden, func(i, j int) bool { return hidden[i].ProjectID < hidden[j].ProjectID })
	return hidden
}

func (s *Server) teamRun(w http.ResponseWriter, r *http.Request) {
	run, ok := s.teamRunFor(r)
	if !ok {
		writeError(w, 404, "not_found", "run not found")
		return
	}
	writeJSON(w, 200, s.teamRunDetail(r, run))
}

// workerView hides scheduler internals. withTranscript adds the redacted
// transcript and inbox; list responses stay small.
func workerView(worker agentteam.Worker, withTranscript bool) agentteam.Worker {
	worker.LeaseToken, worker.InboxSeen, worker.ActiveSince = "", nil, nil
	if !withTranscript {
		worker.Transcript, worker.Inbox = []agentteam.Message{}, []agentteam.InboxMessage{}
		return worker
	}
	transcript := make([]agentteam.Message, len(worker.Transcript))
	for i, message := range worker.Transcript {
		message.Content = redact.String(message.Content)
		if len(message.ToolCalls) > 0 {
			calls := make([]agentteam.ToolCall, len(message.ToolCalls))
			for j, call := range message.ToolCalls {
				call.Arguments = redactArguments(call.Arguments)
				calls[j] = call
			}
			message.ToolCalls = calls
		}
		transcript[i] = message
	}
	worker.Transcript = transcript
	if worker.Inbox == nil {
		worker.Inbox = []agentteam.InboxMessage{}
	}
	return worker
}

// redactArguments masks secrets value by value. The result is valid JSON and
// final: a pattern over the whole text would take the end of one value for
// another, and could hide an argument from the person who approves the call.
// Numbers and characters such as & stay as the agent wrote them.
func redactArguments(raw json.RawMessage) json.RawMessage {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return json.RawMessage(`{}`)
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(redactValue(value)) != nil {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(bytes.TrimSpace(out.Bytes()))
}

func plainValue(key string, value any) bool {
	switch typed := value.(type) {
	case nil, bool:
		return true
	case json.Number:
		return redact.Plain(key, typed.String())
	}
	return false
}

func redactValue(value any) any {
	switch typed := value.(type) {
	case string:
		return redact.String(typed)
	case json.Number:
		if text := typed.String(); redact.String(text) != text {
			return redact.Mask
		}
	case []any:
		for i := range typed {
			// ["--password", "..."], as in a command given as a list.
			if i > 0 {
				option, _ := typed[i-1].(string)
				value, text := typed[i].(string)
				if text && strings.HasPrefix(option, "-") && !strings.ContainsAny(option, "=: ") && redact.OptionValue(option, value) {
					typed[i] = redact.Mask
					continue
				}
			}
			typed[i] = redactValue(typed[i])
		}
	case map[string]any:
		out, same := make(map[string]any, len(typed)), map[string]int{}
		for _, key := range slices.Sorted(maps.Keys(typed)) {
			item, field, secret := typed[key], key, redact.Key(key)
			// {"name": "DB_PASSWORD", "value": "..."}, as in lists of headers
			// and of environment variables.
			if strings.EqualFold(key, "value") {
				for _, label := range []string{"name", "key", "header"} {
					if name, _ := typed[label].(string); redact.Key(name) {
						field, secret = name, true
					}
				}
			}
			// The whole value goes, whatever it contains.
			if secret && !plainValue(field, item) {
				item = redact.Mask
			} else {
				item = redactValue(item)
			}
			// A name can hold a secret too. No argument may disappear when two
			// masked names are the same.
			masked := redact.String(key)
			name := masked
			for _, taken := out[name]; taken; _, taken = out[name] {
				same[masked]++
				name = fmt.Sprint(masked, " ", same[masked]+1)
			}
			out[name] = item
		}
		return out
	}
	return value
}

func (s *Server) teamRunWorkers(w http.ResponseWriter, r *http.Request) {
	run, ok := s.teamRunFor(r)
	if !ok {
		writeError(w, 404, "not_found", "run not found")
		return
	}
	items := []agentteam.Worker{}
	for _, worker := range teamWorkers(s.store, run) {
		items = append(items, workerView(worker, false))
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) teamRunWorker(w http.ResponseWriter, r *http.Request) {
	run, ok := s.teamRunFor(r)
	if !ok {
		writeError(w, 404, "not_found", "run not found")
		return
	}
	id := r.PathValue("wid")
	if !teamWorkerID.MatchString(id) {
		writeError(w, 404, "not_found", "worker not found")
		return
	}
	worker, err := store.GetDoc[agentteam.Worker](s.store, teamWorkerKind, id)
	if err != nil || worker.RunID != run.ID {
		writeError(w, 404, "not_found", "worker not found")
		return
	}
	writeJSON(w, 200, workerView(worker, true))
}

var errVerificationLocked = errors.New("verification_locked")

func writeVerificationLocked(w http.ResponseWriter) {
	writeError(w, 409, "verification_locked", "This run has frozen verification inputs. Messages and manual resume are unavailable.")
}

// teamRunMessage takes a person's message. The audit event is written in the
// same transaction as the inbox change.
func (s *Server) teamRunMessage(w http.ResponseWriter, r *http.Request) {
	caller := principal(r)
	if machineCredential(caller) {
		writeError(w, 403, "access_denied", "source=\"person\" messages come from people, not agent identities.")
		return
	}
	run, ok := s.teamRunFor(r)
	if !ok {
		writeError(w, 404, "not_found", "run not found")
		return
	}
	if run.Verification != nil {
		writeVerificationLocked(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req struct {
		To   string `json:"to"`
		Text string `json:"text"`
	}
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if strings.TrimSpace(req.Text) == "" || utf8.RuneCountInString(req.Text) > 32000 {
		writeError(w, 422, "validation_error", "Send text of at most 32000 characters.")
		return
	}
	if run.Status != agentteam.RunRunning {
		writeError(w, 409, "run_not_running", "This run is not running.")
		return
	}
	target, code := agentteam.ResolveTarget(req.To, teamWorkers(s.store, run))
	switch code {
	case agentteam.ErrAmbiguousWorker:
		writeError(w, 409, code, "More than one worker has this name; use the worker ID.")
		return
	case agentteam.ErrUnknownWorker:
		writeError(w, 404, code, "No worker matches this address.")
		return
	}
	id, err := newOpaqueID("msg-")
	if err != nil {
		writeError(w, 500, "internal_error", "could not create a message ID")
		return
	}
	text := redact.String(req.Text)
	err = s.changeTeam(r.Context(), run.ID, "team_run.message", actor(r), []string{target.ID}, func(c *teamChange) error {
		if c.run.Verification != nil {
			return errVerificationLocked
		}
		if c.run.Status != agentteam.RunRunning || c.run.ResumeCount != run.ResumeCount {
			return agentteam.ErrWorkerClosed
		}
		worker := c.workers[target.ID]
		if err := agentteam.AddInbox(worker, agentteam.InboxMessage{ID: id, Source: "person", Kind: "message", Body: text}); err != nil {
			return err
		}
		worker.UpdatedAt = time.Now().UTC()
		c.changed[target.ID] = true
		c.events = []teamEvent{{Type: "worker.message", RunID: run.ID, From: "person", To: target.ID, WorkerID: target.ID, Agent: target.Agent, MessagePreview: preview(text)}}
		return nil
	})
	if errors.Is(err, errVerificationLocked) {
		writeVerificationLocked(w)
		return
	}
	if errors.Is(err, agentteam.ErrWorkerClosed) {
		writeError(w, 409, "worker_closed", "This worker cannot receive messages.")
		return
	}
	if err != nil {
		if teamWriteUnavailable(w, err, "Reload the run and check its events before retrying.") {
			return
		}
		writeError(w, 500, "save_failed", "could not deliver the message")
		return
	}
	kickTeamScheduler()
	writeJSON(w, 202, map[string]string{"to": target.ID, "id": id})
}

func (s *Server) cancelTeamRun(w http.ResponseWriter, r *http.Request) {
	if machineCredential(principal(r)) {
		writeError(w, 403, "access_denied", "Team runs are controlled by people.")
		return
	}
	if err := requireJSON(r); err != nil {
		writeDecodeError(w, err)
		return
	}
	run, ok := s.teamRunFor(r)
	// The starter or an administrator may still stop a hidden run, but
	// the response must not expose any fields derived from its content.
	if !ok && teamRunID.MatchString(r.PathValue("id")) {
		original, err := store.GetDoc[agentteam.Run](s.store, teamRunKind, r.PathValue("id"))
		caller := principal(r)
		if err == nil && projectAllowed(s.store, caller, original.ProjectID) && (privileged(caller) || caller.Subject == original.Subject) {
			run, ok = original, true
		}
	}
	if !ok {
		writeError(w, 404, "not_found", "run not found")
		return
	}
	var saved agentteam.Run
	err := s.changeTeam(r.Context(), run.ID, "team_run.cancel_requested", actor(r), []string{}, func(c *teamChange) error {
		if c.run.Status == agentteam.RunRunning {
			c.run.Status, c.run.UpdatedAt = agentteam.RunCancelling, time.Now().UTC()
			c.saveRun = true
		}
		saved = c.run
		return nil
	})
	if err != nil {
		if teamWriteUnavailable(w, err, "Reload the run and check its events before retrying.") {
			return
		}
		writeError(w, 500, "save_failed", "could not cancel the run")
		return
	}
	kickTeamScheduler()
	if !s.canReadRun(r, saved) {
		writeJSON(w, 202, map[string]string{"id": saved.ID, "status": saved.Status})
		return
	}
	writeJSON(w, 202, s.teamRunDetail(r, saved))
}

// resumeTeamRun requeues failed workers after an operator fix. Budgets stay
// spent: a run or worker stopped by a limit does not come back.
func (s *Server) resumeTeamRun(w http.ResponseWriter, r *http.Request) {
	if machineCredential(principal(r)) {
		writeError(w, 403, "access_denied", "Team runs are controlled by people.")
		return
	}
	if err := requireJSON(r); err != nil {
		writeDecodeError(w, err)
		return
	}
	run, ok := s.teamRunFor(r)
	if !ok {
		writeError(w, 404, "not_found", "run not found")
		return
	}
	if run.Verification != nil {
		writeVerificationLocked(w)
		return
	}
	switch {
	case run.Status != agentteam.RunRunning && run.Status != agentteam.RunFailed:
		writeError(w, 409, "not_resumable", "Only a running or failed run can resume.")
		return
	case run.Status == agentteam.RunFailed && run.Snapshot.Team.Orchestration == agentteam.OrchestrationSwarm && run.SettledAt == nil:
		writeError(w, 409, "not_resumable", "Wait for the failed swarm to stop its workers before resuming.")
		return
	case run.Error == agentteam.ErrBudgetExceeded:
		writeError(w, 409, "not_resumable", "This run stopped on a budget limit.")
		return
	case !time.Now().Before(run.Deadline()):
		writeError(w, 409, "not_resumable", "This run has used its max_seconds.")
		return
	}
	note, err := newOpaqueID("msg-")
	if err != nil {
		writeError(w, 500, "internal_error", "could not create a message ID")
		return
	}
	var saved agentteam.Run
	err = s.changeTeam(r.Context(), run.ID, "team_run.resumed", actor(r), nil, func(c *teamChange) error {
		if c.run.Verification != nil {
			return errVerificationLocked
		}
		now := time.Now().UTC()
		if c.run.Status != run.Status || c.run.ResumeCount != run.ResumeCount || c.run.Error == agentteam.ErrBudgetExceeded || !now.Before(c.run.Deadline()) || (c.run.Status == agentteam.RunFailed && c.run.SettledAt == nil) {
			return store.ErrConflict
		}
		swarm := c.run.Snapshot.Team.Orchestration == agentteam.OrchestrationSwarm
		for _, worker := range c.workers {
			changed := agentteam.Requeue(worker)
			if (worker.Role == agentteam.RoleCoordinator || swarm) && worker.Status == agentteam.WorkerCancelled {
				worker.Status = agentteam.WorkerQueued
				worker.FailingSince, worker.NextAttemptAt, worker.RetryAttempts = nil, nil, 0
				changed = true
			}
			if !changed {
				continue
			}
			if worker.Role == agentteam.RoleCoordinator {
				if err := agentteam.AddInbox(worker, agentteam.InboxMessage{ID: note, Source: "person", Kind: "message", Body: "A person resumed this run. Check your workers and continue."}); err != nil {
					return err
				}
			}
			worker.UpdatedAt = now
			c.changed[worker.ID] = true
		}
		if c.run.Status == agentteam.RunRunning && len(c.changed) == 0 {
			return store.ErrConflict
		}
		c.run.Status, c.run.Error, c.run.ErrorMessage = agentteam.RunRunning, "", ""
		c.run.FinishedAt, c.run.SettledAt = nil, nil
		c.run.ResumeCount++
		c.run.UpdatedAt = now
		saved = c.run
		c.saveRun = true
		c.events = []teamEvent{{Type: "run.resumed", RunID: run.ID, Status: agentteam.RunRunning, ResumeCount: &saved.ResumeCount}}
		c.index = func(idx *teamIndex) error {
			if idx.Cleaning[run.ID] {
				return store.ErrConflict
			}
			idx.Runs[run.ID] = true
			return nil
		}
		return nil
	})
	if errors.Is(err, errVerificationLocked) {
		writeVerificationLocked(w)
		return
	}
	if errors.Is(err, store.ErrConflict) {
		writeError(w, 409, "not_resumable", "No worker can resume now. Wait for settlement and cleanup to finish.")
		return
	}
	if err != nil {
		if teamWriteUnavailable(w, err, "Reload the run and check its events before retrying.") {
			return
		}
		writeError(w, 503, "save_failed", "Check the run state before retrying resume.")
		return
	}
	kickTeamScheduler()
	writeJSON(w, 202, s.teamRunDetail(r, saved))
}

// starterAccess re-resolves the person who started a run. lost means suspended,
// removed, out of the project or without agents write. A store failure is
// returned as err, so an outage does not fail the run.
func (s *Server) starterAccess(run agentteam.Run) (value auth.Principal, lost bool, err error) {
	value = auth.Principal{Subject: run.Subject, Roles: run.Roles}
	access, accessErr := s.store.AccessFor(run.Subject)
	switch {
	case accessErr == nil:
		value.Roles, value.Services, value.ProjectIDs = []string{access.Role}, access.Services, access.ProjectIDs
		value.Disabled, value.Provisioned = access.Disabled, true
	case !errors.Is(accessErr, store.ErrNotFound):
		return value, false, accessErr
	case run.HadProfile:
		return value, true, nil
	}
	if !auth.Allowed(value, http.MethodPost, "/api/v1/team-runs") || !projectAllowed(s.store, value, run.ProjectID) {
		return value, true, nil
	}
	return value, false, nil
}

func init() {
	registerRoutes(func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("POST /api/v1/team-runs", s.createTeamRun)
		mux.HandleFunc("GET /api/v1/team-runs", s.teamRuns)
		mux.HandleFunc("GET /api/v1/team-runs/{id}", s.teamRun)
		mux.HandleFunc("GET /api/v1/team-runs/{id}/events", s.teamRunEvents)
		mux.HandleFunc("GET /api/v1/team-runs/{id}/events/stream", s.teamRunEventStream)
		mux.HandleFunc("GET /api/v1/team-runs/{id}/workers", s.teamRunWorkers)
		mux.HandleFunc("GET /api/v1/team-runs/{id}/workers/{wid}", s.teamRunWorker)
		mux.HandleFunc("POST /api/v1/team-runs/{id}/messages", s.teamRunMessage)
		mux.HandleFunc("POST /api/v1/team-runs/{id}/cancel", s.cancelTeamRun)
		mux.HandleFunc("POST /api/v1/team-runs/{id}/resume", s.resumeTeamRun)
	})
	summary := func(text string) map[string]any { return map[string]any{"summary": text} }
	for route, ops := range map[string]map[string]any{
		"/api/v1/agent-definitions/{id}/trial":     {"post": summary("Try one question against a saved revision without tools or workspace access")},
		"/api/v1/agent-definitions":                {"get": summary("List assigned project definitions and your personal definitions"), "post": summary("Create a project agent or use project_id personal for an owner-only template")},
		"/api/v1/agent-definitions/{id}":           {"get": summary("Read an agent definition"), "put": summary("Save an agent definition; a stale revision returns 409 with latest"), "delete": summary("Delete an agent definition no team uses")},
		"/api/v1/agent-definitions/{id}/revisions": {"get": summary("List an agent definition's last 20 revisions")},
		"/api/v1/agent-teams":                      {"get": summary("List agent teams in assigned projects"), "post": summary("Create an agent team")},
		"/api/v1/agent-teams/{id}":                 {"get": summary("Read an agent team"), "put": summary("Save an agent team; a stale revision returns 409 with latest"), "delete": summary("Delete an agent team")},
		"/api/v1/agent-teams/{id}/revisions":       {"get": summary("List an agent team's last 20 revisions")},
		"/api/v1/team-runs":                        {"get": summary("List team runs, optionally by team_id"), "post": summary("Start a team run from an immutable snapshot of the team")},
		"/api/v1/team-runs/{id}":                   {"get": summary("Read a team run, its usage and sandbox availability")},
		"/api/v1/team-runs/{id}/events":            {"get": summary("Poll a team run's redacted event log after a sequence number")},
		"/api/v1/team-runs/{id}/events/stream":     {"get": summary("Stream a team run's event log as Server-Sent Events")},
		"/api/v1/team-runs/{id}/workers":           {"get": summary("List a team run's workers")},
		"/api/v1/team-runs/{id}/workers/{wid}":     {"get": summary("Read a worker with its redacted transcript")},
		"/api/v1/team-runs/{id}/messages":          {"post": summary("Send a person's message to a worker by ID or unique name")},
		"/api/v1/team-runs/{id}/cancel":            {"post": summary("Cancel a team run and its live workers")},
		"/api/v1/team-runs/{id}/resume":            {"post": summary("Requeue failed workers after an operator fix")},
	} {
		openapiPaths[route] = ops
	}
}
