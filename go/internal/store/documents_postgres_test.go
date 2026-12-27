package store

import (
	"context"
	"net"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
)

// answering returns a Postgres whose server, an in-memory connection, sends
// answer for every query. It covers failures a healthy database cannot show.
func answering(t *testing.T, answer ...pgproto3.BackendMessage) *Postgres {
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
				if _, ok := message.(*pgproto3.Query); ok && !send(append(answer[:len(answer):len(answer)], ready)...) {
					return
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
