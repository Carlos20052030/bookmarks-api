package dispatcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCountUserWebhooks_Success(t *testing.T) {
	// Arrange: create a test server that returns {"count": 3}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"count": 3}`))
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "test-token")

	// Act
	count, err := c.CountUserWebhooks(context.Background(), "user-123")

	// Assert
	if err != nil {
		t.Errorf("expected no error, got: %v", err)
	}
	if count != 3 {
		t.Errorf("expected count 3, got %d", count)
	}
}

func TestCountUserWebhooks_Non200Status(t *testing.T) {
	// Arrange: create a test server that returns 500
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error": "internal"}`))
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "test-token")

	// Act
	count, err := c.CountUserWebhooks(context.Background(), "user-123")

	// Assert
	if err == nil {
		t.Error("expected error for non-200 status, got nil")
	}
	if count != 0 {
		t.Errorf("expected count 0 on error, got %d", count)
	}
}

func TestCountUserWebhooks_JSONFailure(t *testing.T) {
	// Arrange: create a test server that returns non-JSON response
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("not json at all"))
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "test-token")

	// Act
	count, err := c.CountUserWebhooks(context.Background(), "user-123")

	// Assert
	if err == nil {
		t.Error("expected error for invalid JSON, got nil")
	}
	if count != 0 {
		t.Errorf("expected count 0 on JSON failure, got %d", count)
	}
}