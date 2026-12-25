package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/granados-lucas/global-alerts-api/internal/apperr"
	"github.com/granados-lucas/global-alerts-api/internal/audit"
	"github.com/granados-lucas/global-alerts-api/internal/outbound"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var alertStates = []string{"ok", "warn", "alert", "no_data"}

type Alerts struct{ Pool *pgxpool.Pool }

type CreateAlertInput struct {
	Provider     *string          `json:"provider"`
	ExternalID   string           `json:"externalId"`
	Name         string           `json:"name"`
	Application  string           `json:"application"`
	Priority     *int             `json:"priority"` // opcional: ausente ou null
	Tags         []string         `json:"tags"`
	Link         *string          `json:"link"`
	Remediations []outbound.Input `json:"remediations"`
}

func httpURL(v string) bool {
	u, err := url.Parse(v)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func checkPriority(p *int, issues *[]apperr.Issue) {
	if p != nil && (*p < 1 || *p > 5) {
		*issues = append(*issues, apperr.Issue{Path: "priority", Message: "must be between 1 and 5"})
	}
}

func checkTags(tags []string, issues *[]apperr.Issue) {
	if len(tags) > 50 {
		*issues = append(*issues, apperr.Issue{Path: "tags", Message: "at most 50 tags"})
	}
	for _, t := range tags {
		if len(t) > 200 {
			*issues = append(*issues, apperr.Issue{Path: "tags", Message: "each tag has at most 200 characters"})
			break
		}
	}
}

func between(path, v string, min, max int, issues *[]apperr.Issue) {
	if len(v) < min || len(v) > max {
		*issues = append(*issues, apperr.Issue{Path: path, Message: "must have between 1 and " + itoa(max) + " characters"})
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// Create registra um alerta (com remediações opcionais). Um monitor já descoberto por webhook gera 409.
func (s Alerts) Create(ctx context.Context, in CreateAlertInput, actor string) (AlertRow, error) {
	var issues []apperr.Issue
	provider := "datadog"
	if in.Provider != nil {
		provider = *in.Provider
	}
	if !providers.Known(provider) {
		issues = append(issues, apperr.Issue{Path: "provider", Message: "unknown provider"})
	}
	in.ExternalID, in.Name, in.Application = strings.TrimSpace(in.ExternalID), strings.TrimSpace(in.Name), strings.TrimSpace(in.Application)
	between("externalId", in.ExternalID, 1, 200, &issues)
	between("name", in.Name, 1, 200, &issues)
	between("application", in.Application, 1, 100, &issues)
	checkPriority(in.Priority, &issues)
	checkTags(in.Tags, &issues)
	if in.Tags == nil {
		in.Tags = []string{}
	}
	if in.Link != nil && !httpURL(*in.Link) {
		issues = append(issues, apperr.Issue{Path: "link", Message: "must be an http or https URL"})
	}
	if len(in.Remediations) > 10 {
		issues = append(issues, apperr.Issue{Path: "remediations", Message: "at most 10 remediations"})
	}
	calls := make([]outbound.Call, 0, len(in.Remediations))
	for i, r := range in.Remediations {
		c, is := outbound.Normalize(r, alertStates, "remediations."+itoa(i)+".")
		issues = append(issues, is...)
		calls = append(calls, c)
	}
	if len(issues) > 0 {
		return AlertRow{}, apperr.Invalid(issues...)
	}

	var out AlertRow
	err := withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var appID int64
		if err := tx.QueryRow(ctx, `INSERT INTO applications (name) VALUES ($1) ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`, in.Application).Scan(&appID); err != nil {
			return err
		}
		var id int64
		err := tx.QueryRow(ctx, `INSERT INTO alerts (application_id, provider, external_id, name, priority, tags, link)
			VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (provider, external_id) DO NOTHING RETURNING id`,
			appID, provider, in.ExternalID, in.Name, in.Priority, in.Tags, in.Link).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.Conflictf("alert already exists for this provider and externalId")
		}
		if err != nil {
			return err
		}
		if err := audit.Insert(ctx, tx, audit.Entry{Kind: "alert_created", Actor: actor, AlertID: &id, ApplicationID: &appID,
			Details: map[string]any{"source": "api", "externalId": in.ExternalID, "name": in.Name, "remediations": len(calls)}}); err != nil {
			return err
		}
		for _, c := range calls {
			if _, err := insertRemediation(ctx, tx, id, c, actor); err != nil {
				return err
			}
		}
		out, err = scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+alertFrom+` WHERE a.id = $1`, id))
		return err
	})
	return out, err
}

func insertRemediation(ctx context.Context, tx pgx.Tx, alertID int64, c outbound.Call, actor string) (Remediation, error) {
	row := tx.QueryRow(ctx, `INSERT INTO remediations (alert_id, name, mode, url, method, headers, body_template, trigger_states, timeout_ms, enabled)
		VALUES ($1, $2, $3::remediation_mode, $4, $5, $6, $7, $8::alert_state[], $9, $10) RETURNING `+remediationColumns,
		alertID, c.Name, c.Mode, c.URL, c.Method, c.Headers, c.BodyTemplate, c.TriggerStates, c.TimeoutMs, c.Enabled)
	r, err := scanRemediation(row)
	if err != nil {
		return r, err
	}
	return r, audit.Insert(ctx, tx, audit.Entry{Kind: "remediation_created", Actor: actor, AlertID: &alertID,
		Details: map[string]any{"remediationId": r.ID, "name": c.Name, "mode": c.Mode, "url": c.URL, "triggerStates": c.TriggerStates}})
}

// AddRemediation cria uma remediação para um alerta existente.
func (s Alerts) AddRemediation(ctx context.Context, alertID int64, in outbound.Input, actor string) (Remediation, error) {
	c, issues := outbound.Normalize(in, alertStates, "")
	if len(issues) > 0 {
		return Remediation{}, apperr.Invalid(issues...)
	}
	var out Remediation
	err := withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM alerts WHERE id = $1`, alertID).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFoundf("alert not found")
		} else if err != nil {
			return err
		}
		var err error
		out, err = insertRemediation(ctx, tx, alertID, c, actor)
		return err
	})
	return out, err
}

type change struct {
	From any `json:"from"`
	To   any `json:"to"`
}

// jsonEqual compara pelo JSON, como o original (JSON.stringify), para que nil e vazio de tipos diferentes não gerem falsas mudanças.
func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// Update altera campos do alerta registrando antes e depois na auditoria. `patch` traz só as chaves enviadas:
// ausente é diferente de null (priority e link aceitam null para limpar).
func (s Alerts) Update(ctx context.Context, id int64, patch map[string]json.RawMessage, actor string) (AlertRow, error) {
	var issues []apperr.Issue
	var (
		name     *string
		priority *int
		tags     []string
		link     *string
		archived *bool
	)
	var hasName, hasPriority, hasTags, hasLink, hasArchived bool
	decode := func(key string, dest any) bool {
		raw, ok := patch[key]
		if !ok {
			return false
		}
		if err := json.Unmarshal(raw, dest); err != nil {
			issues = append(issues, apperr.Issue{Path: key, Message: "invalid value"})
			return false
		}
		return true
	}
	if hasName = decode("name", &name); hasName {
		if name == nil {
			issues = append(issues, apperr.Issue{Path: "name", Message: "must not be null"})
		} else {
			t := strings.TrimSpace(*name)
			name = &t
			between("name", t, 1, 200, &issues)
		}
	}
	if hasPriority = decode("priority", &priority); hasPriority {
		checkPriority(priority, &issues)
	}
	if hasTags = decode("tags", &tags); hasTags {
		if tags == nil {
			issues = append(issues, apperr.Issue{Path: "tags", Message: "must not be null"})
		}
		checkTags(tags, &issues)
	}
	if hasLink = decode("link", &link); hasLink && link != nil && !httpURL(*link) {
		issues = append(issues, apperr.Issue{Path: "link", Message: "must be an http or https URL"})
	}
	if hasArchived = decode("archived", &archived); hasArchived && archived == nil {
		issues = append(issues, apperr.Issue{Path: "archived", Message: "must not be null"})
	}
	if len(issues) == 0 && !hasName && !hasPriority && !hasTags && !hasLink && !hasArchived {
		issues = append(issues, apperr.Issue{Path: "", Message: "empty update"})
	}
	if len(issues) > 0 {
		return AlertRow{}, apperr.Invalid(issues...)
	}

	var out AlertRow
	err := withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+alertFrom+` WHERE a.id = $1 FOR UPDATE OF a`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFoundf("alert not found")
		}
		if err != nil {
			return err
		}
		changes := map[string]change{}
		if hasName && !jsonEqual(cur.Name, *name) {
			changes["name"] = change{cur.Name, *name}
		}
		if hasPriority && !jsonEqual(cur.Priority, priority) {
			changes["priority"] = change{cur.Priority, priority}
		}
		if hasTags && !jsonEqual(cur.Tags, tags) {
			changes["tags"] = change{cur.Tags, tags}
		}
		if hasLink && !jsonEqual(cur.Link, link) {
			changes["link"] = change{cur.Link, link}
		}
		archiveChanged := hasArchived && *archived != (cur.ArchivedAt != nil)
		if len(changes) == 0 && !archiveChanged {
			out = cur
			return nil
		}
		set := []string{"updated_at = now()"}
		args := []any{id}
		add := func(col string, v any) {
			args = append(args, v)
			set = append(set, col+" = $"+itoa(len(args)))
		}
		if _, ok := changes["name"]; ok {
			add("name", *name)
		}
		if _, ok := changes["priority"]; ok {
			add("priority", priority)
		}
		if _, ok := changes["tags"]; ok {
			add("tags", tags)
		}
		if _, ok := changes["link"]; ok {
			add("link", link)
		}
		if archiveChanged {
			if *archived {
				set = append(set, "archived_at = now()")
			} else {
				set = append(set, "archived_at = NULL")
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE alerts SET `+strings.Join(set, ", ")+` WHERE id = $1`, args...); err != nil {
			return err
		}
		if len(changes) > 0 {
			if err := audit.Insert(ctx, tx, audit.Entry{Kind: "alert_updated", Actor: actor, AlertID: &id, ApplicationID: &cur.ApplicationID, Details: map[string]any{"changes": changes}}); err != nil {
				return err
			}
		}
		if archiveChanged {
			if err := audit.Insert(ctx, tx, audit.Entry{Kind: "alert_archived", Actor: actor, AlertID: &id, ApplicationID: &cur.ApplicationID, Details: map[string]any{"archived": *archived}}); err != nil {
				return err
			}
		}
		out, err = scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+alertFrom+` WHERE a.id = $1`, id))
		return err
	})
	return out, err
}

// Archive arquiva o alerta (não apaga).
func (s Alerts) Archive(ctx context.Context, id int64, actor string) (AlertRow, error) {
	return s.Update(ctx, id, map[string]json.RawMessage{"archived": json.RawMessage("true")}, actor)
}

// UpdateRemediation altera enabled, triggerStates ou timeoutMs (pelo menos um).
func (s Alerts) UpdateRemediation(ctx context.Context, alertID, remediationID int64, patch map[string]json.RawMessage, actor string) (Remediation, error) {
	var issues []apperr.Issue
	var (
		enabled   *bool
		triggers  []string
		timeoutMs *int
	)
	var hasEnabled, hasTriggers, hasTimeout bool
	get := func(key string, dest any) bool {
		raw, ok := patch[key]
		if !ok {
			return false
		}
		if err := json.Unmarshal(raw, dest); err != nil {
			issues = append(issues, apperr.Issue{Path: key, Message: "invalid value"})
			return false
		}
		return true
	}
	hasEnabled = get("enabled", &enabled) && enabled != nil
	if hasTriggers = get("triggerStates", &triggers); hasTriggers {
		if len(triggers) == 0 {
			issues = append(issues, apperr.Issue{Path: "triggerStates", Message: "must have at least one state"})
		}
		for _, t := range triggers {
			if !slices.Contains(alertStates, t) {
				issues = append(issues, apperr.Issue{Path: "triggerStates", Message: "invalid state " + t})
			}
		}
	}
	if hasTimeout = get("timeoutMs", &timeoutMs) && timeoutMs != nil; hasTimeout && (*timeoutMs < 100 || *timeoutMs > 15000) {
		issues = append(issues, apperr.Issue{Path: "timeoutMs", Message: "must be between 100 and 15000"})
	}
	if len(issues) == 0 && !hasEnabled && !hasTriggers && !hasTimeout {
		issues = append(issues, apperr.Issue{Path: "", Message: "empty update"})
	}
	if len(issues) > 0 {
		return Remediation{}, apperr.Invalid(issues...)
	}
	var out Remediation
	err := withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := scanRemediation(tx.QueryRow(ctx, `SELECT `+remediationColumns+` FROM remediations WHERE id = $1 AND alert_id = $2 FOR UPDATE`, remediationID, alertID))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFoundf("remediation not found")
		}
		if err != nil {
			return err
		}
		changes := map[string]change{}
		if hasEnabled && cur.Enabled != *enabled {
			changes["enabled"] = change{cur.Enabled, *enabled}
		}
		if hasTriggers && !jsonEqual(cur.TriggerStates, triggers) {
			changes["triggerStates"] = change{cur.TriggerStates, triggers}
		}
		if hasTimeout && cur.TimeoutMs != *timeoutMs {
			changes["timeoutMs"] = change{cur.TimeoutMs, *timeoutMs}
		}
		if len(changes) == 0 {
			out = cur
			return nil
		}
		enabledV, timeoutV, triggersV := cur.Enabled, cur.TimeoutMs, cur.TriggerStates
		if hasEnabled {
			enabledV = *enabled
		}
		if hasTimeout {
			timeoutV = *timeoutMs
		}
		if hasTriggers {
			triggersV = triggers
		}
		out, err = scanRemediation(tx.QueryRow(ctx, `UPDATE remediations SET enabled = $3, trigger_states = $4::alert_state[], timeout_ms = $5, updated_at = now()
			WHERE id = $1 AND alert_id = $2 RETURNING `+remediationColumns, remediationID, alertID, enabledV, triggersV, timeoutV))
		if err != nil {
			return err
		}
		return audit.Insert(ctx, tx, audit.Entry{Kind: "remediation_updated", Actor: actor, AlertID: &alertID, Details: map[string]any{"remediationId": remediationID, "changes": changes}})
	})
	return out, err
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
