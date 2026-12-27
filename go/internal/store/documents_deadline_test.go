package store

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A deadline that passes inside the callback leaves the document, the audit log
// and the file as they were.
func TestDocumentIsNotPublishedAfterItsDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	for name, s := range map[string]*Store{"memory": New(), "file": New(path)} {
		t.Run(name, func(t *testing.T) {
			save := func(ctx context.Context, id, text string, before func()) error {
				_, err := s.UpdateDocumentContext(ctx, "sample", id, func(json.RawMessage) (any, error) {
					before()
					return map[string]string{"text": text}, nil
				}, "sample.saved", "tester")
				return err
			}
			if err := save(context.Background(), "old", "first", func() {}); err != nil {
				t.Fatal(err)
			}
			audited := len(s.Audit())
			for _, id := range []string{"old", "new"} {
				ctx, cancel := context.WithCancel(context.Background())
				if err := save(ctx, id, "late", cancel); !errors.Is(err, context.Canceled) {
					t.Errorf("%s: a write after its deadline: %v", id, err)
				}
			}
			stores := []*Store{s}
			if name == "file" {
				stores = append(stores, New(path))
			}
			for _, s := range stores {
				if raw, err := s.GetDocument("sample", "old"); err != nil || !strings.Contains(string(raw), "first") {
					t.Errorf("the old document: %s %v", raw, err)
				}
				if raw, err := s.GetDocument("sample", "new"); !errors.Is(err, ErrNotFound) {
					t.Errorf("the new document was published: %s %v", raw, err)
				}
				if got := len(s.Audit()); got != audited {
					t.Errorf("%d audit entries, want %d", got, audited)
				}
			}
		})
	}
}

// silentAtRollback speaks just enough of the PostgreSQL protocol to run a
// transaction without rows, and never answers its rollback.
func silentAtRollback(t *testing.T) (dsn string, asked <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	rollback := make(chan struct{}, 1)
	serve := func(conn net.Conn) {
		defer conn.Close()
		server := pgproto3.NewBackend(conn, conn)
		if _, err := server.ReceiveStartupMessage(); err != nil {
			return
		}
		server.Send(&pgproto3.AuthenticationOk{})
		// The client needs both to use the simple protocol.
		server.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
		server.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
		server.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		for server.Flush() == nil {
			message, err := server.Receive()
			if err != nil {
				return // the client gave up and closed the connection
			}
			if query, ok := message.(*pgproto3.Query); ok {
				if strings.EqualFold(query.String, "rollback") {
					rollback <- struct{}{}
					continue
				}
				server.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 0")})
				server.Send(&pgproto3.ReadyForQuery{TxStatus: 'T'})
			}
		}
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return "postgres://test@" + listener.Addr().String() + "/test?sslmode=disable&default_query_exec_mode=simple_protocol", rollback
}

// A database that stops answering during a rollback does not hold the caller.
func TestDocumentUpdateEndsWhenItsRollbackIsNotAnswered(t *testing.T) {
	t.Parallel()
	const limit = 5 * time.Second // written out, so that a longer time is noticed
	dsn, asked := silentAtRollback(t)
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { go pool.Close() }) // it would wait for a connection that hangs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (&Postgres{pool: pool, tenant: "test"}).UpdateDocumentContext(ctx, "sample", "a", func(json.RawMessage) (any, error) {
			return nil, ErrSkipWrite
		}, "", "tester")
		done <- err
	}()
	select {
	case <-asked:
	case err := <-done:
		t.Fatalf("the update ended before its rollback: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("no rollback was sent")
	}
	began := time.Now()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("update: %v", err)
		}
		// The caller who leaves does not cut the rollback short.
		if took := time.Since(began); took < limit-time.Second {
			t.Fatalf("the rollback had only %s", took)
		}
	case <-time.After(2 * limit):
		t.Fatal("the update still waits for its rollback")
	}
}
