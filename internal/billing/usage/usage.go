package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/billing/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/quota"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/google/uuid"
)

// WebhookCounter defines the interface for counting user webhooks.
// Implementations can fetch the real count from an external service or
// return a stored value.
type WebhookCounter interface {
	CountUserWebhooks(ctx context.Context, userID string) (int, error)
}

// QuotaServiceInterface defines the interface for quota checking
type QuotaServiceInterface interface {
	GetCurrentUsage(userID string) quota.UserUsage
}

// DBInterface defines the interface for database operations
type DBInterface interface {
	GetUserBillingInfo(ctx context.Context, userID string) (domain.Plan, domain.SubscriptionStatus, sql.NullTime, bool, int, error)
}

// UsageResponse represents the JSON response for the usage endpoint
type UsageResponse struct {
	Plan                string     `json:"plan"`
	PeriodEnd           string     `json:"period_end"`
	SubscriptionEndsAt  string     `json:"subscription_ends_at"`
	CancelAtPeriodEnd   bool       `json:"cancel_at_period_end"`
	Requests            UsageLimit `json:"requests"`
	Webhooks            UsageLimit `json:"webhooks"`
}

// UsageLimit represents a quota limit with used and limit values
type UsageLimit struct {
	Used  int `json:"used"`
	Limit int `json:"limit"`
}

type Handler struct {
	quotaSvc       QuotaServiceInterface
	db             DBInterface
	logger         *slog.Logger
	webhookCounter WebhookCounter
}

func NewHandler(quotaSvc QuotaServiceInterface, db DBInterface) *Handler {
	return &Handler{
		quotaSvc:       quotaSvc,
		db:             db,
		logger:         slog.Default().With("component", "usage-api"),
		webhookCounter: nil,
	}
}

// WithWebhookCounter sets the WebhookCounter on the Handler.
// If not set, the handler falls back to the stored webhook count from the database.
func (h *Handler) WithWebhookCounter(wc WebhookCounter) {
	h.webhookCounter = wc
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Método não permitido", http.StatusMethodNotAllowed)
		return
	}

	// Get user ID from context (set by auth middleware)
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		http.Error(w, "Não autorizado", http.StatusUnauthorized)
		return
	}

	// Get user billing info from database (webhook count as fallback)
	plan, _, periodEnd, cancelAtPeriodEnd, webhookCount, err := h.db.GetUserBillingInfo(r.Context(), userID.String())
	if err != nil {
		h.logger.Error("failed to get user billing info", "error", err, "user_id", userID)
		http.Error(w, "Erro interno do servidor", http.StatusInternalServerError)
		return
	}

	// Get current usage from quota service
	usage := h.quotaSvc.GetCurrentUsage(userID.String())

	// Get plan quotas
	quotas := domain.QuotasFor(plan)

	// Try to get the real webhook count from the dispatcher (internal service)
	// Fall back to the stored value only if there's an error (logging Warn)
	var realWebhookCount int
	if h.webhookCounter != nil {
		count, err := h.webhookCounter.CountUserWebhooks(r.Context(), userID.String())
		if err != nil {
			h.logger.Warn("failed to get real webhook count from dispatcher, using stored value", "error", err, "user_id", userID)
			realWebhookCount = webhookCount
		} else {
			realWebhookCount = count
		}
	} else {
		realWebhookCount = webhookCount
	}

	// Build response
	resp := UsageResponse{
		Plan:               plan.String(),
		PeriodEnd:          formatPeriodEnd(periodEnd),
		SubscriptionEndsAt: formatPeriodEnd(periodEnd),
		CancelAtPeriodEnd:  cancelAtPeriodEnd,
		Requests: UsageLimit{
			Used:  usage.RequestCount,
			Limit: quotas.MaxRequestsPerPeriod,
		},
		Webhooks: UsageLimit{
			Used:  realWebhookCount,
			Limit: quotas.MaxWebhooks,
		},
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func formatPeriodEnd(periodEnd sql.NullTime) string {
	if periodEnd.Valid {
		return periodEnd.Time.Format(time.RFC3339)
	}
	return ""
}