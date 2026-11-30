package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
)

// SingleUseTokens checks the contract behind single-use sign-in tickets.
// first and second are two handles on the same shared state, as two gateway
// replicas hold: a token redeemed through one is refused by both, only one
// of many concurrent redemptions wins, and expired records are purged.
// suffix keeps ids unique when a database is reused between runs.
func SingleUseTokens(t *testing.T, first, second store.SignInState, suffix string) {
	t.Helper()
	ctx := context.Background()
	live := time.Now().Add(time.Hour)

	once := "once-" + suffix
	if err := first.RedeemOnce(ctx, "ticket", once, live); err != nil {
		t.Fatalf("first redemption: %v", err)
	}
	if err := second.RedeemOnce(ctx, "ticket", once, live); !errors.Is(err, store.ErrAlreadyRedeemed) {
		t.Fatalf("replay through the other handle: %v, want ErrAlreadyRedeemed", err)
	}
	if err := first.RedeemOnce(ctx, "ticket", once, live); !errors.Is(err, store.ErrAlreadyRedeemed) {
		t.Fatalf("replay through the same handle: %v, want ErrAlreadyRedeemed", err)
	}
	if err := second.RedeemOnce(ctx, "other-purpose", once, live); err != nil {
		t.Fatalf("the same id under another purpose is a different token: %v", err)
	}

	raced := "raced-" + suffix
	var wins, replays, failures int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		handle := first
		if i%2 == 1 {
			handle = second
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := handle.RedeemOnce(ctx, "ticket", raced, live)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case errors.Is(err, store.ErrAlreadyRedeemed):
				replays++
			default:
				failures++
			}
		}()
	}
	wg.Wait()
	if wins != 1 || replays != 23 || failures != 0 {
		t.Fatalf("concurrent redemption: %d won, %d refused, %d failed; want 1, 23, 0", wins, replays, failures)
	}

	// An expired record is removed, by an explicit purge at the latest, and
	// a purge leaves live records alone. Reusing the id proves the record is
	// gone; real ids are random and never reused.
	stale := "stale-" + suffix
	if err := first.RedeemOnce(ctx, "ticket", stale, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("redeem with a past expiry: %v", err)
	}
	if err := second.PurgeExpiredSignInState(ctx); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if err := second.RedeemOnce(ctx, "ticket", stale, live); err != nil {
		t.Fatalf("the expired record was not purged: %v", err)
	}
	if err := first.RedeemOnce(ctx, "ticket", once, live); !errors.Is(err, store.ErrAlreadyRedeemed) {
		t.Fatalf("the purge removed a live record: %v", err)
	}
}

// LocalSessions checks the contract behind shared local sign-in sessions.
// first and second are two handles on the same shared state, as two gateway
// replicas hold: a session created through one is found through the other,
// revoking it through either removes it for both, and expired sessions are
// purged while live ones are kept.
func LocalSessions(t *testing.T, first, second store.SignInState, suffix string) {
	t.Helper()
	ctx := context.Background()
	expires := time.Now().Add(8 * time.Hour).UTC().Truncate(time.Second)

	key := "hash-" + suffix
	if _, _, found, err := second.LocalSession(ctx, key); err != nil || found {
		t.Fatalf("unknown session: found=%v err=%v", found, err)
	}
	if err := first.CreateLocalSession(ctx, key, "alice", expires); err != nil {
		t.Fatalf("create: %v", err)
	}
	for name, handle := range map[string]store.SignInState{"creating handle": first, "other handle": second} {
		subject, got, found, err := handle.LocalSession(ctx, key)
		if err != nil || !found || subject != "alice" || !got.Equal(expires) {
			t.Fatalf("%s: subject=%q expires=%s found=%v err=%v", name, subject, got, found, err)
		}
	}
	if _, _, found, _ := second.LocalSession(ctx, key+"x"); found {
		t.Fatal("a different key found the session")
	}

	kept := "kept-" + suffix
	if err := second.CreateLocalSession(ctx, kept, "alice", expires); err != nil {
		t.Fatalf("create second session: %v", err)
	}
	if err := second.RevokeLocalSession(ctx, key); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	for name, handle := range map[string]store.SignInState{"creating handle": first, "revoking handle": second} {
		if _, _, found, err := handle.LocalSession(ctx, key); err != nil || found {
			t.Fatalf("%s after revocation: found=%v err=%v", name, found, err)
		}
	}
	if _, _, found, _ := first.LocalSession(ctx, kept); !found {
		t.Fatal("revoking one session removed another")
	}
	if err := first.RevokeLocalSession(ctx, key); err != nil {
		t.Fatalf("revoking an unknown session must not fail: %v", err)
	}

	// Expired sessions are purged, by the next sign-in or an explicit purge.
	stale := "stale-" + suffix
	if err := first.CreateLocalSession(ctx, stale, "bob", time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("create expired: %v", err)
	}
	if err := second.PurgeExpiredSignInState(ctx); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if _, _, found, _ := first.LocalSession(ctx, stale); found {
		t.Fatal("the expired session was not purged")
	}
	stale2 := "stale2-" + suffix
	if err := first.CreateLocalSession(ctx, stale2, "bob", time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("create expired: %v", err)
	}
	if err := second.CreateLocalSession(ctx, "fresh-"+suffix, "bob", expires); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, _, found, _ := first.LocalSession(ctx, stale2); found {
		t.Fatal("a new sign-in did not purge the expired session")
	}
	if _, _, found, _ := second.LocalSession(ctx, kept); !found {
		t.Fatal("the purge removed a live session")
	}
}

// SignInFailures checks the contract behind the shared sign-in throttle.
// first and second are two handles on the same shared state, as two gateway
// replicas hold: failures recorded through either add up to one count,
// concurrent increments are never lost, a counter idle for longer than the
// window starts again, clearing one account leaves the others, and expired
// counters are purged. suffix keeps keys unique when a database is reused.
func SignInFailures(t *testing.T, first, second store.SignInState, suffix string) {
	t.Helper()
	ctx := context.Background()
	const window = 15 * time.Minute
	start := time.Now().UTC().Truncate(time.Second)

	account := "account-" + suffix
	if count, last, err := second.SignInFailures(ctx, account); err != nil || count != 0 || !last.IsZero() {
		t.Fatalf("unknown account: count=%d last=%s err=%v", count, last, err)
	}
	for i, handle := range []store.SignInState{first, second, first} {
		at := start.Add(time.Duration(i) * time.Second)
		count, last, err := handle.RecordSignInFailure(ctx, account, at, window)
		if err != nil || count != i+1 || !last.Equal(at) {
			t.Fatalf("failure %d: count=%d last=%s err=%v; want %d at %s", i+1, count, last, err, i+1, at)
		}
	}
	for name, handle := range map[string]store.SignInState{"first": first, "second": second} {
		if count, last, err := handle.SignInFailures(ctx, account); err != nil || count != 3 || !last.Equal(start.Add(2*time.Second)) {
			t.Fatalf("%s handle reads count=%d last=%s err=%v; want 3", name, count, last, err)
		}
	}
	// A failure stamped earlier than the latest one (a replica whose clock
	// is behind) still counts but does not move the latest failure back.
	if count, last, err := second.RecordSignInFailure(ctx, account, start, window); err != nil || count != 4 || !last.Equal(start.Add(2*time.Second)) {
		t.Fatalf("late-stamped failure: count=%d last=%s err=%v", count, last, err)
	}

	// Concurrent increments through both handles are all counted, and each
	// caller sees a distinct count: no read-modify-write race.
	raced := "raced-" + suffix
	const attempts = 24
	seen := make(map[int]bool, attempts)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failures int
	for i := 0; i < attempts; i++ {
		handle := first
		if i%2 == 1 {
			handle = second
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			count, _, err := handle.RecordSignInFailure(ctx, raced, start, window)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failures++
				return
			}
			seen[count] = true
		}()
	}
	wg.Wait()
	if count, _, err := first.SignInFailures(ctx, raced); failures != 0 || err != nil || count != attempts || len(seen) != attempts {
		t.Fatalf("concurrent failures: final count %d (err %v), %d distinct results, %d errors; want %d, %d, 0", count, err, len(seen), failures, attempts, attempts)
	}

	// The window is measured from the latest failure: exactly at the edge
	// the count continues, one moment later it starts again at 1.
	// The times lie in the past so that the purge each failure runs leaves
	// the live counters above alone.
	edge := "edge-" + suffix
	edgeStart := start.Add(-2*window - time.Second)
	if _, _, err := first.RecordSignInFailure(ctx, edge, edgeStart, window); err != nil {
		t.Fatal(err)
	}
	if count, _, err := second.RecordSignInFailure(ctx, edge, edgeStart.Add(window), window); err != nil || count != 2 {
		t.Fatalf("failure at the window edge: count=%d err=%v; want 2", count, err)
	}
	later := edgeStart.Add(2*window + time.Second)
	if count, last, err := first.RecordSignInFailure(ctx, edge, later, window); err != nil || count != 1 || !last.Equal(later) {
		t.Fatalf("failure after the window: count=%d last=%s err=%v; want a fresh count of 1", count, last, err)
	}

	// Clearing one account leaves the others.
	if err := second.ClearSignInFailures(ctx, account); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if count, _, err := first.SignInFailures(ctx, account); err != nil || count != 0 {
		t.Fatalf("after clear: count=%d err=%v", count, err)
	}
	if count, _, _ := first.SignInFailures(ctx, raced); count != attempts {
		t.Fatalf("clearing one account changed another: %d", count)
	}
	if err := first.ClearSignInFailures(ctx, "never-"+suffix); err != nil {
		t.Fatalf("clearing an unknown account must not fail: %v", err)
	}

	// A counter past its window is purged by an explicit purge, and by the
	// next recorded failure, while live counters are kept.
	stale := "stale-" + suffix
	if _, _, err := first.RecordSignInFailure(ctx, stale, time.Now().Add(-2*window), window); err != nil {
		t.Fatal(err)
	}
	if err := second.PurgeExpiredSignInState(ctx); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if count, _, _ := first.SignInFailures(ctx, stale); count != 0 {
		t.Fatalf("the expired counter was not purged: %d", count)
	}
	live := "live-" + suffix
	if _, _, err := first.RecordSignInFailure(ctx, live, time.Now(), window); err != nil {
		t.Fatal(err)
	}
	stale2 := "stale2-" + suffix
	if _, _, err := first.RecordSignInFailure(ctx, stale2, time.Now().Add(-2*window), window); err != nil {
		t.Fatal(err)
	}
	if _, _, err := second.RecordSignInFailure(ctx, "fresh-"+suffix, time.Now(), window); err != nil {
		t.Fatal(err)
	}
	if count, _, _ := first.SignInFailures(ctx, stale2); count != 0 {
		t.Fatalf("a new failure did not purge the expired counter: %d", count)
	}
	if count, _, _ := second.SignInFailures(ctx, live); count != 1 {
		t.Fatalf("the purge removed a live counter: %d", count)
	}
}
