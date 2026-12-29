package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

func TestRevokeAPIKey_NotFound(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "apikey1@example.com")

	err := testStore.RevokeAPIKey(ctx, user.ID, uuid.New())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for non-existent key, got %v", err)
	}
}

func TestRevokeAPIKey_AlreadyRevoked(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	user := mustCreateUser(t, "apikey2@example.com")

	key, err := testStore.CreateAPIKey(
		ctx,
		user.ID,
		"CLI Key",
		"nuntix_live_12345678",
		"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2",
		"v2",
	)
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}

	if err := testStore.RevokeAPIKey(ctx, user.ID, key.ID); err != nil {
		t.Fatalf("first RevokeAPIKey: %v", err)
	}

	err = testStore.RevokeAPIKey(ctx, user.ID, key.ID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for already revoked key, got %v", err)
	}
}

func TestRevokeAPIKey_IDOR(t *testing.T) {
	cleanTables(t)
	ctx := context.Background()
	alice := mustCreateUser(t, "apikey3@example.com")
	bob := mustCreateUser(t, "apikey4@example.com")

	aliceKey, err := testStore.CreateAPIKey(
		ctx,
		alice.ID,
		"Alice Key",
		"nuntix_live_87654321",
		"b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3",
		"v2",
	)
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}

	err = testStore.RevokeAPIKey(ctx, bob.ID, aliceKey.ID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user revoke, got %v", err)
	}
}
