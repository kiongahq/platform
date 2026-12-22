package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
)

type TeamPublisher interface {
	PublishConfirmed(context.Context, string, json.RawMessage) error
}

// One loop per file store. Never hold the repository lock during network
// I/O. An ambiguous delivery leaves the stable audit ID available for replay.
func (s *Store) RunTeamRelay(ctx context.Context, p TeamPublisher) {
	delay := time.Second
	for ctx.Err() == nil {
		err := s.flushTeamRelay(ctx, p)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Print("team audit relay stalled, retaining unconfirmed events")
			delay = min(delay*2, time.Minute)
		} else {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (s *Store) flushTeamRelay(ctx context.Context, p TeamPublisher) error {
	s.mu.RLock()
	pending := s.data.Documents[teamAuditOutbox]
	ids := make([]string, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		if c := pending[a].CreatedAt.Compare(pending[b].CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	ids = ids[:min(len(ids), 100)]
	batch := make([]storedDocument, len(ids))
	for i, id := range ids {
		batch[i] = pending[id]
	}
	s.mu.RUnlock()
	var failure error
	confirmed := 0
	for i, item := range batch {
		if err := ctx.Err(); err != nil {
			failure = err
			break
		}
		var audit struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(item.Payload, &audit) != nil || audit.ID == "" || audit.ID != ids[i] {
			failure = errors.New("invalid team audit event")
			break
		}
		if err := p.PublishConfirmed(ctx, "kionga.audit.operations", slices.Clone(item.Payload)); err != nil {
			failure = err
			break
		}
		confirmed++
	}
	if confirmed == 0 {
		return failure
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	stage := s.stageBuckets(teamAuditOutbox)
	for i, id := range ids[:confirmed] {
		if bytes.Equal(stage.data.Documents[teamAuditOutbox][id].Payload, batch[i].Payload) {
			delete(stage.data.Documents[teamAuditOutbox], id)
		}
	}
	if err := s.publishDocuments(stage); err != nil {
		return err
	}
	return failure
}
