package relay

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"log/slog"
)

// relayEvent is the JSON payload received from the external source.
// We keep it separate from the DB payload to avoid including user_id in the
// body (the spec says: "never accept user_id in body").
type relayEvent struct {
	Type      string            `json:"type"`
	OccurredAt string          `json:"occurred_at"`
	Data      map[string]any    `json:"data"`
}

// RelayHandler handles POST /in/{source_id} webhook relay endpoints.
type RelayHandler struct {
	store     *storage.Store
	dispatcher *dispatcher.Client
	mu        sync.Mutex
}

// NewRelayHandler creates a new RelayHandler.
func NewRelayHandler(store *storage.Store, disp *dispatcher.Client) *RelayHandler {
	return &RelayHandler{
		store:     store,
		dispatcher: disp,
	}
}

// RegisterRoutes registers the POST /in/{source_id} route on the given mux.
func (h *RelayHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /in/{source_id}", h.ServeHTTP)
}

// ServeHTTP implements http.Handler.
func (h *RelayHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Extract source_id from the URL path.
	// The route pattern is POST /in/{source_id}
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 3 || parts[1] != "in" {
		middleware.WriteErrorJSON(w, http.StatusBadRequest, "invalid_url", "Invalid URL format. Expected POST /in/{source_id}")
		return
	}
	sourceID := parts[2]
	if sourceID == "" {
		middleware.WriteErrorJSON(w, http.StatusBadRequest, "missing_source_id", "source_id is required")
		return
	}

	// Resolve user_id from source_id in the database.
	ctx := r.Context()
	userID, err := h.store.ResolveUserIDBySourceID(ctx, sourceID)
	if err != nil {
		if errors.Is(err, storage.ErrSourceIDNotFound) {
			middleware.WriteErrorJSON(w, http.StatusNotFound, "source_not_found", "source_id not found")
			return
		}
		slog.Error("relay: failed to resolve user_id from source_id", "source_id", sourceID, "err", err)
		middleware.WriteErrorJSON(w, http.StatusInternalServerError, "resolve_error", "failed to resolve user_id")
		return
	}

	// Read and validate the request body size (strict 256 KB limit).
	const maxBodySize = 256 * 1024 // 256 KB
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, maxBodySize+1))
	if err != nil {
		middleware.WriteErrorJSON(w, http.StatusBadRequest, "read_error", "failed to read request body")
		return
	}

	// Check if the body exceeds the limit.
	if len(bodyBytes) > maxBodySize {
		middleware.WriteErrorJSON(w, http.StatusRequestEntityTooLarge, "body_too_large", "Payload exceeds maximum size of 256 KB")
		return
	}

	// Parse the relay event payload.
	var evt relayEvent
	if err := json.Unmarshal(bodyBytes, &evt); err != nil {
		slog.Error("relay: failed to unmarshal event payload", "err", err)
		middleware.WriteErrorJSON(w, http.StatusBadRequest, "invalid_json", "invalid JSON payload")
		return
	}

	// Ensure we have a type; if not, default based on source_id or use a generic type.
	if evt.Type == "" {
		evt.Type = "webhook." + strings.ToLower(sourceID)
	}

	// Normalize Data: if nil (e.g. JSON had no "data" key), use empty map so it
	// never marshals as "data": null. The storage layer also has a fallback, but
	// we normalize here early so the same value flows through to the dispatcher.
	if evt.Data == nil {
		evt.Data = make(map[string]any)
	}

	// Persist the event to outbox_events BEFORE responding.
	// We use a transaction to ensure atomicity.
	tx, err := h.store.DB().BeginTx(ctx, nil)
	if err != nil {
		slog.Error("relay: failed to begin transaction", "err", err)
		middleware.WriteErrorJSON(w, http.StatusInternalServerError, "db_error", "failed to begin database transaction")
		return
	}

	// Generate a unique event ID.
	eventID := uuid.NewString()

	// Prepare the outbox event payload using the shared struct from storage.
	outboxPayload := storage.OutboxEventPayload{
		ID:        eventID,
		Type:      evt.Type,
		UserID:    userID.String(),
		OccurredAt: evt.OccurredAt,
		Data:      evt.Data,
	}

	// Use a local variable for data to ensure we always have a non-nil map
	// for both the outbox insert and the dispatcher payload.
	data := evt.Data

	if _, err := h.store.InsertOutboxEvent(ctx, tx, outboxPayload.Type, outboxPayload.UserID, data); err != nil {
		slog.Error("relay: failed to insert outbox event", "err", err, "event_id", eventID)
		if rbErr := tx.Rollback(); rbErr != nil {
			slog.Error("relay: failed to rollback transaction after insert error", "err", rbErr)
		}
		middleware.WriteErrorJSON(w, http.StatusInternalServerError, "db_error", "failed to persist event")
		return
	}

	// Commit the transaction now that the outbox event is persisted.
	if err := tx.Commit(); err != nil {
		slog.Error("relay: failed to commit transaction", "err", err, "event_id", eventID)
		middleware.WriteErrorJSON(w, http.StatusInternalServerError, "db_error", "failed to persist event")
		return
	}

	// Forward to webhook-dispatcher via X-Ingest-Token.
	// The user_id is resolved from source_id in the database (never from the request body).
	dispatcherEvt := dispatcher.Event{
		ID:        eventID,
		Type:      evt.Type,
		UserID:    userID.String(),
		OccurredAt: time.Now().UTC(),
		Data:      data,
	}

	if err := h.dispatcher.Publish(dispatcherEvt); err != nil {
		slog.Warn("relay: failed to forward to dispatcher, but event is persisted", "err", err, "event_id", eventID)
		// The event is already persisted, so we can still return 202.
		// The dispatcher will retry or the event can be replayed from /deliveries.
	}

	// Return 202 Accepted with { "event_id", "status": "accepted" }.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	if err := json.NewEncoder(w).Encode(map[string]string{
		"event_id": eventID,
		"status":   "accepted",
	}); err != nil {
		slog.Error("relay: failed to write response", "err", err)
	}
}