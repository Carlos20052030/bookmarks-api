-- Drop index
DROP INDEX IF EXISTS idx_stripe_events_event_created_at;

-- Drop column
ALTER TABLE stripe_events
    DROP COLUMN IF EXISTS event_created_at;