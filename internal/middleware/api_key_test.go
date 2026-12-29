package middleware

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

var testAPIKeyPepper = []byte("test_api_key_pepper_with_at_least_32_bytes")

// fakeAPIKeyStore is a thread-safe test double mimicking the api_keys table behavior.
type fakeAPIKeyStore struct {
	mu                 sync.Mutex
	keys               []domain.APIKey
	getByHashErr       error
	getByPrefixErr     error
	upgradeErr         error
	prefixCalls        int
	upgradeCalls       int
	lastPrefix         string
	lastUpgradeID      uuid.UUID
	lastUpgradeHash    string
	lastUpgradeVersion string
}

func (f *fakeAPIKeyStore) GetAPIKeyByHash(_ context.Context, hash string) (domain.APIKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getByHashErr != nil {
		return domain.APIKey{}, f.getByHashErr
	}
	for _, k := range f.keys {
		if k.KeyHash == hash && k.KeyHashVersion == auth.APIKeyHashVersionV2 && k.RevokedAt == nil {
			return k, nil
		}
	}
	return domain.APIKey{}, storage.ErrNotFound
}

func (f *fakeAPIKeyStore) GetAPIKeysByPrefix(_ context.Context, prefix string) ([]domain.APIKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prefixCalls++
	f.lastPrefix = prefix
	if f.getByPrefixErr != nil {
		return nil, f.getByPrefixErr
	}
	var activeV1 []domain.APIKey
	for _, k := range f.keys {
		if k.KeyPrefix == prefix && k.KeyHashVersion == auth.APIKeyHashVersionV1 && k.RevokedAt == nil {
			activeV1 = append(activeV1, k)
		}
	}
	return activeV1, nil
}

func (f *fakeAPIKeyStore) UpgradeAPIKeyHash(_ context.Context, id uuid.UUID, newHash, newVersion string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upgradeCalls++
	f.lastUpgradeID = id
	f.lastUpgradeHash = newHash
	f.lastUpgradeVersion = newVersion
	if f.upgradeErr != nil {
		return f.upgradeErr
	}
	for i := range f.keys {
		if f.keys[i].ID == id && f.keys[i].KeyHashVersion == auth.APIKeyHashVersionV1 && f.keys[i].RevokedAt == nil {
			f.keys[i].KeyHash = newHash
			f.keys[i].KeyHashVersion = newVersion
			break
		}
	}
	return nil
}

var _ APIKeyStore = (*fakeAPIKeyStore)(nil)

func newAPIKeyMiddleware(store APIKeyStore) func(http.Handler) http.Handler {
	return APIKeyAuth(store, testAPIKeyPepper, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
}

func generateTestAPIKey() (rawKey, prefix string) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	hexSecret := hex.EncodeToString(b)
	rawKey = auth.APIKeyPrefix + hexSecret
	prefix = auth.APIKeyPrefix + hexSecret[:auth.APIKeyPrefixHexLen]
	return
}

func generateTestV1APIKey() (rawKey, prefix, bcryptHash string) {
	rawKey, prefix = generateTestAPIKey()
	sum := sha256.Sum256([]byte(rawKey))
	shaHex := hex.EncodeToString(sum[:])
	hash, err := bcrypt.GenerateFromPassword([]byte(shaHex), bcrypt.MinCost)
	if err != nil {
		panic(err)
	}
	return rawKey, prefix, string(hash)
}

func generateTestV2APIKey() (rawKey, prefix, hmacHash string) {
	rawKey, prefix, hmacHash, err := auth.GenerateAPIKey(testAPIKeyPepper)
	if err != nil {
		panic(err)
	}
	return rawKey, prefix, hmacHash
}

func TestAPIKeyAuth_ValidV2KeySkipsPrefixFallback(t *testing.T) {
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

	handler := newAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	if fakeStore.upgradeCalls != 0 {
		t.Fatalf("upgradeCalls = %d, want 0 for v2 key", fakeStore.upgradeCalls)
	}
}

func TestAPIKeyAuth_V1FallbackAndLazyMigration(t *testing.T) {
	userID := uuid.New()
	keyID := uuid.New()
	rawKey, prefix, bcryptHash := generateTestV1APIKey()
	wantHMAC := auth.ComputeAPIKeyHMAC(rawKey, testAPIKeyPepper)

	fakeStore := &fakeAPIKeyStore{
		keys: []domain.APIKey{
			{
				ID:             keyID,
				UserID:         userID,
				Name:           "Legacy Key",
				KeyPrefix:      prefix,
				KeyHash:        bcryptHash,
				KeyHashVersion: auth.APIKeyHashVersionV1,
			},
		},
	}

	handler := newAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen := UserIDFromContext(r.Context()); seen != userID {
			t.Fatalf("userID = %v, want %v", seen, userID)
		}
		w.WriteHeader(http.StatusOK)
	}))

	req1 := httptest.NewRequest(http.MethodGet, "/", nil)
	req1.Header.Set("X-API-Key", rawKey)
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)

	if rec1.Code != http.StatusOK {
		t.Fatalf("first status = %d, want 200", rec1.Code)
	}
	if fakeStore.upgradeCalls != 1 || fakeStore.lastUpgradeID != keyID ||
		fakeStore.lastUpgradeHash != wantHMAC || fakeStore.lastUpgradeVersion != auth.APIKeyHashVersionV2 {
		t.Fatalf("unexpected upgrade call: count=%d id=%v hash=%q ver=%q",
			fakeStore.upgradeCalls, fakeStore.lastUpgradeID, fakeStore.lastUpgradeHash, fakeStore.lastUpgradeVersion)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.Header.Set("X-API-Key", rawKey)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)

	if rec2.Code != http.StatusOK {
		t.Fatalf("second status = %d, want 200", rec2.Code)
	}
	if fakeStore.prefixCalls != 1 {
		t.Fatalf("prefixCalls = %d, want 1 after promotion", fakeStore.prefixCalls)
	}
	if fakeStore.upgradeCalls != 1 {
		t.Fatalf("upgradeCalls = %d, want 1 after promotion", fakeStore.upgradeCalls)
	}
}

func TestAPIKeyAuth_V1UpgradeFailureStillAuthenticates(t *testing.T) {
	userID := uuid.New()
	rawKey, prefix, bcryptHash := generateTestV1APIKey()

	fakeStore := &fakeAPIKeyStore{
		upgradeErr: errors.New("temporary db error"),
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

	handler := newAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", rawKey)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 even if lazy upgrade fails", rec.Code)
	}
}

func TestAPIKeyAuth_V1ConcurrentLazyMigration(t *testing.T) {
	userID := uuid.New()
	rawKey, prefix, bcryptHash := generateTestV1APIKey()

	fakeStore := &fakeAPIKeyStore{
		keys: []domain.APIKey{
			{
				ID:             uuid.New(),
				UserID:         userID,
				Name:           "Concurrent Legacy Key",
				KeyPrefix:      prefix,
				KeyHash:        bcryptHash,
				KeyHashVersion: auth.APIKeyHashVersionV1,
			},
		},
	}

	handler := newAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("X-API-Key", rawKey)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent status = %d, want 200", rec.Code)
			}
		}()
	}
	wg.Wait()

	fakeStore.mu.Lock()
	gotVer := fakeStore.keys[0].KeyHashVersion
	fakeStore.mu.Unlock()
	if gotVer != auth.APIKeyHashVersionV2 {
		t.Fatalf("key_hash_version = %q, want v2", gotVer)
	}
}

func TestAPIKeyAuth_MissingEmptyInvalidAndRevoked(t *testing.T) {
	now := time.Now()
	v1Raw, v1Prefix, v1Hash := generateTestV1APIKey()
	v2Raw, v2Prefix, v2Hash := generateTestV2APIKey()

	fakeStore := &fakeAPIKeyStore{
		keys: []domain.APIKey{
			{ID: uuid.New(), UserID: uuid.New(), KeyPrefix: v1Prefix, KeyHash: v1Hash, KeyHashVersion: auth.APIKeyHashVersionV1, RevokedAt: &now},
			{ID: uuid.New(), UserID: uuid.New(), KeyPrefix: v2Prefix, KeyHash: v2Hash, KeyHashVersion: auth.APIKeyHashVersionV2, RevokedAt: &now},
		},
	}
	handler := newAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be called")
	}))

	cases := []struct {
		name string
		key  string
	}{
		{"missing", ""},
		{"invalid", "nuntix_live_invalidkey"},
		{"revoked v1", v1Raw},
		{"revoked v2", v2Raw},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.key != "" {
				req.Header.Set("X-API-Key", tc.key)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
		})
	}
}

func TestAPIKeyAuth_ErrorShapeIsStable(t *testing.T) {
	fakeStore := &fakeAPIKeyStore{}
	handler := newAPIKeyMiddleware(fakeStore)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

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
