package storage

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

var sourceIDPattern = regexp.MustCompile(`^src_[0-9a-f]{32}$`)

func setUserPlan(t *testing.T, userID uuid.UUID, plan string) {
	t.Helper()
	if _, err := testDB.ExecContext(context.Background(), `UPDATE users SET plan = $2 WHERE id = $1`, userID, plan); err != nil {
		t.Fatalf("set user plan: %v", err)
	}
}

func TestCreateWebhookSource_Success(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "ws-create@example.com")

	src, err := testStore.CreateWebhookSource(ctx, user.ID, "Stripe Prod")
	if err != nil {
		t.Fatalf("CreateWebhookSource: %v", err)
	}
	if src.ID == uuid.Nil {
		t.Fatal("expected non-nil ID")
	}
	if src.UserID != user.ID {
		t.Fatalf("UserID = %v, want %v", src.UserID, user.ID)
	}
	if !sourceIDPattern.MatchString(src.SourceID) {
		t.Fatalf("SourceID = %q, want match %s", src.SourceID, sourceIDPattern.String())
	}
	if src.Name != "Stripe Prod" {
		t.Fatalf("Name = %q, want %q", src.Name, "Stripe Prod")
	}
	wantIngestPath := "/in/" + src.SourceID
	if src.IngestPath != wantIngestPath {
		t.Fatalf("IngestPath = %q, want %q", src.IngestPath, wantIngestPath)
	}
	if src.CreatedAt.IsZero() || src.UpdatedAt.IsZero() {
		t.Fatalf("expected non-zero timestamps, got created_at=%v updated_at=%v", src.CreatedAt, src.UpdatedAt)
	}

	resolvedUserID, err := testStore.ResolveUserIDBySourceID(ctx, src.SourceID)
	if err != nil {
		t.Fatalf("ResolveUserIDBySourceID: %v", err)
	}
	if resolvedUserID != user.ID {
		t.Fatalf("resolved userID = %v, want %v", resolvedUserID, user.ID)
	}
}

func TestCreateWebhookSource_UserNotFound(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()

	_, err := testStore.CreateWebhookSource(ctx, uuid.New(), "Orphan")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestListWebhookSources_EmptyReturnsNonNilSlice(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "ws-empty@example.com")

	got, err := testStore.ListWebhookSources(ctx, user.ID)
	if err != nil {
		t.Fatalf("ListWebhookSources: %v", err)
	}
	if got == nil {
		t.Fatal("expected non-nil empty slice, got nil")
	}
	if len(got) != 0 {
		t.Fatalf("len = %d, want 0", len(got))
	}
}

func TestListWebhookSources_OrderedAndTenantIsolated(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	alice := mustCreateUser(t, "ws-alice@example.com")
	bob := mustCreateUser(t, "ws-bob@example.com")

	first, err := testStore.CreateWebhookSource(ctx, alice.ID, "First")
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	second, err := testStore.CreateWebhookSource(ctx, alice.ID, "Second")
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	if _, err := testStore.CreateWebhookSource(ctx, bob.ID, "Bob Source"); err != nil {
		t.Fatalf("create bob source: %v", err)
	}

	got, err := testStore.ListWebhookSources(ctx, alice.ID)
	if err != nil {
		t.Fatalf("ListWebhookSources: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].ID != second.ID || got[1].ID != first.ID {
		t.Fatalf("unexpected order: got [%s, %s], want [%s, %s]", got[0].Name, got[1].Name, second.Name, first.Name)
	}
	for _, s := range got {
		if s.IngestPath != "/in/"+s.SourceID {
			t.Fatalf("IngestPath = %q, want %q", s.IngestPath, "/in/"+s.SourceID)
		}
	}
}

func TestUpdateWebhookSourceName_Success(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "ws-update@example.com")

	created, err := testStore.CreateWebhookSource(ctx, user.ID, "Old Name")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	time.Sleep(5 * time.Millisecond)

	updated, err := testStore.UpdateWebhookSourceName(ctx, created.ID, user.ID, "New Name")
	if err != nil {
		t.Fatalf("UpdateWebhookSourceName: %v", err)
	}
	if updated.ID != created.ID {
		t.Fatalf("ID = %v, want %v", updated.ID, created.ID)
	}
	if updated.SourceID != created.SourceID {
		t.Fatalf("SourceID = %q, want %q", updated.SourceID, created.SourceID)
	}
	if updated.Name != "New Name" {
		t.Fatalf("Name = %q, want %q", updated.Name, "New Name")
	}
	if updated.IngestPath != "/in/"+created.SourceID {
		t.Fatalf("IngestPath = %q, want %q", updated.IngestPath, "/in/"+created.SourceID)
	}
	if !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("expected UpdatedAt (%v) to advance after CreatedAt/initial UpdatedAt (%v)", updated.UpdatedAt, created.UpdatedAt)
	}
}

func TestUpdateWebhookSourceName_NotFoundAndIDOR(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	alice := mustCreateUser(t, "ws-upd-alice@example.com")
	bob := mustCreateUser(t, "ws-upd-bob@example.com")

	aliceSrc, err := testStore.CreateWebhookSource(ctx, alice.ID, "Alice Original")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := testStore.UpdateWebhookSourceName(ctx, uuid.New(), alice.ID, "Missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing ID: expected ErrNotFound, got %v", err)
	}
	if _, err := testStore.UpdateWebhookSourceName(ctx, aliceSrc.ID, bob.ID, "Hijacked"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user update: expected ErrNotFound, got %v", err)
	}

	sources, err := testStore.ListWebhookSources(ctx, alice.ID)
	if err != nil {
		t.Fatalf("ListWebhookSources: %v", err)
	}
	if len(sources) != 1 || sources[0].Name != "Alice Original" {
		t.Fatalf("alice source was modified: %+v", sources)
	}
}

func TestDeleteWebhookSource_Success(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "ws-del@example.com")

	src, err := testStore.CreateWebhookSource(ctx, user.ID, "To Delete")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := testStore.DeleteWebhookSource(ctx, src.ID, user.ID); err != nil {
		t.Fatalf("DeleteWebhookSource: %v", err)
	}

	if _, err := testStore.ResolveUserIDBySourceID(ctx, src.SourceID); !errors.Is(err, ErrSourceIDNotFound) {
		t.Fatalf("expected ErrSourceIDNotFound after delete, got %v", err)
	}

	sources, err := testStore.ListWebhookSources(ctx, user.ID)
	if err != nil {
		t.Fatalf("ListWebhookSources: %v", err)
	}
	if len(sources) != 0 {
		t.Fatalf("expected 0 sources after delete, got %d", len(sources))
	}
}

func TestDeleteWebhookSource_NotFoundAndIDOR(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	alice := mustCreateUser(t, "ws-del-alice@example.com")
	bob := mustCreateUser(t, "ws-del-bob@example.com")

	aliceSrc, err := testStore.CreateWebhookSource(ctx, alice.ID, "Alice Keep")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := testStore.DeleteWebhookSource(ctx, uuid.New(), alice.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing ID: expected ErrNotFound, got %v", err)
	}
	if err := testStore.DeleteWebhookSource(ctx, aliceSrc.ID, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user delete: expected ErrNotFound, got %v", err)
	}

	resolvedUserID, err := testStore.ResolveUserIDBySourceID(ctx, aliceSrc.SourceID)
	if err != nil || resolvedUserID != alice.ID {
		t.Fatalf("alice source should still resolve: userID=%v err=%v", resolvedUserID, err)
	}
}

func TestCreateWebhookSource_FreePlanLimit(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "ws-free@example.com")

	for i := 0; i < 3; i++ {
		if _, err := testStore.CreateWebhookSource(ctx, user.ID, "Free Source"); err != nil {
			t.Fatalf("create #%d failed: %v", i+1, err)
		}
	}

	_, err := testStore.CreateWebhookSource(ctx, user.ID, "Fourth Source")
	if !errors.Is(err, ErrWebhookSourceLimitReached) {
		t.Fatalf("4th source on free plan: expected ErrWebhookSourceLimitReached, got %v", err)
	}
}

func TestCreateWebhookSource_ProPlanAllowsBeyondFreeLimit(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "ws-pro@example.com")
	setUserPlan(t, user.ID, "pro")

	for i := 0; i < 4; i++ {
		if _, err := testStore.CreateWebhookSource(ctx, user.ID, "Pro Source"); err != nil {
			t.Fatalf("pro create #%d failed: %v", i+1, err)
		}
	}
}

func TestCreateWebhookSource_DeleteFreesQuotaSlot(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "ws-free-slot@example.com")

	var firstID uuid.UUID
	for i := 0; i < 3; i++ {
		src, err := testStore.CreateWebhookSource(ctx, user.ID, "Slot Source")
		if err != nil {
			t.Fatalf("create #%d failed: %v", i+1, err)
		}
		if i == 0 {
			firstID = src.ID
		}
	}

	if _, err := testStore.CreateWebhookSource(ctx, user.ID, "Blocked"); !errors.Is(err, ErrWebhookSourceLimitReached) {
		t.Fatalf("expected ErrWebhookSourceLimitReached before delete, got %v", err)
	}

	if err := testStore.DeleteWebhookSource(ctx, firstID, user.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if _, err := testStore.CreateWebhookSource(ctx, user.ID, "Reclaimed Slot"); err != nil {
		t.Fatalf("expected create to succeed after delete, got %v", err)
	}
}

func TestCreateWebhookSource_ConcurrentFreePlanLimit(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "ws-concurrent@example.com")

	for i := 0; i < 2; i++ {
		if _, err := testStore.CreateWebhookSource(ctx, user.ID, "Pre-existing"); err != nil {
			t.Fatalf("seed create #%d: %v", i+1, err)
		}
	}

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := testStore.CreateWebhookSource(ctx, user.ID, "Contender")
			results <- err
		}()
	}

	close(start)
	wg.Wait()
	close(results)

	var successes, limitErrors int
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrWebhookSourceLimitReached):
			limitErrors++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}

	if successes != 1 || limitErrors != 1 {
		t.Fatalf("got successes=%d limitErrors=%d, want 1 and 1", successes, limitErrors)
	}

	sources, err := testStore.ListWebhookSources(ctx, user.ID)
	if err != nil {
		t.Fatalf("ListWebhookSources: %v", err)
	}
	if len(sources) != 3 {
		t.Fatalf("final source count = %d, want 3", len(sources))
	}
}
