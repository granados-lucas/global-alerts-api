package combination_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/combination"
	"github.com/granados-lucas/global-alerts-api/internal/db/dbtest"
	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/jackc/pgx/v5/pgxpool"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func setAlert(t *testing.T, pool *pgxpool.Pool, monitor string, e am.Event, at time.Time) int64 {
	t.Helper()
	r, err := ingest.Ingest(context.Background(), pool, providers.NormalizedEvent{
		Provider: "datadog", ExternalEventID: monitor + string(e) + at.String(), ExternalAlertID: monitor, AlertName: monitor, Application: "checkout", Event: e, OccurredAt: at,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	return r.AlertID
}

func create(t *testing.T, s combination.Service, in combination.CreateInput) combination.Combination {
	t.Helper()
	c, _, err := s.Create(context.Background(), in, "tester")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDuracaoPassaPorPendingEMudaDeEstadoSoDepoisDoPrazo(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	s := combination.Service{Pool: pool}
	a := setAlert(t, pool, "m1", am.Triggered, t0)
	ten := 600
	c := create(t, s, combination.CreateInput{Name: "C", Rule: "or", DurationSeconds: &ten, AlertIDs: []int64{a}})
	if c.State != "pending" {
		t.Fatalf("regra vale mas falta a duração: %s", c.State)
	}
	step := func(at time.Time) combination.Result {
		r, err := combination.Evaluate(ctx, pool, combination.Options{Now: at})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := step(time.Now().Add(5 * time.Minute)); r.Changed != 0 {
		t.Fatalf("antes do prazo: %+v", r)
	}
	if r := step(time.Now().Add(11 * time.Minute)); r.Changed != 1 {
		t.Fatalf("depois do prazo: %+v", r)
	}
	var state string
	_ = pool.QueryRow(ctx, `SELECT state::text FROM combinations WHERE id = $1`, c.ID).Scan(&state)
	if state != "alert" {
		t.Fatalf("estado: %s", state)
	}
}

func TestSilenciadoEArquivadoNaoContam(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	s := combination.Service{Pool: pool}
	a := setAlert(t, pool, "m1", am.Triggered, t0)
	c := create(t, s, combination.CreateInput{Name: "C", Rule: "or", AlertIDs: []int64{a}})
	if c.State != "alert" {
		t.Fatalf("estado: %s", c.State)
	}
	if _, err := pool.Exec(ctx, `UPDATE alerts SET muted_until = now() + interval '1 hour' WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	r, _ := combination.Evaluate(ctx, pool, combination.Options{})
	if r.Changed != 1 {
		t.Fatalf("silêncio deve voltar a ok: %+v", r)
	}
	_, _ = pool.Exec(ctx, `UPDATE alerts SET muted_until = NULL WHERE id = $1`, a)
	r, _ = combination.Evaluate(ctx, pool, combination.Options{})
	if r.Changed != 1 {
		t.Fatalf("sem silêncio volta a alert: %+v", r)
	}
	_, _ = pool.Exec(ctx, `UPDATE alerts SET archived_at = now() WHERE id = $1`, a)
	r, _ = combination.Evaluate(ctx, pool, combination.Options{})
	if r.Changed != 1 {
		t.Fatalf("arquivado não conta: %+v", r)
	}
}

func TestAvaliacoesConcorrentesGeramUmaTransicaoEUmaExecucaoPorAutomacao(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	s := combination.Service{Pool: pool}

	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mu.Lock(); calls++; mu.Unlock() }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	a := setAlert(t, pool, "m1", am.Recovered, t0)
	c := create(t, s, combination.CreateInput{Name: "C", Rule: "or", AlertIDs: []int64{a}})
	if _, err := combination.AddAutomation(ctx, pool, c.ID, outbound.Input{Name: "avisar", Mode: "webhook", URL: srv.URL, TriggerStates: []string{"alert", "ok"}}, "tester"); err != nil {
		t.Fatal(err)
	}
	setAlert(t, pool, "m1", am.Triggered, t0.Add(time.Minute))

	var wg sync.WaitGroup
	var pmu sync.Mutex
	var pending []combination.Pending
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := combination.Evaluate(ctx, pool, combination.Options{})
			if err != nil {
				t.Error(err)
			}
			pmu.Lock()
			pending = append(pending, r.Pending...)
			pmu.Unlock()
		}()
	}
	wg.Wait()
	if len(pending) != 1 {
		t.Fatalf("automações pendentes: %d, esperado 1", len(pending))
	}
	runner := combination.Runner{Pool: pool, Exec: outbound.NewExecutor([]string{u.Host}, func(string) string { return "" }), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	runner.Run(ctx, pending)

	mu.Lock()
	defer mu.Unlock()
	var transitions, runs int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE kind = 'combination_state_changed'`).Scan(&transitions)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM combination_automation_runs WHERE status = 'success' AND trigger_state = 'alert'`).Scan(&runs)
	if calls != 1 || runs != 1 || transitions != 1 {
		t.Fatalf("chamadas=%d execuções=%d transições=%d", calls, runs, transitions)
	}
}
