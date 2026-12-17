package webhook

import (
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/billing/domain"
	"github.com/stripe/stripe-go/v79"
	"github.com/stripe/stripe-go/v79/subscription"
	"github.com/stripe/stripe-go/v79/webhook"
)

// WebhookStore defines the storage operations needed by the webhook handler.
// This interface allows using different database implementations (PostgreSQL for production, SQLite for tests).
type WebhookStore interface {
	// IsEventProcessed checks if an event has already been processed.
	IsEventProcessed(eventID string) (bool, error)
	// RecordEvent records an event in the audit log.
	RecordEvent(event stripe.Event, success bool) error
	// IsEventOutOfOrder checks if an incoming event is older than the latest
	// already-processed event for the same customer.
	IsEventOutOfOrder(customerID string, eventCreatedAt time.Time) (bool, error)
	// UpdateUserPlan updates the user's plan and subscription status.
	UpdateUserPlan(userID string, plan, subscriptionStatus, stripeCustomerID string, periodEnd time.Time) (int64, error)
	// UpdateUserSubscriptionStatus updates the user's subscription status, period end, and cancel_at_period_end.
	UpdateUserSubscriptionStatus(customerID, subscriptionStatus string, periodEnd time.Time, cancelAtPeriodEnd bool) error
	// UpdateUserSubscriptionStatusOnly updates only the subscription status.
	UpdateUserSubscriptionStatusOnly(customerID, subscriptionStatus string) error
	// UpdateUserToFree updates the user to free plan and cancels subscription.
	UpdateUserToFree(customerID string) error
	// UpdateUserToCanceled updates the user's subscription status to canceled.
	UpdateUserToCanceled(customerID string) error
}

// PostgresStore implements WebhookStore for PostgreSQL.
type PostgresStore struct {
	db *sql.DB
}

func NewPostgresStore(db *sql.DB) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) IsEventProcessed(eventID string) (bool, error) {
	var exists bool
	err := s.db.QueryRow(
		"SELECT EXISTS(SELECT 1 FROM stripe_events WHERE event_id = $1)",
		eventID,
	).Scan(&exists)
	return exists, err
}

func (s *PostgresStore) RecordEvent(event stripe.Event, success bool) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}

	eventCreatedAt := time.Unix(event.Created, 0)

	_, err = s.db.Exec(
		`INSERT INTO stripe_events (event_id, event_type, payload_json, event_created_at, processed_at, success)
		 VALUES ($1, $2, $3, $4, NOW(), $5)
		 ON CONFLICT (event_id) DO NOTHING`,
		event.ID, event.Type, payload, eventCreatedAt, success,
	)
	return err
}

func (s *PostgresStore) IsEventOutOfOrder(customerID string, eventCreatedAt time.Time) (bool, error) {
	var latestCreatedAt sql.NullTime
	err := s.db.QueryRow(`
		SELECT MAX(event_created_at)
		FROM stripe_events
		WHERE payload_json->'data'->'object'->>'customer' = $1
		  AND event_created_at IS NOT NULL
		  AND success = true
	`, customerID).Scan(&latestCreatedAt)

	if err != nil {
		return false, err
	}

	if !latestCreatedAt.Valid {
		return false, nil
	}

	return eventCreatedAt.Before(latestCreatedAt.Time), nil
}

func (s *PostgresStore) UpdateUserPlan(userID, plan, subscriptionStatus, stripeCustomerID string, periodEnd time.Time) (int64, error) {
	result, err := s.db.Exec(
		`UPDATE users
		 SET plan = $1, subscription_status = $2, stripe_customer_id = $3, current_period_end = $4
		 WHERE id = $5`,
		plan, subscriptionStatus, stripeCustomerID, periodEnd, userID,
	)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s *PostgresStore) UpdateUserSubscriptionStatus(customerID, subscriptionStatus string, periodEnd time.Time, cancelAtPeriodEnd bool) error {
	_, err := s.db.Exec(
		`UPDATE users
		 SET subscription_status = $1, current_period_end = $2, cancel_at_period_end = $3
		 WHERE stripe_customer_id = $4`,
		subscriptionStatus, periodEnd, cancelAtPeriodEnd, customerID,
	)
	return err
}

func (s *PostgresStore) UpdateUserSubscriptionStatusOnly(customerID, subscriptionStatus string) error {
	_, err := s.db.Exec(
		`UPDATE users
		 SET subscription_status = $1
		 WHERE stripe_customer_id = $2`,
		subscriptionStatus, customerID,
	)
	return err
}

func (s *PostgresStore) UpdateUserToFree(customerID string) error {
	_, err := s.db.Exec(
		`UPDATE users
		 SET plan = $1, subscription_status = $2, current_period_end = NULL
		 WHERE stripe_customer_id = $3`,
		domain.PlanFree.String(), domain.SubscriptionStatusCanceled.String(), customerID,
	)
	return err
}

func (s *PostgresStore) UpdateUserToCanceled(customerID string) error {
	_, err := s.db.Exec(
		`UPDATE users
		 SET subscription_status = $1
		 WHERE stripe_customer_id = $2`,
		domain.SubscriptionStatusCanceled.String(), customerID,
	)
	return err
}

type Handler struct {
	store     WebhookStore
	secret    string
	logger    *slog.Logger
}

func NewHandler(db *sql.DB) *Handler {
	secret := os.Getenv("STRIPE_WEBHOOK_SECRET")
	if secret == "" {
		slog.Warn("STRIPE_WEBHOOK_SECRET not set, webhook verification will fail")
	}
	return &Handler{
		store:     NewPostgresStore(db),
		secret:    secret,
		logger:    slog.Default().With("component", "stripe-webhook"),
	}
}

// NewHandlerWithStore creates a handler with a custom store (useful for testing).
func NewHandlerWithStore(store WebhookStore) *Handler {
	secret := os.Getenv("STRIPE_WEBHOOK_SECRET")
	if secret == "" {
		slog.Warn("STRIPE_WEBHOOK_SECRET not set, webhook verification will fail")
	}
	return &Handler{
		store:  store,
		secret: secret,
		logger: slog.Default().With("component", "stripe-webhook"),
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

	// Read raw body for Stripe signature verification
	// Must use io.ReadAll to get the exact bytes Stripe signed
	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.logger.Error("failed to read body", "error", err)
		writeError(w, http.StatusBadRequest, "Failed to read request body")
		return
	}

	// Verify Stripe signature
	sigHeader := r.Header.Get("Stripe-Signature")
	if sigHeader == "" {
		h.logger.Warn("missing Stripe-Signature header")
		writeError(w, http.StatusBadRequest, "Missing Stripe-Signature header")
		return
	}

	event, err := webhook.ConstructEventWithOptions(body, sigHeader, h.secret, webhook.ConstructEventOptions{
		IgnoreAPIVersionMismatch: true,
	})
	if err != nil {
		h.logger.Warn("invalid Stripe signature", "error", err)
		writeError(w, http.StatusBadRequest, "Invalid signature")
		return
	}

	// Idempotency check - see if event already processed
	if h.store != nil {
		processed, err := h.store.IsEventProcessed(event.ID)
		if err != nil {
			h.logger.Error("failed to check event idempotency", "error", err, "event_id", event.ID)
			writeError(w, http.StatusInternalServerError, "Internal error")
			return
		}
		if processed {
			h.logger.Info("duplicate event, skipping", "event_id", event.ID, "type", event.Type)
			w.WriteHeader(http.StatusOK)
			return
		}
	}

	// Process event based on type
	var processErr error
	switch event.Type {
	case "checkout.session.completed":
		processErr = h.handleCheckoutSessionCompleted(event)
	case "invoice.payment_succeeded":
		processErr = h.handleInvoicePaymentSucceeded(event)
	case "invoice.payment_failed":
		processErr = h.handleInvoicePaymentFailed(event)
	case "customer.subscription.deleted":
		processErr = h.handleCustomerSubscriptionDeleted(event)
	case "customer.subscription.updated":
		processErr = h.handleCustomerSubscriptionUpdated(event)
	default:
		h.logger.Info("unhandled event type", "type", event.Type)
	}

	// Record event in audit log
	if h.store != nil {
		if err := h.store.RecordEvent(event, processErr == nil); err != nil {
			h.logger.Error("failed to record event", "error", err, "event_id", event.ID)
			// Don't return error to Stripe - we processed it
		}
	}

	if processErr != nil {
		h.logger.Error("failed to process event", "error", processErr, "event_id", event.ID, "type", event.Type)
		writeError(w, http.StatusInternalServerError, "Event processing failed")
		return
	}

	w.WriteHeader(http.StatusOK)
}

func (h *Handler) handleCheckoutSessionCompleted(event stripe.Event) error {
	var session stripe.CheckoutSession
	if err := json.Unmarshal(event.Data.Raw, &session); err != nil {
		return err
	}

	if session.Customer == nil || session.Subscription == nil {
		return nil // Not a subscription checkout
	}

	// Get user ID from ClientReferenceID (set during checkout creation)
	userID := session.ClientReferenceID
	if userID == "" {
		h.logger.Warn("checkout.session.completed: missing ClientReferenceID")
		return nil // Can't identify user, skip
	}

	customerID := session.Customer.ID
	subscriptionID := session.Subscription.ID

	// Fetch the subscription to get current_period_end
	sub, err := subscription.Get(subscriptionID, nil)
	if err != nil {
		h.logger.Error("checkout.session.completed: failed to fetch subscription", "error", err, "subscription", subscriptionID)
		return err
	}

	periodEnd := time.Unix(sub.CurrentPeriodEnd, 0)

	// Update user by ID (from ClientReferenceID)
	rowsAffected, err := h.store.UpdateUserPlan(
		userID,
		domain.PlanPro.String(),
		domain.SubscriptionStatusActive.String(),
		customerID,
		periodEnd,
	)
	if err != nil {
		h.logger.Error("checkout.session.completed: failed to update user", "error", err, "user_id", userID, "customer", customerID)
		return err
	}

	if rowsAffected == 0 {
		h.logger.Warn("checkout.session.completed: no user found with ID", "user_id", userID)
		return nil
	}

	h.logger.Info("checkout completed", "user_id", userID, "customer", customerID, "subscription", subscriptionID, "period_end", periodEnd)
	return nil
}

func (h *Handler) handleInvoicePaymentSucceeded(event stripe.Event) error {
	var invoice stripe.Invoice
	if err := json.Unmarshal(event.Data.Raw, &invoice); err != nil {
		return err
	}

	if invoice.Customer == nil || invoice.Subscription == nil {
		return nil
	}

	customerID := invoice.Customer.ID
	eventCreatedAt := time.Unix(event.Created, 0)

	// Check for out-of-order event
	if h.store != nil {
		outOfOrder, err := h.store.IsEventOutOfOrder(customerID, eventCreatedAt)
		if err != nil {
			h.logger.Error("failed to check event order", "error", err, "customer", customerID)
			return err
		}
		if outOfOrder {
			h.logger.Info("skipping out-of-order invoice.payment_succeeded", "customer", customerID, "event_created_at", eventCreatedAt)
			return nil
		}
	}

	periodEnd := time.Unix(invoice.PeriodEnd, 0)

	err := h.store.UpdateUserSubscriptionStatus(customerID, domain.SubscriptionStatusActive.String(), periodEnd, false)

	h.logger.Info("invoice payment succeeded", "customer", customerID, "period_end", periodEnd)
	return err
}

func (h *Handler) handleInvoicePaymentFailed(event stripe.Event) error {
	var invoice stripe.Invoice
	if err := json.Unmarshal(event.Data.Raw, &invoice); err != nil {
		return err
	}

	if invoice.Customer == nil {
		return nil
	}

	customerID := invoice.Customer.ID
	eventCreatedAt := time.Unix(event.Created, 0)

	// Check for out-of-order event
	if h.store != nil {
		outOfOrder, err := h.store.IsEventOutOfOrder(customerID, eventCreatedAt)
		if err != nil {
			h.logger.Error("failed to check event order", "error", err, "customer", customerID)
			return err
		}
		if outOfOrder {
			h.logger.Info("skipping out-of-order invoice.payment_failed", "customer", customerID, "event_created_at", eventCreatedAt)
			return nil
		}
	}

	err := h.store.UpdateUserSubscriptionStatusOnly(customerID, domain.SubscriptionStatusPastDue.String())

	h.logger.Info("invoice payment failed", "customer", customerID, "attempt", invoice.AttemptCount)
	return err
}

func (h *Handler) handleCustomerSubscriptionDeleted(event stripe.Event) error {
	var subscription stripe.Subscription
	if err := json.Unmarshal(event.Data.Raw, &subscription); err != nil {
		return err
	}

	if subscription.Customer == nil {
		return nil
	}

	customerID := subscription.Customer.ID

	// Check if cancel_at_period_end
	if subscription.CancelAtPeriodEnd {
		// Keep active until period end - status stays active, but mark canceled
		err := h.store.UpdateUserToCanceled(customerID)
		return err
	}

	// Immediate cancellation - downgrade to free
	err := h.store.UpdateUserToFree(customerID)

	h.logger.Info("subscription deleted", "customer", customerID, "cancel_at_period_end", subscription.CancelAtPeriodEnd)
	return err
}

func (h *Handler) handleCustomerSubscriptionUpdated(event stripe.Event) error {
	var subscription stripe.Subscription
	if err := json.Unmarshal(event.Data.Raw, &subscription); err != nil {
		return err
	}

	if subscription.Customer == nil {
		return nil
	}

	customerID := subscription.Customer.ID
	cancelAtPeriodEnd := subscription.CancelAtPeriodEnd
	cancelAt := subscription.CancelAt

	// Determine the period end time, checking in order per Stripe API:
	// 1. sub.CancelAt (if > 0) - the timestamp when subscription will cancel
	// 2. sub.CurrentPeriodEnd (if > 0) - the current period end timestamp at root level
	var periodEnd time.Time
	if subscription.CancelAt > 0 {
		periodEnd = time.Unix(subscription.CancelAt, 0)
	} else if subscription.CurrentPeriodEnd > 0 {
		periodEnd = time.Unix(subscription.CurrentPeriodEnd, 0)
	}

	// Only update current_period_end if periodEnd is not zero (to never overwrite
	// a valid date with 0001-01-01)
	if periodEnd.IsZero() {
		h.logger.Info("subscription updated", "customer", customerID, "cancel_at_period_end", cancelAtPeriodEnd, "cancel_at", cancelAt, "period_end", periodEnd, "note", "periodEnd is zero, skipping user update")
		// Still update the cancel_at_period_end status even if periodEnd is zero
		if cancelAtPeriodEnd {
			err := h.store.UpdateUserSubscriptionStatus(customerID, domain.SubscriptionStatusActive.String(), periodEnd, true)
			if err != nil {
				h.logger.Error("failed to update user subscription status", "error", err, "customer", customerID)
				return err
			}
		} else {
			err := h.store.UpdateUserSubscriptionStatus(customerID, domain.SubscriptionStatusActive.String(), periodEnd, false)
			if err != nil {
				h.logger.Error("failed to update user subscription status", "error", err, "customer", customerID)
				return err
			}
		}
	} else {
		h.logger.Info("subscription updated", "customer", customerID, "cancel_at_period_end", cancelAtPeriodEnd, "cancel_at", cancelAt, "period_end", periodEnd)

		// Update the user's cancel_at_period_end status
		if cancelAtPeriodEnd {
			// Subscription is scheduled to cancel at period end
			err := h.store.UpdateUserSubscriptionStatus(customerID, domain.SubscriptionStatusActive.String(), periodEnd, true)
			if err != nil {
				h.logger.Error("failed to update user subscription status", "error", err, "customer", customerID)
				return err
			}
		} else {
			// Subscription is active and will not cancel at period end
			// The cancel_at timestamp indicates when it will cancel, but status stays active until then
			err := h.store.UpdateUserSubscriptionStatus(customerID, domain.SubscriptionStatusActive.String(), periodEnd, false)
			if err != nil {
				h.logger.Error("failed to update user subscription status", "error", err, "customer", customerID)
				return err
			}
		}
	}

	h.logger.Info("subscription updated processed", "customer", customerID, "cancel_at_period_end", cancelAtPeriodEnd)
	return nil
}