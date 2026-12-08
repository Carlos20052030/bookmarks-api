package handler

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

const (
	minAPIKeyNameLen = 1
	maxAPIKeyNameLen = 100
)

type APIKeyHandler struct {
	Store *storage.Store
}

// NewAPIKeyHandler creates a new APIKeyHandler with the given store.
func NewAPIKeyHandler(store *storage.Store) *APIKeyHandler {
	return &APIKeyHandler{
		Store: store,
	}
}

// GenerateRandomKey creates a raw key and its bcrypt hash of SHA-256.
// Also returns the key prefix (first 8 hex chars after "nuntix_live_") for efficient lookup.
// Uses SHA-256 pre-hashing before bcrypt to handle bcrypt's 72-byte input limit.
func GenerateRandomKey() (rawKey, prefix, bcryptHash string, err error) {
	b := make([]byte, 32)
	_, err = rand.Read(b)
	if err != nil {
		return "", "", "", err
	}
	rawKey = "nuntix_live_" + hex.EncodeToString(b)
	// Prefix for efficient lookup: "nuntix_live_" + first 8 hex chars
	prefix = "nuntix_live_" + hex.EncodeToString(b)[:8]

	// Pre-hash with SHA-256 to fit within bcrypt's 72-byte limit
	shaHash := sha256.Sum256([]byte(rawKey))
	shaHex := hex.EncodeToString(shaHash[:])

	hash, err := bcrypt.GenerateFromPassword([]byte(shaHex), bcrypt.DefaultCost)
	if err != nil {
		return "", "", "", err
	}
	bcryptHash = string(hash)

	return rawKey, prefix, bcryptHash, nil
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

	rawKey, prefix, bcryptHash, err := GenerateRandomKey()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	key, err := h.Store.CreateAPIKey(r.Context(), userID, name, prefix, bcryptHash)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	// Return the raw key ONLY ONCE during creation
	writeJSON(w, http.StatusCreated, map[string]any{
		"key":        key,
		"raw_key":    rawKey, // Client must save this
		"created_at": time.Now(),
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
		if err == storage.ErrNotFound {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}