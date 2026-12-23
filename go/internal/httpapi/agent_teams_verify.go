package httpapi

import (
	"context"
	"path"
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
}

// The existing HTTP manager retries ambiguous starts. It deliberately
// does not implement this interface.
type singleAttemptBackend interface {
	verifyCommand(context.Context, string, sandboxExecRequest) (commandEvidence, error)
}
type commandEvidence struct {
	Exit    *int  `json:"exit_code"`
	Timeout *bool `json:"timed_out"`
}

type verificationResult string

const (
	checkPassed        verificationResult = "passed"
	checkFailed        verificationResult = "check_failed"
	checkNotDispatched verificationResult = "intent_not_dispatched"
	checkDenied        verificationResult = "denied"
	checkUnknown       verificationResult = "outcome_unknown"
	checkUnavailable   verificationResult = "unavailable"
)

func (v sandboxVerification) valid() bool {
	if !checkSandboxID.MatchString(v.ID) {
		return false
	}
	if v.Path != "" {
		return v.Argv == nil && len(v.Path) <= 256 && checkFilePath.MatchString(v.Path)
	}
	if len(v.Argv) == 0 || len(v.Argv) > 32 {
		return false
	}
	for _, arg := range v.Argv {
		if !utf8.ValidString(arg) || strings.TrimSpace(arg) == "" || utf8.RuneCountInString(arg) > 512 || strings.ContainsRune(arg, 0) {
			return false
		}
	}
	return true
}

// begin must fence the pinned check, lease, grants, workspace and budgets
// and durably record intent before dispatch. Require an immutable workspace
// for file checks and policy approval of the entire argv for commands.
// The caller must fence result persistence again. Never replay an uncertain
// command. No scheduler caller until the ledger and receipt are available.
func (v sandboxVerification) run(ctx context.Context, b verificationBackend, begin func(sandboxVerification) bool) verificationResult {
	if b == nil || begin == nil || ctx.Err() != nil || !v.valid() {
		return checkDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	if v.Path != "" {
		if !begin(v) {
			return checkDenied
		}
		if ctx.Err() != nil {
			return checkNotDispatched
		}
		parent := "."
		parts := strings.Split(v.Path, "/")
		for i, name := range parts {
			f, err := b.Files(ctx, v.ID, parent)
			if err != nil || ctx.Err() != nil || f.Content != nil || f.Entries == nil || f.Truncated {
				return checkUnavailable
			}
			index := slices.IndexFunc(f.Entries, func(e sandboxEntry) bool { return e.Name == name })
			if index < 0 {
				return checkFailed
			}
			entry := f.Entries[index]
			if i == len(parts)-1 {
				if entry.Type == "file" {
					return checkPassed
				}
				return checkFailed
			}
			if entry.Type != "directory" {
				return checkFailed
			}
			parent = path.Join(parent, name)
		}
		return checkUnavailable
	}
	backend, ok := b.(singleAttemptBackend)
	if !ok {
		return checkUnavailable
	}
	quoted := make([]string, len(v.Argv))
	for i, arg := range v.Argv {
		quoted[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	v.Argv = slices.Clone(v.Argv)
	deadline, _ := ctx.Deadline()
	if time.Until(deadline) < time.Second || !begin(v) {
		return checkDenied
	}
	seconds := min(30, int(time.Until(deadline)/time.Second))
	if ctx.Err() != nil || seconds < 1 {
		return checkNotDispatched
	}
	result, err := backend.verifyCommand(ctx, v.ID, sandboxExecRequest{Command: strings.Join(quoted, " "), TimeoutSeconds: seconds})
	if err != nil || ctx.Err() != nil || result.Exit == nil || *result.Exit < 0 || *result.Exit >= 125 || result.Timeout == nil || *result.Timeout {
		return checkUnknown
	}
	if *result.Exit != 0 {
		return checkFailed
	}
	return checkPassed
}
