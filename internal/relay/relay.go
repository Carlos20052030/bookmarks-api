package relay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
)

const (
	defaultPollInterval = 2 * time.Second
	defaultSendTimeout  = 5 * time.Second
	defaultMaxAttempts  = 10
	outboxBatchSize     = 25
)

// EventSender synchronously delivers an event to the webhook dispatcher.
type EventSender interface {
	SendEvent(ctx context.Context, evt dispatcher.Event) error
}

// Notifier wakes the outbox relay loop without blocking the caller.
type Notifier interface {
	Notify()
}

// Relay polls the outbox_events table and publishes pending events synchronously
// to the webhook dispatcher with retry and dead-letter handling.
type Relay struct {
	db           *sql.DB
	sender       EventSender
	wake         chan struct{}
	stopped      chan struct{}
	waitGroup    sync.WaitGroup
	stopOnce     sync.Once
	pollInterval time.Duration
	sendTimeout  time.Duration
	maxAttempts  int
	backoff      func(attempt int) time.Duration
}

// Compile-time check that Relay implements Notifier.
var _ Notifier = (*Relay)(nil)

// NewRelay creates a new Relay that drains outbox_events using sender.
func NewRelay(db *sql.DB, sender EventSender) *Relay {
	return &Relay{
		db:           db,
		sender:       sender,
		wake:         make(chan struct{}, 1),
		stopped:      make(chan struct{}),
		pollInterval: defaultPollInterval,
		sendTimeout:  defaultSendTimeout,
		maxAttempts:  defaultMaxAttempts,
		backoff:      defaultBackoff,
	}
}

// Notify signals the relay to poll immediately without blocking the caller.
func (r *Relay) Notify() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Start launches the background relay loop. Call Stop to wait for graceful exit.
func (r *Relay) Start(ctx context.Context) {
	r.waitGroup.Add(1)
	go func() {
		defer r.waitGroup.Done()
		ticker := time.NewTicker(r.pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-r.stopped:
				return
			case <-ctx.Done():
				return
			case <-r.wake:
				r.pollAndPublish(ctx)
			case <-ticker.C:
				r.pollAndPublish(ctx)
			}
		}
	}()
}

// Stop signals the relay to stop and waits for it to finish.
// It is safe to call Stop() multiple times.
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

type outboxRow struct {
	id        string
	eventType string
	payload   string
	createdAt time.Time
	Attempts  int
}

// pollAndPublish fetches pending outbox rows, closes the cursor before doing
// network/DB updates, and delivers each event synchronously.
func (r *Relay) pollAndPublish(ctx context.Context) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, event_type, payload, created_at, attempts
		FROM outbox_events
		WHERE published_at IS NULL
		  AND failed_at IS NULL
		  AND next_attempt_at <= NOW()
		ORDER BY next_attempt_at ASC, created_at ASC
		LIMIT $1
	`, outboxBatchSize)
	if err != nil {
		slog.Error("relay: failed to query outbox events", "err", err)
		return
	}

	pending := make([]outboxRow, 0, outboxBatchSize)
	for rows.Next() {
		var row outboxRow
		if err := rows.Scan(&row.id, &row.eventType, &row.payload, &row.createdAt, &row.Attempts); err != nil {
			slog.Error("relay: failed to scan outbox event", "err", err)
			continue
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		slog.Error("relay: error iterating outbox rows", "err", err)
	}
	if err := rows.Close(); err != nil {
		slog.Error("relay: failed to close outbox rows", "err", err)
	}

	for _, row := range pending {
		if ctx.Err() != nil {
			return
		}

		var evt dispatcher.Event
		if err := json.Unmarshal([]byte(row.payload), &evt); err != nil {
			slog.Error("relay: failed to unmarshal outbox payload, moving to DLQ", "err", err, "event_id", row.id)
			r.markPermanentFailure(ctx, row.id, fmt.Sprintf("unmarshal payload: %v", err))
			continue
		}

		if evt.ID == "" {
			evt.ID = row.id
		}
		if evt.Type == "" {
			evt.Type = row.eventType
		}
		if evt.OccurredAt.IsZero() {
			evt.OccurredAt = row.createdAt
		}

		sendCtx, cancel := context.WithTimeout(ctx, r.sendTimeout)
		sendErr := r.sender.SendEvent(sendCtx, evt)
		cancel()

		if sendErr == nil {
			if _, err := r.db.ExecContext(ctx, `
				UPDATE outbox_events
				SET published_at = NOW()
				WHERE id = $1
			`, row.id); err != nil {
				slog.Error("relay: failed to mark event as published", "err", err, "event_id", row.id)
			}
			continue
		}

		if errors.Is(sendErr, dispatcher.ErrPermanent) {
			slog.Warn("relay: permanent dispatcher error, moving event to DLQ", "err", sendErr, "event_id", row.id)
			r.markPermanentFailure(ctx, row.id, sendErr.Error())
			continue
		}

		nextAttempt := row.Attempts + 1
		var delay time.Duration
		if nextAttempt < r.maxAttempts && r.backoff != nil {
			delay = r.backoff(nextAttempt)
		}
		slog.Warn("relay: retryable dispatcher error", "err", sendErr, "event_id", row.id, "attempt", nextAttempt, "retry_in", delay)
		r.recordRetryableFailure(ctx, row.id, sendErr.Error(), delay)
	}
}

func (r *Relay) markPermanentFailure(ctx context.Context, id, errMsg string) {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE outbox_events
		SET attempts = attempts + 1,
		    last_error = $2,
		    failed_at = NOW()
		WHERE id = $1
	`, id, errMsg); err != nil {
		slog.Error("relay: failed to mark permanent outbox failure", "err", err, "event_id", id)
	}
}

func (r *Relay) recordRetryableFailure(ctx context.Context, id, lastError string, delay time.Duration) {
	delayMs := delay.Milliseconds()
	if delayMs < 0 {
		delayMs = 0
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE outbox_events
		SET attempts = attempts + 1,
		    last_error = $2,
		    failed_at = CASE WHEN attempts + 1 >= $3 THEN NOW() ELSE failed_at END,
		    next_attempt_at = CASE
		        WHEN attempts + 1 >= $3 THEN NOW()
		        ELSE NOW() + ($4 * INTERVAL '1 millisecond')
		    END
		WHERE id = $1
	`, id, lastError, r.maxAttempts, delayMs); err != nil {
		slog.Error("relay: failed to record retryable outbox failure", "err", err, "event_id", id)
	}
}

// CleanupOldEvents removes events that were published more than 24 hours ago.
// Dead-letter rows (failed_at IS NOT NULL) and pending rows are preserved.
func CleanupOldEvents(db *sql.DB, ctx context.Context) error {
	_, err := db.ExecContext(ctx, `
		DELETE FROM outbox_events
		WHERE published_at IS NOT NULL
		  AND failed_at IS NULL
		  AND published_at < NOW() - INTERVAL '24 hours'
	`)
	if err != nil {
		return fmt.Errorf("cleanup old events: %w", err)
	}
	return nil
}
