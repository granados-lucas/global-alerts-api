package ingest_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/db/dbtest"
	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/jackc/pgx/v5/pgxpool"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func event(id string, e am.Event, at time.Time) providers.NormalizedEvent {
	return providers.NormalizedEvent{
		Provider: "datadog", ExternalEventID: id, ExternalAlertID: "m-1", AlertName: "API: erro", Application: "checkout",
		Event: e, OccurredAt: at, Tags: []string{"env:prod"},
	}
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustIngest(t *testing.T, pool *pgxpool.Pool, ev providers.NormalizedEvent) ingest.Result {
	t.Helper()
	r, err := ingest.Ingest(context.Background(), pool, ev, "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPrimeiroEventoCriaAplicacaoEAlertaEAplicaATransicao(t *testing.T) {
	pool := dbtest.New(t)
	r := mustIngest(t, pool, event("e1", am.Triggered, t0))
	if r.Status != ingest.Processed || r.Outcome != ingest.Applied || r.From != am.NoData || r.To != am.Alert {
		t.Fatalf("got %+v", r)
	}
	if n := count(t, pool, "SELECT count(*) FROM applications WHERE name = 'checkout'"); n != 1 {
		t.Fatalf("aplicações: %d", n)
	}
	if n := count(t, pool, "SELECT count(*) FROM audit_log WHERE kind = 'alert_created'"); n != 1 {
		t.Fatalf("alert_created: %d", n)
	}
	if n := count(t, pool, "SELECT count(*) FROM audit_log WHERE kind = 'state_changed' AND from_state = 'no_data' AND to_state = 'alert' AND actor = 'system:datadog'"); n != 1 {
		t.Fatalf("state_changed: %d", n)
	}
}

func TestPrioridadeAusenteFicaNula(t *testing.T) {
	pool := dbtest.New(t)
	mustIngest(t, pool, event("e1", am.Recovered, t0))
	if n := count(t, pool, "SELECT count(*) FROM alerts WHERE priority IS NULL"); n != 1 {
		t.Fatal("priority deveria ser NULL quando a fonte não informa")
	}
}

func TestRepeticaoMesmoEstadoEDuplicataEEventoAntigo(t *testing.T) {
	pool := dbtest.New(t)
	mustIngest(t, pool, event("e1", am.Triggered, t0))

	if r := mustIngest(t, pool, event("e1", am.Recovered, t0.Add(time.Minute))); r.Status != ingest.Duplicate {
		t.Fatalf("mesmo id deveria ser duplicata: %+v", r)
	}
	if r := mustIngest(t, pool, event("e2", am.Triggered, t0.Add(time.Minute))); r.Outcome != ingest.Unchanged {
		t.Fatalf("repetição: %+v", r)
	}
	if r := mustIngest(t, pool, event("e3", am.Recovered, t0.Add(-time.Hour))); r.Outcome != ingest.Stale || r.To != am.Alert {
		t.Fatalf("evento antigo não pode mudar o estado: %+v", r)
	}
	if r := mustIngest(t, pool, event("e4", "", t0.Add(2*time.Minute))); r.Outcome != ingest.Ignored {
		t.Fatalf("sem evento: %+v", r)
	}
	if n := count(t, pool, "SELECT count(*) FROM audit_log WHERE kind = 'state_changed'"); n != 1 {
		t.Fatalf("só uma transição real: %d", n)
	}
}

func TestAlertaArquivadoNaoMudaDeEstado(t *testing.T) {
	pool := dbtest.New(t)
	mustIngest(t, pool, event("e1", am.Triggered, t0))
	if _, err := pool.Exec(context.Background(), "UPDATE alerts SET archived_at = now()"); err != nil {
		t.Fatal(err)
	}
	if r := mustIngest(t, pool, event("e2", am.Recovered, t0.Add(time.Minute))); r.Outcome != ingest.Ignored || r.To != am.Alert {
		t.Fatalf("got %+v", r)
	}
}

// Critério da fase 2: 10 eventos simultâneos no mesmo alerta, todos levando ao mesmo estado, geram 1 transição e 1 auditoria.
func TestDezEventosSimultaneosNoMesmoAlertaGeramUmaTransicao(t *testing.T) {
	pool := dbtest.New(t)
	var wg sync.WaitGroup
	results := make([]ingest.Result, 10)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := ingest.Ingest(context.Background(), pool, event(fmt.Sprintf("c%d", i), am.Triggered, t0.Add(time.Duration(i)*time.Millisecond)), "")
			if err != nil {
				t.Error(err)
			}
			results[i] = r
		}()
	}
	wg.Wait()

	applied := 0
	for _, r := range results {
		if r.Outcome == ingest.Applied {
			applied++
		}
	}
	if applied != 1 {
		t.Fatalf("applied = %d, want 1", applied)
	}
	if n := count(t, pool, "SELECT count(*) FROM audit_log WHERE kind = 'state_changed'"); n != 1 {
		t.Fatalf("auditorias de transição = %d, want 1", n)
	}
	if n := count(t, pool, "SELECT count(*) FROM alerts"); n != 1 {
		t.Fatalf("alertas = %d, want 1", n)
	}
}

func TestMesmoEventoReenviadoEmParaleloVirouDuplicata(t *testing.T) {
	pool := dbtest.New(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	processed := 0
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := ingest.Ingest(context.Background(), pool, event("same", am.Triggered, t0), "")
			if err != nil {
				t.Error(err)
			}
			if r.Status == ingest.Processed {
				mu.Lock()
				processed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if processed != 1 {
		t.Fatalf("processados = %d, want 1", processed)
	}
}
