DROP INDEX IF EXISTS idx_outbox_events_pending;

ALTER TABLE outbox_events
    DROP COLUMN IF EXISTS failed_at,
    DROP COLUMN IF EXISTS last_error,
    DROP COLUMN IF EXISTS attempts;
