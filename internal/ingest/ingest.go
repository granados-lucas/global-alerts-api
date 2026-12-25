// Package ingest aplica um evento normalizado ao alerta: idempotente por (fonte, id do evento)
// e serializado por alerta (SELECT ... FOR UPDATE), então entregas repetidas ou concorrentes não duplicam transições.
package ingest

import (
	"context"
	"encoding/json"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/audit"
	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Status string

const (
	Duplicate Status = "duplicate"
	Processed Status = "processed"
)

type Outcome string

const (
	Applied   Outcome = "applied"
	Unchanged Outcome = "unchanged"
	Stale     Outcome = "stale"
	Ignored   Outcome = "ignored"
)

type Result struct {
	Status  Status
	Outcome Outcome
	AlertID int64
	From    am.State
	To      am.State
	// EventRowID é o id da linha em webhook_events (usado pelas remediações para ligar a execução ao evento).
	EventRowID int64
}

// Ingest aplica o evento. `actor` vai para a auditoria; vazio vira "system:<fonte>".
func Ingest(ctx context.Context, pool *pgxpool.Pool, ev providers.NormalizedEvent, actor string) (Result, error) {
	if actor == "" {
		actor = "system:" + ev.Provider
	}
	var result Result
	tx, err := pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	result, err = apply(ctx, tx, ev, actor)
	if err != nil {
		return Result{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, err
	}
	return result, nil
}

type alertRow struct {
	id             int64
	applicationID  int64
	state          am.State
	stateChangedAt time.Time
	lastEventAt    *time.Time
	archivedAt     *time.Time
}

func apply(ctx context.Context, tx pgx.Tx, ev providers.NormalizedEvent, actor string) (Result, error) {
	payload := ev.Raw
	if len(payload) == 0 {
		payload = json.RawMessage("{}")
	}
	// 1. Registro do evento: o conflito é a checagem de idempotência.
	var eventRowID int64
	err := tx.QueryRow(ctx, `INSERT INTO webhook_events (provider, external_event_id, outcome, occurred_at, payload)
		VALUES ($1, $2, 'ignored', $3, $4) ON CONFLICT (provider, external_event_id) DO NOTHING RETURNING id`,
		ev.Provider, ev.ExternalEventID, ev.OccurredAt, []byte(payload)).Scan(&eventRowID)
	if err == pgx.ErrNoRows {
		return Result{Status: Duplicate}, nil
	}
	if err != nil {
		return Result{}, err
	}

	// 2. Aplicação e alerta (descoberta automática no primeiro evento).
	var applicationID int64
	if err := tx.QueryRow(ctx, `INSERT INTO applications (name) VALUES ($1)
		ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`, ev.Application).Scan(&applicationID); err != nil {
		return Result{}, err
	}
	tags := ev.Tags
	if tags == nil {
		tags = []string{}
	}
	var createdID int64
	err = tx.QueryRow(ctx, `INSERT INTO alerts (application_id, provider, external_id, name, priority, tags, link)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (provider, external_id) DO NOTHING RETURNING id`,
		applicationID, ev.Provider, ev.ExternalAlertID, ev.AlertName, ev.Priority, tags, ev.Link).Scan(&createdID)
	created := err == nil
	if err != nil && err != pgx.ErrNoRows {
		return Result{}, err
	}

	var a alertRow
	var state string
	if err := tx.QueryRow(ctx, `SELECT id, application_id, state::text, state_changed_at, last_event_at, archived_at
		FROM alerts WHERE provider = $1 AND external_id = $2 FOR UPDATE`, ev.Provider, ev.ExternalAlertID).
		Scan(&a.id, &a.applicationID, &state, &a.stateChangedAt, &a.lastEventAt, &a.archivedAt); err != nil {
		return Result{}, err
	}
	a.state = am.State(state)
	if created {
		if err := audit.Insert(ctx, tx, audit.Entry{
			Kind: "alert_created", Actor: actor, AlertID: &a.id, ApplicationID: &applicationID, EventID: &eventRowID,
			Details: map[string]any{"source": "webhook", "externalId": ev.ExternalAlertID, "name": ev.AlertName},
		}); err != nil {
			return Result{}, err
		}
	}

	// 3. Decisão: evento antigo, sem efeito ou transição real.
	stale := a.lastEventAt != nil && ev.OccurredAt.Before(*a.lastEventAt)
	active := !stale && a.archivedAt == nil
	var res *am.Result
	if ev.Event != "" && active {
		r := am.Transition(a.state, ev.Event)
		res = &r
	}
	outcome := Ignored
	switch {
	case stale:
		outcome = Stale
	case res != nil && res.Kind == am.Changed:
		outcome = Applied
	case res != nil && res.Kind == am.Unchanged:
		outcome = Unchanged
	}
	to := a.state
	if res != nil && res.Kind == am.Changed {
		to = res.To
	}

	if active {
		stateChangedAt := a.stateChangedAt
		if outcome == Applied {
			stateChangedAt = time.Now()
		}
		if _, err := tx.Exec(ctx, `UPDATE alerts SET state = $2::alert_state, state_changed_at = $3, last_event_at = $4, application_id = $5,
			name = $6, priority = $7, tags = $8, link = $9, updated_at = now() WHERE id = $1`,
			a.id, string(to), stateChangedAt, ev.OccurredAt, applicationID, ev.AlertName, ev.Priority, tags, ev.Link); err != nil {
			return Result{}, err
		}
		if a.applicationID != applicationID {
			if err := audit.Insert(ctx, tx, audit.Entry{
				Kind: "alert_updated", Actor: actor, AlertID: &a.id, ApplicationID: &applicationID, EventID: &eventRowID,
				Details: map[string]any{"changes": map[string]any{"applicationId": map[string]any{"from": a.applicationID, "to": applicationID}}},
			}); err != nil {
				return Result{}, err
			}
		}
	}
	if outcome == Applied {
		from, toS := string(a.state), string(to)
		if err := audit.Insert(ctx, tx, audit.Entry{
			Kind: "state_changed", Actor: actor, AlertID: &a.id, ApplicationID: &applicationID, FromState: &from, ToState: &toS, EventID: &eventRowID,
			Details: map[string]any{"event": string(res.Event), "occurredAt": ev.OccurredAt.UTC().Format(time.RFC3339Nano)},
		}); err != nil {
			return Result{}, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE webhook_events SET outcome = $2::event_outcome, alert_id = $3 WHERE id = $1`, eventRowID, string(outcome), a.id); err != nil {
		return Result{}, err
	}
	return Result{Status: Processed, Outcome: outcome, AlertID: a.id, From: a.state, To: to, EventRowID: eventRowID}, nil
}
