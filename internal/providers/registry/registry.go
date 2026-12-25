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
