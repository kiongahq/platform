package store

import (
	"context"
	"encoding/json"
	"log"
	"strconv"
	"time"
)

type EventPublisher interface {
	PublishConfirmed(context.Context, string, json.RawMessage) error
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
	// Refetch after a successful command to admit its successor within
	// this poll. Keep the same total delivery budget even for hot keys.
	for remaining := 100; remaining > 0 && ctx.Err() == nil; {
		events, err := w.repository.PendingOutbox(ctx, remaining)
		if err != nil {
			return err
		}
		progress := false
		for _, event := range events {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			remaining--
			if db, ok := w.repository.(*Postgres); ok && event.Topic != "kionga.audit.operations" {
				err := db.publishCommand(ctx, event, func() error {
					err := w.publish(ctx, event)
					if err == nil {
						progress = true
					}
					return err
				})
				if err != nil {
					return err
				}
				continue
			}
			if err := w.publish(ctx, event); err != nil {
				if failure := w.repository.MarkFailed(ctx, event.Sequence, err); failure != nil {
					return failure
				}
				continue
			}
			if err := w.repository.MarkPublished(ctx, event.Sequence); err != nil {
				return err
			}
		}
		if !progress {
			break
		}
	}
	return ctx.Err()
}

// numbered adds the event's place in the outbox to a command. Kafka does not
// keep the order of commands over several partitions, and changes to one
// connection get their numbers under a lock, so the consumer can tell which of
// two commands is the newer one.
func numbered(event OutboxEvent) json.RawMessage {
	if event.Topic == "kionga.audit.operations" {
		return event.Payload
	}
	var command map[string]json.RawMessage
	if err := json.Unmarshal(event.Payload, &command); err != nil || command == nil {
		return event.Payload
	}
	command["sequence"] = json.RawMessage(strconv.FormatInt(event.Sequence, 10))
	payload, err := json.Marshal(command)
	if err != nil {
		return event.Payload
	}
	return payload
}

func (w *OutboxWorker) publish(ctx context.Context, event OutboxEvent) error {
	publishErr := w.publisher.PublishConfirmed(ctx, event.Topic, numbered(event))
	if publishErr != nil {
		// Report the first failure and powers of two without exposing
		// broker responses or the audit payload.
		attempt := event.Attempts + 1
		if ctx.Err() == nil && attempt&(attempt-1) == 0 {
			class := "publish_failed"
			if safe, ok := publishErr.(interface{ RelayClass() string }); ok {
				class = safe.RelayClass()
			}
			log.Printf("outbox unconfirmed topic=%.100q sequence=%d attempt=%d class=%q", event.Topic, event.Sequence, attempt, class)
		}
	}
	return publishErr
}
