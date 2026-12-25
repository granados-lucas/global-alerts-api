// Package dbtest dá a cada teste um banco PostgreSQL novo, migrado, e o apaga no fim.
// Precisa de TEST_DATABASE_URL (veja compose.test.yaml); sem ela, o teste é pulado.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"testing"

	"github.com/granados-lucas/global-alerts-api/internal/db"
	"github.com/granados-lucas/global-alerts-api/migrations"
	"github.com/jackc/pgx/v5/pgxpool"
)

func New(t *testing.T) *pgxpool.Pool {
	t.Helper()
	admin := lookup(t)
	ctx := context.Background()

	pool0, err := pgxpool.New(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	name := "t_" + hex.EncodeToString(suffix)
	if _, err := pool0.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		pool0.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool0.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		pool0.Close()
	})

	u, _ := url.Parse(admin)
	u.Path = "/" + name
	pool, err := db.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return pool
}
