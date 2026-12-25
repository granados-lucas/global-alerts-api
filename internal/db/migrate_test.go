package db_test

import (
	"context"
	"testing"

	"github.com/granados-lucas/global-alerts-api/internal/db"
	"github.com/granados-lucas/global-alerts-api/internal/db/dbtest"
	"github.com/granados-lucas/global-alerts-api/migrations"
)

func TestMigrateEIdempotenteEAuditoriaEImutavel(t *testing.T) {
	pool := dbtest.New(t) // já aplicou tudo uma vez
	ctx := context.Background()

	again, err := db.Migrate(ctx, pool, migrations.FS)
	if err != nil || len(again) != 0 {
		t.Fatalf("segunda execução deveria não aplicar nada: %v %v", again, err)
	}

	if _, err := pool.Exec(ctx, "INSERT INTO audit_log (kind, actor) VALUES ('alert_created', 'teste')"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"UPDATE audit_log SET actor = 'x'", "DELETE FROM audit_log", "TRUNCATE audit_log"} {
		if _, err := pool.Exec(ctx, stmt); err == nil {
			t.Fatalf("%q deveria ser recusado pelo trigger", stmt)
		}
	}
}
