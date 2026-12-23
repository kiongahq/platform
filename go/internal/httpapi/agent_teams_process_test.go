//go:build !windows

package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
)

// Signal only this disposable child after the scripted runner is in flight.
func TestTeamProcessDrain(t *testing.T) {
	if path := os.Getenv("KIONGA_TEST_TEAM_CHILD"); path != "" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()
		h := newTeamHarness(t, store.New(path))
		h.runner.set(func(requestCtx context.Context, _ turnRequest) (turnResponse, error) {
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				t.Error(err)
			}
			<-ctx.Done()
			select {
			case <-requestCtx.Done():
				t.Error("model cancelled before receipt grace")
				return turnResponse{}, requestCtx.Err()
			case <-time.After(40 * time.Millisecond):
			}
			return turnResponse{Content: "discarded", Usage: agentteam.Usage{InputTokens: 7}}, nil
		})
		h.start(h.team([]string{h.definition("one", nil)}, nil), false)
		done := h.engine.start(ctx)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("engine drain timed out")
		}
		return
	}
	path := filepath.Join(t.TempDir(), "state")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTeamProcessDrain$")
	cmd.Env = []string{"KIONGA_TEST_TEAM_CHILD=" + path, "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v %s", err, out)
	}
	db := store.New(path)
	runs := store.ListDocs[agentteam.Run](db, teamRunKind)
	if len(runs) != 1 || runs[0].Status != agentteam.RunRunning {
		t.Fatal("expected resumable run")
	}
	run := runs[0]
	h := newTeamHarness(t, db)
	w := h.worker(run.CoordinatorID)
	if w.LeaseToken != "" || w.LeaseOwner != "" || w.Turns != 1 || w.Usage.Total() != 7 {
		t.Fatal("unreleased worker or missing cost", w.Turns, w.Usage)
	}
	next, lease, _, _ := h.newEngine("replacement").acquireLease(run, w.ID, false)
	if lease == nil || next.Turns != 1 || next.Usage.Total() != 7 {
		t.Fatal("takeover")
	}
}

func TestTeamStreamDrain(t *testing.T) {
	h := newTeamHarness(t, store.New())
	run := h.start(h.team([]string{h.definition("one", nil)}, nil), false)
	drain := make(chan struct{})
	handler := NewWithTeamDrain(h.repository, nil, drain)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), h.starter)))
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	response, err := client.Get(server.URL + "/api/v1/team-runs/" + run + "/events/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode)
	}
	close(drain)
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
}

func TestTeamShutdownReceiptDeadline(t *testing.T) {
	for _, mode := range []string{"expiry", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			h := newTeamHarness(t, store.New())
			runnerStarted := make(chan struct{})
			h.runner.set(func(call context.Context, _ turnRequest) (turnResponse, error) {
				close(runnerStarted)
				select {
				case <-call.Done():
					return turnResponse{}, call.Err()
				case <-time.After(8 * time.Second):
					t.Error("unbounded receipt wait")
					return turnResponse{}, context.DeadlineExceeded
				}
			})
			run := h.start(h.team([]string{h.definition("one", nil)}, nil), false)
			ctx, shutdown := context.WithCancel(context.Background())
			defer shutdown()
			done := h.engine.start(ctx)
			select {
			case <-runnerStarted:
			case <-time.After(4 * time.Second):
				t.Fatal("missing turn")
			}
			start := time.Now()
			shutdown()
			if mode == "cancel" {
				h.api("POST", "/api/v1/team-runs/"+run+"/cancel", "", 202)
			}
			select {
			case <-done:
			case <-time.After(7 * time.Second):
				t.Fatal("failed to drain")
			}
			elapsed := time.Since(start)
			if mode == "cancel" && elapsed >= 3*time.Second || mode == "expiry" && elapsed < 4*time.Second {
				t.Fatal("unexpected drain time", elapsed)
			}
		})
	}
}
