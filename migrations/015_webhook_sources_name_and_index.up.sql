ALTER TABLE webhook_sources
    ADD COLUMN IF NOT EXISTS name TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

CREATE INDEX IF NOT EXISTS idx_webhook_sources_user_id_created_at
    ON webhook_sources (user_id, created_at DESC);

DROP INDEX IF EXISTS idx_webhook_sources_source_id;
