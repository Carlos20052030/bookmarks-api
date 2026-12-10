# Bookmarks API

![Go Version](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go)
![License](https://img.shields.io/badge/license-MIT-green)
![Status](https://img.shields.io/badge/status-live-brightgreen)

**API core multi-tenant do ecossistema Nuntix** (`api.nuntix.com.br`), integrado aos serviços `reverse-proxy` e `webhook-dispatcher`. **A V1 self-hosted REST API for managing private bookmarks and API keys.** Built with Go, Postgres, JWT, and strict per-user ownership — no HTTP framework, just the standard library.

## The Problem

Most bookmarking tools are either public, lack proper data isolation, or rely on heavy third-party SaaS platforms. If you are building a product that needs to store users' private bookmarks with tags, or if you need to issue secure API keys for machine-to-machine integrations, you need a backend that guarantees **absolute data isolation** and doesn't leak information through side channels.

This API provides a V1 self-hosted implementation designed to handle authentication, authorization, and data storage with security practices appropriate for a single-VPS deployment.

## Features

- **JWT Authentication (Bearer):** Short-lived access tokens (15 min) and opaque refresh tokens (7 days) with rotation. Validated via `Authorization: Bearer <token>` header.
- **API Keys (Machine-to-Machine):** Generate, list, and revoke API keys for external integrations. Keys are hashed with SHA-256 + bcrypt before storage and shown only once during creation. Authentication via `X-API-Key: nuntix_live_<hex>` header — takes precedence over JWT in the auth middleware.
- **Refresh Token Reuse Detection:** Presenting a revoked token immediately revokes every session for that user (mitigating token theft, following RFC 9700).
- **Strict Ownership:** Every SQL query is scoped by user ID. Cross-user access returns `404` (hiding existence) instead of `403`.
- **Timing Attack Mitigation:** Dummy bcrypt verification on unknown emails ensures the login takes the same time whether the account exists or not.
- **Multi-Layer Rate Limiting:** Token bucket per IP (normalized to /64 for IPv6) **and** per email on authentication endpoints. Current limiter is in-memory (single-instance).
- **CORS Ready:** Built-in middleware to allow requests from the Nuntix Frontend (localhost and production domains).
- **SSRF Protection:** When fetching page titles for bookmarks, private, loopback, CGNAT, and link-local IPs are blocked at the TCP dial level.
- **Event-Driven:** Publishes `bookmark.created` events asynchronously (Fire-and-Forget) to a separate Webhook Dispatcher service via an in-memory channel (256-buffered queue).
- **Zero Framework:** `net/http` with Go 1.22+ `ServeMux` patterns; `database/sql` with `pgx` driver.
- **Security Headers:** X-Content-Type-Options, X-Frame-Options, X-XSS-Protection, Referrer-Policy, Content-Security-Policy, Permissions-Policy, Strict-Transport-Security (HSTS), set conditionally on HTTPS.
- **Body Limit:** Maximum 1 MB request body size to prevent resource exhaustion.

## Tech Stack

| Layer | Choice |
|---|---|
| Language | Go 1.27 |
| HTTP | `net/http` (stdlib) |
| Database | Postgres 17 |
| DB driver | `github.com/jackc/pgx/v5/stdlib` |
| Auth | JWT HS256 (user) + API Keys (machine) + opaque refresh tokens |
| Password hashing | `golang.org/x/crypto/bcrypt` (cost 12) |
| Migrations | Versioned `.sql` files, embedded via `//go:embed` |
| Container | Docker (multi-stage, `alpine` runtime) |
| Security Headers | Standard library `net/http` middleware |
| Body Limit | `http.MaxBytesReader` with 1 MB limit |
| Webhook Dispatcher | Fire-and-forget via in-memory channel (256-buffered queue) |
| Rate Limiter | In-memory (single-instance) |
| Stripe (billing/webhooks) | github.com/stripe/stripe-go/v79 |
| Email (transactional/password reset) | Resend API |
| Event Dispatch | Asynchronous in-memory channel (256-buffered queue) to webhook-dispatcher |

## Quick Start

### Prerequisites
- Go 1.27+
- Docker and Docker Compose

### 1. Clone and Configure
```bash
git clone https://github.com/Carlos20052030/bookmarks-api.git
cd bookmarks-api
cp .env.example .env
```

Generate secrets and paste them into `.env`:
```bash
openssl rand -base64 32   # POSTGRES_PASSWORD
openssl rand -base64 48   # JWT_SECRET
```

### 2. Start Postgres and Run
```bash
docker compose up -d db
make run
```

The server listens on `:8080`. Migrations run automatically on boot.

### 3. Verify
```bash
curl http://localhost:8080/health
# {"status":"ok"}
```

## API Endpoints

### Public
| Method | Path | Description |
|---|---|---|
| `GET` | `/health` | Liveness probe |
| `POST` | `/auth/register` | Create account, returns tokens + default API key |
| `POST` | `/auth/login` | Exchange credentials for tokens |
| `POST` | `/auth/refresh` | Rotate refresh token, get a new pair |
| `POST` | `/auth/logout` | Revoke refresh token |
| `POST` | `/auth/forgot-password` | Initiate password reset (returns 200 OK to prevent email enumeration) |
| `POST` | `/auth/reset-password` | Reset password with validation token |
| `POST` | `/contact` | Contact form (rate limited by IP) |

### Protected (JWT Bearer Token)
Require `Authorization: Bearer <access_token>`.
| Method | Path | Description |
|---|---|---|
| `POST` | `/bookmarks` | Create bookmark |
| `GET` | `/bookmarks` | List with pagination and `?tag=<uuid>` filter |
| `GET` | `/bookmarks/{id}` | Get one with tags |
| `PUT` | `/bookmarks/{id}` | Update |
| `DELETE` | `/bookmarks/{id}` | Delete |
| `POST` | `/bookmarks/{id}/tags/{tagID}` | Attach tag |
| `DELETE` | `/bookmarks/{id}/tags/{tagID}` | Detach tag |
| `POST` | `/tags` | Create tag |
| `GET` | `/tags` | List tags |
| `DELETE` | `/tags/{id}` | Delete tag |
| `GET` | `/me` | Get current user ID |
| `GET` | `/billing/usage` | Get usage quota |
| `GET` | `/billing/checkout` | Checkout session |
| `POST` | `/billing/portal` | Billing portal session |

### Protected (API Key - X-API-Key Header)
Authentication via `X-API-Key: nuntix_live_<hex>` header. Takes precedence over JWT.
| Method | Path | Description |
|---|---|---|
| `POST` | `/api-keys` | Generate a new API Key (returns raw key once) |
| `GET` | `/api-keys` | List active and revoked API keys |
| `DELETE` | `/api-keys/{id}` | Revoke an API key |

### Webhooks
| Method | Path | Description |
|---|---|---|
| `POST` | `/billing/stripe-webhook` | Stripe webhook receiver (verified via Stripe-Signature HMAC). Dispatcher processes event asynchronously. |
| `POST` | `/webhooks/{id}/test` | Test endpoint for a registered webhook ID, validates delivery and returns status. |


## Design Notes

- **UUIDs everywhere.** Sequential IDs leak information. UUIDv4 makes enumeration infeasible.
- **`404`, not `403`, for another user's resource.** `403` confirms the resource exists; `404` is indistinguishable from "not found".
- **SHA-256 + bcrypt for API Keys.** Keys generated by `crypto/rand` carry 256 bits of entropy. Pre-hashed with SHA-256 then bcrypt'd to fit within bcrypt's 72-byte input limit. Only the bcrypt hash is persisted; the raw key is never stored. If the database is compromised, the attacker cannot use the keys.
- **API Key Prefix.** Keys are prefixed with `nuntix_live_` to help secret scanners (like GitHub's) identify leaked credentials.
- **Prefix-based lookup.** Since bcrypt hashes comparison is used (not exact hash matching), keys are looked up by their first 8 hex chars prefix for efficiency, then verified with bcrypt comparison.
- **Refresh token rotation.** Every refresh revokes the old token and issues a new one. A reused token signals theft and revokes every session for that user.
- **Migrations in transactions.** Each migration runs in its own transaction and is recorded in `schema_migrations`.
- **Hybrid Auth Middleware.** `AuthOrAPIKey` checks `X-API-Key` header first; if present and valid, JWT is NOT attempted. If no API key, falls back to JWT Bearer token validation.
- **Security Headers.** Response includes CSP, HSTS, X-Content-Type-Options, X-Frame-Options, X-XSS-Protection, Referrer-Policy, and Permissions-Policy. HSTS set only on HTTPS connections.
- **1 MB Body Limit.** Request bodies exceeding 1 MB return 413 Request Entity Too Large.

- **Refresh token storage:** Refresh tokens are stored in PostgreSQL `refresh_tokens` table with SHA-256 hash of the plain token. Server-side revocation on reuse (RFC 9700) automatically revokes all user sessions, mitigating token theft.

- **Event dispatch (fire-and-forget):** Events are published asynchronously via an in-memory channel (256-buffered queue) to the webhook-dispatcher service. An outbox pattern is planned for v2, guaranteeing confirmed delivery and retry attempts in case of temporary failures.

- **Trade-off bcrypt vs HMAC-SHA256 for API keys:** v1.1 API keys carry 256 bits of entropy from `crypto/rand`. Pre-hashed with SHA-256 to fit within bcrypt's 72-byte input limit, with lookup by the first 8 hex characters for efficiency. Migration to direct HMAC-SHA256 verification is planned to reduce latency in the hot path, while retaining bcrypt's adaptive cost factor for future scalability.

This service is the multi-tenant core API of the Nuntix ecosystem (`api.nuntix.com.br`), integrated with `reverse-proxy` and `webhook-dispatcher` services.

## Documentation
- [docs/scope.md](docs/scope.md) — problem, decisions, success criteria
- [docs/architecture.md](docs/architecture.md) — request lifecycle, auth flow, design decisions
- [docs/deployment.md](docs/deployment.md) — production setup (Docker Compose on a VPS)
- [docs/postmortem.md](docs/postmortem.md) — issues found during development
- [docs/roadmap.md](docs/roadmap.md) — build plan and milestones

## License

MIT — see [LICENSE](LICENSE).

## Testing & CI/CD

[![Deploy to VPS](https://github.com/Carlos20052030/bookmarks-api/actions/workflows/deploy.yml/badge.svg)](https://github.com/Carlos20052030/bookmarks-api/actions/workflows/deploy.yml)

- Test suite: `go test ./...` covering auth, billing, fetcher, handler, middleware, storage, and webhook packages
- Deploy to VPS workflow