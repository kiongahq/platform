package store

import (
	"context"
	"encoding/json"
	"log"
	"time"
)

type EventPublisher interface {
	TeamPublisher
	Publish(context.Context, string, any) error
}

type outboxRepository interface {
	PendingOutbox(context.Context, int) ([]OutboxEvent, error)
	MarkFailed(context.Context, int64, error) error
	MarkPublished(context.Context, int64) error
}

type OutboxWorker struct {
	repository outboxRepository
	publisher  EventPublisher
	interval   time.Duration
}

func NewOutboxWorker(repository *Postgres, publisher EventPublisher, interval time.Duration) *OutboxWorker {
	if interval <= 0 {
		interval = time.Second
	}
	return &OutboxWorker{repository: repository, publisher: publisher, interval: interval}
}

func (w *OutboxWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		if err := w.Flush(ctx); err != nil && ctx.Err() == nil {
			log.Printf("outbox flush failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *OutboxWorker) Flush(ctx context.Context) error {
	events, err := w.repository.PendingOutbox(ctx, 100)
	if err != nil {
		return err
	}
	for _, event := range events {
		var payload any
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			if failure := w.repository.MarkFailed(ctx, event.Sequence, err); failure != nil {
				return failure
			}
			continue
		}
		var publishErr error
		if event.Topic == "kionga.audit.operations" {
			publishErr = w.publisher.PublishConfirmed(ctx, event.Topic, event.Payload)
		} else {
			publishErr = w.publisher.Publish(ctx, event.Topic, payload)
		}
		if publishErr != nil {
			// Report the first failure and powers of two without exposing
			// broker responses or the audit payload.
			attempt := event.Attempts + 1
			if ctx.Err() == nil && attempt&(attempt-1) == 0 {
				class := "publish_failed"
				if safe, ok := publishErr.(interface{ RelayClass() string }); ok {
					class = safe.RelayClass()
				}
				log.Printf("outbox unconfirmed sequence=%d attempt=%d class=%q", event.Sequence, attempt, class)
			}
			if err := w.repository.MarkFailed(ctx, event.Sequence, publishErr); err != nil {
				return err
			}
			continue
		}
		if err := w.repository.MarkPublished(ctx, event.Sequence); err != nil {
			return err
		}
	}
	return nil
}
