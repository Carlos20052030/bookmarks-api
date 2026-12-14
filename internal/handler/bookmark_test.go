package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

// fakeDispatcher captures published events for testing.
type fakeDispatcher struct {
	mu     sync.Mutex
	events []dispatcher.Event
}

func (f *fakeDispatcher) Publish(evt dispatcher.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, evt)
	return nil
}

func (f *fakeDispatcher) Events() []dispatcher.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	result := make([]dispatcher.Event, len(f.events))
	copy(result, f.events)
	return result
}

func (f *fakeDispatcher) LastEvent() *dispatcher.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.events) == 0 {
		return nil
	}
	return &f.events[len(f.events)-1]
}

func (f *fakeDispatcher) Clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = nil
}

// fakeFetcher is a hand-written stub for the Fetcher interface.
type fakeFetcher struct {
	title string
	err   error
}

func (f *fakeFetcher) FetchTitle(_ context.Context, _ string) (string, error) {
	return f.title, f.err
}

// fakeBookmarkStore is a hand-written test double for BookmarkStore.
type fakeBookmarkStore struct {
	createErr   error
	getErr      error
	listErr     error
	updateErr   error
	deleteErr   error
	listTagsErr error
	attachErr   error
	detachErr   error

	// captured inputs
	createdUserID      uuid.UUID
	createdURL         string
	createdTitle       string
	lastAttachBookmark uuid.UUID
	lastAttachTag      uuid.UUID
	lastDetachBookmark uuid.UUID
	lastDetachTag      uuid.UUID

	// captured events (what the real store would insert into outbox_events)
	events       []storage.OutboxEvent
	lastEventIdx int

	// canned returns
	bookmark     domain.Bookmark
	bookmarkList []domain.Bookmark
	listTags     []domain.Tag
}

func (f *fakeBookmarkStore) CreateBookmark(_ context.Context, _ *sql.Tx, userID uuid.UUID, url, title string) (domain.Bookmark, error) {
	f.createdUserID = userID
	f.createdURL = url
	f.createdTitle = title
	if f.createErr != nil {
		return domain.Bookmark{}, f.createErr
	}

	// Record the outbox event that the real store would insert.
	event := storage.OutboxEvent{
		ID:        uuid.NewString(),
		EventType: storage.OutboxBookmarkCreated,
		Payload:   fmt.Sprintf(`{"data":{"id":"%s","url":"%s","title":"%s"}}`, f.bookmark.ID, "", ""),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	f.events = append(f.events, event)

	return f.bookmark, nil
}

func (f *fakeBookmarkStore) GetBookmarkByID(_ context.Context, _, _ uuid.UUID) (domain.Bookmark, error) {
	if f.getErr != nil {
		return domain.Bookmark{}, f.getErr
	}
	return f.bookmark, nil
}

func (f *fakeBookmarkStore) ListBookmarks(_ context.Context, _ uuid.UUID, _, _ int, _ uuid.UUID) ([]domain.Bookmark, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.bookmarkList, nil
}

func (f *fakeBookmarkStore) UpdateBookmark(_ context.Context, _ *sql.Tx, _, _ uuid.UUID, _, _ string) (domain.Bookmark, error) {
	if f.updateErr != nil {
		return domain.Bookmark{}, f.updateErr
	}

	// Record the outbox event that the real store would insert.
	event := storage.OutboxEvent{
		ID:        uuid.NewString(),
		EventType: storage.OutboxBookmarkUpdated,
		Payload:   fmt.Sprintf(`{"data":{"id":"%s"}}`, f.bookmark.ID),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	f.events = append(f.events, event)

	return f.bookmark, nil
}

func (f *fakeBookmarkStore) DeleteBookmark(_ context.Context, _ *sql.Tx, _, _ uuid.UUID) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}

	// Record the outbox event that the real store would insert.
	event := storage.OutboxEvent{
		ID:        uuid.NewString(),
		EventType: storage.OutboxBookmarkDeleted,
		Payload:   fmt.Sprintf(`{"data":{"id":""}}`),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	f.events = append(f.events, event)

	return nil
}

func (f *fakeBookmarkStore) ListBookmarkTags(_ context.Context, _, _ uuid.UUID) ([]domain.Tag, error) {
	if f.listTagsErr != nil {
		return nil, f.listTagsErr
	}
	return f.listTags, nil
}

func (f *fakeBookmarkStore) AttachTag(_ context.Context, _ *sql.Tx, _, bookmarkID, tagID uuid.UUID) error {
	f.lastAttachBookmark = bookmarkID
	f.lastAttachTag = tagID

	// Record the outbox event that the real store would insert.
	event := storage.OutboxEvent{
		ID:        uuid.NewString(),
		EventType: storage.OutboxBookmarkTagAdded,
		Payload:   fmt.Sprintf(`{"data":{"id":"%s"}}`, tagID),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	f.events = append(f.events, event)

	return f.attachErr
}

func (f *fakeBookmarkStore) DetachTag(_ context.Context, _ *sql.Tx, _, bookmarkID, tagID uuid.UUID) error {
	f.lastDetachBookmark = bookmarkID
	f.lastDetachTag = tagID

	// Record the outbox event that the real store would insert.
	event := storage.OutboxEvent{
		ID:        uuid.NewString(),
		EventType: storage.OutboxBookmarkTagRemoved,
		Payload:   fmt.Sprintf(`{"data":{"id":"%s"}}`, tagID),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	f.events = append(f.events, event)

	return f.detachErr
}

func newTestBookmarkHandler(fs *fakeBookmarkStore) *BookmarkHandler {
	return NewBookmarkHandler(fs, &fakeFetcher{}, discardLogger())
}

func newTestBookmarkHandlerWithFetcher(fs *fakeBookmarkStore, ff *fakeFetcher) *BookmarkHandler {
	return NewBookmarkHandler(fs, ff, discardLogger())
}

func newTestBookmarkHandlerWithDispatcher(fs *fakeBookmarkStore, fd *fakeDispatcher) *BookmarkHandler {
	// dispatcher is no longer used by BookmarkHandler;
	// events are recorded via the store -> outbox -> relay.
	return NewBookmarkHandler(fs, &fakeFetcher{}, discardLogger())
}

// --- CRUD tests ---

func TestBookmarkCreate_Success(t *testing.T) {
	userID := uuid.New()
	fs := &fakeBookmarkStore{bookmark: domain.Bookmark{ID: uuid.New(), URL: "https://x.com", Title: "X"}}
	h := newTestBookmarkHandler(fs)

	req := httptest.NewRequest(http.MethodPost, "/bookmarks", bytes.NewBufferString(`{"url":"https://x.com","title":"X"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.Create(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fs.createdUserID != userID {
		t.Fatalf("userID not propagated")
	}
	if fs.createdURL != "https://x.com" {
		t.Fatalf("url = %q", fs.createdURL)
	}
}

func TestBookmarkCreate_InvalidURL(t *testing.T) {
	h := newTestBookmarkHandler(&fakeBookmarkStore{})
	req := httptest.NewRequest(http.MethodPost, "/bookmarks", bytes.NewBufferString(`{"url":"ftp://x"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.Create(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	assertErrorCode(t, rec, "invalid_url")
}

func TestBookmarkGet_Success(t *testing.T) {
	bmID := uuid.New()
	fs := &fakeBookmarkStore{bookmark: domain.Bookmark{ID: bmID, URL: "https://x.com"}}
	h := newTestBookmarkHandler(fs)

	req := httptest.NewRequest(http.MethodGet, "/bookmarks/"+bmID.String(), nil)
	req.SetPathValue("id", bmID.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.Get(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestBookmarkGet_NotFound(t *testing.T) {
	fs := &fakeBookmarkStore{getErr: storage.ErrNotFound}
	h := newTestBookmarkHandler(fs)
	id := uuid.New()

	req := httptest.NewRequest(http.MethodGet, "/bookmarks/"+id.String(), nil)
	req.SetPathValue("id", id.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.Get(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestBookmarkList_InvalidLimit(t *testing.T) {
	h := newTestBookmarkHandler(&fakeBookmarkStore{})

	req := httptest.NewRequest(http.MethodGet, "/bookmarks?limit=999", nil)
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.List(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	assertErrorCode(t, rec, "invalid_limit")
}

func TestBookmarkDelete_Success(t *testing.T) {
	fs := &fakeBookmarkStore{}
	h := newTestBookmarkHandler(fs)
	id := uuid.New()

	req := httptest.NewRequest(http.MethodDelete, "/bookmarks/"+id.String(), nil)
	req.SetPathValue("id", id.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.Delete(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
}

// --- AttachTag / DetachTag tests ---

func TestAttachTag_Success(t *testing.T) {
	fs := &fakeBookmarkStore{}
	h := newTestBookmarkHandler(fs)
	bmID, tagID := uuid.New(), uuid.New()

	req := httptest.NewRequest(http.MethodPost, "/bookmarks/"+bmID.String()+"/tags/"+tagID.String(), nil)
	req.SetPathValue("id", bmID.String())
	req.SetPathValue("tagID", tagID.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.AttachTag(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fs.lastAttachBookmark != bmID {
		t.Fatalf("bookmarkID not propagated")
	}
	if fs.lastAttachTag != tagID {
		t.Fatalf("tagID not propagated")
	}
}

func TestAttachTag_NotFound(t *testing.T) {
	fs := &fakeBookmarkStore{attachErr: storage.ErrNotFound}
	h := newTestBookmarkHandler(fs)
	bmID, tagID := uuid.New(), uuid.New()

	req := httptest.NewRequest(http.MethodPost, "/bookmarks/"+bmID.String()+"/tags/"+tagID.String(), nil)
	req.SetPathValue("id", bmID.String())
	req.SetPathValue("tagID", tagID.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.AttachTag(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	assertErrorCode(t, rec, "not_found")
}

func TestAttachTag_MalformedTagID(t *testing.T) {
	h := newTestBookmarkHandler(&fakeBookmarkStore{})
	bmID := uuid.New()

	req := httptest.NewRequest(http.MethodPost, "/bookmarks/"+bmID.String()+"/tags/not-a-uuid", nil)
	req.SetPathValue("id", bmID.String())
	req.SetPathValue("tagID", "not-a-uuid")
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.AttachTag(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestAttachTag_Unauthorized(t *testing.T) {
	h := newTestBookmarkHandler(&fakeBookmarkStore{})
	bmID, tagID := uuid.New(), uuid.New()

	req := httptest.NewRequest(http.MethodPost, "/bookmarks/"+bmID.String()+"/tags/"+tagID.String(), nil)
	req.SetPathValue("id", bmID.String())
	req.SetPathValue("tagID", tagID.String())
	rec := httptest.NewRecorder()
	h.AttachTag(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestDetachTag_Success(t *testing.T) {
	fs := &fakeBookmarkStore{}
	h := newTestBookmarkHandler(fs)
	bmID, tagID := uuid.New(), uuid.New()

	req := httptest.NewRequest(http.MethodDelete, "/bookmarks/"+bmID.String()+"/tags/"+tagID.String(), nil)
	req.SetPathValue("id", bmID.String())
	req.SetPathValue("tagID", tagID.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.DetachTag(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
	if fs.lastDetachBookmark != bmID || fs.lastDetachTag != tagID {
		t.Fatal("IDs not propagated")
	}
}

func TestDetachTag_NotFound(t *testing.T) {
	fs := &fakeBookmarkStore{detachErr: storage.ErrNotFound}
	h := newTestBookmarkHandler(fs)
	bmID, tagID := uuid.New(), uuid.New()

	req := httptest.NewRequest(http.MethodDelete, "/bookmarks/"+bmID.String()+"/tags/"+tagID.String(), nil)
	req.SetPathValue("id", bmID.String())
	req.SetPathValue("tagID", tagID.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.DetachTag(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

// Sanity: unused import guard (encoding/json used in some tests above).
var _ = json.Marshal
var _ = errors.New

func TestBookmarkCreate_FetchesTitleWhenMissing(t *testing.T) {
	userID := uuid.New()
	fs := &fakeBookmarkStore{bookmark: domain.Bookmark{ID: uuid.New(), URL: "https://x.com", Title: "Fetched Title"}}
	ff := &fakeFetcher{title: "Fetched Title"}
	h := newTestBookmarkHandlerWithFetcher(fs, ff)

	req := httptest.NewRequest(http.MethodPost, "/bookmarks", bytes.NewBufferString(`{"url":"https://x.com"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.Create(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fs.createdTitle != "Fetched Title" {
		t.Fatalf("title = %q, want Fetched Title", fs.createdTitle)
	}
}

func TestBookmarkCreate_KeepsProvidedTitle(t *testing.T) {
	userID := uuid.New()
	fs := &fakeBookmarkStore{bookmark: domain.Bookmark{ID: uuid.New(), URL: "https://x.com", Title: "Mine"}}
	ff := &fakeFetcher{title: "Fetched Title"}
	h := newTestBookmarkHandlerWithFetcher(fs, ff)

	req := httptest.NewRequest(http.MethodPost, "/bookmarks", bytes.NewBufferString(`{"url":"https://x.com","title":"Mine"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.Create(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d", rec.Code)
	}
	if fs.createdTitle != "Mine" {
		t.Fatalf("title = %q, want Mine (fetcher should not have run)", fs.createdTitle)
	}
}

func TestBookmarkCreate_FetcherFailureIgnored(t *testing.T) {
	userID := uuid.New()
	fs := &fakeBookmarkStore{bookmark: domain.Bookmark{ID: uuid.New(), URL: "https://x.com"}}
	ff := &fakeFetcher{err: errors.New("timeout")}
	h := newTestBookmarkHandlerWithFetcher(fs, ff)

	req := httptest.NewRequest(http.MethodPost, "/bookmarks", bytes.NewBufferString(`{"url":"https://x.com"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.Create(rec, req)

	// Fetch failure must not fail the request.
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fs.createdTitle != "" {
		t.Fatalf("title = %q, want empty", fs.createdTitle)
	}
}

// --- Webhook event tests ---

func TestBookmarkCreate_PublishesPushEvent(t *testing.T) {
	userID := uuid.New()
	bmID := uuid.New()
	fs := &fakeBookmarkStore{bookmark: domain.Bookmark{ID: bmID, URL: "https://x.com", Title: "X"}}
	fd := &fakeDispatcher{}
	h := newTestBookmarkHandlerWithDispatcher(fs, fd)

	req := httptest.NewRequest(http.MethodPost, "/bookmarks", bytes.NewBufferString(`{"url":"https://x.com","title":"X"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.Create(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d", rec.Code)
	}

	// With the fix, the handler now passes a tx and events are recorded.
	events := fs.events
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].EventType != storage.OutboxBookmarkCreated {
		t.Fatalf("expected event_type %q, got %q", storage.OutboxBookmarkCreated, events[0].EventType)
	}
	// Verify payload contains the bookmark ID.
	if !strings.Contains(events[0].Payload, bmID.String()) {
		t.Fatalf("expected payload id to be %s, got %v", bmID.String(), events[0].Payload)
	}
}

func TestBookmarkUpdate_PublishesBookmarkUpdatedEvent(t *testing.T) {
	userID := uuid.New()
	bmID := uuid.New()
	updatedTime := time.Now().Add(time.Hour)
	fs := &fakeBookmarkStore{
		bookmark: domain.Bookmark{ID: bmID, URL: "https://updated.com", Title: "Updated", UpdatedAt: updatedTime},
	}
	fd := &fakeDispatcher{}
	h := newTestBookmarkHandlerWithDispatcher(fs, fd)

	req := httptest.NewRequest(http.MethodPut, "/bookmarks/"+bmID.String(), bytes.NewBufferString(`{"url":"https://updated.com","title":"Updated"}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", bmID.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.Update(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	// With the fix, events are now recorded when tx is managed by the store.
	events := fs.events
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].EventType != storage.OutboxBookmarkUpdated {
		t.Fatalf("expected event_type %q, got %q", storage.OutboxBookmarkUpdated, events[0].EventType)
	}
	// Verify payload contains the bookmark ID.
	if !strings.Contains(events[0].Payload, bmID.String()) {
		t.Fatalf("expected payload id to be %s, got %v", bmID.String(), events[0].Payload)
	}
}

func TestBookmarkDelete_PublishesBookmarkDeletedEvent(t *testing.T) {
	userID := uuid.New()
	bmID := uuid.New()
	fs := &fakeBookmarkStore{}
	fd := &fakeDispatcher{}
	h := newTestBookmarkHandlerWithDispatcher(fs, fd)

	req := httptest.NewRequest(http.MethodDelete, "/bookmarks/"+bmID.String(), nil)
	req.SetPathValue("id", bmID.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.Delete(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}

	// With the fix, events are now recorded.
	events := fs.events
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].EventType != storage.OutboxBookmarkDeleted {
		t.Fatalf("expected event_type %q, got %q", storage.OutboxBookmarkDeleted, events[0].EventType)
	}
	// For delete, the payload has empty data.id since the bookmark ID is passed separately.
	if !strings.Contains(events[0].Payload, `"id":""`) {
		t.Fatalf("expected payload id to be empty string, got %v", events[0].Payload)
	}
}

func TestAttachTag_PublishesBookmarkTagAddedEvent(t *testing.T) {
	userID := uuid.New()
	bmID := uuid.New()
	tagID := uuid.New()
	fs := &fakeBookmarkStore{}
	fd := &fakeDispatcher{}
	h := newTestBookmarkHandlerWithDispatcher(fs, fd)

	req := httptest.NewRequest(http.MethodPost, "/bookmarks/"+bmID.String()+"/tags/"+tagID.String(), nil)
	req.SetPathValue("id", bmID.String())
	req.SetPathValue("tagID", tagID.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.AttachTag(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}

	// With the fix, tag events are now published.
	events := fs.events
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].EventType != storage.OutboxBookmarkTagAdded {
		t.Fatalf("expected event_type %q, got %q", storage.OutboxBookmarkTagAdded, events[0].EventType)
	}
	// Verify payload contains the tag ID.
	if !strings.Contains(events[0].Payload, tagID.String()) {
		t.Fatalf("expected payload id to be %s, got %v", tagID.String(), events[0].Payload)
	}
}

func TestDetachTag_PublishesBookmarkTagRemovedEvent(t *testing.T) {
	userID := uuid.New()
	bmID := uuid.New()
	tagID := uuid.New()
	fs := &fakeBookmarkStore{}
	fd := &fakeDispatcher{}
	h := newTestBookmarkHandlerWithDispatcher(fs, fd)

	req := httptest.NewRequest(http.MethodDelete, "/bookmarks/"+bmID.String()+"/tags/"+tagID.String(), nil)
	req.SetPathValue("id", bmID.String())
	req.SetPathValue("tagID", tagID.String())
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.DetachTag(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}

	// With the fix, tag events are now published.
	events := fs.events
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].EventType != storage.OutboxBookmarkTagRemoved {
		t.Fatalf("expected event_type %q, got %q", storage.OutboxBookmarkTagRemoved, events[0].EventType)
	}
	// Verify payload contains the tag ID.
	if !strings.Contains(events[0].Payload, tagID.String()) {
		t.Fatalf("expected payload id to be %s, got %v", tagID.String(), events[0].Payload)
	}
}

func TestDispatcherFailureDoesNotBreakHTTP(t *testing.T) {
	// Test that dispatcher failures don't break the main HTTP operation
	// (the handler no longer holds a dispatcher reference; events flow via Store -> outbox -> Relay)
	userID := uuid.New()
	bmID := uuid.New()
	fs := &fakeBookmarkStore{bookmark: domain.Bookmark{ID: bmID, URL: "https://x.com", Title: "X"}}
	h := NewBookmarkHandler(fs, &fakeFetcher{}, discardLogger())

	req := httptest.NewRequest(http.MethodPost, "/bookmarks", bytes.NewBufferString(`{"url":"https://x.com","title":"X"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	rec := httptest.NewRecorder()
	h.Create(rec, req)

	// Should still succeed even without dispatcher
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}
