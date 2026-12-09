# Changelog

All notable changes to the Bookmarks API will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [V1.1] - 2026-10-25

### Added
- **API Keys (Machine-to-Machine):** New `POST /api-keys`, `GET /api-keys`, and `DELETE /api-keys/{id}` endpoints for server-to-server integrations. Keys are generated with 32 random bytes, prefixed with `nuntix_live_`, hashed with SHA-256 then bcrypt for storage, and returned only once during creation.
- **Hybrid Authentication:** `AuthOrAPIKey` middleware checks `X-API-Key` header first (takes precedence over JWT), falls back to `Authorization: Bearer` token if no API key present. Added `X-API-Key` header support across bookmark, tag, and billing routes.
- **Security Headers:** Added response headers including `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `X-XSS-Protection: 1; mode=block`, `Referrer-Policy: strict-origin-when-cross-origin`, `Content-Security-Policy`, and `Permissions-Policy`. HSTS set conditionally on HTTPS.
- **Body Size Limit:** Maximum 1 MB request body via `http.MaxBytesReader`; requests exceeding this return 413 `Request Entity Too Large`.
- **Password Reset Endpoints:** Added `POST /auth/forgot-password` and `POST /auth/reset-password` with email enumeration protection (always returns 200 OK).
- **Contact Form Endpoint:** Added `POST /contact` with IP-based rate limiting.
- **Me Endpoint:** Added `GET /me` protected by hybrid auth (JWT or API Key) returning the current user ID.
- **Billing Endpoints:** Added `GET /billing/usage`, `GET /billing/checkout`, `POST /billing/portal`, and `POST /billing/stripe-webhook` (public, no auth).

### Changed
- **Authentication Flow:** All protected routes now use hybrid `requireAuthOrAPIKey` middleware instead JWT-only `requireAuth`. API Key authentication via `X-API-Key` header provides machine-to-machine access without JWT.
- **Error Responses:** Consistent JSON error shape `{"error": "...", "message": "..."}` across all endpoints.
- **Ownership Enforcement:** All SQL queries explicitly scoped by `user_id`; cross-user access returns 404 (not 403) to hide resource existence.
- **API Key Lookup:** Uses prefix-based bcrypt comparison (lookup by first 8 hex chars of `nuntix_live_` prefix, then verify full hash) instead of exact hash matching.

### Deprecated
- None

### Fixed
- None

### Removed
- None

## [V1.0] - 2026-10-12

### Added
- Initial release with user authentication (register, login, refresh, logout)
- Bookmark CRUD with tag support and ownership enforcement
- JWT access tokens (15 min) and refresh tokens (7 days)
- Password hashing with bcrypt cost 12
- Rate limiting on auth endpoints (per IP and per email)
- CORS middleware for Nuntix Frontend
- SSRF protection on page title fetching
- Fire-and-forget webhook event publishing to Dispatcher
- Docker Compose deployment with multi-stage Dockerfile
- PostgreSQL migrations with embedded `.sql` files
- Health check endpoint and structured logging
- Backup system with pg_dump and cron retention

### Changed
- None

### Deprecated
- None

### Fixed
- None

### Removed
- None