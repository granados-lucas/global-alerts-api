// Package muting silencia e reativa monitores com consistência entre o provedor e o banco.
// Não existe transação entre os dois sistemas; o que garantimos é que a divergência nunca é silenciosa:
//  1. grava a INTENÇÃO (mute_operations, "pending") numa transação que trava o alerta;
//  2. chama o provedor (idempotente: repetir com os mesmos parâmetros dá o mesmo resultado);
//  3. numa única transação grava o resultado no alerta, fecha a operação e audita.
//
// Se o processo cair entre 2 e 3, a operação continua "pending" e é REEXECUTADA (Recover):
// ao fim, o provedor e o banco concordam ou a operação fica "failed" com o motivo.
package muting

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/apperr"
	"github.com/granados-lucas/global-alerts-api/internal/audit"
	dmute "github.com/granados-lucas/global-alerts-api/internal/domain/mute"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/granados-lucas/global-alerts-api/internal/service"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PendingGrace: uma operação pendente mais nova que isso ainda pode estar em andamento (outra requisição espera: 409).
const PendingGrace = 60 * time.Second

type Service struct {
	Pool *pgxpool.Pool
	// Known diz se a fonte existe; Control devolve as ações de escrita (nil = sem credenciais).
	Known   func(provider string) bool
	Control func(provider string) providers.MonitorControl
	Now     func() time.Time
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

type MuteInput struct {
	Minutes int     `json:"minutes"`
	Reason  string  `json:"reason"`
	Scope   *string `json:"scope"`
}

type UnmuteInput struct {
	Reason    *string `json:"reason"`
	AllScopes bool    `json:"allScopes"`
}

// Synced é o estado que o provedor informou e que foi aplicado ao alerta (nil = nada a sincronizar).
type Synced struct {
	Outcome string `json:"outcome"`
	State   string `json:"state"`
}

type MuteResult struct {
	MutedUntil time.Time `json:"mutedUntil"`
	Scope      *string   `json:"scope"`
	Reason     string    `json:"reason"`
	Synced     *Synced   `json:"synced"`
	// Ingested é o resultado bruto da sincronização, para o chamador disparar remediações e combinações.
	Ingested *ingest.Result `json:"-"`
}

type UnmuteResult struct {
	MutedUntil *time.Time     `json:"mutedUntil"`
	Synced     *Synced        `json:"synced"`
	Ingested   *ingest.Result `json:"-"`
}

type alertInfo struct {
	ID            int64
	Name          string
	Provider      string
	ExternalID    string
	Priority      *int
	Tags          []string
	Link          *string
	ArchivedAt    *time.Time
	MutedScope    *string
	Application   string
	ApplicationID int64
}

func loadAlert(ctx context.Context, pool *pgxpool.Pool, id int64) (alertInfo, error) {
	var a alertInfo
	var priority *int16
	err := pool.QueryRow(ctx, `SELECT a.id, a.name, a.provider, a.external_id, a.priority, a.tags, a.link, a.archived_at, a.muted_scope, ap.name, a.application_id
		FROM alerts a JOIN applications ap ON ap.id = a.application_id WHERE a.id = $1`, id).
		Scan(&a.ID, &a.Name, &a.Provider, &a.ExternalID, &priority, &a.Tags, &a.Link, &a.ArchivedAt, &a.MutedScope, &a.Application, &a.ApplicationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, apperr.NotFoundf("alert not found")
	}
	if priority != nil {
		p := int(*priority)
		a.Priority = &p
	}
	if a.Tags == nil {
		a.Tags = []string{}
	}
	return a, err
}

func (s Service) controlFor(a alertInfo) (providers.MonitorControl, error) {
	if !s.Known(a.Provider) {
		return nil, apperr.Newf(apperr.Unsupported, "provider %s is not supported", a.Provider)
	}
	c := s.Control(a.Provider)
	if c == nil {
		return nil, apperr.New(apperr.NotConfigured, "the provider API is not configured (DD_API_KEY / DD_APP_KEY)")
	}
	return c, nil
}

type request struct {
	Action    string
	Actor     string
	Reason    *string
	Minutes   *int
	Until     *time.Time
	Scope     *string
	AllScopes bool
}

// begin é o passo 1: registra a intenção. Devolve a operação nova, ou a pendente antiga (a recuperar).
func (s Service) begin(ctx context.Context, alertID int64, r request, now time.Time) (op service.MuteOperation, stale *service.MuteOperation, err error) {
	err = withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT id FROM alerts WHERE id = $1 FOR UPDATE`, alertID); err != nil {
			return err
		}
		pending, err := service.ScanMuteOperation(tx.QueryRow(ctx, `SELECT `+service.MuteOperationColumns+` FROM mute_operations WHERE alert_id = $1 AND status = 'pending'`, alertID))
		if err == nil {
			if now.Sub(pending.CreatedAt) < PendingGrace {
				return apperr.Conflictf("another mute operation is in progress for this alert; try again in a minute")
			}
			stale = &pending
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		op, err = service.ScanMuteOperation(tx.QueryRow(ctx, `INSERT INTO mute_operations (alert_id, action, actor, reason, minutes, until, scope, all_scopes, created_at)
			VALUES ($1, $2::mute_action, $3, $4, $5, $6, $7, $8, $9) RETURNING `+service.MuteOperationColumns,
			alertID, r.Action, r.Actor, r.Reason, r.Minutes, r.Until, r.Scope, r.AllScopes, now))
		return err
	})
	if service.IsUniqueViolation(err) {
		err = apperr.Conflictf("another mute operation is in progress for this alert")
	}
	return op, stale, err
}

func isoMillis(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// commit é o passo 3 (sucesso): resultado no alerta + operação fechada + auditoria, tudo na mesma transação.
func commit(ctx context.Context, pool *pgxpool.Pool, op service.MuteOperation, a alertInfo, snap providers.MonitorSnapshot, now time.Time) error {
	closedHere := false
	err := withTx(ctx, pool, func(tx pgx.Tx) error {
		// Só quem fecha a operação grava o resultado: uma recuperação concorrente que chegou depois não duplica nada.
		tag, err := tx.Exec(ctx, `UPDATE mute_operations SET status = 'succeeded', recovered = $2, finished_at = $3 WHERE id = $1 AND status = 'pending'`, op.ID, op.Recovered, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		closedHere = true
		var rawState *string
		if snap.RawState != "" {
			rawState = &snap.RawState
		}
		if op.Action == "mute" {
			_, err = tx.Exec(ctx, `UPDATE alerts SET muted_until = $2, muted_scope = $3, mute_reason = $4, muted_by = $5, muted_at = $6, updated_at = $7,
				provider_state = COALESCE($8, provider_state), provider_state_at = CASE WHEN $8::text IS NULL THEN provider_state_at ELSE $7 END WHERE id = $1`,
				a.ID, op.Until, op.Scope, op.Reason, op.Actor, op.CreatedAt, now, rawState)
		} else {
			_, err = tx.Exec(ctx, `UPDATE alerts SET muted_until = NULL, muted_scope = NULL, mute_reason = NULL, muted_by = NULL, muted_at = NULL, updated_at = $2,
				provider_state = COALESCE($3, provider_state), provider_state_at = CASE WHEN $3::text IS NULL THEN provider_state_at ELSE $2 END WHERE id = $1`,
				a.ID, now, rawState)
		}
		if err != nil {
			return err
		}
		var details map[string]any
		kind := "monitor_unmuted"
		if op.Action == "mute" {
			kind = "monitor_muted"
			var until *string
			if op.Until != nil {
				u := isoMillis(*op.Until)
				until = &u
			}
			details = map[string]any{"reason": op.Reason, "minutes": op.Minutes, "until": until, "scope": op.Scope, "providerState": rawState, "operationId": op.ID, "recovered": op.Recovered}
		} else {
			details = map[string]any{"reason": op.Reason, "scope": op.Scope, "allScopes": op.AllScopes, "providerState": rawState, "operationId": op.ID, "recovered": op.Recovered}
		}
		return audit.Insert(ctx, tx, audit.Entry{Kind: kind, Actor: op.Actor, AlertID: &a.ID, ApplicationID: &a.ApplicationID, Details: details})
	})
	if err == nil && closedHere {
		metrics.Inc("mute_operations_total", metrics.Labels{"action": op.Action, "status": "succeeded"})
	}
	return err
}

// fail é o passo 3 (falha do provedor): fecha a operação como "failed" e audita; o alerta não muda.
func fail(ctx context.Context, pool *pgxpool.Pool, op service.MuteOperation, a alertInfo, cause error, now time.Time) error {
	var status *int
	var pe *providers.APIError
	if errors.As(cause, &pe) && pe.Status != 0 {
		status = &pe.Status
	}
	message := cause.Error()
	short := message
	if len(short) > 300 {
		short = short[:300]
	}
	closedHere := false
	err := withTx(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE mute_operations SET status = 'failed', recovered = $2, error = $3, finished_at = $4 WHERE id = $1 AND status = 'pending'`, op.ID, op.Recovered, short, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		closedHere = true
		var until *string
		if op.Until != nil {
			u := isoMillis(*op.Until)
			until = &u
		}
		return audit.Insert(ctx, tx, audit.Entry{Kind: "monitor_mute_failed", Actor: op.Actor, AlertID: &a.ID, ApplicationID: &a.ApplicationID,
			Details: map[string]any{"action": op.Action, "status": status, "message": message, "reason": op.Reason, "until": until, "scope": op.Scope, "operationId": op.ID, "recovered": op.Recovered}})
	})
	if err == nil && closedHere {
		metrics.Inc("mute_operations_total", metrics.Labels{"action": op.Action, "status": "failed"})
	}
	return err
}

func callProvider(ctx context.Context, c providers.MonitorControl, op service.MuteOperation, a alertInfo) (providers.MonitorSnapshot, error) {
	labels := metrics.Labels{"provider": a.Provider, "operation": op.Action}
	scope := ""
	if op.Scope != nil {
		scope = *op.Scope
	}
	var snap providers.MonitorSnapshot
	var err error
	if op.Action == "mute" {
		snap, err = c.Mute(ctx, a.ExternalID, *op.Until, scope)
	} else {
		snap, err = c.Unmute(ctx, a.ExternalID, scope, op.AllScopes)
	}
	switch {
	case err == nil:
		labels["outcome"] = "ok"
	default:
		var rl *providers.RateLimitError
		labels["outcome"] = "error"
		if errors.As(err, &rl) {
			labels["outcome"] = "rate_limited"
		}
	}
	metrics.Inc("provider_api_requests_total", labels)
	return snap, err
}

// syncState: o provedor informa o estado atual do monitor ao responder. Durante um silêncio ele não envia webhooks,
// então o estado daqui pode estar atrasado: aplicamos o estado informado como um evento.
func syncState(ctx context.Context, pool *pgxpool.Pool, a alertInfo, snap providers.MonitorSnapshot, now time.Time, action string) (*ingest.Result, error) {
	if snap.Event == "" {
		return nil, nil
	}
	raw := `{"source":"sync-after-` + action + `","state":` + quote(snap.RawState) + `}`
	res, err := ingest.Ingest(ctx, pool, providers.NormalizedEvent{
		Provider: a.Provider, ExternalEventID: "sync:" + action + ":" + a.ExternalID + ":" + itoa(now.UnixMilli()), ExternalAlertID: a.ExternalID,
		AlertName: a.Name, Application: a.Application, Event: snap.Event, OccurredAt: now, Priority: a.Priority, Tags: a.Tags, Link: a.Link, Raw: []byte(raw),
	}, "")
	if err != nil || res.Status != ingest.Processed {
		return nil, err
	}
	return &res, nil
}

// settle reexecuta uma operação que ficou pendente (a chamada ao provedor é idempotente). Um silêncio cujo fim
// já passou não é repetido: venceria de qualquer forma, então a operação é encerrada como "failed".
// Devolve erro se a gravação do resultado falhar de novo (a operação continua pendente).
func (s Service) settle(ctx context.Context, stale service.MuteOperation) (succeeded bool, synced *ingest.Result, err error) {
	now := s.now()
	a, err := loadAlert(ctx, s.Pool, stale.AlertID)
	if err != nil {
		return false, nil, err
	}
	op := stale
	op.Recovered = true
	if op.Action == "mute" && op.Until != nil && !op.Until.After(now) {
		return false, nil, fail(ctx, s.Pool, op, a, errors.New("the mute window ended before the operation could be confirmed"), now)
	}
	control, err := s.controlFor(a)
	if err == nil {
		var snap providers.MonitorSnapshot
		if snap, err = callProvider(ctx, control, op, a); err == nil {
			if err := commit(ctx, s.Pool, op, a, snap, now); err != nil {
				return false, nil, err
			}
			synced, err = syncState(ctx, s.Pool, a, snap, now, op.Action)
			return true, synced, err
		}
	}
	return false, nil, fail(ctx, s.Pool, op, a, err, now)
}

// RecoverResult: `Errors` conta as operações que seguiram pendentes (a próxima recuperação tenta de novo).
type RecoverResult struct {
	Found     int `json:"found"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Errors    int `json:"errors"`
}

// Recover reexecuta as operações pendentes há mais de PendingGrace (chamada pela reconciliação e pela API).
func (s Service) Recover(ctx context.Context) (RecoverResult, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+service.MuteOperationColumns+` FROM mute_operations WHERE status = 'pending' AND created_at < $1 ORDER BY id`, s.now().Add(-PendingGrace))
	if err != nil {
		return RecoverResult{}, err
	}
	stale, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (service.MuteOperation, error) { return service.ScanMuteOperation(r) })
	if err != nil {
		return RecoverResult{}, err
	}
	res := RecoverResult{Found: len(stale)}
	for _, op := range stale {
		ok, _, err := s.settle(ctx, op)
		switch {
		case err != nil:
			res.Errors++
		case ok:
			res.Succeeded++
		default:
			res.Failed++
		}
	}
	return res, nil
}

// ListPending: operações de silêncio ainda sem desfecho gravado (a recuperação as conclui).
func (s Service) ListPending(ctx context.Context) ([]service.MuteOperation, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+service.MuteOperationColumns+` FROM mute_operations WHERE status = 'pending' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (service.MuteOperation, error) { return service.ScanMuteOperation(r) })
	if out == nil {
		out = []service.MuteOperation{}
	}
	return out, err
}

func (s Service) execute(ctx context.Context, alertID int64, r request) (providers.MonitorSnapshot, *ingest.Result, alertInfo, error) {
	a, err := loadAlert(ctx, s.Pool, alertID)
	if err != nil {
		return providers.MonitorSnapshot{}, nil, a, err
	}
	if a.ArchivedAt != nil {
		return providers.MonitorSnapshot{}, nil, a, apperr.InvalidRule("archived alerts cannot be muted")
	}
	control, err := s.controlFor(a)
	if err != nil {
		return providers.MonitorSnapshot{}, nil, a, err
	}
	now := s.now()
	op, stale, err := s.begin(ctx, alertID, r, now)
	if err != nil {
		return providers.MonitorSnapshot{}, nil, a, err
	}
	if stale != nil {
		// Uma operação anterior não foi concluída: termina-a antes de aceitar a nova.
		if _, _, err := s.settle(ctx, *stale); err != nil {
			return providers.MonitorSnapshot{}, nil, a, err
		}
		if op, stale, err = s.begin(ctx, alertID, r, s.now()); err != nil {
			return providers.MonitorSnapshot{}, nil, a, err
		}
		if stale != nil {
			return providers.MonitorSnapshot{}, nil, a, apperr.Conflictf("another mute operation is in progress for this alert")
		}
	}
	snap, err := callProvider(ctx, control, op, a)
	if err != nil {
		if ferr := fail(ctx, s.Pool, op, a, err, s.now()); ferr != nil {
			return snap, nil, a, ferr
		}
		return snap, nil, a, err
	}
	// Se esta transação falhar, a operação segue "pending" e será reexecutada; o erro sobe para o chamador.
	if err := commit(ctx, s.Pool, op, a, snap, now); err != nil {
		return snap, nil, a, err
	}
	synced, err := syncState(ctx, s.Pool, a, snap, now, r.Action)
	return snap, synced, a, err
}

func syncedOf(r *ingest.Result) *Synced {
	if r == nil {
		return nil
	}
	return &Synced{Outcome: string(r.Outcome), State: string(r.To)}
}

func (s Service) Mute(ctx context.Context, id int64, in MuteInput, actor string) (MuteResult, error) {
	var issues []apperr.Issue
	if in.Minutes < dmute.MinMinutes || in.Minutes > dmute.MaxMinutes {
		issues = append(issues, apperr.Issue{Path: "minutes", Message: "must be between 1 and 10080"})
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if n := len(in.Reason); n < 3 || n > 300 {
		issues = append(issues, apperr.Issue{Path: "reason", Message: "must have 3 to 300 characters"})
	}
	if in.Scope != nil {
		t := strings.TrimSpace(*in.Scope)
		in.Scope = &t
		if n := len(t); n < 1 || n > 200 {
			issues = append(issues, apperr.Issue{Path: "scope", Message: "must have 1 to 200 characters"})
		}
	}
	if len(issues) > 0 {
		return MuteResult{}, apperr.Invalid(issues...)
	}
	until := dmute.Until(in.Minutes, s.now())
	reason, minutes := in.Reason, in.Minutes
	_, synced, _, err := s.execute(ctx, id, request{Action: "mute", Actor: actor, Reason: &reason, Minutes: &minutes, Until: &until, Scope: in.Scope})
	if err != nil {
		return MuteResult{}, err
	}
	return MuteResult{MutedUntil: until, Scope: in.Scope, Reason: in.Reason, Synced: syncedOf(synced), Ingested: synced}, nil
}

func (s Service) Unmute(ctx context.Context, id int64, in UnmuteInput, actor string) (UnmuteResult, error) {
	if in.Reason != nil {
		t := strings.TrimSpace(*in.Reason)
		in.Reason = &t
		if len(t) > 300 {
			return UnmuteResult{}, apperr.Invalid(apperr.Issue{Path: "reason", Message: "must have at most 300 characters"})
		}
	}
	current, err := loadAlert(ctx, s.Pool, id)
	if err != nil {
		return UnmuteResult{}, err
	}
	var scope *string
	if !in.AllScopes {
		scope = current.MutedScope
	}
	_, synced, _, err := s.execute(ctx, id, request{Action: "unmute", Actor: actor, Reason: in.Reason, Scope: scope, AllScopes: in.AllScopes})
	if err != nil {
		return UnmuteResult{}, err
	}
	return UnmuteResult{Synced: syncedOf(synced), Ingested: synced}, nil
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
