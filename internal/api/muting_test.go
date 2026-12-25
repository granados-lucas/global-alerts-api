package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/config"
)

type fakeDatadog struct {
	*httptest.Server
	mu    sync.Mutex
	calls []string
	state string
	fail  int    // status HTTP a devolver (0 = ok)
	list  string // corpo de GET /api/v1/monitor
}

func newFakeDatadog(t *testing.T) *fakeDatadog {
	f := &fakeDatadog{state: "OK"}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.URL.Path+"?"+r.URL.RawQuery)
		if r.Method == "GET" && r.URL.Path == "/api/v1/monitor" {
			if r.URL.Query().Get("page") != "0" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(f.list))
			return
		}
		if f.fail != 0 {
			w.WriteHeader(f.fail)
			_, _ = w.Write([]byte(`{"errors":["nope"]}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"overall_state":%q}`, f.state)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeDatadog) config() config.Config {
	return config.Config{WebhookSecret: secret, AuthUserHeader: "x-forwarded-email", Addr: ":0",
		Datadog: &config.DatadogAPI{BaseURL: f.URL, APIKey: "api-key-1", AppKey: "app-key-1"}}
}

func TestSilenciarSemCredenciaisEFonteNaoSuportada(t *testing.T) {
	e := setup(t)
	id := alertID(t, e, "e1", "100", "Triggered")
	if r := e.do("POST", fmt.Sprintf("/api/alerts/%d/mute", id), `{"minutes":30,"reason":"janela de manutenção"}`); r.Status != 503 {
		t.Fatalf("sem credenciais: %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/alerts/9999/mute", `{"minutes":30,"reason":"janela de manutenção"}`); r.Status != 404 {
		t.Fatalf("inexistente: %d", r.Status)
	}
}

func TestSilenciarValidaEntrada(t *testing.T) {
	f := newFakeDatadog(t)
	e := setupWith(t, f.config())
	id := alertID(t, e, "e1", "100", "Triggered")
	for name, body := range map[string]string{
		"sem prazo":    `{"reason":"janela de manutenção"}`,
		"prazo demais": `{"minutes":10081,"reason":"janela de manutenção"}`,
		"motivo curto": `{"minutes":30,"reason":"ok"}`,
		"escopo vazio": `{"minutes":30,"reason":"janela de manutenção","scope":" "}`,
		"tipo errado":  `{"minutes":"30","reason":"janela de manutenção"}`,
	} {
		if r := e.do("POST", fmt.Sprintf("/api/alerts/%d/mute", id), body); r.Status != 400 {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("entrada inválida não chega ao provedor: %v", f.calls)
	}
}

func TestSilenciarChamaOProvedorAntesDeGravarEAplicaOEstadoInformado(t *testing.T) {
	f := newFakeDatadog(t)
	f.state = "Alert"
	e := setupWith(t, f.config())
	id := alertID(t, e, "e1", "100", "Recovered") // alerta em ok

	r := e.do("POST", fmt.Sprintf("/api/alerts/%d/mute", id), `{"minutes":30,"reason":"janela de manutenção","scope":"env:prod"}`)
	if r.Status != 200 {
		t.Fatalf("mute: %d %s", r.Status, r.Body)
	}
	got := r.json(t)
	synced := got["synced"].(map[string]any)
	if got["reason"] != "janela de manutenção" || got["scope"] != "env:prod" || synced["state"] != "alert" || synced["outcome"] != "applied" {
		t.Fatalf("resposta: %v", got)
	}
	until, _ := time.Parse(time.RFC3339, got["mutedUntil"].(string))
	if d := time.Until(until); d < 29*time.Minute || d > 31*time.Minute {
		t.Fatalf("prazo: %v", d)
	}
	if len(f.calls) != 1 || f.calls[0][:len("/api/v1/monitor/100/mute")] != "/api/v1/monitor/100/mute" {
		t.Fatalf("chamadas: %v", f.calls)
	}

	detail := e.do("GET", fmt.Sprintf("/api/alerts/%d", id), "").json(t)
	alert := detail["alert"].(map[string]any)
	if alert["state"] != "alert" || alert["mutedUntil"] == nil || alert["mutedBy"] == nil || alert["muteReason"] != "janela de manutenção" || alert["providerState"] != "Alert" {
		t.Fatalf("alerta: %v", alert)
	}
	var kinds int
	_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_log WHERE kind = 'monitor_muted' AND alert_id = $1`, id).Scan(&kinds)
	if kinds != 1 {
		t.Fatalf("auditoria monitor_muted: %d", kinds)
	}

	// Reativar usa o escopo gravado e limpa o silêncio.
	r = e.do("POST", fmt.Sprintf("/api/alerts/%d/unmute", id), ``)
	if r.Status != 200 || r.json(t)["mutedUntil"] != nil {
		t.Fatalf("unmute: %d %s", r.Status, r.Body)
	}
	if last := f.calls[len(f.calls)-1]; last != "/api/v1/monitor/100/unmute?scope=env%3Aprod" {
		t.Fatalf("unmute chamou %s", last)
	}
	alert = e.do("GET", fmt.Sprintf("/api/alerts/%d", id), "").json(t)["alert"].(map[string]any)
	if alert["mutedUntil"] != nil || alert["mutedScope"] != nil {
		t.Fatalf("silêncio não foi limpo: %v", alert)
	}
}

func TestFalhaDoProvedorNaoMudaOAlertaEFicaAuditada(t *testing.T) {
	f := newFakeDatadog(t)
	f.fail = 403
	e := setupWith(t, f.config())
	id := alertID(t, e, "e1", "100", "Triggered")

	r := e.do("POST", fmt.Sprintf("/api/alerts/%d/mute", id), `{"minutes":30,"reason":"janela de manutenção"}`)
	if r.Status != 502 {
		t.Fatalf("mute com 403 do provedor: %d %s", r.Status, r.Body)
	}
	alert := e.do("GET", fmt.Sprintf("/api/alerts/%d", id), "").json(t)["alert"].(map[string]any)
	if alert["mutedUntil"] != nil {
		t.Fatalf("o alerta não pode ficar silenciado: %v", alert)
	}
	var failed, pending int
	_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_log WHERE kind = 'monitor_mute_failed'`).Scan(&failed)
	_ = e.pool.QueryRow(t.Context(), `SELECT count(*) FROM mute_operations WHERE status = 'pending'`).Scan(&pending)
	if failed != 1 || pending != 0 {
		t.Fatalf("falhas auditadas=%d pendentes=%d", failed, pending)
	}
}

func TestOperacaoPendenteRecentePedeEsperaEAntigaERecuperada(t *testing.T) {
	f := newFakeDatadog(t)
	e := setupWith(t, f.config())
	id := alertID(t, e, "e1", "100", "Triggered")
	ctx := t.Context()
	// Simula um processo que caiu entre o provedor e o banco: operação gravada e nunca fechada.
	if _, err := e.pool.Exec(ctx, `INSERT INTO mute_operations (alert_id, action, actor, reason, minutes, until) VALUES ($1, 'mute', 'alguem', 'janela de manutenção', 30, now() + interval '30 minutes')`, id); err != nil {
		t.Fatal(err)
	}
	if r := e.do("POST", fmt.Sprintf("/api/alerts/%d/mute", id), `{"minutes":5,"reason":"outra tentativa"}`); r.Status != 409 {
		t.Fatalf("pendente recente: %d %s", r.Status, r.Body)
	}
	if n := len(e.do("GET", "/api/mute-operations", "").json(t)["pending"].([]any)); n != 1 {
		t.Fatalf("pendentes: %d", n)
	}
	if got := e.do("POST", "/api/mute-operations/recover", "").json(t); got["found"] != 0.0 {
		t.Fatalf("recente não é recuperada: %v", got)
	}

	if _, err := e.pool.Exec(ctx, `UPDATE mute_operations SET created_at = now() - interval '5 minutes'`); err != nil {
		t.Fatal(err)
	}
	got := e.do("POST", "/api/mute-operations/recover", "").json(t)
	if got["found"] != 1.0 || got["succeeded"] != 1.0 || got["failed"] != 0.0 || got["errors"] != 0.0 {
		t.Fatalf("recuperação: %v", got)
	}
	alert := e.do("GET", fmt.Sprintf("/api/alerts/%d", id), "").json(t)["alert"].(map[string]any)
	if alert["mutedUntil"] == nil || alert["mutedBy"] != "alguem" {
		t.Fatalf("a operação recuperada deve gravar o silêncio: %v", alert)
	}
	var recovered bool
	_ = e.pool.QueryRow(ctx, `SELECT recovered FROM mute_operations`).Scan(&recovered)
	if !recovered {
		t.Fatal("deve ficar marcada como recuperada")
	}

	// Silêncio cujo prazo já passou não é repetido: encerra como falha.
	if _, err := e.pool.Exec(ctx, `INSERT INTO mute_operations (alert_id, action, actor, reason, minutes, until, created_at) VALUES ($1, 'mute', 'alguem', 'x', 1, now() - interval '1 minute', now() - interval '5 minutes')`, id); err != nil {
		t.Fatal(err)
	}
	callsBefore := len(f.calls)
	got = e.do("POST", "/api/mute-operations/recover", "").json(t)
	if got["failed"] != 1.0 || len(f.calls) != callsBefore {
		t.Fatalf("prazo vencido: %v calls=%d→%d", got, callsBefore, len(f.calls))
	}
}
