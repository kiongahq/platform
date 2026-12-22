package sandbox

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	protocol "k8s.io/apimachinery/pkg/util/remotecommand"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
)

func TestVerificationRequiresStatus(t *testing.T) {
	for _, tc := range []struct {
		name, version, body string
		code                int
	}{
		{"success", protocol.StreamProtocolV4Name, `{"status":"Success"}`, 0},
		{"failure", protocol.StreamProtocolV4Name, `{"status":"Failure","reason":"NonZeroExitCode","details":{"causes":[{"reason":"ExitCode","message":"1"}]}}`, 1},
		{"false-zero", protocol.StreamProtocolV4Name, `{"status":"Failure","reason":"NonZeroExitCode","details":{"causes":[{"reason":"ExitCode","message":"0"}]}}`, -1},
		{"duplicate", protocol.StreamProtocolV4Name, `{"status":"Failure","status":"Success"}`, -1},
		{"alias", protocol.StreamProtocolV4Name, `{"Status":"Failure","status":"Success"}`, -1},
		{"drop", protocol.StreamProtocolV4Name, "", -1},
		{"empty", protocol.StreamProtocolV4Name, "", -1},
		{"partial", protocol.StreamProtocolV4Name, `{"status":"Suc`, -1},
		{"legacy", protocol.StreamProtocolV3Name, "", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := httpstream.Handshake(r, w, []string{tc.version}); err != nil {
					return
				}
				type incoming struct {
					s     httpstream.Stream
					ready <-chan struct{}
				}
				streams := make(chan incoming, 3)
				conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(s httpstream.Stream, ready <-chan struct{}) error {
					streams <- incoming{s, ready}
					return nil
				})
				if conn == nil {
					return
				}
				defer conn.Close()
				if tc.name == "legacy" {
					return
				}
				for i := 0; i < 3; i++ {
					var item incoming
					select {
					case item = <-streams:
					case <-ctx.Done():
						return
					}
					select {
					case <-item.ready:
					case <-ctx.Done():
						return
					}
					if tc.name == "drop" {
						continue
					}
					if i == 0 {
						_, _ = io.WriteString(item.s, tc.body)
					}
					_ = item.s.Close()
				}
				if tc.name != "drop" {
					select {
					case <-conn.CloseChan():
					case <-ctx.Done():
					}
				}
			}))
			defer srv.Close()
			target, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			r := RemoteExecer{Config: &rest.Config{Host: srv.URL}}
			executor, err := r.executorFor(target, true)
			if err != nil {
				t.Fatal(err)
			}
			err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: io.Discard, Stderr: io.Discard})
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			var exit utilexec.CodeExitError
			got := -1
			if err == nil {
				got = 0
			} else if errors.As(err, &exit) {
				got = exit.Code
			}
			if got != tc.code {
				t.Fatalf("got %d want %d: %v", got, tc.code, err)
			}
		})
	}
}
