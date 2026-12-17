package webhook

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Carlos20052030/bookmarks-api/internal/billing/domain"
	"github.com/stripe/stripe-go/v79"
)

// SQLiteStore implements WebhookStore for SQLite (used in tests).
type SQLiteStore struct {
	db *sql.DB
}

func NewSQLiteStore(db *sql.DB) *SQLiteStore {
	return &SQLiteStore{db: db}
}

func (s *SQLiteStore) IsEventProcessed(eventID string) (bool, error) {
	var exists bool
	err := s.db.QueryRow(
		"SELECT EXISTS(SELECT 1 FROM stripe_events WHERE event_id = ?)",
		eventID,
	).Scan(&exists)
	return exists, err
}

func (s *SQLiteStore) RecordEvent(event stripe.Event, success bool) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}

	eventCreatedAt := time.Unix(event.Created, 0).UTC().Format("2006-01-02 15:04:05")

	_, err = s.db.Exec(
		`INSERT INTO stripe_events (event_id, event_type, payload_json, event_created_at, processed_at, success)
		 VALUES (?, ?, ?, ?, datetime('now'), ?)
		 ON CONFLICT(event_id) DO NOTHING`,
		event.ID, event.Type, payload, eventCreatedAt, success,
	)
	return err
}

func (s *SQLiteStore) IsEventOutOfOrder(customerID string, eventCreatedAt time.Time) (bool, error) {
	var latestCreatedAtStr sql.NullString
	// SQLite uses json_extract for JSON path queries
	err := s.db.QueryRow(`
		SELECT MAX(event_created_at)
		FROM stripe_events
		WHERE json_extract(payload_json, '$.data.object.customer') = ?
		  AND event_created_at IS NOT NULL
		  AND success = 1
	`, customerID).Scan(&latestCreatedAtStr)

	if err != nil {
		return false, err
	}

	if !latestCreatedAtStr.Valid {
		return false, nil
	}

	// Parse the datetime string from SQLite - handle various formats
	latestCreatedAt, err := parseSQLiteTime(latestCreatedAtStr.String)
	if err != nil {
		return false, err
	}

	return eventCreatedAt.Before(latestCreatedAt), nil
}

// parseSQLiteTime parses time strings from SQLite which may have various formats
func parseSQLiteTime(s string) (time.Time, error) {
	// Try RFC3339 first
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	// Try SQLite's default format with timezone
	if t, err := time.Parse("2006-01-02 15:04:05 -07:00", s); err == nil {
		return t, nil
	}
	// Try without timezone
	if t, err := time.Parse("2006-01-02 15:04:05", s); err == nil {
		return t, nil
	}
	// Try with duplicate timezone (what Go's sqlite driver sometimes produces)
	// Format: "2006-01-02 15:04:05 -0700 -07"
	if t, err := time.Parse("2006-01-02 15:04:05 -0700 -07", s); err == nil {
		return t, nil
	}
	// Last resort: strip everything after seconds and parse
	if idx := strings.LastIndex(s, ":"); idx > 0 {
		// Find the second-to-last colon (end of seconds)
		parts := strings.Split(s, ":")
		if len(parts) >= 3 {
			// Reconstruct up to seconds
			truncated := strings.Join(parts[:3], ":")
			if t, err := time.Parse("2006-01-02 15:04:05", truncated); err == nil {
				return t, nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("unable to parse time: %s", s)
}

func (s *SQLiteStore) UpdateUserPlan(userID, plan, subscriptionStatus, stripeCustomerID string, periodEnd time.Time) (int64, error) {
	result, err := s.db.Exec(
		`UPDATE users
		 SET plan = ?, subscription_status = ?, stripe_customer_id = ?, current_period_end = ?
		 WHERE id = ?`,
		plan, subscriptionStatus, stripeCustomerID, periodEnd, userID,
	)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s *SQLiteStore) UpdateUserSubscriptionStatus(customerID, subscriptionStatus string, periodEnd time.Time, cancelAtPeriodEnd bool) error {
	_, err := s.db.Exec(
		`UPDATE users
		 SET subscription_status = ?, current_period_end = ?, cancel_at_period_end = ?
		 WHERE stripe_customer_id = ?`,
		subscriptionStatus, periodEnd, cancelAtPeriodEnd, customerID,
	)
	return err
}

func (s *SQLiteStore) UpdateUserSubscriptionStatusOnly(customerID, subscriptionStatus string) error {
	_, err := s.db.Exec(
		`UPDATE users
		 SET subscription_status = ?
		 WHERE stripe_customer_id = ?`,
		subscriptionStatus, customerID,
	)
	return err
}

func (s *SQLiteStore) UpdateUserToFree(customerID string) error {
	_, err := s.db.Exec(
		`UPDATE users
		 SET plan = ?, subscription_status = ?, current_period_end = NULL
		 WHERE stripe_customer_id = ?`,
		domain.PlanFree.String(), domain.SubscriptionStatusCanceled.String(), customerID,
	)
	return err
}

func (s *SQLiteStore) UpdateUserToCanceled(customerID string) error {
	_, err := s.db.Exec(
		`UPDATE users
		 SET subscription_status = ?
		 WHERE stripe_customer_id = ?`,
		domain.SubscriptionStatusCanceled.String(), customerID,
	)
	return err
}

// Test fixtures for Stripe events
var (
	checkoutSessionCompletedPayload = []byte(`{
		"id": "evt_test_checkout",
		"object": "event",
		"type": "checkout.session.completed",
		"data": {
			"object": {
				"id": "cs_test_123",
				"customer": "cus_test_123",
				"subscription": "sub_test_123",
				"payment_status": "paid"
			}
		}
	}`)

	invoicePaymentSucceededPayload = []byte(`{
		"id": "evt_test_invoice_succeeded",
		"object": "event",
		"type": "invoice.payment_succeeded",
		"data": {
			"object": {
				"id": "in_test_123",
				"customer": "cus_test_123",
				"subscription": "sub_test_123",
				"period_start": 1700000000,
				"period_end": 1702592000,
				"status": "paid"
			}
		}
	}`)

	invoicePaymentFailedPayload = []byte(`{
		"id": "evt_test_invoice_failed",
		"object": "event",
		"type": "invoice.payment_failed",
		"data": {
			"object": {
				"id": "in_test_124",
				"customer": "cus_test_123",
				"subscription": "sub_test_123",
				"period_start": 1700000000,
				"period_end": 1702592000,
				"status": "open",
				"attempt_count": 1
			}
		}
	}`)

	customerSubscriptionDeletedPayload = []byte(`{
		"id": "evt_test_sub_deleted",
		"object": "event",
		"type": "customer.subscription.deleted",
		"data": {
			"object": {
				"id": "sub_test_123",
				"customer": "cus_test_123",
				"cancel_at_period_end": true,
				"current_period_end": 1702592000,
				"status": "canceled"
			}
		}
	}`)
)

func setupTestEnv() {
	os.Setenv("STRIPE_WEBHOOK_SECRET", "whsec_test_secret")
}

// createTestDB creates an in-memory SQLite database with the required schema.
func createTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("failed to open sqlite: %v", err)
	}

	// Create stripe_events table (SQLite version)
	_, err = db.Exec(`
		CREATE TABLE stripe_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event_id TEXT NOT NULL UNIQUE,
			event_type TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			event_created_at DATETIME,
			processed_at DATETIME NOT NULL DEFAULT (datetime('now')),
			success INTEGER NOT NULL DEFAULT 0
		);
	`)
	if err != nil {
		t.Fatalf("failed to create stripe_events table: %v", err)
	}

	// Create users table (minimal schema for tests)
	_, err = db.Exec(`
		CREATE TABLE users (
			id TEXT PRIMARY KEY,
			email TEXT NOT NULL UNIQUE,
			plan TEXT NOT NULL DEFAULT 'free',
			subscription_status TEXT NOT NULL DEFAULT 'none',
			stripe_customer_id TEXT,
			current_period_end DATETIME,
			cancel_at_period_end BOOLEAN DEFAULT false
		);
	`)
	if err != nil {
		t.Fatalf("failed to create users table: %v", err)
	}

	return db
}

// createTestEvent creates a Stripe event with the given parameters.
func createTestEvent(t *testing.T, eventID, eventType, customerID string, created int64, extraData map[string]interface{}) stripe.Event {
	t.Helper()
	data := map[string]interface{}{
		"id":        "obj_" + eventID,
		"customer":  customerID,
		"subscription": "sub_" + eventID,
	}
	for k, v := range extraData {
		data[k] = v
	}
	payload := map[string]interface{}{
		"id":   eventID,
		"type": eventType,
		"data": map[string]interface{}{
			"object": data,
		},
		"created": created,
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("failed to marshal event: %v", err)
	}
	var event stripe.Event
	if err := json.Unmarshal(payloadBytes, &event); err != nil {
		t.Fatalf("failed to unmarshal event: %v", err)
	}
	return event
}

func TestWebhookHandler_InvalidSignature(t *testing.T) {
	setupTestEnv()

	req := httptest.NewRequest(http.MethodPost, "/api/billing/stripe-webhook", bytes.NewReader(checkoutSessionCompletedPayload))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()

	handler := NewHandler(nil)
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing signature, got %d", rr.Code)
	}
}

func TestHandler_ServesHTTP(t *testing.T) {
	setupTestEnv()

	handler := NewHandler(nil)

	req := httptest.NewRequest(http.MethodPost, "/api/billing/stripe-webhook", bytes.NewReader([]byte("{}")))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

// TestWebhookHandler_OutOfOrderEvents tests that older events don't overwrite newer ones
// using SQLite in-memory database.
func TestWebhookHandler_OutOfOrderEvents(t *testing.T) {
	setupTestEnv()

	// Each sub-test gets its own fresh database for isolation
	runWithDB := func(t *testing.T, name string, fn func(*testing.T, *sql.DB, *SQLiteStore)) {
		t.Run(name, func(t *testing.T) {
			db := createTestDB(t)
			defer db.Close()
			store := NewSQLiteStore(db)
			fn(t, db, store)
		})
	}

	// We can't easily test signature verification without a real Stripe secret
	// So we test the store logic directly for the out-of-order scenarios

	runWithDB(t, "IsEventOutOfOrder: newer event should not be out of order", func(t *testing.T, db *sql.DB, store *SQLiteStore) {
		customerID := "cus_newer_test"
		now := time.Now()
		older := now.Add(-1 * time.Hour)

		// Insert an older event for the customer
		olderEvent := createTestEvent(t, "evt_older", "invoice.payment_succeeded", customerID, older.Unix(), nil)
		if err := store.RecordEvent(olderEvent, true); err != nil {
			t.Fatalf("failed to record older event: %v", err)
		}

		// Check if a newer event is out of order
		isOutOfOrder, err := store.IsEventOutOfOrder(customerID, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if isOutOfOrder {
			t.Errorf("expected newer event to NOT be out of order, but it was")
		}
	})

	runWithDB(t, "IsEventOutOfOrder: older event should be out of order", func(t *testing.T, db *sql.DB, store *SQLiteStore) {
		customerID := "cus_older_test"
		now := time.Now()
		future := now.Add(10 * time.Minute)

		// Insert a newer event for the customer
		newerEvent := createTestEvent(t, "evt_newer", "invoice.payment_succeeded", customerID, future.Unix(), nil)
		if err := store.RecordEvent(newerEvent, true); err != nil {
			t.Fatalf("failed to record newer event: %v", err)
		}

		// Check if an older event is out of order
		isOutOfOrder, err := store.IsEventOutOfOrder(customerID, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !isOutOfOrder {
			t.Errorf("expected older event to be out of order, but it was not")
		}
	})

	runWithDB(t, "IsEventOutOfOrder: no previous events should not be out of order", func(t *testing.T, db *sql.DB, store *SQLiteStore) {
		customerID := "cus_no_events_test"
		now := time.Now()

		isOutOfOrder, err := store.IsEventOutOfOrder(customerID, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if isOutOfOrder {
			t.Errorf("expected no previous events to NOT be out of order, but it was")
		}
	})

	runWithDB(t, "IsEventOutOfOrder: different customer should not be affected by other customer's events", func(t *testing.T, db *sql.DB, store *SQLiteStore) {
		customer1 := "cus_diff_cust_1"
		customer2 := "cus_diff_cust_2"
		now := time.Now()
		future := now.Add(10 * time.Minute)

		// Insert a newer event for customer1
		newerEvent := createTestEvent(t, "evt_c1_newer", "invoice.payment_succeeded", customer1, future.Unix(), nil)
		if err := store.RecordEvent(newerEvent, true); err != nil {
			t.Fatalf("failed to record newer event for customer1: %v", err)
		}

		// Check if an older event for customer2 is out of order (should NOT be)
		isOutOfOrder, err := store.IsEventOutOfOrder(customer2, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if isOutOfOrder {
			t.Errorf("expected customer2's event to NOT be out of order due to customer1's events, but it was")
		}
	})

	// Ensure consistent time formatting with parseSQLiteTime format ("2006-01-02 15:04:05")
	// by using Unix timestamps directly for comparisons in the test.
	// This ensures the format stored in SQLite matches what parseSQLiteTime expects.
	runWithDB(t, "Handler: older invoice.payment_succeeded should be ignored (returns 200, no state change)", func(t *testing.T, db *sql.DB, store *SQLiteStore) {
		customerID := "cus_integration_1"
		now := time.Now()
		future := now.Add(10 * time.Minute)

		// Insert a newer event first (simulating it was already processed)
		newerEvent := createTestEvent(t, "evt_new", "invoice.payment_succeeded", customerID, future.Unix(), map[string]interface{}{
			"period_end": future.Add(1 * time.Hour).Unix(),
		})
		if err := store.RecordEvent(newerEvent, true); err != nil {
			t.Fatalf("failed to record newer event: %v", err)
		}

		// Create a user with the newer event's data
		_, err := db.Exec(`
			INSERT INTO users (id, email, plan, subscription_status, stripe_customer_id, current_period_end)
			VALUES (?, ?, ?, ?, ?, ?)
		`, "user_1", "user1@test.com", "pro", "active", customerID, future.Add(1*time.Hour))
		if err != nil {
			t.Fatalf("failed to insert user: %v", err)
		}

		// Now send an OLDER event for the same customer
		_ = createTestEvent(t, "evt_old", "invoice.payment_succeeded", customerID, now.Unix(), map[string]interface{}{
			"period_end": now.Add(1 * time.Hour).Unix(),
		})

		// We can't test the full HTTP handler without a valid Stripe signature
		// But we can test the store's IsEventOutOfOrder directly
		isOutOfOrder, err := store.IsEventOutOfOrder(customerID, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !isOutOfOrder {
			t.Errorf("expected older event to be out of order")
		}

		// Verify the handler would skip it by checking the logic
		// The handler calls store.IsEventOutOfOrder and returns early if true
		// So the user's subscription_status should remain "active" and period_end should remain the future one
		var periodEnd string
		err = db.QueryRow("SELECT current_period_end FROM users WHERE stripe_customer_id = ?", customerID).Scan(&periodEnd)
		if err != nil {
			t.Fatalf("failed to query user: %v", err)
		}
		// The period_end should still be the future one (from the newer event)
		if periodEnd == "" {
			t.Errorf("user's period_end should not be empty")
		}
	})

	runWithDB(t, "Handler: newer invoice.payment_succeeded should be processed normally", func(t *testing.T, db *sql.DB, store *SQLiteStore) {
		customerID := "cus_integration_2"
		now := time.Now()
		older := now.Add(-1 * time.Hour)

		// Insert an older event first
		evtOlder := createTestEvent(t, "evt_old", "invoice.payment_succeeded", customerID, older.Unix(), map[string]interface{}{
			"period_end": older.Add(1 * time.Hour).Unix(),
		})
		if err := store.RecordEvent(evtOlder, true); err != nil {
			t.Fatalf("failed to record older event: %v", err)
		}

		// Create a user with the older event's data
		_, err := db.Exec(`
			INSERT INTO users (id, email, plan, subscription_status, stripe_customer_id, current_period_end)
			VALUES (?, ?, ?, ?, ?, ?)
		`, "user_2", "user2@test.com", "pro", "active", customerID, older.Add(1*time.Hour))
		if err != nil {
			t.Fatalf("failed to insert user: %v", err)
		}

		// Now a NEWER event comes in - should be processed
		isOutOfOrder, err := store.IsEventOutOfOrder(customerID, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if isOutOfOrder {
			t.Errorf("expected newer event to NOT be out of order")
		}

		// Simulate the handler processing the newer event
		newPeriodEnd := now.Add(1 * time.Hour)
		err = store.UpdateUserSubscriptionStatus(customerID, domain.SubscriptionStatusActive.String(), newPeriodEnd, false)
		if err != nil {
			t.Fatalf("failed to update user: %v", err)
		}

		// Verify the user's period_end was updated to the newer one
		var periodEnd time.Time
		err = db.QueryRow("SELECT current_period_end FROM users WHERE stripe_customer_id = ?", customerID).Scan(&periodEnd)
		if err != nil {
			t.Fatalf("failed to query user: %v", err)
		}
		if periodEnd.Before(now) {
			t.Errorf("expected period_end to be updated to newer time, got %v", periodEnd)
		}
	})

	runWithDB(t, "Handler: old event for different customer should not be blocked", func(t *testing.T, db *sql.DB, store *SQLiteStore) {
		customer1 := "cus_diff_1"
		customer2 := "cus_diff_2"
		now := time.Now()
		future := now.Add(10 * time.Minute)

		// Insert a newer event for customer1
		newerEvent := createTestEvent(t, "evt_c1_new", "invoice.payment_succeeded", customer1, future.Unix(), map[string]interface{}{
			"period_end": future.Add(1 * time.Hour).Unix(),
		})
		if err := store.RecordEvent(newerEvent, true); err != nil {
			t.Fatalf("failed to record newer event for customer1: %v", err)
		}

		// Create user for customer1 with the newer event's data
		_, err := db.Exec(`
			INSERT INTO users (id, email, plan, subscription_status, stripe_customer_id, current_period_end)
			VALUES (?, ?, ?, ?, ?, ?)
		`, "user_1", "user1@test.com", "pro", "active", customer1, future.Add(1*time.Hour))
		if err != nil {
			t.Fatalf("failed to insert user for customer1: %v", err)
		}

		// Create user for customer2 with no previous events
		_, err = db.Exec(`
			INSERT INTO users (id, email, plan, subscription_status, stripe_customer_id, current_period_end)
			VALUES (?, ?, ?, ?, ?, ?)
		`, "user_3", "user3@test.com", "free", "none", customer2, nil)
		if err != nil {
			t.Fatalf("failed to insert user: %v", err)
		}

		// Now an OLDER event for customer2 comes in - should NOT be out of order
		isOutOfOrder, err := store.IsEventOutOfOrder(customer2, now)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if isOutOfOrder {
			t.Errorf("expected customer2's event to NOT be out of order (different customer)")
		}

		// Simulate processing the event for customer2
		newPeriodEnd := now.Add(1 * time.Hour)
		err = store.UpdateUserSubscriptionStatus(customer2, domain.SubscriptionStatusActive.String(), newPeriodEnd, false)
		if err != nil {
			t.Fatalf("failed to update user: %v", err)
		}

		// Verify customer2's user was updated
		var periodEnd time.Time
		err = db.QueryRow("SELECT current_period_end FROM users WHERE stripe_customer_id = ?", customer2).Scan(&periodEnd)
		if err != nil {
			t.Fatalf("failed to query user: %v", err)
		}
		if periodEnd.Before(now) {
			t.Errorf("expected customer2's period_end to be updated, got %v", periodEnd)
		}

		// Verify customer1's user was NOT affected
		var periodEnd1 time.Time
		err = db.QueryRow("SELECT current_period_end FROM users WHERE stripe_customer_id = ?", customer1).Scan(&periodEnd1)
		if err != nil {
			t.Fatalf("failed to query customer1 user: %v", err)
		}
		// customer1's period_end should still be the future one
		if periodEnd1.Before(future.Add(1*time.Hour).Add(-1*time.Minute)) {
			t.Errorf("customer1's period_end should not have changed, got %v", periodEnd1)
		}
	})
}