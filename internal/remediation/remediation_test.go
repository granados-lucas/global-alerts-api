package remediation_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/db/dbtest"
	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/granados-lucas/global-alerts-api/internal/remediation"
	"github.com/granados-lucas/global-alerts-api/internal/service"
)

func TestRemediacaoDisparaSoNoEstadoDeGatilhoERegistraExecucaoEAuditoria(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()

	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		bodies = append(bodies, m)
		mu.Unlock()
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ev := func(id string, e am.Event, d time.Duration) providers.NormalizedEvent {
		return providers.NormalizedEvent{Provider: "datadog", ExternalEventID: id, ExternalAlertID: "m-1", AlertName: "API: erro", Application: "checkout", Event: e, OccurredAt: at.Add(d)}
	}
	first, err := ingest.Ingest(ctx, pool, ev("e0", am.Recovered, 0), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (service.Alerts{Pool: pool}).AddRemediation(ctx, first.AlertID, outbound.Input{Name: "reiniciar", Mode: "webhook", URL: srv.URL}, "tester"); err != nil {
		t.Fatal(err)
	}

	runner := remediation.Runner{Pool: pool, Exec: outbound.NewExecutor([]string{u.Host}, func(string) string { return "" }), Log: slog.Default()}
	for i, e := range []am.Event{am.Triggered, am.Recovered} {
		res, err := ingest.Ingest(ctx, pool, ev("e"+string(rune('1'+i)), e, time.Duration(i+1)*time.Minute), "")
		if err != nil {
			t.Fatal(err)
		}
		runner.OnIngested(ctx, res)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("chamadas: %d (só a transição para alert dispara)", len(bodies))
	}
	alert := bodies[0]["alert"].(map[string]any)
	if bodies[0]["source"] != "global-alerts" || alert["state"] != "alert" || alert["previous_state"] != "ok" || alert["application"] != "checkout" || alert["priority"] != nil {
		t.Fatalf("payload: %v", bodies[0])
	}
	var status string
	var event *int64
	if err := pool.QueryRow(ctx, `SELECT status::text, event_id FROM remediation_runs`).Scan(&status, &event); err != nil || status != "success" || event == nil {
		t.Fatalf("run: %v %v %v", status, event, err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE kind = 'remediation_run' AND actor = 'system:remediation'`).Scan(&n)
	if n != 1 {
		t.Fatalf("auditoria: %d", n)
	}
}

func TestDestinoForaDaListaFicaRegistradoComoPulado(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	ev := providers.NormalizedEvent{Provider: "datadog", ExternalEventID: "e1", ExternalAlertID: "m-1", AlertName: "API: erro", Application: "checkout", Event: am.Triggered, OccurredAt: time.Now().UTC()}
	res, err := ingest.Ingest(ctx, pool, ev, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (service.Alerts{Pool: pool}).AddRemediation(ctx, res.AlertID, outbound.Input{Name: "x", Mode: "webhook", URL: "http://nao-permitido.example/hook"}, "tester"); err != nil {
		t.Fatal(err)
	}
	runner := remediation.Runner{Pool: pool, Exec: outbound.NewExecutor(nil, func(string) string { return "" }), Log: slog.Default()}
	if err := runner.Run(ctx, res.AlertID, "no_data", "alert", res.EventRowID); err != nil {
		t.Fatal(err)
	}
	var status, msg string
	if err := pool.QueryRow(ctx, `SELECT status::text, error FROM remediation_runs`).Scan(&status, &msg); err != nil || status != "skipped" {
		t.Fatalf("run: %v %v %v", status, msg, err)
	}
}
