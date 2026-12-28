package store

import (
	"errors"

	"github.com/kiongahq/platform/pkg/api"
)

// ErrStaleReport is returned, with the unchanged run, for a step report that is
// older than what the run already records, or repeats it. Reporters resend what
// they could not deliver, so reports can arrive late, twice or out of order.
var ErrStaleReport = errors.New("a newer report for this step is already recorded")

// Reports of one attempt come in this order: not started, started, ended.
func stepRank(status string) int {
	switch status {
	case "pending":
		return 0
	case "running":
		return 1
	}
	return 2
}

// reportedRank is how far the reporter itself said the step got. The end the
// gateway wrote when it closed the run is not a report.
func reportedRank(step api.PipelineStep) int {
	if !step.Unreported {
		return stepRank(step.Status)
	}
	if step.StartedAt != nil {
		return stepRank("running")
	}
	return stepRank("pending")
}

// staleReport decides whether req is older than what step records. The attempt
// decides first: a lower one is always older. Within one numbered attempt an end
// follows its start whatever the clocks say, in either order of arrival, because
// two gateway replicas may have reported them. Otherwise the reporter's own times
// decide, and when those are missing or equal, a report that moves the step
// backwards or repeats it is old. Once the gateway has closed a step, only a new
// attempt or a report that gets further says anything new.
func staleReport(step api.PipelineStep, req api.UpdateRunStepRequest) bool {
	numbered := req.Attempt > 0 && step.Attempt > 0
	if numbered && req.Attempt != step.Attempt {
		return req.Attempt < step.Attempt
	}
	from, to := reportedRank(step), stepRank(req.Status)
	if (numbered || step.Unreported) && to != from {
		return to < from
	}
	if step.Unreported {
		return true
	}
	timed := req.At != nil && step.ReportedAt != nil
	if timed && !req.At.Equal(*step.ReportedAt) {
		return req.At.Before(*step.ReportedAt)
	}
	if to != from {
		return to < from
	}
	return timed || repeatsReport(step, req)
}

// repeatsReport tells a resend from an update, for reports without a time: a
// repeated result is always a resend, a repeated start only when everything it
// says is already recorded.
func repeatsReport(step api.PipelineStep, req api.UpdateRunStepRequest) bool {
	if req.Status != step.Status {
		return false
	}
	if stepRank(req.Status) == stepRank("succeeded") {
		return true
	}
	return (req.Message == "" || truncate(req.Message, maxStepMessage) == step.Message) &&
		(req.Attempt <= 0 || req.Attempt == step.Attempt) &&
		(req.ExitCode == nil || (step.ExitCode != nil && *req.ExitCode == *step.ExitCode)) &&
		(req.WorkloadKind == "" || (req.WorkloadKind == step.WorkloadKind && req.WorkloadID == step.WorkloadID)) &&
		(req.ImageDigest == "" || req.ImageDigest == step.ImageDigest)
}

// markReported records when the accepted report says it happened. The time only
// moves forward within an attempt; a new attempt starts its own.
func markReported(step *api.PipelineStep, req api.UpdateRunStepRequest) {
	if req.Attempt > step.Attempt && step.Attempt > 0 {
		step.ReportedAt = nil
	}
	if req.At == nil || (step.ReportedAt != nil && req.At.Before(*step.ReportedAt)) {
		return
	}
	at := req.At.UTC()
	step.ReportedAt = &at
}
