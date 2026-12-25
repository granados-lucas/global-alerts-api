package combination

import (
	"context"
	"errors"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/audit"
	dom "github.com/granados-lucas/global-alerts-api/internal/domain/combination"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Result: `Failed` conta as combinações cuja avaliação falhou (foi desfeita e será tentada no próximo ciclo).
type Result struct {
	Evaluated, Changed, Failed int
	Pending                    []Pending
}

type Options struct {
	AlertID        *int64
	CombinationIDs []int64
	Now            time.Time
}

// Evaluate reavalia combinações não arquivadas (todas, as que contêm AlertID ou as de CombinationIDs) contra o estado
// atual dos alertas. Cada uma roda numa transação própria que trava a linha. Devolve as automações a executar depois do commit.
func Evaluate(ctx context.Context, pool *pgxpool.Pool, opt Options) (Result, error) {
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	query := `SELECT id FROM combinations c WHERE archived_at IS NULL`
	var args []any
	if opt.CombinationIDs != nil {
		args = append(args, opt.CombinationIDs)
		query += ` AND id = ANY($1)`
	}
	if opt.AlertID != nil {
		args = append(args, *opt.AlertID)
		query += ` AND EXISTS (SELECT 1 FROM combination_alerts ca WHERE ca.combination_id = c.id AND ca.alert_id = $` + string(rune('0'+len(args))) + `)`
	}
	rows, err := pool.Query(ctx, query+` ORDER BY id`, args...)
	if err != nil {
		return Result{}, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return Result{}, err
	}

	var res Result
	for _, id := range ids {
		// Uma combinação que falha não pode descartar as automações das que já commitaram (não seriam reavaliadas).
		var out *outcome
		tx, err := pool.Begin(ctx)
		if err == nil {
			out, err = evaluateOne(ctx, tx, id, opt.Now)
			if err == nil {
				err = tx.Commit(ctx)
			} else {
				_ = tx.Rollback(ctx)
			}
		}
		if err != nil {
			res.Failed++
			metrics.Inc("combination_evaluation_errors_total", nil)
			continue
		}
		if out == nil {
			continue
		}
		res.Evaluated++
		if out.to != "" {
			res.Changed++
			metrics.Inc("combination_transitions_total", metrics.Labels{"to": out.to})
		}
		res.Pending = append(res.Pending, out.pending...)
	}
	return res, nil
}

type outcome struct {
	to      string
	pending []Pending
}

func evaluateOne(ctx context.Context, tx pgx.Tx, id int64, now time.Time) (*outcome, error) {
	c, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM combinations WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if c.ArchivedAt != nil {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT a.id, a.state::text, a.archived_at IS NOT NULL, a.muted_until
		FROM combination_alerts ca JOIN alerts a ON a.id = ca.alert_id WHERE ca.combination_id = $1 ORDER BY a.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	total, alerting := 0, []int64{}
	for rows.Next() {
		var aid int64
		var state string
		var archived bool
		var mutedUntil *time.Time
		if err := rows.Scan(&aid, &state, &archived, &mutedUntil); err != nil {
			return nil, err
		}
		total++
		// Só "alert" conta; silenciado e arquivado não (o silêncio vence sozinho, por isso o avaliador periódico).
		if state == "alert" && !archived && !(mutedUntil != nil && mutedUntil.After(now)) {
			alerting = append(alerting, aid)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	met, err := dom.RuleMet(dom.RuleConfig{Rule: dom.Rule(c.Rule), MinCount: c.MinCount}, len(alerting), total)
	if err != nil {
		return nil, err
	}
	step := dom.Next(dom.Input{State: dom.State(c.State), SatisfiedSince: c.SatisfiedSince, Met: met, DurationSeconds: c.DurationSeconds, Now: now})

	sinceChanged := !sameTime(step.SatisfiedSince, c.SatisfiedSince)
	if !step.Changed && !sinceChanged {
		return &outcome{}, nil
	}
	changedAt := c.StateChangedAt
	if step.Changed {
		changedAt = now
	}
	if _, err := tx.Exec(ctx, `UPDATE combinations SET state = $2::combination_state, satisfied_since = $3, state_changed_at = $4, updated_at = $5 WHERE id = $1`,
		id, string(step.State), step.SatisfiedSince, changedAt, now); err != nil {
		return nil, err
	}
	if !step.Changed {
		return &outcome{}, nil
	}
	if err := audit.Insert(ctx, tx, audit.Entry{
		Kind: "combination_state_changed", Actor: "system:combination", CombinationID: &id,
		Details: map[string]any{"from": c.State, "to": string(step.State), "alerting": alerting, "rule": c.Rule, "minCount": c.MinCount, "durationSeconds": c.DurationSeconds},
	}); err != nil {
		return nil, err
	}

	// pending nunca dispara; voltar de pending para ok também não (nunca houve alerta).
	trigger := ""
	if step.State == dom.Alert {
		trigger = "alert"
	} else if c.State == "alert" && step.State == dom.OK {
		trigger = "ok"
	}
	out := &outcome{to: string(step.State)}
	if trigger != "" {
		autos, err := triggered(ctx, tx, id, trigger)
		if err != nil {
			return nil, err
		}
		for _, a := range autos {
			out.pending = append(out.pending, Pending{Automation: a, CombinationID: id, State: trigger, Previous: c.State})
		}
	}
	return out, nil
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// RecordRun marca que o avaliador periódico terminou um ciclo (linha única; vale entre instâncias e reinícios).
func RecordRun(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	_, err := pool.Exec(ctx, `INSERT INTO combination_evaluator_heartbeat (id, last_run_at) VALUES (1, $1)
		ON CONFLICT (id) DO UPDATE SET last_run_at = EXCLUDED.last_run_at`, now)
	return err
}
