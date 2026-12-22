package sandbox

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

func TestVerificationOneAttempt(t *testing.T) {
	for _, mode := range []string{"engine", "marker", "success"} {
		server, service, driver, _ := testAPI(t, nil)
		id := createTest(t, service)
		var attempts atomic.Int32
		driver.onExec = func(_ execCall, req ExecRequest) (int, error) {
			attempts.Add(1)
			if !req.SingleAttempt {
				t.Error("retry allowed")
			}
			switch mode {
			case "engine":
				return 0, errors.New("unconfirmed")
			case "marker":
				_, _ = io.WriteString(req.Stdout, "OCI runtime exec failed")
				return 128, nil
			}
			return 0, nil
		}
		req, err := http.NewRequestWithContext(context.Background(), "POST", server.URL+"/sandboxes/"+id+"/exec-once", strings.NewReader(`{"command":"test"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if attempts.Load() != 1 || len(driver.restarted) != 0 || (res.StatusCode == 200) != (mode == "success") {
			t.Fatal(mode, attempts.Load(), res.StatusCode)
		}
	}
}

func TestVerificationNoTransportFallback(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" {
			t.Error("unexpected method")
		}
		w.Header().Set("Location", "/other")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	r := RemoteExecer{Config: &rest.Config{Host: server.URL}}
	executor, err := r.executorFor(target, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = executor.StreamWithContext(context.Background(), remotecommand.StreamOptions{Stdout: io.Discard}); err == nil || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
}
