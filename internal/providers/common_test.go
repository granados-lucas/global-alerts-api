package providers

import (
	"encoding/base64"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestParsePrioridadeOpcional(t *testing.T) {
	for in, want := range map[string]int{"P2": 2, "p5": 5, "3": 3, " 1 ": 1} {
		if got := ParsePriority(in); got == nil || *got != want {
			t.Errorf("ParsePriority(%q) = %v, want %d", in, got, want)
		}
	}
	for _, in := range []string{"", "P6", "0", "alta", "null"} {
		if got := ParsePriority(in); got != nil {
			t.Errorf("ParsePriority(%q) = %d, want nil (a prioridade é opcional)", in, *got)
		}
	}
}

func TestParseTime(t *testing.T) {
	want := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, in := range []string{"1767268800000", "2026-01-01T12:00:00Z", "2026-01-01T12:00:00+0000", "2026-01-01T12:00:00.000+00:00"} {
		if got := ParseTime(in); got == nil || !got.Equal(want) {
			t.Errorf("ParseTime(%q) = %v, want %v", in, got, want)
		}
	}
	for _, in := range []string{"", "0", "ontem", "-5"} {
		if got := ParseTime(in); got != nil {
			t.Errorf("ParseTime(%q) deveria ser nil", in)
		}
	}
}

func TestApplicationFromTags(t *testing.T) {
	cases := []struct {
		tags []string
		want string
	}{
		{[]string{"env:prod", "service:checkout"}, "checkout"},
		{[]string{"app:billing"}, "billing"},
		{[]string{"application:x", "service:y"}, "y"},
		{[]string{"SERVICE:Auth"}, "Auth"},
		{[]string{"env:prod", "service: "}, "unassigned"},
		{nil, "unassigned"},
	}
	for _, c := range cases {
		if got := ApplicationFromTags(c.tags); got != c.want {
			t.Errorf("%v = %q, want %q", c.tags, got, c.want)
		}
	}
}

func TestSafeHTTPURLEUnresolvedETokens(t *testing.T) {
	if SafeHTTPURL("javascript:alert(1)") != nil || SafeHTTPURL("") != nil || SafeHTTPURL("ftp://x") != nil {
		t.Fatal("só http(s) passa")
	}
	if got := SafeHTTPURL("https://app.datadoghq.com/monitors/1"); got == nil || *got != "https://app.datadoghq.com/monitors/1" {
		t.Fatalf("got %v", got)
	}
	if !Unresolved("${latestEvent.deepLink}") || !Unresolved(" null ") || !Unresolved("") || Unresolved("ok") {
		t.Fatal("Unresolved")
	}
	if got := TokensFrom("CPU alta service:checkout priority:2 texto livre"); !reflect.DeepEqual(got, []string{"service:checkout", "priority:2"}) {
		t.Fatalf("got %v", got)
	}
}

func TestAutenticacaoDoWebhook(t *testing.T) {
	secret := "segredo-do-webhook-1234567890"
	basic := func(user, pass string) http.Header {
		h := http.Header{}
		h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
		return h
	}
	header := http.Header{}
	header.Set(WebhookSecretHeader, secret)
	wrong := http.Header{}
	wrong.Set(WebhookSecretHeader, "errado")

	cases := []struct {
		name   string
		secret string
		h      http.Header
		want   bool
	}{
		{"cabeçalho", secret, header, true},
		{"basic com qualquer usuário", secret, basic("sns", secret), true},
		{"basic com usuário vazio", secret, basic("", secret), true},
		{"segredo errado", secret, wrong, false},
		{"basic errado", secret, basic("sns", "errado"), false},
		{"sem credencial", secret, http.Header{}, false},
		{"sem segredo configurado nega tudo", "", header, false},
	}
	for _, c := range cases {
		if got := Authenticate(c.secret, c.h); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSourceOf(t *testing.T) {
	cases := map[string]string{
		`{"source":"datadog"}`:                           Datadog,
		`{"source":"appdynamics"}`:                       AppDynamics,
		`{"source":"zabbix"}`:                            "",
		`{"source":7}`:                                   "",
		`{"event_id":"1"}`:                               Generic,
		`{"Type":"Notification","TopicArn":"arn:aws:x"}`: CloudWatch,
		`{"Type":"Notification"}`:                        Generic,
		`nao e json`:                                     Generic,
	}
	for body, want := range cases {
		if got := SourceOf([]byte(body)); got != want {
			t.Errorf("%s: got %q, want %q", body, got, want)
		}
	}
}
