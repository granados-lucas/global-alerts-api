// Package generic aceita o JSON canônico para qualquer fonte sem adaptador próprio (script, ferramenta interna).
package generic

import (
	"fmt"
	"strings"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	p "github.com/granados-lucas/global-alerts-api/internal/providers"
)

type Provider struct{}

func (Provider) ID() string { return p.Generic }

func (Provider) Parse(raw []byte) (p.NormalizedEvent, error) {
	b, err := p.ParseBody(raw)
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	eventID, err := b.RequiredText("event_id")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	monitorID, err := b.RequiredText("monitor_id")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	name, err := b.String("monitor_name")
	if err != nil || name == "" {
		return p.NormalizedEvent{}, fmt.Errorf("%w: monitor_name é obrigatório", p.ErrPayload)
	}
	state, err := b.String("state")
	if err != nil || !am.ValidState(am.State(state)) {
		return p.NormalizedEvent{}, fmt.Errorf("%w: state inválido", p.ErrPayload)
	}
	occurred, _, err := b.Text("occurred_at")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	application, err := b.String("application")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	tags, err := b.Strings("tags")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	priority, _, err := b.Text("priority")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	link, err := b.String("link")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	application = strings.TrimSpace(application)
	if application == "" {
		application = p.ApplicationFromTags(tags)
	}
	at := p.Now()
	if t := p.ParseTime(occurred); t != nil {
		at = *t
	}
	return p.NormalizedEvent{
		Provider: p.Generic, ExternalEventID: eventID, ExternalAlertID: monitorID, AlertName: name,
		Application: application, Event: am.EventTo(am.State(state)), OccurredAt: at,
		Priority: p.ParsePriority(priority), Tags: tags, Link: p.SafeHTTPURL(link), Raw: raw,
	}, nil
}
