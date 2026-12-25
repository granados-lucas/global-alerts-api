// Package datadog adapta o webhook do Datadog. A equivalência de estados é a fonte única do webhook, do silêncio e da reconciliação.
package datadog

import (
	"strings"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
)

// Equivalence: State vazio = o estado atual é mantido.
type Equivalence struct {
	State  am.State
	Reason string
}

// OverallStateEquivalence: `overall_state` da API de monitores (enum fechado). O significado de Skipped, Ignored e Unknown
// não está nas páginas lidas: as linhas são decisões de produto, a confirmar com quem opera os monitores.
var OverallStateEquivalence = map[string]Equivalence{
	"OK":      {am.OK, "O monitor está saudável."},
	"Warn":    {am.Warn, "Limiar de aviso ultrapassado."},
	"Alert":   {am.Alert, "Limiar crítico ultrapassado."},
	"No Data": {am.NoData, "O monitor não recebe dados (condição própria do Datadog)."},
	"Unknown": {am.NoData, `Sem avaliação ainda: a saúde é desconhecida, o mesmo significado de "sem dados" aqui.`},
	"Skipped": {"", "Avaliação pulada: não informa saúde. O estado atual é mantido."},
	"Ignored": {"", "Ignorado pelo Datadog: não informa saúde. O estado atual é mantido."},
}

// EventFromOverallState devolve o evento que leva ao estado equivalente; vazio quando o estado é mantido ou desconhecido.
func EventFromOverallState(raw string) am.Event {
	row, ok := OverallStateEquivalence[raw]
	if !ok || row.State == "" {
		return ""
	}
	return am.EventTo(row.State)
}

// Webhook: texto da transição ($ALERT_TRANSITION) e tipo ($ALERT_TYPE) viram evento. Os textos "Warn" e "No Data"
// da transição são inferidos (a documentação só lista Triggered/Recovered/Re-Triggered); o alert_type serve de segurança.
var transitionEquivalence = []struct {
	contains string
	event    am.Event
}{
	{"recover", am.Recovered},
	{"no data", am.DataMissing},
	{"no_data", am.DataMissing},
	{"warn", am.Warned},
	{"trigger", am.Triggered},
}

var alertTypeEquivalence = map[string]am.Event{"success": am.Recovered, "warning": am.Warned, "error": am.Triggered}

func mapTransition(transition, alertType string) am.Event {
	t := strings.ToLower(transition)
	for _, row := range transitionEquivalence {
		if strings.Contains(t, row.contains) {
			return row.event
		}
	}
	return alertTypeEquivalence[strings.ToLower(alertType)]
}
