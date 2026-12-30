ALTER TABLE webhook_sources
    ADD COLUMN IF NOT EXISTS signing_secret_ciphertext BYTEA,
    ADD COLUMN IF NOT EXISTS signing_secret_key_version SMALLINT,
    ADD COLUMN IF NOT EXISTS signing_secret_updated_at TIMESTAMPTZ;
