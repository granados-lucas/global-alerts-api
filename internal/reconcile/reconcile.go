// Package reconcile compara o estado real dos monitores na fonte com o que a aplicação sabe e corrige as diferenças
// (webhook perdido, silêncio que terminou). A leitura respeita o limite de uso da fonte e nunca lança: o resultado fica no registro.
package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/apperr"
	"github.com/granados-lucas/global-alerts-api/internal/audit"
	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/ingest"
	"github.com/granados-lucas/global-alerts-api/internal/metrics"
	"github.com/granados-lucas/global-alerts-api/internal/muting"
	"github.com/granados-lucas/global-alerts-api/internal/providers"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxRateLimitRetries = 5
	maxRateLimitWaitS   = 120 // espera máxima por 429, mesmo que o provedor peça mais
	defaultMaxDuration  = 10 * time.Minute
	staleRun            = 30 * time.Minute // execução "running" mais velha que isso é considerada abandonada
	detailLimit         = 100
	actor               = "system:reconciliation"
)

type Options struct {
	Provider string `json:"provider"`
	// DryRun: calcula e relata o que mudaria, sem alterar alertas.
	DryRun bool `json:"dryRun"`
	// CreateMissing cria alertas para monitores que a fonte lista e a aplicação ainda não conhece.
	CreateMissing bool `json:"createMissing"`
	// Remediate executa as remediações e automações dos alertas que a reconciliação levar a um estado que as dispara.
	Remediate bool `json:"remediate"`
	// Tags filtra na fonte (ex.: service:checkout). Com filtro, "ausentes" não é calculado.
	Tags []string `json:"tags"`
	// O limite máximo de page_size do Datadog não está nas páginas lidas: 1000 é só um teto defensivo nosso.
	PageSize int `json:"pageSize"`
	MaxPages int `json:"maxPages"`
}

// ParseRequest lê o corpo (opcional) aplicando padrões e validando. Devolve também o gatilho (manual|schedule).
func ParseRequest(body []byte) (Options, string, error) {
	var in struct {
		Provider      *string   `json:"provider"`
		DryRun        *bool     `json:"dryRun"`
		CreateMissing *bool     `json:"createMissing"`
		Remediate     *bool     `json:"remediate"`
		Tags          *[]string `json:"tags"`
		PageSize      *int      `json:"pageSize"`
		MaxPages      *int      `json:"maxPages"`
		Trigger       *string   `json:"trigger"`
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &in); err != nil {
			return Options{}, "", apperr.Invalid(apperr.Issue{Message: "invalid body"})
		}
	}
	o := Options{Provider: "datadog", CreateMissing: true, Remediate: true, Tags: []string{}, PageSize: 100, MaxPages: 200}
	trigger := "manual"
	var issues []apperr.Issue
	bad := func(path, msg string) { issues = append(issues, apperr.Issue{Path: path, Message: msg}) }
	if in.Provider != nil {
		if *in.Provider != "datadog" {
			bad("provider", "must be datadog")
		}
		o.Provider = *in.Provider
	}
	if in.DryRun != nil {
		o.DryRun = *in.DryRun
	}
	if in.CreateMissing != nil {
		o.CreateMissing = *in.CreateMissing
	}
	if in.Remediate != nil {
		o.Remediate = *in.Remediate
	}
	if in.Tags != nil {
		o.Tags = *in.Tags
		if len(o.Tags) > 10 {
			bad("tags", "at most 10 tags")
		}
		for i, t := range o.Tags {
			o.Tags[i] = strings.TrimSpace(t)
			if n := len(o.Tags[i]); n < 1 || n > 200 {
				bad("tags", "each tag must have 1 to 200 characters")
				break
			}
		}
	}
	if in.PageSize != nil {
		if o.PageSize = *in.PageSize; o.PageSize < 10 || o.PageSize > 1000 {
			bad("pageSize", "must be between 10 and 1000")
		}
	}
	if in.MaxPages != nil {
		if o.MaxPages = *in.MaxPages; o.MaxPages < 1 || o.MaxPages > 500 {
			bad("maxPages", "must be between 1 and 500")
		}
	}
	if in.Trigger != nil {
		if trigger = *in.Trigger; trigger != "manual" && trigger != "schedule" {
			bad("trigger", "must be manual or schedule")
		}
	}
	if len(issues) > 0 {
		return o, trigger, apperr.Invalid(issues...)
	}
	return o, trigger, nil
}

type Detail struct {
	ExternalID string  `json:"externalId"`
	Name       string  `json:"name"`
	Action     string  `json:"action"` // corrected | created | kept | missing | stale
	From       string  `json:"from,omitempty"`
	To         string  `json:"to,omitempty"`
	Raw        *string `json:"raw,omitempty"`
}

type Summary struct {
	Pages       int                   `json:"pages"`
	Requests    int                   `json:"requests"`
	RateLimited int                   `json:"rateLimited"` // respostas 429 absorvidas esperando o reset
	Seen        int                   `json:"seen"`
	InSync      int                   `json:"inSync"`
	Corrected   int                   `json:"corrected"`
	Created     int                   `json:"created"`
	Kept        int                   `json:"kept"`  // estado da fonte sem equivalente (Skipped, Ignored...): mantido
	Stale       int                   `json:"stale"` // um webhook mais novo chegou durante a leitura: o dado lido foi descartado
	Archived    int                   `json:"archived"`
	Skipped     int                   `json:"skipped"` // monitor desconhecido com createMissing desligado
	Missing     int                   `json:"missing"` // alertas ativos que a fonte não listou (só relatados)
	Details     []Detail              `json:"details"`
	Mutes       *muting.RecoverResult `json:"mutes"`
}

type Run struct {
	ID         int64           `json:"id"`
	Provider   string          `json:"provider"`
	Trigger    string          `json:"trigger"`
	Actor      string          `json:"actor"`
	Status     string          `json:"status"`
	DryRun     bool            `json:"dryRun"`
	Options    json.RawMessage `json:"options"`
	Summary    json.RawMessage `json:"summary"`
	RateLimit  json.RawMessage `json:"rateLimit"`
	Error      *string         `json:"error"`
	StartedAt  time.Time       `json:"startedAt"`
	FinishedAt *time.Time      `json:"finishedAt"`
}

const runColumns = `id, provider, trigger, actor, status::text, dry_run, options, summary, rate_limit, error, started_at, finished_at`

func scanRun(row pgx.Row) (Run, error) {
	var r Run
	err := row.Scan(&r.ID, &r.Provider, &r.Trigger, &r.Actor, &r.Status, &r.DryRun, &r.Options, &r.Summary, &r.RateLimit, &r.Error, &r.StartedAt, &r.FinishedAt)
	return r, err
}

type Service struct {
	Pool   *pgxpool.Pool
	Known  func(provider string) bool
	Source func(provider string) providers.MonitorSource
	// OnIngested trata o que depende de uma transição aplicada; execute=false = só reavaliar combinações, sem chamadas de saída.
	OnIngested func(ctx context.Context, res ingest.Result, execute bool)
	// Recover reexecuta silêncios que ficaram pendentes (queda entre o provedor e o banco).
	Recover     func(ctx context.Context) (muting.RecoverResult, error)
	Sleep       func(ctx context.Context, d time.Duration)
	Now         func() time.Time
	MaxDuration time.Duration
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s Service) sleep(ctx context.Context, d time.Duration) {
	if s.Sleep != nil {
		s.Sleep(ctx, d)
		return
	}
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

// Start cria o registro da execução (no máximo uma por fonte) e valida que a fonte sabe listar monitores.
func (s Service) Start(ctx context.Context, o Options, who, trigger string) (Run, error) {
	if !s.Known(o.Provider) {
		return Run{}, apperr.Newf(apperr.Unsupported, "provider %s is not supported", o.Provider)
	}
	if s.Source(o.Provider) == nil {
		return Run{}, apperr.New(apperr.NotConfigured, "the provider API is not configured (DD_API_KEY / DD_APP_KEY)")
	}
	now := s.now()
	opts, _ := json.Marshal(o)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Uma execução que morreu com o processo não pode bloquear as próximas para sempre.
	if _, err := tx.Exec(ctx, `UPDATE reconciliation_runs SET status = 'failed', error = 'abandoned: the process stopped before finishing', finished_at = $3
		WHERE provider = $1 AND status = 'running' AND started_at < $2`, o.Provider, now.Add(-staleRun), now); err != nil {
		return Run{}, err
	}
	run, err := scanRun(tx.QueryRow(ctx, `INSERT INTO reconciliation_runs (provider, trigger, actor, dry_run, options, started_at)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+runColumns, o.Provider, trigger, who, o.DryRun, opts, now))
	if err != nil {
		if isUnique(err) {
			return Run{}, apperr.Conflictf("a reconciliation is already running for this provider")
		}
		return Run{}, err
	}
	return run, tx.Commit(ctx)
}

func isUnique(err error) bool {
	var s interface{ SQLState() string }
	return errors.As(err, &s) && s.SQLState() == "23505"
}

// Execute roda a reconciliação de uma execução já criada. O resultado, mesmo de falha, fica no registro.
func (s Service) Execute(ctx context.Context, runID int64, o Options) Run {
	started := s.now()
	sum := Summary{Details: []Detail{}}
	var rl providers.RateLimitInfo
	status, errMsg := "succeeded", (*string)(nil)
	setErr := func(m string) {
		if len(m) > 300 {
			m = m[:300]
		}
		errMsg = &m
	}
	addDetail := func(d Detail) {
		if len(sum.Details) < detailLimit {
			sum.Details = append(sum.Details, d)
		}
	}

	func() {
		source := s.Source(o.Provider)
		if source == nil {
			status = "failed"
			setErr("the provider API is not configured")
			return
		}
		// Antes de comparar estados, conclui silêncios que ficaram pendentes: eles mudam o que a fonte informa.
		if !o.DryRun && s.Recover != nil {
			if r, err := s.Recover(ctx); err == nil {
				sum.Mutes = &r
			}
		}
		seen := map[string]bool{}
		complete := false
		budget := s.MaxDuration
		if budget == 0 {
			budget = defaultMaxDuration
		}
		for page := 0; page < o.MaxPages; page++ {
			if s.now().Sub(started) > budget {
				status = "partial"
				setErr("time budget exhausted before the last page")
				break
			}
			fetchedAt := s.now() // o estado lido vale a partir daqui; um webhook mais novo vence (stale)
			var monitors []providers.ProviderMonitor
			for attempt := 0; ; attempt++ {
				sum.Requests++
				var err error
				var tags []string
				if len(o.Tags) > 0 {
					tags = o.Tags
				}
				monitors, rl, err = source.ListMonitors(ctx, page, o.PageSize, tags)
				if err == nil {
					metrics.Inc("provider_api_requests_total", metrics.Labels{"provider": o.Provider, "operation": "list_monitors", "outcome": "ok"})
					break
				}
				var limit *providers.RateLimitError
				limited := errors.As(err, &limit)
				outcome := "error"
				if limited {
					outcome = "rate_limited"
				}
				metrics.Inc("provider_api_requests_total", metrics.Labels{"provider": o.Provider, "operation": "list_monitors", "outcome": outcome})
				if !limited || attempt >= maxRateLimitRetries {
					status = "failed"
					setErr(err.Error())
					return
				}
				rl = limit.RateLimit
				sum.RateLimited++
				wait := 10.0
				if rl.ResetSeconds != nil {
					wait = *rl.ResetSeconds
				} else if rl.Period != nil {
					wait = *rl.Period
				}
				s.sleep(ctx, time.Duration((min(max(wait, 1), maxRateLimitWaitS)+1)*float64(time.Second)))
			}
			sum.Pages++
			if err := s.processPage(ctx, runID, o, monitors, seen, fetchedAt, &sum, addDetail); err != nil {
				status = "failed"
				setErr(err.Error())
				return
			}
			if len(monitors) < o.PageSize {
				complete = true
				break
			}
			// Quase sem cota: espera o reset antes da próxima página, em vez de provocar um 429.
			if rl.Remaining != nil && *rl.Remaining <= 1 && rl.ResetSeconds != nil && *rl.ResetSeconds > 0 {
				s.sleep(ctx, time.Duration((min(*rl.ResetSeconds, maxRateLimitWaitS)+1)*float64(time.Second)))
			}
		}
		if !complete && status == "succeeded" {
			status = "partial"
			setErr("page limit reached before the last page")
		}
		// "Ausentes" só faz sentido com a listagem completa e sem filtro.
		if complete && len(o.Tags) == 0 {
			rows, err := s.Pool.Query(ctx, `SELECT external_id, name, state::text FROM alerts WHERE provider = $1 AND archived_at IS NULL ORDER BY id`, o.Provider)
			if err != nil {
				status = "failed"
				setErr(err.Error())
				return
			}
			defer rows.Close()
			for rows.Next() {
				var ext, name, state string
				if err := rows.Scan(&ext, &name, &state); err != nil {
					status = "failed"
					setErr(err.Error())
					return
				}
				if !seen[ext] {
					sum.Missing++
					addDetail(Detail{ExternalID: ext, Name: name, Action: "missing", From: state})
				}
			}
		}
	}()

	finished := s.now()
	metrics.Inc("reconciliation_runs_total", metrics.Labels{"provider": o.Provider, "status": status})
	metrics.Observe("reconciliation_duration_seconds", metrics.Labels{"provider": o.Provider}, max(0, finished.Sub(started).Seconds()))
	summary, _ := json.Marshal(sum)
	limits, _ := json.Marshal(rl)
	// A gravação final não pode depender de um contexto já cancelado (desligamento).
	wctx := context.WithoutCancel(ctx)
	var run Run
	tx, err := s.Pool.Begin(wctx)
	if err == nil {
		defer func() { _ = tx.Rollback(wctx) }()
		if run, err = scanRun(tx.QueryRow(wctx, `UPDATE reconciliation_runs SET status = $2::reconciliation_status, summary = $3, rate_limit = $4, error = $5, finished_at = $6
			WHERE id = $1 RETURNING `+runColumns, runID, status, summary, limits, errMsg, finished)); err == nil {
			counts := map[string]any{"pages": sum.Pages, "requests": sum.Requests, "rateLimited": sum.RateLimited, "seen": sum.Seen, "inSync": sum.InSync, "corrected": sum.Corrected,
				"created": sum.Created, "kept": sum.Kept, "stale": sum.Stale, "archived": sum.Archived, "skipped": sum.Skipped, "missing": sum.Missing, "mutes": sum.Mutes}
			if err = audit.Insert(wctx, tx, audit.Entry{Kind: "reconciliation_run", Actor: run.Actor,
				Details: map[string]any{"runId": runID, "provider": o.Provider, "status": status, "dryRun": o.DryRun, "trigger": run.Trigger, "counts": counts, "error": errMsg}}); err == nil {
				err = tx.Commit(wctx)
			}
		}
	}
	if err != nil {
		msg := "could not record the result: " + err.Error()
		return Run{ID: runID, Provider: o.Provider, Status: "failed", DryRun: o.DryRun, Error: &msg}
	}
	return run
}

type existing struct {
	id            int64
	state         am.State
	archived      bool
	link          *string
	providerState *string
}

func (s Service) processPage(ctx context.Context, runID int64, o Options, monitors []providers.ProviderMonitor, seen map[string]bool, fetchedAt time.Time, sum *Summary, addDetail func(Detail)) error {
	var fresh []providers.ProviderMonitor
	for _, m := range monitors {
		if !seen[m.ExternalID] {
			seen[m.ExternalID] = true
			fresh = append(fresh, m)
		}
	}
	sum.Seen += len(fresh)
	if len(fresh) == 0 {
		return nil
	}
	ids := make([]string, len(fresh))
	for i, m := range fresh {
		ids[i] = m.ExternalID
	}
	rows, err := s.Pool.Query(ctx, `SELECT id, external_id, state::text, archived_at IS NOT NULL, link, provider_state FROM alerts WHERE provider = $1 AND external_id = ANY($2)`, o.Provider, ids)
	if err != nil {
		return err
	}
	byExternal := map[string]existing{}
	for rows.Next() {
		var e existing
		var ext, state string
		if err := rows.Scan(&e.id, &ext, &state, &e.archived, &e.link, &e.providerState); err != nil {
			rows.Close()
			return err
		}
		e.state = am.State(state)
		byExternal[ext] = e
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	type raw struct {
		id  int64
		raw string
	}
	var recordRaw []raw
	for _, m := range fresh {
		row, found := byExternal[m.ExternalID]
		rawState := &m.RawState
		if m.RawState == "" {
			rawState = nil
		}
		switch {
		case found && row.archived:
			sum.Archived++
			continue
		case !found && !o.CreateMissing:
			sum.Skipped++
			continue
		case found && m.Event == "":
			sum.Kept++
			addDetail(Detail{ExternalID: m.ExternalID, Name: m.Name, Action: "kept", From: string(row.state), Raw: rawState})
		case found && am.Transition(row.state, m.Event).Kind != am.Changed:
			sum.InSync++
		case o.DryRun:
			// Prévia: conta o que aconteceria sem tocar nos alertas.
			to := am.StateFor(m.Event)
			if to == "" {
				to = am.NoData
			}
			d := Detail{ExternalID: m.ExternalID, Name: m.Name, Raw: rawState, To: string(to)}
			if found {
				sum.Corrected++
				d.Action, d.From = "corrected", string(row.state)
			} else {
				sum.Created++
				d.Action = "created"
			}
			addDetail(d)
		default:
			link := (*string)(nil)
			if found {
				link = row.link
			}
			res, err := ingest.Ingest(ctx, s.Pool, providers.NormalizedEvent{
				Provider: o.Provider, ExternalEventID: "reconcile:" + itoa(runID) + ":" + m.ExternalID, ExternalAlertID: m.ExternalID, AlertName: m.Name,
				Application: m.Application, Event: m.Event, OccurredAt: fetchedAt, Priority: m.Priority, Tags: m.Tags, Link: link,
				Raw: json.RawMessage(`{"source":"reconciliation","runId":` + itoa(runID) + `,"state":` + quote(m.RawState) + `}`),
			}, actor)
			if err != nil {
				return err
			}
			if res.Status != ingest.Processed {
				continue
			}
			switch {
			case res.Outcome == ingest.Applied || (!found && res.Outcome == ingest.Ignored):
				d := Detail{ExternalID: m.ExternalID, Name: m.Name, To: string(res.To), Raw: rawState}
				if found {
					sum.Corrected++
					d.Action, d.From = "corrected", string(row.state)
				} else {
					sum.Created++
					d.Action = "created"
				}
				addDetail(d)
			case res.Outcome == ingest.Stale:
				sum.Stale++
				addDetail(Detail{ExternalID: m.ExternalID, Name: m.Name, Action: "stale", From: string(row.state), Raw: rawState})
			case !found:
				sum.Created++ // alerta novo que já nasceu no estado equivalente
				addDetail(Detail{ExternalID: m.ExternalID, Name: m.Name, Action: "created", To: string(res.To), Raw: rawState})
			default:
				sum.InSync++
			}
			if s.OnIngested != nil {
				s.OnIngested(ctx, res, o.Remediate)
			}
			if m.RawState != "" {
				recordRaw = append(recordRaw, raw{res.AlertID, m.RawState})
			}
			continue
		}
		if found && m.RawState != "" && (row.providerState == nil || *row.providerState != m.RawState) && !o.DryRun {
			recordRaw = append(recordRaw, raw{row.id, m.RawState})
		}
	}
	// Guarda o estado bruto lido (a tela mostra "estado na fonte") sem tocar em mais nada.
	for _, r := range recordRaw {
		if _, err := s.Pool.Exec(ctx, `UPDATE alerts SET provider_state = $2, provider_state_at = $3 WHERE id = $1`, r.id, r.raw, fetchedAt); err != nil {
			return err
		}
	}
	return nil
}

// Get devolve a execução, ou NotFound.
func (s Service) Get(ctx context.Context, id int64) (Run, error) {
	r, err := scanRun(s.Pool.QueryRow(ctx, `SELECT `+runColumns+` FROM reconciliation_runs WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, apperr.NotFoundf("reconciliation run not found")
	}
	return r, err
}

// List devolve as últimas execuções (1 a 100).
func (s Service) List(ctx context.Context, limit int) ([]Run, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+runColumns+` FROM reconciliation_runs ORDER BY id DESC LIMIT $1`, min(max(limit, 1), 100))
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Run, error) { return scanRun(r) })
	if out == nil {
		out = []Run{}
	}
	return out, err
}
