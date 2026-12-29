-- Warning: rolling back after v2 keys exist drops their version marker;
-- legacy v1 auth will not validate HMAC-SHA256 hashes.
CREATE INDEX IF NOT EXISTS idx_api_keys_hash ON api_keys (key_hash);
DROP INDEX IF EXISTS idx_api_keys_v1_prefix_active;
ALTER TABLE api_keys DROP COLUMN IF EXISTS key_hash_version;
