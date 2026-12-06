package middleware

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/google/uuid"
)

var errNotFound = errors.New("not found")

// generateTestJWT creates a valid JWT for testing.
func generateTestJWT(t *testing.T, userID uuid.UUID) string {
	token, err := auth.IssueAccessToken(userID, authTestSecret)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	return token
}

// generateTestAPIKeyWithHash creates a valid API key with its bcrypt hash.
func generateTestAPIKeyWithHash() (rawKey, prefix, bcryptHash string) {
	rawKey, prefix = generateTestAPIKey()
	shaHash := sha256.Sum256([]byte(rawKey))
	shaHex := hex.EncodeToString(shaHash[:])
	hash, err := bcrypt.GenerateFromPassword([]byte(shaHex), bcrypt.DefaultCost)
	if err != nil {
		panic(err)
	}
	bcryptHash = string(hash)
	return
}

func newAuthOrAPIKeyMiddleware(store APIKeyStore) func(http.Handler) http.Handler {
	return AuthOrAPIKey(authTestSecret, store, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
}

func TestAuthOrAPIKey_ValidJWT(t *testing.T) {
	userID := uuid.New()
	token := generateTestJWT(t, userID)

	fakeStore := &fakeAPIKeyStore{}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen := UserIDFromContext(r.Context())
		if seen != userID {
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

func TestAuthOrAPIKey_ValidAPIKey(t *testing.T) {
	userID := uuid.New()
	rawKey, prefix, bcryptHash := generateTestAPIKeyWithHash()

	fakeStore := &fakeAPIKeyStore{
		getByPrefixKeys: []domain.APIKey{
			{
				ID:        uuid.New(),
				UserID:    userID,
				Name:      "Test Key",
				KeyPrefix: prefix,
				KeyHash:   bcryptHash,
			},
		},
	}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen := UserIDFromContext(r.Context())
		if seen != userID {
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
}

func TestAuthOrAPIKey_InvalidAPIKeyNoFallbackToJWT(t *testing.T) {
	userID := uuid.New()
	validToken := generateTestJWT(t, userID)

	// Store returns errNotFound for the invalid API key
	fakeStore := &fakeAPIKeyStore{
		getByPrefixErr: errNotFound,
	}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	// Send invalid API key AND valid JWT - should fail because X-API-Key is present but invalid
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
	// API key has correct prefix format but doesn't match any stored key
	fakeStore := &fakeAPIKeyStore{
		getByPrefixKeys: []domain.APIKey{}, // Empty - no matching keys
	}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	// Valid format API key but not in storage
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

	// API key doesn't have the correct prefix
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
	rawKey, prefix, bcryptHash := generateTestAPIKeyWithHash()

	fakeStore := &fakeAPIKeyStore{
		getByPrefixKeys: []domain.APIKey{
			{
				ID:        uuid.New(),
				UserID:    uuid.New(),
				Name:      "Revoked Key",
				KeyPrefix: prefix,
				KeyHash:   bcryptHash,
				RevokedAt: &now,
			},
		},
	}
	handler := newAuthOrAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", rawKey)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestAuthOrAPIKey_APIKeyPresentButInvalidJWTIgnored(t *testing.T) {
	// When X-API-Key is present (even if invalid), JWT should NOT be tried
	fakeStore := &fakeAPIKeyStore{
		getByPrefixErr: errNotFound,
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