-- Add event_created_at column to store Stripe's event.created timestamp
ALTER TABLE stripe_events
    ADD COLUMN event_created_at TIMESTAMPTZ;

-- Create index for time-range queries on Stripe event creation time
CREATE INDEX IF NOT EXISTS idx_stripe_events_event_created_at
    ON stripe_events(event_created_at);