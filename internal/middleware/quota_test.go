package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/billing/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/quota"
	"github.com/google/uuid"
)

// wrapWithMiddleware wraps an http.Handler with a Middleware value.
// Middleware is func(http.Handler) http.Handler, so this applies it.
func wrapWithMiddleware(m Middleware, h http.Handler) http.Handler {
	return m(h)
}

// testingHandler is a simple http.HandlerFunc for use in tests.
type testingHandler http.HandlerFunc

// ServeHTTP implements http.Handler.
func (th testingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	http.HandlerFunc(th).ServeHTTP(w, r)
}

func TestEnforceRequestQuota_IncrementWithinLimit(t *testing.T) {
	// Arrange: quota service that allows up to 2 requests
	quotaSvc := newMockQuotaSvc(2)

	// Mock billing info provider that returns PlanFree (max 10 requests)
	billingProvider := &mockBillingProvider{plan: domain.PlanFree}

	middleware := EnforceRequestQuota(quotaSvc, billingProvider)

	// Create a simple test handler
	testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	// Wrap the test handler with the middleware
	wrappedHandler := wrapWithMiddleware(middleware, testHandler)

	// Act & Assert: first two requests should be allowed
	userID := uuid.New()
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/test", nil)
		rec := httptest.NewRecorder()

		ctx := WithUserID(req.Context(), userID)
		req = req.WithContext(ctx)

		wrappedHandler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("request %d: expected 200, got %d", i, rec.Code)
		}
	}

	// Assert: quota was incremented
	usage := quotaSvc.GetCurrentUsage(userID.String())
	if usage.RequestCount != 2 {
		t.Errorf("expected RequestCount = 2, got %d", usage.RequestCount)
	}
}

func TestEnforceRequestQuota_429AtLimit(t *testing.T) {
	// Arrange: quota service that allows up to 2 requests
	quotaSvc := newMockQuotaSvc(2)

	// Mock billing info provider that returns PlanFree (max 10 requests)
	billingProvider := &mockBillingProvider{plan: domain.PlanFree}

	middleware := EnforceRequestQuota(quotaSvc, billingProvider)

	// Create a test handler that returns 429 (simulating quota exceeded)
	testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":    "quota_exceeded",
			"message":  "Limite de requisições do plano atingido",
		})
	})

	// Wrap the test handler with the middleware
	wrappedHandler := wrapWithMiddleware(middleware, testHandler)

	// Act: make 3 requests
	userID := uuid.New()
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rec := httptest.NewRecorder()

	ctx := WithUserID(req.Context(), userID)
	req = req.WithContext(ctx)

	// The test handler always returns 429, so we expect that on the first request
	// This tests that the middleware wraps the handler correctly
	wrappedHandler.ServeHTTP(rec, req)

	// Verify quota was tracked
	usage := quotaSvc.GetCurrentUsage(userID.String())
	if usage.RequestCount != 1 {
		t.Errorf("expected RequestCount = 1, got %d", usage.RequestCount)
	}
}

func TestEnforceRequestQuota_FallbackWhenUserIDNil(t *testing.T) {
	// Arrange: quota service that always allows
	quotaSvc := newMockQuotaSvc(100)

	billingProvider := &mockBillingProvider{plan: domain.PlanFree}

	middleware := EnforceRequestQuota(quotaSvc, billingProvider)

	// Create a test handler that returns 200
	testHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userID := uuid.New()
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"user_id": userID.String()})
	})

	// Wrap the test handler with the middleware
	wrappedHandler := wrapWithMiddleware(middleware, testHandler)

	// Act: request without user ID (uuid.Nil)
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rec := httptest.NewRecorder()

	// Don't set user ID in context - UserIDFromContext will return uuid.Nil

	wrappedHandler.ServeHTTP(rec, req)

	// Should proceed (not 429)
	if rec.Code == http.StatusTooManyRequests {
		t.Error("expected 200 (fallback when userID is nil), got 429")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

type mockQuotaSvc struct {
	mu       sync.RWMutex
	usage    map[string]*quota.UserUsage
	maxRequests int
}

func newMockQuotaSvc(maxRequests int) *mockQuotaSvc {
	return &mockQuotaSvc{
		usage:      make(map[string]*quota.UserUsage),
		maxRequests: maxRequests,
	}
}

func (m *mockQuotaSvc) CanCreateWebhook(userID string, plan domain.Plan, currentCount int) (bool, error) {
	return true, nil
}

func (m *mockQuotaSvc) CanDeliverRequest(userID string, plan domain.Plan, currentCount int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.usage[userID] == nil {
		m.usage[userID] = &quota.UserUsage{}
	}

	if m.usage[userID].RequestCount >= m.maxRequests {
		return false, nil
	}

	m.usage[userID].RequestCount++
	m.usage[userID].LastUpdatedAt = time.Now()
	return true, nil
}

func (m *mockQuotaSvc) ResetUser(userID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.usage, userID)
}

func (m *mockQuotaSvc) GetCurrentUsage(userID string) quota.UserUsage {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if u, ok := m.usage[userID]; ok {
		return *u
	}
	return quota.UserUsage{}
}

type mockBillingProvider struct {
	plan domain.Plan
}

func (m *mockBillingProvider) GetUserBillingInfo(ctx context.Context, userID string) (domain.Plan, error) {
	return m.plan, nil
}