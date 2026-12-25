// Package telemetry lê o estado da própria aplicação na hora da consulta (rota /api/status e /api/metrics).
// Vem do banco, não da memória do processo: sobrevive a reinícios e vale com mais de uma instância.
// Se o banco falhar, db.up é falso e o resto fica vazio; quem consulta continua recebendo resposta (o sinal é "banco fora").
package telemetry

import (
	"context"
	"errors"
	"maps"
	"runtime"
	"slices"
	"time"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const recentRemediations = 50

type ProviderStatus struct {
	ID          string     `json:"id"`
	Control     bool       `json:"control"`
	Source      bool       `json:"source"`
	LastEventAt *time.Time `json:"lastEventAt"`
}

type Pool struct {
	Total    int `json:"total"`
	Idle     int `json:"idle"`
	Acquired int `json:"acquired"`
}

type LastReconciliation struct {
	ID         int64      `json:"id"`
	Provider   string     `json:"provider"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	DryRun     bool       `json:"dryRun"`
}

type Telemetry struct {
	DB struct {
		Up        bool     `json:"up"`
		LatencyMs *float64 `json:"latencyMs"`
	} `json:"db"`
	WebhookEnabled bool             `json:"webhookEnabled"`
	Pool           *Pool            `json:"pool"`
	AlertsByState  map[string]int   `json:"alertsByState"`
	Providers      []ProviderStatus `json:"providers"`
	PendingMutes   struct {
		Count    int        `json:"count"`
		OldestAt *time.Time `json:"oldestAt"`
	} `json:"pendingMutes"`
	LastReconciliation *LastReconciliation `json:"lastReconciliation"`
	RecentRemediations struct {
		Total   int `json:"total"`
		Failed  int `json:"failed"`
		Skipped int `json:"skipped"`
	} `json:"recentRemediations"`
	// CombinationsByState conta as combinações não arquivadas por estado.
	CombinationsByState map[string]int `json:"combinationsByState"`
	// CombinationEvaluatorLastRunAt: fim do último ciclo do avaliador periódico (nulo = nunca rodou; parado se passar de 120 s).
	CombinationEvaluatorLastRunAt *time.Time `json:"combinationEvaluatorLastRunAt"`
	Version                       string     `json:"version"`
	UptimeMinutes                 int        `json:"uptimeMinutes"`
}

// Options traz o que não vem do banco.
type Options struct {
	Providers      []ProviderStatus // id, control e source já preenchidos
	WebhookEnabled bool
	Version        string
	StartedAt      time.Time
}

func empty(o Options) Telemetry {
	t := Telemetry{
		WebhookEnabled: o.WebhookEnabled, Version: o.Version, UptimeMinutes: int(time.Since(o.StartedAt).Minutes()),
		AlertsByState:       map[string]int{},
		CombinationsByState: map[string]int{"ok": 0, "pending": 0, "alert": 0},
		Providers:           append([]ProviderStatus{}, o.Providers...),
	}
	for _, s := range am.States {
		t.AlertsByState[string(s)] = 0
	}
	return t
}

func Read(ctx context.Context, pool *pgxpool.Pool, o Options) Telemetry {
	t := empty(o)
	if pool == nil {
		return t
	}
	s := pool.Stat()
	t.Pool = &Pool{Total: int(s.TotalConns()), Idle: int(s.IdleConns()), Acquired: int(s.AcquiredConns())}
	started := time.Now()
	var one int
	if err := pool.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return t
	}
	latency := float64(time.Since(started).Milliseconds())
	t2, err := load(ctx, pool, t)
	if err != nil {
		return t
	}
	t2.DB.Up, t2.DB.LatencyMs = true, &latency
	return t2
}

func load(ctx context.Context, pool *pgxpool.Pool, t Telemetry) (Telemetry, error) {
	counts := func(query string, into map[string]int) error {
		rows, err := pool.Query(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var n int
			if err := rows.Scan(&k, &n); err != nil {
				return err
			}
			into[k] = n
		}
		return rows.Err()
	}
	if err := counts(`SELECT state::text, count(*) FROM alerts WHERE archived_at IS NULL GROUP BY state`, t.AlertsByState); err != nil {
		return t, err
	}
	if err := counts(`SELECT state::text, count(*) FROM combinations WHERE archived_at IS NULL GROUP BY state`, t.CombinationsByState); err != nil {
		return t, err
	}
	rows, err := pool.Query(ctx, `SELECT provider, max(last_event_at) FROM alerts GROUP BY provider`)
	if err != nil {
		return t, err
	}
	last := map[string]*time.Time{}
	for rows.Next() {
		var p string
		var at *time.Time
		if err := rows.Scan(&p, &at); err != nil {
			rows.Close()
			return t, err
		}
		last[p] = at
	}
	rows.Close()
	for i := range t.Providers {
		t.Providers[i].LastEventAt = last[t.Providers[i].ID]
	}
	if err := pool.QueryRow(ctx, `SELECT count(*), min(created_at) FROM mute_operations WHERE status = 'pending'`).Scan(&t.PendingMutes.Count, &t.PendingMutes.OldestAt); err != nil {
		return t, err
	}
	var lr LastReconciliation
	switch err := pool.QueryRow(ctx, `SELECT id, provider, status::text, started_at, finished_at, dry_run FROM reconciliation_runs ORDER BY id DESC LIMIT 1`).
		Scan(&lr.ID, &lr.Provider, &lr.Status, &lr.StartedAt, &lr.FinishedAt, &lr.DryRun); {
	case err == nil:
		t.LastReconciliation = &lr
	case !errors.Is(err, pgx.ErrNoRows):
		return t, err
	}
	// As últimas N execuções pela chave primária: barato mesmo com a tabela grande.
	rr, err := pool.Query(ctx, `SELECT status::text FROM remediation_runs ORDER BY id DESC LIMIT $1`, recentRemediations)
	if err != nil {
		return t, err
	}
	for rr.Next() {
		var st string
		if err := rr.Scan(&st); err != nil {
			rr.Close()
			return t, err
		}
		t.RecentRemediations.Total++
		switch st {
		case "failed":
			t.RecentRemediations.Failed++
		case "skipped":
			t.RecentRemediations.Skipped++
		}
	}
	rr.Close()
	if err := rr.Err(); err != nil {
		return t, err
	}
	err = pool.QueryRow(ctx, `SELECT max(last_run_at) FROM combination_evaluator_heartbeat`).Scan(&t.CombinationEvaluatorLastRunAt)
	return t, err
}

func unix(t *time.Time) float64 {
	if t == nil {
		return 0
	}
	return float64(t.Unix())
}

func perState(m map[string]int) []metrics.Sample {
	out := make([]metrics.Sample, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, metrics.Sample{Labels: metrics.Labels{"state": k}, Value: float64(m[k])})
	}
	return out
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Gauges devolve a telemetria no formato de gauges do Prometheus.
func Gauges(t Telemetry, startedAt, now time.Time) []metrics.Gauge {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	var providerSamples []metrics.Sample
	for _, id := range providers.IDs {
		var at *time.Time
		for _, p := range t.Providers {
			if p.ID == id {
				at = p.LastEventAt
			}
		}
		providerSamples = append(providerSamples, metrics.Sample{Labels: metrics.Labels{"provider": id}, Value: unix(at)})
	}
	oldest := 0.0
	if t.PendingMutes.OldestAt != nil {
		oldest = max(0, now.Sub(*t.PendingMutes.OldestAt).Round(time.Second).Seconds())
	}
	var lastRec *time.Time
	if t.LastReconciliation != nil {
		lastRec = &t.LastReconciliation.StartedAt
	}
	g := []metrics.Gauge{
		{Name: "build_info", Help: "Versão em execução (valor sempre 1).", Samples: []metrics.Sample{{Labels: metrics.Labels{"version": t.Version}, Value: 1}}},
		{Name: "process_uptime_seconds", Help: "Tempo desde o início do processo.", Samples: []metrics.Sample{{Value: now.Sub(startedAt).Round(time.Second).Seconds()}}},
		{Name: "process_resident_memory_bytes", Help: "Memória residente do processo.", Samples: []metrics.Sample{{Value: float64(mem.Sys)}}},
		{Name: "database_up", Help: "1 se o banco respondeu à consulta de teste.", Samples: []metrics.Sample{{Value: b2f(t.DB.Up)}}},
		{Name: "alerts", Help: "Alertas ativos por estado.", Samples: perState(t.AlertsByState)},
		{Name: "last_event_timestamp_seconds", Help: "Instante do último evento aplicado, por fonte (0 = nenhum). Alerte sobre time() - este valor.", Samples: providerSamples},
		{Name: "webhook_enabled", Help: "1 se o segredo do webhook único está configurado (0 = o webhook responde 401 a tudo).", Samples: []metrics.Sample{{Value: b2f(t.WebhookEnabled)}}},
		{Name: "mute_operations_pending", Help: "Operações de silêncio sem desfecho gravado.", Samples: []metrics.Sample{{Value: float64(t.PendingMutes.Count)}}},
		{Name: "mute_operations_oldest_pending_seconds", Help: "Idade da operação de silêncio pendente mais antiga (0 = nenhuma).", Samples: []metrics.Sample{{Value: oldest}}},
		{Name: "reconciliation_last_run_timestamp_seconds", Help: "Início da última reconciliação (0 = nunca).", Samples: []metrics.Sample{{Value: unix(lastRec)}}},
		{Name: "combinations", Help: "Combinações ativas por estado.", Samples: perState(t.CombinationsByState)},
		{Name: "combination_evaluator_last_run_timestamp_seconds", Help: "Fim do último ciclo do avaliador de combinações (0 = nunca). Sem ele a duração das combinações não completa.", Samples: []metrics.Sample{{Value: unix(t.CombinationEvaluatorLastRunAt)}}},
		{Name: "remediation_recent_failed", Help: "Falhas entre as últimas 50 remediações.", Samples: []metrics.Sample{{Value: float64(t.RecentRemediations.Failed)}}},
	}
	if t.DB.LatencyMs != nil {
		g = append(g, metrics.Gauge{Name: "database_latency_seconds", Help: "Latência da consulta de teste ao banco.", Samples: []metrics.Sample{{Value: *t.DB.LatencyMs / 1000}}})
	}
	if t.Pool != nil {
		g = append(g, metrics.Gauge{Name: "database_pool_connections", Help: "Conexões do pool do banco, por situação.", Samples: []metrics.Sample{
			{Labels: metrics.Labels{"state": "total"}, Value: float64(t.Pool.Total)},
			{Labels: metrics.Labels{"state": "idle"}, Value: float64(t.Pool.Idle)},
			{Labels: metrics.Labels{"state": "acquired"}, Value: float64(t.Pool.Acquired)},
		}})
	}
	return g
}
