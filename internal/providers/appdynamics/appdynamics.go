// Package appdynamics adapta a "HTTP Request Action" das políticas. Baseado na documentação; nunca validado com um controller real.
// A prioridade não existe no AppDynamics: vai fixa no modelo da ação (um modelo por prioridade) e é opcional.
package appdynamics

import (
	"fmt"
	"strings"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	p "github.com/granados-lucas/global-alerts-api/internal/providers"
)

type Row struct {
	State   am.State
	Reason  string
	Assumed bool
}

// EventTypeEquivalence: tipo do evento da política (`${latestEvent.eventType}`) para estado. A documentação lista os sete primeiros
// como exemplos ("podem não ser exaustivos"); os demais fechamentos são suposição. Tipo desconhecido mantém o estado.
var EventTypeEquivalence = map[string]Row{
	"POLICY_OPEN_WARNING":       {am.Warn, "Violação de aviso aberta.", false},
	"POLICY_CONTINUES_WARNING":  {am.Warn, "A violação de aviso continua.", false},
	"POLICY_OPEN_CRITICAL":      {am.Alert, "Violação crítica aberta.", false},
	"POLICY_CONTINUES_CRITICAL": {am.Alert, "A violação crítica continua.", false},
	"POLICY_UPGRADED":           {am.Alert, "A violação subiu de aviso para crítica.", false},
	"POLICY_DOWNGRADED":         {am.Warn, "A violação desceu de crítica para aviso.", false},
	"POLICY_CLOSE_WARNING":      {am.OK, "A violação de aviso terminou.", false},
	"POLICY_CLOSE_CRITICAL":     {am.OK, "A violação crítica terminou (nome não listado na documentação).", true},
	"POLICY_CANCELED_WARNING":   {am.OK, "A violação de aviso foi cancelada (nome não listado na documentação).", true},
	"POLICY_CANCELED_CRITICAL":  {am.OK, "A violação crítica foi cancelada (nome não listado na documentação).", true},
}

type Provider struct{}

func (Provider) ID() string { return p.AppDynamics }

func clean(v string) string {
	if p.Unresolved(v) {
		return ""
	}
	return strings.TrimSpace(v)
}

func (Provider) Parse(raw []byte) (p.NormalizedEvent, error) {
	b, err := p.ParseBody(raw)
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	eventID, err := b.RequiredText("event_id")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	eventType, err := b.String("event_type")
	if err != nil || eventType == "" {
		return p.NormalizedEvent{}, fmt.Errorf("%w: event_type é obrigatório", p.ErrPayload)
	}
	appRaw, err := b.RequiredText("application")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	var t [5]string // health_rule, policy, event_time, priority (Text) e link (String)
	for i, field := range []string{"health_rule", "policy", "event_time", "priority"} {
		if t[i], _, err = b.Text(field); err != nil {
			return p.NormalizedEvent{}, err
		}
	}
	if t[4], err = b.String("link"); err != nil {
		return p.NormalizedEvent{}, err
	}
	application := clean(appRaw)
	// Um alerta é uma regra de saúde de uma aplicação; sem regra, a política.
	rule := clean(t[0])
	if rule == "" {
		rule = clean(t[1])
	}
	if application == "" || rule == "" {
		return p.NormalizedEvent{}, fmt.Errorf("%w: application e regra são obrigatórias", p.ErrPayload)
	}
	var event am.Event
	if row, ok := EventTypeEquivalence[strings.ToUpper(strings.TrimSpace(eventType))]; ok {
		event = am.EventTo(row.State)
	}
	at := p.Now()
	if ts := p.ParseTime(clean(t[2])); ts != nil {
		at = *ts
	}
	tags := []string{}
	if policy := clean(t[1]); policy != "" {
		tags = append(tags, "policy:"+policy)
	}
	return p.NormalizedEvent{
		Provider: p.AppDynamics, ExternalEventID: eventID, ExternalAlertID: application + "/" + rule, AlertName: rule,
		Application: application, Event: event, OccurredAt: at, Priority: p.ParsePriority(clean(t[3])),
		Tags: tags, Link: p.SafeHTTPURL(clean(t[4])), Raw: raw,
	}, nil
}
