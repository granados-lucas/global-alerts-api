// Package db abre o pool do PostgreSQL e aplica as migrações. É o único ponto de conexão da aplicação.
package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Open abre um pool limitado. A conexão é feita sob demanda: um banco fora do ar não impede o processo de subir.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL inválida: %w", err)
	}
	if cfg.MaxConns > 10 || cfg.MaxConns < 4 {
		cfg.MaxConns = 10
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}
