package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type verificationFixture struct {
	*fakeSandbox
	command, reply string
	seconds        int
}

func (f *verificationFixture) verifyCommand(_ context.Context, _ string, r sandboxExecRequest) (commandEvidence, error) {
	f.seconds = r.TimeoutSeconds
	f.command = r.Command
	var out commandEvidence
	err := json.Unmarshal([]byte(f.reply), &out)
	return out, err
}
func (f *verificationFixture) Files(ctx context.Context, id, parent string) (sandboxFiles, error) {
	switch parent {
	case ".":
		return sandboxFiles{Entries: []sandboxEntry{{Name: "out", Type: "directory"}, {Name: "link", Type: "symlink"}, {Name: "lost", Type: "directory"}}}, nil
	case "out":
		return sandboxFiles{Entries: []sandboxEntry{{Name: "a.txt", Type: "file"}}}, nil
	default:
		return sandboxFiles{}, context.Canceled
	}
}

func TestTeamSandboxVerification(t *testing.T) {
	id := "sbx-" + strings.Repeat("a", 24)
	f := &verificationFixture{fakeSandbox: &fakeSandbox{files: map[string]string{"out/a.txt": ""}}}
	ctx := context.Background()
	allow := func(v sandboxVerification) bool { return v.ID == id }
	for _, v := range []sandboxVerification{{ID: id, Path: "../escape"}, {ID: id, Path: "/absolute"}, {ID: id, Path: "out/a.txt", Argv: []string{"ok"}}, {ID: id, Argv: []string{"bad\x00"}}, {ID: id}, {ID: "..", Path: "out/a.txt"}} {
		if v.run(ctx, f, allow) != checkDenied {
			t.Fatal(v)
		}
	}
	v := sandboxVerification{ID: id, Path: "out/a.txt"}
	if v.run(ctx, f, allow) != checkPassed {
		t.Fatal("empty file")
	}
	v.Path = "missing"
	if v.run(ctx, f, allow) != checkFailed {
		t.Fatal("missing file")
	}
	for name, want := range map[string]verificationResult{"link/a.txt": checkFailed, "out": checkFailed, "lost/file": checkUnavailable} {
		v.Path = name
		if got := v.run(ctx, f, allow); got != want {
			t.Fatal(name, got)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if v.run(cancelled, f, allow) != checkDenied {
		t.Fatal("cancelled")
	}
	v = sandboxVerification{ID: id, Argv: []string{"test", "a'b", "$(x)"}}
	if v.run(ctx, defaultTeamSandbox, allow) != checkUnavailable {
		t.Fatal("retrying backend accepted")
	}
	if v.run(ctx, f, nil) != checkDenied || v.run(ctx, f, func(sandboxVerification) bool { return false }) != checkDenied || f.command != "" {
		t.Fatal("unfenced dispatch")
	}
	for raw, want := range map[string]verificationResult{
		`{"exit_code":-1,"timed_out":false}`: checkUnknown, `{}`: checkUnknown, `{"exit_code":0}`: checkUnknown, `{"timed_out":false}`: checkUnknown,
		`{"exit_code":0,"timed_out":true}`:  checkUnknown,
		`{"exit_code":1,"timed_out":false}`: checkFailed,
		`{"exit_code":0,"timed_out":false}`: checkPassed,
	} {
		f.reply = raw
		if got := v.run(ctx, f, allow); got != want || f.command != `'test' 'a'\''b' '$(x)'` {
			t.Fatal(got, f.command)
		}
	}
}

type partialVerification struct{ files sandboxFiles }

func (p partialVerification) Files(context.Context, string, string) (sandboxFiles, error) {
	return p.files, nil
}
func TestTeamSandboxVerificationPartial(t *testing.T) {
	v := sandboxVerification{ID: "sbx-" + strings.Repeat("a", 24), Path: "artifact"}
	for _, f := range []sandboxFiles{{}, {Entries: []sandboxEntry{{Name: "artifact", Type: "file"}}, Truncated: true}} {
		if got := v.run(context.Background(), partialVerification{f}, func(sandboxVerification) bool { return true }); got != checkUnavailable {
			t.Fatal(got)
		}
	}
}

func TestTeamSandboxVerificationDeadline(t *testing.T) {
	v := sandboxVerification{ID: "sbx-" + strings.Repeat("a", 24), Argv: []string{"true"}}
	f := &verificationFixture{reply: `{"exit_code":0,"timed_out":false}`}
	var calls int
	begin := func(sandboxVerification) bool { calls++; return true }
	cancelled, interrupt := context.WithCancel(context.Background())
	if v.run(cancelled, f, func(sandboxVerification) bool { interrupt(); return true }) != checkNotDispatched || f.seconds != 0 {
		t.Fatal("lost recorded intent")
	}
	fileCtx, cancelFile := context.WithCancel(context.Background())
	file := sandboxVerification{ID: v.ID, Path: "out/a.txt"}
	if file.run(fileCtx, f, func(sandboxVerification) bool { cancelFile(); return true }) != checkNotDispatched {
		t.Fatal("lost file intent")
	}
	short, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if v.run(short, f, begin) != checkDenied || calls != 0 || f.seconds != 0 {
		t.Fatal("late dispatch")
	}
	bounded, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if v.run(bounded, f, begin) != checkPassed || calls != 1 || f.seconds < 1 || f.seconds > 9 {
		t.Fatal("wrong timeout", f.seconds)
	}
}

func TestTeamSandboxVerificationIntentBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		f := &verificationFixture{reply: `{"exit_code":0,"timed_out":false}`}
		v := sandboxVerification{ID: "sbx-" + strings.Repeat("a", 24), Argv: []string{"true"}}
		got := v.run(ctx, f, func(sandboxVerification) bool { time.Sleep(1500 * time.Millisecond); return true })
		if got != checkNotDispatched || f.command != "" || ctx.Err() != nil {
			t.Fatal("late command", got)
		}
	})
}
