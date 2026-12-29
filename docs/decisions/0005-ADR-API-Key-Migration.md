# ADR-0005: Migração do hash de API Keys (SHA-256 + bcrypt → HMAC-SHA256)

## Status: IMPLEMENTED

## Context

Em V1.1, as chaves API são geradas com 32 bytes aleatórios (`crypto/rand`), prefixadas com `nuntix_live_`, pre-hashadas com SHA-256 (para caber no limite de 72 bytes do bcrypt) e depois hasheadas com bcrypt. A autenticação usava lookup por prefixo (primeiros 8 chars hex) + comparação bcrypt em toda requisição máquina-a-máquina.

## Decisão

**Migração sem downtime (backward-compatible) com lazy migration:**

1. **Coluna `key_hash_version` na tabela `api_keys` (migration `013`):**
   - `VARCHAR(10) NOT NULL DEFAULT 'v1'` — registros existentes ficam marcados como `'v1'`.
   - Mantida após a transição para suportar futura rotação de pepper (`'v3'`).
   - Índice parcial `idx_api_keys_v1_prefix_active` em `(key_prefix) WHERE key_hash_version = 'v1' AND revoked_at IS NULL`.
   - Índice redundante `idx_api_keys_hash` removido (já coberto por `api_keys_key_hash_key`).
   - `key_prefix` continua populado para exibição no dashboard.

2. **Novas chaves (`v2`):**
   - Gravadas com `HMAC-SHA256(raw_key, API_KEY_PEPPER)` (hex, 64 chars), `key_hash_version = 'v2'`.
   - Lookup exato via `key_hash` + comparação em tempo constante (`hmac.Equal`).
   - `API_KEY_PEPPER` é obrigatória no startup (fail-fast), com mínimo de 32 bytes e distinta de `JWT_SECRET`.

3. **Chaves legadas (`v1`):**
   - Autenticação tenta `v2` (HMAC-SHA256) primeiro; se não encontrar, usa o fallback `v1` por prefixo + bcrypt (`key_hash_version = 'v1' AND revoked_at IS NULL`).
   - Em caso de sucesso no fallback `v1`, a chave é promovida de forma síncrona e idempotente (`WHERE id = $3 AND key_hash_version = 'v1' AND revoked_at IS NULL`).
   - Se o `UPDATE` de promoção falhar temporariamente, a requisição é autenticada e o erro é registrado em log para tentativa na próxima chamada.

## Rollout

1. Gerar e gravar `API_KEY_PEPPER` em `/home/carlos/bookmarks-api/.env` na VPS (com backup no KeePassXC).
2. Incluir `API_KEY_PEPPER` no container `bookmarks-api` do job `e2e-tests` no `reverse-proxy` e no `ci.yml` do `bookmarks-api`.
3. Publicar a migration `013` e o código com dual-path (`v2` + fallback `v1` com lazy migration).
4. Após todas as chaves ativas serem migradas (ou revogadas), remover o fallback bcrypt em versão futura mantendo `key_hash_version`.

## Riscos e Mitigações

- **Perda de `API_KEY_PEPPER`:** invalida todas as chaves `v2`. Mitigação: cópia em gerenciador de senhas (KeePassXC) fora da VPS.
- **Concorrência na lazy migration:** mitigada pela cláusula `WHERE id = $3 AND key_hash_version = 'v1' AND revoked_at IS NULL`.
- **Rollback da migration `013`:** após existirem chaves `v2`, o `down.sql` remove a marca de versão e o código `v1` deixa de validar hashes HMAC-SHA256.

## Related

- GLOSSARY.md: HMAC-SHA256, pepper, key_hash_version
- ADR-0001: (referência arquitetural anterior sobre chaves API)
