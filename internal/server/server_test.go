package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/config"
	"github.com/Carlos20052030/bookmarks-api/internal/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/handler"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/google/uuid"
)

func TestSourceIDKey(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/in/src_123", nil)
	if got := sourceIDKey(req); got != "" {
		t.Fatalf("empty path value: got %q, want empty", got)
	}

	req.SetPathValue("source_id", "src_123")
	if got := sourceIDKey(req); got != "source:src_123" {
		t.Fatalf("with path value: got %q, want %q", got, "source:src_123")
	}
}

func TestRelayRoute_RateLimitByIP(t *testing.T) {
	mux := http.NewServeMux()
	ipLimiter := middleware.NewLimiter(2, 0.001)
	sourceLimiter := middleware.NewLimiter(10, 0.001)

	registerRelayRoute(mux, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}), ipLimiter, sourceLimiter)

	// Same client IP hitting different source_ids should hit the IP limit.
	sources := []string{"src-a", "src-b", "src-c"}
	for i, src := range sources {
		req := httptest.NewRequest(http.MethodPost, "/in/"+src, nil)
		req.RemoteAddr = "127.0.0.1:45678"
		req.Header.Set("X-Forwarded-For", "203.0.113.10")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if i < 2 {
			if rec.Code != http.StatusAccepted {
				t.Fatalf("request %d: status = %d, want 202", i+1, rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("request %d: status = %d, want 429", i+1, rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("expected Retry-After header on 429 response")
		}
	}

	// A different client IP should still be allowed.
	req := httptest.NewRequest(http.MethodPost, "/in/src-d", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	req.Header.Set("X-Forwarded-For", "203.0.113.11")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("different IP request: status = %d, want 202", rec.Code)
	}
}

func TestRelayRoute_RateLimitBySourceID(t *testing.T) {
	mux := http.NewServeMux()
	ipLimiter := middleware.NewLimiter(10, 0.001)
	sourceLimiter := middleware.NewLimiter(2, 0.001)

	registerRelayRoute(mux, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}), ipLimiter, sourceLimiter)

	// Rotating IPs hitting the same source_id should hit the source_id limit.
	ips := []string{"203.0.113.1", "203.0.113.2", "203.0.113.3"}
	for i, ip := range ips {
		req := httptest.NewRequest(http.MethodPost, "/in/shared-source", nil)
		req.RemoteAddr = "127.0.0.1:45678"
		req.Header.Set("X-Forwarded-For", ip)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if i < 2 {
			if rec.Code != http.StatusAccepted {
				t.Fatalf("request %d: status = %d, want 202", i+1, rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("request %d: status = %d, want 429", i+1, rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("expected Retry-After header on 429 response")
		}
	}

	// A different source_id should still be allowed.
	req := httptest.NewRequest(http.MethodPost, "/in/other-source", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	req.Header.Set("X-Forwarded-For", "203.0.113.4")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("different source_id request: status = %d, want 202", rec.Code)
	}
}

func TestServerNew_WiresRelayRateLimits(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	newTestServer := func(relayIPLimiter, relaySourceLimiter *middleware.Limiter) *Server {
		noopLimiter := middleware.NewLimiter(10, 1)
		return New(
			config.ServerConfig{Port: 0},
			&handler.AuthHandler{},
			&handler.BookmarkHandler{},
			&handler.TagHandler{},
			&handler.APIKeyHandler{},
			&handler.ContactHandler{},
			&handler.WebhookSourceHandler{},
			nil,
			nil,
			nil,
			nil,
			nil,
			[]byte("jwt-secret"),
			[]byte("pepper"),
			nil,
			noopLimiter,
			noopLimiter,
			noopLimiter,
			relayIPLimiter,
			relaySourceLimiter,
			logger,
		)
	}

	t.Run("blocked by relayIPLimiter", func(t *testing.T) {
		srv := newTestServer(
			middleware.NewLimiter(0, 0.001),
			middleware.NewLimiter(10, 1),
		)
		req := httptest.NewRequest(http.MethodPost, "/in/src-ip", nil)
		req.RemoteAddr = "198.51.100.10:12345"
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("expected Retry-After header")
		}
	})

	t.Run("blocked by relaySourceLimiter", func(t *testing.T) {
		srv := newTestServer(
			middleware.NewLimiter(10, 1),
			middleware.NewLimiter(0, 0.001),
		)
		req := httptest.NewRequest(http.MethodPost, "/in/src-limit", nil)
		req.RemoteAddr = "198.51.100.10:12345"
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("expected Retry-After header")
		}
	})

	t.Run("applies configured trusted proxies from server config", func(t *testing.T) {
		t.Cleanup(func() { middleware.SetTrustedProxies(nil) })

		noopLimiter := middleware.NewLimiter(10, 1)
		_ = New(
			config.ServerConfig{
				Port:           0,
				TrustedProxies: []netip.Prefix{netip.MustParsePrefix("172.18.0.1/32")},
			},
			&handler.AuthHandler{},
			&handler.BookmarkHandler{},
			&handler.TagHandler{},
			&handler.APIKeyHandler{},
			&handler.ContactHandler{},
			&handler.WebhookSourceHandler{},
			nil,
			nil,
			nil,
			nil,
			nil,
			[]byte("jwt-secret"),
			[]byte("pepper"),
			nil,
			noopLimiter,
			noopLimiter,
			noopLimiter,
			noopLimiter,
			noopLimiter,
			logger,
		)

		req := httptest.NewRequest(http.MethodPost, "/in/src-proxy", nil)
		req.RemoteAddr = "172.18.0.1:54321"
		req.Header.Set("X-Forwarded-For", "203.0.113.77")
		if got := middleware.IPKey(req); got != "203.0.113.77" {
			t.Fatalf("IPKey() = %q, want %q", got, "203.0.113.77")
		}
	})
}

type stubWebhookSourceStore struct{}

func (stubWebhookSourceStore) CreateWebhookSource(_ context.Context, userID uuid.UUID, name string) (domain.WebhookSource, error) {
	return domain.WebhookSource{ID: uuid.New(), UserID: userID, SourceID: "src_test", Name: name, IngestPath: "/in/src_test"}, nil
}

func (stubWebhookSourceStore) ListWebhookSources(_ context.Context, _ uuid.UUID) ([]domain.WebhookSource, error) {
	return make([]domain.WebhookSource, 0), nil
}

func (stubWebhookSourceStore) UpdateWebhookSourceName(_ context.Context, id, userID uuid.UUID, name string) (domain.WebhookSource, error) {
	return domain.WebhookSource{ID: id, UserID: userID, SourceID: "src_test", Name: name, IngestPath: "/in/src_test"}, nil
}

func (stubWebhookSourceStore) DeleteWebhookSource(_ context.Context, _, _ uuid.UUID) error {
	return nil
}

func (stubWebhookSourceStore) SetWebhookSourceSecret(_ context.Context, _, _ string, _ []byte, _ int16) (time.Time, error) {
	return time.Now().UTC(), nil
}

func (stubWebhookSourceStore) ClearWebhookSourceSecret(_ context.Context, _, _ string) error {
	return nil
}

func TestServerNew_WiresWebhookSourcesRoutes(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	jwtSecret := []byte("test-secret-at-least-32-bytes-long!!")
	noopLimiter := middleware.NewLimiter(10, 1)
	box, err := auth.NewWebhookSecretBox("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatalf("NewWebhookSecretBox: %v", err)
	}

	srv := New(
		config.ServerConfig{Port: 0},
		&handler.AuthHandler{},
		&handler.BookmarkHandler{},
		&handler.TagHandler{},
		&handler.APIKeyHandler{},
		&handler.ContactHandler{},
		handler.NewWebhookSourceHandler(stubWebhookSourceStore{}, logger),
		nil,
		nil,
		nil,
		nil,
		nil,
		jwtSecret,
		[]byte("pepper"),
		box,
		noopLimiter,
		noopLimiter,
		noopLimiter,
		noopLimiter,
		noopLimiter,
		logger,
	)

	validID := uuid.New().String()
	routes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/webhook-sources"},
		{http.MethodGet, "/webhook-sources"},
		{http.MethodPatch, "/webhook-sources/" + validID},
		{http.MethodDelete, "/webhook-sources/" + validID},
		{http.MethodPost, "/webhook-sources/" + validID + "/secret"},
		{http.MethodDelete, "/webhook-sources/" + validID + "/secret"},
	}

	for _, rt := range routes {
		t.Run("requires JWT on "+rt.method+" "+rt.path, func(t *testing.T) {
			req := httptest.NewRequest(rt.method, rt.path, nil)
			req.Header.Set("X-API-Key", "nuntix_live_ignored_for_jwt_only_route")
			rec := httptest.NewRecorder()
			srv.http.Handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401; body = %s", rec.Code, rec.Body.String())
			}
		})
	}

	t.Run("allows valid JWT without quota middleware", func(t *testing.T) {
		token, err := auth.IssueAccessToken(uuid.New(), jwtSecret)
		if err != nil {
			t.Fatalf("issue token: %v", err)
		}

		req := httptest.NewRequest(http.MethodGet, "/webhook-sources", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		if got := strings.TrimSpace(rec.Body.String()); got != `{"sources":[]}` {
			t.Fatalf("body = %s, want %s", got, `{"sources":[]}`)
		}
	})

	t.Run("wires secretBox to POST and DELETE /webhook-sources/{id}/secret", func(t *testing.T) {
		token, err := auth.IssueAccessToken(uuid.New(), jwtSecret)
		if err != nil {
			t.Fatalf("issue token: %v", err)
		}

		postReq := httptest.NewRequest(http.MethodPost, "/webhook-sources/"+validID+"/secret", nil)
		postReq.Header.Set("Authorization", "Bearer "+token)
		postRec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(postRec, postReq)
		if postRec.Code != http.StatusOK {
			t.Fatalf("POST secret status = %d, want 200; body = %s", postRec.Code, postRec.Body.String())
		}

		delReq := httptest.NewRequest(http.MethodDelete, "/webhook-sources/"+validID+"/secret", nil)
		delReq.Header.Set("Authorization", "Bearer "+token)
		delRec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(delRec, delReq)
		if delRec.Code != http.StatusNoContent {
			t.Fatalf("DELETE secret status = %d, want 204; body = %s", delRec.Code, delRec.Body.String())
		}
	})
}
