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
