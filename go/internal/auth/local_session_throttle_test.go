package auth

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
)

// throttleStore wraps a real store, can fail the counter's reservations or
// clears, and records every account key the counter is given.
type throttleStore struct {
	*store.Store
	reserveDown, clearDown bool
	accounts               []string
}

var errCounterDown = errors.New("store down\nforged log line")

func newThrottleStore() *throttleStore { return &throttleStore{Store: store.New()} }

func (s *throttleStore) ReserveSignInAttempt(ctx context.Context, account string, now time.Time, window time.Duration, admit func(int, time.Time) bool) (bool, int, time.Time, error) {
	s.accounts = append(s.accounts, account)
	if s.reserveDown {
		return false, 0, time.Time{}, errCounterDown
	}
	return s.Store.ReserveSignInAttempt(ctx, account, now, window, admit)
}

func (s *throttleStore) ClearSignInFailures(ctx context.Context, account string) error {
	s.accounts = append(s.accounts, account)
	if s.clearDown {
		return errCounterDown
	}
	return s.Store.ClearSignInFailures(ctx, account)
}

// countingAccounts counts password checks for provisioned accounts.
type countingAccounts struct{ checks int }

func (c *countingAccounts) VerifyLocalAccount(subject, password string) bool {
	c.checks++
	return subject == "dana" && password == "dana-password-123"
}
func (c *countingAccounts) LocalAccountActive(subject string) bool { return subject == "dana" }

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buffer bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&buffer)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	return &buffer
}

func logLines(buffer *bytes.Buffer) int {
	text := strings.TrimSpace(buffer.String())
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

// The store is given a hash of the name, never the name typed into the
// form, which may be a mistyped password.
func TestSignInThrottleStoresOnlyAHashOfTheName(t *testing.T) {
	counter := newThrottleStore()
	_, handler := replica(counter)
	typed := "hunter2-typed-into-the-name-field"
	postLogin(handler, typed, "guess", nil)
	postLogin(handler, "admin", "correct-password", nil)
	if len(counter.accounts) != 3 {
		t.Fatalf("counter calls = %d, want reserve, reserve, clear", len(counter.accounts))
	}
	for _, key := range counter.accounts {
		if strings.Contains(key, typed) || strings.Contains(key, "admin") || len(key) != 64 {
			t.Fatalf("the store was given %q", key)
		}
	}
	if loginAccountKey("admin") == loginAccountKey("Admin") || loginAccountKey("admin") == localSessionKey("admin") {
		t.Fatal("account keys must follow the name exactly and differ from session keys")
	}
}

// A store that cannot reserve the attempt refuses it before the password is
// checked: no guess goes unmetered. Sign-in needs the store to record the
// session anyway, so this locks out no one who could otherwise sign in.
func TestSignInIsRefusedWhenTheAttemptCannotBeReserved(t *testing.T) {
	logs := captureLog(t)
	counter := newThrottleStore()
	counter.reserveDown = true
	accounts := &countingAccounts{}
	_, handler := replica(counter, accounts)
	for user, password := range map[string]string{"admin": "correct-password", "dana": "dana-password-123"} {
		response := postLogin(handler, user, password, nil)
		if response.Code != http.StatusServiceUnavailable || len(response.Result().Cookies()) != 0 {
			t.Fatalf("%s: %d %s cookies=%v", user, response.Code, response.Header().Get("Location"), response.Result().Cookies())
		}
	}
	if accounts.checks != 0 {
		t.Fatalf("a password was checked %d times without a working throttle", accounts.checks)
	}
	if got := logLines(logs); got != 2 {
		t.Fatalf("want one log line per refusal, got %d:\n%s", got, logs.String())
	}
	// When the store answers again, sign-in works.
	counter.reserveDown = false
	if got := postLogin(handler, "admin", "correct-password", nil); got.Header().Get("Location") != "/console" {
		t.Fatalf("after recovery: %d %s", got.Code, got.Header().Get("Location"))
	}
}

// A good sign-in forgets the failures. If the store cannot forget them, no
// session is issued and the earlier failures stand; once the store recovers
// the sign-in clears them.
func TestSignInIsRefusedWhenTheCounterCannotBeCleared(t *testing.T) {
	logs := captureLog(t)
	counter := newThrottleStore()
	recording := &recordingSessions{LocalSessionStore: counter}
	manager, handler := replica(recording)
	clock := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return clock }
	for i := 0; i < loginFreeFailures-2; i++ {
		postLogin(handler, "admin", "guess", nil)
	}
	counter.clearDown = true
	response := postLogin(handler, "admin", "correct-password", nil)
	if response.Code != http.StatusServiceUnavailable || len(response.Result().Cookies()) != 0 || len(recording.keys) != 0 {
		t.Fatalf("sign-in with an uncleared count: %d cookies=%v session store calls=%d", response.Code, response.Result().Cookies(), len(recording.keys))
	}
	if got := logLines(logs); got != 1 {
		t.Fatalf("want one log line, got %d:\n%s", got, logs.String())
	}
	ctx := context.Background()
	if count, _, _ := counter.SignInFailures(ctx, loginAccountKey("admin")); count != loginFreeFailures-1 {
		t.Fatalf("count = %d, want the earlier failures and the refused attempt (%d)", count, loginFreeFailures-1)
	}
	counter.clearDown = false
	if got := postLogin(handler, "admin", "correct-password", nil); got.Header().Get("Location") != "/console" {
		t.Fatalf("after recovery: %s", got.Header().Get("Location"))
	}
	if count, _, _ := counter.SignInFailures(ctx, loginAccountKey("admin")); count != 0 {
		t.Fatalf("a sign-in left %d failures", count)
	}
}

// burstGate holds every password check of a burst until each request has
// either reached the check or been answered without one. A throttle that
// checks first and counts afterwards then lets every request reach the
// check before any failure is counted; one that reserves first lets only
// the admitted ones through. No timing is involved: the deadline only turns
// a hang into a failure.
type burstGate struct {
	mu      sync.Mutex
	total   int
	settled int
	checked int
	open    chan struct{}
}

func newBurstGate(total int) *burstGate { return &burstGate{total: total, open: make(chan struct{})} }

func (g *burstGate) settle() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settled++
	if g.settled == g.total {
		close(g.open)
	}
}

func (g *burstGate) VerifyLocalAccount(string, string) bool {
	g.mu.Lock()
	g.checked++
	g.mu.Unlock()
	g.settle()
	select {
	case <-g.open:
	case <-time.After(30 * time.Second):
	}
	return false
}
func (g *burstGate) LocalAccountActive(string) bool { return true }

// Guesses sent in parallel across replicas are admitted no faster than the
// schedule: each attempt is counted before its password is checked, so at
// most loginFreeFailures of a burst reach the password check.
func TestParallelGuessesAcrossReplicasAreThrottled(t *testing.T) {
	const burst = 24
	shared := store.New()
	accounts := newBurstGate(burst)
	clock := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	handlers := make([]http.Handler, 3)
	for i := range handlers {
		manager, handler := replica(shared, accounts)
		manager.now = func() time.Time { return clock }
		handlers[i] = handler
	}
	results := make(chan string, burst)
	for i := 0; i < burst; i++ {
		go func() {
			location := postLogin(handlers[i%len(handlers)], "dana", "guess", nil).Header().Get("Location")
			if !strings.Contains(location, "error=invalid") { // answered without a password check
				accounts.settle()
			}
			results <- location
		}()
	}
	var invalid, throttled int
	for i := 0; i < burst; i++ {
		switch location := <-results; {
		case strings.Contains(location, "error=invalid"):
			invalid++
		case strings.Contains(location, "error=throttled"):
			throttled++
		default:
			t.Fatalf("unexpected response: %s", location)
		}
	}
	if checked := accounts.checked; invalid != loginFreeFailures || throttled != burst-loginFreeFailures || checked != loginFreeFailures {
		t.Fatalf("burst of %d: %d checked (%d invalid), %d throttled; want %d checked", burst, checked, invalid, throttled, loginFreeFailures)
	}
}

// The delay schedule is unchanged: free attempts, then 1s doubling to the
// one-minute cap, measured from the latest failure.
func TestFailureDelaySchedule(t *testing.T) {
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	for count, want := range map[int]time.Duration{0: 0, loginFreeFailures - 1: 0, loginFreeFailures: time.Second,
		loginFreeFailures + 1: 2 * time.Second, loginFreeFailures + 5: 32 * time.Second, loginFreeFailures + 6: loginMaxDelay,
		loginFreeFailures + 100: loginMaxDelay, store.MaxSignInFailures: loginMaxDelay} {
		if got := failureDelay(loginFailures{count: count, last: now}, now); got != want {
			t.Fatalf("count %d: delay %s, want %s", count, got, want)
		}
	}
	if got := failureDelay(loginFailures{count: loginFreeFailures, last: now.Add(-time.Minute)}, now); got > 0 {
		t.Fatalf("an old failure still delays: %s", got)
	}
}
