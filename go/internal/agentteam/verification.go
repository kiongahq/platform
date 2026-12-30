package agentteam

// VerificationPin identifies the current check within one run. The
// candidate and check are digests, never raw evidence or command text.
type VerificationPin struct {
	Revision  int    `json:"revision"`
	Attempt   int    `json:"attempt"`
	Index     int    `json:"index"`
	Worker    string `json:"worker"`
	Candidate string `json:"candidate"`
	Check     string `json:"check"`
}

// VerificationSlot is installed by the trusted plan writer when the step
// enters verification. A takeover changes the lease, not the pin.
type VerificationSlot struct {
	ReportStep *ReportStepRecord `json:"report_step,omitempty"`
	Definition string            `json:"definition,omitempty"`
	Passed     []PassedCheck     `json:"passed,omitempty"`
	VerificationPin
	State       string `json:"state"`
	Intent      string `json:"intent,omitempty"`
	LeaseDigest string `json:"lease_digest,omitempty"`
}

// PassedCheck is the immutable prefix before the slot's current index.
// Only a fenced successful receipt may extend this prefix.
type PassedCheck struct {
	Check       string `json:"check"`
	Intent      string `json:"intent"`
	LeaseDigest string `json:"lease_digest"`
}

// ReportStepRecord is private to the gated report driver. Order is part of
// the immutable definition. Receipts contain no raw rejected evidence.
type ReportStepRecord struct {
	StartTurn int              `json:"start_turn"`
	Order     int              `json:"order"`
	Step      ReportDefinition `json:"step"`
	Receipts  []ReportReceipt  `json:"receipts,omitempty"`
}

type ReportDefinition struct {
	ID, Agent, Worker, Task, Schema string
	DependsOn                       []string
	Judge                           *ReportJudge
}

type ReportJudge struct {
	Model, Rubric string
	Threshold     float64
	TokenReserve  int
}

type ReportReceipt struct {
	Score      *float64 `json:"score,omitempty"`
	JudgeUsage Usage    `json:"judge_usage,omitempty"`
	// Reason is a fixed category for the person who started the run.
	Reason string `json:"reason,omitempty"`

	Attempt, Index             int
	Candidate, Outcome, Intent string
}

// SafeReportHistory excludes attempts with side effects or unresolved calls.
func SafeReportHistory(w Worker) bool { return !externalHistory(w) }
