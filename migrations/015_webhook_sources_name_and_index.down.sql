CREATE INDEX IF NOT EXISTS idx_webhook_sources_source_id
    ON webhook_sources (source_id);

DROP INDEX IF EXISTS idx_webhook_sources_user_id_created_at;

ALTER TABLE webhook_sources
    DROP COLUMN IF EXISTS updated_at,
    DROP COLUMN IF EXISTS name;
