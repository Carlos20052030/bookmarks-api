package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/google/uuid"
)

// CreateAPIKey inserts a new key with its hash version into the database.
func (s *Store) CreateAPIKey(ctx context.Context, userID uuid.UUID, name, keyPrefix, keyHash, hashVersion string) (domain.APIKey, error) {
	const q = `
		INSERT INTO api_keys (user_id, name, key_prefix, key_hash, key_hash_version)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, user_id, name, key_prefix, key_hash, key_hash_version, created_at, revoked_at
	`
	var k domain.APIKey
	err := s.db.QueryRowContext(ctx, q, userID, name, keyPrefix, keyHash, hashVersion).Scan(
		&k.ID, &k.UserID, &k.Name, &k.KeyPrefix, &k.KeyHash, &k.KeyHashVersion, &k.CreatedAt, &k.RevokedAt,
	)
	if err != nil {
		return domain.APIKey{}, fmt.Errorf("create api key: %w", err)
	}
	return k, nil
}

// GetAPIKeyByHash retrieves an active v2 key by its HMAC-SHA256 hash.
func (s *Store) GetAPIKeyByHash(ctx context.Context, hash string) (domain.APIKey, error) {
	const q = `
		SELECT id, user_id, name, key_prefix, key_hash, key_hash_version, created_at, revoked_at
		FROM api_keys
		WHERE key_hash = $1 AND key_hash_version = 'v2' AND revoked_at IS NULL
	`
	var k domain.APIKey
	err := s.db.QueryRowContext(ctx, q, hash).Scan(
		&k.ID, &k.UserID, &k.Name, &k.KeyPrefix, &k.KeyHash, &k.KeyHashVersion, &k.CreatedAt, &k.RevokedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.APIKey{}, ErrNotFound
		}
		return domain.APIKey{}, fmt.Errorf("get api key: %w", err)
	}
	return k, nil
}

// GetAPIKeysByPrefix retrieves active legacy v1 keys matching the given prefix.
// Used only as the fallback path during lazy migration to v2.
func (s *Store) GetAPIKeysByPrefix(ctx context.Context, prefix string) ([]domain.APIKey, error) {
	const q = `
		SELECT id, user_id, name, key_prefix, key_hash, key_hash_version, created_at, revoked_at
		FROM api_keys
		WHERE key_prefix = $1 AND key_hash_version = 'v1' AND revoked_at IS NULL
	`
	rows, err := s.db.QueryContext(ctx, q, prefix)
	if err != nil {
		return nil, fmt.Errorf("get api keys by prefix: %w", err)
	}
	defer rows.Close()

	var out []domain.APIKey
	for rows.Next() {
		var k domain.APIKey
		if err := rows.Scan(&k.ID, &k.UserID, &k.Name, &k.KeyPrefix, &k.KeyHash, &k.KeyHashVersion, &k.CreatedAt, &k.RevokedAt); err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// UpgradeAPIKeyHash atomically promotes a legacy v1 key hash to v2.
// It is idempotent under concurrent requests: if another request already
// upgraded or revoked the key, zero rows are updated and nil is returned.
func (s *Store) UpgradeAPIKeyHash(ctx context.Context, id uuid.UUID, newHash, newVersion string) error {
	const q = `
		UPDATE api_keys
		SET key_hash = $1, key_hash_version = $2
		WHERE id = $3 AND key_hash_version = 'v1' AND revoked_at IS NULL
	`
	if _, err := s.db.ExecContext(ctx, q, newHash, newVersion, id); err != nil {
		return fmt.Errorf("upgrade api key hash: %w", err)
	}
	return nil
}

// ListAPIKeys returns all keys for a specific user.
func (s *Store) ListAPIKeys(ctx context.Context, userID uuid.UUID) ([]domain.APIKey, error) {
	const q = `
		SELECT id, user_id, name, key_prefix, key_hash, key_hash_version, created_at, revoked_at
		FROM api_keys
		WHERE user_id = $1
		ORDER BY created_at DESC
	`
	rows, err := s.db.QueryContext(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()

	var out []domain.APIKey
	for rows.Next() {
		var k domain.APIKey
		if err := rows.Scan(&k.ID, &k.UserID, &k.Name, &k.KeyPrefix, &k.KeyHash, &k.KeyHashVersion, &k.CreatedAt, &k.RevokedAt); err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeAPIKey marks a key as revoked.
func (s *Store) RevokeAPIKey(ctx context.Context, userID, id uuid.UUID) error {
	const q = `
		UPDATE api_keys
		SET revoked_at = NOW()
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
	`
	res, err := s.db.ExecContext(ctx, q, id, userID)
	if err != nil {
		return fmt.Errorf("revoke api key: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("api key not found or already revoked")
	}
	return nil
}
