DROP INDEX IF EXISTS idx_outbox_events_pending;

CREATE INDEX IF NOT EXISTS idx_outbox_events_pending
    ON outbox_events (created_at)
    WHERE published_at IS NULL AND failed_at IS NULL;

ALTER TABLE outbox_events
    DROP COLUMN IF EXISTS next_attempt_at;
