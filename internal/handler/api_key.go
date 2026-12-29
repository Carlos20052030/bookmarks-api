package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

const (
	minAPIKeyNameLen = 1
	maxAPIKeyNameLen = 100
)

// APIKeyStore is the subset of storage operations the API key handler needs.
type APIKeyStore interface {
	CreateAPIKey(ctx context.Context, userID uuid.UUID, name, keyPrefix, keyHash, hashVersion string) (domain.APIKey, error)
	ListAPIKeys(ctx context.Context, userID uuid.UUID) ([]domain.APIKey, error)
	RevokeAPIKey(ctx context.Context, userID, id uuid.UUID) error
}

type APIKeyHandler struct {
	Store  APIKeyStore
	pepper []byte
}

// NewAPIKeyHandler creates a new APIKeyHandler with the given store and server pepper.
func NewAPIKeyHandler(store APIKeyStore, pepper []byte) *APIKeyHandler {
	return &APIKeyHandler{
		Store:  store,
		pepper: pepper,
	}
}

// Create handles the POST /api-keys request.
func (h *APIKeyHandler) Create(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Corpo da requisição não é JSON válido")
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Default Key"
	}
	if len(name) < minAPIKeyNameLen {
		writeError(w, http.StatusBadRequest, "invalid_name", "Nome é obrigatório")
		return
	}
	if len(name) > maxAPIKeyNameLen {
		writeError(w, http.StatusBadRequest, "invalid_name", "Nome deve ter no máximo 100 caracteres")
		return
	}

	rawKey, prefix, keyHash, err := auth.GenerateAPIKey(h.pepper)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	key, err := h.Store.CreateAPIKey(r.Context(), userID, name, prefix, keyHash, auth.APIKeyHashVersionV2)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	// Return the raw key ONLY ONCE during creation
	writeJSON(w, http.StatusCreated, map[string]any{
		"key":        key,
		"raw_key":    rawKey, // Client must save this
		"created_at": key.CreatedAt,
	})
}

// List handles the GET /api-keys request.
func (h *APIKeyHandler) List(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	keys, err := h.Store.ListAPIKeys(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	writeJSON(w, http.StatusOK, keys)
}

// Revoke handles the DELETE /api-keys/{id} request.
func (h *APIKeyHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	keyIDStr := r.PathValue("id")
	keyID, err := uuid.Parse(keyIDStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", "ID da chave inválido")
		return
	}

	err = h.Store.RevokeAPIKey(r.Context(), userID, keyID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
