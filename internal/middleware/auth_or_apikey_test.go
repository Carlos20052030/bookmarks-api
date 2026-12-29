package middleware

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

func generateTestJWT(t *testing.T, userID uuid.UUID) string {
	t.Helper()
	token, err := auth.IssueAccessToken(userID, authTestSecret)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	return token
}

func newAuthOrAPIKeyMiddleware(store APIKeyStore) func(http.Handler) http.Handler {
	return AuthOrAPIKey(authTestSecret, testAPIKeyPepper, store, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
}

func TestAuthOrAPIKey_ValidJWT(t *testing.T) {
	userID := uuid.New()
	token := generateTestJWT(t, userID)

	fakeStore := &fakeAPIKeyStore{}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen := UserIDFromContext(r.Context()); seen != userID {
			t.Fatalf("userID = %v, want %v", seen, userID)
		}
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestAuthOrAPIKey_ValidV2APIKey(t *testing.T) {
	userID := uuid.New()
	rawKey, prefix, hmacHash := generateTestV2APIKey()

	fakeStore := &fakeAPIKeyStore{
		keys: []domain.APIKey{
			{
				ID:             uuid.New(),
				UserID:         userID,
				Name:           "V2 Key",
				KeyPrefix:      prefix,
				KeyHash:        hmacHash,
				KeyHashVersion: auth.APIKeyHashVersionV2,
			},
		},
	}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen := UserIDFromContext(r.Context()); seen != userID {
			t.Fatalf("userID = %v, want %v", seen, userID)
		}
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", rawKey)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if fakeStore.prefixCalls != 0 {
		t.Fatalf("prefixCalls = %d, want 0 for v2 key", fakeStore.prefixCalls)
	}
}

func TestAuthOrAPIKey_ValidV1APIKeyUpgradesToV2(t *testing.T) {
	userID := uuid.New()
	rawKey, prefix, bcryptHash := generateTestV1APIKey()

	fakeStore := &fakeAPIKeyStore{
		keys: []domain.APIKey{
			{
				ID:             uuid.New(),
				UserID:         userID,
				Name:           "Legacy Key",
				KeyPrefix:      prefix,
				KeyHash:        bcryptHash,
				KeyHashVersion: auth.APIKeyHashVersionV1,
			},
		},
	}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen := UserIDFromContext(r.Context()); seen != userID {
			t.Fatalf("userID = %v, want %v", seen, userID)
		}
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", rawKey)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if fakeStore.lastPrefix != prefix {
		t.Fatalf("store called with prefix %q, want %q", fakeStore.lastPrefix, prefix)
	}
	if fakeStore.upgradeCalls != 1 || fakeStore.keys[0].KeyHashVersion != auth.APIKeyHashVersionV2 {
		t.Fatalf("expected upgrade to v2, got calls=%d version=%q", fakeStore.upgradeCalls, fakeStore.keys[0].KeyHashVersion)
	}
}

func TestAuthOrAPIKey_InvalidAPIKeyNoFallbackToJWT(t *testing.T) {
	userID := uuid.New()
	validToken := generateTestJWT(t, userID)

	fakeStore := &fakeAPIKeyStore{
		getByHashErr:   storage.ErrNotFound,
		getByPrefixErr: storage.ErrNotFound,
	}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", "nuntix_live_invalidkey")
	req.Header.Set("Authorization", "Bearer "+validToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (invalid API key should not fallback to JWT)", rec.Code)
	}
}

func TestAuthOrAPIKey_InvalidAPIKeyWithValidPrefixFails(t *testing.T) {
	fakeStore := &fakeAPIKeyStore{}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	rawKey, _ := generateTestAPIKey()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", rawKey)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestAuthOrAPIKey_BothMissing(t *testing.T) {
	fakeStore := &fakeAPIKeyStore{}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestAuthOrAPIKey_MalformedAPIKeyFormat(t *testing.T) {
	fakeStore := &fakeAPIKeyStore{}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", "invalid-prefix-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestAuthOrAPIKey_ErrorShapeIsStable(t *testing.T) {
	fakeStore := &fakeAPIKeyStore{}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["error"] != "unauthorized" {
		t.Fatalf("error = %q, want unauthorized", body["error"])
	}
}

func TestAuthOrAPIKey_RevokedAPIKey(t *testing.T) {
	now := time.Now()
	v1Raw, v1Prefix, v1Hash := generateTestV1APIKey()
	v2Raw, v2Prefix, v2Hash := generateTestV2APIKey()

	fakeStore := &fakeAPIKeyStore{
		keys: []domain.APIKey{
			{ID: uuid.New(), UserID: uuid.New(), KeyPrefix: v1Prefix, KeyHash: v1Hash, KeyHashVersion: auth.APIKeyHashVersionV1, RevokedAt: &now},
			{ID: uuid.New(), UserID: uuid.New(), KeyPrefix: v2Prefix, KeyHash: v2Hash, KeyHashVersion: auth.APIKeyHashVersionV2, RevokedAt: &now},
		},
	}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	for _, raw := range []string{v1Raw, v2Raw} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-API-Key", raw)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	}
}

func TestAuthOrAPIKey_APIKeyPresentButInvalidJWTIgnored(t *testing.T) {
	fakeStore := &fakeAPIKeyStore{
		getByHashErr:   storage.ErrNotFound,
		getByPrefixErr: storage.ErrNotFound,
	}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", "nuntix_live_invalidkey")
	req.Header.Set("Authorization", "Bearer not-a-valid-jwt")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (invalid API key present should not fallback to JWT)", rec.Code)
	}
}
