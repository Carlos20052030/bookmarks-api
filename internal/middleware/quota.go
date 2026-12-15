package middleware

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/Carlos20052030/bookmarks-api/internal/billing/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/quota"
	"github.com/google/uuid"
)

// billingInfoGetter is a minimal interface for retrieving user billing plan info.
// This local interface enables easy mocking in unit tests.
type billingInfoGetter interface {
	GetUserBillingInfo(ctx context.Context, userID string) (domain.Plan, error)
}

// billingInfoFunc is a func type that satisfies billingInfoGetter interface
// by implementing the GetUserBillingInfo method.
type BillingInfoFunc func(ctx context.Context, userID string) (domain.Plan, error)

// GetUserBillingInfo method for BillingInfoFunc - required for Go 1.27 interface compliance
func (f BillingInfoFunc) GetUserBillingInfo(ctx context.Context, userID string) (domain.Plan, error) {
	return f(ctx, userID)
}

// EnforceRequestQuota is a middleware that enforces request quotas per user plan.
// It extracts the user ID from context, retrieves their plan, and checks if they
// can deliver the request based on their plan's quota limits.
// If the quota is exceeded, it responds with 429 Too Many Requests.
func EnforceRequestQuota(quotaSvc quota.QuotaService, provider billingInfoGetter) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID := UserIDFromContext(r.Context())

			// Skip if userID is uuid.Nil (not authenticated)
			if userID == uuid.Nil {
				next.ServeHTTP(w, r)
				return
			}

			// Get user's plan from billing info
			plan, err := provider.GetUserBillingInfo(r.Context(), userID.String())
			if err != nil {
				slog.Warn("failed to get user billing info", "error", err, "user_id", userID)
				// Leave the request to proceed to not degrade availability
				next.ServeHTTP(w, r)
				return
			}

			// Check if user can deliver the request
			allowed, err := quotaSvc.CanDeliverRequest(userID.String(), plan, 0)
			if err != nil {
				slog.Error("quota check error", "error", err, "user_id", userID)
				next.ServeHTTP(w, r)
				return
			}

			if !allowed {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":    "quota_exceeded",
					"message":  "Limite de requisições do plano atingido",
				})
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}