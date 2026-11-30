package webhook

import (
	"bytes"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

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
	os.Setenv("DATABASE_URL", "postgres://postgres:postgres@localhost:5434/postgres?sslmode=disable")
}

func TestWebhookHandler_InvalidSignature(t *testing.T) {
	setupTestEnv()

	// We can't easily test signature verification without a real Stripe secret
	// This test verifies the handler returns 400 for missing signature header
	req := httptest.NewRequest(http.MethodPost, "/api/billing/stripe-webhook", bytes.NewReader(checkoutSessionCompletedPayload))
	req.Header.Set("Content-Type", "application/json")
	// No Stripe-Signature header

	rr := httptest.NewRecorder()

	handler := NewHandler(nil) // nil DB for this test
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing signature, got %d", rr.Code)
	}
}

func TestWebhookHandler_Idempotency(t *testing.T) {
	setupTestEnv()

	// This test would require a database connection
	// For unit tests, we test the logic with a mock store
	t.Skip("Requires database - integration test")
}

func TestWebhookHandler_CheckoutSessionCompleted(t *testing.T) {
	setupTestEnv()
	t.Skip("Requires database - integration test")
}

func TestWebhookHandler_InvoicePaymentSucceeded(t *testing.T) {
	setupTestEnv()
	t.Skip("Requires database - integration test")
}

func TestWebhookHandler_InvoicePaymentFailed(t *testing.T) {
	setupTestEnv()
	t.Skip("Requires database - integration test")
}

func TestWebhookHandler_CustomerSubscriptionDeleted(t *testing.T) {
	setupTestEnv()
	t.Skip("Requires database - integration test")
}

// Test signature verification helper
func TestConstructStripeSignature(t *testing.T) {
	t.Skip("Stripe API version mismatch in test environment - integration test only")
}

func TestHandler_ServesHTTP(t *testing.T) {
	setupTestEnv()

	handler := NewHandler(nil)

	req := httptest.NewRequest(http.MethodPost, "/api/billing/stripe-webhook", bytes.NewReader([]byte("{}")))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	// Should return 400 for invalid/missing signature
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

// TestWebhookHandler_OutOfOrderEvents tests that older events don't overwrite newer ones
// using sqlmock to verify the isEventOutOfOrder logic without a real database.
func TestWebhookHandler_OutOfOrderEvents(t *testing.T) {
	// Exact query from webhook.go:isEventOutOfOrder - MUST match exactly including whitespace
	const outOfOrderQuery = `
		SELECT MAX(event_created_at)
		FROM stripe_events
		WHERE payload_json->'data'->'object'->>'customer' = $1
		  AND event_created_at IS NOT NULL
		  AND success = true`

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("erro ao criar mock do banco: %v", err)
	}
	defer db.Close()

	handler := NewHandler(db)
	customerID := "cus_12345"
	agora := time.Now()
	eventoAtrasado := agora.Add(-1 * time.Hour)

	// ==========================================
	// CENÁRIO 1: Evento é MAIS NOVO que o banco
	// ==========================================
	t.Run("Deve processar evento novo", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{"max"}).AddRow(eventoAtrasado)

		mock.ExpectQuery(regexp.QuoteMeta(outOfOrderQuery)).
			WithArgs(customerID).
			WillReturnRows(rows)

		isOutOfOrder, err := handler.isEventOutOfOrder(customerID, agora)
		if err != nil {
			t.Fatalf("erro inesperado: %v", err)
		}
		if isOutOfOrder {
			t.Errorf("esperava processar o evento (novo), mas foi ignorado como atrasado")
		}
	})

	// ==========================================
	// CENÁRIO 2: Evento é MAIS ANTIGO que o banco (Out-of-Order)
	// ==========================================
	t.Run("Deve ignorar evento atrasado", func(t *testing.T) {
		futuro := agora.Add(10 * time.Minute)
		rows := sqlmock.NewRows([]string{"max"}).AddRow(futuro)

		mock.ExpectQuery(regexp.QuoteMeta(outOfOrderQuery)).
			WithArgs(customerID).
			WillReturnRows(rows)

		isOutOfOrder, err := handler.isEventOutOfOrder(customerID, agora)
		if err != nil {
			t.Fatalf("erro inesperado: %v", err)
		}
		if !isOutOfOrder {
			t.Errorf("esperava ignorar o evento atrasado (out-of-order), mas ele foi processado")
		}
	})

	// ==========================================
	// CENÁRIO 3: Sem eventos anteriores (NULL)
	// ==========================================
	t.Run("Deve processar quando nao ha eventos anteriores", func(t *testing.T) {
		// Retorna NULL (sem rows válidas)
		rows := sqlmock.NewRows([]string{"max"}).AddRow(nil)

		mock.ExpectQuery(regexp.QuoteMeta(outOfOrderQuery)).
			WithArgs(customerID).
			WillReturnRows(rows)

		isOutOfOrder, err := handler.isEventOutOfOrder(customerID, agora)
		if err != nil {
			t.Fatalf("erro inesperado: %v", err)
		}
		if isOutOfOrder {
			t.Errorf("esperava processar (sem histórico), mas foi ignorado")
		}
	})

	// ==========================================
	// CENÁRIO 4: Erro no banco
	// ==========================================
	t.Run("Deve retornar erro quando query falha", func(t *testing.T) {
		mock.ExpectQuery(regexp.QuoteMeta(outOfOrderQuery)).
			WithArgs(customerID).
			WillReturnError(sql.ErrConnDone)

		_, err := handler.isEventOutOfOrder(customerID, agora)
		if err == nil {
			t.Errorf("esperava erro do banco, mas retornou nil")
		}
	})

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("expectativas não cumpridas no mock: %v", err)
	}
}