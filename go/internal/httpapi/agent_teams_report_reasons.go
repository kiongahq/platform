package httpapi

import (
	"context"
	"errors"
	"sort"
	"strings"

	team "github.com/kiongahq/platform/internal/agentteam"
)

// Reasons are fixed categories. They never quote the rubric, the report or a
// provider message, and they are never sent to the worker.
const (
	reasonNoReport         = "no_report"
	reasonWrapperText      = "wrapper_text"
	reasonSchemaMismatch   = "schema_mismatch"
	reasonBelowThreshold   = "below_threshold"
	reasonRepeatedReport   = "repeated_report"
	reasonNoBudget         = "no_budget"
	reasonNoTime           = "no_time"
	reasonJudgeInput       = "judge_input_too_large"
	reasonJudgeResponse    = "judge_bad_response"
	reasonJudgeTimeout     = "judge_timeout"
	reasonJudgeUnreachable = "judge_unreachable"
	reasonJudgeBusy        = "judge_busy"
	reasonJudgeError       = "judge_error"
	reasonJudgeModel       = "judge_model_mismatch"
	reasonJudgeNoScore     = "judge_no_score"
	reasonJudgeUsage       = "judge_usage_invalid"
	reasonInterrupted      = "interrupted"
)

// judgeOutcome separates a score below the threshold from the absence of a
// usable score. Only the first is a rejection of the report.
func judgeOutcome(j team.ReportJudge, res turnResponse, err error) (outcome, reason string) {
	const unavailable = "judge_unavailable"
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return string(checkUnknown), reasonJudgeTimeout
		}
		if errors.Is(err, errRunnerResponse) {
			return string(checkUnknown), reasonJudgeResponse
		}
		return string(checkUnknown), reasonJudgeUnreachable
	}
	if res.Error != nil {
		if res.Error.Code == "rate_limited" {
			return unavailable, reasonJudgeBusy
		}
		return unavailable, reasonJudgeError
	}
	if res.Model != j.Model {
		return unavailable, reasonJudgeModel
	}
	score, ok := reportScore(res)
	if !ok {
		return unavailable, reasonJudgeNoScore
	}
	if res.Usage.InputTokens <= 0 || res.Usage.OutputTokens <= 0 || res.Usage.InputTokens > j.TokenReserve || res.Usage.OutputTokens > 16 || res.Usage.Total() > j.TokenReserve {
		return unavailable, reasonJudgeUsage
	}
	if score < j.Threshold {
		return "check_failed", reasonBelowThreshold
	}
	return "passed", ""
}

type checkFailure struct {
	Step    string `json:"step"`
	Attempt int    `json:"attempt"`
	Check   string `json:"check"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

// checkFailures lists every attempt that did not pass, in step order. A slot
// that stopped without a receipt is included, so no failure is silent.
func checkFailures(run team.Run) []checkFailure {
	ids := make([]string, 0, len(run.Verification))
	for id, slot := range run.Verification {
		if slot.ReportStep != nil {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := run.Verification[ids[i]].ReportStep.Order, run.Verification[ids[j]].ReportStep.Order
		return a < b || a == b && ids[i] < ids[j]
	})
	var out []checkFailure
	for _, id := range ids {
		slot := run.Verification[id]
		recorded := false
		for _, receipt := range slot.ReportStep.Receipts {
			if receipt.Outcome == "passed" {
				continue
			}
			check := "format"
			if receipt.Index == 1 {
				check = "judge"
			}
			out = append(out, checkFailure{id, receipt.Attempt, check, receipt.Outcome, receipt.Reason})
			recorded = recorded || receipt.Attempt == slot.Attempt && receipt.Outcome == slot.State
		}
		switch slot.State {
		case "awaiting_worker", "working", "repairing", "verified", string(checkOpen):
			continue
		}
		if recorded {
			continue
		}
		check, reason := "worker", ""
		if slot.Index == 1 {
			check = "judge"
		}
		if slot.State == string(checkUnknown) {
			reason = reasonInterrupted
		}
		out = append(out, checkFailure{id, slot.Attempt, check, slot.State, reason})
	}
	return out
}

// reportStop explains a stopped step. A model that could not answer must not
// read like an answer that was wrong.
func reportStop(state string) (code, message string) {
	const failed, unavailable = "verification_failed", "verification_unavailable"
	switch state {
	case "check_failed":
		return failed, "A report did not pass its checks within the allowed attempts. Report checks shows each result."
	case "judge_unavailable":
		return unavailable, "The judge returned no usable score, so the report was neither accepted nor rejected. Check the judge model before starting another run."
	case string(checkUnknown):
		return unavailable, "A model call ended without a confirmed result. It was not repeated, because it may already have been charged."
	case "unexpected_tool":
		return failed, "The model called a tool that checked plans do not allow."
	case "budget_exceeded":
		return team.ErrBudgetExceeded, "The step ran out of tokens or time before it could submit a report."
	case "rate_limited":
		return unavailable, "The agent runner is busy. Start another run later."
	}
	return unavailable, "The agent's model returned no usable reply (" + strings.ReplaceAll(state, "_", " ") + "). Check the agent runner and model."
}
