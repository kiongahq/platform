//go:build !windows

package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

func TestGatewaySignalDrain(t *testing.T) {
	if os.Getenv("KIONGA_TEST_DRAIN") == "1" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		ready := make(chan struct{})
		srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(ready)
			<-ctx.Done()
			select {
			case <-r.Context().Done():
				t.Error("ordinary write was interrupted")
				return
			case <-time.After(40 * time.Millisecond):
			}
			w.WriteHeader(http.StatusCreated)
		})}
		done := make(chan struct{})
		go func() {
			<-ready
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				t.Error(err)
			}
			<-ctx.Done()
			time.Sleep(80 * time.Millisecond)
			close(done)
		}()
		status := make(chan int, 1)
		go func() {
			clientCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(clientCtx, http.MethodPost, "http://"+listener.Addr().String(), nil)
			if err != nil {
				status <- 0
				return
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				status <- 0
				return
			}
			_ = res.Body.Close()
			status <- res.StatusCode
		}()
		if err := serveAndDrain(ctx, srv, func() error { return srv.Serve(listener) }, done); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		default:
			t.Fatal("returned while worker was draining")
		}
		if got := <-status; got != http.StatusCreated {
			t.Fatal("write response", got)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGatewaySignalDrain$")
	cmd.Env = []string{"KIONGA_TEST_DRAIN=1", "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("drain: %v %s", err, out)
	}
}
