package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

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
}

var _ WebhookSourceStore = (*storage.Store)(nil)

type WebhookSourceHandler struct {
	store  WebhookSourceStore
	logger *slog.Logger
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
