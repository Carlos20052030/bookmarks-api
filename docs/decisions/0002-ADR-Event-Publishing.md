# ADR-0002: Contrato de publicação de eventos (bookmarks-api → webhook-dispatcher)

## Status: ACCEPTED

## Context

Em V1.1, a `bookmarks-api` publica eventos de forma assíncrona (*fire-and-forget*) quando um bookmark é criado. O contrato atual usa um canal em memória bufferizado.

## Decisão

**Estado atual (V1.1):**
- Publicação assíncrona via canal bufferizado (`capacity: 256`)
- 2 worker goroutines consomem o canal e fazem `HTTP POST` interno para o `webhook-dispatcher`
- Retry simples com backoff curto ou drop controlado quando o canal enche
- Eventos perdidos em restarts ou indisponibilidade temporária são aceitos como comportamento esperado (o usuário não bloqueia)

**Evolução oficial (V2.0):**
- Migrar a publicação para o **Transactional Outbox Pattern** no PostgreSQL
- Gravando o evento na mesma transação do bookmark/tag
- Um relay worker drena da outbox para o `webhook-dispatcher` / Redis Streams
- Elimina perda de eventos em restarts ou indisponibilidade temporária

## Consequências

- V1.1: modelo simples, mas pode perder eventos em falhas de processos
- V2.0: maior complexidade operacional, mas entrega garantida e retry automático

## Related

- ADR-0004: Consolidação dos endpoints de `/webhooks`
- GLOSSARY.md: outbox pattern, fire-and-forget