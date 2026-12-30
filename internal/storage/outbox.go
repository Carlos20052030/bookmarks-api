package storage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// OutboxEventPayload is the shared payload structure stored in outbox_events.
type OutboxEventPayload struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	UserID     string          `json:"user_id"`
	OccurredAt time.Time       `json:"occurred_at"`
	Data       json.RawMessage `json:"data"`
}

func normalizeOutboxData(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("{}")
	}
	return raw
}

// InsertOutboxEvent marshals evt and inserts a row into outbox_events within tx.
// When evt.ID is empty, a new UUID is generated; when evt.OccurredAt is zero,
// time.Now().UTC() is used; when evt.Data is empty or null, it is normalized to {}.
// Returns the exact event ID persisted in both outbox_events.id and payload.id.
func (s *Store) InsertOutboxEvent(ctx context.Context, tx *sql.Tx, evt OutboxEventPayload) (string, error) {
	const q = `
		INSERT INTO outbox_events (id, event_type, payload, created_at)
		VALUES ($1, $2, $3, NOW())
	`
	if evt.ID == "" {
		evt.ID = uuid.NewString()
	}
	if evt.OccurredAt.IsZero() {
		evt.OccurredAt = time.Now().UTC()
	}
	evt.Data = normalizeOutboxData(evt.Data)

	payloadBytes, err := json.Marshal(evt)
	if err != nil {
		return "", fmt.Errorf("marshal outbox event payload: %w", err)
	}
	if _, err := tx.ExecContext(ctx, q, evt.ID, evt.Type, string(payloadBytes)); err != nil {
		return "", fmt.Errorf("insert outbox event: %w", err)
	}
	return evt.ID, nil
}

// insertOutboxEvent is the internal helper used by bookmark and tag repositories
// to persist map-based domain events inside an existing transaction.
func (s *Store) insertOutboxEvent(ctx context.Context, tx *sql.Tx, eventType string, userID uuid.UUID, data map[string]any) error {
	var rawData json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return fmt.Errorf("marshal outbox event data: %w", err)
		}
		rawData = b
	}
	_, err := s.InsertOutboxEvent(ctx, tx, OutboxEventPayload{
		Type:   eventType,
		UserID: userID.String(),
		Data:   rawData,
	})
	return err
}
