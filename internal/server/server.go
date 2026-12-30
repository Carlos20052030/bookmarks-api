package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/checkout"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/domain"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/portal"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/quota"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/usage"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/webhook"
	"github.com/Carlos20052030/bookmarks-api/internal/config"
	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
	"github.com/Carlos20052030/bookmarks-api/internal/handler"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	relay "github.com/Carlos20052030/bookmarks-api/internal/relay"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
)

const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 15 * time.Second
	idleTimeout       = 60 * time.Second
	shutdownTimeout   = 10 * time.Second
)

type Server struct {
	http *http.Server
}

// New builds the HTTP server with routes, middleware chain and timeouts.
// The server is not started until Run is called.
func New(
	cfg config.ServerConfig,
	authH *handler.AuthHandler,
	bookmarkH *handler.BookmarkHandler,
	tagH *handler.TagHandler,
	apiKeyH *handler.APIKeyHandler,
	contactH *handler.ContactHandler,
	webhookSourceH *handler.WebhookSourceHandler,
	store *storage.Store, // <-- store para API Key auth
	quotaSvc *quota.InMemoryQuotaService,
	dispClient *dispatcher.Client, // <-- dispatcher client for webhook count
	relayNotifier relay.Notifier, // <-- wakes outbox relay after POST /in/{source_id} commit
	db *sql.DB, // <-- db for webhook handler
	jwtSecret []byte,
	apiKeyPepper []byte,
	secretBox *auth.WebhookSecretBox,
	loginLimiter *middleware.Limiter,
	registerLimiter *middleware.Limiter,
	emailLimiter *middleware.Limiter,
	relayIPLimiter *middleware.Limiter,
	relaySourceLimiter *middleware.Limiter,
	logger *slog.Logger,
) *Server {
	if len(cfg.TrustedProxies) > 0 {
		middleware.SetTrustedProxies(cfg.TrustedProxies)
	}

	mux := http.NewServeMux()
	requireAuth := middleware.Auth(jwtSecret, logger)
	requireAuthOrAPIKey := middleware.AuthOrAPIKey(jwtSecret, apiKeyPepper, store, logger)

	// Public: webhook relay ingest (rate limited by client IP and source_id).
	relayHandler := relay.NewRelayHandler(store, relayNotifier)
	if secretBox != nil {
		relayHandler.WithSecretCipher(secretBox)
	}
	registerRelayRoute(mux, relayHandler, relayIPLimiter, relaySourceLimiter)

	if secretBox != nil && webhookSourceH != nil {
		webhookSourceH.WithSecretCipher(secretBox)
	}

	// Quota middleware - enforce request quotas per user plan.
	// Adapts the store's GetUserBillingInfo to the middleware billingInfoGetter interface.
	billingInfoGetter := middleware.BillingInfoFunc(func(ctx context.Context, userID string) (domain.Plan, error) {
		plan, _, _, _, _, err := store.GetUserBillingInfo(ctx, userID)
		return plan, err
	})
	quotaMiddleware := middleware.EnforceRequestQuota(quotaSvc, billingInfoGetter)

	// hybridProtected combines JWT/API-key auth with quota middleware.
	hybridProtected := func(h http.Handler) http.Handler {
		return requireAuthOrAPIKey(quotaMiddleware(h))
	}

	// Rate limit per IP (normalized to /64 for IPv6) and per email.
	// Both layers must pass. IP blocks network-level abuse; the email
	// layer catches credential stuffing with rotating IPs.
	rateLimitLoginIP := middleware.RateLimit(loginLimiter, middleware.IPKey)
	rateLimitLoginEmail := middleware.RateLimit(emailLimiter, middleware.EmailKeyFromBody)
	rateLimitRegisterIP := middleware.RateLimit(registerLimiter, middleware.IPKey)
	rateLimitRegisterEmail := middleware.RateLimit(emailLimiter, middleware.EmailKeyFromBody)

	// Public routes.
	mux.HandleFunc("GET /health", handleHealth)
	mux.Handle("POST /auth/register",
		rateLimitRegisterIP(rateLimitRegisterEmail(http.HandlerFunc(authH.Register))))
	mux.Handle("POST /auth/login",
		rateLimitLoginIP(rateLimitLoginEmail(http.HandlerFunc(authH.Login))))
	mux.HandleFunc("POST /auth/refresh", authH.Refresh)
	mux.HandleFunc("POST /auth/logout", authH.Logout)

	// Password reset routes (public, rate limited by email)
	rateLimitForgotPasswordIP := middleware.RateLimit(registerLimiter, middleware.IPKey)
	rateLimitForgotPasswordEmail := middleware.RateLimit(emailLimiter, middleware.EmailKeyFromBody)
	mux.Handle("POST /auth/forgot-password",
		rateLimitForgotPasswordIP(rateLimitForgotPasswordEmail(http.HandlerFunc(authH.ForgotPassword))))
	mux.Handle("POST /auth/reset-password",
		rateLimitForgotPasswordIP(rateLimitForgotPasswordEmail(http.HandlerFunc(authH.ResetPassword))))

	// Contact form route (public, rate limited by IP)
	rateLimitContactIP := middleware.RateLimit(registerLimiter, middleware.IPKey)
	mux.Handle("POST /contact", rateLimitContactIP(http.HandlerFunc(contactH.Contact)))

	// Protected: bookmarks (hybrid auth: JWT or API Key).
	mux.Handle("POST /bookmarks", hybridProtected(http.HandlerFunc(bookmarkH.Create)))
	mux.Handle("GET /bookmarks", hybridProtected(http.HandlerFunc(bookmarkH.List)))
	mux.Handle("GET /bookmarks/{id}", hybridProtected(http.HandlerFunc(bookmarkH.Get)))
	mux.Handle("PUT /bookmarks/{id}", hybridProtected(http.HandlerFunc(bookmarkH.Update)))
	mux.Handle("DELETE /bookmarks/{id}", hybridProtected(http.HandlerFunc(bookmarkH.Delete)))
	mux.Handle("POST /bookmarks/{id}/tags/{tagID}", hybridProtected(http.HandlerFunc(bookmarkH.AttachTag)))
	mux.Handle("DELETE /bookmarks/{id}/tags/{tagID}", hybridProtected(http.HandlerFunc(bookmarkH.DetachTag)))

	// Protected: tags (hybrid auth: JWT or API Key).
	mux.Handle("POST /tags", hybridProtected(http.HandlerFunc(tagH.Create)))
	mux.Handle("GET /tags", hybridProtected(http.HandlerFunc(tagH.List)))
	mux.Handle("DELETE /tags/{id}", hybridProtected(http.HandlerFunc(tagH.Delete)))

	// Protected: API Keys (NOVAS ROTAS AQUI)
	mux.Handle("POST /api-keys", requireAuth(http.HandlerFunc(apiKeyH.Create)))
	mux.Handle("GET /api-keys", requireAuth(http.HandlerFunc(apiKeyH.List)))
	mux.Handle("DELETE /api-keys/{id}", requireAuth(http.HandlerFunc(apiKeyH.Revoke)))

	// Protected: webhook sources (JWT only, no request quota middleware).
	mux.Handle("POST /webhook-sources", requireAuth(http.HandlerFunc(webhookSourceH.Create)))
	mux.Handle("GET /webhook-sources", requireAuth(http.HandlerFunc(webhookSourceH.List)))
	mux.Handle("PATCH /webhook-sources/{id}", requireAuth(http.HandlerFunc(webhookSourceH.UpdateName)))
	mux.Handle("DELETE /webhook-sources/{id}", requireAuth(http.HandlerFunc(webhookSourceH.Delete)))
	mux.Handle("POST /webhook-sources/{id}/secret", requireAuth(http.HandlerFunc(webhookSourceH.SetSecret)))
	mux.Handle("DELETE /webhook-sources/{id}/secret", requireAuth(http.HandlerFunc(webhookSourceH.DeleteSecret)))

	// Billing routes
	usageHandler := usage.NewHandler(quotaSvc, store)
	usageHandler.WithWebhookCounter(dispClient)
	usageHandler.WithWebhookCounter(dispClient)
	checkoutHandler := checkout.NewHandler()
	portalHandler := portal.NewHandler(db)
	webhookHandler := webhook.NewHandler(db)

	// Protected: billing usage (requires JWT auth)
	mux.Handle("GET /billing/usage", requireAuth(http.HandlerFunc(usageHandler.ServeHTTP)))

	// Protected: billing checkout (requires JWT auth to get user ID)
	mux.Handle("GET /billing/checkout", requireAuth(http.HandlerFunc(checkoutHandler.ServeHTTP)))

	// Protected: billing portal (requires JWT auth to get user ID)
	mux.Handle("POST /billing/portal", requireAuth(http.HandlerFunc(portalHandler.ServeHTTP)))

	// Public: Stripe webhook (no auth - Stripe doesn't send JWT)
	mux.Handle("POST /billing/stripe-webhook", http.HandlerFunc(webhookHandler.ServeHTTP))

	// Test route protected by hybrid auth (JWT or API Key)
	mux.Handle("GET /me", hybridProtected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userID := middleware.UserIDFromContext(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"user_id": userID.String(),
		})
	})))

	handlerChain := middleware.Chain(mux,
		middleware.CORS,
		middleware.RequestID,
		middleware.Logging(logger),
		middleware.Recovery(logger),
		middleware.SecurityHeaders,
		middleware.BodyLimit(1<<20), // 1 MB body limit
	)

	return &Server{
		http: &http.Server{
			Addr:              fmt.Sprintf(":%d", cfg.Port),
			Handler:           handlerChain,
			ReadHeaderTimeout: readHeaderTimeout,
			ReadTimeout:       readTimeout,
			WriteTimeout:      writeTimeout,
			IdleTimeout:       idleTimeout,
		},
	}
}

// Run starts the HTTP server and blocks until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	errCh := make(chan error, 1)

	go func() {
		slog.Info("http server listening", "addr", s.http.Addr)
		if err := s.http.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		slog.Info("shutdown signal received")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return s.http.Shutdown(shutdownCtx)
	case err := <-errCh:
		return err
	}
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func registerRelayRoute(
	mux *http.ServeMux,
	h http.Handler,
	ipLimiter *middleware.Limiter,
	sourceLimiter *middleware.Limiter,
) {
	rateLimitRelayIP := middleware.RateLimit(ipLimiter, middleware.IPKey)
	rateLimitRelaySource := middleware.RateLimit(sourceLimiter, sourceIDKey)
	mux.Handle("POST /in/{source_id}", rateLimitRelayIP(rateLimitRelaySource(h)))
}

func sourceIDKey(r *http.Request) string {
	sourceID := r.PathValue("source_id")
	if sourceID == "" {
		return ""
	}
	return "source:" + sourceID
}
