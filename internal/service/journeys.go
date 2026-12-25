package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/granados-lucas/global-alerts-api/internal/apperr"
	"github.com/granados-lucas/global-alerts-api/internal/audit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Journeys struct{ Pool *pgxpool.Pool }

type JourneyRow struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	Description  *string   `json:"description"`
	CreatedAt    time.Time `json:"createdAt"`
	Applications []string  `json:"applications,omitempty"`
}

type CreateJourneyInput struct {
	Name         string   `json:"name"`
	Description  *string  `json:"description"`
	Applications []string `json:"applications"`
}

func uniqueSorted(names []string) []string {
	out := slices.Clone(names)
	slices.Sort(out)
	return slices.Compact(out)
}

func validAppNames(path string, names []string, issues *[]apperr.Issue) []string {
	if len(names) > 200 {
		*issues = append(*issues, apperr.Issue{Path: path, Message: "at most 200 applications"})
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if len(n) < 1 || len(n) > 100 {
			*issues = append(*issues, apperr.Issue{Path: path, Message: "each application name must have 1 to 100 characters"})
			continue
		}
		out = append(out, n)
	}
	return out
}

func validJourneyName(v string, issues *[]apperr.Issue) string {
	v = strings.TrimSpace(v)
	between("name", v, 1, 100, issues)
	return v
}

func upsertApplications(ctx context.Context, tx pgx.Tx, names []string) ([]int64, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO applications (name) SELECT unnest($1::text[]) ON CONFLICT DO NOTHING`, names); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id FROM applications WHERE name = ANY($1)`, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func memberNames(ctx context.Context, tx pgx.Tx, journeyID int64) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT a.name FROM journey_applications ja JOIN applications a ON a.id = ja.application_id WHERE ja.journey_id = $1`, journeyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	slices.Sort(names)
	return names, rows.Err()
}

func linkApplications(ctx context.Context, tx pgx.Tx, journeyID int64, names []string) error {
	ids, err := upsertApplications(ctx, tx, names)
	if err != nil || len(ids) == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO journey_applications (journey_id, application_id) SELECT $1, unnest($2::bigint[])`, journeyID, ids)
	return err
}

func (s Journeys) Create(ctx context.Context, in CreateJourneyInput, actor string) (JourneyRow, error) {
	var issues []apperr.Issue
	in.Name = validJourneyName(in.Name, &issues)
	if in.Description != nil {
		d := strings.TrimSpace(*in.Description)
		in.Description = &d
		if len(d) > 500 {
			issues = append(issues, apperr.Issue{Path: "description", Message: "at most 500 characters"})
		}
	}
	names := uniqueSorted(validAppNames("applications", in.Applications, &issues))
	if len(issues) > 0 {
		return JourneyRow{}, apperr.Invalid(issues...)
	}
	var out JourneyRow
	err := withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO journeys (name, description) VALUES ($1, $2) ON CONFLICT DO NOTHING RETURNING id, name, description, created_at`,
			in.Name, in.Description).Scan(&out.ID, &out.Name, &out.Description, &out.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.Conflictf("a journey with this name already exists")
		}
		if err != nil {
			return err
		}
		if err := linkApplications(ctx, tx, out.ID, names); err != nil {
			return err
		}
		out.Applications = names
		return audit.Insert(ctx, tx, audit.Entry{Kind: "journey_created", Actor: actor, Details: map[string]any{"journeyId": out.ID, "name": out.Name, "applications": names}})
	})
	return out, err
}

func (s Journeys) Update(ctx context.Context, id int64, patch map[string]json.RawMessage, actor string) (JourneyRow, error) {
	var issues []apperr.Issue
	var name, description *string
	rawName, hasName := patch["name"]
	rawDesc, hasDesc := patch["description"]
	if hasName {
		if json.Unmarshal(rawName, &name) != nil || name == nil {
			issues = append(issues, apperr.Issue{Path: "name", Message: "must be text"})
		} else {
			t := validJourneyName(*name, &issues)
			name = &t
		}
	}
	if hasDesc {
		if json.Unmarshal(rawDesc, &description) != nil {
			issues = append(issues, apperr.Issue{Path: "description", Message: "must be text or null"})
		} else if description != nil {
			d := strings.TrimSpace(*description)
			description = &d
			if len(d) > 500 {
				issues = append(issues, apperr.Issue{Path: "description", Message: "at most 500 characters"})
			}
		}
	}
	if len(issues) == 0 && !hasName && !hasDesc {
		issues = append(issues, apperr.Issue{Path: "", Message: "empty update"})
	}
	if len(issues) > 0 {
		return JourneyRow{}, apperr.Invalid(issues...)
	}
	var out JourneyRow
	err := withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var cur JourneyRow
		err := tx.QueryRow(ctx, `SELECT id, name, description, created_at FROM journeys WHERE id = $1 FOR UPDATE`, id).Scan(&cur.ID, &cur.Name, &cur.Description, &cur.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFoundf("journey not found")
		}
		if err != nil {
			return err
		}
		if hasName && *name != cur.Name {
			var clash int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM journeys WHERE name = $1 AND id <> $2`, *name, id).Scan(&clash); err != nil {
				return err
			}
			if clash > 0 {
				return apperr.Conflictf("a journey with this name already exists")
			}
		}
		changes := map[string]change{}
		next := cur
		if hasName && *name != cur.Name {
			changes["name"] = change{cur.Name, *name}
			next.Name = *name
		}
		if hasDesc && !jsonEqual(cur.Description, description) {
			changes["description"] = change{cur.Description, description}
			next.Description = description
		}
		if len(changes) == 0 {
			out = cur
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE journeys SET name = $2, description = $3 WHERE id = $1`, id, next.Name, next.Description); err != nil {
			if IsUniqueViolation(err) {
				return apperr.Conflictf("a journey with this name already exists")
			}
			return err
		}
		out = next
		return audit.Insert(ctx, tx, audit.Entry{Kind: "journey_updated", Actor: actor, Details: map[string]any{"journeyId": id, "changes": changes}})
	})
	return out, err
}

// SetApplications substitui o conjunto de aplicações da jornada; a auditoria guarda o antes e o depois.
func (s Journeys) SetApplications(ctx context.Context, id int64, names []string, actor string) ([]string, error) {
	var issues []apperr.Issue
	wanted := uniqueSorted(validAppNames("applications", names, &issues))
	if len(issues) > 0 {
		return nil, apperr.Invalid(issues...)
	}
	err := withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var jname string
		err := tx.QueryRow(ctx, `SELECT name FROM journeys WHERE id = $1 FOR UPDATE`, id).Scan(&jname)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFoundf("journey not found")
		}
		if err != nil {
			return err
		}
		before, err := memberNames(ctx, tx, id)
		if err != nil {
			return err
		}
		if slices.Equal(before, wanted) {
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM journey_applications WHERE journey_id = $1`, id); err != nil {
			return err
		}
		if err := linkApplications(ctx, tx, id, wanted); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, audit.Entry{Kind: "journey_applications_updated", Actor: actor, Details: map[string]any{"journeyId": id, "name": jname, "from": before, "to": wanted}})
	})
	if wanted == nil {
		wanted = []string{}
	}
	return wanted, err
}

// Delete remove só a jornada; as aplicações e os alertas permanecem. A auditoria guarda o que existia.
func (s Journeys) Delete(ctx context.Context, id int64, actor string) error {
	return withTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var name string
		var description *string
		err := tx.QueryRow(ctx, `SELECT name, description FROM journeys WHERE id = $1 FOR UPDATE`, id).Scan(&name, &description)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFoundf("journey not found")
		}
		if err != nil {
			return err
		}
		members, err := memberNames(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM journey_applications WHERE journey_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM journeys WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, audit.Entry{Kind: "journey_deleted", Actor: actor, Details: map[string]any{"journeyId": id, "name": name, "description": description, "applications": members}})
	})
}
