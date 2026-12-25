// Package audit grava a trilha de auditoria. A tabela é só de inserção (trigger no banco).
package audit

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
)

type Entry struct {
	Kind          string
	Actor         string
	AlertID       *int64
	ApplicationID *int64
	CombinationID *int64
	FromState     *string
	ToState       *string
	EventID       *int64
	Details       map[string]any
}

// Insert grava dentro da transação da mudança que descreve: sem a mudança, não há registro.
func Insert(ctx context.Context, tx pgx.Tx, e Entry) error {
	details := e.Details
	if details == nil {
		details = map[string]any{}
	}
	body, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (kind, actor, alert_id, application_id, combination_id, from_state, to_state, event_id, details)
		VALUES ($1::audit_kind, $2, $3, $4, $5, $6::alert_state, $7::alert_state, $8, $9)`,
		e.Kind, e.Actor, e.AlertID, e.ApplicationID, e.CombinationID, e.FromState, e.ToState, e.EventID, body)
	return err
}
