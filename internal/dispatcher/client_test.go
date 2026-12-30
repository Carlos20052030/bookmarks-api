package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCountUserWebhooks_Success(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"count": 3}`))
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "test-token")
	defer c.Close()

	count, err := c.CountUserWebhooks(context.Background(), "user-123")
	if err != nil {
		t.Errorf("expected no error, got: %v", err)
	}
	if count != 3 {
		t.Errorf("expected count 3, got %d", count)
	}
}

func TestCountUserWebhooks_Non200Status(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error": "internal"}`))
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "test-token")
	defer c.Close()

	count, err := c.CountUserWebhooks(context.Background(), "user-123")
	if err == nil {
		t.Error("expected error for non-200 status, got nil")
	}
	if count != 0 {
		t.Errorf("expected count 0 on error, got %d", count)
	}
}

func TestCountUserWebhooks_JSONFailure(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not json at all"))
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "test-token")
	defer c.Close()

	count, err := c.CountUserWebhooks(context.Background(), "user-123")
	if err == nil {
		t.Error("expected error for invalid JSON, got nil")
	}
	if count != 0 {
		t.Errorf("expected count 0 on JSON failure, got %d", count)
	}
}

func TestSendEvent_SuccessStatuses(t *testing.T) {
	occurredAt := time.Date(2026, 10, 16, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		statusCode int
		respBody   string
	}{
		{
			name:       "202 accepted",
			statusCode: http.StatusAccepted,
			respBody:   `{"status":"accepted","deliveries_created":1}`,
		},
		{
			name:       "200 duplicate",
			statusCode: http.StatusOK,
			respBody:   `{"status":"duplicate"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotToken, gotContentType string
			var gotBody []byte

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotToken = r.Header.Get("X-Ingest-Token")
				gotContentType = r.Header.Get("Content-Type")
				gotBody, _ = io.ReadAll(r.Body)
				w.WriteHeader(tc.statusCode)
				_, _ = w.Write([]byte(tc.respBody))
			}))
			defer ts.Close()

			c := NewClient(ts.URL, "secret-ingest-token")
			defer c.Close()

			evt := Event{
				ID:         "01931a4c-1234-7abc-89ab-000000000001",
				Type:       "webhook.stripe",
				UserID:     "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				OccurredAt: occurredAt,
				Data:       json.RawMessage(`{"url":"https://example.com"}`),
			}

			if err := c.SendEvent(context.Background(), evt); err != nil {
				t.Fatalf("SendEvent() error = %v, want nil", err)
			}

			if gotMethod != http.MethodPost {
				t.Errorf("method = %q, want %q", gotMethod, http.MethodPost)
			}
			if gotPath != "/events" {
				t.Errorf("path = %q, want %q", gotPath, "/events")
			}
			if gotToken != "secret-ingest-token" {
				t.Errorf("X-Ingest-Token = %q, want %q", gotToken, "secret-ingest-token")
			}
			if gotContentType != "application/json" {
				t.Errorf("Content-Type = %q, want %q", gotContentType, "application/json")
			}

			var decoded Event
			if err := json.Unmarshal(gotBody, &decoded); err != nil {
				t.Fatalf("unmarshal sent body: %v", err)
			}
			if decoded.ID != evt.ID || decoded.Type != evt.Type || decoded.UserID != evt.UserID {
				t.Errorf("decoded envelope mismatch: got %+v, want %+v", decoded, evt)
			}
			if !decoded.OccurredAt.Equal(occurredAt) {
				t.Errorf("occurred_at = %v, want %v", decoded.OccurredAt, occurredAt)
			}
			if string(decoded.Data) != `{"url":"https://example.com"}` {
				t.Errorf("data = %s, want %s", string(decoded.Data), `{"url":"https://example.com"}`)
			}
		})
	}
}

func TestSendEvent_DataNormalizationAndNonObjectJSON(t *testing.T) {
	tests := []struct {
		name     string
		input    json.RawMessage
		wantData string
	}{
		{
			name:     "nil data becomes empty object",
			input:    nil,
			wantData: `{}`,
		},
		{
			name:     "empty bytes becomes empty object",
			input:    json.RawMessage(""),
			wantData: `{}`,
		},
		{
			name:     "null data becomes empty object",
			input:    json.RawMessage(" null "),
			wantData: `{}`,
		},
		{
			name:     "json array is preserved",
			input:    json.RawMessage(`[1,"two",true]`),
			wantData: `[1,"two",true]`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody []byte
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotBody, _ = io.ReadAll(r.Body)
				w.WriteHeader(http.StatusAccepted)
			}))
			defer ts.Close()

			c := NewClient(ts.URL, "token")
			defer c.Close()

			err := c.SendEvent(context.Background(), Event{
				ID:         "01931a4c-1234-7abc-89ab-000000000001",
				Type:       "webhook.test",
				UserID:     "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				OccurredAt: time.Now().UTC(),
				Data:       tc.input,
			})
			if err != nil {
				t.Fatalf("SendEvent() error = %v, want nil", err)
			}

			var decoded struct {
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(gotBody, &decoded); err != nil {
				t.Fatalf("unmarshal body: %v", err)
			}
			if string(decoded.Data) != tc.wantData {
				t.Errorf("sent data = %s, want %s", string(decoded.Data), tc.wantData)
			}
		})
	}
}

func TestSendEvent_PermanentErrors(t *testing.T) {
	statuses := []int{
		http.StatusBadRequest,
		http.StatusUnprocessableEntity,
	}

	for _, code := range statuses {
		t.Run(http.StatusText(code), func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"error":"invalid payload"}`))
			}))
			defer ts.Close()

			c := NewClient(ts.URL, "token")
			defer c.Close()

			err := c.SendEvent(context.Background(), Event{
				ID:         "01931a4c-1234-7abc-89ab-000000000001",
				Type:       "webhook.test",
				UserID:     "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				OccurredAt: time.Now().UTC(),
				Data:       json.RawMessage(`{}`),
			})
			if err == nil {
				t.Fatalf("SendEvent() error = nil, want permanent error for status %d", code)
			}
			if !errors.Is(err, ErrPermanent) {
				t.Errorf("errors.Is(err, ErrPermanent) = false for status %d (err=%v)", code, err)
			}
		})
	}
}

func TestSendEvent_RetryableErrors(t *testing.T) {
	statuses := []int{
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
	}

	for _, code := range statuses {
		t.Run(http.StatusText(code), func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`temporary failure`))
			}))
			defer ts.Close()

			c := NewClient(ts.URL, "token")
			defer c.Close()

			err := c.SendEvent(context.Background(), Event{
				ID:         "01931a4c-1234-7abc-89ab-000000000001",
				Type:       "webhook.test",
				UserID:     "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				OccurredAt: time.Now().UTC(),
				Data:       json.RawMessage(`{}`),
			})
			if err == nil {
				t.Fatalf("SendEvent() error = nil, want retryable error for status %d", code)
			}
			if errors.Is(err, ErrPermanent) {
				t.Errorf("errors.Is(err, ErrPermanent) = true for retryable status %d (err=%v)", code, err)
			}
		})
	}
}

func TestSendEvent_TimeoutAndNetworkErrorAreRetryable(t *testing.T) {
	t.Run("context timeout", func(t *testing.T) {
		release := make(chan struct{})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(release)
			ts.Close()
		}()

		c := NewClient(ts.URL, "token")
		defer c.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		err := c.SendEvent(ctx, Event{
			ID:         "01931a4c-1234-7abc-89ab-000000000001",
			Type:       "webhook.test",
			UserID:     "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
			OccurredAt: time.Now().UTC(),
			Data:       json.RawMessage(`{}`),
		})
		if err == nil {
			t.Fatal("SendEvent() error = nil, want timeout error")
		}
		if errors.Is(err, ErrPermanent) {
			t.Errorf("timeout error should be retryable, got permanent: %v", err)
		}
	})

	t.Run("network connection refused", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		closedURL := ts.URL
		ts.Close()

		c := NewClient(closedURL, "token")
		defer c.Close()

		err := c.SendEvent(context.Background(), Event{
			ID:         "01931a4c-1234-7abc-89ab-000000000001",
			Type:       "webhook.test",
			UserID:     "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
			OccurredAt: time.Now().UTC(),
			Data:       json.RawMessage(`{}`),
		})
		if err == nil {
			t.Fatal("SendEvent() error = nil, want network error")
		}
		if errors.Is(err, ErrPermanent) {
			t.Errorf("network error should be retryable, got permanent: %v", err)
		}
	})
}
