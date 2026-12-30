package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
)

var (
	// ErrNotFound is returned when a query expects one row and finds none.
	ErrNotFound = errors.New("not found")

	// ErrEmailTaken is returned when inserting a user with an email that
	// already exists. Detected via the Postgres unique-violation code.
	ErrEmailTaken = errors.New("email already taken")

	// ErrTagNameTaken is returned when inserting a tag with a name that
	// already exists for the user. Detected via the Postgres unique-violation code.
	ErrTagNameTaken = errors.New("tag name already taken")

	// ErrSourceIDNotFound is returned when a source_id is not mapped to any user.
	ErrSourceIDNotFound = errors.New("source_id not found")
)

// Store wraps a database connection and exposes typed operations.
// All methods take a context for cancellation.
type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// DB returns the underlying database connection.
func (s *Store) DB() *sql.DB {
	return s.db
}

// ResolveUserIDBySourceID looks up the user_id associated with the given source_id.
// The source_id is typically a path parameter from a webhook relay URL.
// It searches the webhook_sources table for a matching source_id and returns the
// corresponding user_id. If no mapping exists, it returns ErrSourceIDNotFound.
func (s *Store) ResolveUserIDBySourceID(ctx context.Context, sourceID string) (uuid.UUID, error) {
	var userID uuid.UUID
	err := s.db.QueryRowContext(ctx, `
		SELECT user_id FROM webhook_sources WHERE source_id = $1
	`, sourceID).Scan(&userID)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return uuid.UUID{}, ErrSourceIDNotFound
		}
		slog.Error("storage: failed to resolve user_id by source_id", "source_id", sourceID, "err", err)
		return uuid.UUID{}, fmt.Errorf("resolve user_id by source_id: %w", err)
	}

	return userID, nil
}
