// Package providers define o formato canônico dos eventos. Só os subpacotes de cada fonte conhecem o payload
// de uma ferramenta de monitoramento; o domínio e os serviços usam NormalizedEvent.
package providers

import (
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
