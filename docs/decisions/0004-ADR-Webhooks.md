# ADR-0004: Consolidação do estado real dos endpoints de `/webhooks`

## Status: ACCEPTED

## Context

Os endpoints de webhooks fazem parte da superfície da API protegida por `AuthOrAPIKey`, com isolamento multi-tenant por `user_id`. Em V1.1, a superfície de `/webhooks` ainda está em desenvolvimento/consolidação.

## Decisão

**Endpoints da superfície da API protegida por auth (`AuthOrAPIKey`):**

- **`GET /webhooks`** — List webhooks for the authenticated user (scoped by `user_id`, returns `404` if webhook belongs to another user)
- **`POST /webhooks`** — Create a new webhook registration (scoped by `user_id`, returns `404` if attempting to create webhook belonging conceptually to another user — enforced at SQL level)
- **`GET /webhooks/{id}`** — Get one webhook by ID (scoped by `user_id`, returns `404` if webhook belongs to another user)
- **`DELETE /webhooks/{id}`** — Revoke a webhook (scoped by `user_id`, returns `404` if webhook belongs to another user)
- **`POST /webhooks/{id}/test`** — Test endpoint: dispatches a synthetic `webhook.test` payload through the webhook-dispatcher delivery pipeline, respecting HMAC-SHA256 signature and SSRF blocking. Returns HTTP status and delivery result for user validation.

**Autenticação:** Todos os endpoints acima são protegidos por `AuthOrAPIKey` — aceita tanto `Bearer` JWT quanto `X-API-Key: nuntix_live_<hex>`. A chave API tem precedência sobre JWT.

**Isolamento multi-tenant:** Todas as queries SQL incluem `AND user_id = $usuario`. Quando o filtro não corresponde, a query retorna zero rows, o storage layer traduz em `ErrNotFound`, e o handler retorna `404`. Isso evita vazar existência de recursos de outros usuários.

**Integração com dispatcher:** O `POST /webhooks/{id}/test` dispara o payload através do pipeline de entrega do `webhook-dispatchor` (que enfileira no Redis Streams para entrega externa), respeitando assinatura HMAC-SHA256 e bloqueio SSRF.

## Consequências

- Estado V1.1: endpoints implementados com isolamento multi-tenant via `user_id` em todas as queries SQL
- A consistência de `404` (em vez de `403`) garante que nenhum dado de outro usuário vaze
- O endpoint `test` fornece feedback imediato ao usuário sobre a entrega do webhook

## Related

- ADR-0002: Contrato de publicação de eventos
- GLOSSARY.md: AuthOrAPIKey, multi-tenant, SSRF