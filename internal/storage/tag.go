package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/google/uuid"
)

const outboxTagCreated = "tag.created"
const outboxTagDeleted = "tag.deleted"

// CreateTag inserts a new tag for the user. Returns ErrTagNameTaken when
// the user already has a tag with the same name.
// The mutation and outbox insert happen within the same transaction.
// If tx is provided, it is used; if nil, a new transaction is opened internally.
func (s *Store) CreateTag(ctx context.Context, tx *sql.Tx, userID uuid.UUID, name string) (domain.Tag, error) {
	const q = `
		INSERT INTO tags (user_id, name)
		VALUES ($1, $2)
		RETURNING id, user_id, name, created_at
	`
	var tag domain.Tag
	newTx := false
	if tx == nil {
		var err error
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			return domain.Tag{}, fmt.Errorf("begin transaction: %w", err)
		}
		newTx = true
		defer tx.Rollback()
	}

	err := tx.QueryRowContext(ctx, q, userID, name).Scan(
		&tag.ID, &tag.UserID, &tag.Name, &tag.CreatedAt,
	)
	if err != nil {
		if newTx {
			tx.Rollback()
		}
		if isUniqueViolation(err) {
			return domain.Tag{}, ErrTagNameTaken
		}
		return domain.Tag{}, fmt.Errorf("create tag: %w", err)
	}

	// Record event in outbox within the same transaction.
	if err := s.insertTagRecordEvent(ctx, tx, tag.ID, userID, outboxTagCreated); err != nil {
		if newTx {
			tx.Rollback()
		}
		return domain.Tag{}, fmt.Errorf("record tag created event: %w", err)
	}

	if newTx {
		if err := tx.Commit(); err != nil {
			return domain.Tag{}, fmt.Errorf("commit transaction: %w", err)
		}
	}
	return tag, nil
}

// insertTagRecordEvent inserts an outbox event for tag create/delete operations.
func (s *Store) insertTagRecordEvent(ctx context.Context, tx *sql.Tx, tagID uuid.UUID, userID uuid.UUID, eventType string) error {
	const q = `
		INSERT INTO outbox_events (id, event_type, payload, created_at)
		VALUES ($1, $2, $3, NOW())
	`
	eventID := uuid.NewString()
	// Include tag data in the payload as expected by the webhook-dispatcher.
	// The payload contains a "data" map with the tag ID.
	payload := fmt.Sprintf(`{"data":{"id":"%s"}}`, tagID)
	_, err := tx.ExecContext(ctx, q, eventID, eventType, payload)
	return err
}

// ListTags returns all tags owned by the user, ordered by name.
func (s *Store) ListTags(ctx context.Context, userID uuid.UUID) ([]domain.Tag, error) {
	const q = `
		SELECT id, user_id, name, created_at
		FROM tags
		WHERE user_id = $1
		ORDER BY name ASC
	`
	rows, err := s.db.QueryContext(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	defer rows.Close()

	var out []domain.Tag
	for rows.Next() {
		var tag domain.Tag
		if err := rows.Scan(&tag.ID, &tag.UserID, &tag.Name, &tag.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan tag: %w", err)
		}
		out = append(out, tag)
	}
	return out, rows.Err()
}

// GetTagByID returns the tag with the given ID, scoped to the user.
// Returns ErrNotFound when the tag does not exist or belongs to another user.
func (s *Store) GetTagByID(ctx context.Context, userID, id uuid.UUID) (domain.Tag, error) {
	const q = `
		SELECT id, user_id, name, created_at
		FROM tags
		WHERE id = $1 AND user_id = $2
	`
	var tag domain.Tag
	err := s.db.QueryRowContext(ctx, q, id, userID).Scan(
		&tag.ID, &tag.UserID, &tag.Name, &tag.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Tag{}, ErrNotFound
		}
		return domain.Tag{}, fmt.Errorf("get tag: %w", err)
	}
	return tag, nil
}

// DeleteTag removes a tag owned by the user.
// Returns ErrNotFound if no matching row was deleted.
// The mutation and outbox insert happen within the same transaction.
// If tx is provided, it is used; if nil, a new transaction is opened internally.
func (s *Store) DeleteTag(ctx context.Context, tx *sql.Tx, userID, id uuid.UUID) error {
	const q = `DELETE FROM tags WHERE id = $1 AND user_id = $2`
	var res sql.Result
	var err error
	newTx := false
	if tx == nil {
		var beginErr error
		tx, beginErr = s.db.BeginTx(ctx, nil)
		if beginErr != nil {
			return fmt.Errorf("begin transaction: %w", beginErr)
		}
		newTx = true
		defer tx.Rollback()
	}

	res, err = tx.ExecContext(ctx, q, id, userID)
	if err != nil {
		return fmt.Errorf("delete tag: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete tag rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}

	// Record event in outbox within the same transaction.
	if err := s.insertTagRecordEvent(ctx, tx, id, userID, outboxTagDeleted); err != nil {
		return fmt.Errorf("record tag deleted event: %w", err)
	}

	if newTx {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit transaction: %w", err)
		}
	}
	return nil
}