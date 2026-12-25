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

// OnIngested executa tudo: é o gancho do webhook e do silêncio.
func (h Hooks) OnIngested(ctx context.Context, res ingest.Result) { h.Handle(ctx, res, true) }

// Handle: só transições aplicadas contam. Com execute=false (ex.: reconciliação com remediate desligado) as combinações
// ainda são reavaliadas, mas nenhuma chamada de saída é feita.
func (h Hooks) Handle(ctx context.Context, res ingest.Result, execute bool) {
	if res.Outcome != ingest.Applied {
		return
	}
	var wg sync.WaitGroup
	if execute {
		wg.Add(1)
		go func() { defer wg.Done(); h.Remediation.OnIngested(ctx, res) }()
	}
	// Uma falha aqui não derruba nada: o avaliador periódico recupera.
	out, err := combination.Evaluate(ctx, h.Remediation.Pool, combination.Options{AlertID: &res.AlertID})
	if err != nil {
		h.Log.Error("Combination evaluation failed", "alertId", res.AlertID, "err", err.Error())
	} else if execute {
		h.Automations.Run(ctx, out.Pending)
	}
	wg.Wait()
}
