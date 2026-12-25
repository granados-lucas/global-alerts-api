package api_test

import (
	"fmt"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStatusEMetricasRefletemOBanco(t *testing.T) {
	metrics.Reset() // os contadores são do processo: zera para contar só este teste
	f := newFakeDatadog(t)
	e := setupWith(t, f.config())
	a1 := alertID(t, e, "e1", "100", "Triggered")
	alertID(t, e, "e2", "200", "Recovered")
	e.hook("datadog", "e1", "100", "Triggered", "") // duplicata
	e.do("POST", "/api/webhooks", `{"source":"zabbix"}`, "X-Webhook-Secret", secret)
	e.do("POST", "/api/webhooks", `{}`)
	e.do("POST", "/api/combinations", fmt.Sprintf(`{"name":"C","rule":"or","alertIds":[%d]}`, a1))

	st := e.do("GET", "/api/status", "").json(t)
	by := st["alertsByState"].(map[string]any)
	if st["db"].(map[string]any)["up"] != true || by["alert"] != 1.0 || by["ok"] != 1.0 || by["warn"] != 0.0 || st["webhookEnabled"] != true || st["version"] != "dev" {
		t.Fatalf("status: %v", st)
	}
	if st["combinationsByState"].(map[string]any)["alert"] != 1.0 || st["combinationEvaluatorLastRunAt"] != nil {
		t.Fatalf("combinações: %v", st["combinationsByState"])
	}
	var dd map[string]any
	for _, p := range st["providers"].([]any) {
		if p.(map[string]any)["id"] == "datadog" {
			dd = p.(map[string]any)
		}
	}
	if dd["control"] != true || dd["source"] != true || dd["lastEventAt"] == nil {
		t.Fatalf("datadog: %v", dd)
	}
	e.do("POST", "/api/combinations/evaluate", "")
	if e.do("GET", "/api/status", "").json(t)["combinationEvaluatorLastRunAt"] == nil {
		t.Fatal("o avaliador deve gravar o heartbeat")
	}

	req := httptest.NewRequest("GET", "/api/metrics", nil)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("métricas: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	for _, want := range []string{
		`global_alerts_webhook_requests_total{outcome="applied",provider="datadog"} 2`,
		`global_alerts_webhook_requests_total{outcome="duplicate",provider="datadog"} 1`,
		`global_alerts_webhook_requests_total{outcome="unknown_source",provider="unknown"} 1`,
		`global_alerts_webhook_requests_total{outcome="unauthorized",provider="unknown"} 1`,
		`global_alerts_alerts{state="alert"} 1`, `global_alerts_database_up 1`, `global_alerts_webhook_enabled 1`,
		`global_alerts_combinations{state="alert"} 1`, `global_alerts_build_info{version="dev"} 1`,
		`# TYPE global_alerts_webhook_duration_seconds histogram`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("faltou %q", want)
		}
	}
	if strings.Contains(body, "API: erro") || strings.Contains(body, "checkout") {
		t.Error("métricas não podem trazer nomes de alertas")
	}
}
