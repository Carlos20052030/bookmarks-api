package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/google/uuid"
)

const bearerPrefix = "Bearer "

var userIDKey = &contextKey{name: "user-id"}

// Auth validates the Bearer access token in the Authorization header and
// stores the user ID in the request context. On any failure it replies 401
// with a stable JSON body and never calls the next handler.
func Auth(secret []byte, logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			header := r.Header.Get("Authorization")
			if !strings.HasPrefix(header, bearerPrefix) {
				writeAuthError(w)
				return
			}
			raw := strings.TrimPrefix(header, bearerPrefix)
			if raw == "" {
				writeAuthError(w)
				return
			}

			userID, err := auth.ParseAccessToken(raw, secret)
			if err != nil {
				writeAuthError(w)
				return
			}

			ctx := context.WithValue(r.Context(), userIDKey, userID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// AuthOrAPIKey validates either a Bearer access token (Authorization header)
// or an API Key (X-API-Key header). If X-API-Key is present, it takes
// precedence and JWT is NOT attempted. On any failure it replies 401
// with a stable JSON body and never calls the next handler.
func AuthOrAPIKey(secret []byte, store APIKeyStore, logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Check for X-API-Key header first - takes precedence
			apiKey := r.Header.Get(apiKeyHeader)
			if apiKey != "" {
				// Validate API key using the same logic as APIKeyAuth
				if !strings.HasPrefix(apiKey, "nuntix_live_") {
					writeAuthError(w)
					return
				}
				hexPart := strings.TrimPrefix(apiKey, "nuntix_live_")
				if len(hexPart) < 8 {
					writeAuthError(w)
					return
				}
				prefix := "nuntix_live_" + hexPart[:8]

				keys, err := store.GetAPIKeysByPrefix(r.Context(), prefix)
				if err != nil {
					writeAuthError(w)
					return
				}

				// Pre-hash the raw key with SHA-256 to match the stored bcrypt format
				shaHash := sha256.Sum256([]byte(apiKey))
				shaHex := hex.EncodeToString(shaHash[:])

				authenticated := false
				var matchedUserID uuid.UUID
				for _, key := range keys {
					if err := bcrypt.CompareHashAndPassword([]byte(key.KeyHash), []byte(shaHex)); err == nil {
						authenticated = true
						matchedUserID = key.UserID
						break
					}
				}

				if !authenticated {
					writeAuthError(w)
					return
				}

				ctx := context.WithValue(r.Context(), userIDKey, matchedUserID)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			// No X-API-Key header - fall back to JWT Bearer token
			header := r.Header.Get("Authorization")
			if !strings.HasPrefix(header, bearerPrefix) {
				writeAuthError(w)
				return
			}
			raw := strings.TrimPrefix(header, bearerPrefix)
			if raw == "" {
				writeAuthError(w)
				return
			}

			userID, err := auth.ParseAccessToken(raw, secret)
			if err != nil {
				writeAuthError(w)
				return
			}

			ctx := context.WithValue(r.Context(), userIDKey, userID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// UserIDFromContext returns the user ID stored by Auth, or uuid.Nil
// when the request is not authenticated.
func UserIDFromContext(ctx context.Context) uuid.UUID {
	if v, ok := ctx.Value(userIDKey).(uuid.UUID); ok {
		return v
	}
	return uuid.Nil
}

// writeAuthError emits a minimal JSON 401 without leaking whether the
// header was missing, malformed, or the token was simply invalid.
func writeAuthError(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
}

// WithUserID returns a context carrying the given user ID. Used by tests
// and by any code that needs to inject a principal without going through
// the Auth middleware.
func WithUserID(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, userIDKey, id)
}
