// Package remediation dispara as remediações de um alerta depois de uma transição aplicada.
// Cada execução vira uma linha em remediation_runs e uma entrada de auditoria.
package remediation

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/audit"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Runner struct {
	Pool *pgxpool.Pool
	Exec *outbound.Executor
	Log  *slog.Logger
}

type remediation struct {
	id     int64
	name   string
	target outbound.Target
}

type alertCtx struct {
	id          int64
	name        string
	application string
	priority    *int
	tags        []string
	link        *string
}

// OnIngested é o gancho da API: só transições aplicadas disparam remediações.
func (r Runner) OnIngested(ctx context.Context, res ingest.Result) {
	if res.Outcome != ingest.Applied {
		return
	}
	if err := r.Run(ctx, res.AlertID, string(res.From), string(res.To), res.EventRowID); err != nil {
		r.Log.Error("Remediation lookup failed", "alertId", res.AlertID, "err", err.Error())
	}
}

// Run busca as remediações ativas que reagem ao novo estado e executa todas, em paralelo.
func (r Runner) Run(ctx context.Context, alertID int64, from, to string, eventID int64) error {
	rems, err := r.triggered(ctx, alertID, to)
	if err != nil || len(rems) == 0 {
		return err
	}
	a, err := r.alert(ctx, alertID)
	if err != nil {
		return err
	}
	spec := a.spec(from, to)
	var wg sync.WaitGroup
	for _, rem := range rems {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out := r.Exec.Run(ctx, rem.target, spec)
			metrics.Inc("remediation_runs_total", metrics.Labels{"status": out.Status})
			if err := r.record(ctx, rem, a.id, eventID, to, out); err != nil {
				r.Log.Error("Remediation run not recorded", "remediationId", rem.id, "err", err.Error())
			}
		}()
	}
	wg.Wait()
	return nil
}

func (r Runner) triggered(ctx context.Context, alertID int64, state string) ([]remediation, error) {
	rows, err := r.Pool.Query(ctx, `SELECT id, name, mode::text, url, method, headers, body_template, timeout_ms
		FROM remediations WHERE alert_id = $1 AND enabled AND $2::alert_state = ANY(trigger_states) ORDER BY id`, alertID, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []remediation
	for rows.Next() {
		var rem remediation
		t := &rem.target
		if err := rows.Scan(&rem.id, &rem.name, &t.Mode, &t.URL, &t.Method, &t.Headers, &t.BodyTemplate, &t.TimeoutMs); err != nil {
			return nil, err
		}
		out = append(out, rem)
	}
	return out, rows.Err()
}

func (r Runner) alert(ctx context.Context, id int64) (alertCtx, error) {
	a := alertCtx{id: id}
	var priority *int16
	err := r.Pool.QueryRow(ctx, `SELECT a.name, p.name, a.priority, a.tags, a.link
		FROM alerts a JOIN applications p ON p.id = a.application_id WHERE a.id = $1`, id).Scan(&a.name, &a.application, &priority, &a.tags, &a.link)
	if priority != nil {
		p := int(*priority)
		a.priority = &p
	}
	return a, err
}

func (a alertCtx) spec(from, to string) outbound.Spec {
	var priority any
	if a.priority != nil {
		priority = *a.priority
	}
	var link any
	if a.link != nil {
		link = *a.link
	}
	tags := a.tags
	if tags == nil {
		tags = []string{}
	}
	return outbound.Spec{
		Vars: map[string]any{
			"alert.id": a.id, "alert.name": a.name, "alert.application": a.application, "alert.state": to,
			"alert.previous_state": from, "alert.priority": priority, "alert.link": link, "alert.tags": strings.Join(tags, ","),
		},
		Payload: map[string]any{
			"source": "global-alerts",
			"alert": map[string]any{
				"id": a.id, "name": a.name, "application": a.application, "state": to, "previous_state": from,
				"priority": priority, "tags": tags, "link": link,
			},
			"firedAt": time.Now().UTC().Format(time.RFC3339Nano),
		},
	}
}

func (r Runner) record(ctx context.Context, rem remediation, alertID, eventID int64, state string, out outbound.Outcome) error {
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var event *int64
	if eventID != 0 {
		event = &eventID
	}
	if _, err := tx.Exec(ctx, `INSERT INTO remediation_runs (remediation_id, alert_id, event_id, trigger_state, status, http_status, duration_ms, error)
		VALUES ($1, $2, $3, $4::alert_state, $5::run_status, $6, $7, $8)`,
		rem.id, alertID, event, state, out.Status, out.HTTPStatus, out.DurationMs, out.Error); err != nil {
		return err
	}
	if err := audit.Insert(ctx, tx, audit.Entry{
		Kind: "remediation_run", Actor: "system:remediation", AlertID: &alertID, EventID: event, ToState: &state,
		Details: map[string]any{"remediationId": rem.id, "name": rem.name, "status": out.Status, "httpStatus": out.HTTPStatus, "durationMs": out.DurationMs, "error": out.Error},
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
