package auth

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
)

// throttleStore wraps a real store and can fail the counter's reads or
// writes, and records every account key the counter is given.
type throttleStore struct {
	LocalSessionStore
	readDown, writeDown, clearDown bool
	accounts                       []string
}

var errCounterDown = errors.New("store down\nforged log line")

func (s *throttleStore) RecordSignInFailure(ctx context.Context, account string, now time.Time, window time.Duration) (int, time.Time, error) {
	s.accounts = append(s.accounts, account)
	if s.writeDown {
		return 0, time.Time{}, errCounterDown
	}
	return s.LocalSessionStore.RecordSignInFailure(ctx, account, now, window)
}

func (s *throttleStore) SignInFailures(ctx context.Context, account string) (int, time.Time, error) {
	s.accounts = append(s.accounts, account)
	if s.readDown {
		return 0, time.Time{}, errCounterDown
	}
	return s.LocalSessionStore.SignInFailures(ctx, account)
}

func (s *throttleStore) ClearSignInFailures(ctx context.Context, account string) error {
	s.accounts = append(s.accounts, account)
	if s.clearDown {
		return errCounterDown
	}
	return s.LocalSessionStore.ClearSignInFailures(ctx, account)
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

// The store is given a hash of the name, never the name typed into the
// form, which may be a mistyped password.
func TestSignInThrottleStoresOnlyAHashOfTheName(t *testing.T) {
	counter := &throttleStore{LocalSessionStore: store.New()}
	_, handler := replica(counter)
	typed := "hunter2-typed-into-the-name-field"
	postLogin(handler, typed, "guess", nil)
	postLogin(handler, "admin", "correct-password", nil)
	if len(counter.accounts) == 0 {
		t.Fatal("the throttle never reached the store")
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

// A store that cannot be read refuses the attempt before the password is
// checked: no guess goes unmetered. Sign-in needs the store to record the
// session anyway, so this locks out no one who could otherwise sign in.
func TestSignInIsRefusedWhenTheCounterCannotBeRead(t *testing.T) {
	logs := captureLog(t)
	counter := &throttleStore{LocalSessionStore: store.New(), readDown: true}
	accounts := &countingAccounts{}
	_, handler := replica(counter, accounts)
	for _, user := range []string{"admin", "dana"} {
		response := postLogin(handler, user, map[string]string{"admin": "correct-password", "dana": "dana-password-123"}[user], nil)
		if response.Code != http.StatusServiceUnavailable || len(response.Result().Cookies()) != 0 {
			t.Fatalf("%s: %d %s cookies=%v", user, response.Code, response.Header().Get("Location"), response.Result().Cookies())
		}
	}
	if accounts.checks != 0 {
		t.Fatalf("a password was checked %d times without a working throttle", accounts.checks)
	}
	if lines := strings.Count(strings.TrimSpace(logs.String()), "\n") + 1; lines != 2 {
		t.Fatalf("want one log line per refusal, got:\n%s", logs.String())
	}
	// When the store answers again, sign-in works.
	counter.readDown = false
	if got := postLogin(handler, "admin", "correct-password", nil); got.Header().Get("Location") != "/console" {
		t.Fatalf("after recovery: %d %s", got.Code, got.Header().Get("Location"))
	}
}

// A store that reads but cannot record (a failover, a full disk) does not
// remove the limit: the failures are counted on the replica instead.
func TestFailuresTheStoreCannotRecordAreCountedOnTheReplica(t *testing.T) {
	logs := captureLog(t)
	counter := &throttleStore{LocalSessionStore: store.New(), writeDown: true}
	manager, handler := replica(counter)
	clock := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return clock }
	for i := 0; i < loginFreeFailures; i++ {
		if got := postLogin(handler, "admin", "guess", nil); !strings.Contains(got.Header().Get("Location"), "error=invalid") {
			t.Fatalf("attempt %d: %s", i, got.Header().Get("Location"))
		}
	}
	if got := postLogin(handler, "admin", "correct-password", nil); !strings.Contains(got.Header().Get("Location"), "error=throttled") {
		t.Fatalf("unrecorded failures removed the limit: %d %s", got.Code, got.Header().Get("Location"))
	}
	if lines := strings.Count(strings.TrimSpace(logs.String()), "\n") + 1; lines != loginFreeFailures {
		t.Fatalf("want one log line per unrecorded failure, got:\n%s", logs.String())
	}
	// The fallback keeps today's semantics: the delay passes, success clears it.
	clock = clock.Add(2 * time.Second)
	if got := postLogin(handler, "admin", "correct-password", nil); got.Header().Get("Location") != "/console" {
		t.Fatalf("after the delay: %s", got.Header().Get("Location"))
	}
	if len(manager.fallback) != 0 {
		t.Fatalf("success left %d fallback counters", len(manager.fallback))
	}
}

// The shared and fallback counters combine: the longer delay applies.
func TestSharedAndFallbackDelaysCombine(t *testing.T) {
	counter := &throttleStore{LocalSessionStore: store.New()}
	manager, _ := replica(counter)
	clock := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return clock }
	ctx := context.Background()
	account := loginAccountKey("admin")
	for i := 0; i < loginFreeFailures+2; i++ { // shared: 4s
		manager.recordFailure(ctx, account)
	}
	counter.writeDown = true
	for i := 0; i < loginFreeFailures; i++ { // fallback: 1s
		manager.recordFailure(ctx, account)
	}
	if wait, err := manager.loginDelay(ctx, account); err != nil || wait != 4*time.Second {
		t.Fatalf("delay = %s (%v), want the shared 4s", wait, err)
	}
	for i := 0; i < 3; i++ { // fallback: 8s
		manager.recordFailure(ctx, account)
	}
	if wait, err := manager.loginDelay(ctx, account); err != nil || wait != 8*time.Second {
		t.Fatalf("delay = %s (%v), want the fallback 8s", wait, err)
	}
}

// A good sign-in forgets the failures. If the store cannot forget them, no
// session is issued and the count stays, so the next attempt is judged on
// the same failures; once the store recovers the sign-in clears them.
func TestSignInIsRefusedWhenTheCounterCannotBeCleared(t *testing.T) {
	captureLog(t)
	counter := &throttleStore{LocalSessionStore: store.New()}
	recording := &recordingSessions{LocalSessionStore: counter}
	manager, handler := replica(recording)
	clock := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return clock }
	for i := 0; i < loginFreeFailures-1; i++ {
		postLogin(handler, "admin", "guess", nil)
	}
	counter.clearDown = true
	response := postLogin(handler, "admin", "correct-password", nil)
	if response.Code != http.StatusServiceUnavailable || len(response.Result().Cookies()) != 0 || len(recording.keys) != 0 {
		t.Fatalf("sign-in with an uncleared count: %d cookies=%v session store calls=%d", response.Code, response.Result().Cookies(), len(recording.keys))
	}
	ctx := context.Background()
	if count, _, _ := counter.SignInFailures(ctx, loginAccountKey("admin")); count != loginFreeFailures-1 {
		t.Fatalf("count = %d, want the %d earlier failures kept", count, loginFreeFailures-1)
	}
	counter.clearDown = false
	if got := postLogin(handler, "admin", "correct-password", nil); got.Header().Get("Location") != "/console" {
		t.Fatalf("after recovery: %s", got.Header().Get("Location"))
	}
	if count, _, _ := counter.SignInFailures(ctx, loginAccountKey("admin")); count != 0 {
		t.Fatalf("a sign-in left %d failures", count)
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
