// Package providers define o formato canônico dos eventos. Só os subpacotes de cada fonte conhecem o payload
// de uma ferramenta de monitoramento; o domínio e os serviços usam NormalizedEvent.
package providers

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
)

type NormalizedEvent struct {
	Provider        string
	ExternalEventID string
	ExternalAlertID string
	AlertName       string
	Application     string
	// Event vazio = o provedor informou algo sem efeito na máquina (ex.: renotificação desconhecida).
	Event      am.Event
	OccurredAt time.Time
	Priority   *int // opcional: nil conta como P3 na saúde
	Tags       []string
	Link       *string
	Raw        json.RawMessage
}

// ErrPayload indica corpo inválido para a fonte (o webhook responde 400).
var ErrPayload = errors.New("invalid payload")

// Provider normaliza o corpo do webhook de uma fonte.
type Provider interface {
	ID() string
	// Parse valida e normaliza o corpo; devolve erro que envolve ErrPayload se for inválido.
	Parse(body []byte) (NormalizedEvent, error)
}

// Handshaker trata mensagens de protocolo que não são eventos (ex.: confirmação de assinatura do SNS).
// Devolve nil quando a mensagem não é de protocolo e o fluxo segue para Parse.
type Handshaker interface {
	Handshake(ctx context.Context, body []byte) (*HandshakeResult, error)
}

type HandshakeResult struct{ Message string }

// APIError é a falha ao falar com a API da fonte. Status 0 = sem resposta (rede).
type APIError struct {
	Message string
	Status  int
}

func (e *APIError) Error() string { return e.Message }

// MonitorSnapshot é a resposta de uma ação no monitor: o estado atual que o provedor informa, já como evento da máquina.
type MonitorSnapshot struct {
	Event    am.Event // vazio = sem efeito (estado mantido)
	RawState string
}

// MonitorControl são as ações que a aplicação executa no provedor (hoje: silenciar). Chamadas de saída: sempre com limite de tempo.
// Repetir com os mesmos parâmetros dá o mesmo resultado (idempotente).
type MonitorControl interface {
	Mute(ctx context.Context, externalID string, until time.Time, scope string) (MonitorSnapshot, error)
	Unmute(ctx context.Context, externalID string, scope string, allScopes bool) (MonitorSnapshot, error)
}

// ProviderMonitor é o monitor como o provedor o lista, já com a equivalência de estado aplicada pelo adaptador.
type ProviderMonitor struct {
	ExternalID  string
	Name        string
	Application string
	RawState    string
	Event       am.Event // vazio = manter o estado atual
	Tags        []string
	Priority    *int
}

// RateLimitInfo vem dos cabeçalhos de limite de uso (Datadog: X-RateLimit-*). Nil = ausente.
type RateLimitInfo struct {
	Limit        *float64 `json:"limit,omitempty"`
	Period       *float64 `json:"period,omitempty"`
	Remaining    *float64 `json:"remaining,omitempty"`
	ResetSeconds *float64 `json:"resetSeconds,omitempty"`
	Name         string   `json:"name,omitempty"`
}

// MonitorSource lê os monitores do provedor em lote (reconciliação).
type MonitorSource interface {
	ListMonitors(ctx context.Context, page, pageSize int, tags []string) ([]ProviderMonitor, RateLimitInfo, error)
}

// RateLimitError: o provedor limitou o uso (HTTP 429); espere RateLimit.ResetSeconds antes de tentar de novo.
type RateLimitError struct {
	APIError
	RateLimit RateLimitInfo
}

func (e *RateLimitError) Unwrap() error { return &e.APIError }
