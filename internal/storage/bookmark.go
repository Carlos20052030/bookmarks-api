package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/google/uuid"
)

const outboxBookmarkCreated = "bookmark.created"

// OutboxEvent represents an event that would be inserted into outbox_events.
type OutboxEvent struct {
	ID        string `json:"id"`
	EventType string `json:"event_type"`
	Payload   string `json:"payload"`
	CreatedAt string `json:"created_at"`
}

// OutboxEventTypes are the event types used in outbox_events table.
const (
	OutboxBookmarkCreated    = "bookmark.created"
	OutboxBookmarkUpdated    = "bookmark.updated"
	OutboxBookmarkDeleted    = "bookmark.deleted"
	OutboxBookmarkTagAdded   = "bookmark.tag.added"
	OutboxBookmarkTagRemoved = "bookmark.tag.removed"
)

// CreateBookmark inserts a new bookmark for the given user and records an
// event in the outbox within the same transaction.
// If tx is provided, it is used for both the mutation and the outbox insert.
// If tx is nil, a new transaction is opened internally, the mutation and
// outbox insert are executed within it, and it is committed before returning.
func (s *Store) CreateBookmark(ctx context.Context, tx *sql.Tx, userID uuid.UUID, url, title string) (domain.Bookmark, error) {
	const q = `
		INSERT INTO bookmarks (user_id, url, title)
		VALUES ($1, $2, $3)
		RETURNING id, user_id, url, title, created_at, updated_at
	`
	var b domain.Bookmark
	newTx := false
	if tx == nil {
		var err error
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			return domain.Bookmark{}, fmt.Errorf("begin transaction: %w", err)
		}
		newTx = true
		defer tx.Rollback()
	}

	err := tx.QueryRowContext(ctx, q, userID, url, title).Scan(
		&b.ID, &b.UserID, &b.URL, &b.Title, &b.CreatedAt, &b.UpdatedAt,
	)
	if err != nil {
		return domain.Bookmark{}, fmt.Errorf("create bookmark: %w", err)
	}

	// Record event in outbox within the same transaction.
	if err := s.createBookmarkEvent(ctx, tx, b.ID, userID, b.URL, b.Title); err != nil {
		return domain.Bookmark{}, fmt.Errorf("record bookmark created event: %w", err)
	}

	if newTx {
		if err := tx.Commit(); err != nil {
			return domain.Bookmark{}, fmt.Errorf("commit transaction: %w", err)
		}
	}
	return b, nil
}

// createBookmarkEvent inserts an outbox event for a bookmark creation.
func (s *Store) createBookmarkEvent(ctx context.Context, tx *sql.Tx, bookmarkID uuid.UUID, userID uuid.UUID, url, title string) error {
	const q = `
		INSERT INTO outbox_events (id, event_type, payload, created_at)
		VALUES ($1, $2, $3, NOW())
	`
	eventID := uuid.NewString()
	// Include bookmark data in the payload as expected by the webhook-dispatcher.
	// The payload contains a "data" map with the bookmark details.
	payload := fmt.Sprintf(`{"data":{"id":"%s","url":"%s","title":"%s"}}`, bookmarkID, url, title)
	_, err := tx.ExecContext(ctx, q, eventID, outboxBookmarkCreated, payload)
	return err
}

// GetBookmarkByID returns the bookmark with the given ID, scoped to the user. Returns ErrNotFound if the row does not exist or belongs to
// another user — the two cases are intentionally indistinguishable.
func (s *Store) GetBookmarkByID(ctx context.Context, userID, id uuid.UUID) (domain.Bookmark, error) {
	const q = `
		SELECT id, user_id, url, title, created_at, updated_at
		FROM bookmarks
		WHERE id = $1 AND user_id = $2
	`
	var b domain.Bookmark
	err := s.db.QueryRowContext(ctx, q, id, userID).Scan(
		&b.ID, &b.UserID, &b.URL, &b.Title, &b.CreatedAt, &b.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Bookmark{}, ErrNotFound
		}
		return domain.Bookmark{}, fmt.Errorf("get bookmark: %w", err)
	}
	return b, nil
}

// ListBookmarks returns the user's bookmarks ordered by created_at DESC.
// limit and offset implement pagination. When tagID is not uuid.Nil the
// result is filtered to bookmarks that carry that tag.
func (s *Store) ListBookmarks(ctx context.Context, userID uuid.UUID, limit, offset int, tagID uuid.UUID) ([]domain.Bookmark, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if tagID == uuid.Nil {
		const q = `
			SELECT id, user_id, url, title, created_at, updated_at
			FROM bookmarks
			WHERE user_id = $1
			ORDER BY created_at DESC
			LIMIT $2 OFFSET $3
		`
		rows, err = s.db.QueryContext(ctx, q, userID, limit, offset)
	} else {
		const q = `
			SELECT b.id, b.user_id, b.url, b.title, b.created_at, b.updated_at
			FROM bookmarks b
			JOIN bookmark_tags bt ON bt.bookmark_id = b.id
			WHERE b.user_id = $1 AND bt.tag_id = $2
			ORDER BY b.created_at DESC
			LIMIT $3 OFFSET $4
		`
		rows, err = s.db.QueryContext(ctx, q, userID, tagID, limit, offset)
	}
	if err != nil {
		return nil, fmt.Errorf("list bookmarks: %w", err)
	}
	defer rows.Close()

	var out []domain.Bookmark
	for rows.Next() {
		var b domain.Bookmark
		if err := rows.Scan(&b.ID, &b.UserID, &b.URL, &b.Title, &b.CreatedAt, &b.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan bookmark: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// UpdateBookmark updates url and title for a bookmark owned by the user.
// Returns ErrNotFound if no matching row was updated.
// The mutation and outbox insert happen within the same transaction.
// If tx is provided, it is used; if nil, a new transaction is opened internally.
func (s *Store) UpdateBookmark(ctx context.Context, tx *sql.Tx, userID, id uuid.UUID, url, title string) (domain.Bookmark, error) {
	const q = `
		UPDATE bookmarks
		SET url = $1, title = $2, updated_at = NOW()
		WHERE id = $3 AND user_id = $4
		RETURNING id, user_id, url, title, created_at, updated_at
	`
	var b domain.Bookmark
	newTx := false
	if tx == nil {
		var err error
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			return domain.Bookmark{}, fmt.Errorf("begin transaction: %w", err)
		}
		newTx = true
		defer tx.Rollback()
	}

	err := tx.QueryRowContext(ctx, q, url, title, id, userID).Scan(
		&b.ID, &b.UserID, &b.URL, &b.Title, &b.CreatedAt, &b.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Bookmark{}, ErrNotFound
		}
		return domain.Bookmark{}, fmt.Errorf("update bookmark: %w", err)
	}

	// Record event in outbox within the same transaction.
	if err := s.createBookmarkEvent(ctx, tx, b.ID, userID, b.URL, b.Title); err != nil {
		return domain.Bookmark{}, fmt.Errorf("record bookmark updated event: %w", err)
	}

	if newTx {
		if err := tx.Commit(); err != nil {
			return domain.Bookmark{}, fmt.Errorf("commit transaction: %w", err)
		}
	}
	return b, nil
}

// DeleteBookmark removes a bookmark owned by the user.
// Returns ErrNotFound if no matching row was deleted.
// The mutation and outbox insert happen within the same transaction.
// If tx is provided, it is used; if nil, a new transaction is opened internally.
func (s *Store) DeleteBookmark(ctx context.Context, tx *sql.Tx, userID, id uuid.UUID) error {
	const q = `DELETE FROM bookmarks WHERE id = $1 AND user_id = $2`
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
		return fmt.Errorf("delete bookmark: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete bookmark rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}

	// Record event in outbox within the same transaction.
	// Use OutboxBookmarkDeleted event type instead of createBookmarkEvent
	// which uses outboxBookmarkCreated.
	const deleteEventType = "bookmark.deleted"
	eventID := uuid.NewString()
	payload := fmt.Sprintf(`{"data":{"id":"%s","url":"%s","title":"%s"}}`, id, "", "")
	_, err = tx.ExecContext(ctx, `
		INSERT INTO outbox_events (id, event_type, payload, created_at)
		VALUES ($1, $2, $3, NOW())
	`, eventID, deleteEventType, payload)
	if err != nil {
		return fmt.Errorf("record bookmark deleted event: %w", err)
	}

	if newTx {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit transaction: %w", err)
		}
	}
	return nil
}
