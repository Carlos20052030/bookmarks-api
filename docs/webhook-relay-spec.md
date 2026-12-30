# Nuntix Webhook Relay — Vertical Slice Spec (MVP)

## Goal
Receive external webhooks via a public URL (`POST /in/{source_id}`), durably persist them in PostgreSQL **before** responding, forward them to `webhook-dispatcher` with retry/SSRF/HMAC protection, and allow inspection and manual replay in `/deliveries`.

## Scope (IN)
- Public endpoint `POST /in/{source_id}` on the gateway (`bookmarks-api`).
- Strict payload limit: **60 KiB** for the request body and **64 KiB** for the serialized dispatcher envelope (`413 Payload Too Large` if exceeded, matching `webhook-dispatcher`'s 64 KiB MVP limit).
- Durable persistence in Postgres (source of truth) before returning `202 Accepted`.
- Forward to `webhook-dispatcher` via `X-Ingest-Token` keeping `user_id` isolated.
- `/deliveries` frontend view (HTTP status, payload, attempts, **Resend** button).

## Out of Scope (NOT now)
- Do not delete `bookmarks`, `tags`, or legacy migrations yet.
- Do not refactor API key cryptography (`HMAC-SHA256` with pepper).
- Do not touch Prometheus/metrics in `cloudmonitor`.
- Do not alter existing billing/Stripe logic.

## Definition of Done (DoD)
1. `POST /in/{source_id}` with payload <= 60 KiB (and serialized dispatcher envelope <= 64 KiB) returns `202 Accepted` and persists to Postgres.
2. Payload > 60 KiB (or serialized dispatcher envelope > 64 KiB) returns `413` before persisting.
3. Even if the destination endpoint is offline, the event is stored as failed in `/deliveries`.
4. **Resend** button triggers a new real delivery attempt and updates status.
