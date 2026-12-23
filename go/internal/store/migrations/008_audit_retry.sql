-- Keep failed deliveries across all topics durable without starving later topics.
ALTER TABLE outbox_events ADD COLUMN IF NOT EXISTS retry_after TIMESTAMPTZ;

-- Only command heads are ordered. Keep the index key bounded even for long subjects.
CREATE INDEX IF NOT EXISTS outbox_pending_command_idx
    ON outbox_events (tenant_id, topic, sequence)
    WHERE published_at IS NULL AND topic <> 'kionga.audit.operations';
