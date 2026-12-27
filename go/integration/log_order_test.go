//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// Two stores on one tenant stand for two gateway replicas. The first append has
// taken its sequence numbers and cannot commit yet. The second must wait for it:
// if it committed first, a reader would move past the lower numbers and never
// return them. The order is fixed by locks, not by timing.
func TestPostgresLogLinesBecomeVisibleInOrder(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	tenant := fmt.Sprintf("log-order-%d", time.Now().UnixNano())
	replica := func(tenant string) *store.Postgres {
		repository, err := store.OpenPostgres(ctx, databaseURL, tenant)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(repository.Close)
		return repository
	}
	// Opening a store runs the migrations, which wait for every open transaction
	// on the table. So all of them are opened before the blocker starts one.
	first, second, other := replica(tenant), replica(tenant), replica(tenant+"-other")
	line := func(message string) api.LogEntry {
		return api.LogEntry{Timestamp: time.Now().UTC(), ProjectID: "prj", RunID: "run", Source: "runner", Severity: "info", Message: message}
	}
	messages := func(after int64) (out []string) {
		t.Helper()
		entries, err := second.QueryLogsContext(ctx, api.LogFilter{After: after})
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			out = append(out, entry.Message)
		}
		return out
	}
	if err := first.AppendLogs([]api.LogEntry{line("start")}); err != nil {
		t.Fatal(err)
	}
	start, err := second.LastLog(ctx)
	if err != nil || start == 0 {
		t.Fatalf("start %d %v", start, err)
	}

	// An open transaction holds the numbers from start+2 on. The first append
	// takes start+1, then waits for the row that has its next number.
	blocker, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close(context.Background())
	if _, err := blocker.Exec(ctx, `SELECT set_config('app.tenant_id', $1, false)`, tenant); err != nil {
		t.Fatal(err)
	}
	tx, err := blocker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `INSERT INTO log_entries (tenant_id,sequence,ts,source,severity,message)
		SELECT $1::text, n, now(), 'runner', 'info', 'never committed' FROM generate_series($2::bigint, $2::bigint + 1000) n`, tenant, start+2); err != nil {
		t.Fatal(err)
	}
	observer, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	awaitWaits := func(what string, done <-chan error, want ...string) {
		t.Helper()
		for {
			waits := lockWaits(t, ctx, observer)
			if slices.Equal(waits, want) {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("%s finished (err=%v) instead of waiting", what, err)
			case <-ctx.Done():
				t.Fatalf("%s: waits %v, want %v", what, waits, want)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	firstDone := asyncErr(func() error { return first.AppendLogsContext(ctx, []api.LogEntry{line("one"), line("two")}) })
	awaitWaits("the first append", firstDone, "transactionid")
	secondDone := asyncErr(func() error { return second.AppendLogsContext(ctx, []api.LogEntry{line("three")}) })
	awaitWaits("the second append", secondDone, "advisory", "transactionid")

	// Another tenant has its own order and does not wait.
	if err := other.AppendLogsContext(ctx, []api.LogEntry{line("elsewhere")}); err != nil {
		t.Fatal(err)
	}
	if got := messages(start); len(got) != 0 {
		t.Fatalf("visible before either append committed: %v", got)
	}
	// Lines that are on their way are newer than what a reader takes for the end.
	if last, err := second.LastLog(ctx); err != nil || last != start {
		t.Fatalf("newest sequence %d (%v), want %d", last, err, start)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := awaitErr(t, "the first append", firstDone); err != nil {
		t.Fatal(err)
	}
	if err := awaitErr(t, "the second append", secondDone); err != nil {
		t.Fatal(err)
	}
	if got, want := messages(start), []string{"one", "two", "three"}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}
