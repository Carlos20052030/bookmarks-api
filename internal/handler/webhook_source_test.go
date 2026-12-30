package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

type fakeWebhookSourceStore struct {
	createFn      func(ctx context.Context, userID uuid.UUID, name string) (domain.WebhookSource, error)
	listFn        func(ctx context.Context, userID uuid.UUID) ([]domain.WebhookSource, error)
	updateFn      func(ctx context.Context, id, userID uuid.UUID, name string) (domain.WebhookSource, error)
	deleteFn      func(ctx context.Context, id, userID uuid.UUID) error
	setSecretFn   func(ctx context.Context, id, userID string, ciphertext []byte, keyVersion int16) (time.Time, error)
	clearSecretFn func(ctx context.Context, id, userID string) error
}

func (f *fakeWebhookSourceStore) CreateWebhookSource(ctx context.Context, userID uuid.UUID, name string) (domain.WebhookSource, error) {
	if f.createFn != nil {
		return f.createFn(ctx, userID, name)
	}
	now := time.Now().UTC()
	sourceID := "src_0123456789abcdef0123456789abcdef"
	return domain.WebhookSource{
		ID:         uuid.New(),
		UserID:     userID,
		SourceID:   sourceID,
		Name:       name,
		IngestPath: "/in/" + sourceID,
		CreatedAt:  now,
		UpdatedAt:  now,
	}, nil
}

func (f *fakeWebhookSourceStore) ListWebhookSources(ctx context.Context, userID uuid.UUID) ([]domain.WebhookSource, error) {
	if f.listFn != nil {
		return f.listFn(ctx, userID)
	}
	return make([]domain.WebhookSource, 0), nil
}

func (f *fakeWebhookSourceStore) UpdateWebhookSourceName(ctx context.Context, id, userID uuid.UUID, name string) (domain.WebhookSource, error) {
	if f.updateFn != nil {
		return f.updateFn(ctx, id, userID, name)
	}
	now := time.Now().UTC()
	sourceID := "src_0123456789abcdef0123456789abcdef"
	return domain.WebhookSource{
		ID:         id,
		UserID:     userID,
		SourceID:   sourceID,
		Name:       name,
		IngestPath: "/in/" + sourceID,
		CreatedAt:  now.Add(-time.Minute),
		UpdatedAt:  now,
	}, nil
}

func (f *fakeWebhookSourceStore) DeleteWebhookSource(ctx context.Context, id, userID uuid.UUID) error {
	if f.deleteFn != nil {
		return f.deleteFn(ctx, id, userID)
	}
	return nil
}

func (f *fakeWebhookSourceStore) SetWebhookSourceSecret(ctx context.Context, id, userID string, ciphertext []byte, keyVersion int16) (time.Time, error) {
	if f.setSecretFn != nil {
		return f.setSecretFn(ctx, id, userID, ciphertext, keyVersion)
	}
	return time.Now().UTC(), nil
}

func (f *fakeWebhookSourceStore) ClearWebhookSourceSecret(ctx context.Context, id, userID string) error {
	if f.clearSecretFn != nil {
		return f.clearSecretFn(ctx, id, userID)
	}
	return nil
}

func webhookSourceReq(t *testing.T, method, target, idParam, body string, userID uuid.UUID) *http.Request {
	t.Helper()
	var buf *bytes.Buffer
	if body != "" {
		buf = bytes.NewBufferString(body)
	} else {
		buf = &bytes.Buffer{}
	}
	req := httptest.NewRequest(method, target, buf)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if idParam != "" {
		req.SetPathValue("id", idParam)
	}
	if userID != uuid.Nil {
		req = req.WithContext(middleware.WithUserID(req.Context(), userID))
	}
	return req
}

func TestWebhookSourceHandler_Unauthorized(t *testing.T) {
	h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger())
	validID := uuid.New().String()

	cases := []struct {
		name string
		call func() *httptest.ResponseRecorder
	}{
		{
			name: "create",
			call: func() *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", `{"name":"Stripe"}`, uuid.Nil))
				return rec
			},
		},
		{
			name: "list",
			call: func() *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				h.List(rec, webhookSourceReq(t, http.MethodGet, "/webhook-sources", "", "", uuid.Nil))
				return rec
			},
		},
		{
			name: "update",
			call: func() *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				h.UpdateName(rec, webhookSourceReq(t, http.MethodPatch, "/webhook-sources/"+validID, validID, `{"name":"Stripe"}`, uuid.Nil))
				return rec
			},
		},
		{
			name: "delete",
			call: func() *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				h.Delete(rec, webhookSourceReq(t, http.MethodDelete, "/webhook-sources/"+validID, validID, "", uuid.Nil))
				return rec
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.call()
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			assertErrorCode(t, rec, "unauthorized")
		})
	}
}

func TestWebhookSourceCreate_SuccessAndTrimsName(t *testing.T) {
	userID := uuid.New()
	var gotUserID uuid.UUID
	var gotName string

	store := &fakeWebhookSourceStore{
		createFn: func(_ context.Context, uid uuid.UUID, name string) (domain.WebhookSource, error) {
			gotUserID = uid
			gotName = name
			now := time.Now().UTC()
			return domain.WebhookSource{
				ID:         uuid.New(),
				UserID:     uid,
				SourceID:   "src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Name:       name,
				IngestPath: "/in/src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				CreatedAt:  now,
				UpdatedAt:  now,
			}, nil
		},
	}
	h := NewWebhookSourceHandler(store, discardLogger())

	rec := httptest.NewRecorder()
	h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", `{"name":"  Stripe Prod  "}`, userID))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body = %s", rec.Code, rec.Body.String())
	}
	if gotUserID != userID {
		t.Fatalf("userID = %v, want %v", gotUserID, userID)
	}
	if gotName != "Stripe Prod" {
		t.Fatalf("name = %q, want %q", gotName, "Stripe Prod")
	}

	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if _, hasUserID := raw["user_id"]; hasUserID {
		t.Fatal("user_id must not be serialized in JSON response")
	}
	if raw["source_id"] != "src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("source_id = %v", raw["source_id"])
	}
	if raw["ingest_path"] != "/in/src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("ingest_path = %v", raw["ingest_path"])
	}
	if raw["name"] != "Stripe Prod" {
		t.Fatalf("name = %v", raw["name"])
	}
}

func TestWebhookSourceCreate_ValidationErrors(t *testing.T) {
	h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger())
	userID := uuid.New()

	t.Run("invalid json", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", `{bad json`, userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertErrorCode(t, rec, "invalid_json")
	})

	t.Run("empty name", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", `{"name":"   "}`, userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertErrorCode(t, rec, "invalid_name")
	})

	t.Run("name over 100 runes", func(t *testing.T) {
		tooLong := strings.Repeat("é", 101)
		body, _ := json.Marshal(map[string]string{"name": tooLong})
		rec := httptest.NewRecorder()
		h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", string(body), userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertErrorCode(t, rec, "invalid_name")
	})

	t.Run("name exactly 100 multibyte runes allowed", func(t *testing.T) {
		exact := strings.Repeat("é", 100)
		body, _ := json.Marshal(map[string]string{"name": exact})
		rec := httptest.NewRecorder()
		h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", string(body), userID))
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", rec.Code, rec.Body.String())
		}
	})
}

func TestWebhookSourceCreate_PlanLimitReached(t *testing.T) {
	store := &fakeWebhookSourceStore{
		createFn: func(_ context.Context, _ uuid.UUID, _ string) (domain.WebhookSource, error) {
			return domain.WebhookSource{}, storage.ErrWebhookSourceLimitReached
		},
	}
	h := NewWebhookSourceHandler(store, discardLogger())

	rec := httptest.NewRecorder()
	h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", `{"name":"Fourth"}`, uuid.New()))

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	assertErrorCode(t, rec, "plan_limit_reached")
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body.Message == "" {
		t.Fatal("expected non-empty message for plan_limit_reached")
	}
}

func TestWebhookSourceCreate_StoreError(t *testing.T) {
	store := &fakeWebhookSourceStore{
		createFn: func(_ context.Context, _ uuid.UUID, _ string) (domain.WebhookSource, error) {
			return domain.WebhookSource{}, errors.New("db down")
		},
	}
	h := NewWebhookSourceHandler(store, discardLogger())

	rec := httptest.NewRecorder()
	h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", `{"name":"Stripe"}`, uuid.New()))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	assertErrorCode(t, rec, "internal_error")
}

func TestWebhookSourceList_EmptyReturnsJSONArray(t *testing.T) {
	store := &fakeWebhookSourceStore{
		listFn: func(_ context.Context, _ uuid.UUID) ([]domain.WebhookSource, error) {
			return nil, nil // even if store returns nil, JSON must have []
		},
	}
	h := NewWebhookSourceHandler(store, discardLogger())

	rec := httptest.NewRecorder()
	h.List(rec, webhookSourceReq(t, http.MethodGet, "/webhook-sources", "", "", uuid.New()))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	gotBody := strings.TrimSpace(rec.Body.String())
	if gotBody != `{"sources":[]}` {
		t.Fatalf("body = %s, want %s", gotBody, `{"sources":[]}`)
	}
}

func TestWebhookSourceList_Success(t *testing.T) {
	now := time.Now().UTC()
	store := &fakeWebhookSourceStore{
		listFn: func(_ context.Context, userID uuid.UUID) ([]domain.WebhookSource, error) {
			return []domain.WebhookSource{
				{
					ID:         uuid.New(),
					UserID:     userID,
					SourceID:   "src_11111111111111111111111111111111",
					Name:       "GitHub",
					IngestPath: "/in/src_11111111111111111111111111111111",
					CreatedAt:  now,
					UpdatedAt:  now,
				},
			}, nil
		},
	}
	h := NewWebhookSourceHandler(store, discardLogger())

	rec := httptest.NewRecorder()
	h.List(rec, webhookSourceReq(t, http.MethodGet, "/webhook-sources", "", "", uuid.New()))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var resp struct {
		Sources []domain.WebhookSource `json:"sources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Sources) != 1 || resp.Sources[0].Name != "GitHub" {
		t.Fatalf("unexpected sources: %+v", resp.Sources)
	}
}

func TestWebhookSourceList_StoreError(t *testing.T) {
	store := &fakeWebhookSourceStore{
		listFn: func(_ context.Context, _ uuid.UUID) ([]domain.WebhookSource, error) {
			return nil, errors.New("db down")
		},
	}
	h := NewWebhookSourceHandler(store, discardLogger())

	rec := httptest.NewRecorder()
	h.List(rec, webhookSourceReq(t, http.MethodGet, "/webhook-sources", "", "", uuid.New()))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	assertErrorCode(t, rec, "internal_error")
}

func TestWebhookSourceUpdateName_Success(t *testing.T) {
	userID := uuid.New()
	id := uuid.New()
	var gotID, gotUserID uuid.UUID
	var gotName string

	store := &fakeWebhookSourceStore{
		updateFn: func(_ context.Context, srcID, uid uuid.UUID, name string) (domain.WebhookSource, error) {
			gotID = srcID
			gotUserID = uid
			gotName = name
			now := time.Now().UTC()
			return domain.WebhookSource{
				ID:         srcID,
				UserID:     uid,
				SourceID:   "src_22222222222222222222222222222222",
				Name:       name,
				IngestPath: "/in/src_22222222222222222222222222222222",
				CreatedAt:  now.Add(-time.Hour),
				UpdatedAt:  now,
			}, nil
		},
	}
	h := NewWebhookSourceHandler(store, discardLogger())

	rec := httptest.NewRecorder()
	h.UpdateName(rec, webhookSourceReq(t, http.MethodPatch, "/webhook-sources/"+id.String(), id.String(), `{"name":"  Renamed  "}`, userID))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if gotID != id || gotUserID != userID || gotName != "Renamed" {
		t.Fatalf("args = (%v, %v, %q), want (%v, %v, %q)", gotID, gotUserID, gotName, id, userID, "Renamed")
	}

	var resp domain.WebhookSource
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Name != "Renamed" || resp.ID != id {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestWebhookSourceUpdateName_Errors(t *testing.T) {
	userID := uuid.New()
	validID := uuid.New().String()

	t.Run("invalid id", func(t *testing.T) {
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger())
		rec := httptest.NewRecorder()
		h.UpdateName(rec, webhookSourceReq(t, http.MethodPatch, "/webhook-sources/not-a-uuid", "not-a-uuid", `{"name":"Ok"}`, userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertErrorCode(t, rec, "invalid_id")
	})

	t.Run("invalid json", func(t *testing.T) {
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger())
		rec := httptest.NewRecorder()
		h.UpdateName(rec, webhookSourceReq(t, http.MethodPatch, "/webhook-sources/"+validID, validID, `{broken`, userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertErrorCode(t, rec, "invalid_json")
	})

	t.Run("invalid name", func(t *testing.T) {
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger())
		rec := httptest.NewRecorder()
		h.UpdateName(rec, webhookSourceReq(t, http.MethodPatch, "/webhook-sources/"+validID, validID, `{"name":""}`, userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertErrorCode(t, rec, "invalid_name")
	})

	t.Run("not found", func(t *testing.T) {
		store := &fakeWebhookSourceStore{
			updateFn: func(_ context.Context, _, _ uuid.UUID, _ string) (domain.WebhookSource, error) {
				return domain.WebhookSource{}, storage.ErrNotFound
			},
		}
		h := NewWebhookSourceHandler(store, discardLogger())
		rec := httptest.NewRecorder()
		h.UpdateName(rec, webhookSourceReq(t, http.MethodPatch, "/webhook-sources/"+validID, validID, `{"name":"Ok"}`, userID))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		assertErrorCode(t, rec, "not_found")
	})

	t.Run("store error", func(t *testing.T) {
		store := &fakeWebhookSourceStore{
			updateFn: func(_ context.Context, _, _ uuid.UUID, _ string) (domain.WebhookSource, error) {
				return domain.WebhookSource{}, errors.New("db down")
			},
		}
		h := NewWebhookSourceHandler(store, discardLogger())
		rec := httptest.NewRecorder()
		h.UpdateName(rec, webhookSourceReq(t, http.MethodPatch, "/webhook-sources/"+validID, validID, `{"name":"Ok"}`, userID))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		assertErrorCode(t, rec, "internal_error")
	})
}

func TestWebhookSourceDelete_SuccessAndErrors(t *testing.T) {
	userID := uuid.New()
	id := uuid.New()

	t.Run("success returns 204 without body", func(t *testing.T) {
		var gotID, gotUserID uuid.UUID
		store := &fakeWebhookSourceStore{
			deleteFn: func(_ context.Context, srcID, uid uuid.UUID) error {
				gotID = srcID
				gotUserID = uid
				return nil
			},
		}
		h := NewWebhookSourceHandler(store, discardLogger())
		rec := httptest.NewRecorder()
		h.Delete(rec, webhookSourceReq(t, http.MethodDelete, "/webhook-sources/"+id.String(), id.String(), "", userID))

		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("expected empty body, got %q", rec.Body.String())
		}
		if gotID != id || gotUserID != userID {
			t.Fatalf("args = (%v, %v), want (%v, %v)", gotID, gotUserID, id, userID)
		}
	})

	t.Run("invalid id", func(t *testing.T) {
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger())
		rec := httptest.NewRecorder()
		h.Delete(rec, webhookSourceReq(t, http.MethodDelete, "/webhook-sources/bad", "bad", "", userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertErrorCode(t, rec, "invalid_id")
	})

	t.Run("not found", func(t *testing.T) {
		store := &fakeWebhookSourceStore{
			deleteFn: func(_ context.Context, _, _ uuid.UUID) error {
				return storage.ErrNotFound
			},
		}
		h := NewWebhookSourceHandler(store, discardLogger())
		rec := httptest.NewRecorder()
		h.Delete(rec, webhookSourceReq(t, http.MethodDelete, "/webhook-sources/"+id.String(), id.String(), "", userID))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		assertErrorCode(t, rec, "not_found")
	})

	t.Run("store error", func(t *testing.T) {
		store := &fakeWebhookSourceStore{
			deleteFn: func(_ context.Context, _, _ uuid.UUID) error {
				return errors.New("db down")
			},
		}
		h := NewWebhookSourceHandler(store, discardLogger())
		rec := httptest.NewRecorder()
		h.Delete(rec, webhookSourceReq(t, http.MethodDelete, "/webhook-sources/"+id.String(), id.String(), "", userID))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		assertErrorCode(t, rec, "internal_error")
	})
}

func TestWebhookSourceCreate_UserNotFoundReturns401(t *testing.T) {
	store := &fakeWebhookSourceStore{
		createFn: func(_ context.Context, _ uuid.UUID, _ string) (domain.WebhookSource, error) {
			return domain.WebhookSource{}, storage.ErrNotFound
		},
	}
	h := NewWebhookSourceHandler(store, discardLogger())

	rec := httptest.NewRecorder()
	h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", `{"name":"Stripe"}`, uuid.New()))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body = %s", rec.Code, rec.Body.String())
	}
	assertErrorCode(t, rec, "unauthorized")
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body.Message != "user not found" {
		t.Fatalf("message = %q, want %q", body.Message, "user not found")
	}
}

func TestWebhookSourceSetSecret(t *testing.T) {
	const testKeyHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	box, err := auth.NewWebhookSecretBox(testKeyHex)
	if err != nil {
		t.Fatalf("NewWebhookSecretBox: %v", err)
	}
	secretPattern := regexp.MustCompile(`^whsec_[0-9a-f]{64}$`)
	userID := uuid.New()
	sourceID := uuid.New()

	t.Run("unauthorized", func(t *testing.T) {
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger()).WithSecretCipher(box)
		rec := httptest.NewRecorder()
		h.SetSecret(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources/"+sourceID.String()+"/secret", sourceID.String(), "", uuid.Nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		assertErrorCode(t, rec, "unauthorized")
	})

	t.Run("returns 503 when cipher is nil", func(t *testing.T) {
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger())
		rec := httptest.NewRecorder()
		h.SetSecret(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources/"+sourceID.String()+"/secret", sourceID.String(), "", userID))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503; body = %s", rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec, "signing_unavailable")
	})

	t.Run("returns 503 when typed nil WebhookSecretBox is passed", func(t *testing.T) {
		var nilBox *auth.WebhookSecretBox
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger()).WithSecretCipher(nilBox)
		rec := httptest.NewRecorder()
		h.SetSecret(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources/"+sourceID.String()+"/secret", sourceID.String(), "", userID))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503; body = %s", rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec, "signing_unavailable")
	})

	t.Run("invalid uuid returns 400", func(t *testing.T) {
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger()).WithSecretCipher(box)
		rec := httptest.NewRecorder()
		h.SetSecret(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources/not-a-uuid/secret", "not-a-uuid", "", userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertErrorCode(t, rec, "invalid_id")
	})

	t.Run("not found returns 404", func(t *testing.T) {
		store := &fakeWebhookSourceStore{
			setSecretFn: func(_ context.Context, _, _ string, _ []byte, _ int16) (time.Time, error) {
				return time.Time{}, storage.ErrNotFound
			},
		}
		h := NewWebhookSourceHandler(store, discardLogger()).WithSecretCipher(box)
		rec := httptest.NewRecorder()
		h.SetSecret(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources/"+sourceID.String()+"/secret", sourceID.String(), "", userID))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		assertErrorCode(t, rec, "not_found")
	})

	t.Run("success returns one-time secret and stores encrypted ciphertext with normalized UUID AAD", func(t *testing.T) {
		wantUpdatedAt := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		var gotID, gotUserID string
		var gotCiphertext []byte
		var gotKeyVersion int16

		store := &fakeWebhookSourceStore{
			setSecretFn: func(_ context.Context, id, uid string, ct []byte, kv int16) (time.Time, error) {
				gotID = id
				gotUserID = uid
				gotCiphertext = ct
				gotKeyVersion = kv
				return wantUpdatedAt, nil
			},
		}
		h := NewWebhookSourceHandler(store, discardLogger()).WithSecretCipher(box)

		// Pass uppercase UUID in path to confirm normalization to lowercase uuid.String().
		upperID := strings.ToUpper(sourceID.String())
		rec := httptest.NewRecorder()
		h.SetSecret(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources/"+upperID+"/secret", upperID, "", userID))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		if gotID != sourceID.String() {
			t.Fatalf("stored id = %q, want normalized %q", gotID, sourceID.String())
		}
		if gotUserID != userID.String() {
			t.Fatalf("stored userID = %q, want %q", gotUserID, userID.String())
		}
		if gotKeyVersion != auth.WebhookSecretKeyVersion {
			t.Fatalf("keyVersion = %d, want %d", gotKeyVersion, auth.WebhookSecretKeyVersion)
		}

		var resp struct {
			Secret          string    `json:"secret"`
			HasSecret       bool      `json:"has_secret"`
			SecretUpdatedAt time.Time `json:"secret_updated_at"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if !secretPattern.MatchString(resp.Secret) {
			t.Fatalf("secret = %q, want match %s", resp.Secret, secretPattern.String())
		}
		if !resp.HasSecret {
			t.Fatal("expected has_secret=true")
		}
		if !resp.SecretUpdatedAt.Equal(wantUpdatedAt) {
			t.Fatalf("secret_updated_at = %v, want %v", resp.SecretUpdatedAt, wantUpdatedAt)
		}

		decrypted, err := box.Decrypt(sourceID.String(), gotCiphertext, gotKeyVersion)
		if err != nil {
			t.Fatalf("Decrypt stored ciphertext: %v", err)
		}
		if decrypted != resp.Secret {
			t.Fatal("decrypted secret does not match response secret")
		}
	})
}

func TestWebhookSourceDeleteSecret(t *testing.T) {
	userID := uuid.New()
	sourceID := uuid.New()

	t.Run("unauthorized", func(t *testing.T) {
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger())
		rec := httptest.NewRecorder()
		h.DeleteSecret(rec, webhookSourceReq(t, http.MethodDelete, "/webhook-sources/"+sourceID.String()+"/secret", sourceID.String(), "", uuid.Nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		assertErrorCode(t, rec, "unauthorized")
	})

	t.Run("invalid uuid returns 400", func(t *testing.T) {
		h := NewWebhookSourceHandler(&fakeWebhookSourceStore{}, discardLogger())
		rec := httptest.NewRecorder()
		h.DeleteSecret(rec, webhookSourceReq(t, http.MethodDelete, "/webhook-sources/bad/secret", "bad", "", userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertErrorCode(t, rec, "invalid_id")
	})

	t.Run("not found returns 404", func(t *testing.T) {
		store := &fakeWebhookSourceStore{
			clearSecretFn: func(_ context.Context, _, _ string) error {
				return storage.ErrNotFound
			},
		}
		h := NewWebhookSourceHandler(store, discardLogger())
		rec := httptest.NewRecorder()
		h.DeleteSecret(rec, webhookSourceReq(t, http.MethodDelete, "/webhook-sources/"+sourceID.String()+"/secret", sourceID.String(), "", userID))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		assertErrorCode(t, rec, "not_found")
	})

	t.Run("success returns 204 without body", func(t *testing.T) {
		var gotID, gotUserID string
		store := &fakeWebhookSourceStore{
			clearSecretFn: func(_ context.Context, id, uid string) error {
				gotID = id
				gotUserID = uid
				return nil
			},
		}
		h := NewWebhookSourceHandler(store, discardLogger())
		rec := httptest.NewRecorder()
		h.DeleteSecret(rec, webhookSourceReq(t, http.MethodDelete, "/webhook-sources/"+sourceID.String()+"/secret", sourceID.String(), "", userID))

		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("expected empty body, got %q", rec.Body.String())
		}
		if gotID != sourceID.String() || gotUserID != userID.String() {
			t.Fatalf("args = (%q, %q), want (%q, %q)", gotID, gotUserID, sourceID.String(), userID.String())
		}
	})
}

func TestWebhookSourceResponsesNeverExposeSecret(t *testing.T) {
	now := time.Now().UTC()
	userID := uuid.New()
	sourceID := uuid.New()
	src := domain.WebhookSource{
		ID:              sourceID,
		UserID:          userID,
		SourceID:        "src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Name:            "Stripe",
		IngestPath:      "/in/src_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		HasSecret:       true,
		SecretUpdatedAt: &now,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	store := &fakeWebhookSourceStore{
		createFn: func(_ context.Context, _ uuid.UUID, _ string) (domain.WebhookSource, error) { return src, nil },
		listFn:   func(_ context.Context, _ uuid.UUID) ([]domain.WebhookSource, error) { return []domain.WebhookSource{src}, nil },
		updateFn: func(_ context.Context, _, _ uuid.UUID, _ string) (domain.WebhookSource, error) { return src, nil },
	}
	h := NewWebhookSourceHandler(store, discardLogger())

	checkObj := func(t *testing.T, obj map[string]any) {
		t.Helper()
		if _, hasSecretField := obj["secret"]; hasSecretField {
			t.Fatalf("response must never expose 'secret': %v", obj)
		}
		if _, hasCiphertext := obj["signing_secret_ciphertext"]; hasCiphertext {
			t.Fatalf("response must never expose ciphertext: %v", obj)
		}
		if obj["has_secret"] != true {
			t.Fatalf("has_secret = %v, want true", obj["has_secret"])
		}
		if obj["secret_updated_at"] == nil {
			t.Fatalf("expected secret_updated_at to be present: %v", obj)
		}
	}

	t.Run("create", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.Create(rec, webhookSourceReq(t, http.MethodPost, "/webhook-sources", "", `{"name":"Stripe"}`, userID))
		var obj map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		checkObj(t, obj)
	})

	t.Run("list", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.List(rec, webhookSourceReq(t, http.MethodGet, "/webhook-sources", "", "", userID))
		var resp struct {
			Sources []map[string]any `json:"sources"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(resp.Sources) != 1 {
			t.Fatalf("len = %d, want 1", len(resp.Sources))
		}
		checkObj(t, resp.Sources[0])
	})

	t.Run("update", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.UpdateName(rec, webhookSourceReq(t, http.MethodPatch, "/webhook-sources/"+sourceID.String(), sourceID.String(), `{"name":"Stripe"}`, userID))
		var obj map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		checkObj(t, obj)
	})
}
