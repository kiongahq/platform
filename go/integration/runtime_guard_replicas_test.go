//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// pauseCommits holds every store transaction of the database just before it
// commits: each store write ends by inserting into outbox_events, and this
// lock makes those inserts wait. The transaction keeps the locks it already
// took. release lets them all commit.
func pauseCommits(t *testing.T, ctx context.Context, databaseURL string) (release func()) {
	t.Helper()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `LOCK TABLE outbox_events IN EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		_ = tx.Rollback(ctx)
		_ = conn.Close(ctx)
	}
	t.Cleanup(release)
	return release
}

// lockWaits returns what each waiting session of the database waits for:
// "relation" for the paused commit, "advisory" for the runtime lock.
func lockWaits(t *testing.T, ctx context.Context, observer *pgx.Conn) []string {
	t.Helper()
	rows, err := observer.Query(ctx, `SELECT wait_event FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> pg_backend_pid() ORDER BY wait_event`)
	if err != nil {
		t.Fatal(err)
	}
	waits, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return waits
}

// awaitTwoWaiters waits until both racing operations wait on a lock. One
// waits at its paused commit. The other must wait on the runtime lock: if it
// finishes, or also reaches its commit, nothing serialized the two.
func awaitTwoWaiters(t *testing.T, ctx context.Context, observer *pgx.Conn, what string, done <-chan error) {
	t.Helper()
	deadline := time.After(20 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("%s finished (err=%v) while the other replica's transaction was still open: the two were not serialized", what, err)
		case <-deadline:
			t.Fatalf("%s never waited on a lock; waits: %v", what, lockWaits(t, ctx, observer))
		case <-tick.C:
			waits := lockWaits(t, ctx, observer)
			if len(waits) < 2 {
				continue
			}
			if len(waits) != 2 || waits[0] != "advisory" || waits[1] != "relation" {
				t.Fatalf("%s did not wait for the runtime lock; waits: %v", what, waits)
			}
			return
		}
	}
}

func asyncErr(fn func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- fn() }()
	return done
}

func awaitErr(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatalf("%s did not finish", what)
		return nil
	}
}

// Two stores on one tenant stand for two gateway replicas. Each case holds
// the first operation's transaction open just before its commit, starts the
// other operation on the other replica, and only then lets the first commit.
// The order is fixed by locks, not by timing.
func TestPostgresRuntimeGuardAcrossReplicas(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	tenant := fmt.Sprintf("runtime-race-%d", time.Now().UnixNano())
	submitter, err := store.OpenPostgres(ctx, databaseURL, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer submitter.Close()
	changer, err := store.OpenPostgres(ctx, databaseURL, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer changer.Close()
	observer, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(ctx)

	project, err := submitter.CreateProject(api.CreateProjectRequest{Name: "Runtime race"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := changer.CreateConnection(api.CreateConnectionRequest{Name: "runtime-a", Type: "prefect", Endpoint: "http://prefect-a:4200/api", SecretRef: "none"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = changer.ActivateConnection(runtime, "admin"); err != nil {
		t.Fatal(err)
	}
	candidate, err := changer.CreateConnection(api.CreateConnectionRequest{Name: "runtime-b", Type: "prefect", Endpoint: "http://prefect-b:4200/api", SecretRef: "none"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	active := func() string {
		var selected *api.Connection
		for _, c := range submitter.Connections() {
			if c.Type == "prefect" && c.ActivatedAt != nil && (selected == nil || c.ActivatedAt.After(*selected.ActivatedAt)) {
				copy := c
				selected = &copy
			}
		}
		return selected.ID
	}
	inFlight := func() []api.PipelineRun {
		runs := []api.PipelineRun{}
		for _, run := range submitter.Runs() {
			if run.Status == "queued" || run.Status == "running" {
				runs = append(runs, run)
			}
		}
		return runs
	}
	submit := func() error {
		_, err := submitter.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: project.ID, Name: "train"}, "admin")
		return err
	}
	activate := func() error {
		_, err := changer.ActivateConnection(candidate, "admin")
		return err
	}
	// onlyWaiter waits until exactly one session waits at the paused commit.
	onlyWaiter := func(what string, done <-chan error) {
		t.Helper()
		deadline := time.After(20 * time.Second)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case err := <-done:
				t.Fatalf("%s finished (err=%v) while commits were paused", what, err)
			case <-deadline:
				t.Fatalf("%s never reached its commit", what)
			case <-tick.C:
				if waits := lockWaits(t, ctx, observer); len(waits) == 1 && waits[0] == "relation" {
					return
				}
			}
		}
	}

	// The submission is about to commit when the runtime change starts: the
	// change waits for it, then sees the run and refuses.
	t.Run("change during submission", func(t *testing.T) {
		release := pauseCommits(t, ctx, databaseURL)
		submitted := asyncErr(submit)
		onlyWaiter("the submission", submitted)
		activated := asyncErr(activate)
		awaitTwoWaiters(t, ctx, observer, "the runtime change", activated)
		release()
		if err := awaitErr(t, "submission", submitted); err != nil {
			t.Fatal(err)
		}
		if err := awaitErr(t, "runtime change", activated); !errors.Is(err, store.ErrRunsActive) {
			t.Fatalf("runtime change under a run submitted on another replica: %v", err)
		}
		if got := active(); got != runtime.ID {
			t.Fatalf("the runtime changed under a queued run: active is %s", got)
		}
		for _, run := range inFlight() {
			if _, err := submitter.CancelRun(run.ID, "admin", "admin"); err != nil {
				t.Fatal(err)
			}
		}
	})

	// The runtime change is about to commit when the submission starts: the
	// submission waits for it, so its run is recorded after the change and is
	// dispatched to the new runtime.
	t.Run("submission during change", func(t *testing.T) {
		release := pauseCommits(t, ctx, databaseURL)
		activated := asyncErr(activate)
		onlyWaiter("the runtime change", activated)
		submitted := asyncErr(submit)
		awaitTwoWaiters(t, ctx, observer, "the submission", submitted)
		release()
		if err := awaitErr(t, "runtime change", activated); err != nil {
			t.Fatal(err)
		}
		if err := awaitErr(t, "submission", submitted); err != nil {
			t.Fatal(err)
		}
		if got := active(); got != candidate.ID {
			t.Fatalf("active runtime after the change: %s", got)
		}
	})
}

// An activation on one replica is about to commit when another replica removes
// the same connection: the removal waits for it, then sees the active runtime
// and refuses.
func TestPostgresRemovalWaitsForAnActivationOnAnotherReplica(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tenant := fmt.Sprintf("removal-%d", time.Now().UnixNano())
	replicas := [2]*store.Postgres{}
	for i := range replicas {
		repository, err := store.OpenPostgres(ctx, databaseURL, tenant)
		if err != nil {
			t.Fatal(err)
		}
		defer repository.Close()
		replicas[i] = repository
	}
	observer, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(ctx)
	connection, err := replicas[0].CreateConnection(api.CreateConnectionRequest{Name: "runtime", Type: "prefect", Endpoint: "http://prefect:4200/api", SecretRef: "none"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	release := pauseCommits(t, ctx, databaseURL)
	defer release() // before the replicas close, which waits for paused transactions
	activated := asyncErr(func() error {
		_, err := replicas[0].ActivateConnection(connection, "admin")
		return err
	})
	for deadline := time.Now().Add(5 * time.Second); !slices.Contains(lockWaits(t, ctx, observer), "relation"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the activation never reached its commit")
		}
	}
	removed := asyncErr(func() error {
		return replicas[1].RemoveConnection(connection.ID, store.ConnectionVersion(connection), "admin")
	})
	awaitTwoWaiters(t, ctx, observer, "the removal", removed)
	release()
	if err := awaitErr(t, "activation", activated); err != nil {
		t.Fatal(err)
	}
	if err := awaitErr(t, "removal", removed); !errors.Is(err, store.ErrConnectionActive) {
		t.Fatalf("removal of a connection activated on another replica: %v", err)
	}
	if active := store.ActiveRuntime(replicas[1].Connections(), "prefect"); active == nil || active.ID != connection.ID {
		t.Fatalf("active runtime after the refused removal: %+v", active)
	}
}
