package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kiongahq/platform/internal/agentgraph"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
)

// Native graph runs execute in agent-runtime's designer runner, never in the
// gateway. The gateway records the run, hands the runner a run-scoped
// credential, and the runner calls back through the internal listener for
// every model, tool, knowledge, dataset or API call. The credential carries
// the caller's identity confined to the design's project and to the
// resource-call routes below; it dies when the run ends or is cancelled, and
// the RBAC resolver re-reads grants on every call, so revoked access stops
// the next call of a running graph.
const designRunKind = "agent_design_run"

const (
	maxRunEvents        = 1000
	maxRunEventBytes    = 256 << 10
	maxRunsPerDesign    = 50
	maxRunInputChars    = 32000
	runFlushInterval    = 400 * time.Millisecond
	runWriteTime        = 5 * time.Second  // for one write of a run's events
	runSaveTime         = 15 * time.Second // for storing the end of a run, retries included
	runCredentialGrace  = 30 * time.Second
	designRunCredential = "designer_run"
)

var designRunID = regexp.MustCompile(`^agr-[a-f0-9]{24}$`)

// runResourceRoutes are the only API calls a run credential may make.
var runResourceRoutes = []*regexp.Regexp{
	regexp.MustCompile(`^POST /api/v1/models/[^/]+/predict$`),
	regexp.MustCompile(`^POST /api/v1/functions/[^/]+/invoke$`),
	regexp.MustCompile(`^POST /api/v1/agent-api-connections/[^/]+/invoke$`),
	regexp.MustCompile(`^GET /api/v1/knowledge-bases$`),
	regexp.MustCompile(`^POST /api/v1/knowledge-bases/[^/]+/search$`),
	regexp.MustCompile(`^GET /api/v1/datasets/[^/]+/object$`),
	regexp.MustCompile(`^POST /api/v1/agent-approvals$`),
	regexp.MustCompile(`^GET /api/v1/agent-approvals/apr-[a-f0-9]{24}$`),
}

type runIDKey struct{}

// verifiedRunID is the run a designer run credential belongs to, set only by
// DesignerRunIdentity after the token is checked (never from a header).
func verifiedRunID(r *http.Request) string {
	id, _ := r.Context().Value(runIDKey{}).(string)
	return id
}

type designTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}
type designRunUsage struct {
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}
type designRun struct {
	ID               string            `json:"id"`
	DesignID         string            `json:"design_id"`
	VersionID        string            `json:"version_id,omitempty"`
	EvaluationID     string            `json:"evaluation_id,omitempty"`
	ProjectID        string            `json:"project_id"`
	Subject          string            `json:"subject"`
	Roles            []string          `json:"roles,omitempty"`
	Mode             string            `json:"mode"`
	Revision         int               `json:"revision"`
	ContentSHA256    string            `json:"content_sha256"`
	Status           string            `json:"status"`
	TokenHash        string            `json:"token_hash,omitempty"`
	IdempotencyKey   string            `json:"idempotency_key,omitempty"`
	Input            string            `json:"input"`
	SessionID        string            `json:"session_id,omitempty"`
	StopAfter        string            `json:"stop_after,omitempty"`
	AllowSideEffects bool              `json:"allow_side_effects"`
	LocalKnowledge   []string          `json:"local_knowledge,omitempty"` // local indexes it could quote, see knowledgeReader
	Events           []json.RawMessage `json:"events"`
	Output           string            `json:"output,omitempty"`
	Error            string            `json:"error,omitempty"`
	Usage            designRunUsage    `json:"usage"`
	DurationMS       int64             `json:"duration_ms"`
	CreatedAt        time.Time         `json:"created_at"`
	FinishedAt       *time.Time        `json:"finished_at,omitempty"`
	ExpiresAt        time.Time         `json:"expires_at"`

	// OutputRequirement is the rule the final reply is checked against.
	OutputRequirement *outputRequirement `json:"output_requirement,omitempty"`
}

// view hides credentials and marks runs whose executor vanished (gateway
// restart) as failed instead of running forever.
func (run designRun) view() designRun {
	run.TokenHash, run.IdempotencyKey, run.Roles = "", "", nil
	if (run.Status == "running" || run.Status == "cancelling") && time.Now().After(run.ExpiresAt.Add(runCredentialGrace)) {
		run.Status, run.Error = "failed", "The run was interrupted before it finished."
	}
	if run.Events == nil {
		run.Events = []json.RawMessage{}
	}
	return run
}

// manual reports whether a person started the run, of a saved revision or of a
// published version. The runs of an evaluation belong to its report.
func (run designRun) manual() bool { return run.Mode == "playground" || run.Mode == "version" }

func (run designRun) terminal() bool {
	return run.Status == "succeeded" || run.Status == "failed" || run.Status == "cancelled"
}

type runRequest struct {
	Revision         int          `json:"revision"`
	Input            string       `json:"input"`
	SessionID        string       `json:"session_id"`
	History          []designTurn `json:"history"`
	AllowSideEffects bool         `json:"allow_side_effects"`
	StopAfter        string       `json:"stop_after"`

	// output comes from the saved revision or version, never from the caller.
	output *outputRequirement
}

// designRunner holds runner configuration and the cancel functions of runs
// executing on this replica.
type designRunner struct {
	mu      sync.Mutex
	cancels map[string]context.CancelFunc
	client  *http.Client
}

var runner = &designRunner{cancels: map[string]context.CancelFunc{}, client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}

func runnerURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("KIONGA_AGENT_DESIGNER_RUNNER_URL")), "/")
}

// runnerCallbackURL is the internal listener the runner calls for resources.
func runnerCallbackURL() string {
	if value := strings.TrimSpace(os.Getenv("KIONGA_AGENT_DESIGNER_CALLBACK_URL")); value != "" {
		return strings.TrimRight(value, "/")
	}
	return "http://gateway:8087/api/v1"
}

func newOpaqueID(prefix string) (string, error) {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(raw), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ownedDesign loads a design the caller may see.
func (s *Server) ownedDesign(r *http.Request) (agentDesign, bool) {
	item, err := store.GetDoc[agentDesign](s.store, agentDesignKind, r.PathValue("id"))
	if err != nil || !projectAllowed(s.store, principal(r), item.ProjectID) {
		return agentDesign{}, false
	}
	return item, true
}

// designRevisionGraph returns the normalized graph of the current revision
// or of a retained earlier one.
func designRevisionGraph(design agentDesign, revision int) (agentgraph.Graph, int, bool) {
	graph := design.graph()
	if revision != 0 && revision != design.Revision {
		found := false
		for _, old := range design.History {
			if old.Revision == revision {
				graph = agentgraph.Graph{Name: old.Name, Description: old.Description, Nodes: old.Nodes, Edges: old.Edges, Settings: old.Settings}
				found = true
				break
			}
		}
		if !found {
			return agentgraph.Graph{}, 0, false
		}
	} else {
		revision = design.Revision
	}
	graph.Nodes = cloneNodes(graph.Nodes)
	graph.Edges = append([]designEdge(nil), graph.Edges...)
	agentgraph.Default().Normalize(&graph)
	return graph, revision, true
}

func (s *Server) createDesignRun(w http.ResponseWriter, r *http.Request) {
	design, ok := s.ownedDesign(r)
	if !ok {
		writeError(w, 404, "not_found", "design not found")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	var req runRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	graph, revision, found := designRevisionGraph(design, req.Revision)
	if !found {
		writeError(w, 404, "not_found", "revision not found")
		return
	}
	if req.StopAfter != "" {
		exists := false
		for _, node := range graph.Nodes {
			exists = exists || node.ID == req.StopAfter
		}
		if !exists {
			writeError(w, 422, "validation_error", "stop_after must name a node in the graph")
			return
		}
	}
	req.output = design.outputAt(revision)
	run, status, err := s.startDesignRun(r, design, graph, revision, req, "playground", "", "")
	if err != nil {
		writeRunError(w, status, err)
		return
	}
	writeJSON(w, status, run.view())
}

type runStartError struct {
	code    string
	message string
	issues  []agentgraph.Issue
}

func (e *runStartError) Error() string { return e.message }

func writeRunError(w http.ResponseWriter, status int, err error) {
	var startErr *runStartError
	if errors.As(err, &startErr) {
		body := map[string]any{"error": startErr.code, "message": startErr.message}
		if startErr.issues != nil {
			body["issues"] = startErr.issues
		}
		writeJSON(w, status, body)
		return
	}
	log.Printf("agent designer: run_failed: %v", err)
	writeError(w, status, "run_failed", runNotStarted)
}

// runNotStarted is what a person reads when the cause belongs in the log.
const runNotStarted = "The run could not be started. Try again."

// runCaller is who starts a run: the principal whose access every resource
// call is checked against, and the audit actor.
type runCaller struct {
	principal      auth.Principal
	actor          string
	idempotencyKey string
}

func callerOf(r *http.Request) runCaller {
	return runCaller{principal: principal(r), actor: actor(r), idempotencyKey: strings.TrimSpace(r.Header.Get("Idempotency-Key"))}
}

// startDesignRun validates, records and launches a run. It returns the
// stored run and the HTTP status to report (202 new, 200 idempotent replay).
func (s *Server) startDesignRun(r *http.Request, design agentDesign, graph agentgraph.Graph, revision int, req runRequest, mode, versionID, evaluationID string) (designRun, int, error) {
	run, token, flows, status, err := s.prepareDesignRun(callerOf(r), design, graph, revision, req, mode, versionID, evaluationID)
	if err == nil && status == 200 && !s.knowledgeReader(r)(run.ProjectID, run.LocalKnowledge) {
		return designRun{}, 404, &runStartError{code: "not_found", message: "run not found"}
	}
	if err != nil || status != 202 {
		return run, status, err
	}
	timeout := time.Duration(graph.Settings.TimeoutSeconds)*time.Second + 10*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	runner.track(run.ID, cancel)
	go func() {
		defer runner.untrack(run.ID, cancel)
		_, _ = s.executeDesignRun(ctx, run, graph, flows, req.History, token) // it logs its error
	}()
	return run, 202, nil
}

// errEndNotStored reports a run that ended here while its record still says
// that it is running.
var errEndNotStored = errors.New("the end of the run could not be stored")

// runSync records and executes a run on the calling goroutine (evaluations). A
// run comes with an error when its record does not show how it ended.
func (s *Server) runSync(parent context.Context, caller runCaller, design agentDesign, graph agentgraph.Graph, revision int, req runRequest, mode, versionID, evaluationID string) (designRun, error) {
	run, token, flows, _, err := s.prepareDesignRun(caller, design, graph, revision, req, mode, versionID, evaluationID)
	if err != nil {
		return designRun{}, err
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(graph.Settings.TimeoutSeconds)*time.Second+10*time.Second)
	runner.track(run.ID, cancel)
	defer runner.untrack(run.ID, cancel)
	return s.executeDesignRun(ctx, run, graph, flows, req.History, token)
}

func (s *Server) prepareDesignRun(caller runCaller, design agentDesign, graph agentgraph.Graph, revision int, req runRequest, mode, versionID, evaluationID string) (designRun, string, map[string]agentgraph.Graph, int, error) {
	if runnerURL() == "" {
		return designRun{}, "", nil, 503, &runStartError{code: "runner_unavailable", message: "The agent designer runner is not configured (KIONGA_AGENT_DESIGNER_RUNNER_URL)."}
	}
	if !auth.Allowed(caller.principal, http.MethodPost, "/api/v1/agent-designs/"+design.ID+"/runs") {
		return designRun{}, "", nil, 403, &runStartError{code: "access_denied", message: "Running agents is not assigned to this user."}
	}
	if strings.TrimSpace(req.Input) == "" || len([]rune(req.Input)) > maxRunInputChars {
		return designRun{}, "", nil, 422, &runStartError{code: "validation_error", message: fmt.Sprintf("input must contain 1–%d characters", maxRunInputChars)}
	}
	if len(req.History) > 50 || len(req.SessionID) > 128 {
		return designRun{}, "", nil, 422, &runStartError{code: "validation_error", message: "Send at most 50 history turns and a session ID of at most 128 characters."}
	}
	for _, turn := range req.History {
		if (turn.Role != "user" && turn.Role != "assistant") || len([]rune(turn.Text)) > maxRunInputChars {
			return designRun{}, "", nil, 422, &runStartError{code: "validation_error", message: "History turns need a user or assistant role and at most 32000 characters."}
		}
	}
	checker := s.resourceCheckerFor(caller.principal, design.ProjectID)
	issues := agentgraph.Default().Validate(graph, checker)
	resolved, flowIssues := s.resolveFlows(design.ProjectID, graph, checker)
	issues = append(issues, flowIssues...)
	flows := flowGraphs(resolved)
	if !agentgraph.Runnable(issues) {
		return designRun{}, "", nil, 422, &runStartError{code: "graph_not_runnable", message: "Fix the validation errors before running.", issues: issues}
	}
	if len(caller.idempotencyKey) > 128 {
		return designRun{}, "", nil, 422, &runStartError{code: "validation_error", message: "Idempotency-Key can have at most 128 characters."}
	}
	subject := caller.principal.Subject
	if caller.idempotencyKey != "" {
		runs, err := docsOfDesign[designRun](s.store, designRunKind, design.ID)
		if err != nil {
			log.Printf("agent designer: runs_unavailable: %v", err)
			return designRun{}, "", nil, 503, &runStartError{code: "runs_unavailable", message: "Earlier runs could not be read, so this run was not started. Try again with the same Idempotency-Key."}
		}
		for _, existing := range runs {
			if existing.Subject == subject && existing.IdempotencyKey == caller.idempotencyKey {
				return existing, "", nil, 200, nil
			}
		}
	}
	hash, err := agentgraph.Hash(graph)
	if err != nil {
		return designRun{}, "", nil, 500, err
	}
	id, err := newOpaqueID("agr-")
	if err != nil {
		return designRun{}, "", nil, 500, err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return designRun{}, "", nil, 500, err
	}
	token := hex.EncodeToString(secret)
	now := time.Now().UTC()
	timeout := time.Duration(graph.Settings.TimeoutSeconds) * time.Second
	run := designRun{ID: id, DesignID: design.ID, VersionID: versionID, EvaluationID: evaluationID, ProjectID: design.ProjectID, Subject: subject, Roles: caller.principal.Roles,
		Mode: mode, Revision: revision, ContentSHA256: hash, Status: "running", TokenHash: hashToken(token), IdempotencyKey: caller.idempotencyKey,
		Input: req.Input, SessionID: req.SessionID, StopAfter: req.StopAfter, AllowSideEffects: req.AllowSideEffects, LocalKnowledge: localRefs(graph, flows), OutputRequirement: req.output,
		Events: []json.RawMessage{}, CreatedAt: now, ExpiresAt: now.Add(timeout + 10*time.Second)}
	saved, err := store.UpdateDoc(s.store, designRunKind, id, func(_ designRun, exists bool) (designRun, error) {
		if exists {
			return designRun{}, store.ErrConflict
		}
		return run, nil
	}, "agent_design_run.started", caller.actor)
	if err != nil {
		return designRun{}, "", nil, 500, err
	}
	if run.manual() {
		s.pruneDesignRuns(design.ID, caller.actor)
	}
	return saved, token, flows, 202, nil
}

func (d *designRunner) track(id string, cancel context.CancelFunc) {
	d.mu.Lock()
	d.cancels[id] = cancel
	d.mu.Unlock()
}

func (d *designRunner) untrack(id string, cancel context.CancelFunc) {
	cancel()
	d.mu.Lock()
	delete(d.cancels, id)
	d.mu.Unlock()
}

// pruneDesignRuns keeps the newest finished runs of a design (bounded retention).
func (s *Server) pruneDesignRuns(designID, actorName string) {
	runs := []designRun{}
	for _, run := range store.ListDocs[designRun](s.store, designRunKind) {
		if run.DesignID == designID && run.manual() {
			runs = append(runs, run)
		}
	}
	if len(runs) <= maxRunsPerDesign {
		return
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt.After(runs[j].CreatedAt) })
	for _, run := range runs[maxRunsPerDesign:] {
		if run.view().terminal() {
			_ = s.store.DeleteDocument(designRunKind, run.ID, "agent_design_run.pruned", actorName)
		}
	}
}

type runnerPayload struct {
	RunID            string                      `json:"run_id"`
	Graph            agentgraph.Graph            `json:"graph"`
	Input            string                      `json:"input"`
	SessionID        string                      `json:"session_id"`
	History          []designTurn                `json:"history"`
	AllowSideEffects bool                        `json:"allow_side_effects"`
	StopAfter        string                      `json:"stop_after,omitempty"`
	Subflows         map[string]agentgraph.Graph `json:"subflows,omitempty"`
	Gateway          struct {
		URL      string `json:"url"`
		RunToken string `json:"run_token"`
	} `json:"gateway"`
}

type runEventHead struct {
	Seq    int    `json:"seq"`
	Type   string `json:"type"`
	Output string `json:"output"`
	Usage  *struct {
		InputTokens  int     `json:"input_tokens"`
		OutputTokens int     `json:"output_tokens"`
		CostUSD      float64 `json:"cost_usd"`
	} `json:"usage"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// executeDesignRun streams the runner's NDJSON events into the run record.
// It returns the final run so evaluations can score it synchronously, and
// errEndNotStored when the record could not be given that end.
func (s *Server) executeDesignRun(ctx context.Context, run designRun, graph agentgraph.Graph, flows map[string]agentgraph.Graph, history []designTurn, token string) (designRun, error) {
	started := time.Now()
	var mu sync.Mutex
	flushing := make(chan struct{}, 1) // held by the write under way
	var pending runEvents
	final, stored := run, false
	lastSeq, lastStored := -1, -1
	finish := func(status, output, message string, usage designRunUsage) {
		final.Status, final.Output, final.Error, final.Usage = status, output, message, usage
	}
	// flush reports whether a write failed that may work later.
	flush := func(ctx context.Context, done bool) (again bool) {
		ctx, stop := context.WithTimeout(ctx, runWriteTime)
		defer stop()
		select {
		case flushing <- struct{}{}:
			defer func() { <-flushing }()
		case <-ctx.Done():
			return true
		}
		mu.Lock()
		taken := pending.take()
		snapshot := final
		mu.Unlock()
		action := ""
		if done {
			action = "agent_design_run.finished"
		}
		var ended *designRun // the stored run, when an earlier try has ended it
		updated, err := store.UpdateDocContext(ctx, s.store, designRunKind, run.ID, func(current designRun, exists bool) (designRun, error) {
			if !exists {
				return designRun{}, store.ErrNotFound
			}
			if current.FinishedAt != nil {
				ended = &current // stored, but the reply was lost
				return designRun{}, store.ErrSkipWrite
			}
			// A write that failed may have been stored all the same.
			events := taken
			for len(events) > 0 && len(current.Events) > 0 && eventSeq(events[0]) <= eventSeq(current.Events[len(current.Events)-1]) {
				events = events[1:]
			}
			if len(events) == 0 && !done {
				return designRun{}, store.ErrSkipWrite
			}
			room := maxRunEvents - len(current.Events)
			if room < len(events) {
				events = events[:max(room, 0)]
			}
			current.Events = append(current.Events, events...)
			if done {
				now := time.Now().UTC()
				current.Status, current.Output, current.Error, current.Usage = snapshot.Status, snapshot.Output, snapshot.Error, snapshot.Usage
				current.DurationMS, current.FinishedAt = time.Since(started).Milliseconds(), &now
			}
			return current, nil
		}, action, "system:agent-designer")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case ended != nil: // it was read, so it no longer matters whether this reply is lost too
			final, stored = *ended, true
		case err == nil && done:
			final, stored = updated, true
		case err != nil && !errors.Is(err, store.ErrSkipWrite) && !errors.Is(err, store.ErrNotFound):
			pending.putBack(taken) // the next flush tries again
			return true
		}
		return false
	}
	// Watch for cancellation requested on any replica.
	watch, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	go func() {
		ticker := time.NewTicker(runFlushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-watch.Done():
				return
			case <-ticker.C:
				flush(watch, false)
				var current designRun
				if raw, err := s.store.GetDocumentContext(watch, designRunKind, run.ID); err == nil && json.Unmarshal(raw, &current) == nil && current.Status == "cancelling" {
					runner.cancel(run.ID)
				}
			}
		}
	}()
	record := func(raw []byte) {
		var head runEventHead
		if len(raw) > maxRunEventBytes || json.Unmarshal(raw, &head) != nil || head.Seq <= lastSeq {
			return
		}
		lastSeq = head.Seq
		if head.Type == "node.delta" {
			// Token deltas go live to stream subscribers on this replica and
			// are not stored; node.completed carries the full text.
			deltas.publish(run.ID, lastStored, raw)
			return
		}
		lastStored = head.Seq
		mu.Lock()
		defer mu.Unlock()
		pending.add(append(json.RawMessage(nil), raw...))
		switch head.Type {
		case "run.completed":
			usage := designRunUsage{}
			if head.Usage != nil {
				usage = designRunUsage{InputTokens: head.Usage.InputTokens, OutputTokens: head.Usage.OutputTokens, CostUSD: head.Usage.CostUSD}
			}
			finish("succeeded", head.Output, "", usage)
		case "run.failed":
			message := "The run failed."
			if head.Error != nil {
				message = head.Error.Message
			}
			finish("failed", "", message, final.Usage)
		case "run.cancelled":
			finish("cancelled", "", "The run was cancelled.", final.Usage)
		}
	}
	synthesize := func(kind, code, message string) {
		event := map[string]any{"seq": lastSeq + 1, "type": kind, "run_id": run.ID, "ts": time.Now().UTC().Format(time.RFC3339Nano),
			"error": map[string]string{"code": code, "message": message}}
		raw, _ := json.Marshal(event)
		record(raw)
	}
	err := s.streamFromRunner(ctx, run, graph, flows, history, token, record)
	stopWatch() // also ends a write under way, whose events the last one stores
	mu.Lock()
	finished := final.Status != "running"
	// A run stopped at a chosen node has no final reply to check.
	if final.Status == "succeeded" && run.StopAfter == "" {
		if issue := run.OutputRequirement.check(final.Output); issue != "" {
			final.Status, final.Error = "failed", issue
		}
	}
	mu.Unlock()
	if !finished {
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			synthesize("run.cancelled", "cancelled", "The run was cancelled.")
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			synthesize("run.failed", "timeout", "The run exceeded its time limit.")
		case err != nil:
			log.Printf("agent designer run %s: %v", run.ID, err)
			var rejected *runnerRejection
			if errors.As(err, &rejected) {
				synthesize("run.failed", rejected.code, rejected.message)
			} else {
				synthesize("run.failed", "resource_unavailable", "The agent designer runner is unavailable.")
			}
		default:
			synthesize("run.failed", "node_error", "The runner ended without a result.")
		}
	}
	// Nothing else stores the end of a run, so give the database some seconds,
	// also when the run itself was cancelled.
	saving, stop := context.WithTimeout(context.WithoutCancel(ctx), runSaveTime)
	defer stop()
	tryAgain(saving, func() bool { return flush(saving, true) })
	mu.Lock()
	defer mu.Unlock()
	if !stored { // no time left, or the run was deleted
		log.Printf("agent designer run %s: its end could not be stored", run.ID)
		return final, errEndNotStored
	}
	return final, nil
}

// tryAgain calls try, with growing pauses, until it needs no other try. It
// reports false when ctx ended first.
func tryAgain(ctx context.Context, try func() (again bool)) bool {
	for wait := 100 * time.Millisecond; try(); wait *= 2 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
	return true
}

// runEvents are the events that wait for the next write. Only the first are
// kept, because no more are stored.
type runEvents []json.RawMessage

func (e *runEvents) add(events ...json.RawMessage) {
	*e = append(*e, events[:min(len(events), max(maxRunEvents-len(*e), 0))]...)
}

func (e *runEvents) take() runEvents {
	taken := *e
	*e = nil
	return taken
}

// putBack returns events of a write that failed. They come before the others.
func (e *runEvents) putBack(taken runEvents) {
	later := e.take()
	e.add(taken...)
	e.add(later...)
}

func (s *Server) streamFromRunner(ctx context.Context, run designRun, graph agentgraph.Graph, flows map[string]agentgraph.Graph, history []designTurn, token string, emit func([]byte)) error {
	payload := runnerPayload{RunID: run.ID, Graph: graph, Input: run.Input, SessionID: run.SessionID, History: history, AllowSideEffects: run.AllowSideEffects, StopAfter: run.StopAfter, Subflows: flows}
	if payload.History == nil {
		payload.History = []designTurn{}
	}
	payload.Gateway.URL, payload.Gateway.RunToken = runnerCallbackURL(), token
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, runnerURL()+"/runs", bytes.NewReader(body)) // #nosec G704 -- runner URL is operator configuration
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/x-ndjson")
	request.Header.Set("Authorization", "Bearer "+os.Getenv("KIONGA_AGENT_DESIGNER_RUNNER_TOKEN"))
	response, err := runner.client.Do(request) // #nosec G704 -- fixed operator-configured runner, redirects disabled
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		switch response.StatusCode {
		case http.StatusTooManyRequests:
			return &runnerRejection{code: "budget_exceeded", message: "The agent runner is at capacity; try again shortly."}
		case http.StatusUnprocessableEntity:
			return &runnerRejection{code: "invalid_graph", message: "The agent runner rejected this graph; validate it and try again."}
		}
		return fmt.Errorf("runner returned %d", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 64<<10), maxRunEventBytes+1)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) > 0 {
			emit(line)
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// runnerRejection is a runner refusal that the user can act on.
type runnerRejection struct{ code, message string }

func (e *runnerRejection) Error() string { return e.message }

func (d *designRunner) cancel(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if cancel := d.cancels[id]; cancel != nil {
		cancel()
		return true
	}
	return false
}

// designRunFor loads a run whose content the caller may read.
func (s *Server) designRunFor(r *http.Request) (designRun, bool) {
	run, ok := s.storedDesignRun(r)
	if !ok || !s.knowledgeReader(r)(run.ProjectID, run.LocalKnowledge) {
		return designRun{}, false
	}
	return run, true
}

// storedDesignRun also returns runs whose content is hidden from the caller.
func (s *Server) storedDesignRun(r *http.Request) (designRun, bool) {
	design, ok := s.ownedDesign(r)
	runID := r.PathValue("run_id")
	if !ok || !designRunID.MatchString(runID) {
		return designRun{}, false
	}
	run, err := store.GetDoc[designRun](s.store, designRunKind, runID)
	if err != nil || run.DesignID != design.ID {
		return designRun{}, false
	}
	return run, true
}

func (s *Server) designRuns(w http.ResponseWriter, r *http.Request) {
	design, ok := s.ownedDesign(r)
	if !ok {
		writeError(w, 404, "not_found", "design not found")
		return
	}
	items := []designRun{}
	readable := s.knowledgeReader(r)
	for _, run := range store.ListDocs[designRun](s.store, designRunKind) {
		if run.DesignID == design.ID && run.manual() && readable(run.ProjectID, run.LocalKnowledge) {
			run = run.view()
			run.Events = nil
			items = append(items, run)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	writeJSON(w, 200, map[string]any{"items": items, "total": len(items)})
}

func (s *Server) designRun(w http.ResponseWriter, r *http.Request) {
	run, ok := s.designRunFor(r)
	if !ok {
		writeError(w, 404, "not_found", "run not found")
		return
	}
	writeJSON(w, 200, run.view())
}

func (s *Server) cancelDesignRun(w http.ResponseWriter, r *http.Request) {
	run, ok := s.storedDesignRun(r)
	if !ok {
		writeError(w, 404, "not_found", "run not found")
		return
	}
	if !auth.Allowed(principal(r), http.MethodPost, r.URL.Path) {
		writeError(w, 403, "access_denied", "Running agents is not assigned to this user.")
		return
	}
	// Losing access to the knowledge must not stop anyone ending a run, but
	// the reply then carries only its status.
	respond := func(status int, current designRun) {
		view := current.view()
		if !s.knowledgeReader(r)(view.ProjectID, view.LocalKnowledge) {
			writeJSON(w, status, map[string]string{"id": view.ID, "status": view.Status})
			return
		}
		writeJSON(w, status, view)
	}
	if run.view().terminal() {
		respond(200, run)
		return
	}
	updated, err := store.UpdateDoc(s.store, designRunKind, run.ID, func(current designRun, exists bool) (designRun, error) {
		if !exists {
			return designRun{}, store.ErrNotFound
		}
		if current.terminal() {
			return designRun{}, store.ErrSkipWrite
		}
		current.Status = "cancelling"
		return current, nil
	}, "agent_design_run.cancelled", actor(r))
	if err != nil && !errors.Is(err, store.ErrSkipWrite) {
		writeStoreFailure(w, "cancel_failed", "The run could not be cancelled. Try again.", err)
		return
	}
	runner.cancel(run.ID)
	if updated.ID == "" {
		updated = run
	}
	respond(202, updated)
}

// knowledgeCheckAge is how long one check of the caller's knowledge access
// covers what a run's stream sends. Steady tokens are collected for that long,
// so that each token does not read the store.
const knowledgeCheckAge = 50 * time.Millisecond

// tokenQueue is how many live tokens may wait for one stream.
const tokenQueue = 256

// designRunEvents serves events after a sequence number: as Server-Sent
// Events when the client asks for text/event-stream (resuming from
// Last-Event-ID), otherwise as a JSON page for polling clients.
func (s *Server) designRunEvents(w http.ResponseWriter, r *http.Request) {
	run, ok := s.designRunFor(r)
	if !ok {
		writeError(w, 404, "not_found", "run not found")
		return
	}
	after := -1
	if value, err := strconv.Atoi(r.URL.Query().Get("after")); err == nil {
		after = value
	}
	if value, err := strconv.Atoi(r.Header.Get("Last-Event-ID")); err == nil && value > after {
		after = value
	}
	page := func(current designRun) ([]json.RawMessage, int) {
		out := []json.RawMessage{}
		last := after
		for _, raw := range current.Events {
			var head runEventHead
			if json.Unmarshal(raw, &head) == nil && head.Seq > after {
				out = append(out, raw)
				last = head.Seq
			}
		}
		return out, last
	}
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		events, last := page(run)
		view := run.view()
		writeJSON(w, 200, map[string]any{"status": view.Status, "events": events, "next": last, "done": view.terminal()})
		return
	}
	if _, ok := w.(http.Flusher); !ok {
		writeError(w, 501, "streaming_unavailable", "Event streaming is not available.")
		return
	}
	send := streamSender(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	// Send the headers now. A quiet run may have nothing else for a while.
	if !send("") {
		return
	}
	deadline := time.Now().Add(streamLifetime)
	heartbeat := time.Now()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	queue, unsubscribe := deltas.subscribe(run.ID)
	defer unsubscribe()
	missing := func() {
		send("event: end\ndata: {\"status\":\"missing\"}\n\n")
	}
	// Tokens are live and stored events come a little later, so a token waits
	// here until the event before it was sent. all also gives the waiting ones.
	// When too many wait, the rest stays in the queue, which drops what does
	// not fit.
	var held []liveToken
	arrived := func(sent int, all bool) (ready [][]byte) {
		// A token that belongs before a stored event is in the queue by now.
		queued := len(queue)
		for {
			for ; queued > 0 && (all || len(held) < tokenQueue); queued-- {
				held = append(held, <-queue)
			}
			sending := len(ready)
			for len(held) > 0 && (all || held[0].previous <= sent) {
				ready, held = append(ready, held[0].raw), held[1:]
			}
			if queued == 0 || len(ready) == sending {
				return ready
			}
		}
	}
	var checked time.Time
	// Access counts from before the check, so a change during it is seen next
	// time. The sign-in, the design and the run are read again each time.
	readable := func() bool {
		checked = time.Now()
		live, ok := s.liveRequest(r)
		if ok {
			_, ok = s.designRunFor(live)
		}
		return ok
	}
	for {
		current, err := store.GetDoc[designRun](s.store, designRunKind, run.ID)
		run.LocalKnowledge = current.LocalKnowledge
		events, last := page(current)
		view := current.view()
		// Taken after the run was read: once its end is stored, every token of
		// it is here. No event follows the end or the limit of stored events.
		tokens := arrived(last, view.terminal() || len(current.Events) >= maxRunEvents)
		if err != nil || !readable() {
			missing()
			return
		}
		for _, item := range runFrames(events, tokens) {
			// A slow reader can hold up a write for long enough to lose access.
			if time.Since(checked) >= min(knowledgeCheckAge, streamAccessCheck) {
				if r.Context().Err() != nil || time.Now().After(deadline) {
					return
				}
				if !readable() {
					missing()
					return
				}
			}
			if !send(item) {
				return
			}
			heartbeat = time.Now()
		}
		after = last
		if view.terminal() {
			status, _ := json.Marshal(map[string]string{"status": view.Status})
			send(fmt.Sprintf("event: end\ndata: %s\n\n", status))
			return
		}
		if time.Since(heartbeat) > 15*time.Second {
			if !send(": keep-alive\n\n") {
				return
			}
			heartbeat = time.Now()
		}
		if time.Now().After(deadline) {
			return
		}
	wait:
		arriving := queue
		if len(held) >= tokenQueue {
			arriving = nil
		}
		select {
		case <-r.Context().Done():
			return
		case raw := <-arriving:
			// A token can quote a passage, so access is checked after it
			// arrives and before it is sent. One check covers everything that
			// queued meanwhile, and a run without a local index needs one
			// only now and then.
			if pause := knowledgeCheckAge - time.Since(checked); pause > 0 && len(run.LocalKnowledge) > 0 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(pause):
				}
			}
			held = append(held, raw)
			ready := arrived(after, false)
			if len(ready) == 0 {
				goto wait
			}
			text := strings.Join(runFrames(nil, ready), "")
			if (len(run.LocalKnowledge) > 0 || time.Since(checked) >= streamAccessCheck) && !readable() {
				// End here. Checking again could pass after a brief failure,
				// and this piece of text would be missing.
				missing()
				return
			}
			if !send(text) {
				return
			}
			heartbeat = time.Now()
			goto wait
		case <-ticker.C:
		}
	}
}

func eventSeq(raw []byte) int {
	var head runEventHead
	_ = json.Unmarshal(raw, &head)
	return head.Seq
}

// runFrames writes stored events and live tokens as Server-Sent Events in the
// order of the run. Both lists are in that order. Only a stored event has an
// ID, because a client can resume only from those.
func runFrames(events []json.RawMessage, tokens [][]byte) []string {
	frames := make([]string, 0, len(events)+len(tokens))
	for len(events)+len(tokens) > 0 {
		if len(events) == 0 || len(tokens) > 0 && eventSeq(tokens[0]) < eventSeq(events[0]) {
			frames = append(frames, fmt.Sprintf("event: delta\ndata: %s\n\n", tokens[0]))
			tokens = tokens[1:]
			continue
		}
		frames = append(frames, fmt.Sprintf("id: %d\nevent: run\ndata: %s\n\n", eventSeq(events[0]), events[0]))
		events = events[1:]
	}
	return frames
}

// deltaHub relays token deltas from a run executing on this replica to its
// live event streams. Delivery is best effort: a slow subscriber drops
// deltas rather than slowing the run, and other replicas see only stored
// events.
type deltaHub struct {
	mu   sync.Mutex
	subs map[string]map[chan liveToken]struct{}
}

// liveToken is a token delta and the sequence number of the last event before
// it that is stored, or -1.
type liveToken struct {
	previous int
	raw      []byte
}

var deltas = &deltaHub{subs: map[string]map[chan liveToken]struct{}{}}

func (h *deltaHub) subscribe(runID string) (<-chan liveToken, func()) {
	ch := make(chan liveToken, tokenQueue)
	h.mu.Lock()
	if h.subs[runID] == nil {
		h.subs[runID] = map[chan liveToken]struct{}{}
	}
	h.subs[runID][ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs[runID], ch)
		if len(h.subs[runID]) == 0 {
			delete(h.subs, runID)
		}
		h.mu.Unlock()
	}
}

func (h *deltaHub) publish(runID string, previous int, raw []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[runID] {
		select {
		case ch <- liveToken{previous, append([]byte(nil), raw...)}:
		default:
		}
	}
}

// DesignerRunIdentity authenticates the agent designer runner's resource
// calls on the internal listener and passes every other request to next
// (the workspace identity handler). A request carrying run headers never
// falls through: it is authenticated as the run or rejected.
func DesignerRunIdentity(next, api http.Handler, docs store.Documents) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runID, token := r.Header.Get("X-Kionga-Run-ID"), r.Header.Get("X-Kionga-Run-Token")
		if runID == "" && token == "" {
			next.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || !designRunID.MatchString(runID) || len(token) < 40 || len(token) > 200 {
			http.Error(w, "run credential rejected", http.StatusUnauthorized)
			return
		}
		allowed := false
		for _, route := range runResourceRoutes {
			allowed = allowed || route.MatchString(r.Method+" "+r.URL.Path)
		}
		if !allowed {
			http.Error(w, "run credential cannot call this API", http.StatusForbidden)
			return
		}
		run, err := store.GetDoc[designRun](docs, designRunKind, runID)
		if err != nil || subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(run.TokenHash)) != 1 {
			http.Error(w, "run credential rejected", http.StatusUnauthorized)
			return
		}
		if run.Status != "running" || time.Now().After(run.ExpiresAt) {
			http.Error(w, "run is no longer active", http.StatusForbidden)
			return
		}
		r.Header.Del("X-Kionga-Run-ID")
		r.Header.Del("X-Kionga-Run-Token")
		// Roles from run start apply only when the subject has no stored
		// access profile (SSO group or local bootstrap administrators); the
		// RBAC resolver replaces them with current grants whenever one exists.
		roles := run.Roles
		if len(roles) == 0 {
			roles = []string{auth.RoleUser}
		}
		value := auth.Principal{Subject: run.Subject, Roles: roles, Credential: designRunCredential, WorkspaceProjectID: run.ProjectID}
		ctx := inBackground(context.WithValue(auth.WithPrincipal(r.Context(), value), runIDKey{}, run.ID))
		api.ServeHTTP(w, r.WithContext(ctx))
	})
}
