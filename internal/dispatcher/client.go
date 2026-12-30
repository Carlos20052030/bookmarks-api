package dispatcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// ErrPermanent indicates that the webhook-dispatcher rejected an event with a
// non-retryable client error (e.g., 400 Bad Request or 422 Unprocessable Entity).
var ErrPermanent = errors.New("dispatcher permanent error")

// StatusError represents an unexpected HTTP status returned by the dispatcher.
type StatusError struct {
	StatusCode int
	Body       string
	Permanent  bool
}

func (e *StatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("dispatcher returned status %d: %s", e.StatusCode, e.Body)
	}
	return fmt.Sprintf("dispatcher returned status %d", e.StatusCode)
}

func (e *StatusError) Unwrap() error {
	if e.Permanent {
		return ErrPermanent
	}
	return nil
}

// Event is the payload sent to the webhook-dispatcher.
type Event struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	UserID     string          `json:"user_id"`
	OccurredAt time.Time       `json:"occurred_at"`
	Data       json.RawMessage `json:"data"`
}

// Publisher is the interface for publishing events.
// This allows using a fake implementation in tests.
type Publisher interface {
	Publish(Event) error
}

// Client communicates with the webhook-dispatcher service.
type Client struct {
	url      string
	token    string
	events   chan Event
	http     *http.Client
	sendHTTP *http.Client
}

// Compile-time check that Client implements Publisher.
var _ Publisher = (*Client)(nil)

// NewClient starts the background workers. Caller must call Close when shutting down.
func NewClient(url, token string) *Client {
	c := &Client{
		url:    url,
		token:  token,
		events: make(chan Event, 256), // Bounded channel as per scope.
		http: &http.Client{
			Timeout: 2 * time.Second, // Short timeout for CountUserWebhooks and fire-and-forget.
		},
		sendHTTP: &http.Client{}, // Deadline is controlled by caller context in SendEvent.
	}

	// Start 2 workers.
	for i := 0; i < 2; i++ {
		go c.worker()
	}

	return c
}

// normalizeData ensures absent, empty, or null JSON data becomes an empty object {}.
func normalizeData(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("{}")
	}
	return raw
}

// SendEvent synchronously delivers an event to POST /events on the dispatcher.
// HTTP 200 (duplicate) and 202 (accepted) succeed. HTTP 400 and 422 return an
// error matching ErrPermanent; all other non-2xx statuses, timeouts, and network
// errors return a retryable error.
func (c *Client) SendEvent(ctx context.Context, evt Event) error {
	evt.Data = normalizeData(evt.Data)

	body, err := json.Marshal(evt)
	if err != nil {
		return fmt.Errorf("%w: marshal event: %w", ErrPermanent, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"/events", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create dispatcher request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Ingest-Token", c.token)

	resp, err := c.sendHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("dispatcher request failed: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted {
		return nil
	}

	snippetBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	snippet := strings.TrimSpace(string(snippetBytes))

	permanent := resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity
	return &StatusError{
		StatusCode: resp.StatusCode,
		Body:       snippet,
		Permanent:  permanent,
	}
}

// Publish attempts to enqueue an event. If the channel is full, it drops
// the event and returns an error. It never blocks the caller.
func (c *Client) Publish(evt Event) error {
	select {
	case c.events <- evt:
		return nil
	default:
		slog.Warn("dispatcher queue full, dropping event", "event_id", evt.ID, "type", evt.Type)
		return fmt.Errorf("dispatcher queue full, event dropped: %s", evt.ID)
	}
}

func (c *Client) worker() {
	for evt := range c.events {
		c.send(evt)
	}
}

func (c *Client) send(evt Event) {
	evt.Data = normalizeData(evt.Data)
	body, err := json.Marshal(evt)
	if err != nil {
		slog.Error("failed to marshal event", "err", err, "event_id", evt.ID)
		return
	}

	// Use context.Background() because the HTTP request that triggered this
	// may already be finished and its context canceled.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, c.url+"/events", bytes.NewReader(body))
	if err != nil {
		slog.Error("failed to create dispatcher request", "err", err)
		return
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Ingest-Token", c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		slog.Error("dispatcher request failed", "err", err, "event_id", evt.ID)
		return
	}
	defer resp.Body.Close()

	// We log non-2xx responses but don't retry. The dispatcher is fire-and-forget
	// from the Bookmarks API's perspective.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		slog.Warn("dispatcher rejected event", "status", resp.StatusCode, "event_id", evt.ID)
	}
}

// Close stops the workers gracefully.
func (c *Client) Close() {
	close(c.events)
}

// CountUserWebhooks returns the number of webhooks for a user by calling
// the dispatcher's internal API. It uses a 2-second timeout.
func (c *Client) CountUserWebhooks(ctx context.Context, userID string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/internal/users/"+userID+"/webhooks/count", nil)
	if err != nil {
		return 0, fmt.Errorf("failed to create count webhooks request: %w", err)
	}

	req.Header.Set("X-Ingest-Token", c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("dispatcher count webhooks request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("dispatcher returned non-200 status: %s", resp.Status)
	}

	var count struct {
		Count int `json:"count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&count); err != nil {
		return 0, fmt.Errorf("failed to decode count response: %w", err)
	}

	return count.Count, nil
}
