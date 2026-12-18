package integrations

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A pipeline step's timeout can exceed the client's default. The step's
// deadline must govern, and a call without one keeps the default limit.
func TestOpenFaaSInvokeHonorsTheCallersDeadline(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(300 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	defer close(release)
	faas := NewOpenFaaS(server.URL, "", "")
	faas.client.HTTP.Timeout = 100 * time.Millisecond

	withDeadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := faas.Invoke(withDeadline, "slow", []byte(`{}`)); err != nil {
		t.Fatalf("a call within its own deadline was cut by the client default: %v", err)
	}
	if _, err := faas.Invoke(context.Background(), "slow", []byte(`{}`)); err == nil {
		t.Fatal("a call without a deadline must keep the client's default limit")
	}
	short, cancelShort := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelShort()
	if _, err := faas.Invoke(short, "slow", []byte(`{}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a passed deadline must end the call as a deadline error: %v", err)
	}
	if faas.client.HTTP.Timeout != 100*time.Millisecond {
		t.Fatal("the shared client's timeout must not change")
	}
}
