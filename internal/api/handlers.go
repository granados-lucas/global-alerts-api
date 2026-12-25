package api

import (
	"net/http"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/httpx"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
	"github.com/granados-lucas/global-alerts-api/internal/service"
)

func (a *API) listAlerts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := service.ListParams{State: q.Get("state"), Application: q.Get("application"), Search: q.Get("search")}
	if p.State != "" && !am.ValidState(am.State(p.State)) {
		httpx.Respond(w, invalidQuery("state", "must be ok, warn, alert or no_data"))
		return
	}
	if len(p.Application) > 100 {
		httpx.Respond(w, invalidQuery("application", "at most 100 characters"))
		return
	}
	if len(p.Search) > 100 {
		httpx.Respond(w, invalidQuery("search", "at most 100 characters"))
		return
	}
	limit, err := intParam(r, "limit", 1, 200)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	before, err := intParam(r, "before", 1, 1<<62)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	p.Limit, p.Before = int(limit), before
	res, err := a.Queries.ListAlerts(r.Context(), p)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, res)
}

func (a *API) createAlert(w http.ResponseWriter, r *http.Request) {
	in, err := decodeBody[service.CreateAlertInput](r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	row, err := a.Alerts.Create(r.Context(), in, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, row)
}

func (a *API) getAlert(w http.ResponseWriter, r *http.Request, id int64) {
	d, err := a.Queries.AlertDetail(r.Context(), id)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	if d == nil {
		httpx.Error(w, http.StatusNotFound, "alert not found")
		return
	}
	httpx.JSON(w, 200, d)
}

func (a *API) patchAlert(w http.ResponseWriter, r *http.Request, id int64) {
	patch, err := httpx.DecodeMap(r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	row, err := a.Alerts.Update(r.Context(), id, patch, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, row)
}

func (a *API) archiveAlert(w http.ResponseWriter, r *http.Request, id int64) {
	row, err := a.Alerts.Archive(r.Context(), id, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, row)
}

func (a *API) createRemediation(w http.ResponseWriter, r *http.Request, id int64) {
	in, err := decodeBody[outbound.Input](r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	row, err := a.Alerts.AddRemediation(r.Context(), id, in, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, row)
}

func (a *API) patchRemediation(w http.ResponseWriter, r *http.Request, id int64) {
	rid, ok := parseID(r.PathValue("remediationId"))
	if !ok || rid == 0 {
		httpx.Error(w, http.StatusBadRequest, "invalid id")
		return
	}
	patch, err := httpx.DecodeMap(r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	row, err := a.Alerts.UpdateRemediation(r.Context(), id, rid, patch, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, row)
}

func (a *API) listApplications(w http.ResponseWriter, r *http.Request) {
	apps, err := a.Queries.ApplicationMap(r.Context())
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{"applications": apps})
}

func (a *API) getApplication(w http.ResponseWriter, r *http.Request) {
	d, err := a.Queries.ApplicationDetail(r.Context(), r.PathValue("name"))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	if d == nil {
		httpx.Error(w, http.StatusNotFound, "application not found")
		return
	}
	httpx.JSON(w, 200, d)
}

func (a *API) recentChanges(w http.ResponseWriter, r *http.Request) {
	limit, err := intParam(r, "limit", 1, 50)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	items, err := a.Queries.RecentChanges(r.Context(), int(limit))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{"items": items})
}

func (a *API) listJourneys(w http.ResponseWriter, r *http.Request) {
	m, err := a.Queries.JourneyMap(r.Context())
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, m)
}

func (a *API) createJourney(w http.ResponseWriter, r *http.Request) {
	in, err := decodeBody[service.CreateJourneyInput](r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	row, err := a.Journey.Create(r.Context(), in, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, row)
}

func (a *API) getJourney(w http.ResponseWriter, r *http.Request, id int64) {
	d, err := a.Queries.JourneyDetail(r.Context(), id)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	if d == nil {
		httpx.Error(w, http.StatusNotFound, "journey not found")
		return
	}
	httpx.JSON(w, 200, d)
}

func (a *API) patchJourney(w http.ResponseWriter, r *http.Request, id int64) {
	patch, err := httpx.DecodeMap(r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	row, err := a.Journey.Update(r.Context(), id, patch, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, row)
}

func (a *API) deleteJourney(w http.ResponseWriter, r *http.Request, id int64) {
	if err := a.Journey.Delete(r.Context(), id, a.actor(r)); err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]bool{"deleted": true})
}

func (a *API) putJourneyApplications(w http.ResponseWriter, r *http.Request, id int64) {
	in, err := decodeBody[struct {
		Applications []string `json:"applications"`
	}](r)
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	names, err := a.Journey.SetApplications(r.Context(), id, in.Applications, a.actor(r))
	if err != nil {
		httpx.Respond(w, err)
		return
	}
	httpx.JSON(w, 200, map[string]any{"applications": names})
}
