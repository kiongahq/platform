package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kiongahq/platform/pkg/api"
)

// A caller that gave up while it waited for the lock must not write afterwards.
func TestAppendLogsStopsWhenTheCallerGaveUpAtTheLock(t *testing.T) {
	s := New()
	ctx, cancel := context.WithCancel(context.Background())
	s.logBuffer.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- s.AppendLogsContext(ctx, []api.LogEntry{{Message: "late"}}) }()
	time.Sleep(50 * time.Millisecond) // let it reach the lock; if it does not, the outcome is the same
	cancel()
	s.logBuffer.mu.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("append after the caller gave up: %v", err)
	}
	if len(s.logBuffer.entries) != 0 {
		t.Fatal("the entry was written")
	}
}

func TestUpdateDocumentStopsWhenTheDeadlinePassesDuringTheUpdate(t *testing.T) {
	s := New()
	ctx, cancel := context.WithCancel(context.Background())
	_, err := s.UpdateDocumentContext(ctx, "scheduler_lease", "late", func(json.RawMessage) (any, error) {
		cancel()
		return map[string]string{"holder": "a"}, nil
	}, "", "tester")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("update after the deadline: %v", err)
	}
	if _, err := s.GetDocument("scheduler_lease", "late"); err != ErrNotFound {
		t.Fatalf("the document was written: %v", err)
	}
}

type recordedRollback struct{ ctx context.Context }

func (r *recordedRollback) Rollback(ctx context.Context) error {
	r.ctx = ctx
	return ctx.Err()
}

// The connection is cleaned up after the caller's deadline, in bounded time.
func TestRollbackHasItsOwnDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tx := &recordedRollback{}
	started := time.Now()
	rollback(ctx, rollbackProbe{tx, t})
	deadline, ok := tx.ctx.Deadline()
	if !ok || deadline.After(started.Add(rollbackTimeout+time.Second)) {
		t.Fatalf("rollback deadline %v %v", deadline, ok)
	}
}

type rollbackProbe struct {
	*recordedRollback
	t *testing.T
}

func (r rollbackProbe) Rollback(ctx context.Context) error {
	if err := r.recordedRollback.Rollback(ctx); err != nil {
		r.t.Errorf("rollback was given an ended context: %v", err)
	}
	return nil
}
