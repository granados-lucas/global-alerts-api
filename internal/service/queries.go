package service

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	am "github.com/granados-lucas/global-alerts-api/internal/domain/alertmachine"
	"github.com/granados-lucas/global-alerts-api/internal/domain/health"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Queries struct{ Pool *pgxpool.Pool }

// BucketJSON é o grupo (estado, prioridade) do mapa; a prioridade é opcional.
type BucketJSON struct {
	State    am.State `json:"state"`
	Priority *int     `json:"priority"`
	N        int      `json:"n"`
}

// MapApplication traz a cor (pior estado com rebaixamento por prioridade) e o índice ponderado; os grupos permitem somar aplicações em jornadas.
type MapApplication struct {
	Name       string        `json:"name"`
	Counts     health.Counts `json:"counts"`
	Total      int           `json:"total"`
	Status     *am.State     `json:"status"`
	Health     *int          `json:"health"`
	Downgraded int           `json:"downgraded"`
	Buckets    []BucketJSON  `json:"buckets"`
	buckets    []health.Bucket
}

type MapJourney struct {
	ID           int64            `json:"id"`
	Name         string           `json:"name"`
	Description  *string          `json:"description"`
	Applications []MapApplication `json:"applications"`
	Counts       health.Counts    `json:"counts"`
	Total        int              `json:"total"`
	Status       *am.State        `json:"status"`
	Health       *int             `json:"health"`
	Downgraded   int              `json:"downgraded"`
}

type healthKey interface {
	key() (*am.State, *int, string)
}

func (a MapApplication) key() (*am.State, *int, string) { return a.Status, a.Health, a.Name }
func (j MapJourney) key() (*am.State, *int, string)     { return j.Status, j.Health, j.Name }

// worstFirst ordena pior estado, depois pior índice, depois nome.
func worstFirst[T healthKey](list []T) {
	rank := func(s *am.State) int {
		if s == nil {
			return -1
		}
		return map[am.State]int{am.OK: 0, am.NoData: 1, am.Warn: 2, am.Alert: 3}[*s]
	}
	sort.SliceStable(list, func(i, j int) bool {
		si, hi, ni := list[i].key()
		sj, hj, nj := list[j].key()
		if rank(si) != rank(sj) {
			return rank(si) > rank(sj)
		}
		h := func(v *int) int {
			if v == nil {
				return 101
			}
			return *v
		}
		if h(hi) != h(hj) {
			return h(hi) < h(hj)
		}
		return strings.ToLower(ni) < strings.ToLower(nj)
	})
}

// ApplicationMap: aplicações com contagens por estado, cor e índice de saúde, pior primeiro.
func (q Queries) ApplicationMap(ctx context.Context) ([]MapApplication, error) {
	rows, err := q.Pool.Query(ctx, `SELECT a.name, al.state::text, al.priority, count(al.id)
		FROM applications a LEFT JOIN alerts al ON al.application_id = a.id AND al.archived_at IS NULL
		GROUP BY a.name, al.state, al.priority`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byName := map[string][]health.Bucket{}
	var order []string
	for rows.Next() {
		var name string
		var state *string
		var priority *int
		var n int
		if err := rows.Scan(&name, &state, &priority, &n); err != nil {
			return nil, err
		}
		if _, seen := byName[name]; !seen {
			byName[name] = []health.Bucket{}
			order = append(order, name)
		}
		if state != nil {
			byName[name] = append(byName[name], health.Bucket{State: am.State(*state), Priority: priority, N: n})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	list := make([]MapApplication, 0, len(order))
	for _, name := range order {
		list = append(list, newMapApplication(name, byName[name]))
	}
	worstFirst(list)
	return list, nil
}

func newMapApplication(name string, buckets []health.Bucket) MapApplication {
	s := health.Summarize(buckets)
	out := MapApplication{Name: name, Counts: s.Counts, Total: s.Total, Status: s.Status, Health: s.Health, Downgraded: s.Downgraded, buckets: buckets, Buckets: []BucketJSON{}}
	for _, b := range buckets {
		out.Buckets = append(out.Buckets, BucketJSON{State: b.State, Priority: b.Priority, N: b.N})
	}
	return out
}

type JourneyMapResult struct {
	Journeys          []MapJourney     `json:"journeys"`
	Unassigned        []MapApplication `json:"unassigned"`
	TotalApplications int              `json:"totalApplications"`
}

// JourneyMap: cada jornada tem as suas aplicações; a saúde da jornada considera todos os alertas dessas aplicações.
// Uma aplicação pode aparecer em várias jornadas. `Unassigned` reúne as que ainda não estão em nenhuma.
func (q Queries) JourneyMap(ctx context.Context) (JourneyMapResult, error) {
	apps, err := q.ApplicationMap(ctx)
	if err != nil {
		return JourneyMapResult{}, err
	}
	byName := map[string]MapApplication{}
	for _, a := range apps {
		byName[a.Name] = a
	}
	linkRows, err := q.Pool.Query(ctx, `SELECT ja.journey_id, a.name FROM journey_applications ja JOIN applications a ON a.id = ja.application_id`)
	if err != nil {
		return JourneyMapResult{}, err
	}
	links := map[int64][]string{}
	inJourney := map[string]bool{}
	for linkRows.Next() {
		var id int64
		var name string
		if err := linkRows.Scan(&id, &name); err != nil {
			linkRows.Close()
			return JourneyMapResult{}, err
		}
		links[id] = append(links[id], name)
		inJourney[name] = true
	}
	linkRows.Close()
	if err := linkRows.Err(); err != nil {
		return JourneyMapResult{}, err
	}

	jrows, err := q.Pool.Query(ctx, `SELECT id, name, description FROM journeys ORDER BY name`)
	if err != nil {
		return JourneyMapResult{}, err
	}
	defer jrows.Close()
	out := JourneyMapResult{Journeys: []MapJourney{}, Unassigned: []MapApplication{}, TotalApplications: len(apps)}
	for jrows.Next() {
		var j MapJourney
		if err := jrows.Scan(&j.ID, &j.Name, &j.Description); err != nil {
			return out, err
		}
		members := []MapApplication{}
		var lists [][]health.Bucket
		for _, n := range links[j.ID] {
			if a, ok := byName[n]; ok {
				members = append(members, a)
			}
		}
		worstFirst(members)
		for _, m := range members {
			lists = append(lists, m.buckets)
		}
		s := health.Summarize(health.Merge(lists...))
		j.Applications, j.Counts, j.Total, j.Status, j.Health, j.Downgraded = members, s.Counts, s.Total, s.Status, s.Health, s.Downgraded
		out.Journeys = append(out.Journeys, j)
	}
	if err := jrows.Err(); err != nil {
		return out, err
	}
	worstFirst(out.Journeys)
	for _, a := range apps {
		if !inJourney[a.Name] {
			out.Unassigned = append(out.Unassigned, a)
		}
	}
	return out, nil
}

type JourneyDetail struct {
	Journey MapJourney `json:"journey"`
	Alerts  []ListItem `json:"alerts"`
}

// JourneyDetail: a jornada e os alertas ativos das aplicações dela, mais graves primeiro (até 300).
func (q Queries) JourneyDetail(ctx context.Context, id int64) (*JourneyDetail, error) {
	m, err := q.JourneyMap(ctx)
	if err != nil {
		return nil, err
	}
	for _, j := range m.Journeys {
		if j.ID != id {
			continue
		}
		names := make([]string, 0, len(j.Applications))
		for _, a := range j.Applications {
			names = append(names, a.Name)
		}
		items := []ListItem{}
		if len(names) > 0 {
			items, err = q.listItems(ctx, `WHERE a.archived_at IS NULL AND ap.name = ANY($1)
				ORDER BY CASE a.state WHEN 'alert' THEN 0 WHEN 'warn' THEN 1 WHEN 'no_data' THEN 2 ELSE 3 END, a.state_changed_at DESC LIMIT 300`, names)
			if err != nil {
				return nil, err
			}
		}
		return &JourneyDetail{Journey: j, Alerts: items}, nil
	}
	return nil, nil
}

const listColumns = `a.id, a.name, a.state::text, a.priority, ap.name, a.provider, a.external_id, a.state_changed_at, a.archived_at, a.muted_until`

func (q Queries) listItems(ctx context.Context, tail string, args ...any) ([]ListItem, error) {
	rows, err := q.Pool.Query(ctx, `SELECT `+listColumns+alertFrom+` `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ListItem{}
	for rows.Next() {
		var i ListItem
		if err := rows.Scan(&i.ID, &i.Name, &i.State, &i.Priority, &i.Application, &i.Provider, &i.ExternalID, &i.StateChangedAt, &i.ArchivedAt, &i.MutedUntil); err != nil {
			return nil, err
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

type ListParams struct {
	State       string
	Application string
	Search      string
	Limit       int
	Before      int64
}

type ListResult struct {
	Items      []ListItem `json:"items"`
	NextCursor *int64     `json:"nextCursor"`
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ListAlerts lista com paginação por cursor (id decrescente): custo constante em tabelas grandes. Só não arquivados.
func (q Queries) ListAlerts(ctx context.Context, p ListParams) (ListResult, error) {
	limit := p.Limit
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	conds := []string{"a.archived_at IS NULL"}
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "?", "$"+itoa(len(args))))
	}
	if p.State != "" {
		add("a.state = ?::alert_state", p.State)
	}
	if p.Application != "" {
		add("ap.name = ?", p.Application)
	}
	if p.Search != "" {
		add(`a.name ILIKE ? ESCAPE '\'`, "%"+likeEscaper.Replace(p.Search)+"%")
	}
	if p.Before > 0 {
		add("a.id < ?", p.Before)
	}
	items, err := q.listItems(ctx, `WHERE `+strings.Join(conds, " AND ")+` ORDER BY a.id DESC LIMIT `+itoa(limit+1), args...)
	if err != nil {
		return ListResult{}, err
	}
	res := ListResult{Items: items}
	if len(items) > limit {
		res.Items = items[:limit]
		next := res.Items[limit-1].ID
		res.NextCursor = &next
	}
	return res, nil
}

type AlertDetail struct {
	Alert        AlertRow         `json:"alert"`
	Remediations []Remediation    `json:"remediations"`
	Runs         []RemediationRun `json:"runs"`
	Audit        []AuditEntry     `json:"audit"`
	Journeys     []JourneyRef     `json:"journeys"`
	PendingMute  *MuteOperation   `json:"pendingMute"`
}

type JourneyRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// AlertDetail devolve nil se o alerta não existe (arquivados também são lidos).
func (q Queries) AlertDetail(ctx context.Context, id int64) (*AlertDetail, error) {
	alert, err := scanAlert(q.Pool.QueryRow(ctx, `SELECT `+alertColumns+alertFrom+` WHERE a.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d := &AlertDetail{Alert: alert, Remediations: []Remediation{}, Runs: []RemediationRun{}, Audit: []AuditEntry{}, Journeys: []JourneyRef{}}

	rrows, err := q.Pool.Query(ctx, `SELECT `+remediationColumns+` FROM remediations WHERE alert_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	for rrows.Next() {
		var r Remediation
		if r, err = scanRemediation(rrows); err != nil {
			rrows.Close()
			return nil, err
		}
		d.Remediations = append(d.Remediations, r)
	}
	rrows.Close()

	runRows, err := q.Pool.Query(ctx, `SELECT id, remediation_id, alert_id, event_id, trigger_state::text, status::text, http_status, duration_ms, error, at
		FROM remediation_runs WHERE alert_id = $1 ORDER BY id DESC LIMIT 50`, id)
	if err != nil {
		return nil, err
	}
	for runRows.Next() {
		var r RemediationRun
		if err := runRows.Scan(&r.ID, &r.RemediationID, &r.AlertID, &r.EventID, &r.TriggerState, &r.Status, &r.HTTPStatus, &r.DurationMs, &r.Error, &r.At); err != nil {
			runRows.Close()
			return nil, err
		}
		d.Runs = append(d.Runs, r)
	}
	runRows.Close()

	arows, err := q.Pool.Query(ctx, `SELECT `+auditColumns+` FROM audit_log WHERE alert_id = $1 ORDER BY id DESC LIMIT 200`, id)
	if err != nil {
		return nil, err
	}
	for arows.Next() {
		e, err := scanAudit(arows)
		if err != nil {
			arows.Close()
			return nil, err
		}
		d.Audit = append(d.Audit, e)
	}
	arows.Close()

	jrows, err := q.Pool.Query(ctx, `SELECT j.id, j.name FROM journey_applications ja JOIN journeys j ON j.id = ja.journey_id WHERE ja.application_id = $1 ORDER BY j.name`, alert.ApplicationID)
	if err != nil {
		return nil, err
	}
	for jrows.Next() {
		var j JourneyRef
		if err := jrows.Scan(&j.ID, &j.Name); err != nil {
			jrows.Close()
			return nil, err
		}
		d.Journeys = append(d.Journeys, j)
	}
	jrows.Close()

	if m, err := scanMuteOperation(q.Pool.QueryRow(ctx, `SELECT `+muteOperationColumns+` FROM mute_operations WHERE alert_id = $1 AND status = 'pending' LIMIT 1`, id)); err == nil {
		d.PendingMute = &m
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return d, nil
}

type ApplicationDetail struct {
	Application MapApplication `json:"application"`
	Alerts      []ListItem     `json:"alerts"`
	Journeys    []JourneyRef   `json:"journeys"`
}

// ApplicationDetail devolve nil se a aplicação não existe.
func (q Queries) ApplicationDetail(ctx context.Context, name string) (*ApplicationDetail, error) {
	apps, err := q.ApplicationMap(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		if a.Name != name {
			continue
		}
		res, err := q.ListAlerts(ctx, ListParams{Application: name, Limit: 200})
		if err != nil {
			return nil, err
		}
		rows, err := q.Pool.Query(ctx, `SELECT j.id, j.name FROM journey_applications ja JOIN journeys j ON j.id = ja.journey_id
			JOIN applications ap ON ap.id = ja.application_id WHERE ap.name = $1 ORDER BY j.name`, name)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		journeys := []JourneyRef{}
		for rows.Next() {
			var j JourneyRef
			if err := rows.Scan(&j.ID, &j.Name); err != nil {
				return nil, err
			}
			journeys = append(journeys, j)
		}
		return &ApplicationDetail{Application: a, Alerts: res.Items, Journeys: journeys}, rows.Err()
	}
	return nil, nil
}

type RecentChange struct {
	ID          int64     `json:"id"`
	At          time.Time `json:"at"`
	AlertID     int64     `json:"alertId"`
	AlertName   string    `json:"alertName"`
	Application string    `json:"application"`
	FromState   *string   `json:"fromState"`
	ToState     *string   `json:"toState"`
}

// RecentChanges: últimas mudanças de estado do sistema inteiro (arquivados incluídos: é histórico).
func (q Queries) RecentChanges(ctx context.Context, limit int) ([]RecentChange, error) {
	if limit < 1 {
		limit = 8
	}
	if limit > 50 {
		limit = 50
	}
	rows, err := q.Pool.Query(ctx, `SELECT l.id, l.at, a.id, a.name, ap.name, l.from_state::text, l.to_state::text
		FROM audit_log l JOIN alerts a ON a.id = l.alert_id JOIN applications ap ON ap.id = a.application_id
		WHERE l.kind = 'state_changed' ORDER BY l.id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RecentChange{}
	for rows.Next() {
		var c RecentChange
		if err := rows.Scan(&c.ID, &c.At, &c.AlertID, &c.AlertName, &c.Application, &c.FromState, &c.ToState); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
