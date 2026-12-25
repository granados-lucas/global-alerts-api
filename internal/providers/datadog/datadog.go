package datadog

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	p "github.com/granados-lucas/global-alerts-api/internal/providers"
)

// Provider lê o payload configurado na integração Webhooks do Datadog. Variáveis `$X` chegam como texto;
// números são aceitos por tolerância.
type Provider struct{}

func (Provider) ID() string { return p.Datadog }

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
	var s [5]string // transition, alert_type, priority, tags, link
	for i, field := range []string{"transition", "alert_type", "priority", "tags", "link"} {
		if s[i], err = b.String(field); err != nil {
			return p.NormalizedEvent{}, err
		}
	}
	lastUpdated, _, err := b.Text("last_updated")
	if err != nil {
		return p.NormalizedEvent{}, err
	}
	tags := []string{}
	for _, tag := range strings.Split(s[3], ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			tags = append(tags, tag)
		}
	}
	at := p.Now()
	if ms, err := strconv.ParseFloat(lastUpdated, 64); err == nil && ms > 0 {
		at = time.UnixMilli(int64(ms)).UTC()
	}
	return p.NormalizedEvent{
		Provider: p.Datadog, ExternalEventID: eventID, ExternalAlertID: monitorID, AlertName: name,
		Application: p.ApplicationFromTags(tags), Event: mapTransition(s[0], s[1]), OccurredAt: at,
		Priority: p.ParsePriority(s[2]), Tags: tags, Link: p.SafeHTTPURL(s[4]), Raw: raw,
	}, nil
}
