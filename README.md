# global-alerts-api

Backend em Go do Global Alerts: recebe webhooks de ferramentas de monitoramento, aplica a máquina de estados dos alertas, calcula a saúde de aplicações e jornadas e executa remediações e combinações.

Reconstrução do projeto original (`granados-lucas/alert-state-machine`, TypeScript), que é a **referência executável** até a paridade. Plano: `docs/superpowers/plans/2026-12-25-reconstrucao-go-react-aws.md` naquele repositório.

## Estado

| Fase | O quê | Situação |
|---|---|---|
| 0 | Contrato OpenAPI (`openapi/openapi.yaml`, validado por teste) | feito; revisão do usuário pendente |
| 1 | Domínio puro (`internal/domain`) | feito |
| 2 | Banco e ingestão idempotente e serializada por alerta | feito |
| 3 | Webhook único e provedores (genérico, Datadog, CloudWatch, AppDynamics) | feito |
| 4 | Jornadas, alertas e remediação (allowlist, `env:NOME`, limite de concorrência) | feito |
| 5 | Silêncio com recuperação, reconciliação, combinações, `/api/status` e `/api/metrics`, `cmd/worker` | feito |
| 5, aceite | `simulator run` contra a API Go | **`OK: the main application matches the oracle`**, 0 divergências (32 aplicações, 200 monitores, 1500 eventos) |
| 6 e 7 | Infra (Terraform) e web (Next.js) | em outros repositórios |

Rodar o aceite: PostgreSQL de teste (`compose.test.yaml`), `cmd/migrate`, `cmd/api` com `REMEDIATION_ALLOWED_HOSTS=127.0.0.1:9100` e `DD_API_BASE_URL=http://127.0.0.1:9100`, e `node src/cli.mjs run` do `simulator/` deste repositório (cópia adaptada do original, sem prioridade) apontando para a API. A API também precisa de `SIMULATOR_REMEDIATION_TOKEN`, `WEBHOOK_SECRET`, `DD_API_KEY` e `DD_APP_KEY` com os mesmos valores do simulador (a remediação lê o token por `env:`; sem ele, os 96 disparos esperados chegam como 0).

## Executáveis

- `cmd/api`: API HTTP (`DATABASE_URL`, `WEBHOOK_SECRET`, `REMEDIATION_ALLOWED_HOSTS`, `DD_API_KEY`/`DD_APP_KEY`/`DD_SITE`, `AUTH_USER_HEADER`, `CLOUDWATCH_TOPIC_ARNS`, `ADDR`, `LOG_LEVEL`, `APP_VERSION`).
- `cmd/migrate`: aplica `migrations/` (nunca roda na subida da API).
- `cmd/worker`: chama a API para avaliar combinações (`--evaluate-every`) e reconciliar (`--reconcile-every`). Sem ele, combinações com duração ficam em "pending".

## Comandos

- Testes: `go test ./...`
- Análise estática: `go vet ./...`
