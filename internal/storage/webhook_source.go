package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	billingdomain "github.com/Carlos20052030/bookmarks-api/internal/billing/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/google/uuid"
)

const (
	webhookSourceIDBytes  = 16
	webhookSourceIDPrefix = "src_"
	webhookIngestPrefix   = "/in/"
)

// ErrWebhookSourceLimitReached is returned when a user tries to create a
// webhook source beyond their plan's MaxWebhooks quota.
var ErrWebhookSourceLimitReached = errors.New("webhook source limit reached")

func generateWebhookSourceID() (string, error) {
	b := make([]byte, webhookSourceIDBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate source_id: %w", err)
	}
	return webhookSourceIDPrefix + hex.EncodeToString(b), nil
}

// CreateWebhookSource atomically validates the user's plan quota and creates a
// new webhook source. Concurrent creations for the same user are serialized via
// SELECT ... FOR UPDATE on the user's row.
func (s *Store) CreateWebhookSource(ctx context.Context, userID uuid.UUID, name string) (domain.WebhookSource, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.WebhookSource{}, fmt.Errorf("begin create webhook source tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var planStr string
	err = tx.QueryRowContext(ctx, `SELECT plan FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&planStr)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.WebhookSource{}, ErrNotFound
		}
		return domain.WebhookSource{}, fmt.Errorf("lock user for webhook source creation: %w", err)
	}

	plan := billingdomain.ParsePlanOrDefault(planStr)
	quotas := billingdomain.QuotasFor(plan)

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_sources WHERE user_id = $1`, userID).Scan(&count); err != nil {
		return domain.WebhookSource{}, fmt.Errorf("count webhook sources: %w", err)
	}

	if !billingdomain.CanCreateWebhook(quotas, count) {
		return domain.WebhookSource{}, ErrWebhookSourceLimitReached
	}

	sourceID, err := generateWebhookSourceID()
	if err != nil {
		return domain.WebhookSource{}, err
	}

	const insertQuery = `
		INSERT INTO webhook_sources (user_id, source_id, name)
		VALUES ($1, $2, $3)
		RETURNING id, user_id, source_id, name, signing_secret_ciphertext IS NOT NULL AS has_secret, signing_secret_updated_at, created_at, updated_at
	`
	var src domain.WebhookSource
	var secretUpdatedAt sql.NullTime
	err = tx.QueryRowContext(ctx, insertQuery, userID, sourceID, name).Scan(
		&src.ID, &src.UserID, &src.SourceID, &src.Name, &src.HasSecret, &secretUpdatedAt, &src.CreatedAt, &src.UpdatedAt,
	)
	if err != nil {
		return domain.WebhookSource{}, fmt.Errorf("insert webhook source: %w", err)
	}
	if secretUpdatedAt.Valid {
		t := secretUpdatedAt.Time
		src.SecretUpdatedAt = &t
	}

	if err := tx.Commit(); err != nil {
		return domain.WebhookSource{}, fmt.Errorf("commit create webhook source tx: %w", err)
	}

	src.IngestPath = webhookIngestPrefix + src.SourceID
	return src, nil
}

// ListWebhookSources returns all webhook sources owned by userID ordered newest first.
// The returned slice is always non-nil.
func (s *Store) ListWebhookSources(ctx context.Context, userID uuid.UUID) ([]domain.WebhookSource, error) {
	const q = `
		SELECT id, user_id, source_id, name, signing_secret_ciphertext IS NOT NULL AS has_secret, signing_secret_updated_at, created_at, updated_at
		FROM webhook_sources
		WHERE user_id = $1
		ORDER BY created_at DESC, id DESC
	`
	rows, err := s.db.QueryContext(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("list webhook sources: %w", err)
	}
	defer rows.Close()

	out := make([]domain.WebhookSource, 0)
	for rows.Next() {
		var src domain.WebhookSource
		var secretUpdatedAt sql.NullTime
		if err := rows.Scan(&src.ID, &src.UserID, &src.SourceID, &src.Name, &src.HasSecret, &secretUpdatedAt, &src.CreatedAt, &src.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan webhook source: %w", err)
		}
		if secretUpdatedAt.Valid {
			t := secretUpdatedAt.Time
			src.SecretUpdatedAt = &t
		}
		src.IngestPath = webhookIngestPrefix + src.SourceID
		out = append(out, src)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate webhook sources: %w", err)
	}
	return out, nil
}

// UpdateWebhookSourceName renames a webhook source scoped to userID.
// Returns ErrNotFound if the source does not exist or belongs to another user.
func (s *Store) UpdateWebhookSourceName(ctx context.Context, id, userID uuid.UUID, name string) (domain.WebhookSource, error) {
	const q = `
		UPDATE webhook_sources
		SET name = $3, updated_at = NOW()
		WHERE id = $1 AND user_id = $2
		RETURNING id, user_id, source_id, name, signing_secret_ciphertext IS NOT NULL AS has_secret, signing_secret_updated_at, created_at, updated_at
	`
	var src domain.WebhookSource
	var secretUpdatedAt sql.NullTime
	err := s.db.QueryRowContext(ctx, q, id, userID, name).Scan(
		&src.ID, &src.UserID, &src.SourceID, &src.Name, &src.HasSecret, &secretUpdatedAt, &src.CreatedAt, &src.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.WebhookSource{}, ErrNotFound
		}
		return domain.WebhookSource{}, fmt.Errorf("update webhook source name: %w", err)
	}
	if secretUpdatedAt.Valid {
		t := secretUpdatedAt.Time
		src.SecretUpdatedAt = &t
	}
	src.IngestPath = webhookIngestPrefix + src.SourceID
	return src, nil
}

// SetWebhookSourceSecret stores an encrypted signing secret for a webhook source
// scoped to userID. Returns ErrNotFound if the source does not exist or belongs
// to another user.
func (s *Store) SetWebhookSourceSecret(ctx context.Context, id, userID string, ciphertext []byte, keyVersion int16) (time.Time, error) {
	const q = `
		UPDATE webhook_sources
		SET signing_secret_ciphertext = $3,
		    signing_secret_key_version = $4,
		    signing_secret_updated_at = NOW(),
		    updated_at = NOW()
		WHERE id = $1 AND user_id = $2
		RETURNING signing_secret_updated_at
	`
	var updatedAt time.Time
	err := s.db.QueryRowContext(ctx, q, id, userID, ciphertext, keyVersion).Scan(&updatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, ErrNotFound
		}
		return time.Time{}, fmt.Errorf("set webhook source secret: %w", err)
	}
	return updatedAt, nil
}

// ClearWebhookSourceSecret removes the signing secret from a webhook source
// scoped to userID. Returns ErrNotFound if the source does not exist or belongs
// to another user.
func (s *Store) ClearWebhookSourceSecret(ctx context.Context, id, userID string) error {
	const q = `
		UPDATE webhook_sources
		SET signing_secret_ciphertext = NULL,
		    signing_secret_key_version = NULL,
		    signing_secret_updated_at = NULL,
		    updated_at = NOW()
		WHERE id = $1 AND user_id = $2
	`
	res, err := s.db.ExecContext(ctx, q, id, userID)
	if err != nil {
		return fmt.Errorf("clear webhook source secret: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("clear webhook source secret rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteWebhookSource hard-deletes a webhook source scoped to userID.
// Returns ErrNotFound if the source does not exist or belongs to another user.
func (s *Store) DeleteWebhookSource(ctx context.Context, id, userID uuid.UUID) error {
	const q = `
		DELETE FROM webhook_sources
		WHERE id = $1 AND user_id = $2
	`
	res, err := s.db.ExecContext(ctx, q, id, userID)
	if err != nil {
		return fmt.Errorf("delete webhook source: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete webhook source rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
