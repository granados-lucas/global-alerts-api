// Package registry liga o id de uma fonte ao seu adaptador.
package registry

import (
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/granados-lucas/global-alerts-api/internal/providers/appdynamics"
	"github.com/granados-lucas/global-alerts-api/internal/providers/cloudwatch"
	"github.com/granados-lucas/global-alerts-api/internal/providers/datadog"
	"github.com/granados-lucas/global-alerts-api/internal/providers/generic"
)

type Config struct {
	CloudWatchTopicARNs []string
	Datadog             *datadog.APIConfig // nil = sem credenciais: silenciar e reconciliar indisponíveis
}

// Control devolve as ações de escrita da fonte, ou nil quando não estão configuradas.
func Control(id string, cfg Config) providers.MonitorControl {
	if id == providers.Datadog && cfg.Datadog != nil {
		return datadog.Control{APIConfig: *cfg.Datadog}
	}
	return nil
}

// Source devolve a leitura em lote de monitores da fonte, ou nil quando não está configurada.
func Source(id string, cfg Config) providers.MonitorSource {
	if id == providers.Datadog && cfg.Datadog != nil {
		return datadog.Source{APIConfig: *cfg.Datadog}
	}
	return nil
}

// Get devolve o adaptador da fonte, ou nil se o id for desconhecido.
func Get(id string, cfg Config) providers.Provider {
	switch id {
	case providers.Datadog:
		return datadog.Provider{}
	case providers.CloudWatch:
		return cloudwatch.Provider{TopicARNs: cfg.CloudWatchTopicARNs}
	case providers.AppDynamics:
		return appdynamics.Provider{}
	case providers.Generic:
		return generic.Provider{}
	}
	return nil
}
