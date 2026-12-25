// Package api liga as rotas HTTP aos serviços. As rotas são as do projeto original (ver openapi/openapi.yaml).
package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/apperr"
	"github.com/granados-lucas/global-alerts-api/internal/combination"
	"github.com/granados-lucas/global-alerts-api/internal/config"
	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/httpx"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/muting"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/granados-lucas/global-alerts-api/internal/providers/datadog"
	"github.com/granados-lucas/global-alerts-api/internal/providers/registry"
	"github.com/granados-lucas/global-alerts-api/internal/reconcile"
	"github.com/granados-lucas/global-alerts-api/internal/service"
	"github.com/jackc/pgx/v5/pgxpool"
)

type API struct {
	Pool      *pgxpool.Pool
	Cfg       config.Config
	Log       *slog.Logger
	Alerts    service.Alerts
	Journey   service.Journeys
	Queries   service.Queries
	Combos    combination.Service
	Muting    muting.Service
	Reconcile reconcile.Service
	// Version e StartedAt aparecem em /api/status e /api/metrics.
	Version   string
	StartedAt time.Time
	// RunAutomations executa as automações de combinação (depois da resposta); nil = não executa.
	RunAutomations func(context.Context, []combination.Pending)
	// AfterResponse roda trabalho que não pode atrasar a resposta (remediações, automações).
	AfterResponse func(func(context.Context))
	// OnIngested trata o que depende de uma transição aplicada: avalia as combinações na hora e devolve o que roda
	// depois da resposta (remediações e automações). execute=false não faz chamadas de saída. nil = nada a fazer.
	OnIngested func(ctx context.Context, res ingest.Result, execute bool) func(context.Context)
}

func New(pool *pgxpool.Pool, cfg config.Config, log *slog.Logger) *API {
	rc := RegistryConfig(cfg)
	known := func(id string) bool { return registry.Get(id, rc) != nil }
	mut := muting.Service{Pool: pool, Known: known, Control: func(id string) providers.MonitorControl { return registry.Control(id, rc) }}
	a := &API{
		StartedAt: time.Now(),
		Pool:      pool, Cfg: cfg, Log: log,
		Muting: mut,
		Alerts: service.Alerts{Pool: pool}, Journey: service.Journeys{Pool: pool}, Queries: service.Queries{Pool: pool}, Combos: combination.Service{Pool: pool},
		AfterResponse: func(f func(context.Context)) { go f(context.WithoutCancel(context.Background())) },
	}
	a.Reconcile = reconcile.Service{Pool: pool, Known: known, Source: func(id string) providers.MonitorSource { return registry.Source(id, rc) }, Recover: mut.Recover,
		OnIngested: func(ctx context.Context, res ingest.Result, execute bool) {
			if a.OnIngested == nil {
				return
			}
			if after := a.OnIngested(ctx, res, execute); after != nil {
				after(ctx) // a reconciliação já roda em segundo plano
			}
		}}
	return a
}

// Handler devolve o roteador. Rotas dinâmicas: sem cache.
func (a *API) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /api/webhooks", a.webhook)

	m.HandleFunc("GET /api/alerts", a.listAlerts)
	m.HandleFunc("POST /api/alerts", a.createAlert)
	m.HandleFunc("GET /api/alerts/{id}", a.withID(a.getAlert))
	m.HandleFunc("PATCH /api/alerts/{id}", a.withID(a.patchAlert))
	m.HandleFunc("DELETE /api/alerts/{id}", a.withID(a.archiveAlert))
	m.HandleFunc("POST /api/alerts/{id}/remediations", a.withID(a.createRemediation))
	m.HandleFunc("PATCH /api/alerts/{id}/remediations/{remediationId}", a.withID(a.patchRemediation))

	m.HandleFunc("GET /api/combinations", a.listCombinations)
	m.HandleFunc("POST /api/combinations", a.createCombination)
	m.HandleFunc("POST /api/combinations/evaluate", a.evaluateCombinations)
	m.HandleFunc("GET /api/combinations/{id}", a.withID(a.getCombination))
	m.HandleFunc("PATCH /api/combinations/{id}", a.withID(a.patchCombination))
	m.HandleFunc("DELETE /api/combinations/{id}", a.withID(a.archiveCombination))
	m.HandleFunc("POST /api/combinations/{id}/automations", a.withID(a.createAutomation))
	m.HandleFunc("PATCH /api/combinations/{id}/automations/{automationId}", a.withID(a.patchAutomation))

	m.HandleFunc("POST /api/alerts/{id}/mute", a.withID(a.muteAlert))
	m.HandleFunc("POST /api/alerts/{id}/unmute", a.withID(a.unmuteAlert))
	m.HandleFunc("GET /api/mute-operations", a.listMuteOperations)
	m.HandleFunc("POST /api/mute-operations/recover", a.recoverMuteOperations)

	m.HandleFunc("GET /api/reconciliation", a.listReconciliations)
	m.HandleFunc("POST /api/reconciliation", a.startReconciliation)
	m.HandleFunc("GET /api/reconciliation/{id}", a.withID(a.getReconciliation))

	m.HandleFunc("GET /api/applications", a.listApplications)
	m.HandleFunc("GET /api/applications/{name}", a.getApplication)
	m.HandleFunc("GET /api/recent-changes", a.recentChanges)
	m.HandleFunc("GET /api/state-machine", a.stateMachine)

	m.HandleFunc("GET /api/journeys", a.listJourneys)
	m.HandleFunc("POST /api/journeys", a.createJourney)
	m.HandleFunc("GET /api/journeys/{id}", a.withID(a.getJourney))
	m.HandleFunc("PATCH /api/journeys/{id}", a.withID(a.patchJourney))
	m.HandleFunc("DELETE /api/journeys/{id}", a.withID(a.deleteJourney))
	m.HandleFunc("PUT /api/journeys/{id}/applications", a.withID(a.putJourneyApplications))

	m.HandleFunc("GET /api/status", a.status)
	m.HandleFunc("GET /api/metrics", a.metrics)
	m.HandleFunc("GET /api/health/live", func(w http.ResponseWriter, _ *http.Request) { httpx.JSON(w, 200, map[string]string{"status": "ok"}) })
	m.HandleFunc("GET /api/health", a.ready)
	return m
}

var idRe = regexp.MustCompile(`^\d{1,15}$`)

func parseID(v string) (int64, bool) {
	if !idRe.MatchString(v) {
		return 0, false
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n, true
}

// withID valida {id} (inteiro positivo de até 15 dígitos; senão 400 "invalid id").
func (a *API) withID(h func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseID(r.PathValue("id"))
		if !ok || id == 0 {
			httpx.Error(w, http.StatusBadRequest, "invalid id")
			return
		}
		h(w, r, id)
	}
}

func (a *API) actor(r *http.Request) string { return httpx.Actor(r, a.Cfg.AuthUserHeader) }

func (a *API) ready(w http.ResponseWriter, r *http.Request) {
	var one int
	if err := a.Pool.QueryRow(r.Context(), "SELECT 1").Scan(&one); err != nil {
		httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "database unavailable"})
		return
	}
	httpx.JSON(w, 200, map[string]string{"status": "ok"})
}

func (a *API) stateMachine(w http.ResponseWriter, _ *http.Request) {
	httpx.JSON(w, 200, map[string]any{"states": am.States, "events": am.Events, "edges": edges()})
}

type edgeJSON struct {
	From  am.State `json:"from"`
	Event am.Event `json:"event"`
	To    am.State `json:"to"`
}

func edges() []edgeJSON {
	var out []edgeJSON
	for _, e := range am.Edges() {
		out = append(out, edgeJSON{e.From, e.Event, e.To})
	}
	return out
}

func invalidQuery(path, message string) error {
	return apperr.Invalid(apperr.Issue{Path: path, Message: message})
}

func intParam(r *http.Request, name string, min, max int64) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < min || n > max {
		return 0, invalidQuery(name, "must be an integer between "+strconv.FormatInt(min, 10)+" and "+strconv.FormatInt(max, 10))
	}
	return n, nil
}

func decodeBody[T any](r *http.Request) (T, error) {
	var v T
	err := httpx.Decode(r, &v)
	return v, err
}

func marshal(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// RegistryConfig traduz a configuração do ambiente para o registro de fontes.
func RegistryConfig(cfg config.Config) registry.Config {
	rc := registry.Config{CloudWatchTopicARNs: cfg.CloudWatchTopicARNs}
	if d := cfg.Datadog; d != nil {
		rc.Datadog = &datadog.APIConfig{BaseURL: d.BaseURL, APIKey: d.APIKey, AppKey: d.AppKey}
	}
	return rc
}
