package datadog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	p "github.com/granados-lucas/global-alerts-api/internal/providers"
)

func TestMuteEnviaPrazoEscopoEChavesNosCabecalhos(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(`{"overall_state":"Alert"}`))
	}))
	defer srv.Close()
	c := Control{APIConfig{BaseURL: srv.URL, APIKey: "api-key-1", AppKey: "app-key-1"}}
	until := time.Unix(1_800_000_000, 0)
	snap, err := c.Mute(context.Background(), "12345", until, "env:prod")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Event != am.Triggered || snap.RawState != "Alert" {
		t.Fatalf("snapshot: %+v", snap)
	}
	if got.Method != "POST" || got.URL.Path != "/api/v1/monitor/12345/mute" || got.URL.Query().Get("end") != "1800000000" || got.URL.Query().Get("scope") != "env:prod" {
		t.Fatalf("requisição: %s %s", got.Method, got.URL)
	}
	if got.Header.Get("DD-API-KEY") != "api-key-1" || got.Header.Get("DD-APPLICATION-KEY") != "app-key-1" {
		t.Fatal("chaves nos cabeçalhos")
	}
}

func TestUnmuteTodosOsEscoposEIdNaoNumerico(t *testing.T) {
	var q string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { q = r.URL.RawQuery; _, _ = w.Write([]byte(`{}`)) }))
	defer srv.Close()
	c := Control{APIConfig{BaseURL: srv.URL, APIKey: "k", AppKey: "a"}}
	if _, err := c.Unmute(context.Background(), "1", "", true); err != nil || q != "all_scopes=true" {
		t.Fatalf("q=%q err=%v", q, err)
	}
	if _, err := c.Unmute(context.Background(), "../x", "", false); err == nil {
		t.Fatal("id não numérico deve falhar sem chamar")
	}
}

func TestErroDoProvedorTrazStatusEMensagemSemChaves(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`{"errors":["Forbidden"]}`))
	}))
	defer srv.Close()
	_, err := Control{APIConfig{BaseURL: srv.URL, APIKey: "segredo-api", AppKey: "segredo-app"}}.Mute(context.Background(), "1", time.Now(), "")
	var api *p.APIError
	if !asAPIError(err, &api) || api.Status != 403 || api.Message != "Datadog responded 403: Forbidden" {
		t.Fatalf("erro: %#v", err)
	}
}

func TestListMonitorsAplicaEquivalenciaELimiteDeUso(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 2 {
			w.Header().Set("X-RateLimit-Reset", "30")
			w.WriteHeader(429)
			return
		}
		if r.URL.Query().Get("page") != "0" || r.URL.Query().Get("page_size") != "2" || r.URL.Query().Get("monitor_tags") != "env:prod,team:a" {
			t.Errorf("query: %s", r.URL.RawQuery)
		}
		w.Header().Set("X-RateLimit-Remaining", "9")
		_, _ = w.Write([]byte(`[{"id":123,"name":"API: erro","overall_state":"Warn","tags":["service:checkout"],"priority":2},{"id":"456","overall_state":"Skipped","tags":[],"priority":9}]`))
	}))
	defer srv.Close()
	s := Source{APIConfig{BaseURL: srv.URL, APIKey: "k", AppKey: "a"}}
	monitors, rl, err := s.ListMonitors(context.Background(), 0, 2, []string{"env:prod", "team:a"})
	if err != nil || len(monitors) != 2 || *rl.Remaining != 9 {
		t.Fatalf("%+v %+v %v", monitors, rl, err)
	}
	m0, m1 := monitors[0], monitors[1]
	if m0.ExternalID != "123" || m0.Application != "checkout" || m0.Event != am.Warned || *m0.Priority != 2 {
		t.Fatalf("m0: %+v", m0)
	}
	if m1.ExternalID != "456" || m1.Name != "monitor 456" || m1.Event != "" || m1.Priority != nil {
		t.Fatalf("m1: %+v", m1)
	}
	_, rl, err = s.ListMonitors(context.Background(), 1, 2, nil)
	var limited *p.RateLimitError
	if !asRateLimit(err, &limited) || *rl.ResetSeconds != 30 {
		t.Fatalf("429: %#v %+v", err, rl)
	}
}

func asAPIError(err error, target **p.APIError) bool        { return errors.As(err, target) }
func asRateLimit(err error, target **p.RateLimitError) bool { return errors.As(err, target) }
