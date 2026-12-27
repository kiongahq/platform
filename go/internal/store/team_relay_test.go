package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type relaySink func(string) error

func (f relaySink) PublishConfirmed(_ context.Context, topic string, payload json.RawMessage) error {
	var event struct {
		ID string `json:"id"`
	}
	if topic != "kionga.audit.operations" || json.Unmarshal(payload, &event) != nil || event.ID == "" {
		return errors.New("invalid publish")
	}
	return f(event.ID)
}
func TestTeamRelayRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	db := New(path)
	put := func(id string) {
		if _, err := UpdateDoc(db, "agent_team", id, func(string, bool) (string, error) { return "fixture", nil }, "agent_team.created", "owner"); err != nil {
			t.Fatal(err)
		}
	}
	put("a")
	put("b")
	var attempts []string
	sink := relaySink(func(id string) error {
		attempts = append(attempts, id)
		if len(attempts) == 1 {
			put("c")
		}
		if len(attempts) == 2 {
			return errors.New("offline")
		}
		return nil
	})
	if db.flushTeamRelay(context.Background(), sink) == nil || len(attempts) != 2 {
		t.Fatal("partial publish")
	}
	db = New(path)
	if len(db.ListDocuments(teamAuditOutbox)) != 2 {
		t.Fatal("lost unconfirmed or concurrent write")
	}
	if err := db.flushTeamRelay(context.Background(), sink); err != nil {
		t.Fatal(err)
	}
	db = New(path)
	if len(attempts) != 4 || attempts[1] != attempts[2] || len(db.ListDocuments(teamAuditOutbox)) != 0 || len(db.Audit()) != 3 {
		t.Fatal("replay or audit failure")
	}
	put("d")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if db.flushTeamRelay(ctx, sink) == nil || len(attempts) != 4 {
		t.Fatal("cancelled publish")
	}
	if err := os.Mkdir(path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".tmp/block", []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if db.flushTeamRelay(context.Background(), sink) == nil || len(New(path).ListDocuments(teamAuditOutbox)) != 1 || len(db.ListDocuments(teamAuditOutbox)) != 1 {
		t.Fatal("lost failed acknowledgement")
	}
}

type auditProbe struct {
	failed, published, other int64
}

func (p *auditProbe) PendingOutbox(context.Context, int) ([]OutboxEvent, error) {
	return []OutboxEvent{{Sequence: 1, Topic: "kionga.audit.operations", Payload: json.RawMessage(`{"id":"example"}`)}, {Sequence: 2, Topic: "unrelated", Payload: json.RawMessage(`{}`)}}, nil
}
func (p *auditProbe) MarkFailed(_ context.Context, n int64, _ error) error { p.failed = n; return nil }
func (p *auditProbe) MarkPublished(_ context.Context, n int64) error       { p.published = n; return nil }
func (p *auditProbe) PublishConfirmed(_ context.Context, topic string, _ json.RawMessage) error {
	if topic == "unrelated" {
		p.other++
		return nil
	}
	return errors.New("unconfirmed")
}

type commandProbe struct {
	auditProbe
	sent []string
}

func (p *commandProbe) PendingOutbox(context.Context, int) ([]OutboxEvent, error) {
	if p.sent != nil {
		return nil, nil
	}
	return []OutboxEvent{
		{Sequence: 7, Topic: "kionga.connection.commands", Payload: json.RawMessage(`{"id":"conn-1"}`)},
		{Sequence: 8, Topic: "kionga.audit.operations", Payload: json.RawMessage(`{"id":"evt-1"}`)},
		{Sequence: 9, Topic: "kionga.connection.commands", Payload: json.RawMessage(`{"id":"conn-1","kind":"connection_command","sequence":9}`)},
	}, nil
}
func (p *commandProbe) PublishConfirmed(_ context.Context, _ string, payload json.RawMessage) error {
	p.sent = append(p.sent, string(payload))
	return nil
}

// The database numbers the commands of connections. A gateway that added the
// number while it sends would number a command that another release sends
// without one, and the consumer would take the other's newer command for old.
func TestOutboxSendsCommandsAsTheyWereSaved(t *testing.T) {
	p := &commandProbe{}
	if err := (&OutboxWorker{repository: p, publisher: p}).Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []string{`{"id":"conn-1"}`, `{"id":"evt-1"}`, `{"id":"conn-1","kind":"connection_command","sequence":9}`}; !slices.Equal(p.sent, want) {
		t.Fatalf("published %q, want %q", p.sent, want)
	}
}

func TestOutboxRejectsFailedAuditRecord(t *testing.T) {
	p := &auditProbe{}
	worker := OutboxWorker{repository: p, publisher: p}
	if err := worker.Flush(context.Background()); err != nil || p.failed != 1 || p.published != 2 || p.other != 1 {
		t.Fatal(p, err)
	}
}
