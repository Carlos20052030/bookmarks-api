package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
	"github.com/google/uuid"
)

func TestInsertOutboxEvent_PreservesIDUserIDOccurredAtAndData(t *testing.T) {
	cleanTables(t)

	ctx := context.Background()
	tx, err := testDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	wantID := uuid.NewString()
	wantUserID := uuid.NewString()
	wantOccurredAt := time.Date(2026, 10, 16, 10, 30, 0, 0, time.UTC)
	wantData := json.RawMessage(`["a",1,true]`)

	gotID, err := testStore.InsertOutboxEvent(ctx, tx, OutboxEventPayload{
		ID:         wantID,
		Type:       "webhook.stripe",
		UserID:     wantUserID,
		OccurredAt: wantOccurredAt,
		Data:       wantData,
	})
	if err != nil {
		t.Fatalf("InsertOutboxEvent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit tx: %v", err)
	}

	if gotID != wantID {
		t.Fatalf("returned ID = %q, want %q", gotID, wantID)
	}

	var rowID, eventType, payload string
	var attempts int
	var lastError sql.NullString
	var failedAt, publishedAt sql.NullTime
	err = testDB.QueryRowContext(ctx, `
		SELECT id, event_type, payload, attempts, last_error, failed_at, published_at
		FROM outbox_events
		WHERE id = $1
	`, gotID).Scan(&rowID, &eventType, &payload, &attempts, &lastError, &failedAt, &publishedAt)
	if err != nil {
		t.Fatalf("query outbox_events: %v", err)
	}

	if rowID != wantID {
		t.Errorf("row id = %q, want %q", rowID, wantID)
	}
	if eventType != "webhook.stripe" {
		t.Errorf("event_type = %q, want %q", eventType, "webhook.stripe")
	}
	if attempts != 0 {
		t.Errorf("attempts = %d, want 0", attempts)
	}
	if lastError.Valid {
		t.Errorf("last_error = %q, want NULL", lastError.String)
	}
	if failedAt.Valid {
		t.Errorf("failed_at = %v, want NULL", failedAt.Time)
	}
	if publishedAt.Valid {
		t.Errorf("published_at = %v, want NULL", publishedAt.Time)
	}

	var evt dispatcher.Event
	if err := json.Unmarshal([]byte(payload), &evt); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if evt.ID != wantID {
		t.Errorf("payload id = %q, want %q", evt.ID, wantID)
	}
	if evt.UserID != wantUserID {
		t.Errorf("payload user_id = %q, want %q", evt.UserID, wantUserID)
	}
	if !evt.OccurredAt.Equal(wantOccurredAt) {
		t.Errorf("payload occurred_at = %v, want %v", evt.OccurredAt, wantOccurredAt)
	}
	if string(evt.Data) != string(wantData) {
		t.Errorf("payload data = %s, want %s", string(evt.Data), string(wantData))
	}
}

func TestInsertOutboxEvent_DefaultsIDOccurredAtAndNullData(t *testing.T) {
	cleanTables(t)

	ctx := context.Background()
	tx, err := testDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	before := time.Now().UTC().Add(-time.Second)
	gotID, err := testStore.InsertOutboxEvent(ctx, tx, OutboxEventPayload{
		Type:   "webhook.empty",
		UserID: uuid.NewString(),
		Data:   json.RawMessage("null"),
	})
	if err != nil {
		t.Fatalf("InsertOutboxEvent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit tx: %v", err)
	}

	if _, err := uuid.Parse(gotID); err != nil {
		t.Fatalf("expected valid UUID event ID, got %q: %v", gotID, err)
	}

	var payload string
	if err := testDB.QueryRowContext(ctx, `SELECT payload FROM outbox_events WHERE id = $1`, gotID).Scan(&payload); err != nil {
		t.Fatalf("query payload: %v", err)
	}

	var evt dispatcher.Event
	if err := json.Unmarshal([]byte(payload), &evt); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if evt.ID != gotID {
		t.Errorf("payload id = %q, want %q", evt.ID, gotID)
	}
	if evt.OccurredAt.Before(before) {
		t.Errorf("payload occurred_at = %v, expected >= %v", evt.OccurredAt, before)
	}
	if string(evt.Data) != `{}` {
		t.Errorf("payload data = %s, want {}", string(evt.Data))
	}
}

func TestOutboxEventsMigration014IndexExists(t *testing.T) {
	var indexName string
	err := testDB.QueryRowContext(context.Background(), `
		SELECT indexname
		FROM pg_indexes
		WHERE tablename = 'outbox_events' AND indexname = 'idx_outbox_events_pending'
	`).Scan(&indexName)
	if err != nil {
		t.Fatalf("expected index idx_outbox_events_pending to exist: %v", err)
	}
}

func TestOutboxEventsMigration016NextAttemptAtAndIndex(t *testing.T) {
	ctx := context.Background()

	var isNullable string
	err := testDB.QueryRowContext(ctx, `
		SELECT is_nullable
		FROM information_schema.columns
		WHERE table_schema = current_schema()
		  AND table_name = 'outbox_events'
		  AND column_name = 'next_attempt_at'
	`).Scan(&isNullable)
	if err != nil {
		t.Fatalf("expected column outbox_events.next_attempt_at to exist: %v", err)
	}
	if isNullable != "NO" {
		t.Errorf("outbox_events.next_attempt_at is_nullable = %q, want %q", isNullable, "NO")
	}

	var indexDef string
	err = testDB.QueryRowContext(ctx, `
		SELECT indexdef
		FROM pg_indexes
		WHERE schemaname = current_schema()
		  AND tablename = 'outbox_events'
		  AND indexname = 'idx_outbox_events_pending'
	`).Scan(&indexDef)
	if err != nil {
		t.Fatalf("expected index idx_outbox_events_pending to exist: %v", err)
	}
	if !strings.Contains(indexDef, "next_attempt_at") || !strings.Contains(indexDef, "created_at") {
		t.Errorf("idx_outbox_events_pending definition = %q, want it to contain both next_attempt_at and created_at", indexDef)
	}
}
