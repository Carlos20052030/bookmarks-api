# ADR-0003: Separação entre CI (`ci.yml`) e Deploy (`deploy.yml`)

## Status: ACCEPTED

## Context

Atualmente, `.github/workflows/deploy.yml` combina build, scan de segurança (gosec) e deploy em um único workflow disparado em `push` para `main`. Não existe um pipeline `ci.yml` separado.

## Decisão

**Pipeline de CI (`.github/workflows/ci.yml`):**
- Disparado em todo `push` e `pull_request` (em qualquer branch)
- Roda `go test -race -cover ./...` com cobertura mínima exigida
- Roda `go vet ./...` para detecção de problemas de código
- Roda `gosec ./...` com `confidence=high -severity=high`; falha bloqueia merge/deploy
- Reporta status de testes e cobertura para o pull request

**Pipeline de Deploy (`.github/workflows/deploy.yml`):**
- Disparado apenas em `push` para `main` (após aprovação do CI ou reutilizando o check)
- Focado exclusivamente em:
  - Build da imagem Docker
  - Push/transferência da imagem para o registry da VPS
  - SSH deploy: `git pull origin main` + `docker compose up -d --build`
  - Healthcheck pós-deploy para confirmar que a API está respondendo
- Não contém testes ou lint; esses são responsabilidade do CI

## Consequências

- CI pipeline fornece feedback rápido aos desenvolvedores em PRs
- Deploy pipeline é mais simples e focado apenas na entrega
- Segurança: gosec roda em ambos, mas o bloqueio de merge acontece no CI, não no deploy

## Related

- GLOSSARY.md: ci.yml, deploy.yml, gosec