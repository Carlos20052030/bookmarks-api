package portal

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"

	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/google/uuid"
	"github.com/stripe/stripe-go/v79"
	"github.com/stripe/stripe-go/v79/billingportal/session"
)

type Handler struct {
	db     *sql.DB
	logger *slog.Logger
}

func NewHandler(db *sql.DB) *Handler {
	return &Handler{
		db:     db,
		logger: slog.Default().With("component", "portal"),
	}
}

// writeError writes a JSON error response.
func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}

	var customerID sql.NullString
	err := h.db.QueryRowContext(r.Context(),
		"SELECT stripe_customer_id FROM users WHERE id = $1",
		userID,
	).Scan(&customerID)

	if err != nil {
		if err == sql.ErrNoRows {
			h.logger.Warn("user not found", "user_id", userID)
			writeError(w, http.StatusNotFound, "User not found")
			return
		}
		h.logger.Error("failed to query user", "error", err, "user_id", userID)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if !customerID.Valid {
		writeError(w, http.StatusBadRequest, "No active subscription found. Please upgrade first.")
		return
	}

	stripe.Key = os.Getenv("STRIPE_SECRET_KEY")

	sess, err := session.New(&stripe.BillingPortalSessionParams{
		Customer:  stripe.String(customerID.String),
		ReturnURL: stripe.String("https://nuntix.com.br/billing"),
	})
	if err != nil {
		h.logger.Error("failed to create portal session", "error", err, "customer_id", customerID.String)
		writeError(w, http.StatusBadGateway, "Failed to create portal session")
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"url": sess.URL,
	})
}