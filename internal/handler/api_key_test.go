package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

// fakeAPIKeyStore is a hand-written test double for APIKeyStore.
type fakeAPIKeyStore struct {
	createErr error
	listErr   error
	revokeErr error
	revokedID uuid.UUID
	keys      map[uuid.UUID]bool // true = active, false = revoked
}

func (f *fakeAPIKeyStore) CreateAPIKey(_ context.Context, userID uuid.UUID, name, keyPrefix, keyHash, hashVersion string) (domain.APIKey, error) {
	if f.createErr != nil {
		return domain.APIKey{}, f.createErr
	}
	return domain.APIKey{
		ID:             uuid.New(),
		UserID:         userID,
		Name:           name,
		KeyPrefix:      keyPrefix,
		KeyHash:        keyHash,
		KeyHashVersion: hashVersion,
	}, nil
}

func (f *fakeAPIKeyStore) ListAPIKeys(_ context.Context, _ uuid.UUID) ([]domain.APIKey, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return nil, nil
}

func (f *fakeAPIKeyStore) RevokeAPIKey(_ context.Context, _, id uuid.UUID) error {
	f.revokedID = id
	if f.revokeErr != nil {
		return f.revokeErr
	}
	if f.keys != nil {
		active, exists := f.keys[id]
		if !exists || !active {
			return storage.ErrNotFound
		}
		f.keys[id] = false
	}
	return nil
}

func revokeAPIKeyRequest(t *testing.T, h *APIKeyHandler, userID uuid.UUID, idStr string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/api-keys/"+idStr, nil)
	req.SetPathValue("id", idStr)
	if userID != uuid.Nil {
		req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	}
	rec := httptest.NewRecorder()
	h.Revoke(rec, req)
	return rec
}

func TestAPIKeyRevoke_Success(t *testing.T) {
	keyID := uuid.New()
	fs := &fakeAPIKeyStore{keys: map[uuid.UUID]bool{keyID: true}}
	h := NewAPIKeyHandler(fs, []byte("test-pepper"))

	rec := revokeAPIKeyRequest(t, h, uuid.New(), keyID.String())

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if fs.revokedID != keyID {
		t.Fatalf("revokedID = %v, want %v", fs.revokedID, keyID)
	}
}

func TestAPIKeyRevoke_NotFound(t *testing.T) {
	fs := &fakeAPIKeyStore{revokeErr: storage.ErrNotFound}
	h := NewAPIKeyHandler(fs, []byte("test-pepper"))

	rec := revokeAPIKeyRequest(t, h, uuid.New(), uuid.New().String())

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	assertErrorCode(t, rec, "not_found")
}

func TestAPIKeyRevoke_WrappedNotFound(t *testing.T) {
	fs := &fakeAPIKeyStore{revokeErr: fmt.Errorf("revoke api key: %w", storage.ErrNotFound)}
	h := NewAPIKeyHandler(fs, []byte("test-pepper"))

	rec := revokeAPIKeyRequest(t, h, uuid.New(), uuid.New().String())

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	assertErrorCode(t, rec, "not_found")
}

func TestAPIKeyRevoke_AlreadyRevoked(t *testing.T) {
	keyID := uuid.New()
	userID := uuid.New()
	fs := &fakeAPIKeyStore{keys: map[uuid.UUID]bool{keyID: true}}
	h := NewAPIKeyHandler(fs, []byte("test-pepper"))

	first := revokeAPIKeyRequest(t, h, userID, keyID.String())
	if first.Code != http.StatusNoContent {
		t.Fatalf("first status = %d, want 204", first.Code)
	}

	second := revokeAPIKeyRequest(t, h, userID, keyID.String())
	if second.Code != http.StatusNotFound {
		t.Fatalf("second status = %d, want 404", second.Code)
	}
	assertErrorCode(t, second, "not_found")
}

func TestAPIKeyRevoke_StoreFailure(t *testing.T) {
	fs := &fakeAPIKeyStore{revokeErr: errors.New("db down")}
	h := NewAPIKeyHandler(fs, []byte("test-pepper"))

	rec := revokeAPIKeyRequest(t, h, uuid.New(), uuid.New().String())

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	assertErrorCode(t, rec, "internal_error")
}
