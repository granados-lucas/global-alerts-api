// Package cloudwatch adapta alarmes do CloudWatch entregues pelo Amazon SNS (assinatura HTTPS). Premissas baseadas na
// documentação e NÃO validadas com a AWS real: o SNS autentica o destino com HTTP Basic na URL; o corpo é JSON mesmo com
// `Content-Type: text/plain`; `Message` é o alarme, também em JSON. A assinatura da mensagem do SNS (SigningCertURL) NÃO é
// verificada: quem conhece o segredo pode enviar eventos.
package cloudwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	p "github.com/granados-lucas/global-alerts-api/internal/providers"
)

// AlarmStateEquivalence: o CloudWatch só tem três estados e nenhum "aviso": nunca produz warn.
var AlarmStateEquivalence = map[string]struct {
	State  am.State
	Reason string
}{
	"OK":                {am.OK, "O alarme está dentro do limite."},
	"ALARM":             {am.Alert, "O limite foi ultrapassado."},
	"INSUFFICIENT_DATA": {am.NoData, "Dados insuficientes para avaliar (falta de métrica ou alarme recém-criado)."},
}

type Provider struct {
	TopicARNs []string // vazio = qualquer tópico
	HTTP      *http.Client
}

func (Provider) ID() string { return p.CloudWatch }

type envelope struct {
	Type         string `json:"Type"`
	MessageID    string `json:"MessageId"`
	TopicArn     string `json:"TopicArn"`
	Message      string `json:"Message"`
	Timestamp    string `json:"Timestamp"`
	SubscribeURL string `json:"SubscribeURL"`
}

type alarm struct {
	AlarmName        string  `json:"AlarmName"`
	AlarmDescription *string `json:"AlarmDescription"`
	AlarmArn         string  `json:"AlarmArn"`
	NewStateValue    string  `json:"NewStateValue"`
	StateChangeTime  string  `json:"StateChangeTime"`
}

// Destino do SubscribeURL: só o endpoint do próprio SNS, por https (evita que a aplicação chame outro host).
var snsHost = regexp.MustCompile(`^sns\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)

func (c Provider) allowed(topic string) bool {
	return len(c.TopicARNs) == 0 || slices.Contains(c.TopicARNs, topic)
}

func (c Provider) Handshake(ctx context.Context, raw []byte) (*p.HandshakeResult, error) {
	var m envelope
	if json.Unmarshal(raw, &m) != nil || m.Type == "" {
		return nil, nil // o Parse acusa o payload inválido
	}
	switch m.Type {
	case "UnsubscribeConfirmation":
		return &p.HandshakeResult{Message: "unsubscribe confirmation ignored"}, nil
	case "SubscriptionConfirmation":
	default:
		return nil, nil
	}
	if !c.allowed(m.TopicArn) {
		return nil, fmt.Errorf("%w: topic is not allowed", p.ErrPayload)
	}
	u, err := url.Parse(m.SubscribeURL)
	if err != nil || u.Scheme != "https" || !snsHost.MatchString(u.Hostname()) || u.User != nil {
		return nil, fmt.Errorf("%w: SubscribeURL is not an SNS endpoint", p.ErrPayload)
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	resp, err := noRedirect.Do(req)
	if err != nil {
		return nil, &p.APIError{Message: "SNS subscription confirmation failed (network)"}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &p.APIError{Message: fmt.Sprintf("SNS responded %d to the subscription confirmation", resp.StatusCode), Status: resp.StatusCode}
	}
	return &p.HandshakeResult{Message: "subscription confirmed"}, nil
}

var arnRegion = regexp.MustCompile(`^arn:aws[\w-]*:cloudwatch:([a-z0-9-]+):`)

func consoleLink(arn, name string) string {
	m := arnRegion.FindStringSubmatch(arn)
	if m == nil {
		return ""
	}
	return "https://console.aws.amazon.com/cloudwatch/home?region=" + m[1] + "#alarmsV2:alarm/" + url.PathEscape(name)
}

func (c Provider) Parse(raw []byte) (p.NormalizedEvent, error) {
	var env envelope
	if json.Unmarshal(raw, &env) != nil || env.Type != "Notification" || env.Message == "" || env.MessageID == "" {
		return p.NormalizedEvent{}, fmt.Errorf("%w: Invalid SNS notification", p.ErrPayload)
	}
	if !c.allowed(env.TopicArn) {
		return p.NormalizedEvent{}, fmt.Errorf("%w: topic is not allowed", p.ErrPayload)
	}
	var a alarm
	if json.Unmarshal([]byte(env.Message), &a) != nil || a.AlarmName == "" || a.AlarmArn == "" || a.NewStateValue == "" {
		return p.NormalizedEvent{}, fmt.Errorf("%w: SNS message is not a CloudWatch alarm", p.ErrPayload)
	}
	description := ""
	if a.AlarmDescription != nil {
		description = *a.AlarmDescription
	}
	tokens := p.TokensFrom(description)
	var event am.Event
	if row, ok := AlarmStateEquivalence[a.NewStateValue]; ok {
		event = am.EventTo(row.State)
	}
	at := p.Now()
	if t := p.ParseTime(a.StateChangeTime); t != nil {
		at = *t
	} else if t := p.ParseTime(env.Timestamp); t != nil {
		at = *t
	}
	var priority *int
	for _, tok := range tokens {
		if strings.HasPrefix(strings.ToLower(tok), "priority:") {
			priority = p.ParsePriority(tok[9:])
			break
		}
	}
	return p.NormalizedEvent{
		Provider: p.CloudWatch, ExternalEventID: env.MessageID, ExternalAlertID: a.AlarmArn, AlertName: a.AlarmName,
		Application: p.ApplicationFromTags(tokens), Event: event, OccurredAt: at, Priority: priority,
		Tags: tokens, Link: p.SafeHTTPURL(consoleLink(a.AlarmArn, a.AlarmName)), Raw: raw,
	}, nil
}
