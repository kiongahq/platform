package sandbox

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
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
	statusBody := func(status string, code int32) string {
		raw, err := json.Marshal(metav1.Status{Status: status, Message: "fixture", Code: code})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, tc := range []struct {
		name, version, body string
		code                int
	}{
		{"success", protocol.StreamProtocolV4Name, `{"status":"Success"}`, 0},
		{"failure", protocol.StreamProtocolV4Name, `{"status":"Failure","reason":"NonZeroExitCode","details":{"causes":[{"reason":"ExitCode","message":"1"}]}}`, 1},
		{"false-zero", protocol.StreamProtocolV4Name, `{"status":"Failure","reason":"NonZeroExitCode","details":{"causes":[{"reason":"ExitCode","message":"0"}]}}`, -1},
		{"duplicate", protocol.StreamProtocolV4Name, `{"status":"Failure","status":"Success"}`, -1},
		{"alias", protocol.StreamProtocolV4Name, `{"Status":"Failure","status":"Success"}`, -1},
		{"v5", protocol.StreamProtocolV5Name, statusBody(metav1.StatusSuccess, 200), 0},
		{"internal", protocol.StreamProtocolV5Name, statusBody(metav1.StatusFailure, 500), -1},
		{"drop", protocol.StreamProtocolV4Name, "", -1},
		{"empty", protocol.StreamProtocolV4Name, "", -1},
		{"partial", protocol.StreamProtocolV4Name, `{"status":"Suc`, -1},
		{"legacy", protocol.StreamProtocolV3Name, "", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := httpstream.Handshake(r, w, []string{tc.version}); err != nil {
					return
				}
				type incoming struct {
					s     httpstream.Stream
					ready <-chan struct{}
				}
				streams := make(chan incoming, 3)
				if tc.name == "v5" {
					w.Header().Add("Connection", "keep-alive, Upgrade")
				}
				conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(s httpstream.Stream, ready <-chan struct{}) error {
					streams <- incoming{s, ready}
					return nil
				})
				if conn == nil {
					return
				}
				defer conn.Close()
				if tc.name == "legacy" {
					select {
					case <-conn.CloseChan():
					case <-time.After(2 * time.Second):
						t.Error("legacy connection leaked")
					}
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
			config := &rest.Config{}
			if tc.name == "v5" {
				srv.StartTLS()
				config.CAData = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
			} else {
				srv.Start()
			}
			defer srv.Close()
			target, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			config.Host = srv.URL
			r := RemoteExecer{Config: config}
			executor, err := r.executorFor(target, true)
			if err != nil {
				t.Fatal(err)
			}
			err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: io.Discard, Stderr: io.Discard})
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			switch tc.name {
			case "empty", "partial", "drop":
				if verificationCause(err) != "missing_status" {
					t.Fatal("missing status not classified", err)
				}
			case "legacy":
				if verificationCause(err) != "unsupported_protocol" {
					t.Fatal("legacy not classified", err)
				}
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

func TestVerificationUpgradeDenial(t *testing.T) {
	closed := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "sensitive reply", http.StatusForbidden)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	srv.Start()
	defer srv.Close()
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	r := RemoteExecer{Config: &rest.Config{Host: srv.URL}}
	ex, err := r.executorFor(target, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err = ex.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: io.Discard})
	if verificationCause(err) != "upgrade_http_403" {
		t.Fatal("missing status class", err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("denial leaked socket")
	}
}

type observeReply struct {
	http.RoundTripper
	code *atomic.Int32
}

func (o observeReply) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := o.RoundTripper.RoundTrip(req)
	if res != nil {
		o.code.Store(int32(res.StatusCode))
	}
	return res, err
}
func TestVerificationUpgradeBoundaries(t *testing.T) {
	for _, mode := range []string{"proxy", "malformed", "cancel", "tls"} {
		t.Run(mode, func(t *testing.T) {
			count := atomic.Int32{}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("missing bearer")
				}
				switch mode {
				case "cancel":
					cancel()
					<-r.Context().Done()
				case "malformed":
					w.Header().Set("Upgrade", "invalid")
					w.WriteHeader(101)
				default:
					w.WriteHeader(401)
				}
			}))
			var observed atomic.Int32
			cfg := &rest.Config{BearerToken: "fixture", WrapTransport: func(rt http.RoundTripper) http.RoundTripper { return observeReply{rt, &observed} }}
			if mode == "tls" {
				srv.StartTLS()
				cfg.CAData = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
			} else {
				srv.Start()
			}
			defer srv.Close()
			target, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Host = srv.URL
			if mode == "proxy" {
				cfg.Proxy = http.ProxyURL(target)
			}
			executor, err := newVerificationExecutor(cfg, target)
			if err != nil {
				t.Fatal(err)
			}
			err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: io.Discard})
			if err == nil {
				t.Fatal("unexpected success")
			}
			if mode == "tls" && (observed.Load() != 401 || verificationCause(err) != "upgrade_http_401") {
				t.Fatal(err)
			}
			if mode == "malformed" && verificationCause(err) != "unsupported_protocol" {
				t.Fatal(err)
			}
			if mode == "cancel" && ctx.Err() != context.Canceled {
				t.Fatal("not cancelled")
			}
			if executor.StreamWithContext(ctx, remotecommand.StreamOptions{}) == nil {
				t.Fatal("reused executor")
			}
			want := int32(1)
			if mode == "proxy" {
				want = 0
			}
			if count.Load() != want {
				t.Fatal(count.Load())
			}
		})
	}
}
