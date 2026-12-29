-- Add version column for zero-downtime migration from SHA-256+bcrypt (v1)
-- to HMAC-SHA256 with server pepper (v2). Retained long-term for pepper rotation.
ALTER TABLE api_keys
    ADD COLUMN IF NOT EXISTS key_hash_version VARCHAR(10) NOT NULL DEFAULT 'v1';

-- Partial index for legacy v1 prefix fallback (skips v2 and revoked keys).
CREATE INDEX IF NOT EXISTS idx_api_keys_v1_prefix_active
    ON api_keys (key_prefix)
    WHERE key_hash_version = 'v1' AND revoked_at IS NULL;

-- Drop redundant index already covered by UNIQUE constraint api_keys_key_hash_key.
DROP INDEX IF EXISTS idx_api_keys_hash;
