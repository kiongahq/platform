package store

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
)

// scriptedPostgres speaks enough of the PostgreSQL protocol to run the
// PostgreSQL store without a server: it records every statement, with the
// arguments written in, and answers from a script. It has no tables and no
// locks; the integration tests cover those.
type scriptedPostgres struct {
	mu         sync.Mutex
	statements []string
	// answer returns the rows of a one-column JSON result, or an error
	// message. nil answers every query with no rows.
	answer func(sql string) (rows []string, failure string)
}

func newScriptedPostgres(t *testing.T, answer func(sql string) ([]string, string)) (*Postgres, *scriptedPostgres) {
	t.Helper()
	server := &scriptedPostgres{answer: answer}
	config, err := pgxpool.ParseConfig("postgres://scripted@127.0.0.1/scripted?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 1
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	config.ConnConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		client, backend := net.Pipe()
		go server.serve(backend)
		return client, nil
	}
	// The simple protocol has no parameter types from the server to go by.
	config.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterDefaultPgType(map[string]any{}, "jsonb")
		return nil
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Postgres{pool: pool, tenant: "acme"}, server
}

func (s *scriptedPostgres) serve(conn net.Conn) {
	defer conn.Close()
	backend := pgproto3.NewBackend(conn, conn)
	if _, err := backend.ReceiveStartupMessage(); err != nil {
		return
	}
	status := byte('I')
	ready := func() error {
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: status})
		return backend.Flush()
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
	backend.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
	if ready() != nil {
		return
	}
	for {
		message, err := backend.Receive()
		if err != nil {
			return
		}
		query, ok := message.(*pgproto3.Query)
		if !ok {
			return
		}
		sql := strings.TrimSpace(query.String)
		s.mu.Lock()
		s.statements = append(s.statements, sql)
		s.mu.Unlock()
		var rows []string
		var failure string
		if s.answer != nil {
			rows, failure = s.answer(sql)
		}
		verb := strings.ToLower(strings.Fields(sql + " ;")[0])
		switch {
		case failure != "":
			if status == 'T' {
				status = 'E'
			}
			backend.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "57P03", Message: failure})
		case verb == "begin":
			status = 'T'
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("BEGIN")})
		case verb == "commit" || verb == "rollback":
			status = 'I'
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte(strings.ToUpper(verb))})
		case verb == "select":
			backend.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("payload"), DataTypeOID: 3802, DataTypeSize: -1, TypeModifier: -1}}})
			for _, row := range rows {
				backend.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(row)}})
			}
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT")})
		default:
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte(strings.ToUpper(verb) + " 1")})
		}
		if ready() != nil {
			return
		}
	}
}

// taken returns the statements recorded so far and starts a new record.
func (s *scriptedPostgres) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.statements
	s.statements = nil
	return out
}
