package combination

import (
	"context"
	"errors"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/service"
	"github.com/jackc/pgx/v5"
)

const listLimit = 500

func (s Service) withComponents(ctx context.Context, rows []Combination, now time.Time) ([]View, error) {
	views := make([]View, len(rows))
	if len(rows) == 0 {
		return views, nil
	}
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	cr, err := s.Pool.Query(ctx, `SELECT ca.combination_id, a.id, a.name, ap.name, a.state::text, a.priority, a.state_changed_at, a.muted_until, a.archived_at
		FROM combination_alerts ca JOIN alerts a ON a.id = ca.alert_id JOIN applications ap ON ap.id = a.application_id
		WHERE ca.combination_id = ANY($1) ORDER BY a.id`, ids)
	if err != nil {
		return nil, err
	}
	defer cr.Close()
	by := map[int64][]Component{}
	for cr.Next() {
		var cid int64
		var c Component
		var priority *int16
		var mutedUntil, archivedAt *time.Time
		if err := cr.Scan(&cid, &c.ID, &c.Name, &c.Application, &c.State, &priority, &c.StateChangedAt, &mutedUntil, &archivedAt); err != nil {
			return nil, err
		}
		if priority != nil {
			p := int(*priority)
			c.Priority = &p
		}
		c.Muted = mutedUntil != nil && mutedUntil.After(now)
		c.Archived = archivedAt != nil
		c.Alerting = c.State == "alert" && !c.Muted && !c.Archived
		by[cid] = append(by[cid], c)
	}
	if err := cr.Err(); err != nil {
		return nil, err
	}
	for i, r := range rows {
		list := by[r.ID]
		if list == nil {
			list = []Component{}
		}
		v := View{Combination: r, Components: list}
		for _, c := range list {
			if c.Alerting {
				v.AlertingCount++
			}
			if c.Archived {
				v.HasArchivedComponent = true
			}
		}
		views[i] = v
	}
	return views, nil
}

// List: alert primeiro, depois pending, depois ok; mais recentes antes dentro de cada estado.
func (s Service) List(ctx context.Context, includeArchived bool) ([]View, error) {
	q := `SELECT ` + columns + ` FROM combinations`
	if !includeArchived {
		q += ` WHERE archived_at IS NULL`
	}
	q += ` ORDER BY CASE state WHEN 'alert' THEN 0 WHEN 'pending' THEN 1 ELSE 2 END, state_changed_at DESC, id LIMIT 500`
	rows, err := s.Pool.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Combination, error) { return scan(r) })
	if err != nil {
		return nil, err
	}
	return s.withComponents(ctx, list, time.Now())
}

// Get devolve nil se a combinação não existe.
func (s Service) Get(ctx context.Context, id int64) (*Detail, error) {
	c, err := scan(s.Pool.QueryRow(ctx, `SELECT `+columns+` FROM combinations WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	views, err := s.withComponents(ctx, []Combination{c}, time.Now())
	if err != nil {
		return nil, err
	}
	d := &Detail{View: views[0], Automations: []Automation{}, Runs: []AutomationRun{}, Audit: []service.AuditEntry{}}

	ar, err := s.Pool.Query(ctx, `SELECT `+automationColumns+` FROM combination_automations WHERE combination_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	if d.Automations, err = pgx.CollectRows(ar, func(r pgx.CollectableRow) (Automation, error) { return scanAutomation(r) }); err != nil {
		return nil, err
	}
	rr, err := s.Pool.Query(ctx, `SELECT id, automation_id, combination_id, trigger_state::text, status::text, http_status, duration_ms, error, at
		FROM combination_automation_runs WHERE combination_id = $1 ORDER BY id DESC LIMIT 20`, id)
	if err != nil {
		return nil, err
	}
	if d.Runs, err = pgx.CollectRows(rr, func(r pgx.CollectableRow) (AutomationRun, error) {
		var x AutomationRun
		var hs *int16
		err := r.Scan(&x.ID, &x.AutomationID, &x.CombinationID, &x.TriggerState, &x.Status, &hs, &x.DurationMs, &x.Error, &x.At)
		if hs != nil {
			v := int(*hs)
			x.HTTPStatus = &v
		}
		return x, err
	}); err != nil {
		return nil, err
	}
	au, err := s.Pool.Query(ctx, `SELECT `+service.AuditColumns+` FROM audit_log WHERE combination_id = $1 ORDER BY id DESC LIMIT 50`, id)
	if err != nil {
		return nil, err
	}
	defer au.Close()
	for au.Next() {
		e, err := service.ScanAudit(au)
		if err != nil {
			return nil, err
		}
		d.Audit = append(d.Audit, e)
	}
	return d, au.Err()
}
