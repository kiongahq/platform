package auth

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/store"
)

// The defect: each replica counted failed sign-ins in its own memory, so
// with N replicas an attacker got N times loginFreeFailures guesses before
// any delay. The failures are now counted in the store the replicas share,
// so spreading the guesses over replicas buys nothing.
func TestFailedSignInsAreCountedAcrossReplicas(t *testing.T) {
	shared := store.New()
	replicas := make([]http.Handler, 3)
	for i := range replicas {
		_, replicas[i] = replica(shared)
	}
	for i := 0; i < loginFreeFailures; i++ {
		handler := replicas[i%len(replicas)]
		if got := postLogin(handler, "admin", "guess", nil); !strings.Contains(got.Header().Get("Location"), "error=invalid") {
			t.Fatalf("attempt %d: %d %s", i, got.Code, got.Header().Get("Location"))
		}
	}
	// Every replica, including ones that saw fewer than loginFreeFailures
	// misses themselves, now throttles the account, even for the right
	// password.
	for i, handler := range replicas {
		response := postLogin(handler, "admin", "correct-password", nil)
		if response.Code != http.StatusSeeOther || !strings.Contains(response.Header().Get("Location"), "error=throttled") || response.Header().Get("Retry-After") == "" || len(response.Result().Cookies()) != 0 {
			t.Fatalf("replica %d let the account through after %d failures spread over %d replicas: %d %s", i, loginFreeFailures, len(replicas), response.Code, response.Header().Get("Location"))
		}
	}
	// Another account is unaffected on every replica.
	for i, handler := range replicas {
		if got := postLogin(handler, "someone-else", "guess", nil); !strings.Contains(got.Header().Get("Location"), "error=invalid") {
			t.Fatalf("replica %d throttled another account: %s", i, got.Header().Get("Location"))
		}
	}
	// Replicas on another store share nothing.
	_, stranger := replica(store.New())
	if got := postLogin(stranger, "admin", "correct-password", nil); got.Header().Get("Location") != "/console" {
		t.Fatalf("a gateway on another store was throttled: %s", got.Header().Get("Location"))
	}
}
