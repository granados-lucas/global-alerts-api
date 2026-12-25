package api

import (
	"net/http"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/httpx"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/granados-lucas/global-alerts-api/internal/providers/registry"
	"github.com/granados-lucas/global-alerts-api/internal/telemetry"
)

func (a *API) telemetry(r *http.Request) telemetry.Telemetry {
	rc := RegistryConfig(a.Cfg)
	var ps []telemetry.ProviderStatus
	for _, id := range providers.IDs {
		ps = append(ps, telemetry.ProviderStatus{ID: id, Control: registry.Control(id, rc) != nil, Source: registry.Source(id, rc) != nil})
	}
	version := a.Version
	if version == "" {
		version = "dev"
	}
	return telemetry.Read(r.Context(), a.Pool, telemetry.Options{Providers: ps, WebhookEnabled: a.Cfg.WebhookSecret != "", Version: version, StartedAt: a.StartedAt})
}

// status devolve o estado da própria aplicação (tela /status), lido do banco. Nunca falha: banco fora = db.up falso.
func (a *API) status(w http.ResponseWriter, r *http.Request) {
	httpx.JSON(w, 200, a.telemetry(r))
}

// Métricas no formato de texto do Prometheus. Só agregados: sem nomes de alerta, ids ou usuários.
// Sem login e sem token: o scraper deve alcançar esta rota pela rede interna.
func (a *API) metrics(w http.ResponseWriter, r *http.Request) {
	t := a.telemetry(r)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(metrics.Render(telemetry.Gauges(t, a.StartedAt, time.Now()))))
}
