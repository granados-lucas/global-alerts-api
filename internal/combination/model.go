// Package combination guarda, avalia e executa automações das combinações de alertas.
// A avaliação lê o estado atual dos alertas no banco e trava a linha da combinação (FOR UPDATE):
// avaliações concorrentes geram uma só transição. Nunca guarde contadores de eventos.
package combination

import (
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/service"
	"github.com/jackc/pgx/v5"
)

type Combination struct {
	ID              int64      `json:"id"`
	Name            string     `json:"name"`
	Description     *string    `json:"description"`
	Rule            string     `json:"rule"`
	MinCount        *int       `json:"minCount"`
	DurationSeconds int        `json:"durationSeconds"`
	State           string     `json:"state"`
	StateChangedAt  time.Time  `json:"stateChangedAt"`
	SatisfiedSince  *time.Time `json:"satisfiedSince"`
	ArchivedAt      *time.Time `json:"archivedAt"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

const columns = `id, name, description, rule::text, min_count, duration_seconds, state::text, state_changed_at, satisfied_since, archived_at, created_at, updated_at`

func scan(row pgx.Row) (Combination, error) {
	var c Combination
	var min *int16
	err := row.Scan(&c.ID, &c.Name, &c.Description, &c.Rule, &min, &c.DurationSeconds, &c.State, &c.StateChangedAt, &c.SatisfiedSince, &c.ArchivedAt, &c.CreatedAt, &c.UpdatedAt)
	if min != nil {
		v := int(*min)
		c.MinCount = &v
	}
	return c, err
}

type Component struct {
	ID             int64     `json:"id"`
	Name           string    `json:"name"`
	Application    string    `json:"application"`
	State          string    `json:"state"`
	Priority       *int      `json:"priority"`
	StateChangedAt time.Time `json:"stateChangedAt"`
	Muted          bool      `json:"muted"`
	Archived       bool      `json:"archived"`
	// Alerting conta para a regra: em alert, não silenciado e não arquivado.
	Alerting bool `json:"alerting"`
}

type View struct {
	Combination
	Components           []Component `json:"components"`
	AlertingCount        int         `json:"alertingCount"`
	HasArchivedComponent bool        `json:"hasArchivedComponent"`
}

type Automation struct {
	ID            int64             `json:"id"`
	CombinationID int64             `json:"combinationId"`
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

const automationColumns = `id, combination_id, name, mode::text, url, method, headers, body_template, trigger_states::text[], timeout_ms, enabled, created_at, updated_at`

func scanAutomation(row pgx.Row) (Automation, error) {
	var a Automation
	err := row.Scan(&a.ID, &a.CombinationID, &a.Name, &a.Mode, &a.URL, &a.Method, &a.Headers, &a.BodyTemplate, &a.TriggerStates, &a.TimeoutMs, &a.Enabled, &a.CreatedAt, &a.UpdatedAt)
	return a, err
}

type AutomationRun struct {
	ID            int64     `json:"id"`
	AutomationID  int64     `json:"automationId"`
	CombinationID int64     `json:"combinationId"`
	TriggerState  string    `json:"triggerState"`
	Status        string    `json:"status"`
	HTTPStatus    *int      `json:"httpStatus"`
	DurationMs    *int      `json:"durationMs"`
	Error         *string   `json:"error"`
	At            time.Time `json:"at"`
}

type Detail struct {
	View
	Automations []Automation         `json:"automations"`
	Runs        []AutomationRun      `json:"runs"`
	Audit       []service.AuditEntry `json:"audit"`
}

// Pending é uma automação a executar DEPOIS do commit da transição que a disparou.
type Pending struct {
	Automation    Automation
	CombinationID int64
	State         string // alert | ok
	Previous      string
}
