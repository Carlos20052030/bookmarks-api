package relay

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

const (
	maxBodySize               = 60 << 10 // 60 KiB incoming request body limit
	maxDispatcherEnvelopeSize = 64 << 10 // 64 KiB webhook-dispatcher POST /events limit
	webhookSignatureHeader    = "X-Webhook-Signature"
)

// WebhookSecretDecryptor decrypts webhook source signing secrets for ingest verification.
type WebhookSecretDecryptor interface {
	Decrypt(sourceUUID string, ciphertext []byte, keyVersion int16) (string, error)
}

var _ WebhookSecretDecryptor = (*auth.WebhookSecretBox)(nil)

// relayEvent is the JSON payload received from an external webhook source.
// user_id is never accepted in the body; it is always resolved from source_id.
type relayEvent struct {
	Type       string          `json:"type"`
	OccurredAt string          `json:"occurred_at"`
	Data       json.RawMessage `json:"data"`
}

// RelayHandler handles POST /in/{source_id} webhook relay endpoints.
type RelayHandler struct {
	store        *storage.Store
	notifier     Notifier
	secretCipher WebhookSecretDecryptor
}

// NewRelayHandler creates a new RelayHandler. notifier may be nil in tests.
func NewRelayHandler(store *storage.Store, notifier Notifier) *RelayHandler {
	return &RelayHandler{
		store:    store,
		notifier: notifier,
	}
}

// WithSecretCipher configures the cipher used to decrypt webhook source signing secrets.
// Passing nil (including a typed nil *auth.WebhookSecretBox) leaves decryption disabled.
func (h *RelayHandler) WithSecretCipher(cipher WebhookSecretDecryptor) *RelayHandler {
	if box, ok := cipher.(*auth.WebhookSecretBox); ok && box == nil {
		h.secretCipher = nil
		return h
	}
	h.secretCipher = cipher
	return h
}

// RegisterRoutes registers the POST /in/{source_id} route on the given mux.
func (h *RelayHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /in/{source_id}", h.ServeHTTP)
}

func normalizeRawData(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("{}")
	}
	return raw
}

// ServeHTTP implements http.Handler.
func (h *RelayHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sourceID := r.PathValue("source_id")
	if sourceID == "" {
		middleware.WriteErrorJSON(w, http.StatusBadRequest, "missing_source_id", "source_id is required")
		return
	}

	ctx := r.Context()
	info, err := h.store.ResolveWebhookSourceForIngest(ctx, sourceID)
	if err != nil {
		if errors.Is(err, storage.ErrSourceIDNotFound) {
			middleware.WriteErrorJSON(w, http.StatusNotFound, "source_not_found", "source_id not found")
			return
		}
		slog.Error("relay: failed to resolve webhook source from source_id", "source_id", sourceID, "err", err)
		middleware.WriteErrorJSON(w, http.StatusInternalServerError, "resolve_error", "failed to resolve user_id")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			middleware.WriteErrorJSON(w, http.StatusRequestEntityTooLarge, "body_too_large", "Payload exceeds maximum size of 60 KiB")
			return
		}
		middleware.WriteErrorJSON(w, http.StatusBadRequest, "read_error", "failed to read request body")
		return
	}
	if len(bodyBytes) > maxBodySize {
		middleware.WriteErrorJSON(w, http.StatusRequestEntityTooLarge, "body_too_large", "Payload exceeds maximum size of 60 KiB")
		return
	}

	if len(info.SigningSecretCiphertext) > 0 {
		if h.secretCipher == nil || !info.SigningSecretKeyVersion.Valid {
			slog.Error("relay: signing secret configured but verification cipher is unavailable", "source_id", sourceID)
			middleware.WriteErrorJSON(w, http.StatusInternalServerError, "signing_unavailable", "webhook signature verification is unavailable")
			return
		}
		secret, err := h.secretCipher.Decrypt(info.ID, info.SigningSecretCiphertext, info.SigningSecretKeyVersion.Int16)
		if err != nil {
			slog.Error("relay: failed to decrypt webhook signing secret", "source_id", sourceID, "err", err)
			middleware.WriteErrorJSON(w, http.StatusInternalServerError, "signing_unavailable", "webhook signature verification is unavailable")
			return
		}
		if err := auth.VerifyWebhookSignature(secret, bodyBytes, r.Header.Get(webhookSignatureHeader)); err != nil {
			if errors.Is(err, auth.ErrMissingWebhookSignature) {
				middleware.WriteErrorJSON(w, http.StatusUnauthorized, "missing_signature", "X-Webhook-Signature header is required")
				return
			}
			middleware.WriteErrorJSON(w, http.StatusUnauthorized, "invalid_signature", "invalid webhook signature")
			return
		}
	}

	var evt relayEvent
	if err := json.Unmarshal(bodyBytes, &evt); err != nil {
		slog.Error("relay: failed to unmarshal event payload", "err", err)
		middleware.WriteErrorJSON(w, http.StatusBadRequest, "invalid_json", "invalid JSON payload")
		return
	}

	if evt.Type == "" {
		evt.Type = "webhook." + strings.ToLower(sourceID)
	}

	occurredAt := time.Now().UTC()
	if evt.OccurredAt != "" {
		parsed, err := time.Parse(time.RFC3339Nano, evt.OccurredAt)
		if err != nil {
			middleware.WriteErrorJSON(w, http.StatusBadRequest, "invalid_occurred_at", "occurred_at must be a valid RFC 3339 timestamp")
			return
		}
		occurredAt = parsed.UTC()
	}

	data := normalizeRawData(evt.Data)
	eventID := uuid.NewString()

	// Validate that the serialized dispatcher envelope fits within the 64 KiB
	// limit of webhook-dispatcher before opening a transaction or persisting.
	envelope := dispatcher.Event{
		ID:         eventID,
		Type:       evt.Type,
		UserID:     info.UserID,
		OccurredAt: occurredAt,
		Data:       data,
	}
	envelopeBytes, err := json.Marshal(envelope)
	if err != nil {
		slog.Error("relay: failed to marshal dispatcher envelope", "err", err)
		middleware.WriteErrorJSON(w, http.StatusBadRequest, "invalid_json", "failed to serialize event payload")
		return
	}
	if len(envelopeBytes) > maxDispatcherEnvelopeSize {
		middleware.WriteErrorJSON(w, http.StatusRequestEntityTooLarge, "body_too_large", "Serialized event envelope exceeds maximum size of 64 KiB")
		return
	}

	tx, err := h.store.DB().BeginTx(ctx, nil)
	if err != nil {
		slog.Error("relay: failed to begin transaction", "err", err)
		middleware.WriteErrorJSON(w, http.StatusInternalServerError, "db_error", "failed to begin database transaction")
		return
	}

	persistedID, err := h.store.InsertOutboxEvent(ctx, tx, storage.OutboxEventPayload{
		ID:         eventID,
		Type:       evt.Type,
		UserID:     info.UserID,
		OccurredAt: occurredAt,
		Data:       data,
	})
	if err != nil {
		slog.Error("relay: failed to insert outbox event", "err", err, "event_id", eventID)
		if rbErr := tx.Rollback(); rbErr != nil {
			slog.Error("relay: failed to rollback transaction after insert error", "err", rbErr)
		}
		middleware.WriteErrorJSON(w, http.StatusInternalServerError, "db_error", "failed to persist event")
		return
	}

	if err := tx.Commit(); err != nil {
		slog.Error("relay: failed to commit transaction", "err", err, "event_id", persistedID)
		middleware.WriteErrorJSON(w, http.StatusInternalServerError, "db_error", "failed to persist event")
		return
	}

	if h.notifier != nil {
		h.notifier.Notify()
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	if err := json.NewEncoder(w).Encode(map[string]string{
		"event_id": persistedID,
		"status":   "accepted",
	}); err != nil {
		slog.Error("relay: failed to write response", "err", err)
	}
}
