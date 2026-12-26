package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"

	"github.com/kiongahq/platform/internal/sandbox"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTeamSingleAttemptHTTP(t *testing.T) {
	v := sandboxVerification{ID: "sbx-" + strings.Repeat("a", 24), Argv: []string{"test", "a'b"}}
	const body = `{"exit_code":%d,"timed_out":false,"duration_ms":1,"truncated":false,"stdout":"","stderr":""}`
	for _, tc := range []struct {
		status int
		reply  string
		want   verificationResult
	}{
		{200, fmt.Sprintf(body, 0), checkPassed},
		{202, fmt.Sprintf(body, 0), checkUnknown},
		{200, strings.Replace(fmt.Sprintf(body, 0), "false", "true", 1), checkUnknown},
		{200, strings.Replace(fmt.Sprintf(body, 0), `"truncated":false`, `"truncated":true`, 1), checkPassed}, {200, fmt.Sprintf(body, 124), checkFailed},
		{200, fmt.Sprintf(body, 125), checkUnknown}, {200, fmt.Sprintf(body, 137), checkUnknown},
		{200, `{"exit_code":0,"timed_out":false}`, checkUnknown},
		{200, strings.Replace(fmt.Sprintf(body, 0), "{", `{"exit_code":2,`, 1), checkUnknown},
		{307, "", checkUnknown}, {404, "", checkUnknown}, {502, "", checkUnknown}, {204, "", checkUnknown},
	} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			var req sandboxExecRequest
			if r.Method != "POST" || r.URL.Path != "/sandboxes/"+v.ID+"/exec-once" || r.Header.Get("Authorization") != "Bearer fixture" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Command != `'test' 'a'\''b'` {
				t.Error("wrong dispatch")
			}
			if tc.status == 307 {
				w.Header().Set("Location", "/exec")
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.reply))
		}))
		t.Setenv("KIONGA_SANDBOX_URL", srv.URL)
		t.Setenv("KIONGA_SANDBOX_TOKEN", "fixture")
		b := verificationSandbox{&httpTeamSandbox{client: srv.Client()}}
		got := v.run(context.Background(), b, func(sandboxVerification) bool { return true })
		srv.Close()
		if got != tc.want || calls.Load() != 1 {
			t.Fatal(tc.status, got, calls.Load())
		}
	}
}

// Only the engine is synthetic. Use the actual gateway client, bearer
// middleware, request validators, manager, attestation and receipt parser.
type checkEngine struct {
	sandbox.Driver
	id       string
	attempts atomic.Int32
}

func (*checkEngine) Name() string { return "kubernetes" }
func (d *checkEngine) Inspect(_ context.Context, name string) (sandbox.Instance, error) {
	return sandbox.Instance{Identity: "instance", Running: true, Name: name, Labels: map[string]string{
		sandbox.LabelManaged: "true", sandbox.LabelPrefix: "fixture", sandbox.LabelRole: sandbox.RoleSandbox, sandbox.LabelID: d.id,
	}}, nil
}
func (d *checkEngine) Exec(_ context.Context, _ string, r sandbox.ExecRequest) (int, error) {
	if r.Argv[0] == "/bin/uname" {
		_, _ = io.WriteString(r.Stdout, "fixture-kernel")
		return 0, nil
	}
	if r.SingleAttempt && r.Argv[0] == "/bin/sh" {
		_, _ = io.WriteString(r.Stdout, "3\n")
		return 0, nil
	}
	d.attempts.Add(1)
	if !r.SingleAttempt {
		return 0, errors.New("unsafe retry")
	}
	switch r.Argv[len(r.Argv)-1] {
	case "'true'":
		return 0, nil
	case "'false'":
		return 1, nil
	default:
		return 0, errors.New("synthetic transport failure")
	}
}
func TestTeamSingleAttemptManager(t *testing.T) {
	driver := &checkEngine{id: "sbx-" + strings.Repeat("b", 24)}
	logger := log.New(io.Discard, "", 0)
	manager := sandbox.NewService(sandbox.Config{NamePrefix: "fixture-", ExpectKernel: "fixture-kernel"}, driver, logger)
	server := httptest.NewServer(sandbox.NewHandler(manager, "fixture", logger))
	defer server.Close()
	t.Setenv("KIONGA_SANDBOX_URL", server.URL)
	backend := verificationSandbox{&httpTeamSandbox{client: server.Client()}}
	for _, tc := range []struct {
		command, token string
		allow          bool
		want           verificationResult
		calls          int32
	}{
		{"true", "fixture", false, checkDenied, 0},
		{"true", "invalid", true, checkUnknown, 0},
		{"true", "fixture", true, checkPassed, 1},
		{"false", "fixture", true, checkFailed, 1},
		{"disconnect", "fixture", true, checkUnknown, 1},
	} {
		t.Setenv("KIONGA_SANDBOX_TOKEN", tc.token)
		before := driver.attempts.Load()
		v := sandboxVerification{ID: driver.id, Argv: []string{tc.command}}
		got := v.run(context.Background(), backend, func(sandboxVerification) bool { return tc.allow })
		if got != tc.want || driver.attempts.Load()-before != tc.calls {
			t.Fatalf("%s: %v, attempts %d", tc.command, got, driver.attempts.Load()-before)
		}
	}
}
