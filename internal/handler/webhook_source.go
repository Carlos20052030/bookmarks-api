package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

const maxWebhookSourceNameRunes = 100

// WebhookSourceStore is the subset of storage operations the webhook source handler needs.
type WebhookSourceStore interface {
	CreateWebhookSource(ctx context.Context, userID uuid.UUID, name string) (domain.WebhookSource, error)
	ListWebhookSources(ctx context.Context, userID uuid.UUID) ([]domain.WebhookSource, error)
	UpdateWebhookSourceName(ctx context.Context, id, userID uuid.UUID, name string) (domain.WebhookSource, error)
	DeleteWebhookSource(ctx context.Context, id, userID uuid.UUID) error
	SetWebhookSourceSecret(ctx context.Context, id, userID string, ciphertext []byte, keyVersion int16) (time.Time, error)
	ClearWebhookSourceSecret(ctx context.Context, id, userID string) error
}

// WebhookSecretCipher encrypts webhook source signing secrets at rest.
type WebhookSecretCipher interface {
	Encrypt(sourceUUID, plaintext string) (ciphertext []byte, keyVersion int16, err error)
}

var (
	_ WebhookSourceStore  = (*storage.Store)(nil)
	_ WebhookSecretCipher = (*auth.WebhookSecretBox)(nil)
)

type WebhookSourceHandler struct {
	store        WebhookSourceStore
	secretCipher WebhookSecretCipher
	logger       *slog.Logger
}

func NewWebhookSourceHandler(store WebhookSourceStore, logger *slog.Logger) *WebhookSourceHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &WebhookSourceHandler{
		store:  store,
		logger: logger,
	}
}

// WithSecretCipher configures the cipher used to encrypt signing secrets.
// Passing nil (including a typed nil *auth.WebhookSecretBox) disables secret management.
func (h *WebhookSourceHandler) WithSecretCipher(cipher WebhookSecretCipher) *WebhookSourceHandler {
	if box, ok := cipher.(*auth.WebhookSecretBox); ok && box == nil {
		h.secretCipher = nil
		return h
	}
	h.secretCipher = cipher
	return h
}

type webhookSourceNameRequest struct {
	Name string `json:"name"`
}

func validateWebhookSourceName(raw string) (string, string, bool) {
	name := strings.TrimSpace(raw)
	runeCount := utf8.RuneCountInString(name)
	if runeCount == 0 {
		return "", "Nome é obrigatório", false
	}
	if runeCount > maxWebhookSourceNameRunes {
		return "", "Nome deve ter no máximo 100 caracteres", false
	}
	return name, "", true
}

// Create handles POST /webhook-sources.
func (h *WebhookSourceHandler) Create(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	var req webhookSourceNameRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Corpo da requisição não é JSON válido")
		return
	}

	name, msg, ok := validateWebhookSourceName(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_name", msg)
		return
	}

	src, err := h.store.CreateWebhookSource(r.Context(), userID, name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "user not found")
			return
		}
		if errors.Is(err, storage.ErrWebhookSourceLimitReached) {
			writeError(w, http.StatusForbidden, "plan_limit_reached", "Limite de fontes de webhook do plano atingido")
			return
		}
		h.logger.Error("create webhook source", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	writeJSON(w, http.StatusCreated, src)
}

// List handles GET /webhook-sources.
func (h *WebhookSourceHandler) List(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	sources, err := h.store.ListWebhookSources(r.Context(), userID)
	if err != nil {
		h.logger.Error("list webhook sources", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}
	if sources == nil {
		sources = make([]domain.WebhookSource, 0)
	}

	writeJSON(w, http.StatusOK, map[string]any{"sources": sources})
}

// UpdateName handles PATCH /webhook-sources/{id}.
func (h *WebhookSourceHandler) UpdateName(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "ID da fonte inválido")
		return
	}

	var req webhookSourceNameRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Corpo da requisição não é JSON válido")
		return
	}

	name, msg, ok := validateWebhookSourceName(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_name", msg)
		return
	}

	src, err := h.store.UpdateWebhookSourceName(r.Context(), id, userID, name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		h.logger.Error("update webhook source name", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	writeJSON(w, http.StatusOK, src)
}

// Delete handles DELETE /webhook-sources/{id}.
func (h *WebhookSourceHandler) Delete(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "ID da fonte inválido")
		return
	}

	if err := h.store.DeleteWebhookSource(r.Context(), id, userID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		h.logger.Error("delete webhook source", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// SetSecret handles POST /webhook-sources/{id}/secret.
// It generates or rotates the signing secret for the webhook source and returns
// the plaintext secret once.
func (h *WebhookSourceHandler) SetSecret(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	if h.secretCipher == nil {
		writeError(w, http.StatusServiceUnavailable, "signing_unavailable", "signing secrets are not configured")
		return
	}

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid source ID")
		return
	}

	secret, err := auth.GenerateWebhookSigningSecret()
	if err != nil {
		h.logger.Error("generate webhook signing secret", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	normalizedID := id.String()
	ciphertext, keyVersion, err := h.secretCipher.Encrypt(normalizedID, secret)
	if err != nil {
		h.logger.Error("encrypt webhook signing secret", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	updatedAt, err := h.store.SetWebhookSourceSecret(r.Context(), normalizedID, userID.String(), ciphertext, keyVersion)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		h.logger.Error("set webhook source secret", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"secret":            secret,
		"has_secret":        true,
		"secret_updated_at": updatedAt,
	})
}

// DeleteSecret handles DELETE /webhook-sources/{id}/secret.
func (h *WebhookSourceHandler) DeleteSecret(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid source ID")
		return
	}

	if err := h.store.ClearWebhookSourceSecret(r.Context(), id.String(), userID.String()); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		h.logger.Error("clear webhook source secret", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
