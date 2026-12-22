package httpapi

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var checkSandboxID = regexp.MustCompile(`^sbx-[a-f0-9]{24}$`)
var checkFilePath = regexp.MustCompile(`^([a-zA-Z0-9_-]|\.[a-zA-Z0-9_-])[a-zA-Z0-9_.-]*(/([a-zA-Z0-9_-]|\.[a-zA-Z0-9_-])[a-zA-Z0-9_.-]*)*$`)

type sandboxVerification struct {
	ID, Path string
	Argv     []string
}
type verificationBackend interface {
	Files(context.Context, string, string) (sandboxFiles, error)
	verifyCommand(context.Context, string, sandboxExecRequest) (commandEvidence, error)
}
type commandEvidence struct {
	Exit    *int  `json:"exit_code"`
	Timeout *bool `json:"timed_out"`
}

// Require explicit evidence even on a successful HTTP response. No command
// output is copied into a report, event or error.
func (c *httpTeamSandbox) verifyCommand(ctx context.Context, id string, req sandboxExecRequest) (commandEvidence, error) {
	var evidence commandEvidence
	err := c.doJSON(ctx, http.MethodPost, sandboxPath(id)+"/exec", req, "", &evidence)
	return evidence, err
}

type verificationResult string

const (
	checkPassed      verificationResult = "passed"
	checkFailed      verificationResult = "check_failed"
	checkDenied      verificationResult = "denied"
	checkUnknown     verificationResult = "outcome_unknown"
	checkUnavailable verificationResult = "unavailable"
)

// begin must fence the pinned check, lease, grants, workspace and budgets
// and durably record intent before dispatch. Require an immutable workspace
// for file checks and policy approval of the entire argv for commands.
// The caller must fence result persistence again. Never replay an uncertain
// command. No scheduler caller until the ledger and receipt are available.
func (v sandboxVerification) run(ctx context.Context, b verificationBackend, begin func(sandboxVerification) bool) verificationResult {
	if b == nil || begin == nil || ctx.Err() != nil || !checkSandboxID.MatchString(v.ID) {
		return checkDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	if v.Path != "" {
		if v.Argv != nil || len(v.Path) > 256 || !checkFilePath.MatchString(v.Path) || !begin(v) || ctx.Err() != nil {
			return checkDenied
		}
		f, err := b.Files(ctx, v.ID, v.Path)
		if err != nil || ctx.Err() != nil {
			return checkUnavailable
		}
		if f.Content == nil || f.Entries != nil {
			return checkFailed
		}
		return checkPassed
	}
	if len(v.Argv) == 0 || len(v.Argv) > 32 {
		return checkDenied
	}
	quoted := make([]string, len(v.Argv))
	for i, arg := range v.Argv {
		if !utf8.ValidString(arg) || strings.TrimSpace(arg) == "" || utf8.RuneCountInString(arg) > 512 || strings.ContainsRune(arg, 0) {
			return checkDenied
		}
		quoted[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	v.Argv = slices.Clone(v.Argv)
	if !begin(v) || ctx.Err() != nil {
		return checkDenied
	}
	result, err := b.verifyCommand(ctx, v.ID, sandboxExecRequest{Command: strings.Join(quoted, " "), TimeoutSeconds: 30})
	if err != nil || ctx.Err() != nil || result.Exit == nil || result.Timeout == nil || *result.Timeout {
		return checkUnknown
	}
	if *result.Exit != 0 {
		return checkFailed
	}
	return checkPassed
}
