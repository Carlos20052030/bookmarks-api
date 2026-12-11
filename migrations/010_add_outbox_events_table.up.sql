CREATE TABLE IF NOT EXISTS outbox_events (
    id            TEXT PRIMARY KEY,
    event_type    TEXT NOT NULL,
    payload       TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL,
    published_at  TIMESTAMPTZ NULL
);

CREATE INDEX IF NOT EXISTS idx_outbox_events_published_at
    ON outbox_events (published_at);
