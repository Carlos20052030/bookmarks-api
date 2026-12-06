package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

const (
	defaultLimit = 20
	maxLimit     = 100
)

// BookmarkStore is the subset of storage operations the bookmark handler needs.
type BookmarkStore interface {
	CreateBookmark(ctx context.Context, userID uuid.UUID, url, title string) (domain.Bookmark, error)
	GetBookmarkByID(ctx context.Context, userID, id uuid.UUID) (domain.Bookmark, error)
	ListBookmarks(ctx context.Context, userID uuid.UUID, limit, offset int, tagID uuid.UUID) ([]domain.Bookmark, error)
	UpdateBookmark(ctx context.Context, userID, id uuid.UUID, url, title string) (domain.Bookmark, error)
	DeleteBookmark(ctx context.Context, userID, id uuid.UUID) error
	ListBookmarkTags(ctx context.Context, userID, bookmarkID uuid.UUID) ([]domain.Tag, error)
	AttachTag(ctx context.Context, userID, bookmarkID, tagID uuid.UUID) error
	DetachTag(ctx context.Context, userID, bookmarkID, tagID uuid.UUID) error
}

// Fetcher retrieves a page title. Returns "" with no error when the page
// has no title. Errors are for transport-level failures only.
type Fetcher interface {
	FetchTitle(ctx context.Context, url string) (string, error)
}

type BookmarkHandler struct {
	store      BookmarkStore
	fetcher    Fetcher
	dispatcher dispatcher.Publisher
	logger     *slog.Logger
}

func NewBookmarkHandler(store BookmarkStore, fetcher Fetcher, disp dispatcher.Publisher, logger *slog.Logger) *BookmarkHandler {
	return &BookmarkHandler{store: store, fetcher: fetcher, dispatcher: disp, logger: logger}
}

// --- request / response types ---

type bookmarkRequest struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

type tagResponse struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type bookmarkResponse struct {
	ID        uuid.UUID     `json:"id"`
	URL       string        `json:"url"`
	Title     string        `json:"title"`
	Tags      []tagResponse `json:"tags"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

type bookmarkListResponse struct {
	Bookmarks []bookmarkResponse `json:"bookmarks"`
	Limit     int                `json:"limit"`
	Offset    int                `json:"offset"`
}

// --- helpers ---

// toBookmarkResponse converts a domain.Bookmark into the API shape.
// Tags may be nil for list responses.
func toBookmarkResponse(b domain.Bookmark, tags []domain.Tag) bookmarkResponse {
	out := bookmarkResponse{
		ID:        b.ID,
		URL:       b.URL,
		Title:     b.Title,
		Tags:      make([]tagResponse, 0, len(tags)),
		CreatedAt: b.CreatedAt,
		UpdatedAt: b.UpdatedAt,
	}
	for _, t := range tags {
		out.Tags = append(out.Tags, tagResponse{ID: t.ID, Name: t.Name})
	}
	return out
}

// validURL accepts only absolute http/https URLs.
func validURL(raw string) bool {
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return u.Host != ""
}

// parseID extracts a UUID from a path parameter. Writes 404 and returns
// false when the path value is missing or malformed — a malformed ID
// cannot possibly identify a real resource.
func parseID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	raw := r.PathValue(name)
	id, err := uuid.Parse(raw)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "")
		return uuid.Nil, false
	}
	return id, true
}

// --- handlers ---

// Create handles POST /bookmarks.
func (h *BookmarkHandler) Create(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	var req bookmarkRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Corpo da requisição não é JSON válido")
		return
	}

	req.URL = strings.TrimSpace(req.URL)
	req.Title = strings.TrimSpace(req.Title)
	if !validURL(req.URL) {
		writeError(w, http.StatusBadRequest, "invalid_url", "URL deve ser um endereço http ou https absoluto")
		return
	}

	// Best-effort title fetch: if the user did not provide a title and the
	// page is reachable, use the page's <title>. Any failure (timeout,
	// blocked address, no title) silently leaves the title empty.
	if req.Title == "" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if title, err := h.fetcher.FetchTitle(ctx, req.URL); err != nil {
			h.logger.Debug("title fetch failed", "url", req.URL, "err", err)
		} else if title != "" {
			req.Title = title
		}
	}

	bm, err := h.store.CreateBookmark(r.Context(), userID, req.URL, req.Title)
	if err != nil {
		h.logger.Error("create bookmark", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	if h.dispatcher != nil {
		h.dispatcher.Publish(dispatcher.Event{
			ID:         uuid.New().String(),
			Type:       "push",
			UserID:     userID.String(),
			OccurredAt: time.Now().UTC(),
			Data: map[string]any{
				"id":    bm.ID.String(),
				"url":   bm.URL,
				"title": bm.Title,
			},
		})
	}

	writeJSON(w, http.StatusCreated, toBookmarkResponse(bm, nil))
}

// Get handles GET /bookmarks/{id}.
func (h *BookmarkHandler) Get(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	id, ok := parseID(w, r, "id")
	if !ok {
		return
	}

	bm, err := h.store.GetBookmarkByID(r.Context(), userID, id)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		h.logger.Error("get bookmark", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	tags, err := h.store.ListBookmarkTags(r.Context(), userID, bm.ID)
	if err != nil {
		h.logger.Error("list bookmark tags", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	writeJSON(w, http.StatusOK, toBookmarkResponse(bm, tags))
}

// List handles GET /bookmarks with pagination and optional tag filter.
func (h *BookmarkHandler) List(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	limit := defaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxLimit {
			writeError(w, http.StatusBadRequest, "invalid_limit", "Limite deve estar entre 1 e 100")
			return
		}
		limit = n
	}

	offset := 0
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid_offset", "Deslocamento deve ser maior ou igual a 0")
			return
		}
		offset = n
	}

	var tagID uuid.UUID
	if v := r.URL.Query().Get("tag"); v != "" {
		parsed, err := uuid.Parse(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_tag", "Tag deve ser um UUID válido")
			return
		}
		tagID = parsed
	}

	bookmarks, err := h.store.ListBookmarks(r.Context(), userID, limit, offset, tagID)
	if err != nil {
		h.logger.Error("list bookmarks", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	out := bookmarkListResponse{
		Bookmarks: make([]bookmarkResponse, 0, len(bookmarks)),
		Limit:     limit,
		Offset:    offset,
	}
	for _, b := range bookmarks {
		out.Bookmarks = append(out.Bookmarks, toBookmarkResponse(b, nil))
	}

	writeJSON(w, http.StatusOK, out)
}

// Update handles PUT /bookmarks/{id}.
func (h *BookmarkHandler) Update(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	id, ok := parseID(w, r, "id")
	if !ok {
		return
	}

	var req bookmarkRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Corpo da requisição não é JSON válido")
		return
	}

	req.URL = strings.TrimSpace(req.URL)
	req.Title = strings.TrimSpace(req.Title)
	if !validURL(req.URL) {
		writeError(w, http.StatusBadRequest, "invalid_url", "URL deve ser um endereço http ou https absoluto")
		return
	}

	bm, err := h.store.UpdateBookmark(r.Context(), userID, id, req.URL, req.Title)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		h.logger.Error("update bookmark", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	// Publish bookmark.updated event
	if h.dispatcher != nil {
		tags, _ := h.store.ListBookmarkTags(r.Context(), userID, bm.ID)
		tagData := make([]map[string]any, 0, len(tags))
		for _, t := range tags {
			tagData = append(tagData, map[string]any{"id": t.ID.String(), "name": t.Name})
		}

		h.dispatcher.Publish(dispatcher.Event{
			ID:         uuid.New().String(),
			Type:       "bookmark.updated",
			UserID:     userID.String(),
			OccurredAt: time.Now().UTC(),
			Data: map[string]any{
				"id":    bm.ID.String(),
				"url":   bm.URL,
				"title": bm.Title,
				"tags":  tagData,
			},
		})
	}

	writeJSON(w, http.StatusOK, toBookmarkResponse(bm, nil))
}

// Delete handles DELETE /bookmarks/{id}.
func (h *BookmarkHandler) Delete(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	id, ok := parseID(w, r, "id")
	if !ok {
		return
	}

	// Capture the bookmark ID before deletion for the event
	bookmarkID := id.String()

	if err := h.store.DeleteBookmark(r.Context(), userID, id); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		h.logger.Error("delete bookmark", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	// Publish bookmark.deleted event
	if h.dispatcher != nil {
		h.dispatcher.Publish(dispatcher.Event{
			ID:         uuid.New().String(),
			Type:       "bookmark.deleted",
			UserID:     userID.String(),
			OccurredAt: time.Now().UTC(),
			Data: map[string]any{
				"id": bookmarkID,
			},
		})
	}

	w.WriteHeader(http.StatusNoContent)
}

// AttachTag handles POST /bookmarks/{id}/tags/{tagID}.
// Both resources must belong to the requesting user; otherwise 404.
func (h *BookmarkHandler) AttachTag(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	bookmarkID, ok := parseID(w, r, "id")
	if !ok {
		return
	}
	tagID, ok := parseID(w, r, "tagID")
	if !ok {
		return
	}

	if err := h.store.AttachTag(r.Context(), userID, bookmarkID, tagID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		h.logger.Error("attach tag", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	// Publish bookmark.tag_added event
	if h.dispatcher != nil {
		// Try to get the tag name for the event
		tagName := ""
		tags, err := h.store.ListBookmarkTags(r.Context(), userID, bookmarkID)
		if err == nil {
			for _, t := range tags {
				if t.ID == tagID {
					tagName = t.Name
					break
				}
			}
		}

		h.dispatcher.Publish(dispatcher.Event{
			ID:         uuid.New().String(),
			Type:       "bookmark.tag_added",
			UserID:     userID.String(),
			OccurredAt: time.Now().UTC(),
			Data: map[string]any{
				"bookmark_id": bookmarkID.String(),
				"tag_id":      tagID.String(),
				"tag_name":    tagName,
			},
		})
	}

	w.WriteHeader(http.StatusNoContent)
}

// DetachTag handles DELETE /bookmarks/{id}/tags/{tagID}.
// Idempotent: removing a link that does not exist still returns 204.
func (h *BookmarkHandler) DetachTag(w http.ResponseWriter, r *http.Request) {
	userID := middleware.UserIDFromContext(r.Context())
	if userID == uuid.Nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}

	bookmarkID, ok := parseID(w, r, "id")
	if !ok {
		return
	}
	tagID, ok := parseID(w, r, "tagID")
	if !ok {
		return
	}

	if err := h.store.DetachTag(r.Context(), userID, bookmarkID, tagID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "")
			return
		}
		h.logger.Error("detach tag", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "")
		return
	}

	// Publish bookmark.tag_removed event
	if h.dispatcher != nil {
		h.dispatcher.Publish(dispatcher.Event{
			ID:         uuid.New().String(),
			Type:       "bookmark.tag_removed",
			UserID:     userID.String(),
			OccurredAt: time.Now().UTC(),
			Data: map[string]any{
				"bookmark_id": bookmarkID.String(),
				"tag_id":      tagID.String(),
			},
		})
	}

	w.WriteHeader(http.StatusNoContent)
}
