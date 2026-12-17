package functrigger

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMainPostsAnEmptyBodyWithTheRouteHost(t *testing.T) {
	var method, host, trigger, path string
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, host, trigger, path = r.Method, r.Host, r.Header.Get(TriggerHeader), r.URL.Path
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	var stdout, stderr bytes.Buffer
	code := Main([]string{"--function", "nightly", "--url", server.URL, "--host", "nightly-route.fns.svc.cluster.local", "--schedule", "*/5 * * * *"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if method != http.MethodPost || path != "/" || len(body) != 0 {
		t.Fatalf("want an empty POST to /, got %s %s with %q", method, path, body)
	}
	if host != "nightly-route.fns.svc.cluster.local" {
		t.Fatalf("the interceptor routes on the Host header; got %q", host)
	}
	if trigger != "schedule" {
		t.Fatalf("%s = %q, want schedule", TriggerHeader, trigger)
	}
	if !strings.Contains(stdout.String(), "answered 200 with 2 bytes") {
		t.Fatalf("the Job log must record the outcome: %q", stdout.String())
	}
}

func TestMainFailsTheJobOnANon2xxAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"--function", "nightly", "--url", server.URL + "/"}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "returned 502") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func TestMainDoesNotFollowRedirects(t *testing.T) {
	followed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed = true
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"--function", "nightly", "--url", server.URL}, &stdout, &stderr); code != 1 || followed {
		t.Fatalf("exit %d, followed %v: a redirect is a failed call, not a new target", code, followed)
	}
}

func TestMainTimesOut(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)
	var stdout, stderr bytes.Buffer
	started := time.Now()
	if code := Main([]string{"--function", "nightly", "--url", server.URL, "--timeout", "100ms"}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatalf("the timeout was not applied")
	}
}

func TestMainRefusesBadArguments(t *testing.T) {
	for name, args := range map[string][]string{
		"no url":       {"--function", "nightly"},
		"no function":  {"--url", "http://x/"},
		"relative url": {"--function", "nightly", "--url", "/x"},
		"other scheme": {"--function", "nightly", "--url", "file:///etc/passwd"},
		"unknown flag": {"--nope"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Main(args, &stdout, &stderr); code == 0 {
				t.Fatalf("exit 0 for %v", args)
			}
		})
	}
}
