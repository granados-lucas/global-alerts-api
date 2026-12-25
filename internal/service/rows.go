// Package service reúne os casos de uso. Cada função recebe o pool por parâmetro; mutações gravam auditoria com o ator na mesma transação.
package service

import (
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

type ListItem struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	State          string     `json:"state"`
	Priority       *int       `json:"priority"`
	Application    string     `json:"application"`
	Provider       string     `json:"provider"`
	ExternalID     string     `json:"externalId"`
	StateChangedAt time.Time  `json:"stateChangedAt"`
	ArchivedAt     *time.Time `json:"archivedAt"`
	MutedUntil     *time.Time `json:"mutedUntil"`
}

// AlertRow é o alerta completo (detalhe, criação e atualização).
type AlertRow struct {
	ListItem
	ApplicationID   int64      `json:"applicationId"`
	ProviderState   *string    `json:"providerState"`
	ProviderStateAt *time.Time `json:"providerStateAt"`
	MutedScope      *string    `json:"mutedScope"`
	MuteReason      *string    `json:"muteReason"`
	MutedBy         *string    `json:"mutedBy"`
	MutedAt         *time.Time `json:"mutedAt"`
	Tags            []string   `json:"tags"`
	Link            *string    `json:"link"`
	LastEventAt     *time.Time `json:"lastEventAt"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

const alertColumns = `a.id, a.name, a.state::text, a.priority, ap.name, a.provider, a.external_id, a.state_changed_at, a.archived_at, a.muted_until,
	a.application_id, a.provider_state, a.provider_state_at, a.muted_scope, a.mute_reason, a.muted_by, a.muted_at, a.tags, a.link, a.last_event_at, a.created_at, a.updated_at`

const alertFrom = ` FROM alerts a JOIN applications ap ON ap.id = a.application_id`

func scanAlert(row pgx.Row) (AlertRow, error) {
	var r AlertRow
	err := row.Scan(&r.ID, &r.Name, &r.State, &r.Priority, &r.Application, &r.Provider, &r.ExternalID, &r.StateChangedAt, &r.ArchivedAt, &r.MutedUntil,
		&r.ApplicationID, &r.ProviderState, &r.ProviderStateAt, &r.MutedScope, &r.MuteReason, &r.MutedBy, &r.MutedAt, &r.Tags, &r.Link, &r.LastEventAt, &r.CreatedAt, &r.UpdatedAt)
	if r.Tags == nil {
		r.Tags = []string{}
	}
	return r, err
}

type Remediation struct {
	ID            int64             `json:"id"`
	AlertID       int64             `json:"alertId"`
	Name          string            `json:"name"`
	Mode          string            `json:"mode"`
	URL           string            `json:"url"`
	Method        string            `json:"method"`
	Headers       map[string]string `json:"headers"`
	BodyTemplate  *string           `json:"bodyTemplate"`
	TriggerStates []string          `json:"triggerStates"`
	TimeoutMs     int               `json:"timeoutMs"`
	Enabled       bool              `json:"enabled"`
	CreatedAt     time.Time         `json:"createdAt"`
	UpdatedAt     time.Time         `json:"updatedAt"`
}

const remediationColumns = `id, alert_id, name, mode::text, url, method, headers, body_template, trigger_states::text[], timeout_ms, enabled, created_at, updated_at`

func scanRemediation(row pgx.Row) (Remediation, error) {
	var r Remediation
	err := row.Scan(&r.ID, &r.AlertID, &r.Name, &r.Mode, &r.URL, &r.Method, &r.Headers, &r.BodyTemplate, &r.TriggerStates, &r.TimeoutMs, &r.Enabled, &r.CreatedAt, &r.UpdatedAt)
	if r.Headers == nil {
		r.Headers = map[string]string{}
	}
	return r, err
}

type AuditEntry struct {
	ID            int64           `json:"id"`
	At            time.Time       `json:"at"`
	Kind          string          `json:"kind"`
	Actor         string          `json:"actor"`
	AlertID       *int64          `json:"alertId"`
	ApplicationID *int64          `json:"applicationId"`
	CombinationID *int64          `json:"combinationId"`
	FromState     *string         `json:"fromState"`
	ToState       *string         `json:"toState"`
	EventID       *int64          `json:"eventId"`
	Details       json.RawMessage `json:"details"`
}

const AuditColumns = `id, at, kind::text, actor, alert_id, application_id, combination_id, from_state::text, to_state::text, event_id, details`

func ScanAudit(rows pgx.Rows) (AuditEntry, error) {
	var e AuditEntry
	err := rows.Scan(&e.ID, &e.At, &e.Kind, &e.Actor, &e.AlertID, &e.ApplicationID, &e.CombinationID, &e.FromState, &e.ToState, &e.EventID, &e.Details)
	return e, err
}

type RemediationRun struct {
	ID            int64     `json:"id"`
	RemediationID int64     `json:"remediationId"`
	AlertID       int64     `json:"alertId"`
	EventID       *int64    `json:"eventId"`
	TriggerState  string    `json:"triggerState"`
	Status        string    `json:"status"`
	HTTPStatus    *int      `json:"httpStatus"`
	DurationMs    *int      `json:"durationMs"`
	Error         *string   `json:"error"`
	At            time.Time `json:"at"`
}

type MuteOperation struct {
	ID         int64      `json:"id"`
	AlertID    int64      `json:"alertId"`
	Action     string     `json:"action"`
	Status     string     `json:"status"`
	Actor      string     `json:"actor"`
	Reason     *string    `json:"reason"`
	Minutes    *int       `json:"minutes"`
	Until      *time.Time `json:"until"`
	Scope      *string    `json:"scope"`
	AllScopes  bool       `json:"allScopes"`
	Recovered  bool       `json:"recovered"`
	Error      *string    `json:"error"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt"`
}

const MuteOperationColumns = `id, alert_id, action::text, status::text, actor, reason, minutes, until, scope, all_scopes, recovered, error, created_at, finished_at`

func ScanMuteOperation(row pgx.Row) (MuteOperation, error) {
	var m MuteOperation
	err := row.Scan(&m.ID, &m.AlertID, &m.Action, &m.Status, &m.Actor, &m.Reason, &m.Minutes, &m.Until, &m.Scope, &m.AllScopes, &m.Recovered, &m.Error, &m.CreatedAt, &m.FinishedAt)
	return m, err
}
