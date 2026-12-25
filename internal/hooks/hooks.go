// Package hooks reúne o que acontece depois de uma transição aplicada: remediações do alerta e
// reavaliação das combinações que o contêm (com as automações que isso dispara).
package hooks

import (
	"context"
	"log/slog"
	"sync"

	"github.com/granados-lucas/global-alerts-api/internal/combination"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/remediation"
)

type Hooks struct {
	Remediation remediation.Runner
	Automations combination.Runner
	Log         *slog.Logger
}

// Handle avalia as combinações que contêm o alerta AGORA (o estado delas já vale quando a resposta sai) e devolve o que
// roda depois da resposta: remediações do alerta e automações das combinações que mudaram. Só transições aplicadas contam.
// Com execute=false (ex.: reconciliação com remediate desligado) as combinações são reavaliadas, mas nenhuma chamada de saída é feita.
// Uma falha na avaliação não derruba nada: o avaliador periódico recupera.
func (h Hooks) Handle(ctx context.Context, res ingest.Result, execute bool) func(context.Context) {
	if res.Outcome != ingest.Applied {
		return nil
	}
	out, err := combination.Evaluate(ctx, h.Remediation.Pool, combination.Options{AlertID: &res.AlertID})
	if err != nil {
		h.Log.Error("Combination evaluation failed", "alertId", res.AlertID, "err", err.Error())
	}
	if !execute {
		return nil
	}
	return func(ctx context.Context) {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); h.Remediation.OnIngested(ctx, res) }()
		h.Automations.Run(ctx, out.Pending)
		wg.Wait()
	}
}
