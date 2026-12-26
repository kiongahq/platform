package httpapi

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/kiongahq/platform/internal/store"
)

// A capability is what the gateway knows before it admits any work. Configured
// means admission will not refuse it. It never claims that a model answers.
// Unknown is an honest result: only a run can show what the runner supports.
type capability struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type teamCapabilities struct {
	Trials       capability `json:"trials"`
	Delegation   capability `json:"delegation"`
	CheckedPlans capability `json:"checked_plans"`
	Judge        capability `json:"judge"`
}

const (
	capabilityConfigured  = "configured"
	capabilityUnavailable = "unavailable"
	capabilityUnknown     = "unknown"

	reasonRunnerMissing   = "runner_missing"
	reasonFinishOnly      = "finish_only"
	reasonReportsDisabled = "reports_disabled"
	reasonProfileRequired = "profile_required"
	reasonJudgeMissing    = "judge_missing"
	reasonJudgeCredential = "judge_credential_missing"
)

func (s *Server) teamRunnerConfigured() bool { return s.teamRunnerClient != nil || runnerURL() != "" }

// delegationBlocked is the one rule for refusing an ordinary team run. Both the
// capability response and run admission use it, so they cannot disagree.
func (s *Server) delegationBlocked() string {
	switch {
	case !s.teamRunnerConfigured():
		return reasonRunnerMissing
	case os.Getenv("KIONGA_TEAM_RUNNER_FINISH_ONLY") == "true":
		return reasonFinishOnly
	}
	return ""
}

// judgeBlocked is the one rule for refusing a judged plan. A dedicated judge
// runner without its credential refuses every call, so it counts as missing.
func judgeBlocked() string {
	model := os.Getenv("KIONGA_TEAM_JUDGE_MODEL")
	switch {
	case strings.TrimSpace(model) == "" || strings.EqualFold(model, "mock"):
		return reasonJudgeMissing
	case strings.TrimSpace(os.Getenv("KIONGA_TEAM_JUDGE_RUNNER_URL")) != "" && os.Getenv("KIONGA_TEAM_JUDGE_RUNNER_TOKEN") == "":
		return reasonJudgeCredential
	}
	return ""
}

// teamCapabilities reports configuration only. It returns no address, model
// name or credential, and makes no runner call.
func (s *Server) teamCapabilities(w http.ResponseWriter, r *http.Request) {
	out := teamCapabilities{
		Trials:       capability{Status: capabilityConfigured},
		Delegation:   capability{Status: capabilityUnknown},
		CheckedPlans: capability{Status: capabilityConfigured},
		Judge:        capability{Status: capabilityConfigured},
	}
	if !s.teamRunnerConfigured() {
		out.Trials = capability{capabilityUnavailable, reasonRunnerMissing}
	}
	if reason := s.delegationBlocked(); reason != "" {
		out.Delegation = capability{capabilityUnavailable, reason}
	}
	if reason := judgeBlocked(); reason != "" {
		out.Judge = capability{capabilityUnavailable, reason}
	}
	_, err := s.store.AccessFor(principal(r).Subject)
	switch {
	case runnerURL() == "":
		out.CheckedPlans = capability{capabilityUnavailable, reasonRunnerMissing}
	case !reportsEnabled():
		out.CheckedPlans = capability{capabilityUnavailable, reasonReportsDisabled}
	case errors.Is(err, store.ErrNotFound):
		out.CheckedPlans = capability{capabilityUnavailable, reasonProfileRequired}
	case err != nil:
		out.CheckedPlans = capability{Status: capabilityUnknown}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func init() {
	registerRoutes(func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("GET /api/v1/team-runs/capabilities", s.teamCapabilities)
	})
}
