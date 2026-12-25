package api

import (
	"context"
	"net/http"

	"github.com/granados-lucas/global-alerts-api/internal/httpx"
	"github.com/granados-lucas/global-alerts-api/internal/reconcile"
)

func (a *API) listReconciliations(w http.ResponseWriter, r *http.Request) {
	runs, err := a.Reconcile.List(r.Context(), 20)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{"runs": runs})
}

// Inicia a reconciliação e responde 202 na hora: a leitura de centenas de monitores pode levar minutos
// (limite de uso da fonte). Acompanhe por GET /api/reconciliation/{id}.
func (a *API) startReconciliation(w http.ResponseWriter, r *http.Request) {
	body, err := httpx.ReadBody(r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	opts, trigger, err := reconcile.ParseRequest(body)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	run, err := a.Reconcile.Start(r.Context(), opts, a.actor(r), trigger)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	a.AfterResponse(func(ctx context.Context) { a.Reconcile.Execute(ctx, run.ID, opts) })
	httpx.JSON(w, http.StatusAccepted, map[string]any{"id": run.ID, "status": run.Status, "dryRun": run.DryRun})
}

func (a *API) getReconciliation(w http.ResponseWriter, r *http.Request, id int64) {
	run, err := a.Reconcile.Get(r.Context(), id)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, run)
}
