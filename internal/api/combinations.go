package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/combination"
	"github.com/granados-lucas/global-alerts-api/internal/httpx"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
)

// runAutomations executa as automações depois da resposta (o gancho é opcional: sem ele, nada roda).
func (a *API) runAutomations(pending []combination.Pending) {
	if a.RunAutomations != nil && len(pending) > 0 {
		a.AfterResponse(func(ctx context.Context) { a.RunAutomations(ctx, pending) })
	}
}

func (a *API) listCombinations(w http.ResponseWriter, r *http.Request) {
	items, err := a.Combos.List(r.Context(), r.URL.Query().Get("includeArchived") == "true")
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
}

func (a *API) createCombination(w http.ResponseWriter, r *http.Request) {
	in, err := decodeBody[combination.CreateInput](r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	c, pending, err := a.Combos.Create(r.Context(), in, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	a.runAutomations(pending)
	httpx.JSON(w, http.StatusCreated, c)
}

func (a *API) getCombination(w http.ResponseWriter, r *http.Request, id int64) {
	d, err := a.Combos.Get(r.Context(), id)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	if d == nil {
		httpx.Error(w, http.StatusNotFound, "combination not found")
		return
	}
	httpx.JSON(w, 200, d)
}

func (a *API) patchCombination(w http.ResponseWriter, r *http.Request, id int64) {
	patch, err := httpx.DecodeMap(r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	c, pending, err := a.Combos.Update(r.Context(), id, patch, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	a.runAutomations(pending)
	httpx.JSON(w, 200, c)
}

// Arquivar: o histórico, as automações e a auditoria ficam.
func (a *API) archiveCombination(w http.ResponseWriter, r *http.Request, id int64) {
	c, pending, err := a.Combos.Update(r.Context(), id, map[string]json.RawMessage{"archived": json.RawMessage("true")}, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	a.runAutomations(pending)
	httpx.JSON(w, 200, c)
}

// evaluateCombinations é chamada pelo avaliador periódico: reavalia tudo, grava o heartbeat e executa as automações depois da resposta.
func (a *API) evaluateCombinations(w http.ResponseWriter, r *http.Request) {
	res, err := combination.Evaluate(r.Context(), a.Pool, combination.Options{})
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	if err := combination.RecordRun(r.Context(), a.Pool, time.Now()); err != nil {
		httpx.Respond(w, err)
		return
	}
	a.runAutomations(res.Pending)
	httpx.JSON(w, 200, map[string]int{"evaluated": res.Evaluated, "changed": res.Changed, "failed": res.Failed})
}

func (a *API) createAutomation(w http.ResponseWriter, r *http.Request, id int64) {
	in, err := decodeBody[outbound.Input](r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	row, err := combination.AddAutomation(r.Context(), a.Pool, id, in, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, row)
}

func (a *API) patchAutomation(w http.ResponseWriter, r *http.Request, id int64) {
	aid, ok := parseID(r.PathValue("automationId"))
	if !ok || aid == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid id")
		return
	}
	patch, err := httpx.DecodeMap(r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	row, err := combination.UpdateAutomation(r.Context(), a.Pool, id, aid, patch, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, row)
}
