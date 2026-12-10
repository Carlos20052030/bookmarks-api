# Glossary — Bookmarks API

A curated list of technical terms, concepts, and abbreviations used across the codebase, ADRs, and documentation.

## A

**AuthOrAPIKey** — Middleware that validates either a Bearer access token (`Authorization: Bearer`) or an API Key (`X-API-Key: nuntix_live_<hex>`). If X-API-Key is present, it takes precedence and JWT is not attempted. Falls back to JWT validation if no API key header is provided.

**bcrypt** — A adaptive work-factor password hashing function used for storing user passwords and API key hashes in the current v1.1 implementation. Cost 12 is used for interactive logins.

**Bounded buffer** — An in-memory channel with fixed capacity (256 events) used as the event queue between bookmarks-api and webhook-dispatcher in v1.1.

**CSP** — Content Security Policy, a response header that restricts which resources the browser may load for a given page.

**Dispatcher** — The webhook-dispatcher service that receives fire-and-forget events from bookmarks-api, processes them, and delivers them to external endpoints (e.g., Stripe webhooks).

**Event publishing** — The mechanism by which bookmarks-api publishes `bookmark.created` events asynchronously to the webhook-dispatcher without blocking the HTTP response.

**Fire-and-forget** — An asynchronous publish pattern where the sender does not wait for or guarantee delivery of the event. The API request returns immediately after pushing the event to the buffer.

**HMAC-SHA256** — A keyed hash construction using SHA-256, proposed as the replacement for SHA-256+bcrpyt in v1.2/v2.0 for API key verification. Uses a server-side pepper for added security.

**Indexed lookup** — The prefix-based lookup mechanism (first 8 hex characters) used to efficiently find API keys stored with bcrypt, since exact hash comparison is not used.

**JWT** — JSON Web Token, used for user authentication with HS256 signing method. Short-lived access tokens (15 min) and opaque refresh tokens (7 days).

**Outbox Pattern** — A database-driven pattern (to be adopted in v2.0) where events are written to a table within the same transaction as the business logic, then drained by a relay worker to the dispatcher/Redis Streams, guaranteeing delivery and retry.

**Pepper** — A secret value added to the hash input (along with the key) for HMAC-SHA256 API key verification, distinct from the key's own entropy.

**Prefix lookup** — The lookup by the first 8 hex characters of the `nuntix_live_` prefixed key, used with bcrypt to efficiently narrow candidates before full bcrypt comparison.

**Refresh token** — An opaque token (32 random bytes, base64url-encoded) used to rotate access tokens. Stored hashed in PostgreSQL. Reuse detection revokes all user sessions.

**ServeMux** — Go's standard library HTTP request multiplexer (`net/http`), used without any third-party router framework.

**SSRF** — Server-Side Request Forgery protection that blocks private, loopback, CGNAT, and link-local IPs at the TCP dial level when fetching page titles.

**Store** — The `internal/storage.Store` wrapper around `*sql.DB` that exposes typed repository methods for all aggregate types (users, bookmarks, tags, API keys, refresh tokens).

**Transactional Outbox** — See Outbox Pattern.

## D

**Dispatcher URL** — The endpoint URL of the webhook-dispatcher service, configured via `DISPATCHER_URL` environment variable (e.g., `http://webhook-dispatcher-dispatcher-1:8080` on Docker Compose).

## H

**HTTP** — The underlying transport layer. bookmarks-api uses `net/http` with `ServeMux` patterns and no external router framework.

## M

**Middleware chain** — The ordered stack of middleware applied to every request: CORS → request-id → logging → recovery → auth (AuthOrAPIKey) → security headers → body limit → handler.

## T

**UUIDv4** — Universally unique identifier version 4, used for all resource IDs (users, bookmarks, tags, API keys, refresh tokens) to prevent enumeration.
