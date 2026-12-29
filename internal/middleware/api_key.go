package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

const apiKeyHeader = "X-API-Key"

// APIKeyStore defines the interface needed by API Key authentication middlewares.
type APIKeyStore interface {
	GetAPIKeyByHash(ctx context.Context, hash string) (domain.APIKey, error)
	GetAPIKeysByPrefix(ctx context.Context, prefix string) ([]domain.APIKey, error)
	UpgradeAPIKeyHash(ctx context.Context, id uuid.UUID, newHash, newVersion string) error
}

// APIKeyAuth validates the API Key in the X-API-Key header and
// stores the user ID in the request context. On any failure it replies 401
// with a stable JSON body and never calls the next handler.
func APIKeyAuth(store APIKeyStore, pepper []byte, logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw := r.Header.Get(apiKeyHeader)
			if raw == "" {
				writeAuthError(w)
				return
			}

			userID, ok := authenticateAPIKey(r.Context(), store, pepper, logger, raw)
			if !ok {
				writeAuthError(w)
				return
			}

			ctx := context.WithValue(r.Context(), userIDKey, userID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// authenticateAPIKey checks v2 HMAC-SHA256 first, falling back to v1 prefix+bcrypt
// with synchronous, idempotent lazy migration to v2 on success.
func authenticateAPIKey(ctx context.Context, store APIKeyStore, pepper []byte, logger *slog.Logger, raw string) (uuid.UUID, bool) {
	if len(pepper) == 0 {
		if logger != nil {
			logger.Error("api key pepper is not configured")
		}
		return uuid.Nil, false
	}

	prefix, ok := auth.ExtractAPIKeyPrefix(raw)
	if !ok {
		return uuid.Nil, false
	}

	// 1. Fast path: exact v2 HMAC-SHA256 lookup + constant-time verification.
	hmacHash := auth.ComputeAPIKeyHMAC(raw, pepper)
	v2Key, err := store.GetAPIKeyByHash(ctx, hmacHash)
	if err == nil {
		if v2Key.RevokedAt == nil &&
			v2Key.KeyHashVersion == auth.APIKeyHashVersionV2 &&
			auth.VerifyAPIKeyHMAC(raw, v2Key.KeyHash, pepper) {
			return v2Key.UserID, true
		}
		return uuid.Nil, false
	}
	if !errors.Is(err, storage.ErrNotFound) {
		if logger != nil {
			logger.Error("lookup v2 api key failed", "err", err)
		}
		return uuid.Nil, false
	}

	// 2. Fallback path: legacy v1 prefix lookup + SHA-256/bcrypt verification.
	keys, err := store.GetAPIKeysByPrefix(ctx, prefix)
	if err != nil {
		if logger != nil && !errors.Is(err, storage.ErrNotFound) {
			logger.Error("lookup v1 api keys by prefix failed", "err", err)
		}
		return uuid.Nil, false
	}

	for _, key := range keys {
		if key.RevokedAt != nil || key.KeyHashVersion != auth.APIKeyHashVersionV1 {
			continue
		}
		if auth.VerifyLegacyAPIKey(raw, key.KeyHash) {
			if err := store.UpgradeAPIKeyHash(ctx, key.ID, hmacHash, auth.APIKeyHashVersionV2); err != nil {
				if logger != nil {
					logger.Warn("lazy api key upgrade failed", "key_id", key.ID, "err", err)
				}
			} else if logger != nil {
				logger.Info("api key upgraded to v2", "key_id", key.ID)
			}
			return key.UserID, true
		}
	}

	return uuid.Nil, false
}
