-- Keep failed deliveries across all topics durable without starving later topics.
ALTER TABLE outbox_events ADD COLUMN IF NOT EXISTS retry_after TIMESTAMPTZ;
