package api

import (
	"net/http"

	"github.com/granados-lucas/global-alerts-api/internal/httpx"
	"github.com/granados-lucas/global-alerts-api/internal/muting"
)

// Silencia o monitor na fonte (prazo e motivo obrigatórios) e registra motivo e ator na auditoria.
func (a *API) muteAlert(w http.ResponseWriter, r *http.Request, id int64) {
	in, err := decodeBody[muting.MuteInput](r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	res, err := a.Muting.Mute(r.Context(), id, in, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	// O estado informado pela fonte pode ter mudado o alerta: remediações e combinações rodam depois da resposta.
	if res.Ingested != nil {
		a.afterIngest(r.Context(), *res.Ingested)
	}
	httpx.JSON(w, 200, res)
}

func (a *API) unmuteAlert(w http.ResponseWriter, r *http.Request, id int64) {
	body, err := httpx.ReadBody(r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	var in muting.UnmuteInput
	if len(body) > 0 { // o corpo é opcional
		if err := httpx.DecodeBytes(body, &in); err != nil {
			httpx.Respond(w, err)
			return
		}
	}
	res, err := a.Muting.Unmute(r.Context(), id, in, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	if res.Ingested != nil {
		a.afterIngest(r.Context(), *res.Ingested)
	}
	httpx.JSON(w, 200, res)
}

func (a *API) listMuteOperations(w http.ResponseWriter, r *http.Request) {
	pending, err := a.Muting.ListPending(r.Context())
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{"pending": pending})
}

// Reexecuta, agora, as operações de silêncio pendentes há mais de 1 minuto.
func (a *API) recoverMuteOperations(w http.ResponseWriter, r *http.Request) {
	res, err := a.Muting.Recover(r.Context())
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, res)
}
