package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
)

func TestCreateBookmark_Success(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "bm1@example.com")

	b, err := testStore.CreateBookmark(ctx, nil, user.ID, "https://example.com", "Example")
	if err != nil {
		t.Fatalf("CreateBookmark: %v", err)
	}
	if b.ID == uuid.Nil {
		t.Fatal("bookmark ID is nil")
	}
	if b.UserID != user.ID {
		t.Fatalf("UserID = %v, want %v", b.UserID, user.ID)
	}
	if b.URL != "https://example.com" {
		t.Fatalf("URL = %q", b.URL)
	}
}

func TestGetBookmarkByID_Found(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "bm2@example.com")
	created, _ := testStore.CreateBookmark(ctx, nil, user.ID, "https://a.com", "A")

	got, err := testStore.GetBookmarkByID(ctx, user.ID, created.ID)
	if err != nil {
		t.Fatalf("GetBookmarkByID: %v", err)
	}
	if got.ID != created.ID {
		t.Fatal("IDs differ")
	}
}

func TestGetBookmarkByID_NotFound(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "bm3@example.com")

	_, err := testStore.GetBookmarkByID(ctx, user.ID, uuid.New())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// TestGetBookmarkByID_IDOR is the ownership test: user B must not be able
// to read user A's bookmark by guessing its ID.
func TestGetBookmarkByID_IDOR(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	alice := mustCreateUser(t, "alice@example.com")
	bob := mustCreateUser(t, "bob@example.com")

	aliceBookmark, _ := testStore.CreateBookmark(ctx, nil, alice.ID, "https://alice.com", "Alice")

	_, err := testStore.GetBookmarkByID(ctx, bob.ID, aliceBookmark.ID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user access, got %v", err)
	}
}

func TestListBookmarks_OnlyOwn(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	alice := mustCreateUser(t, "alice2@example.com")
	bob := mustCreateUser(t, "bob2@example.com")

	_, _ = testStore.CreateBookmark(ctx, nil, alice.ID, "https://a1.com", "")
	_, _ = testStore.CreateBookmark(ctx, nil, alice.ID, "https://a2.com", "")
	_, _ = testStore.CreateBookmark(ctx, nil, bob.ID, "https://b1.com", "")

	got, err := testStore.ListBookmarks(ctx, alice.ID, 10, 0, uuid.Nil)
	if err != nil {
		t.Fatalf("ListBookmarks: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 (alice only)", len(got))
	}
}

func TestListBookmarks_Pagination(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "bm4@example.com")

	for i := 0; i < 5; i++ {
		_, _ = testStore.CreateBookmark(ctx, nil, user.ID, "https://a.com", "")
	}

	page1, _ := testStore.ListBookmarks(ctx, user.ID, 2, 0, uuid.Nil)
	page2, _ := testStore.ListBookmarks(ctx, user.ID, 2, 2, uuid.Nil)
	if len(page1) != 2 || len(page2) != 2 {
		t.Fatalf("pagination wrong: page1=%d page2=%d", len(page1), len(page2))
	}
	if page1[0].ID == page2[0].ID {
		t.Fatal("pages overlap")
	}
}

func TestUpdateBookmark_Success(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "bm5@example.com")
	created, _ := testStore.CreateBookmark(ctx, nil, user.ID, "https://old.com", "Old")

	updated, err := testStore.UpdateBookmark(ctx, nil, user.ID, created.ID, "https://new.com", "New")
	if err != nil {
		t.Fatalf("UpdateBookmark: %v", err)
	}
	if updated.URL != "https://new.com" || updated.Title != "New" {
		t.Fatalf("update did not apply: %+v", updated)
	}
}

func TestUpdateBookmark_IDOR(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	alice := mustCreateUser(t, "alice3@example.com")
	bob := mustCreateUser(t, "bob3@example.com")
	aliceBookmark, _ := testStore.CreateBookmark(ctx, nil, alice.ID, "https://a.com", "A")

	_, err := testStore.UpdateBookmark(ctx, nil, bob.ID, aliceBookmark.ID, "https://hacked.com", "Hacked")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user update, got %v", err)
	}
}

func TestDeleteBookmark_Success(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "bm6@example.com")
	created, _ := testStore.CreateBookmark(ctx, nil, user.ID, "https://a.com", "")

	if err := testStore.DeleteBookmark(ctx, nil, user.ID, created.ID); err != nil {
		t.Fatalf("DeleteBookmark: %v", err)
	}
	if _, err := testStore.GetBookmarkByID(ctx, user.ID, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestDeleteBookmark_IDOR(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	alice := mustCreateUser(t, "alice4@example.com")
	bob := mustCreateUser(t, "bob4@example.com")
	aliceBookmark, _ := testStore.CreateBookmark(ctx, nil, alice.ID, "https://a.com", "")

	err := testStore.DeleteBookmark(ctx, nil, bob.ID, aliceBookmark.ID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user delete, got %v", err)
	}
	// Alice's bookmark must still exist.
	if _, err := testStore.GetBookmarkByID(ctx, alice.ID, aliceBookmark.ID); err != nil {
		t.Fatalf("alice's bookmark was deleted: %v", err)
	}
}

func TestCreateBookmark_WithNilTx_AtomicallyWritesBookmarkAndOutbox(t *testing.T) {
	cleanTables(t)

	// Ensure outbox_events is clean before the test to avoid reading
	// residual rows from previous test executions.
	_, err := testDB.ExecContext(context.Background(),
		`DELETE FROM outbox_events`)
	if err != nil {
		t.Fatalf("clean outbox_events: %v", err)
	}

	ctx := context.Background()
	user := mustCreateUser(t, "bm7@example.com")

	b, err := testStore.CreateBookmark(ctx, nil, user.ID, "https://example.com", "Example")
	if err != nil {
		t.Fatalf("CreateBookmark: %v", err)
	}
	if b.ID == uuid.Nil {
		t.Fatal("bookmark ID is nil")
	}
	if b.UserID != user.ID {
		t.Fatalf("UserID = %v, want %v", b.UserID, user.ID)
	}
	if b.URL != "https://example.com" {
		t.Fatalf("URL = %q", b.URL)
	}

	// Verify the outbox event was inserted atomically.
	events, err := testDB.QueryContext(ctx, `
		SELECT id, event_type, payload, created_at
		FROM outbox_events
		WHERE event_type = $1
	`, OutboxBookmarkCreated)
	if err != nil {
		t.Fatalf("query outbox_events: %v", err)
	}
	defer events.Close()
	if !events.Next() {
		t.Fatal("expected 1 outbox event for bookmark.created, got 0")
	}
	var id, eventType, payload, createdAtString string
	if err := events.Scan(&id, &eventType, &payload, &createdAtString); err != nil {
		t.Fatalf("scan outbox event: %v", err)
	}
	if eventType != OutboxBookmarkCreated {
		t.Fatalf("expected event_type %q, got %q", OutboxBookmarkCreated, eventType)
	}
	// Payload should contain the bookmark ID.
	if !strings.Contains(payload, `"id":"`+b.ID.String()+`"`) {
		t.Fatalf("expected payload to contain bookmark ID %q, got %q", b.ID.String(), payload)
	}
	if events.Next() {
		t.Fatal("expected exactly 1 outbox event, got more than 1")
	}

	// Also verify the bookmark exists.
	got, err := testStore.GetBookmarkByID(ctx, user.ID, b.ID)
	if err != nil {
		t.Fatalf("GetBookmarkByID after create: %v", err)
	}
	if got.ID != b.ID {
		t.Fatalf("ID mismatch: got %v, want %v", got.ID, b.ID)
	}
	if got.URL != b.URL {
		t.Fatalf("URL mismatch: got %q, want %q", got.URL, b.URL)
	}
	if got.Title != "Example" {
		t.Fatalf("Title mismatch: got %q, want %q", got.Title, "Example")
	}
}

func TestDeleteBookmark_OutboxEventPayload(t *testing.T) {
	cleanTables(t)

	ctx := context.Background()
	user := mustCreateUser(t, "bm-test@example.com")
	created, err := testStore.CreateBookmark(ctx, nil, user.ID, "https://example.com", "Test")
	if err != nil {
		t.Fatalf("CreateBookmark: %v", err)
	}

	// Delete the bookmark and verify it succeeds.
	if err := testStore.DeleteBookmark(ctx, nil, user.ID, created.ID); err != nil {
		t.Fatalf("DeleteBookmark: %v", err)
	}

	// Query the outbox event for bookmark.deleted.
	events, err := testDB.QueryContext(ctx, `
		SELECT id, event_type, payload, created_at
		FROM outbox_events
		WHERE event_type = $1
	`, OutboxBookmarkDeleted)
	if err != nil {
		t.Fatalf("query outbox_events: %v", err)
	}
	defer events.Close()
	if !events.Next() {
		t.Fatal("expected 1 outbox event for bookmark.deleted, got 0")
	}
	var id, eventType, payload, createdAtString string
	if err := events.Scan(&id, &eventType, &payload, &createdAtString); err != nil {
		t.Fatalf("scan outbox event: %v", err)
	}
	if eventType != OutboxBookmarkDeleted {
		t.Fatalf("expected event_type %q, got %q", OutboxBookmarkDeleted, eventType)
	}

	// Unmarshal the payload into dispatcher.Event and verify fields.
	var evt dispatcher.Event
	if err := json.Unmarshal([]byte(payload), &evt); err != nil {
		t.Fatalf("unmarshal dispatcher event: %v", err)
	}
	if evt.ID == "" {
		t.Fatal("expected dispatcher.Event.ID to be non-empty")
	}
	if evt.Type == "" {
		t.Fatal("expected dispatcher.Event.Type to be non-empty")
	}
	if evt.UserID == "" {
		t.Fatal("expected dispatcher.Event.UserID to be non-empty")
	}
	if evt.OccurredAt.IsZero() {
		t.Fatal("expected dispatcher.Event.OccurredAt to be non-empty")
	}
}
