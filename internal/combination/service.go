package combination

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/granados-lucas/global-alerts-api/internal/apperr"
	"github.com/granados-lucas/global-alerts-api/internal/audit"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Service struct{ Pool *pgxpool.Pool }

type CreateInput struct {
	Name            string           `json:"name"`
	Description     *string          `json:"description"`
	Rule            string           `json:"rule"`
	MinCount        *int             `json:"minCount"`
	DurationSeconds *int             `json:"durationSeconds"`
	AlertIDs        []int64          `json:"alertIds"`
	Automations     []outbound.Input `json:"automations"`
}

var rules = []string{"and", "or", "at_least"}

// ruleProblem: coerência entre regra, N e a lista de alertas; "" = válido.
func ruleProblem(rule string, minCount *int, alertIDs []int64) string {
	seen := map[int64]bool{}
	for _, id := range alertIDs {
		if seen[id] {
			return "alertIds must not repeat"
		}
		seen[id] = true
	}
	if rule == "at_least" {
		if minCount == nil {
			return "minCount is required for the at_least rule"
		}
		if *minCount > len(alertIDs) {
			return "minCount cannot exceed the number of alerts"
		}
	} else if minCount != nil {
		return "minCount is only for the at_least rule"
	}
	return ""
}

func checkFields(name *string, description **string, rule *string, minCount **int, duration *int, alertIDs []int64, hasIDs bool, issues *[]apperr.Issue) {
	bad := func(path, msg string) { *issues = append(*issues, apperr.Issue{Path: path, Message: msg}) }
	if name != nil {
		*name = strings.TrimSpace(*name)
		if n := len(*name); n < 1 || n > 100 {
			bad("name", "must have 1 to 100 characters")
		}
	}
	if description != nil && *description != nil {
		t := strings.TrimSpace(**description)
		*description = &t
		if len(t) > 500 {
			bad("description", "must have at most 500 characters")
		}
	}
	if rule != nil && !slices.Contains(rules, *rule) {
		bad("rule", "must be and, or or at_least")
	}
	if minCount != nil && *minCount != nil && (**minCount < 1 || **minCount > 20) {
		bad("minCount", "must be between 1 and 20")
	}
	if duration != nil && (*duration < 0 || *duration > 86400) {
		bad("durationSeconds", "must be between 0 and 86400")
	}
	if hasIDs {
		if len(alertIDs) < 1 || len(alertIDs) > 20 {
			bad("alertIds", "must have 1 to 20 alerts")
		}
		for _, id := range alertIDs {
			if id < 1 {
				bad("alertIds", "must be positive integers")
				break
			}
		}
	}
}

func sorted(ids []int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

func assertAlertsUsable(ctx context.Context, tx pgx.Tx, ids []int64) error {
	rows, err := tx.Query(ctx, `SELECT id FROM alerts WHERE id = ANY($1) AND archived_at IS NULL`, ids)
	if err != nil {
		return err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	var missing []string
	for _, id := range ids {
		if !slices.Contains(found, id) {
			missing = append(missing, fmt.Sprint(id))
		}
	}
	if len(missing) > 0 {
		return apperr.InvalidRule("alerts not found or archived: " + strings.Join(missing, ", "))
	}
	return nil
}

func linkedIDs(ctx context.Context, tx pgx.Tx, id int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `SELECT alert_id FROM combination_alerts WHERE combination_id = $1 ORDER BY alert_id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func insertLinks(ctx context.Context, tx pgx.Tx, id int64, alertIDs []int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO combination_alerts (combination_id, alert_id) SELECT $1, unnest($2::bigint[])`, id, alertIDs)
	return err
}

// settle avalia na hora (a regra pode já valer) e devolve a combinação atual com as automações a executar.
func (s Service) settle(ctx context.Context, id int64) (Combination, []Pending, error) {
	res, err := Evaluate(ctx, s.Pool, Options{CombinationIDs: []int64{id}})
	if err != nil {
		return Combination{}, nil, err
	}
	c, err := scan(s.Pool.QueryRow(ctx, `SELECT `+columns+` FROM combinations WHERE id = $1`, id))
	return c, res.Pending, err
}

func (s Service) Create(ctx context.Context, in CreateInput, actor string) (Combination, []Pending, error) {
	var issues []apperr.Issue
	checkFields(&in.Name, &in.Description, &in.Rule, &in.MinCount, in.DurationSeconds, in.AlertIDs, true, &issues)
	if in.DurationSeconds == nil {
		zero := 0
		in.DurationSeconds = &zero
	}
	if len(in.Automations) > 10 {
		issues = append(issues, apperr.Issue{Path: "automations", Message: "at most 10 automations"})
	}
	calls := make([]outbound.Call, 0, len(in.Automations))
	for i, a := range in.Automations {
		call, is := outbound.Normalize(a, triggerStates, fmt.Sprintf("automations[%d].", i))
		issues = append(issues, is...)
		calls = append(calls, call)
	}
	if len(issues) == 0 {
		if p := ruleProblem(in.Rule, in.MinCount, in.AlertIDs); p != "" {
			issues = append(issues, apperr.Issue{Message: p})
		}
	}
	if len(issues) > 0 {
		return Combination{}, nil, apperr.Invalid(issues...)
	}
	ids := sorted(in.AlertIDs)
	var id int64
	err := withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := assertAlertsUsable(ctx, tx, ids); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `INSERT INTO combinations (name, description, rule, min_count, duration_seconds)
			VALUES ($1, $2, $3::combination_rule, $4, $5) ON CONFLICT DO NOTHING RETURNING id`,
			in.Name, in.Description, in.Rule, in.MinCount, *in.DurationSeconds).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.Conflictf("a combination with this name already exists")
		}
		if err != nil {
			return err
		}
		if err := insertLinks(ctx, tx, id, ids); err != nil {
			return err
		}
		if err := audit.Insert(ctx, tx, audit.Entry{Kind: "combination_created", Actor: actor, CombinationID: &id, Details: map[string]any{
			"name": in.Name, "rule": in.Rule, "minCount": in.MinCount, "durationSeconds": *in.DurationSeconds, "alertIds": ids, "automations": len(calls),
		}}); err != nil {
			return err
		}
		for _, c := range calls {
			if _, err := insertAutomation(ctx, tx, id, c, actor); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Combination{}, nil, err
	}
	return s.settle(ctx, id)
}

type change struct {
	From any `json:"from"`
	To   any `json:"to"`
}

// Update altera campos, lista de alertas ou arquivamento; a auditoria guarda antes e depois e a regra é revalidada por inteiro.
func (s Service) Update(ctx context.Context, id int64, patch map[string]json.RawMessage, actor string) (Combination, []Pending, error) {
	var issues []apperr.Issue
	var (
		name        string
		description *string
		rule        string
		minCount    *int
		duration    int
		alertIDs    []int64
		archived    *bool
	)
	has := map[string]bool{}
	decode := func(key string, dest any) {
		raw, ok := patch[key]
		if !ok {
			return
		}
		has[key] = true
		if err := json.Unmarshal(raw, dest); err != nil {
			issues = append(issues, apperr.Issue{Path: key, Message: "invalid value"})
			has[key] = false
		}
	}
	decode("name", &name)
	decode("description", &description)
	decode("rule", &rule)
	decode("minCount", &minCount)
	decode("durationSeconds", &duration)
	decode("alertIds", &alertIDs)
	decode("archived", &archived)
	for _, k := range []string{"name", "rule", "durationSeconds", "alertIds", "archived"} {
		if string(patch[k]) == "null" {
			issues = append(issues, apperr.Issue{Path: k, Message: "must not be null"})
		}
	}
	var np *string
	var rp *string
	var dp *int
	if has["name"] {
		np = &name
	}
	if has["rule"] {
		rp = &rule
	}
	if has["durationSeconds"] {
		dp = &duration
	}
	var dpp **string
	if has["description"] {
		dpp = &description
	}
	var mpp **int
	if has["minCount"] {
		mpp = &minCount
	}
	checkFields(np, dpp, rp, mpp, dp, alertIDs, has["alertIds"], &issues)
	if len(issues) == 0 && len(has) == 0 {
		issues = append(issues, apperr.Issue{Message: "empty update"})
	}
	if len(issues) > 0 {
		return Combination{}, nil, apperr.Invalid(issues...)
	}

	touched := false
	err := withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM combinations WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFoundf("combination not found")
		}
		if err != nil {
			return err
		}
		currentIDs, err := linkedIDs(ctx, tx, id)
		if err != nil {
			return err
		}
		nextRule, nextMin, nextIDs := cur.Rule, cur.MinCount, currentIDs
		if has["rule"] {
			nextRule = rule
		}
		if has["minCount"] {
			nextMin = minCount
		}
		if has["alertIds"] {
			nextIDs = alertIDs
		}
		if p := ruleProblem(nextRule, nextMin, nextIDs); p != "" {
			return apperr.InvalidRule(p)
		}
		// Só os alertas novos precisam estar ativos: uma combinação com componente arquivado continua editável.
		if has["alertIds"] {
			var added []int64
			for _, a := range alertIDs {
				if !slices.Contains(currentIDs, a) {
					added = append(added, a)
				}
			}
			if len(added) > 0 {
				if err := assertAlertsUsable(ctx, tx, added); err != nil {
					return err
				}
			}
		}
		if has["name"] && name != cur.Name {
			var other int64
			if err := tx.QueryRow(ctx, `SELECT id FROM combinations WHERE name = $1 AND id <> $2`, name, id).Scan(&other); err == nil {
				return apperr.Conflictf("a combination with this name already exists")
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}

		set := []string{"updated_at = now()"}
		args := []any{id}
		add := func(col string, v any) {
			args = append(args, v)
			set = append(set, fmt.Sprintf("%s = $%d", col, len(args)))
		}
		changes := map[string]change{}
		if has["name"] && name != cur.Name {
			add("name", name)
			changes["name"] = change{cur.Name, name}
		}
		if has["description"] && !jsonSame(cur.Description, description) {
			add("description", description)
			changes["description"] = change{cur.Description, description}
		}
		if has["rule"] && rule != cur.Rule {
			args = append(args, rule)
			set = append(set, fmt.Sprintf("rule = $%d::combination_rule", len(args)))
			changes["rule"] = change{cur.Rule, rule}
		}
		if has["minCount"] && !jsonSame(cur.MinCount, minCount) {
			add("min_count", minCount)
			changes["minCount"] = change{cur.MinCount, minCount}
		}
		if has["durationSeconds"] && duration != cur.DurationSeconds {
			add("duration_seconds", duration)
			changes["durationSeconds"] = change{cur.DurationSeconds, duration}
		}
		sortedNext := sorted(nextIDs)
		idsChanged := has["alertIds"] && !slices.Equal(sortedNext, currentIDs)
		if idsChanged {
			changes["alertIds"] = change{currentIDs, sortedNext}
		}
		archiveChanged := archived != nil && *archived != (cur.ArchivedAt != nil)
		resetFrom := ""
		if archiveChanged {
			if *archived {
				set = append(set, "archived_at = now()")
				// Arquivar encerra o ciclo: sem isso, restaurar depois reavaliaria um incidente antigo e dispararia a automação "ok" à toa.
				if cur.State != "ok" {
					resetFrom = cur.State
					set = append(set, "state = 'ok'", "satisfied_since = NULL", "state_changed_at = now()")
				}
			} else {
				set = append(set, "archived_at = NULL")
			}
		}
		if len(set) == 1 && !idsChanged {
			return nil
		}
		touched = true
		if _, err := tx.Exec(ctx, `UPDATE combinations SET `+strings.Join(set, ", ")+` WHERE id = $1`, args...); err != nil {
			return err
		}
		if idsChanged {
			if _, err := tx.Exec(ctx, `DELETE FROM combination_alerts WHERE combination_id = $1`, id); err != nil {
				return err
			}
			if err := insertLinks(ctx, tx, id, sortedNext); err != nil {
				return err
			}
		}
		if len(changes) > 0 {
			if err := audit.Insert(ctx, tx, audit.Entry{Kind: "combination_updated", Actor: actor, CombinationID: &id, Details: map[string]any{"changes": changes}}); err != nil {
				return err
			}
		}
		if archiveChanged {
			d := map[string]any{"archived": *archived}
			if resetFrom != "" {
				d["resetFrom"] = resetFrom
			}
			return audit.Insert(ctx, tx, audit.Entry{Kind: "combination_archived", Actor: actor, CombinationID: &id, Details: d})
		}
		return nil
	})
	if err != nil {
		return Combination{}, nil, err
	}
	if touched {
		return s.settle(ctx, id)
	}
	c, err := scan(s.Pool.QueryRow(ctx, `SELECT `+columns+` FROM combinations WHERE id = $1`, id))
	return c, nil, err
}
