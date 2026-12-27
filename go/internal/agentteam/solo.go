package agentteam

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Solo is the turn policy for one draft worker. It owns no runner, goroutine
// or storage. Only a lease holder may apply it. A gateway must supply live
// access checks, redacted input/replies and a fresh frame nonce.
type Solo struct {
	closed        bool
	cancelledTurn int
	subject       string
	missing       string
	snapshot      Snapshot
	worker        Worker
}

type SoloAccess func(project, subject string) bool

var errTrial = errors.New("invalid solo turn")

func NewSolo(d DefinitionContent, project, subject, run, id string, now time.Time) (*Solo, error) {
	d = DefaultDefinition(d)
	if len(ValidateDefinition(d)) > 0 || project == "" || subject == "" || run == "" || id == "" || now.IsZero() {
		return nil, errTrial
	}
	if d.Persona != nil {
		p := *d.Persona
		d.Persona = &p
	}
	// Trials are text only, even if the reusable definition has grants.
	missing := missingGrants(d.Tools)
	d.Tools = []ToolGrant{}
	d.Workspace = "none"
	limits := TeamLimits{MaxWorkersTotal: 1, MaxConcurrentWorkers: 1, MaxTokens: d.Limits.MaxTokens, MaxSeconds: d.Limits.MaxSeconds}
	return &Solo{subject: subject, missing: missing, snapshot: Snapshot{Team: TeamContent{Limits: limits}, Members: []MemberSnapshot{{DefinitionContent: d}}},
		worker: Worker{ID: id, RunID: run, ProjectID: project, Role: RoleWorker, Agent: d.Name, Status: WorkerIdle, CreatedAt: now, UpdatedAt: now}}, nil
}

var grantNames = []struct{ kind, name string }{
	{"knowledge", "knowledge bases"}, {"dataset", "datasets"}, {"connection", "API connections"},
	{"tool", "registered tools"}, {"git", "repositories"}, {"sandbox", "a code workspace"},
}

// A small model otherwise answers a question about a policy or an order with an
// invented rule or result. Saying what to do in each case works better than a
// general warning; measure a change with the trial evaluations.
const (
	trialRule = `This is a test. You have no records, no documents and no tools, and you have done nothing for the person.
` + trialOnRecord + ` If no sentence states it, do not answer yes or no and do not name a price. Say: I cannot check that here. Then ask for the one thing you need.` + trialLimits
	trialOnRecord = `A question about a policy, an order, a payment or anything else that is on record: answer only from a sentence in the question or in your instructions.`
	trialLimits   = ` Never state a rule, a number of days, a price or a result that no sentence states.
Any other request, such as writing, rewording or a calculation: do it.`
)

// missingGrants tells the model what a trial leaves out, by kind only. Without
// it a model answers from its instructions as if it had read the source.
func missingGrants(tools []ToolGrant) string {
	var names []string
	for _, grant := range grantNames {
		if slices.ContainsFunc(tools, func(t ToolGrant) bool { return t.Kind == grant.kind }) {
			names = append(names, grant.name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "This is a test. In a real run you have " + strings.Join(names, ", ") + ". In this test none of them is available, and nothing was searched, read or run.\n" +
		trialOnRecord + " If no sentence states it, do not answer yes or no. Say: I cannot check that in this test. Then name what you would need to check." + trialLimits
}

// Close succeeds only between turns after an answer. A completed worker
// otherwise waits for another message until the trial expires.
func (s *Solo) Close(now time.Time) error {
	if s.closed || s.worker.Status != WorkerCompleted || now.Before(s.worker.UpdatedAt) || now.Sub(s.worker.CreatedAt) >= soloLifetime {
		return errTrial
	}
	s.closed = true
	return nil
}

func (s *Solo) Cancel() {
	if s.closed || s.worker.Status == WorkerFailed {
		return
	}
	if s.worker.Status == WorkerRunning {
		s.cancelledTurn = s.worker.Turns + 1
	}
	s.worker.Status = WorkerCancelled
	s.worker.NotifyPending = false
}

const soloLifetime = 24 * time.Hour

func (s *Solo) allowed(access SoloAccess) bool {
	return access != nil && access(s.worker.ProjectID, s.subject)
}

// Prepare uses the normal message delivery and worker budget rules. A
// detached transcript prevents a runner from changing prior turns.
func (s *Solo) Prepare(turn int, question string, now time.Time, access SoloAccess, nonce func() string) (Worker, string, []Tool, error) {
	w := s.worker
	if s.closed || turn != w.Turns+1 || (w.Status != WorkerIdle && w.Status != WorkerCompleted) || nonce == nil ||
		!utf8.ValidString(question) || strings.TrimSpace(question) == "" || utf8.RuneCountInString(question) > 32000 {
		return Worker{}, "", nil, errTrial
	}
	if now.Before(w.UpdatedAt) || now.Sub(w.CreatedAt) >= soloLifetime {
		return Worker{}, "", nil, errTrial
	}
	if !s.allowed(access) {
		return Worker{}, "", nil, errors.New(ErrOwnerAccessLost)
	}
	if err := AddInbox(&w, InboxMessage{ID: w.ID + ":" + strconv.Itoa(turn), Source: "person", Kind: "message", Body: question}); err != nil {
		return Worker{}, "", nil, err
	}
	Deliver(&w, nonce)
	if NextStep(w) != StepModel || WorkerBudget(w, s.snapshot) != "" {
		return Worker{}, "", nil, errors.New(ErrBudgetExceeded)
	}
	w.Status, w.Report, w.UpdatedAt = WorkerRunning, "", now
	data, err := json.Marshal(w)
	if err != nil {
		return Worker{}, "", nil, errTrial
	}
	var detached Worker
	if json.Unmarshal(data, &detached) != nil {
		return Worker{}, "", nil, errTrial
	}
	s.worker = w
	d := s.snapshot.Members[0]
	prompt := appendPersona([]string{BaseRules, "Reply directly to the person using finish. There are no resource tools or other workers.", "Your instructions:\n" + d.Instructions}, d.Persona)
	if s.missing != "" {
		prompt = append(prompt, s.missing)
	} else {
		prompt = append(prompt, trialRule)
	}
	tool := Tool{Name: ToolFinish, Kind: "builtin", Class: ClassGateway, Description: "Send the answer to the person.", InputSchema: object([]string{"report"}, map[string]any{"report": text()})}
	return detached, strings.Join(prompt, "\n\n"), []Tool{tool}, nil
}

// Accept settles only text or a single finish intent. Never dispatch
// arbitrary calls returned by a provider, even for one turn.
func (s *Solo) Accept(turn int, reply ModelReply, now time.Time, access SoloAccess, nonce func() string) (string, error) {
	w := &s.worker
	late := w.Status == WorkerCancelled && s.cancelledTurn == turn
	if (!late && w.Status != WorkerRunning) || turn != w.Turns+1 {
		return "", errTrial
	}
	fail := func(code string) (string, error) {
		Fail(w, code, "Trial stopped.", false)
		w.NotifyPending = false
		return "", errors.New(code)
	}
	// Charge the provider once, even when access was revoked or the reply
	// cannot be released. Reject malformed counts before integer addition.
	previous := w.Usage
	remaining := math.MaxInt - previous.Total()
	u := reply.Usage
	if u.InputTokens < 0 || u.OutputTokens < 0 || u.InputTokens > remaining || u.OutputTokens > remaining-u.InputTokens {
		if late {
			return "", errTrial
		}
		return fail(ErrBudgetExceeded)
	}
	w.Usage = previous.Add(u)
	if late {
		s.cancelledTurn = 0
		return "", errTrial
	}
	if now.Before(w.UpdatedAt) {
		return fail("clock_regression")
	}
	w.ActiveMillis += now.Sub(w.UpdatedAt).Milliseconds()
	if !s.allowed(access) {
		return fail(ErrOwnerAccessLost)
	}
	limits := s.snapshot.Team.Limits
	if w.Usage.Total() > limits.MaxTokens || w.ActiveMillis >= int64(limits.MaxSeconds)*1000 || now.Sub(w.CreatedAt) >= soloLifetime {
		return fail(ErrBudgetExceeded)
	}
	answer := reply.Content
	if len(reply.ToolCalls) > 0 {
		if len(reply.ToolCalls) != 1 || reply.ToolCalls[0].Name != ToolFinish || nonce == nil {
			return fail(ErrNotPermitted)
		}
		raw := reply.ToolCalls[0].Arguments
		var args map[string]string
		if len(raw) > MaxToolOutput || !utf8.Valid(raw) || json.Unmarshal(raw, &args) != nil || len(args) != 1 {
			return fail(ErrInvalidArguments)
		}
		answer = args["report"]
		// Retain only the parsed answer, never raw provider arguments.
		encoded, _ := json.Marshal(map[string]string{"report": answer})
		reply.ToolCalls = []ModelCall{{Name: ToolFinish, Arguments: encoded}}
		reply.Content = ""
	}
	if len(answer) > MaxToolOutput || !utf8.ValidString(answer) || strings.TrimSpace(answer) == "" {
		return fail(ErrInvalidArguments)
	}
	candidate := *w
	candidate.Usage = previous
	candidate.Transcript = w.Transcript[:len(w.Transcript):len(w.Transcript)]
	ApplyReply(&candidate, reply)
	if call, ok := PendingCall(candidate); ok {
		ApplyResult(&candidate, call.ID, "Delivered.", nonce(), false)
	}
	if TranscriptBytes(candidate) > MaxTranscriptBytes {
		return fail(ErrTranscriptTooLarge)
	}
	*w = candidate
	Complete(w, answer)
	w.NotifyPending = false
	w.UpdatedAt = now
	return answer, nil
}
