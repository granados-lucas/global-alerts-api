package service

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Q é o que as consultas precisam; o pool e uma transação a satisfazem.
type Q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// IsUniqueViolation: violação de unicidade do PostgreSQL (23505).
func IsUniqueViolation(err error) bool {
	var pe *pgconn.PgError
	return asPgError(err, &pe) && pe.Code == "23505"
}
