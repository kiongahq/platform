package sandbox

import (
	"context"
	"errors"
	"github.com/kiongahq/platform/internal/sandbox/client"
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
		var attempts, sweeps atomic.Int32
		driver.onExec = func(_ execCall, req ExecRequest) (int, error) {
			if containsArg(req.Argv, sweepScript) {
				sweeps.Add(1)
				_, _ = io.WriteString(req.Stdout, "3\n")
				return 0, nil
			}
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
		if (sweeps.Load() == 1) != (mode != "success") || attempts.Load() != 1 || len(driver.restarted) != 0 || (res.StatusCode == 200) != (mode == "success") {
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

func TestVerificationInterrupted(t *testing.T) {
	for _, mode := range []string{"timeout", "cancel", "flood"} {
		t.Run(mode, func(t *testing.T) {
			service, driver, _ := newTestService(t, nil)
			id := createTest(t, service)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sweeps := 0
			if mode == "timeout" {
				service.driver = &blockingDriver{fakeDriver: driver, onSweep: func(w io.Writer) (int, error) { sweeps++; _, _ = io.WriteString(w, "3\n"); return 0, nil }}
			} else {
				driver.onExec = func(call execCall, r ExecRequest) (int, error) {
					if containsArg(call.Argv, sweepScript) {
						sweeps++
						_, _ = io.WriteString(r.Stdout, "3\n")
						return 0, nil
					}
					if mode == "cancel" {
						cancel()
					} else {
						c := r.Stdout.(*capture)
						c.flood = 1
						_, _ = io.WriteString(c, "xx")
					}
					return 0, nil
				}
			}
			result, err := service.exec(ctx, id, client.ExecRequest{Command: "fixture", TimeoutSeconds: 1}, true)
			if sweeps != 1 || len(driver.restarted) != 0 {
				t.Fatal(sweeps, driver.restarted)
			}
			if mode == "cancel" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				return
			}
			if err != nil || result.ExitCode != -1 || result.TimedOut != (mode == "timeout") {
				t.Fatal(err, result)
			}
		})
	}
}

func TestVerificationFailedSweep(t *testing.T) {
	for _, mode := range []string{"error", "exit", "malformed", "survivors"} {
		t.Run(mode, func(t *testing.T) {
			service, driver, logs := newTestService(t, nil)
			id := createTest(t, service)
			attempts, sweeps := 0, 0
			driver.onExec = func(call execCall, r ExecRequest) (int, error) {
				if !r.SingleAttempt {
					t.Error("fallback allowed")
				}
				if !containsArg(call.Argv, sweepScript) {
					attempts++
					return 0, errors.New("lost command status")
				}
				sweeps++
				switch mode {
				case "error":
					return 0, errors.New("lost sweep status")
				case "exit":
					return 1, nil
				case "malformed":
					_, _ = io.WriteString(r.Stdout, "unknown")
				case "survivors":
					_, _ = io.WriteString(r.Stdout, "100000")
				}
				return 0, nil
			}
			_, err := service.exec(context.Background(), id, client.ExecRequest{Command: "fixture"}, true)
			if err == nil || attempts != 1 || sweeps != 1 || len(driver.restarted) != 0 || !strings.Contains(logs.String(), "verification cleanup unconfirmed") || strings.Count(logs.String(), service.containerName(id)) < 2 {
				t.Fatal(err, attempts, sweeps, len(driver.restarted))
			}
		})
	}
}
