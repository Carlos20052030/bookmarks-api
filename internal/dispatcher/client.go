package dispatcher

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// Event is the payload sent to the webhook-dispatcher.
type Event struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	UserID     string         `json:"user_id"`
	OccurredAt time.Time      `json:"occurred_at"`
	Data       map[string]any `json:"data"`
}

// Publisher is the interface for publishing events.
// This allows using a fake implementation in tests.
type Publisher interface {
	Publish(Event) error
}

// Client sends events asynchronously so the main API request is never blocked.
type Client struct {
	url    string
	token  string
	events chan Event
	http   *http.Client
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
			Timeout: 2 * time.Second, // Short timeout. Fire-and-forget.
		},
	}

	// Start 2 workers.
	for i := 0; i < 2; i++ {
		go c.worker()
	}

	return c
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
