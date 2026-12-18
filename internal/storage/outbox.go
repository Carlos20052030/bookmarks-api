package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// OutboxEventPayload is the shared payload structure for outbox events.
type OutboxEventPayload struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	UserID    string `json:"user_id"`
	OccurredAt string `json:"occurred_at"`
	Data      map[string]any `json:"data"`
}

// insertOutboxEvent marshals the event payload and inserts it into the
// outbox_events table within the given transaction.
func (s *Store) insertOutboxEvent(ctx context.Context, tx *sql.Tx, eventType string, userID uuid.UUID, data map[string]any) error {
	const q = `
		INSERT INTO outbox_events (id, event_type, payload, created_at)
		VALUES ($1, $2, $3, NOW())
	`
	eventID := uuid.NewString()
	evt := OutboxEventPayload{
		ID:        eventID,
		Type:      eventType,
		UserID:    userID.String(),
		OccurredAt: time.Now().UTC().Format(time.RFC3339),
		Data:      data,
	}
	payloadBytes, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("marshal outbox event payload: %w", err)
	}
	_, err = tx.ExecContext(ctx, q, eventID, eventType, string(payloadBytes))
	return err
}