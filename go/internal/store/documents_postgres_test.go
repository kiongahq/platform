package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
)

// answering returns a Postgres whose server, an in-memory connection, sends
// answer for every query. It covers failures a healthy database cannot show.
func answering(t *testing.T, answer ...pgproto3.BackendMessage) *Postgres {
	t.Helper()
	return serving(t, func(string) []pgproto3.BackendMessage { return answer })
}

// serving returns a Postgres whose server sends what answer returns for each
// statement. For nil it never answers, like a statement waiting for a lock.
func serving(t *testing.T, answer func(sql string) []pgproto3.BackendMessage) *Postgres {
	t.Helper()
	config, err := pgxpool.ParseConfig("postgres://kionga@database.test/kionga?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	config.ConnConfig.LookupFunc = func(context.Context, string) ([]string, error) { return []string{"database.test"}, nil }
	config.ConnConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			backend := pgproto3.NewBackend(server, server)
			send := func(messages ...pgproto3.BackendMessage) bool {
				for _, message := range messages {
					backend.Send(message)
				}
				return backend.Flush() == nil
			}
			ready := &pgproto3.ReadyForQuery{TxStatus: 'I'}
			if _, err := backend.ReceiveStartupMessage(); err != nil || !send(&pgproto3.AuthenticationOk{},
				&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"},
				&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"}, ready) {
				return
			}
			for {
				message, err := backend.Receive()
				if err != nil {
					return
				}
				if query, ok := message.(*pgproto3.Query); ok {
					if reply := answer(query.String); reply != nil && !send(append(reply[:len(reply):len(reply)], ready)...) {
						return
					}
				}
			}
		}()
		return client, nil
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Postgres{pool: pool, tenant: "test"}
}

func TestAllDocumentsReportsAnIncompleteRead(t *testing.T) {
	const jsonb = 3802
	columns := &pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("payload"), DataTypeOID: jsonb, DataTypeSize: -1, TypeModifier: -1}}}
	row := &pgproto3.DataRow{Values: [][]byte{[]byte(`{"id":"a"}`)}}
	lost := &pgproto3.ErrorResponse{Severity: "ERROR", Code: "57014", Message: "canceling statement"}
	done := &pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")}

	complete := answering(t, columns, row, done)
	if rows, err := complete.AllDocuments("sample"); err != nil || len(rows) != 1 || string(rows[0]) != `{"id":"a"}` {
		t.Fatalf("complete read: %s %v", rows, err)
	}
	if rows := complete.ListDocuments("sample"); len(rows) != 1 {
		t.Fatalf("complete list: %s", rows)
	}
	for name, answer := range map[string][]pgproto3.BackendMessage{
		"query refused":         {lost},
		"read ends after a row": {columns, row, lost},
		"row cannot be scanned": {columns, row, &pgproto3.DataRow{Values: [][]byte{}}, done},
	} {
		t.Run(name, func(t *testing.T) {
			docs := answering(t, answer...)
			if rows, err := docs.AllDocuments("sample"); err == nil || rows != nil {
				t.Fatalf("got %d rows and error %v, want only an error", len(rows), err)
			}
		})
	}
}

// A design transaction takes the lock of its design before anything else, and
// ends with its context at whichever statement PostgreSQL stops answering.
func TestPostgresDesignTransactionEndsWithItsContext(t *testing.T) {
	payload := &pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("payload"), DataTypeOID: 3802, DataTypeSize: -1, TypeModifier: -1}}}
	// run saves a version and returns the statements that were sent. The
	// server does not answer statement number stuck.
	run := func(t *testing.T, ctx context.Context, design string, stuck int, reached func()) ([]string, error) {
		var mu sync.Mutex
		var sent []string
		db := serving(t, func(sql string) []pgproto3.BackendMessage {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, sql)
			if len(sent)-1 == stuck {
				reached()
				return nil
			}
			tag := strings.ToUpper(strings.Fields(sql)[0])
			if strings.HasPrefix(sql, "SELECT payload") {
				return []pgproto3.BackendMessage{payload, &pgproto3.CommandComplete{CommandTag: []byte("SELECT 0")}}
			}
			return []pgproto3.BackendMessage{&pgproto3.CommandComplete{CommandTag: []byte(tag)}}
		})
		done := make(chan error, 1)
		go func() {
			done <- db.WithDesign(ctx, design, func(tx DesignTx) error {
				if _, err := tx.AllDocuments("agent_version"); err != nil {
					return err
				}
				_, err := tx.UpdateDocument("agent_version", "agv-1", func(json.RawMessage) (any, error) { return map[string]string{"id": "agv-1"}, nil }, "agent_version.published", "tester")
				return err
			})
		}()
		select {
		case err := <-done:
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(sent), err
		case <-time.After(10 * time.Second):
			t.Fatal("the transaction still waits for PostgreSQL")
			return nil, nil
		}
	}

	statements, err := run(t, context.Background(), "agd-1", -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	last := len(statements) - 1
	if last < 7 || !strings.HasPrefix(statements[0], "begin") || !strings.Contains(statements[1], "pg_advisory_xact_lock") || !strings.Contains(statements[1], "agd-1") || !strings.HasPrefix(statements[2], "SELECT payload") || statements[last] != "commit" {
		t.Fatalf("statements: %q", statements)
	}
	if other, err := run(t, context.Background(), "agd-2", -1, nil); err != nil || other[1] == statements[1] {
		t.Fatalf("another design takes the same lock: %q %v", other, err)
	}
	for stuck, statement := range statements {
		t.Run(fmt.Sprintf("statement %d", stuck), func(t *testing.T) {
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			sent, err := run(t, ctx, "agd-1", stuck, leave)
			if !errors.Is(err, context.Canceled) || len(sent) != stuck+1 {
				t.Errorf("stuck at %q: %v after %d statements", statement, err, len(sent))
			}
			if uncertain := errors.Is(err, ErrCommitUncertain); uncertain != (stuck == last) {
				t.Errorf("stuck at %q: the result is uncertain=%v", statement, uncertain)
			}
		})
	}
	t.Run("time runs out at the lock", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := run(t, ctx, "agd-1", 1, func() {}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
	})
}
