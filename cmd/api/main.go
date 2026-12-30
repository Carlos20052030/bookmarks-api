package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/auth"
	"github.com/Carlos20052030/bookmarks-api/internal/billing/quota"
	"github.com/Carlos20052030/bookmarks-api/internal/config"
	"github.com/Carlos20052030/bookmarks-api/internal/dispatcher"
	"github.com/Carlos20052030/bookmarks-api/internal/email"
	"github.com/Carlos20052030/bookmarks-api/internal/fetcher"
	"github.com/Carlos20052030/bookmarks-api/internal/handler"
	"github.com/Carlos20052030/bookmarks-api/internal/middleware"
	"github.com/Carlos20052030/bookmarks-api/internal/relay"
	"github.com/Carlos20052030/bookmarks-api/internal/server"
	"github.com/Carlos20052030/bookmarks-api/internal/storage"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("load config", "err", err)
		os.Exit(1)
	}
	middleware.SetTrustedProxies(cfg.Server.TrustedProxies)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := storage.Open(ctx, cfg.Database.DSN())
	if err != nil {
		slog.Error("open database", "err", err)
		os.Exit(1)
	}
	defer db.Close()

	if err := storage.Migrate(ctx, db); err != nil {
		slog.Error("migrate", "err", err)
		os.Exit(1)
	}

	// Rate limits: auth and webhook relay buckets.
	//
	//   loginIP      — 10/min per client IP (normalized to /64 for IPv6)
	//   registerIP   — 5/min per client IP
	//   email        — 10/min per email address, applies to login and register
	//   relayIP      — 120/min (2/s) per client IP on POST /in/{source_id}
	//   relaySource  — 60/min (1/s) per source_id on POST /in/{source_id}
	//
	// The email bucket is what closes the door on credential stuffing from
	// a rotating IP pool: even if the attacker rotates IPs, the target
	// account still gets 10 attempts per minute.
	// Similarly, relayIP caps single-origin floods while allowing legitimate
	// webhook provider bursts, and relaySource caps distributed floods
	// targeting a single webhook source.
	loginLimiter := middleware.NewLimiter(10, 10.0/60.0)
	loginLimiter.StartCleaner(ctx)

	registerLimiter := middleware.NewLimiter(5, 5.0/60.0)
	registerLimiter.StartCleaner(ctx)

	emailLimiter := middleware.NewLimiter(10, 10.0/60.0)
	emailLimiter.StartCleaner(ctx)

	relayIPLimiter := middleware.NewLimiter(120, 120.0/60.0)
	relayIPLimiter.StartCleaner(ctx)

	relaySourceLimiter := middleware.NewLimiter(60, 60.0/60.0)
	relaySourceLimiter.StartCleaner(ctx)

	dispClient := dispatcher.NewClient(cfg.DispatcherURL, cfg.IngestToken)
	defer dispClient.Close()

	titleFetcher := fetcher.New(5 * time.Second)

	store := storage.NewStore(db)

	// Initialize email client (will be nil if RESEND_API_KEY is not set)
	var emailClient *email.ResendClient
	if cfg.ResendAPIKey != "" {
		emailClient = email.NewResendClient(cfg.ResendAPIKey, "")
	}

	authHandler := handler.NewAuthHandler(store, emailClient, cfg.JWT.Secret, cfg.APIKeyPepper, slog.Default())
	bookmarkHandler := handler.NewBookmarkHandler(store, titleFetcher, slog.Default())
	tagHandler := handler.NewTagHandler(store, slog.Default())

	// Initialize the relay for outbox event publication.
	outboxRelay := relay.NewRelay(db, dispClient)
	outboxRelay.Start(ctx)
	defer outboxRelay.Stop()

	// Periodically cleanup old published events (once per minute).
	cleanupTicker := time.NewTicker(60 * time.Second)
	defer cleanupTicker.Stop()
	var cleanupWg sync.WaitGroup
	cleanupWg.Add(1)
	go func() {
		defer cleanupWg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-cleanupTicker.C:
				if err := outboxRelay.CleanupOldEvents(ctx); err != nil {
					slog.Error("relay: cleanup old events failed", "err", err)
				}
			}
		}
	}()

	// Initialize API Keys handler
	apiKeyHandler := handler.NewAPIKeyHandler(store, cfg.APIKeyPepper)

	// Initialize Contact handler
	contactHandler := handler.NewContactHandler(emailClient, slog.Default())

	// Initialize optional webhook signing secret cipher.
	var secretBox *auth.WebhookSecretBox
	if cfg.WebhookSecretKey == "" {
		slog.Warn("WEBHOOK_SECRET_KEY not configured; webhook source signing secret management is disabled")
	} else {
		secretBox, err = auth.NewWebhookSecretBox(cfg.WebhookSecretKey)
		if err != nil {
			slog.Error("init webhook secret box", "err", err)
			os.Exit(1)
		}
	}

	// Initialize Webhook Sources handler
	webhookSourceHandler := handler.NewWebhookSourceHandler(store, slog.Default())
	if secretBox != nil {
		webhookSourceHandler.WithSecretCipher(secretBox)
	}

	// Initialize quota service for billing
	quotaSvc := quota.NewInMemoryQuotaService()

	// Initialize relay handler for POST /in/{source_id} endpoint.
	// RegisterRoutes will be called inside server.New.

	srv := server.New(
		cfg.Server,
		authHandler,
		bookmarkHandler,
		tagHandler,
		apiKeyHandler,
		contactHandler,       // Pass the contact handler to the server
		webhookSourceHandler, // Pass the webhook source handler to the server
		store,                // Pass store for API Key auth
		quotaSvc,             // Pass quota service for billing
		dispClient,           // Pass dispatcher client for webhook count
		outboxRelay,          // Pass outbox relay notifier for POST /in/{source_id}
		db,                   // Pass db for webhook handler
		cfg.JWT.Secret,
		cfg.APIKeyPepper,
		secretBox,
		loginLimiter,
		registerLimiter,
		emailLimiter,
		relayIPLimiter,
		relaySourceLimiter,
		slog.Default(),
	)
	if err := srv.Run(ctx); err != nil {
		slog.Error("server", "err", err)
		os.Exit(1)
	}

	// Wait for the cleanup goroutine to finish before shutdown.
	cleanupWg.Wait()

	slog.Info("shutdown complete")
}
