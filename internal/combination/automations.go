package combination

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/apperr"
	"github.com/granados-lucas/global-alerts-api/internal/audit"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var triggerStates = []string{"alert", "ok"}

func insertAutomation(ctx context.Context, tx pgx.Tx, combinationID int64, c outbound.Call, actor string) (Automation, error) {
	a, err := scanAutomation(tx.QueryRow(ctx, `INSERT INTO combination_automations (combination_id, name, mode, url, method, headers, body_template, trigger_states, timeout_ms, enabled)
		VALUES ($1, $2, $3::remediation_mode, $4, $5, $6, $7, $8::combination_state[], $9, $10) RETURNING `+automationColumns,
		combinationID, c.Name, c.Mode, c.URL, c.Method, c.Headers, c.BodyTemplate, c.TriggerStates, c.TimeoutMs, c.Enabled))
	if err != nil {
		return a, err
	}
	err = audit.Insert(ctx, tx, audit.Entry{Kind: "combination_automation_created", Actor: actor, CombinationID: &combinationID,
		Details: map[string]any{"automationId": a.ID, "name": c.Name, "mode": c.Mode, "url": c.URL, "triggerStates": c.TriggerStates}})
	return a, err
}

// AddAutomation cria uma automação para uma combinação existente.
func AddAutomation(ctx context.Context, pool *pgxpool.Pool, combinationID int64, in outbound.Input, actor string) (Automation, error) {
	call, issues := outbound.Normalize(in, triggerStates, "")
	if len(issues) > 0 {
		return Automation{}, apperr.Invalid(issues...)
	}
	var out Automation
	err := withTx(ctx, pool, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM combinations WHERE id = $1`, combinationID).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFoundf("combination not found")
		} else if err != nil {
			return err
		}
		var err error
		out, err = insertAutomation(ctx, tx, combinationID, call, actor)
		return err
	})
	return out, err
}

var patchKeys = []string{"name", "mode", "url", "method", "headers", "bodyTemplate", "timeoutMs", "enabled", "triggerStates"}

// UpdateAutomation altera campos; o resultado é revalidado por inteiro e a auditoria guarda antes e depois.
func UpdateAutomation(ctx context.Context, pool *pgxpool.Pool, combinationID, automationID int64, patch map[string]json.RawMessage, actor string) (Automation, error) {
	present := []string{}
	for _, k := range patchKeys {
		if _, ok := patch[k]; ok {
			present = append(present, k)
		}
	}
	if len(present) == 0 {
		return Automation{}, apperr.Invalid(apperr.Issue{Message: "empty update"})
	}
	var out Automation
	err := withTx(ctx, pool, func(tx pgx.Tx) error {
		cur, err := scanAutomation(tx.QueryRow(ctx, `SELECT `+automationColumns+` FROM combination_automations WHERE id = $1 AND combination_id = $2 FOR UPDATE`, automationID, combinationID))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFoundf("automation not found")
		}
		if err != nil {
			return err
		}
		// Parte do valor atual e sobrescreve só as chaves enviadas.
		in := outbound.Input{Name: cur.Name, Mode: cur.Mode, URL: cur.URL, Method: &cur.Method, Headers: cur.Headers, BodyTemplate: cur.BodyTemplate, TimeoutMs: &cur.TimeoutMs, Enabled: &cur.Enabled, TriggerStates: cur.TriggerStates}
		var issues []apperr.Issue
		for _, k := range present {
			raw := patch[k]
			if string(raw) == "null" && k != "bodyTemplate" {
				issues = append(issues, apperr.Issue{Path: k, Message: "must not be null"})
				continue
			}
			var err error
			switch k {
			case "name":
				err = json.Unmarshal(raw, &in.Name)
			case "mode":
				err = json.Unmarshal(raw, &in.Mode)
			case "url":
				err = json.Unmarshal(raw, &in.URL)
			case "method":
				m := ""
				err = json.Unmarshal(raw, &m)
				in.Method = &m
			case "headers":
				in.Headers = map[string]string{}
				err = json.Unmarshal(raw, &in.Headers)
			case "bodyTemplate":
				in.BodyTemplate = nil
				err = json.Unmarshal(raw, &in.BodyTemplate)
			case "timeoutMs":
				t := 0
				err = json.Unmarshal(raw, &t)
				in.TimeoutMs = &t
			case "enabled":
				e := false
				err = json.Unmarshal(raw, &e)
				in.Enabled = &e
			case "triggerStates":
				in.TriggerStates = nil
				err = json.Unmarshal(raw, &in.TriggerStates)
			}
			if err != nil {
				issues = append(issues, apperr.Issue{Path: k, Message: "invalid value"})
			}
		}
		if len(issues) > 0 {
			return apperr.Invalid(issues...)
		}
		merged, issues := outbound.Normalize(in, triggerStates, "")
		if len(issues) > 0 {
			return apperr.Invalid(issues...)
		}

		after := map[string]any{"name": merged.Name, "mode": merged.Mode, "url": merged.URL, "method": merged.Method, "headers": merged.Headers,
			"bodyTemplate": merged.BodyTemplate, "timeoutMs": merged.TimeoutMs, "enabled": merged.Enabled, "triggerStates": merged.TriggerStates}
		before := map[string]any{"name": cur.Name, "mode": cur.Mode, "url": cur.URL, "method": cur.Method, "headers": cur.Headers,
			"bodyTemplate": cur.BodyTemplate, "timeoutMs": cur.TimeoutMs, "enabled": cur.Enabled, "triggerStates": cur.TriggerStates}
		changes := map[string]map[string]any{}
		for _, k := range present {
			if jsonSame(before[k], after[k]) {
				continue
			}
			from, to := before[k], after[k]
			if k == "headers" { // só os nomes: o valor é uma referência env:NOME ou texto livre que não precisa ir à auditoria
				from, to = headerNames(cur.Headers), headerNames(merged.Headers)
			}
			changes[k] = map[string]any{"from": from, "to": to}
		}
		if len(changes) == 0 {
			out = cur
			return nil
		}
		out, err = scanAutomation(tx.QueryRow(ctx, `UPDATE combination_automations SET name=$3, mode=$4::remediation_mode, url=$5, method=$6, headers=$7, body_template=$8,
			trigger_states=$9::combination_state[], timeout_ms=$10, enabled=$11, updated_at=now() WHERE id=$1 AND combination_id=$2 RETURNING `+automationColumns,
			automationID, combinationID, merged.Name, merged.Mode, merged.URL, merged.Method, merged.Headers, merged.BodyTemplate, merged.TriggerStates, merged.TimeoutMs, merged.Enabled))
		if err != nil {
			return err
		}
		return audit.Insert(ctx, tx, audit.Entry{Kind: "combination_automation_updated", Actor: actor, CombinationID: &combinationID,
			Details: map[string]any{"automationId": automationID, "changes": changes}})
	})
	return out, err
}

func jsonSame(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func headerNames(h map[string]string) []string {
	names := make([]string, 0, len(h))
	for k := range h {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// triggered devolve as automações ativas da combinação que reagem ao estado.
func triggered(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, combinationID int64, state string) ([]Automation, error) {
	rows, err := q.Query(ctx, `SELECT `+automationColumns+` FROM combination_automations
		WHERE combination_id = $1 AND enabled AND $2::combination_state = ANY(trigger_states) ORDER BY id`, combinationID, state)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Automation, error) { return scanAutomation(r) })
}

// Runner executa as automações depois do commit; cada execução vai para a tabela de execuções e para a auditoria.
type Runner struct {
	Pool *pgxpool.Pool
	Exec *outbound.Executor
	Log  *slog.Logger
}

func (r Runner) Run(ctx context.Context, pending []Pending) {
	var wg sync.WaitGroup
	for _, p := range pending {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.runOne(ctx, p); err != nil {
				r.Log.Error("Automation run failed", "automationId", p.Automation.ID, "err", err.Error())
			}
		}()
	}
	wg.Wait()
}

func (r Runner) runOne(ctx context.Context, p Pending) error {
	spec, err := r.spec(ctx, p)
	if err != nil || spec == nil {
		return err
	}
	a := p.Automation
	out := r.Exec.Run(ctx, outbound.Target{Mode: a.Mode, URL: a.URL, Method: a.Method, Headers: a.Headers, BodyTemplate: a.BodyTemplate, TimeoutMs: a.TimeoutMs}, *spec)
	metrics.Inc("combination_automation_runs_total", metrics.Labels{"status": out.Status})
	return withTx(ctx, r.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO combination_automation_runs (automation_id, combination_id, trigger_state, status, http_status, duration_ms, error)
			VALUES ($1, $2, $3::combination_state, $4::run_status, $5, $6, $7)`, a.ID, p.CombinationID, p.State, out.Status, out.HTTPStatus, out.DurationMs, out.Error); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, audit.Entry{Kind: "combination_automation_run", Actor: "system:combination", CombinationID: &p.CombinationID,
			Details: map[string]any{"automationId": a.ID, "name": a.Name, "state": p.State, "status": out.Status, "httpStatus": out.HTTPStatus, "durationMs": out.DurationMs, "error": out.Error}})
	})
}

func (r Runner) spec(ctx context.Context, p Pending) (*outbound.Spec, error) {
	c, err := scan(r.Pool.QueryRow(ctx, `SELECT `+columns+` FROM combinations WHERE id = $1`, p.CombinationID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := r.Pool.Query(ctx, `SELECT a.id, a.name, ap.name, a.state::text, a.state_changed_at, a.priority
		FROM combination_alerts ca JOIN alerts a ON a.id = ca.alert_id JOIN applications ap ON ap.id = a.application_id
		WHERE ca.combination_id = $1 ORDER BY a.id`, p.CombinationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	components, names := []map[string]any{}, []string{}
	for rows.Next() {
		var id int64
		var name, app, state string
		var since time.Time
		var priority *int16
		if err := rows.Scan(&id, &name, &app, &state, &since, &priority); err != nil {
			return nil, err
		}
		var pr any
		if priority != nil {
			pr = int(*priority)
		}
		components = append(components, map[string]any{"id": id, "name": name, "application": app, "state": state, "since": since.UTC().Format(time.RFC3339Nano), "priority": pr})
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	since := c.StateChangedAt
	if c.SatisfiedSince != nil {
		since = *c.SatisfiedSince
	}
	return &outbound.Spec{
		Vars: map[string]any{
			"combination.id": c.ID, "combination.name": c.Name, "combination.state": p.State, "combination.previous_state": p.Previous,
			"combination.rule": c.Rule, "combination.components": strings.Join(names, ","),
		},
		Payload: map[string]any{
			"source": "global-alerts",
			"combination": map[string]any{
				"id": c.ID, "name": c.Name, "state": p.State, "previous_state": p.Previous, "rule": c.Rule, "min_count": c.MinCount,
				"duration_seconds": c.DurationSeconds, "since": since.UTC().Format(time.RFC3339Nano), "components": components,
			},
			"firedAt": time.Now().UTC().Format(time.RFC3339Nano),
		},
	}, nil
}

func withTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
