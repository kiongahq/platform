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
			<-r.Context().Done()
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
		go func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+listener.Addr().String(), nil)
			if err != nil {
				return
			}
			if res, err := http.DefaultClient.Do(req); err == nil {
				_ = res.Body.Close()
			}
		}()
		if err := serveAndDrain(ctx, srv, func() error { return srv.Serve(listener) }, done); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		default:
			t.Fatal("returned while worker was draining")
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
