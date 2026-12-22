package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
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
