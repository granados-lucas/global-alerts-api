package registry_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/granados-lucas/global-alerts-api/internal/providers/cloudwatch"
	"github.com/granados-lucas/global-alerts-api/internal/providers/registry"
)

func parse(t *testing.T, id, body string) providers.NormalizedEvent {
	t.Helper()
	pr := registry.Get(id, registry.Config{})
	if pr == nil {
		t.Fatalf("fonte %s sem adaptador", id)
	}
	ev, err := pr.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func mustFail(t *testing.T, id, body string) {
	t.Helper()
	if _, err := registry.Get(id, registry.Config{}).Parse([]byte(body)); err == nil {
		t.Fatalf("%s: deveria recusar %s", id, body)
	}
}

func TestTodasAsFontesTemAdaptador(t *testing.T) {
	for _, id := range providers.IDs {
		if registry.Get(id, registry.Config{}) == nil {
			t.Errorf("%s sem adaptador", id)
		}
	}
	if registry.Get("zabbix", registry.Config{}) != nil {
		t.Error("fonte desconhecida não pode ter adaptador")
	}
}

func TestDatadog(t *testing.T) {
	ev := parse(t, providers.Datadog, `{"source":"datadog","event_id":"abc","monitor_id":12345,"monitor_name":"API: erro",
		"transition":"Triggered","alert_type":"error","priority":"P2","tags":"env:prod, service:checkout","last_updated":"1767268800000","link":"https://app.datadoghq.com/monitors/12345"}`)
	if ev.ExternalAlertID != "12345" || ev.Application != "checkout" || ev.Event != am.Triggered || ev.Priority == nil || *ev.Priority != 2 {
		t.Fatalf("%+v", ev)
	}
	if !ev.OccurredAt.Equal(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)) || ev.Link == nil || len(ev.Tags) != 2 {
		t.Fatalf("%+v", ev)
	}
	// Prioridade ausente continua válida.
	if ev := parse(t, providers.Datadog, `{"event_id":"1","monitor_id":"2","monitor_name":"n","transition":"Recovered"}`); ev.Priority != nil || ev.Event != am.Recovered || ev.Application != "unassigned" {
		t.Fatalf("%+v", ev)
	}
	mustFail(t, providers.Datadog, `{"monitor_id":"2","monitor_name":"n"}`)
	mustFail(t, providers.Datadog, `{"event_id":"1","monitor_id":"2"}`)
	mustFail(t, providers.Datadog, `[1,2]`)
}

func TestDatadogTransicoes(t *testing.T) {
	cases := []struct {
		transition, alertType string
		want                  am.Event
	}{
		{"Triggered", "", am.Triggered}, {"Re-Triggered", "", am.Triggered}, {"Recovered", "", am.Recovered},
		{"Warn", "", am.Warned}, {"No Data", "", am.DataMissing}, {"", "error", am.Triggered}, {"", "success", am.Recovered},
		{"", "warning", am.Warned}, {"", "info", ""},
	}
	for _, c := range cases {
		body := `{"event_id":"1","monitor_id":"2","monitor_name":"n","transition":"` + c.transition + `","alert_type":"` + c.alertType + `"}`
		if got := parse(t, providers.Datadog, body).Event; got != c.want {
			t.Errorf("%q/%q: got %q, want %q", c.transition, c.alertType, got, c.want)
		}
	}
}

func TestGenerico(t *testing.T) {
	ev := parse(t, providers.Generic, `{"event_id":"e","monitor_id":"m","monitor_name":"n","state":"warn","application":" billing ","priority":3,"tags":["a:b"]}`)
	if ev.Event != am.Warned || ev.Application != "billing" || ev.Priority == nil || *ev.Priority != 3 {
		t.Fatalf("%+v", ev)
	}
	if ev := parse(t, providers.Generic, `{"event_id":"e","monitor_id":"m","monitor_name":"n","state":"ok","tags":["service:x"]}`); ev.Application != "x" || ev.Priority != nil {
		t.Fatalf("%+v", ev)
	}
	mustFail(t, providers.Generic, `{"event_id":"e","monitor_id":"m","monitor_name":"n","state":"critical"}`)
	mustFail(t, providers.Generic, `{"event_id":"e","monitor_id":"m","monitor_name":"n","state":"ok","tags":"nao-e-lista"}`)
}

func TestAppDynamics(t *testing.T) {
	ev := parse(t, providers.AppDynamics, `{"source":"appdynamics","event_id":"1","event_type":"POLICY_OPEN_CRITICAL","application":"Loja","health_rule":"CPU alta","policy":"Pol","event_time":"2026-01-01T12:00:00Z","priority":"P1","link":"${latestEvent.deepLink}"}`)
	if ev.ExternalAlertID != "Loja/CPU alta" || ev.Event != am.Triggered || ev.Link != nil || ev.Priority == nil || *ev.Priority != 1 || ev.Tags[0] != "policy:Pol" {
		t.Fatalf("%+v", ev)
	}
	// Sem regra, vale a política; tipo desconhecido mantém o estado; prioridade ausente é válida.
	ev = parse(t, providers.AppDynamics, `{"event_id":"2","event_type":"OUTRO","application":"Loja","policy":"Pol"}`)
	if ev.AlertName != "Pol" || ev.Event != "" || ev.Priority != nil {
		t.Fatalf("%+v", ev)
	}
	mustFail(t, providers.AppDynamics, `{"event_id":"3","event_type":"POLICY_OPEN_CRITICAL","application":"${app}","health_rule":"x"}`)
	mustFail(t, providers.AppDynamics, `{"event_id":"3","event_type":"POLICY_OPEN_CRITICAL","application":"Loja"}`)
}

const alarmJSON = `{\"AlarmName\":\"CPU\",\"AlarmDescription\":\"CPU alta service:pagamentos priority:2\",\"AlarmArn\":\"arn:aws:cloudwatch:us-east-1:111:alarm:CPU\",\"NewStateValue\":\"ALARM\",\"StateChangeTime\":\"2026-01-01T12:00:00.000+0000\"}`

func TestCloudWatch(t *testing.T) {
	ev := parse(t, providers.CloudWatch, `{"Type":"Notification","MessageId":"m-1","TopicArn":"arn:aws:sns:us-east-1:111:t","Message":"`+alarmJSON+`"}`)
	if ev.Event != am.Triggered || ev.Application != "pagamentos" || ev.Priority == nil || *ev.Priority != 2 || ev.ExternalEventID != "m-1" {
		t.Fatalf("%+v", ev)
	}
	if ev.Link == nil || !strings.Contains(*ev.Link, "region=us-east-1") {
		t.Fatalf("link: %v", ev.Link)
	}
	mustFail(t, providers.CloudWatch, `{"Type":"Notification","MessageId":"m","Message":"nao json"}`)
	mustFail(t, providers.CloudWatch, `{"Type":"SubscriptionConfirmation","MessageId":"m","Message":"x"}`)

	only := cloudwatch.Provider{TopicARNs: []string{"arn:aws:sns:us-east-1:111:permitido"}}
	if _, err := only.Parse([]byte(`{"Type":"Notification","MessageId":"m","TopicArn":"arn:aws:sns:us-east-1:111:outro","Message":"` + alarmJSON + `"}`)); err == nil {
		t.Fatal("tópico fora da lista deveria ser recusado")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCloudWatchHandshake(t *testing.T) {
	var called string
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		called = r.URL.String()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Header: http.Header{}}, nil
	})}
	pr := cloudwatch.Provider{HTTP: client}
	confirm := func(url string) string {
		return `{"Type":"SubscriptionConfirmation","MessageId":"1","TopicArn":"arn:aws:sns:us-east-1:111:t","SubscribeURL":"` + url + `"}`
	}

	got, err := pr.Handshake(context.Background(), []byte(confirm("https://sns.us-east-1.amazonaws.com/?Action=ConfirmSubscription")))
	if err != nil || got == nil || got.Message != "subscription confirmed" || !strings.Contains(called, "ConfirmSubscription") {
		t.Fatalf("got %v %v (chamou %q)", got, err, called)
	}
	called = ""
	for _, bad := range []string{"http://sns.us-east-1.amazonaws.com/x", "https://evil.example.com/x", "https://user:pw@sns.us-east-1.amazonaws.com/x", "https://sns.us-east-1.amazonaws.com.evil.com/x"} {
		if _, err := pr.Handshake(context.Background(), []byte(confirm(bad))); err == nil {
			t.Errorf("%s deveria ser recusada", bad)
		}
	}
	if called != "" {
		t.Fatalf("nenhuma URL fora do SNS pode ser chamada (chamou %q)", called)
	}
	if r, err := pr.Handshake(context.Background(), []byte(`{"Type":"UnsubscribeConfirmation","MessageId":"1"}`)); err != nil || r == nil {
		t.Fatalf("%v %v", r, err)
	}
	if r, err := pr.Handshake(context.Background(), []byte(`{"Type":"Notification","MessageId":"1"}`)); err != nil || r != nil {
		t.Fatalf("notificação não é handshake: %v %v", r, err)
	}
}
