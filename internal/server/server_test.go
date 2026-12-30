package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/Carlos20052030/bookmarks-api/internal/config"
	"github.com/Carlos20052030/bookmarks-api/internal/handler"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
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
			nil,
			nil,
			nil,
			nil,
			nil,
			[]byte("jwt-secret"),
			[]byte("pepper"),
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
			nil,
			nil,
			nil,
			nil,
			nil,
			[]byte("jwt-secret"),
			[]byte("pepper"),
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
