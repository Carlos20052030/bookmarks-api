# ADR-0005: Migração do hash de API Keys (SHA-256 + bcrypt → HMAC-SHA256)

## Status: PROPOSED

## Context

Em V1.1, as chaves API são geradas com 32 bytes aleatórios (`crypto/rand`), prefixadas com `nuntix_live_`, pre-hashadas com SHA-256 (para caber no limite de 72 bytes do bcrypt) e depois bcrypt'd. A autenticação usa lookup de prefixo (primeiros 8 chars hex) + comparação bcrypt. Esse código legado permanece na V1.1.

## Decisão

**Migração de caminho (zero downtime / backward-compatible na V1.2):**

1. **Adicionar coluna `key_hash_version` (ou `hmac_hash`) na tabela `api_keys`:**
   - Novo valor: `v1` para chaves antigas (SHA-256+bcrpyt), `v2` para chaves novas (HMAC-SHA256)
   - Coluna indexada para suportar a busca mista durante transição

2. **Novas chaves (v1.2 em diante):**
   - Gravadas diretamente com `HMAC-SHA256(key, server_pepper)` indexado por `UNIQUE INDEX`
   - Sem prefixolooup nem bcrypt
   - O `server_pepper` é um segredo adicional carregado via environment variable, separado do `DISPATCHER_URL` ou `JWT_SECRET`

3. **Chaves antigas (v1.1):**
   - Continuam válidas durante o período de transição via fallback
   - Autenticação tenta `HMAC-SHA256` primeiro; se falhar ou versão `v1`, usa o fallback de prefix-lookup de 8 chars + bcrypt
   - No momento da autenticação bem-sucedida (onde a chave raw está disponível em memória), são automaticamente re-hasheadas e promovidas para `HMAC-SHA256` (lazy migration)
   - Isso elimina o bcrypt em uma rodada e remove o código legado na V2.0

**Cronograma estimado:**
- V1.2: adicionar coluna `key_hash_version`, implementar HMAC-SHA256 para novas chaves, lazy migration na autenticação
- V2.0: remover coluna `key_hash_version`, remover todo o código bcrypt relacionado a API keys, remover prefixolooup, apenas HMAC-SHA256 indexado

## Consequências

- V1.1: sem alterações; código legado permanece funcionando
- V1.2: nova coluna na tabela, código dual (HMAC-SHA256 + fallback bcrypt), migration lazy durante auth
- V2.0: código simplificado, apenas HMAC-SHA256 indexado, sem bcrypt, sem prefixolooup

## Risco

- Baixo risco de downtime graças à lazy migration (re-hashing happens em tempo de auth, não em bulk)
- Precisa garantir que o `server_pepper` esteja disponível em todos os ambientes (dev, staging, prod) durante o período de transição

## Related

- GLOSSARY.md: HMAC-SHA256, pepper, key_hash_version
- ADR-0001: (referência arquitetural anterior sobre chaves API)