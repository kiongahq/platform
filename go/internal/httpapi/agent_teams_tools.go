package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/redact"
	"github.com/kiongahq/platform/internal/store"
)

// Tool dispatch. A call runs only if its name is in the list derived from the run
// snapshot, the starter still has access to the resource, and, for side effects,
// a person approved it. started_at is committed under the lease before anything
// executes, which is what makes the crash rule hold.

// sandboxGitFailed is the sandbox manager's code for a git failure.
const sandboxGitFailed = "git_failed"

// sandboxSearchFailed means search_files did not finish, so it says nothing about matches.
const sandboxSearchFailed = "search_failed"

var gitRef = regexp.MustCompile(`^[A-Za-z0-9_]+([./-][A-Za-z0-9_]+)*$`)

// toolOutcome is one call's result. failed marks it for the model and the console.
type toolOutcome struct {
	content string
	failed  bool
	code    string
	message string
}

func toolFailure(code, message string) toolOutcome {
	return toolOutcome{content: agentteam.ErrorResult(code, message), failed: true, code: code, message: message}
}

func toolJSON(value any) toolOutcome {
	raw, err := json.Marshal(value)
	if err != nil {
		return toolFailure("internal_error", "The result could not be encoded.")
	}
	return toolOutcome{content: string(raw)}
}

// settleCall stores a result that never executed anything.
func (e *teamEngine) settleCall(run agentteam.Run, worker agentteam.Worker, lease *teamLease, call agentteam.ToolCall, outcome toolOutcome) (agentteam.Worker, bool) {
	return e.commitToolResult(run, worker, lease, call, outcome, nil)
}

func (e *teamEngine) commitToolResult(run agentteam.Run, worker agentteam.Worker, lease *teamLease, call agentteam.ToolCall, outcome toolOutcome, duration *int64) (agentteam.Worker, bool) {
	content := agentteam.Cap(redact.String(outcome.content), agentteam.MaxToolOutput)
	event := teamEvent{Type: "worker.tool_result", RunID: run.ID, WorkerID: worker.ID, Agent: worker.Agent, Tool: eventToolName(call.Name), ToolCallID: call.ID, DurationMS: duration, OutputPreview: preview(content)}
	if outcome.failed {
		event.Error = eventError(outcome.code, outcome.message)
	}
	saved, err := e.commitWorkerEvent(run, worker, lease, "team_run.tool_result", event, "", func(current *agentteam.Worker) error {
		pending, ok := agentteam.PendingCall(*current)
		if !ok || pending.ID != call.ID || pending.Name != call.Name || (duration != nil) != (pending.StartedAt != nil) {
			return errLeaseLost
		}
		if !agentteam.ApplyResult(current, call.ID, content, randomToken(), outcome.failed) {
			return errLeaseLost
		}
		return nil
	})
	return saved, err == nil
}

var eventToolNameUnsafe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// eventToolName fits a model-chosen name to the contract's pattern. An unknown
// tool name comes straight from the model.
func eventToolName(name string) string {
	name = eventToolNameUnsafe.ReplaceAllString(name, "_")
	if name == "" {
		return "unknown"
	}
	if len(name) > 64 {
		return name[:64]
	}
	return name
}

// JSONB reorders object keys and changes whitespace. Never compare
// through float64, which would conflate adjacent large integer IDs.
func sameCallArguments(a, b json.RawMessage) bool {
	if !json.Valid(a) || !json.Valid(b) {
		return false
	}
	if bytes.Equal(a, b) {
		return true
	}
	decode := func(raw []byte) (any, error) {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		err := dec.Decode(&v)
		return normalizedNumbers(v), err
	}
	left, err := decode(a)
	if err != nil {
		return false
	}
	right, err := decode(b)
	return err == nil && reflect.DeepEqual(left, right)
}

func (e *teamEngine) toolStep(ctx context.Context, run agentteam.Run, worker agentteam.Worker, lease *teamLease, starter auth.Principal) (agentteam.Worker, bool) {
	call, ok := agentteam.PendingCall(worker)
	if !ok {
		return worker, true
	}
	tool, granted := agentteam.FindTool(agentteam.ToolsFor(run.Snapshot, worker.Role, worker.Agent), call.Name)
	if !granted {
		return e.settleCall(run, worker, lease, call, toolFailure(agentteam.ErrUnknownTool, "You do not have this tool."))
	}
	var arguments map[string]any
	if err := json.Unmarshal(call.Arguments, &arguments); err != nil || arguments == nil {
		return e.settleCall(run, worker, lease, call, toolFailure(agentteam.ErrInvalidArguments, "Tool arguments must be a JSON object."))
	}
	if call.Name == agentteam.ToolFinish {
		return e.finishTool(run, worker, lease, call, arguments)
	}
	if !e.grantHolds(starter, run, tool) {
		return e.settleCall(run, worker, lease, call, toolFailure(agentteam.ErrAccessDenied, "The person who started this run no longer has access to this resource."))
	}
	if tool.Class == agentteam.ClassSideEffect {
		if !run.AllowSideEffects {
			return e.settleCall(run, worker, lease, call, toolFailure(agentteam.ErrSideEffectsNotApproved, "This run does not allow side effects, so nothing ran."))
		}
		if worker, wait, done := e.gateApproval(run, worker, lease, call); wait || done {
			return worker, !wait
		}
	}
	started := e.now()
	event := teamEvent{Type: "worker.tool_call", RunID: run.ID, WorkerID: worker.ID, Agent: worker.Agent, Tool: call.Name, ToolCallID: call.ID, InputPreview: previewArguments(call.Arguments)}
	marked, err := e.commitWorkerEvent(run, worker, lease, "team_run.tool_started", event, "", func(current *agentteam.Worker) error {
		pending, ok := agentteam.PendingCall(*current)
		if !ok || pending.ID != call.ID || pending.Name != call.Name || pending.StartedAt != nil || pending.ApprovalID != call.ApprovalID || !sameCallArguments(pending.Arguments, call.Arguments) {
			return errLeaseLost
		}
		if !agentteam.MarkStarted(current, call.ID, started) {
			return store.ErrNotFound
		}
		return nil
	})
	// Not marked means not leased: this call must not run.
	if err != nil {
		return worker, false
	}
	worker = marked
	outcome := e.execute(ctx, run, worker, lease, call, tool, arguments, starter)
	// A cancelled context leaves the call pending with started_at set, and the next
	// holder applies the crash rule. Nothing can claim it finished.
	if ctx.Err() != nil {
		return worker, false
	}
	duration := e.now().Sub(started).Milliseconds()
	if duration < 0 {
		duration = 0
	}
	return e.commitToolResult(run, worker, lease, call, outcome, &duration)
}

// approvalMessage says when a call is too long to show, so that nobody approves
// a hidden end without knowing. The transcript has the whole call. text is
// already redacted.
func approvalMessage(text string) string {
	total := utf8.RuneCountInString(text)
	if total <= 2000 {
		return text
	}
	head := fmt.Sprintf("Only the start of this request is shown here. It has %d characters. Read the whole call in the worker's transcript before you decide.\n\n", total)
	return head + cutText(text, 2000-utf8.RuneCountInString(head))
}

// gateApproval holds a side-effect call until a person decides. wait parks the
// worker; done means a rejection or expiry was stored as the result. Neither
// means the approval is granted. The ID is derived from the call, so a resume
// finds the same approval rather than asking twice.
func (e *teamEngine) gateApproval(run agentteam.Run, worker agentteam.Worker, lease *teamLease, call agentteam.ToolCall) (saved agentteam.Worker, wait, done bool) {
	id := hashedID("apr-", run.ID, worker.ID, call.ID)
	now := e.now()
	item := agentApproval{ID: id, ProjectID: run.ProjectID, RunID: run.ID, NodeID: call.ID, WorkerID: worker.ID, ToolName: call.Name,
		Message: approvalMessage(fmt.Sprintf("%s wants to run %s with %s", redact.String(worker.Agent), redact.String(call.Name), redactArguments(call.Arguments))),
		Source:  "team_run", RequestedBy: "team-run:" + run.ID, Status: "pending", CreatedAt: now, ExpiresAt: run.Deadline()}
	var approval agentApproval
	err := e.transition(run.ID, "team_run.approval_requested", []string{worker.ID}, func(c *teamChange) error {
		w, err := c.leased(lease, e.owner, e.now())
		if err != nil || c.run.Status != agentteam.RunRunning || !c.run.AllowSideEffects {
			return errLeaseLost
		}
		pending, ok := agentteam.PendingCall(*w)
		if !ok || pending.ID != call.ID || pending.Name != call.Name || pending.StartedAt != nil || !sameCallArguments(pending.Arguments, call.Arguments) {
			return errLeaseLost
		}
		approval, err = store.UpdateDoc(c.tx, agentApprovalKind, id, func(current agentApproval, exists bool) (agentApproval, error) {
			if !exists {
				if pending.ApprovalID != "" {
					return current, store.ErrConflict
				}
				return item, nil
			}
			if current.ID != id || current.ProjectID != run.ProjectID || current.RunID != run.ID || current.Source != "team_run" || current.WorkerID != worker.ID || current.NodeID != call.ID || current.ToolName != call.Name {
				return current, store.ErrConflict
			}
			return current, store.ErrSkipWrite
		}, "agent_approval.requested", "")
		if err != nil {
			return err
		}
		if approval.view().Status != "pending" {
			if pending.ApprovalID != id {
				return store.ErrConflict
			}
			return nil
		}
		if !agentteam.WaitForApproval(w, call.ID, id) {
			return errLeaseLost
		}
		c.save(w, e.now())
		saved = *w
		if pending.ApprovalID == "" {
			c.events = []teamEvent{{Type: "worker.waiting_approval", RunID: run.ID, WorkerID: w.ID, Agent: w.Agent, Status: w.Status, Tool: call.Name, ToolCallID: call.ID, ApprovalID: id, InputPreview: previewArguments(call.Arguments)}}
		}
		return nil
	})
	if err != nil {
		return worker, true, false
	}
	switch approval.view().Status {
	case "approved":
		return worker, false, false
	case "rejected":
		message := "A person rejected this call; it did not run."
		if approval.Comment != "" {
			message += " Comment: " + approval.Comment
		}
		saved, proceed := e.settleCall(run, worker, lease, call, toolFailure(agentteam.ErrApprovalRejected, message))
		return saved, !proceed, proceed
	case "expired":
		saved, proceed := e.settleCall(run, worker, lease, call, toolFailure(agentteam.ErrApprovalExpired, "The approval request expired; the call did not run."))
		return saved, !proceed, proceed
	}
	return saved, true, false
}

// grantHolds filters a snapshot grant by the starter's access at call time.
func (e *teamEngine) grantHolds(starter auth.Principal, run agentteam.Run, tool agentteam.Tool) bool {
	switch tool.Kind {
	case "tool", "connection", "knowledge", "dataset":
		return e.s.teamResourceAllowed(starter, run.ProjectID, tool.Kind, tool.Ref)
	}
	return true
}

func stringArgument(arguments map[string]any, name string) string {
	value, _ := arguments[name].(string)
	return value
}

func (e *teamEngine) execute(ctx context.Context, run agentteam.Run, worker agentteam.Worker, lease *teamLease, call agentteam.ToolCall, tool agentteam.Tool, arguments map[string]any, starter auth.Principal) toolOutcome {
	switch tool.Kind {
	case "builtin":
		return e.executeBuiltin(ctx, run, worker, lease, call, arguments)
	case "sandbox":
		return e.executeSandbox(ctx, run, worker, lease, call, arguments)
	case "git":
		return e.executeGit(ctx, run, worker, lease, starter, call, arguments)
	case "connection":
		raw, err := json.Marshal(arguments)
		if err != nil {
			return toolFailure(agentteam.ErrInvalidArguments, "The arguments could not be encoded.")
		}
		return e.s.internalCall(ctx, starter, e.s.invokeAgentAPIConnection, http.MethodPost, "/api/v1/agent-api-connections/"+tool.Ref+"/invoke", map[string]string{"id": tool.Ref}, nil, raw)
	case "knowledge":
		return e.searchKnowledgeTool(ctx, starter, run.ProjectID, tool, arguments)
	case "dataset":
		if key := stringArgument(arguments, "key"); key != "" {
			return e.s.internalCall(ctx, starter, e.s.datasetObject, http.MethodGet, "/api/v1/datasets/"+tool.Ref+"/object", map[string]string{"id": tool.Ref}, url.Values{"key": {key}}, nil)
		}
		return e.s.internalCall(ctx, starter, e.s.datasetObjects, http.MethodGet, "/api/v1/datasets/"+tool.Ref+"/objects", map[string]string{"id": tool.Ref}, url.Values{"prefix": {stringArgument(arguments, "prefix")}}, nil)
	case "tool":
		return e.invokeRegisteredTool(ctx, starter, tool, arguments)
	}
	return toolFailure(agentteam.ErrUnknownTool, "You do not have this tool.")
}

// invokeRegisteredTool runs a catalog tool the way a designer tool node does:
// POST /functions/{name}/invoke with {"input": text}, through the same handler and
// so the same authorization. Approval was already required by the tool's class.
func (e *teamEngine) invokeRegisteredTool(ctx context.Context, starter auth.Principal, tool agentteam.Tool, arguments map[string]any) toolOutcome {
	input, single := arguments["input"].(string)
	if !single || len(arguments) != 1 {
		raw, err := json.Marshal(arguments)
		if err != nil {
			return toolFailure(agentteam.ErrInvalidArguments, "The arguments could not be encoded.")
		}
		input = string(raw)
	}
	body, err := json.Marshal(map[string]string{"input": input})
	if err != nil {
		return toolFailure(agentteam.ErrInvalidArguments, "The arguments could not be encoded.")
	}
	outcome := e.s.internalCall(ctx, starter, e.s.invokeFunction, http.MethodPost, "/api/v1/functions/"+url.PathEscape(tool.Ref)+"/invoke", map[string]string{"name": tool.Ref}, nil, body)
	switch {
	case outcome.code == "not_found", outcome.code == "invoke_failed" && strings.Contains(outcome.content, "404"):
		// The same 404 covers a missing function, one owned by a project the
		// starter cannot see and an unmanaged one, so the text must not
		// assume a deploy under this name is possible.
		return toolFailure(agentteam.ErrToolNoFunction, "The registered tool "+tool.Ref+" has no function this run can use. Deploy one in a project the team can access, or choose another tool.")
	case outcome.code == "not_configured":
		return toolFailure(agentteam.ErrToolNoFunction, "Registered tools run as functions, and no function runtime is configured on this platform.")
	}
	return outcome
}

// searchKnowledgeTool embeds the model's query with the runner, at the base's own
// dimensions, then searches through the existing handler as the starter. An all-zero
// vector means the text had nothing to embed, such as only punctuation, so there is
// nothing to search for and the result is empty rather than an error.
func (e *teamEngine) searchKnowledgeTool(ctx context.Context, starter auth.Principal, project string, tool agentteam.Tool, arguments map[string]any) toolOutcome {
	var allowed bool
	starter, allowed = e.s.teamCallPrincipal(starter, http.MethodPost, "/api/v1/knowledge-bases/"+tool.Ref+"/search")
	if !allowed {
		return toolFailure(agentteam.ErrAccessDenied, "This knowledge base is not available.")
	}
	query := strings.TrimSpace(stringArgument(arguments, "query"))
	if query == "" || utf8.RuneCountInString(query) > 32000 {
		return toolFailure(agentteam.ErrInvalidArguments, "query is required, at most 32000 characters.")
	}
	limit := 5
	if value, ok := arguments["limit"].(float64); ok {
		limit = int(value)
	}
	if localGrant.MatchString(tool.Ref) {
		return e.s.searchLocal(ctx, starter, project, tool.Ref, query, limit)
	}
	base, err := store.GetDoc[knowledgeBase](e.docs(), knowledgeKind, tool.Ref)
	if err != nil {
		return toolFailure(agentteam.ErrAccessDenied, "This knowledge base is not available.")
	}
	vector, err := e.s.teamRunnerFor().Embed(ctx, query, base.Dimensions)
	if err != nil || len(vector) != base.Dimensions {
		return toolFailure(agentteam.ErrEmbeddingUnavailable, "The query could not be embedded; try again.")
	}
	zero := true
	for _, value := range vector {
		zero = zero && value == 0
	}
	if zero {
		return toolJSON(map[string]any{"items": []any{}})
	}
	raw, err := json.Marshal(map[string]any{"vector": vector, "limit": limit})
	if err != nil {
		return toolFailure(agentteam.ErrInvalidArguments, "The query could not be encoded.")
	}
	return e.s.internalCall(ctx, starter, e.s.searchKnowledge, http.MethodPost, "/api/v1/knowledge-bases/"+tool.Ref+"/search", map[string]string{"id": tool.Ref}, nil, raw)
}

// teamCallPrincipal resolves current access immediately before dispatch, including
// service authorization normally supplied by the public route's RBAC middleware.
func (s *Server) teamCallPrincipal(starter auth.Principal, method, path string) (auth.Principal, bool) {
	access, err := s.store.AccessFor(starter.Subject)
	if err == nil {
		starter.Roles, starter.Services, starter.ProjectIDs = []string{access.Role}, access.Services, access.ProjectIDs
		starter.Disabled, starter.Provisioned = access.Disabled, true
	} else if !errors.Is(err, store.ErrNotFound) || starter.Provisioned {
		return starter, false
	}
	return starter, auth.Allowed(starter, method, path)
}

// bufferedResponse captures an existing handler's reply.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }
func (b *bufferedResponse) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}
func (b *bufferedResponse) Write(raw []byte) (int, error) {
	if b.status == 0 {
		b.status = 200
	}
	if b.body.Len() > 2*agentteam.MaxToolOutput {
		return len(raw), nil
	}
	return b.body.Write(raw)
}

// internalCall runs an existing handler as the starter, so authorization, project
// scope and secret rules are the ones the API already enforces, with no second copy.
func (s *Server) internalCall(ctx context.Context, starter auth.Principal, handler http.HandlerFunc, method, path string, values map[string]string, query url.Values, body []byte) toolOutcome {
	var allowed bool
	starter, allowed = s.teamCallPrincipal(starter, method, path)
	if !allowed {
		return toolFailure(agentteam.ErrAccessDenied, "The person who started this run no longer has access to this resource.")
	}
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(inBackground(auth.WithPrincipal(ctx, starter)), method, target, bytes.NewReader(body))
	if err != nil {
		return toolFailure(agentteam.ErrInvalidArguments, "The request could not be built.")
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range values {
		request.SetPathValue(name, value)
	}
	response := &bufferedResponse{header: http.Header{}}
	handler(response, request)
	if response.status >= 400 {
		failure := struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}{}
		_ = json.Unmarshal(response.body.Bytes(), &failure)
		if failure.Error == "" {
			failure.Error = "tool_failed"
		}
		return toolFailure(failure.Error, failure.Message)
	}
	return toolOutcome{content: response.body.String()}
}

func (e *teamEngine) executeBuiltin(ctx context.Context, run agentteam.Run, worker agentteam.Worker, lease *teamLease, call agentteam.ToolCall, arguments map[string]any) toolOutcome {
	switch call.Name {
	case agentteam.ToolSpawnWorker:
		return e.spawnWorker(run, lease, stringArgument(arguments, "agent"), stringArgument(arguments, "task"))
	case agentteam.ToolSendMessage:
		return e.sendMessage(run, worker, lease, call, stringArgument(arguments, "to"), stringArgument(arguments, "text"))
	case agentteam.ToolListWorkers:
		current, err := store.GetDoc[agentteam.Run](e.docs(), teamRunKind, run.ID)
		if err != nil {
			return toolFailure("unavailable", "The run could not be read.")
		}
		items := []map[string]string{}
		for _, item := range teamWorkers(e.docs(), current) {
			if item.Role != agentteam.RoleCoordinator {
				items = append(items, map[string]string{"id": item.ID, "name": item.Agent, "status": item.Status, "last_error": item.LastError})
			}
		}
		return toolJSON(map[string]any{"workers": items})
	case agentteam.ToolReadWorkerFile, agentteam.ToolWorkerDiff:
		current, err := store.GetDoc[agentteam.Run](e.docs(), teamRunKind, run.ID)
		if err != nil {
			return toolFailure("unavailable", "The run could not be read.")
		}
		target, code := agentteam.ResolveTarget(stringArgument(arguments, "worker"), teamWorkers(e.docs(), current))
		if code != "" {
			return toolFailure(code, "Use a worker ID, or a name that matches exactly one worker.")
		}
		if target.SandboxID == "" {
			return toolFailure(agentteam.ErrSandboxUnavailable, "This worker has no sandbox.")
		}
		if call.Name == agentteam.ToolWorkerDiff {
			diff, err := e.s.teamSandbox().Diff(ctx, target.SandboxID)
			if err != nil {
				return sandboxFailure(err)
			}
			return toolOutcome{content: diff.Diff}
		}
		return e.readFile(ctx, target.SandboxID, stringArgument(arguments, "path"))
	}
	return toolFailure(agentteam.ErrUnknownTool, "You do not have this tool.")
}

// spawnWorker commits the reservation, worker and event together.
func (e *teamEngine) spawnWorker(run agentteam.Run, lease *teamLease, agent, task string) toolOutcome {
	member, ok := run.Snapshot.Member(agent)
	if !ok {
		return toolFailure(agentteam.ErrUnknownWorker, "This agent is not a member of the team.")
	}
	if strings.TrimSpace(task) == "" || utf8.RuneCountInString(task) > 32000 {
		return toolFailure(agentteam.ErrInvalidArguments, "A task is required, at most 32000 characters.")
	}
	id, err := newOpaqueID("atw-")
	if err != nil {
		return toolFailure("internal_error", "A worker ID could not be created.")
	}
	now := e.now()
	text := redact.String(task)
	worker := agentteam.Worker{ID: id, RunID: run.ID, ProjectID: run.ProjectID, Role: agentteam.RoleWorker, Agent: member.Name, Task: text, Status: agentteam.WorkerQueued, Transcript: []agentteam.Message{}, CreatedAt: now, UpdatedAt: now}
	if err := agentteam.AddInbox(&worker, agentteam.InboxMessage{ID: id + ":task", Source: "coordinator", Kind: "task", Body: text}); err != nil {
		return toolFailure("internal_error", "The task could not be queued.")
	}
	limit := run.Snapshot.Team.Limits.MaxWorkersTotal
	var tail teamEventTail
	ctx, cancel := context.WithTimeout(context.Background(), e.leaseTTL)
	defer cancel()
	err = e.s.store.WithTeamRun(ctx, run.ID, "team_run.worker_spawned", teamSchedulerSystem, func(tx store.DocumentUpdater) error {
		_, err := store.UpdateDoc(tx, teamRunKind, run.ID, func(current agentteam.Run, exists bool) (agentteam.Run, error) {
			if !exists || current.ID != run.ID || current.ProjectID != run.ProjectID || current.ContentSHA256 != run.ContentSHA256 || current.Status != agentteam.RunRunning {
				return current, errLeaseLost
			}
			if len(current.WorkerIDs)-1 >= limit {
				return current, store.ErrConflict
			}
			current.WorkerIDs = append(current.WorkerIDs, id)
			current.UpdatedAt = now
			return current, nil
		}, "", "")
		if err != nil {
			return err
		}
		ids := []string{id, run.CoordinatorID}
		slices.Sort(ids)
		for _, key := range ids {
			_, err = store.UpdateDoc(tx, teamWorkerKind, key, func(current agentteam.Worker, exists bool) (agentteam.Worker, error) {
				if key == run.CoordinatorID {
					if !exists || lease == nil || lease.workerID != key || lease.token == "" || current.ID != key || current.ProjectID != run.ProjectID || current.RunID != run.ID || current.Role != agentteam.RoleCoordinator || current.Status != agentteam.WorkerRunning || current.LeaseToken != lease.token || current.LeaseOwner != e.owner || current.LeaseExpiresAt == nil || !e.now().Before(*current.LeaseExpiresAt) {
						return current, errLeaseLost
					}
					return current, store.ErrSkipWrite
				}
				if exists {
					return current, errLeaseLost
				}
				return worker, nil
			}, "", "")
			if err != nil {
				return err
			}
		}
		tail, err = appendEventTail(tx, teamEvent{Type: "worker.spawned", RunID: run.ID, WorkerID: id, Agent: member.Name, Role: agentteam.RoleWorker, Status: agentteam.WorkerQueued, InputPreview: preview(text)}, false)
		return err
	})
	if errors.Is(err, store.ErrConflict) {
		return toolFailure(agentteam.ErrMaxWorkers, fmt.Sprintf("This team may start at most %d workers.", limit))
	}
	if errors.Is(err, store.ErrCommitUncertain) {
		return toolFailure(agentteam.ErrOutcomeUnknown, "Check the worker list before retrying.")
	}
	if err != nil {
		return toolFailure("unavailable", "The worker could not be started.")
	}
	e.pageCommittedEvents(run.ID, tail)
	kickTeamScheduler()
	return toolJSON(map[string]string{"id": id, "name": member.Name, "status": agentteam.WorkerQueued})
}

func (e *teamEngine) sendMessage(run agentteam.Run, from agentteam.Worker, lease *teamLease, call agentteam.ToolCall, to, text string) toolOutcome {
	if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > 32000 {
		return toolFailure(agentteam.ErrInvalidArguments, "Text is required, at most 32000 characters.")
	}
	current, err := store.GetDoc[agentteam.Run](e.docs(), teamRunKind, run.ID)
	if err != nil {
		return toolFailure("unavailable", "The run could not be read.")
	}
	target, code := agentteam.ResolveTarget(to, teamWorkers(e.docs(), current))
	if code == agentteam.ErrAmbiguousWorker {
		return toolFailure(code, "More than one worker has this name; use the worker ID.")
	}
	if code != "" {
		return toolFailure(code, "No worker matches this address.")
	}
	if !agentteam.MessageAllowed(from, target) {
		return toolFailure(agentteam.ErrNotPermitted, "A worker may message only the coordinator.")
	}
	source := "coordinator"
	if from.Role != agentteam.RoleCoordinator {
		source = "worker:" + from.Agent
	}
	body := redact.String(text)
	err = e.transition(run.ID, "team_run.message", []string{from.ID, target.ID}, func(c *teamChange) error {
		sender, err := c.leased(lease, e.owner, e.now())
		if err != nil || sender.ID != from.ID || c.run.Status != agentteam.RunRunning {
			return errLeaseLost
		}
		pending, ok := agentteam.PendingCall(*sender)
		if !ok || pending.StartedAt == nil || pending.ID != call.ID || pending.Name != agentteam.ToolSendMessage {
			return errLeaseLost
		}
		w := c.workers[target.ID]
		msg := agentteam.InboxMessage{ID: from.ID + ":" + call.ID, Source: source, Kind: "message", Body: body}
		if slices.Contains(w.InboxSeen, msg.ID) {
			return nil
		}
		if err := agentteam.AddInbox(w, msg); err != nil {
			return err
		}
		w.UpdatedAt = e.now()
		c.changed[target.ID] = true
		c.events = []teamEvent{{Type: "worker.message", RunID: run.ID, From: from.ID, To: target.ID, WorkerID: from.ID, Agent: from.Agent, MessagePreview: preview(body)}}
		return nil
	})
	if errors.Is(err, agentteam.ErrWorkerClosed) {
		return toolFailure("worker_closed", "This worker cannot receive messages.")
	}
	if errors.Is(err, store.ErrCommitUncertain) {
		return toolFailure(agentteam.ErrOutcomeUnknown, "Delivery is uncertain. Inspect the run before sending another message.")
	}
	if err != nil {
		return toolFailure("unavailable", "The message could not be delivered.")
	}
	kickTeamScheduler()
	return toolJSON(map[string]string{"delivered_to": target.ID, "status": "delivered"})
}

// finishTool commits the result and the status change in one write, so finish is
// never left pending across a crash.
func (e *teamEngine) finishTool(run agentteam.Run, worker agentteam.Worker, lease *teamLease, call agentteam.ToolCall, arguments map[string]any) (agentteam.Worker, bool) {
	report := agentteam.Cap(redact.String(stringArgument(arguments, "report")), agentteam.MaxToolOutput)
	if strings.TrimSpace(report) == "" {
		return e.settleCall(run, worker, lease, call, toolFailure(agentteam.ErrInvalidArguments, "A report is required."))
	}
	if boundaryLeak(report) {
		return e.settleCall(run, worker, lease, call, toolFailure(agentteam.ErrInvalidArguments, "Return only the report body without message wrappers."))
	}
	saved, err := e.commitFinish(run, worker, lease, call.ID, report)
	if errors.Is(err, errFinishBusy) || errors.Is(err, errFinishInbox) {
		return e.settleCall(run, worker, lease, call, toolFailure(agentteam.ErrWorkersLive, err.Error()))
	}
	if err != nil {
		return worker, false
	}
	return saved, false
}

// sandboxFailure maps a manager error to a tool result. Only the manager's own
// code and redacted message pass through.
func sandboxFailure(err error) toolOutcome {
	var failure *sandboxError
	if errors.As(err, &failure) {
		return toolFailure(failure.Code, failure.Message)
	}
	return toolFailure(agentteam.ErrSandboxUnavailable, "The sandbox could not be reached.")
}

// ensureSandbox creates a worker's sandbox on first use. Create is idempotent on
// run and worker, so a crash before the ID is stored finds the same sandbox.
func (e *teamEngine) ensureSandbox(ctx context.Context, run agentteam.Run, worker agentteam.Worker, lease *teamLease) (string, error) {
	if worker.SandboxID != "" {
		return worker.SandboxID, nil
	}
	id, err := e.s.teamSandbox().Create(ctx, run.ID, worker.ID, run.ProjectID)
	if err != nil {
		return "", err
	}
	// A stop can race manager creation. Keep the receipt under the
	// still-live lease for cleanup, but withhold the ID from dispatch.
	running := false
	err = e.transition(run.ID, "team_run.sandbox_recorded", []string{worker.ID}, func(c *teamChange) error {
		now := e.now()
		current, err := c.leased(lease, e.owner, now)
		if err != nil || current.ID != worker.ID || c.run.SettledAt != nil || id == "" || (current.SandboxID != "" && current.SandboxID != id) {
			return errLeaseLost
		}
		current.SandboxID = id
		c.save(current, now)
		running = c.run.Status == agentteam.RunRunning
		return nil
	})
	if err != nil || !running || ctx.Err() != nil {
		return "", &sandboxError{Code: agentteam.ErrSandboxUnavailable, Message: "The sandbox could not be recorded."}
	}
	return id, nil
}

// safePath rejects anything the manager's schema would reject, before the call.
func safePath(path string) bool {
	if path == "" || len(path) > 4096 || strings.ContainsRune(path, 0) {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == ".." {
			return false
		}
	}
	return !strings.HasPrefix(path, "/") || path == "/workspace" || strings.HasPrefix(path, "/workspace/")
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }

func (e *teamEngine) readFile(ctx context.Context, sandboxID, path string) toolOutcome {
	if !safePath(path) {
		return toolFailure("path_rejected", "Use a path under /workspace.")
	}
	files, err := e.s.teamSandbox().Files(ctx, sandboxID, path)
	if err != nil {
		return sandboxFailure(err)
	}
	if files.Content == nil {
		return toolFailure("path_rejected", "This path is a directory; use list_files.")
	}
	content := *files.Content
	if files.Truncated {
		content += "\n...[truncated]..."
	}
	return toolOutcome{content: content}
}

func (e *teamEngine) executeSandbox(ctx context.Context, run agentteam.Run, worker agentteam.Worker, lease *teamLease, call agentteam.ToolCall, arguments map[string]any) toolOutcome {
	id, err := e.ensureSandbox(ctx, run, worker, lease)
	if err != nil {
		return sandboxFailure(err)
	}
	sandbox := e.s.teamSandbox()
	path := stringArgument(arguments, "path")
	switch call.Name {
	case agentteam.ToolExec:
		request := sandboxExecRequest{Command: stringArgument(arguments, "command"), Cwd: stringArgument(arguments, "cwd")}
		if value, ok := arguments["timeout_seconds"].(float64); ok {
			request.TimeoutSeconds = int(value)
		}
		if strings.TrimSpace(request.Command) == "" || request.TimeoutSeconds < 0 || request.TimeoutSeconds > 1800 || (request.Cwd != "" && !safePath(request.Cwd)) {
			return toolFailure(agentteam.ErrInvalidArguments, "exec needs a command, a timeout of at most 1800 seconds and a cwd under /workspace.")
		}
		out, err := sandbox.Exec(ctx, id, request)
		if err != nil {
			return sandboxFailure(err)
		}
		return toolJSON(out)
	case agentteam.ToolReadFile:
		return e.readFile(ctx, id, path)
	case agentteam.ToolWriteFile:
		if !safePath(path) {
			return toolFailure("path_rejected", "Use a path under /workspace.")
		}
		content := stringArgument(arguments, "content")
		if err := sandbox.Write(ctx, id, path, content); err != nil {
			return sandboxFailure(err)
		}
		return toolJSON(map[string]any{"path": path, "bytes_written": len(content)})
	case agentteam.ToolEditFile:
		if !safePath(path) {
			return toolFailure("path_rejected", "Use a path under /workspace.")
		}
		old, replacement := stringArgument(arguments, "old"), stringArgument(arguments, "new")
		if old == "" {
			return toolFailure(agentteam.ErrInvalidArguments, "old must not be empty.")
		}
		files, err := sandbox.Files(ctx, id, path)
		if err != nil {
			return sandboxFailure(err)
		}
		if files.Content == nil {
			return toolFailure("path_rejected", "This path is a directory.")
		}
		if files.Truncated {
			return toolFailure("file_too_large", "This file is too large to edit this way.")
		}
		count := strings.Count(*files.Content, old)
		if count != 1 {
			return toolFailure("no_unique_match", fmt.Sprintf("old matched %d times; it must match exactly once.", count))
		}
		if err := sandbox.Write(ctx, id, path, strings.Replace(*files.Content, old, replacement, 1)); err != nil {
			return sandboxFailure(err)
		}
		return toolJSON(map[string]string{"path": path, "status": "edited"})
	case agentteam.ToolListFiles:
		if !safePath(path) {
			return toolFailure("path_rejected", "Use a path under /workspace.")
		}
		files, err := sandbox.Files(ctx, id, path)
		if err != nil {
			return sandboxFailure(err)
		}
		if files.Content != nil {
			return toolFailure("path_rejected", "This path is a file; use read_file.")
		}
		return toolJSON(map[string]any{"entries": files.Entries, "truncated": files.Truncated})
	case agentteam.ToolSearchFiles:
		pattern := stringArgument(arguments, "pattern")
		if path == "" {
			path = "."
		}
		if pattern == "" || !safePath(path) {
			return toolFailure(agentteam.ErrInvalidArguments, "search_files needs a pattern and a path under /workspace.")
		}
		out, err := sandbox.Exec(ctx, id, sandboxExecRequest{Command: "grep -rnIE -e " + shellQuote(pattern) + " -- " + shellQuote(path), TimeoutSeconds: 120})
		if err != nil {
			return sandboxFailure(err)
		}
		// grep exits 1 for no match and above that for an error. Neither a timeout nor
		// an error may reach the model looking like an empty result.
		if out.TimedOut {
			return toolFailure(sandboxSearchFailed, "The search timed out and every process in the sandbox was stopped. Narrow the path; empty results here do not mean no match.")
		}
		if out.ExitCode > 1 {
			if out.Stdout == "" {
				return toolFailure(sandboxSearchFailed, "The search failed: "+strings.TrimSpace(out.Stderr))
			}
			return toolJSON(map[string]any{"matches": out.Stdout, "truncated": out.Truncated, "errors": strings.TrimSpace(out.Stderr)})
		}
		return toolJSON(map[string]any{"matches": out.Stdout, "truncated": out.Truncated})
	}
	return toolFailure(agentteam.ErrUnknownTool, "You do not have this tool.")
}

// gitCredential reads a connection's secret for one call. It goes to the sandbox
// manager and nowhere else: it is never stored, logged or returned.
func (e *teamEngine) gitCredential(starter auth.Principal, run agentteam.Run, grant agentteam.ToolGrant) (string, *toolOutcome) {
	if grant.Connection == "" {
		return "", nil
	}
	denied := toolFailure(agentteam.ErrAccessDenied, "The connection for this repository is not available.")
	if !e.s.resourceCheckerFor(starter, run.ProjectID)("connection", grant.Connection) {
		return "", &denied
	}
	connection, err := store.GetDoc[agentAPIConnection](e.docs(), agentConnectionKind, grant.Connection)
	if err != nil {
		return "", &denied
	}
	if connection.SecretRef == "none" {
		return "", nil
	}
	secret := connectionSecrets.Value(connection.SecretRef)
	if secret == "" {
		unavailable := toolFailure("credential_unavailable", "The connection's credential is not available.")
		return "", &unavailable
	}
	return secret, nil
}

// createPushBranch points the local kionga/<run-id>/<name> branch at HEAD, because
// the manager pushes a local branch of that name and a model never knows the run ID.
// branch comes from agentteam.BranchName, whose rule allows only letters, digits and
// . _ - in the name, and is quoted as well. It runs with no credential in the sandbox.
func (e *teamEngine) createPushBranch(ctx context.Context, sandboxID, repository, branch string) *toolOutcome {
	out, err := e.s.teamSandbox().Exec(ctx, sandboxID, sandboxExecRequest{
		Command:        "git -C " + shellQuote(agentteam.RepositoryDir(repository)) + " -c core.fsmonitor=false -c core.hooksPath=/dev/null update-ref " + shellQuote("refs/heads/"+branch) + " HEAD",
		TimeoutSeconds: 60,
	})
	if err != nil {
		failure := sandboxFailure(err)
		return &failure
	}
	if out.ExitCode != 0 {
		failure := toolFailure(sandboxGitFailed, "The branch could not be created from HEAD. Clone the repository and commit first. "+strings.TrimSpace(out.Stderr))
		return &failure
	}
	return nil
}

func (e *teamEngine) executeGit(ctx context.Context, run agentteam.Run, worker agentteam.Worker, lease *teamLease, starter auth.Principal, call agentteam.ToolCall, arguments map[string]any) toolOutcome {
	member, _ := run.Snapshot.Member(worker.Agent)
	grants := []agentteam.ToolGrant{}
	for _, grant := range member.Tools {
		if grant.Kind == "git" {
			grants = append(grants, grant)
		}
	}
	findGrant := func(repository string) (agentteam.ToolGrant, bool) {
		if repository == "" && len(grants) == 1 {
			return grants[0], true
		}
		for _, grant := range grants {
			if grant.Repository == repository {
				return grant, true
			}
		}
		return agentteam.ToolGrant{}, false
	}
	id, err := e.ensureSandbox(ctx, run, worker, lease)
	if err != nil {
		return sandboxFailure(err)
	}
	sandbox := e.s.teamSandbox()
	switch call.Name {
	case agentteam.ToolGitDiff:
		diff, err := sandbox.Diff(ctx, id)
		if err != nil {
			return sandboxFailure(err)
		}
		return toolJSON(diff)
	case agentteam.ToolGitClone:
		grant, ok := findGrant(stringArgument(arguments, "repository"))
		if !ok {
			return toolFailure(agentteam.ErrNotPermitted, "This repository is not granted to you.")
		}
		ref := stringArgument(arguments, "ref")
		if ref != "" && !gitRef.MatchString(ref) {
			return toolFailure(agentteam.ErrInvalidArguments, "ref is not valid.")
		}
		credential, failure := e.gitCredential(starter, run, grant)
		if failure != nil {
			return *failure
		}
		commit, err := sandbox.Clone(ctx, id, grant.Repository, ref, credential)
		if err != nil {
			return sandboxFailure(err)
		}
		return toolJSON(map[string]string{"repository": grant.Repository, "path": agentteam.RepositoryDir(grant.Repository), "commit": commit})
	case agentteam.ToolGitPush:
		grant, ok := findGrant(stringArgument(arguments, "repository"))
		if !ok {
			return toolFailure(agentteam.ErrNotPermitted, "This repository is not granted to you. With several grants, name the repository.")
		}
		branch, valid := agentteam.BranchName(run.ID, stringArgument(arguments, "branch"))
		if !valid {
			return toolFailure("branch_rejected", "Give a short branch name without / or ..; the platform places it under kionga/<run-id>/.")
		}
		credential, failure := e.gitCredential(starter, run, grant)
		if failure != nil {
			return *failure
		}
		if credential == "" {
			return toolFailure("credential_unavailable", "This repository grant has no connection, so it cannot push.")
		}
		if failure := e.createPushBranch(ctx, id, grant.Repository, branch); failure != nil {
			return *failure
		}
		pushed, err := sandbox.Push(ctx, id, grant.Repository, branch, credential)
		if err != nil {
			return sandboxFailure(err)
		}
		return toolJSON(pushed)
	}
	return toolFailure(agentteam.ErrUnknownTool, "You do not have this tool.")
}

// Pending arguments retain executable values until a result (including crash
// recovery's unknown outcome) is recorded. Scrub settled calls in that same write.
func redactSettledArguments(worker *agentteam.Worker) {
	for i := range worker.Transcript {
		for j := range worker.Transcript[i].ToolCalls {
			call := &worker.Transcript[i].ToolCalls[j]
			if call.Status == agentteam.CallDone || call.Status == agentteam.CallError {
				call.Arguments = redactArguments(call.Arguments)
			}
		}
	}
}

// Compare JSONB decimals exactly without expanding model-provided exponents.
type callDecimal struct {
	digits string
	scale  int64
}

func normalizedNumbers(v any) any {
	switch n := v.(type) {
	case []any:
		for i, x := range n {
			n[i] = normalizedNumbers(x)
		}
	case map[string]any:
		for k, x := range n {
			n[k] = normalizedNumbers(x)
		}
	case json.Number:
		text := string(n)
		neg := strings.HasPrefix(text, "-")
		text = strings.TrimPrefix(text, "-")
		var scale int64
		if i := strings.IndexAny(text, "eE"); i >= 0 {
			exp, err := strconv.ParseInt(text[i+1:], 10, 32)
			if err != nil {
				return n
			}
			scale = exp
			text = text[:i]
		}
		if i := strings.IndexByte(text, '.'); i >= 0 {
			scale -= int64(len(text) - i - 1)
			text = text[:i] + text[i+1:]
		}
		text = strings.TrimLeft(text, "0")
		if text == "" {
			return callDecimal{}
		}
		digits := strings.TrimRight(text, "0")
		scale += int64(len(text) - len(digits))
		if neg {
			digits = "-" + digits
		}
		return callDecimal{digits, scale}
	}
	return v
}
