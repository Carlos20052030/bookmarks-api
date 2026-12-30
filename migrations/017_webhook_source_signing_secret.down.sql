ALTER TABLE webhook_sources
    DROP COLUMN IF EXISTS signing_secret_updated_at,
    DROP COLUMN IF EXISTS signing_secret_key_version,
    DROP COLUMN IF EXISTS signing_secret_ciphertext;
