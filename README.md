# global-alerts-api

Backend em Go do Global Alerts: recebe webhooks de ferramentas de monitoramento, aplica a máquina de estados dos alertas, calcula a saúde de aplicações e jornadas e executa remediações e combinações.

Reconstrução do projeto original (`granados-lucas/alert-state-machine`, TypeScript), que é a **referência executável** até a paridade. Plano: `docs/superpowers/plans/2026-12-25-reconstrucao-go-react-aws.md` naquele repositório.

## Estado

| Fase | O quê | Situação |
|---|---|---|
| 0 | Contrato OpenAPI (`openapi/openapi.yaml`, validado por teste) | feito; revisão do usuário pendente |
| 1 | Domínio puro (`internal/domain`) | feito: máquina de estados, combinações, saúde, silêncio |
| 2 em diante | Banco, ingestão, provedores, API, workers | pendente |

## Comandos

- Testes: `go test ./...`
- Análise estática: `go vet ./...`
