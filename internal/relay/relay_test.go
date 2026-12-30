package relay

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/config"
	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
	"github.com/google/uuid"
)

var (
	testDB    *sql.DB
	testStore *storage.Store
)

const testSchema = "relay_test"

func TestMain(m *testing.M) {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "relay test config:", err)
		os.Exit(1)
	}

	ctx := context.Background()
	adminDB, err := storage.Open(ctx, cfg.Database.DSN())
	if err != nil {
		fmt.Fprintln(os.Stderr, "relay test open admin db:", err)
		os.Exit(1)
	}

	if _, err := adminDB.ExecContext(ctx, "DROP SCHEMA IF EXISTS "+testSchema+" CASCADE"); err != nil {
		fmt.Fprintln(os.Stderr, "relay test drop schema:", err)
		_ = adminDB.Close()
		os.Exit(1)
	}
	if _, err := adminDB.ExecContext(ctx, "CREATE SCHEMA "+testSchema); err != nil {
		fmt.Fprintln(os.Stderr, "relay test create schema:", err)
		_ = adminDB.Close()
		os.Exit(1)
	}

	schemaDSN := cfg.Database.DSN() + "&search_path=" + testSchema
	db, err := storage.Open(ctx, schemaDSN)
	if err != nil {
		fmt.Fprintln(os.Stderr, "relay test open schema db:", err)
		_ = adminDB.Close()
		os.Exit(1)
	}

	if err := storage.Migrate(ctx, db); err != nil {
		fmt.Fprintln(os.Stderr, "relay test migrate:", err)
		_ = db.Close()
		_ = adminDB.Close()
		os.Exit(1)
	}

	testDB = db
	testStore = storage.NewStore(db)

	code := m.Run()

	_ = db.Close()
	_, _ = adminDB.ExecContext(ctx, "DROP SCHEMA IF EXISTS "+testSchema+" CASCADE")
	_ = adminDB.Close()
	os.Exit(code)
}

func cleanOutboxAndSources(t *testing.T) {
	t.Helper()
	_, err := testDB.ExecContext(context.Background(),
		`TRUNCATE TABLE outbox_events, webhook_sources, users RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("truncate tables: %v", err)
	}
}

func mustCreateWebhookSource(t *testing.T, sourceID string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	u, err := testStore.CreateUser(ctx, fmt.Sprintf("relay-%s@example.com", uuid.NewString()), "hashed-password")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	_, err = testDB.ExecContext(ctx, `
		INSERT INTO webhook_sources (user_id, source_id)
		VALUES ($1, $2)
	`, u.ID, sourceID)
	if err != nil {
		t.Fatalf("insert webhook_source: %v", err)
	}
	return u.ID
}

type fakeNotifier struct {
	calls atomic.Int32
}

func (f *fakeNotifier) Notify() {
	f.calls.Add(1)
}

type funcSender struct {
	mu     sync.Mutex
	events []dispatcher.Event
	fn     func(ctx context.Context, evt dispatcher.Event) error
}

func (s *funcSender) SendEvent(ctx context.Context, evt dispatcher.Event) error {
	s.mu.Lock()
	s.events = append(s.events, evt)
	fn := s.fn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, evt)
	}
	return nil
}

func (s *funcSender) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not satisfied within %v", timeout)
}

func TestRelayHandler_AcceptsValidEventPersistsSingleIDAndNotifies(t *testing.T) {
	cleanOutboxAndSources(t)

	userID := mustCreateWebhookSource(t, "stripe-prod")
	notifier := &fakeNotifier{}
	h := NewRelayHandler(testStore, notifier)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	wantOccurredAt := time.Date(2026, 10, 16, 10, 0, 0, 0, time.UTC)
	body := `{"type":"invoice.paid","occurred_at":"2026-10-16T10:00:00Z","data":{"amount":1990}}`
	req := httptest.NewRequest(http.MethodPost, "/in/stripe-prod", strings.NewReader(body))
	rec := httptest.NewRecorder()

	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d (body=%s)", rec.Code, http.StatusAccepted, rec.Body.String())
	}

	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp["status"] != "accepted" {
		t.Errorf("status field = %q, want %q", resp["status"], "accepted")
	}
	eventID := resp["event_id"]
	if _, err := uuid.Parse(eventID); err != nil {
		t.Fatalf("event_id = %q is not a valid UUID: %v", eventID, err)
	}
	if notifier.calls.Load() != 1 {
		t.Errorf("notifier calls = %d, want 1", notifier.calls.Load())
	}

	var count int
	if err := testDB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM outbox_events`).Scan(&count); err != nil {
		t.Fatalf("count outbox_events: %v", err)
	}
	if count != 1 {
		t.Fatalf("outbox_events row count = %d, want 1", count)
	}

	var rowID, eventType, payload string
	err := testDB.QueryRowContext(context.Background(), `
		SELECT id, event_type, payload FROM outbox_events WHERE id = $1
	`, eventID).Scan(&rowID, &eventType, &payload)
	if err != nil {
		t.Fatalf("query persisted outbox event by returned event_id %q: %v", eventID, err)
	}
	if rowID != eventID {
		t.Errorf("row id = %q, want %q", rowID, eventID)
	}
	if eventType != "invoice.paid" {
		t.Errorf("event_type = %q, want %q", eventType, "invoice.paid")
	}

	var evt dispatcher.Event
	if err := json.Unmarshal([]byte(payload), &evt); err != nil {
		t.Fatalf("unmarshal stored payload: %v", err)
	}
	if evt.ID != eventID {
		t.Errorf("payload id = %q, want %q", evt.ID, eventID)
	}
	if evt.UserID != userID.String() {
		t.Errorf("payload user_id = %q, want %q", evt.UserID, userID.String())
	}
	if !evt.OccurredAt.Equal(wantOccurredAt) {
		t.Errorf("payload occurred_at = %v, want %v", evt.OccurredAt, wantOccurredAt)
	}
	if string(evt.Data) != `{"amount":1990}` {
		t.Errorf("payload data = %s, want %s", string(evt.Data), `{"amount":1990}`)
	}
}

func TestRelayHandler_DataNormalizationAndNonObjectJSON(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantType string
		wantData string
	}{
		{
			name:     "missing data defaults to empty object and missing type defaults to source",
			body:     `{}`,
			wantType: "webhook.github-hook",
			wantData: `{}`,
		},
		{
			name:     "null data normalized to empty object",
			body:     `{"type":"ping","data":null}`,
			wantType: "ping",
			wantData: `{}`,
		},
		{
			name:     "array data preserved",
			body:     `{"type":"batch","data":[1,"two",true]}`,
			wantType: "batch",
			wantData: `[1,"two",true]`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cleanOutboxAndSources(t)
			mustCreateWebhookSource(t, "GitHub-Hook")

			h := NewRelayHandler(testStore, &fakeNotifier{})
			mux := http.NewServeMux()
			h.RegisterRoutes(mux)

			req := httptest.NewRequest(http.MethodPost, "/in/GitHub-Hook", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, http.StatusAccepted, rec.Body.String())
			}

			var resp map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)

			var payload string
			err := testDB.QueryRowContext(context.Background(), `SELECT payload FROM outbox_events WHERE id = $1`, resp["event_id"]).Scan(&payload)
			if err != nil {
				t.Fatalf("query payload: %v", err)
			}

			var evt dispatcher.Event
			if err := json.Unmarshal([]byte(payload), &evt); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			if evt.Type != tc.wantType {
				t.Errorf("type = %q, want %q", evt.Type, tc.wantType)
			}
			if string(evt.Data) != tc.wantData {
				t.Errorf("data = %s, want %s", string(evt.Data), tc.wantData)
			}
			if evt.OccurredAt.IsZero() {
				t.Error("expected non-zero occurred_at")
			}
		})
	}
}

func TestRelayHandler_PayloadSizeLimits(t *testing.T) {
	t.Run("exact 60 KiB body accepted", func(t *testing.T) {
		cleanOutboxAndSources(t)
		mustCreateWebhookSource(t, "size-ok")

		h := NewRelayHandler(testStore, &fakeNotifier{})
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		prefix := `{"type":"t","data":"`
		suffix := `"}`
		fillLen := (60 << 10) - len(prefix) - len(suffix)
		body := prefix + strings.Repeat("a", fillLen) + suffix
		if len(body) != 60<<10 {
			t.Fatalf("test setup error: body len = %d, want %d", len(body), 60<<10)
		}

		req := httptest.NewRequest(http.MethodPost, "/in/size-ok", strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want %d (body=%s)", rec.Code, http.StatusAccepted, rec.Body.String())
		}
	})

	t.Run("60 KiB plus 1 byte rejected with 413 before insert", func(t *testing.T) {
		cleanOutboxAndSources(t)
		mustCreateWebhookSource(t, "size-over")

		notifier := &fakeNotifier{}
		h := NewRelayHandler(testStore, notifier)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		prefix := `{"type":"t","data":"`
		suffix := `"}`
		fillLen := (60 << 10) + 1 - len(prefix) - len(suffix)
		body := prefix + strings.Repeat("a", fillLen) + suffix

		req := httptest.NewRequest(http.MethodPost, "/in/size-over", strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want %d (body=%s)", rec.Code, http.StatusRequestEntityTooLarge, rec.Body.String())
		}
		if notifier.calls.Load() != 0 {
			t.Errorf("notifier calls = %d, want 0", notifier.calls.Load())
		}
		var count int
		_ = testDB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM outbox_events`).Scan(&count)
		if count != 0 {
			t.Errorf("outbox_events count = %d, want 0", count)
		}
	})

	t.Run("outer http.MaxBytesError returns 413 before insert", func(t *testing.T) {
		cleanOutboxAndSources(t)
		mustCreateWebhookSource(t, "outer-maxbytes")

		notifier := &fakeNotifier{}
		h := NewRelayHandler(testStore, notifier)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		req := httptest.NewRequest(http.MethodPost, "/in/outer-maxbytes", strings.NewReader(`{"type":"t","data":{"k":"0123456789"}}`))
		rec := httptest.NewRecorder()
		req.Body = http.MaxBytesReader(rec, req.Body, 16)

		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want %d (body=%s)", rec.Code, http.StatusRequestEntityTooLarge, rec.Body.String())
		}
		if notifier.calls.Load() != 0 {
			t.Errorf("notifier calls = %d, want 0", notifier.calls.Load())
		}
		var count int
		_ = testDB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM outbox_events`).Scan(&count)
		if count != 0 {
			t.Errorf("outbox_events count = %d, want 0", count)
		}
	})

	t.Run("body <= 60 KiB whose serialized dispatcher envelope exceeds 64 KiB returns 413 before insert", func(t *testing.T) {
		cleanOutboxAndSources(t)
		mustCreateWebhookSource(t, "envelope-over")

		notifier := &fakeNotifier{}
		h := NewRelayHandler(testStore, notifier)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		// '<' is 1 byte in raw JSON input, but Go's json.Marshal escapes it to "\u003c" (6 bytes).
		// 12,000 '<' chars => ~12 KiB input (well under 60 KiB), but > 72 KiB serialized envelope (> 64 KiB).
		body := `{"type":"t","data":"` + strings.Repeat("<", 12000) + `"}`
		if len(body) > 60<<10 {
			t.Fatalf("test setup error: input len %d exceeds 60 KiB", len(body))
		}

		req := httptest.NewRequest(http.MethodPost, "/in/envelope-over", strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want %d (body=%s)", rec.Code, http.StatusRequestEntityTooLarge, rec.Body.String())
		}
		if notifier.calls.Load() != 0 {
			t.Errorf("notifier calls = %d, want 0", notifier.calls.Load())
		}
		var count int
		_ = testDB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM outbox_events`).Scan(&count)
		if count != 0 {
			t.Errorf("outbox_events count = %d, want 0", count)
		}
	})
}

func TestRelayHandler_ErrorCases(t *testing.T) {
	cleanOutboxAndSources(t)
	mustCreateWebhookSource(t, "known-src")

	h := NewRelayHandler(testStore, &fakeNotifier{})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	t.Run("unknown source_id returns 404", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/in/nonexistent", strings.NewReader(`{"type":"t"}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
		}
	})

	t.Run("invalid JSON returns 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/in/known-src", strings.NewReader(`{not-json`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})

	t.Run("invalid occurred_at returns 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/in/known-src", strings.NewReader(`{"type":"t","occurred_at":"not-a-timestamp"}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})

	t.Run("missing path value returns 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/in/", strings.NewReader(`{"type":"t"}`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})
}

func TestRelay_EndToEndSingleDeliveryViaWakeChannel(t *testing.T) {
	cleanOutboxAndSources(t)
	userID := mustCreateWebhookSource(t, "e2e-src")

	var mu sync.Mutex
	var received []dispatcher.Event
	var gotTokens []string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var evt dispatcher.Event
		_ = json.Unmarshal(body, &evt)
		mu.Lock()
		received = append(received, evt)
		gotTokens = append(gotTokens, r.Header.Get("X-Ingest-Token"))
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"accepted","deliveries_created":1}`))
	}))
	defer ts.Close()

	dispClient := dispatcher.NewClient(ts.URL, "e2e-token")
	defer dispClient.Close()

	r := NewRelay(testDB, dispClient)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start(ctx)
	defer r.Stop()

	h := NewRelayHandler(testStore, r)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodPost, "/in/e2e-src", bytes.NewBufferString(`{"type":"order.created","data":{"order_id":42}}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusAccepted)
	}
	var resp map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	eventID := resp["event_id"]

	// Should deliver immediately via wake channel (well under the 2s ticker).
	waitForCondition(t, 1*time.Second, func() bool {
		var pub sql.NullTime
		_ = testDB.QueryRowContext(ctx, `SELECT published_at FROM outbox_events WHERE id = $1`, eventID).Scan(&pub)
		return pub.Valid
	})

	// Give a brief moment and confirm no duplicate delivery occurs.
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 1 {
		t.Fatalf("received %d events, want exactly 1", len(received))
	}
	if received[0].ID != eventID {
		t.Errorf("delivered event ID = %q, want %q", received[0].ID, eventID)
	}
	if received[0].UserID != userID.String() {
		t.Errorf("delivered user_id = %q, want %q", received[0].UserID, userID.String())
	}
	if gotTokens[0] != "e2e-token" {
		t.Errorf("token = %q, want %q", gotTokens[0], "e2e-token")
	}
}

func TestRelay_200DuplicateMarksPublished(t *testing.T) {
	cleanOutboxAndSources(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"duplicate"}`))
	}))
	defer ts.Close()

	dispClient := dispatcher.NewClient(ts.URL, "token")
	defer dispClient.Close()

	ctx := context.Background()
	tx, err := testDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	eventID, err := testStore.InsertOutboxEvent(ctx, tx, storage.OutboxEventPayload{
		Type:   "dup.event",
		UserID: uuid.NewString(),
		Data:   json.RawMessage(`{"ok":true}`),
	})
	if err != nil {
		t.Fatalf("InsertOutboxEvent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	r := NewRelay(testDB, dispClient)
	r.pollAndPublish(ctx)

	var pub, failed sql.NullTime
	var attempts int
	if err := testDB.QueryRowContext(ctx, `SELECT published_at, failed_at, attempts FROM outbox_events WHERE id = $1`, eventID).Scan(&pub, &failed, &attempts); err != nil {
		t.Fatalf("query row: %v", err)
	}
	if !pub.Valid {
		t.Error("expected published_at to be set on HTTP 200 duplicate")
	}
	if failed.Valid {
		t.Errorf("expected failed_at to be NULL, got %v", failed.Time)
	}
	if attempts != 0 {
		t.Errorf("attempts = %d, want 0", attempts)
	}
}

func TestRelay_PermanentErrorAndMalformedJSONMoveImmediatelyToDLQWithoutBlocking(t *testing.T) {
	cleanOutboxAndSources(t)
	ctx := context.Background()

	badJSONID := uuid.NewString()
	permErrID := uuid.NewString()
	goodID := uuid.NewString()

	// Insert malformed JSON first, permanent-error event second, valid event third.
	now := time.Now().UTC()
	_, err := testDB.ExecContext(ctx, `
		INSERT INTO outbox_events (id, event_type, payload, created_at)
		VALUES ($1, 'bad.json', '{not valid json', $2)
	`, badJSONID, now.Add(-3*time.Second))
	if err != nil {
		t.Fatalf("insert bad json row: %v", err)
	}

	insertValid := func(id, eventType string, createdAt time.Time) {
		payload, _ := json.Marshal(dispatcher.Event{
			ID:         id,
			Type:       eventType,
			UserID:     uuid.NewString(),
			OccurredAt: createdAt,
			Data:       json.RawMessage(`{}`),
		})
		_, err := testDB.ExecContext(ctx, `
			INSERT INTO outbox_events (id, event_type, payload, created_at)
			VALUES ($1, $2, $3, $4)
		`, id, eventType, string(payload), createdAt)
		if err != nil {
			t.Fatalf("insert row %s: %v", id, err)
		}
	}
	insertValid(permErrID, "perm.err", now.Add(-2*time.Second))
	insertValid(goodID, "good.evt", now.Add(-1*time.Second))

	sender := &funcSender{
		fn: func(_ context.Context, evt dispatcher.Event) error {
			if evt.ID == permErrID {
				return &dispatcher.StatusError{StatusCode: http.StatusBadRequest, Body: "bad request", Permanent: true}
			}
			return nil
		},
	}

	r := NewRelay(testDB, sender)
	r.pollAndPublish(ctx)

	// Verify malformed JSON row moved to DLQ immediately.
	var attempts int
	var lastErr sql.NullString
	var failedAt, publishedAt sql.NullTime

	if err := testDB.QueryRowContext(ctx, `SELECT attempts, last_error, failed_at, published_at FROM outbox_events WHERE id = $1`, badJSONID).
		Scan(&attempts, &lastErr, &failedAt, &publishedAt); err != nil {
		t.Fatalf("query badJSONID: %v", err)
	}
	if attempts != 1 || !failedAt.Valid || publishedAt.Valid || !lastErr.Valid || lastErr.String == "" {
		t.Errorf("badJSON row state invalid: attempts=%d failedAt=%v publishedAt=%v lastErr=%v", attempts, failedAt, publishedAt, lastErr)
	}

	// Verify permanent 400 error moved to DLQ immediately.
	if err := testDB.QueryRowContext(ctx, `SELECT attempts, last_error, failed_at, published_at FROM outbox_events WHERE id = $1`, permErrID).
		Scan(&attempts, &lastErr, &failedAt, &publishedAt); err != nil {
		t.Fatalf("query permErrID: %v", err)
	}
	if attempts != 1 || !failedAt.Valid || publishedAt.Valid || !lastErr.Valid || !strings.Contains(lastErr.String, "400") {
		t.Errorf("permErr row state invalid: attempts=%d failedAt=%v publishedAt=%v lastErr=%v", attempts, failedAt, publishedAt, lastErr)
	}

	// Verify third event was still published (no head-of-line blocking).
	if err := testDB.QueryRowContext(ctx, `SELECT attempts, failed_at, published_at FROM outbox_events WHERE id = $1`, goodID).
		Scan(&attempts, &failedAt, &publishedAt); err != nil {
		t.Fatalf("query goodID: %v", err)
	}
	if !publishedAt.Valid || failedAt.Valid || attempts != 0 {
		t.Errorf("good row state invalid: attempts=%d failedAt=%v publishedAt=%v", attempts, failedAt, publishedAt)
	}

	// Polling again must not re-send failed or published rows.
	prevCount := sender.Count()
	r.pollAndPublish(ctx)
	if sender.Count() != prevCount {
		t.Errorf("sender count increased from %d to %d on second poll; DLQ/published rows must be skipped", prevCount, sender.Count())
	}
}

func TestRelay_RetryableErrorsRetryAndDLQAtMaxAttempts(t *testing.T) {
	cleanOutboxAndSources(t)
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	eventID, err := testStore.InsertOutboxEvent(ctx, tx, storage.OutboxEventPayload{
		Type:   "flaky.event",
		UserID: uuid.NewString(),
		Data:   json.RawMessage(`{"try":true}`),
	})
	if err != nil {
		t.Fatalf("InsertOutboxEvent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	sender := &funcSender{
		fn: func(_ context.Context, _ dispatcher.Event) error {
			return errors.New("dispatcher unavailable 503")
		},
	}

	r := NewRelay(testDB, sender)
	r.backoff = func(int) time.Duration { return 0 }

	// First 9 attempts: increments attempts and records last_error, stays retryable (failed_at IS NULL).
	for i := 1; i <= 9; i++ {
		r.pollAndPublish(ctx)

		var attempts int
		var lastErr sql.NullString
		var failedAt, publishedAt sql.NullTime
		if err := testDB.QueryRowContext(ctx, `SELECT attempts, last_error, failed_at, published_at FROM outbox_events WHERE id = $1`, eventID).
			Scan(&attempts, &lastErr, &failedAt, &publishedAt); err != nil {
			t.Fatalf("query attempt %d: %v", i, err)
		}
		if attempts != i {
			t.Fatalf("attempt %d: attempts = %d, want %d", i, attempts, i)
		}
		if failedAt.Valid {
			t.Fatalf("attempt %d: expected failed_at NULL before maxAttempts, got %v", i, failedAt.Time)
		}
		if publishedAt.Valid {
			t.Fatalf("attempt %d: expected published_at NULL", i)
		}
		if !lastErr.Valid || !strings.Contains(lastErr.String, "503") {
			t.Fatalf("attempt %d: unexpected last_error %v", i, lastErr)
		}
	}

	// 10th attempt reaches maxAttempts -> marks failed_at = NOW().
	r.pollAndPublish(ctx)

	var attempts int
	var failedAt, publishedAt sql.NullTime
	if err := testDB.QueryRowContext(ctx, `SELECT attempts, failed_at, published_at FROM outbox_events WHERE id = $1`, eventID).
		Scan(&attempts, &failedAt, &publishedAt); err != nil {
		t.Fatalf("query attempt 10: %v", err)
	}
	if attempts != 10 {
		t.Errorf("attempts = %d, want 10", attempts)
	}
	if !failedAt.Valid {
		t.Error("expected failed_at to be set at maxAttempts (10)")
	}
	if publishedAt.Valid {
		t.Error("expected published_at to remain NULL")
	}

	// 11th poll must skip the DLQ row completely.
	r.pollAndPublish(ctx)
	if sender.Count() != 10 {
		t.Errorf("sender count = %d, want 10 (no more retries after DLQ)", sender.Count())
	}
}

func TestRelay_RetryableRecoversBeforeMaxAttempts(t *testing.T) {
	cleanOutboxAndSources(t)
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	eventID, err := testStore.InsertOutboxEvent(ctx, tx, storage.OutboxEventPayload{
		Type:   "recover.event",
		UserID: uuid.NewString(),
		Data:   json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("InsertOutboxEvent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var calls int
	sender := &funcSender{
		fn: func(_ context.Context, _ dispatcher.Event) error {
			calls++
			if calls < 3 {
				return &dispatcher.StatusError{StatusCode: http.StatusServiceUnavailable, Permanent: false}
			}
			return nil
		},
	}

	r := NewRelay(testDB, sender)
	r.backoff = func(int) time.Duration { return 0 }
	r.pollAndPublish(ctx)
	r.pollAndPublish(ctx)
	r.pollAndPublish(ctx)

	var attempts int
	var failedAt, publishedAt sql.NullTime
	if err := testDB.QueryRowContext(ctx, `SELECT attempts, failed_at, published_at FROM outbox_events WHERE id = $1`, eventID).
		Scan(&attempts, &failedAt, &publishedAt); err != nil {
		t.Fatalf("query row: %v", err)
	}
	if !publishedAt.Valid {
		t.Error("expected published_at to be set after recovery")
	}
	if failedAt.Valid {
		t.Errorf("expected failed_at NULL after recovery, got %v", failedAt.Time)
	}
	if attempts != 2 {
		t.Errorf("attempts = %d, want 2 failed attempts before success", attempts)
	}
}

func TestRelay_CleanupOldEventsDeletesOnlyOldPublishedAndPreservesDLQ(t *testing.T) {
	cleanOutboxAndSources(t)
	ctx := context.Background()

	oldPublishedID := uuid.NewString()
	recentPublishedOldCreatedID := uuid.NewString()
	oldDLQID := uuid.NewString()
	oldPendingID := uuid.NewString()

	_, err := testDB.ExecContext(ctx, `
		INSERT INTO outbox_events (id, event_type, payload, created_at, published_at, failed_at)
		VALUES
			($1, 'old.pub', '{}', NOW() - INTERVAL '30 hours', NOW() - INTERVAL '25 hours', NULL),
			($2, 'recent.pub', '{}', NOW() - INTERVAL '48 hours', NOW() - INTERVAL '1 hour', NULL),
			($3, 'old.dlq', '{}', NOW() - INTERVAL '48 hours', NULL, NOW() - INTERVAL '48 hours'),
			($4, 'old.pending', '{}', NOW() - INTERVAL '48 hours', NULL, NULL)
	`, oldPublishedID, recentPublishedOldCreatedID, oldDLQID, oldPendingID)
	if err != nil {
		t.Fatalf("seed outbox_events: %v", err)
	}

	if err := CleanupOldEvents(testDB, ctx); err != nil {
		t.Fatalf("CleanupOldEvents: %v", err)
	}

	exists := func(id string) bool {
		var n int
		if err := testDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_events WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", id, err)
		}
		return n == 1
	}

	if exists(oldPublishedID) {
		t.Error("expected event published > 24h ago to be deleted")
	}
	if !exists(recentPublishedOldCreatedID) {
		t.Error("expected event published < 24h ago (even with old created_at) to be preserved")
	}
	if !exists(oldDLQID) {
		t.Error("expected failed DLQ event to be preserved")
	}
	if !exists(oldPendingID) {
		t.Error("expected unpublished pending event to be preserved")
	}
}

func TestRelay_TransientFailureSchedulesBackoffAndSkipsImmediateRetry(t *testing.T) {
	cleanOutboxAndSources(t)
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	eventID, err := testStore.InsertOutboxEvent(ctx, tx, storage.OutboxEventPayload{
		Type:   "transient.backoff",
		UserID: uuid.NewString(),
		Data:   json.RawMessage(`{"k":"v"}`),
	})
	if err != nil {
		t.Fatalf("InsertOutboxEvent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var observedAttempts []int
	sender := &funcSender{
		fn: func(_ context.Context, _ dispatcher.Event) error {
			return &dispatcher.StatusError{StatusCode: http.StatusServiceUnavailable, Body: "unavailable", Permanent: false}
		},
	}

	r := NewRelay(testDB, sender)
	r.backoff = func(attempt int) time.Duration {
		observedAttempts = append(observedAttempts, attempt)
		return 30 * time.Second
	}

	r.pollAndPublish(ctx)

	if sender.Count() != 1 {
		t.Fatalf("sender count = %d, want 1", sender.Count())
	}
	if len(observedAttempts) != 1 || observedAttempts[0] != 1 {
		t.Fatalf("backoff called with attempts %v, want [1]", observedAttempts)
	}

	var attempts int
	var failedAt, publishedAt sql.NullTime
	var secondsUntilNext float64
	if err := testDB.QueryRowContext(ctx, `
		SELECT attempts, failed_at, published_at, EXTRACT(EPOCH FROM (next_attempt_at - NOW()))
		FROM outbox_events
		WHERE id = $1
	`, eventID).Scan(&attempts, &failedAt, &publishedAt, &secondsUntilNext); err != nil {
		t.Fatalf("query event state: %v", err)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
	if failedAt.Valid {
		t.Errorf("expected failed_at NULL, got %v", failedAt.Time)
	}
	if publishedAt.Valid {
		t.Errorf("expected published_at NULL, got %v", publishedAt.Time)
	}
	if secondsUntilNext < 25 || secondsUntilNext > 35 {
		t.Errorf("next_attempt_at offset from NOW() = %.2fs, want ~30s", secondsUntilNext)
	}

	// Immediate poll must not retry or increment attempts.
	r.pollAndPublish(ctx)

	// Waking the background loop via Notify() must also skip the event in backoff.
	r.pollInterval = time.Hour
	loopCtx, cancel := context.WithCancel(ctx)
	r.Start(loopCtx)
	r.Notify()
	time.Sleep(50 * time.Millisecond)
	cancel()
	r.Stop()

	if sender.Count() != 1 {
		t.Errorf("sender count after immediate poll and wake = %d, want 1", sender.Count())
	}
	if err := testDB.QueryRowContext(ctx, `SELECT attempts FROM outbox_events WHERE id = $1`, eventID).Scan(&attempts); err != nil {
		t.Fatalf("re-query attempts: %v", err)
	}
	if attempts != 1 {
		t.Errorf("attempts after immediate poll and wake = %d, want 1", attempts)
	}
}

func TestRelay_NoHeadOfLineBlockingWhenOldEventsInBackoff(t *testing.T) {
	cleanOutboxAndSources(t)
	ctx := context.Background()

	// Seed outboxBatchSize (25) older events scheduled for future backoff.
	for i := 0; i < outboxBatchSize; i++ {
		id := uuid.NewString()
		payload, _ := json.Marshal(dispatcher.Event{
			ID:         id,
			Type:       "old.backoff",
			UserID:     uuid.NewString(),
			OccurredAt: time.Now().UTC().Add(-time.Minute),
			Data:       json.RawMessage(`{}`),
		})
		_, err := testDB.ExecContext(ctx, `
			INSERT INTO outbox_events (id, event_type, payload, created_at, attempts, next_attempt_at)
			VALUES ($1, 'old.backoff', $2, NOW() - INTERVAL '1 minute' + ($3 * INTERVAL '1 millisecond'), 1, NOW() + INTERVAL '5 minutes')
		`, id, string(payload), i)
		if err != nil {
			t.Fatalf("seed backoff event %d: %v", i, err)
		}
	}

	// Insert 1 fresh eligible event.
	tx, err := testDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	newEventID, err := testStore.InsertOutboxEvent(ctx, tx, storage.OutboxEventPayload{
		Type:   "fresh.event",
		UserID: uuid.NewString(),
		Data:   json.RawMessage(`{"fresh":true}`),
	})
	if err != nil {
		t.Fatalf("InsertOutboxEvent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	sender := &funcSender{}
	r := NewRelay(testDB, sender)
	r.pollAndPublish(ctx)

	if sender.Count() != 1 {
		t.Fatalf("sender count = %d, want 1 (only the fresh eligible event)", sender.Count())
	}
	sender.mu.Lock()
	deliveredID := sender.events[0].ID
	sender.mu.Unlock()
	if deliveredID != newEventID {
		t.Errorf("delivered event ID = %q, want %q", deliveredID, newEventID)
	}

	var publishedAt sql.NullTime
	if err := testDB.QueryRowContext(ctx, `SELECT published_at FROM outbox_events WHERE id = $1`, newEventID).Scan(&publishedAt); err != nil {
		t.Fatalf("query fresh event: %v", err)
	}
	if !publishedAt.Valid {
		t.Error("expected fresh event to be marked published")
	}
}

func TestRelay_RecoversAfterBackoffExpires(t *testing.T) {
	cleanOutboxAndSources(t)
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	eventID, err := testStore.InsertOutboxEvent(ctx, tx, storage.OutboxEventPayload{
		Type:   "recover.after.backoff",
		UserID: uuid.NewString(),
		Data:   json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("InsertOutboxEvent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var calls int
	sender := &funcSender{
		fn: func(_ context.Context, _ dispatcher.Event) error {
			calls++
			if calls == 1 {
				return &dispatcher.StatusError{StatusCode: http.StatusBadGateway, Body: "bad gateway", Permanent: false}
			}
			return nil
		},
	}

	r := NewRelay(testDB, sender)
	r.backoff = func(int) time.Duration { return 30 * time.Second }

	// First attempt fails and enters backoff.
	r.pollAndPublish(ctx)
	if sender.Count() != 1 {
		t.Fatalf("sender count after 1st poll = %d, want 1", sender.Count())
	}

	// Simulate backoff expiration without sleeping.
	if _, err := testDB.ExecContext(ctx, `
		UPDATE outbox_events
		SET next_attempt_at = NOW() - INTERVAL '1 second'
		WHERE id = $1
	`, eventID); err != nil {
		t.Fatalf("expire next_attempt_at: %v", err)
	}

	// Next poll retries and publishes successfully.
	r.pollAndPublish(ctx)

	if sender.Count() != 2 {
		t.Fatalf("sender count after recovery = %d, want 2", sender.Count())
	}
	var attempts int
	var failedAt, publishedAt sql.NullTime
	if err := testDB.QueryRowContext(ctx, `
		SELECT attempts, failed_at, published_at
		FROM outbox_events
		WHERE id = $1
	`, eventID).Scan(&attempts, &failedAt, &publishedAt); err != nil {
		t.Fatalf("query event: %v", err)
	}
	if !publishedAt.Valid {
		t.Error("expected published_at to be set after backoff expiry and recovery")
	}
	if failedAt.Valid {
		t.Errorf("expected failed_at NULL, got %v", failedAt.Time)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
}

func TestRelay_DLQOnMaxAttemptsDoesNotScheduleFutureBackoff(t *testing.T) {
	cleanOutboxAndSources(t)
	ctx := context.Background()

	tx, err := testDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	eventID, err := testStore.InsertOutboxEvent(ctx, tx, storage.OutboxEventPayload{
		Type:   "dlq.final.attempt",
		UserID: uuid.NewString(),
		Data:   json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("InsertOutboxEvent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Place event at maxAttempts - 1 and ready to run now.
	if _, err := testDB.ExecContext(ctx, `
		UPDATE outbox_events
		SET attempts = $2, next_attempt_at = NOW() - INTERVAL '1 second'
		WHERE id = $1
	`, eventID, defaultMaxAttempts-1); err != nil {
		t.Fatalf("seed attempts: %v", err)
	}

	sender := &funcSender{
		fn: func(_ context.Context, _ dispatcher.Event) error {
			return &dispatcher.StatusError{StatusCode: http.StatusServiceUnavailable, Body: "still down", Permanent: false}
		},
	}

	r := NewRelay(testDB, sender)
	r.backoff = func(int) time.Duration { return 60 * time.Second }

	r.pollAndPublish(ctx)

	var attempts int
	var failedAt, publishedAt sql.NullTime
	var nextAtNotInFuture bool
	if err := testDB.QueryRowContext(ctx, `
		SELECT attempts, failed_at, published_at, next_attempt_at <= NOW()
		FROM outbox_events
		WHERE id = $1
	`, eventID).Scan(&attempts, &failedAt, &publishedAt, &nextAtNotInFuture); err != nil {
		t.Fatalf("query event: %v", err)
	}
	if attempts != defaultMaxAttempts {
		t.Errorf("attempts = %d, want %d", attempts, defaultMaxAttempts)
	}
	if !failedAt.Valid {
		t.Error("expected failed_at to be set on final attempt")
	}
	if publishedAt.Valid {
		t.Error("expected published_at to remain NULL")
	}
	if !nextAtNotInFuture {
		t.Error("expected next_attempt_at <= NOW() when moved to DLQ (must not be scheduled in the future)")
	}
}

func TestRelay_PermanentErrorMovesToDLQImmediatelyWithoutFutureBackoff(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		t.Run(fmt.Sprintf("HTTP_%d", status), func(t *testing.T) {
			cleanOutboxAndSources(t)
			ctx := context.Background()

			tx, err := testDB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatalf("begin tx: %v", err)
			}
			eventID, err := testStore.InsertOutboxEvent(ctx, tx, storage.OutboxEventPayload{
				Type:   "perm.err",
				UserID: uuid.NewString(),
				Data:   json.RawMessage(`{}`),
			})
			if err != nil {
				t.Fatalf("InsertOutboxEvent: %v", err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatalf("commit: %v", err)
			}

			sender := &funcSender{
				fn: func(_ context.Context, _ dispatcher.Event) error {
					return &dispatcher.StatusError{StatusCode: status, Body: "invalid payload", Permanent: true}
				},
			}

			r := NewRelay(testDB, sender)
			r.backoff = func(int) time.Duration { return 60 * time.Second }

			r.pollAndPublish(ctx)

			var attempts int
			var failedAt, publishedAt sql.NullTime
			var nextAtNotInFuture bool
			if err := testDB.QueryRowContext(ctx, `
				SELECT attempts, failed_at, published_at, next_attempt_at <= NOW()
				FROM outbox_events
				WHERE id = $1
			`, eventID).Scan(&attempts, &failedAt, &publishedAt, &nextAtNotInFuture); err != nil {
				t.Fatalf("query event: %v", err)
			}
			if attempts != 1 {
				t.Errorf("attempts = %d, want 1", attempts)
			}
			if !failedAt.Valid {
				t.Error("expected failed_at to be set immediately on permanent error")
			}
			if publishedAt.Valid {
				t.Error("expected published_at to remain NULL")
			}
			if !nextAtNotInFuture {
				t.Error("expected next_attempt_at <= NOW() on permanent error")
			}
		})
	}
}

func TestRelayHandler_WebhookSignatureVerification(t *testing.T) {
	const (
		validKeyHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		wrongKeyHex = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)
	box, err := auth.NewWebhookSecretBox(validKeyHex)
	if err != nil {
		t.Fatalf("NewWebhookSecretBox(valid): %v", err)
	}
	wrongBox, err := auth.NewWebhookSecretBox(wrongKeyHex)
	if err != nil {
		t.Fatalf("NewWebhookSecretBox(wrong): %v", err)
	}

	assertOutboxEmpty := func(t *testing.T) {
		t.Helper()
		var count int
		if err := testDB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM outbox_events`).Scan(&count); err != nil {
			t.Fatalf("count outbox_events: %v", err)
		}
		if count != 0 {
			t.Fatalf("outbox_events count = %d, want 0", count)
		}
	}

	assertJSONErrorCode := func(t *testing.T, rec *httptest.ResponseRecorder, wantCode string) {
		t.Helper()
		var resp map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal error body %q: %v", rec.Body.String(), err)
		}
		if resp["error"] != wantCode {
			t.Fatalf("error code = %q, want %q (body=%s)", resp["error"], wantCode, rec.Body.String())
		}
	}

	createSignedSource := func(t *testing.T) (sourceID string, secret string, srcUUID string) {
		t.Helper()
		ctx := context.Background()
		u, err := testStore.CreateUser(ctx, fmt.Sprintf("relay-sig-%s@example.com", uuid.NewString()), "hashed-password")
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		src, err := testStore.CreateWebhookSource(ctx, u.ID, "Signed Source")
		if err != nil {
			t.Fatalf("CreateWebhookSource: %v", err)
		}
		secret, err = auth.GenerateWebhookSigningSecret()
		if err != nil {
			t.Fatalf("GenerateWebhookSigningSecret: %v", err)
		}
		ct, kv, err := box.Encrypt(src.ID.String(), secret)
		if err != nil {
			t.Fatalf("Encrypt: %v", err)
		}
		if _, err := testStore.SetWebhookSourceSecret(ctx, src.ID.String(), u.ID.String(), ct, kv); err != nil {
			t.Fatalf("SetWebhookSourceSecret: %v", err)
		}
		return src.SourceID, secret, src.ID.String()
	}

	t.Run("source without secret still accepts 202 without signature header", func(t *testing.T) {
		cleanOutboxAndSources(t)
		mustCreateWebhookSource(t, "unsigned-src")

		notifier := &fakeNotifier{}
		h := NewRelayHandler(testStore, notifier).WithSecretCipher(box)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		req := httptest.NewRequest(http.MethodPost, "/in/unsigned-src", strings.NewReader(`{"type":"ping"}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body=%s)", rec.Code, rec.Body.String())
		}
		if notifier.calls.Load() != 1 {
			t.Errorf("notifier calls = %d, want 1", notifier.calls.Load())
		}
	})

	t.Run("signed source accepts valid X-Webhook-Signature", func(t *testing.T) {
		cleanOutboxAndSources(t)
		sourceID, secret, _ := createSignedSource(t)

		notifier := &fakeNotifier{}
		h := NewRelayHandler(testStore, notifier).WithSecretCipher(box)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		rawBody := `{"type":"invoice.paid","data":{"amount":1990}}`
		req := httptest.NewRequest(http.MethodPost, "/in/"+sourceID, strings.NewReader(rawBody))
		req.Header.Set("X-Webhook-Signature", auth.ComputeWebhookSignature(secret, []byte(rawBody)))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 (body=%s)", rec.Code, rec.Body.String())
		}
		if notifier.calls.Load() != 1 {
			t.Errorf("notifier calls = %d, want 1", notifier.calls.Load())
		}
	})

	t.Run("signed source rejects missing signature with 401 missing_signature", func(t *testing.T) {
		cleanOutboxAndSources(t)
		sourceID, _, _ := createSignedSource(t)

		notifier := &fakeNotifier{}
		h := NewRelayHandler(testStore, notifier).WithSecretCipher(box)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		req := httptest.NewRequest(http.MethodPost, "/in/"+sourceID, strings.NewReader(`{not-even-json`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
		}
		assertJSONErrorCode(t, rec, "missing_signature")
		if notifier.calls.Load() != 0 {
			t.Errorf("notifier calls = %d, want 0", notifier.calls.Load())
		}
		assertOutboxEmpty(t)
	})

	t.Run("signed source rejects invalid signature and raw whitespace changes with 401 invalid_signature", func(t *testing.T) {
		cleanOutboxAndSources(t)
		sourceID, secret, _ := createSignedSource(t)

		notifier := &fakeNotifier{}
		h := NewRelayHandler(testStore, notifier).WithSecretCipher(box)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		signedBody := `{"type":"invoice.paid","data":{"amount":1990}}`
		differentWhitespaceBody := `{"type": "invoice.paid","data":{"amount":1990}}`
		sig := auth.ComputeWebhookSignature(secret, []byte(signedBody))

		req := httptest.NewRequest(http.MethodPost, "/in/"+sourceID, strings.NewReader(differentWhitespaceBody))
		req.Header.Set("X-Webhook-Signature", sig)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
		}
		assertJSONErrorCode(t, rec, "invalid_signature")
		if notifier.calls.Load() != 0 {
			t.Errorf("notifier calls = %d, want 0", notifier.calls.Load())
		}
		assertOutboxEmpty(t)
	})

	t.Run("size limit 60 KiB is enforced before signature verification", func(t *testing.T) {
		cleanOutboxAndSources(t)
		sourceID, _, _ := createSignedSource(t)

		h := NewRelayHandler(testStore, &fakeNotifier{}).WithSecretCipher(box)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		oversized := strings.Repeat("a", (60<<10)+1)
		req := httptest.NewRequest(http.MethodPost, "/in/"+sourceID, strings.NewReader(oversized))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413 (body=%s)", rec.Code, rec.Body.String())
		}
		assertJSONErrorCode(t, rec, "body_too_large")
		assertOutboxEmpty(t)
	})

	t.Run("fail-closed 500 signing_unavailable when cipher is nil", func(t *testing.T) {
		cleanOutboxAndSources(t)
		sourceID, secret, _ := createSignedSource(t)

		h := NewRelayHandler(testStore, &fakeNotifier{})
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		body := `{"type":"ping"}`
		req := httptest.NewRequest(http.MethodPost, "/in/"+sourceID, strings.NewReader(body))
		req.Header.Set("X-Webhook-Signature", auth.ComputeWebhookSignature(secret, []byte(body)))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
		}
		assertJSONErrorCode(t, rec, "signing_unavailable")
		assertOutboxEmpty(t)
	})

	t.Run("fail-closed 500 signing_unavailable when decryption key is wrong", func(t *testing.T) {
		cleanOutboxAndSources(t)
		sourceID, secret, _ := createSignedSource(t)

		h := NewRelayHandler(testStore, &fakeNotifier{}).WithSecretCipher(wrongBox)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		body := `{"type":"ping"}`
		req := httptest.NewRequest(http.MethodPost, "/in/"+sourceID, strings.NewReader(body))
		req.Header.Set("X-Webhook-Signature", auth.ComputeWebhookSignature(secret, []byte(body)))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
		}
		assertJSONErrorCode(t, rec, "signing_unavailable")
		assertOutboxEmpty(t)
	})

	t.Run("fail-closed 500 signing_unavailable when key version is NULL", func(t *testing.T) {
		cleanOutboxAndSources(t)
		sourceID, secret, srcUUID := createSignedSource(t)

		if _, err := testDB.ExecContext(context.Background(), `
			UPDATE webhook_sources SET signing_secret_key_version = NULL WHERE id = $1
		`, srcUUID); err != nil {
			t.Fatalf("corrupt key_version: %v", err)
		}

		h := NewRelayHandler(testStore, &fakeNotifier{}).WithSecretCipher(box)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		body := `{"type":"ping"}`
		req := httptest.NewRequest(http.MethodPost, "/in/"+sourceID, strings.NewReader(body))
		req.Header.Set("X-Webhook-Signature", auth.ComputeWebhookSignature(secret, []byte(body)))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
		}
		assertJSONErrorCode(t, rec, "signing_unavailable")
		assertOutboxEmpty(t)
	})
}
