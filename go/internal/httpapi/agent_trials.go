package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/redact"
	"github.com/kiongahq/platform/internal/store"
)

func init() {
	registerRoutes(func(s *Server, m *http.ServeMux) {
		m.HandleFunc("POST /api/v1/agent-definitions/{id}/trial", s.trial)
	})
}

// A saved definition may answer a single prompt without acquiring resource grants.
func (s *Server) trial(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if machineCredential(p) || !auth.Allowed(p, http.MethodPost, "/api/v1/team-runs") {
		writeError(w, 403, "access_denied", "Agent execution access is required.")
		return
	}
	doc, ok := definitionSpec.load(s, r)
	if !ok {
		writeError(w, 404, "not_found", "Agent not found.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	var body struct {
		Revision int    `json:"revision"`
		Question string `json:"question"`
	}
	if err := decode(r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	if body.Revision != doc.Revision {
		writeError(w, 409, "revision_conflict", "Reload this agent to test its latest saved revision.")
		return
	}
	run, err := newOpaqueID("atr-")
	if err != nil {
		writeError(w, 503, "unavailable", "Retry later.")
		return
	}
	id, err := newOpaqueID("atw-")
	if err != nil {
		writeError(w, 503, "unavailable", "Retry later.")
		return
	}
	definition := agentteam.DefaultDefinition(doc.Content)
	trial, err := agentteam.NewSolo(definition, doc.ProjectID, p.Subject, run, id, time.Now())
	if err != nil {
		writeError(w, 422, "invalid_agent", "Check the saved agent settings.")
		return
	}
	hadProfile := p.Provisioned
	access := func(project, subject string) bool {
		// A turn may outlive a grant. Re-read membership before dispatch and
		// before returning content, including for owner-only personal agents.
		live := p
		profile, err := s.store.AccessFor(p.Subject)
		switch {
		case err == nil:
			hadProfile = true
			live.Roles, live.Services, live.ProjectIDs = []string{profile.Role}, profile.Services, profile.ProjectIDs
			live.Disabled, live.Provisioned = profile.Disabled, true
		case hadProfile || !errors.Is(err, store.ErrNotFound):
			return false
		}
		if !auth.Allowed(live, http.MethodPost, "/api/v1/team-runs") || !definitionSpec.visible(s, live, doc) {
			return false
		}
		current, ok := definitionSpec.load(s, r)
		return ok && subject == p.Subject && project == current.ProjectID && current.Revision == doc.Revision
	}
	worker, system, tools, err := trial.Prepare(1, redact.String(body.Question), time.Now(), access, randomToken)
	if err != nil {
		writeError(w, 422, "invalid_trial", "Enter a question of up to 32,000 characters and check the saved revision.")
		return
	}
	budget := time.Duration(definition.Limits.MaxSeconds) * time.Second
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(budget + 10*time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()
	res, err := s.teamRunnerFor().Turn(ctx, turnRequest{RunID: run, WorkerID: id, Turn: 1, Model: definition.Model, System: system, Messages: turnMessages(worker), Tools: tools, MaxOutputTokens: min(8000, definition.Limits.MaxTokens)})
	if code, message := trialFailure(res, err); code != "" {
		writeError(w, 503, code, message)
		return
	}
	answer, err := trial.Accept(1, agentteam.ModelReply{Content: res.Content, ToolCalls: res.ToolCalls, Usage: res.Usage}, time.Now(), access, randomToken)
	if err != nil || boundaryLeak(answer) {
		writeError(w, 422, "invalid_reply", "No usable reply. Check model support, permissions and agent limits.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"answer": redact.String(answer), "model": redact.String(res.Model), "usage": res.Usage})
}

// trialFailure says why a turn gave no reply, in words for the person who asked.
// The runner's own message can hold provider details, so it is not passed on.
func trialFailure(res turnResponse, err error) (code, message string) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "runner_timeout", "The agent did not answer in time. Try again, or ask a shorter question."
	case errors.Is(err, errRunnerResponse):
		return "runner_unavailable", "The agent runner sent an answer that Kionga cannot use. Ask an operator to check the runner."
	case err != nil:
		return "runner_unavailable", "The agent runner cannot be reached. Ask an operator to check that it is running."
	case res.Error == nil && strings.TrimSpace(res.Model) != "":
		return "", ""
	case res.Error == nil:
		return "runner_unavailable", "The agent runner did not say which model answered. Ask an operator to check the runner."
	}
	switch res.Error.Code {
	case "rate_limited":
		if wait := res.Error.RetryAfterSeconds; wait > 0 {
			return "rate_limited", fmt.Sprintf("The model is busy. Try again in %d seconds.", wait)
		}
		return "rate_limited", "The model is busy. Try again later."
	case agentteam.ErrProviderUnavailable:
		return agentteam.ErrProviderUnavailable, "The model did not answer in time or cannot be reached. Try again. If it keeps failing, ask an operator to check the model."
	case "invalid_request":
		return "invalid_request", "The model refused this request. Check the agent's model and its token limit."
	}
	return "model_error", "The model gave no usable answer. Try again, or choose another model for this agent."
}

func boundaryLeak(text string) bool {
	// A closing marker inside quoted evidence is safe: Frame neutralizes it.
	// Reject wrapper openings and echoed delivery attributes, including variants.
	t := strings.ToLower(text)
	return agentteam.HasFrameOpening(text) || (strings.Contains(t, "nonce=") && agentteam.HasFrameOpening(strings.ReplaceAll(t, "&lt;", "<")))
}
