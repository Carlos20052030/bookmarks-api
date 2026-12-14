package relay

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
)

// EventPayload is the payload stored in the outbox_events table.
type EventPayload struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	UserID    string            `json:"user_id"`
	OccurredAt string           `json:"occurred_at"`
	Data      map[string]any    `json:"data"`
}

// Publisher defines the interface for publishing events to a transport.
type Publisher interface {
	Publish(evt dispatcher.Event) error
	Close()
}

// RedisPublisher implements Publisher using the existing dispatcher client.
// In a full implementation, this would use Redis Streams via a Redis client.
type RedisPublisher struct {
	client  *dispatcher.Client
	stopped chan struct{}
}

// NewRedisPublisher creates a new Redis publisher.
func NewRedisPublisher(disp *dispatcher.Client) *RedisPublisher {
	return &RedisPublisher{
		client:  disp,
		stopped: make(chan struct{}),
	}
}

// Publish publishes an event. Returns an error if the dispatcher could not
// enqueue the event (e.g. queue full).
func (p *RedisPublisher) Publish(evt dispatcher.Event) error {
	if err := p.client.Publish(evt); err != nil {
		return fmt.Errorf("dispatcher queue full, event dropped: %s", evt.ID)
	}
	return nil
}

// Close stops the publisher.
func (p *RedisPublisher) Close() {
	close(p.stopped)
}

// Relay polls the outbox_events table and publishes unpublished events.
// It runs in a goroutine and must be stopped via the Stop function.
type Relay struct {
	db        *sql.DB
	publisher Publisher
	stopped   chan struct{}
	waitGroup sync.WaitGroup
	stopOnce  sync.Once
}

// NewRelay creates a new Relay that polls the outbox table and publishes
// events using the given publisher.
func NewRelay(db *sql.DB, publisher Publisher) *Relay {
	return &Relay{
		db:        db,
		publisher: publisher,
		stopped:   make(chan struct{}),
	}
}

// Start begins the relay loop. It must be called in a goroutine.
func (r *Relay) Start(ctx context.Context) {
	r.waitGroup.Add(1)
	go func() {
		defer r.waitGroup.Done()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.stopped:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.pollAndPublish(ctx)
			}
		}
	}()
}

// Stop signals the relay to stop and waits for it to finish.
// It is safe to call Stop() multiple times; the channel is closed only once.
func (r *Relay) Stop() {
	r.stopOnce.Do(func() {
		close(r.stopped)
	})
	r.waitGroup.Wait()
}

// CleanupOldEvents removes events that have been published for more than 24 hours.
func (r *Relay) CleanupOldEvents(ctx context.Context) error {
	return CleanupOldEvents(r.db, ctx)
}

// pollAndPublish polls for unpublished events and publishes them.
func (r *Relay) pollAndPublish(ctx context.Context) {
	// Query for events not yet published, ordered by creation time with a limit.
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, event_type, payload, created_at
		FROM outbox_events
		WHERE published_at IS NULL
		ORDER BY created_at ASC LIMIT 25
	`)
	if err != nil {
		slog.Error("relay: failed to query outbox events", "err", err)
		return
	}
	defer rows.Close()

	for rows.Next() {
		var id, eventType, payload string
		var createdAt time.Time
		if err := rows.Scan(&id, &eventType, &payload, &createdAt); err != nil {
			slog.Error("relay: failed to scan outbox event", "err", err, "event_id", id)
			continue
		}

		// Parse the payload into a dispatcher.Event.
		var evt dispatcher.Event
		if err := json.Unmarshal([]byte(payload), &evt); err != nil {
			slog.Error("relay: failed to unmarshal event payload", "err", err, "event_id", id)
			// Do NOT mark as published on parse failure — the event will be retried.
			continue
		}

		// Apply fallbacks if fields are empty/zero.
		if evt.ID == "" {
			evt.ID = id
		}
		if evt.Type == "" {
			evt.Type = eventType
		}
		if evt.OccurredAt.IsZero() {
			evt.OccurredAt = createdAt
		}

		// Publish the event.
		publishErr := r.publisher.Publish(evt)
		if publishErr != nil {
			slog.Error("relay: failed to publish event", "err", publishErr, "event_id", id)
			// Do NOT mark as published on send failure — the event will be retried.
			continue
		}

		// Mark the event as published only after successful publication.
		_, err = r.db.ExecContext(ctx, `
			UPDATE outbox_events SET published_at = NOW() WHERE id = $1
		`, id)
		if err != nil {
			slog.Error("relay: failed to mark event as published", "err", err, "event_id", id)
		}
	}
}

// CleanupOldEvents removes events that have been published for more than 24 hours.
// This should be called periodically as part of the relay maintenance.
func CleanupOldEvents(db *sql.DB, ctx context.Context) error {
	_, err := db.ExecContext(ctx, `
		DELETE FROM outbox_events
		WHERE published_at IS NOT NULL AND created_at < NOW() - INTERVAL '24 hours'
	`)
	if err != nil {
		return fmt.Errorf("cleanup old events: %w", err)
	}
	return nil
}