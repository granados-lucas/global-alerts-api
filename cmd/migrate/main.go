// Comando migrate: aplica as migrações SQL. Passo explícito: nunca roda em build nem em requisição.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/granados-lucas/global-alerts-api/internal/config"
	"github.com/granados-lucas/global-alerts-api/internal/db"
	"github.com/granados-lucas/global-alerts-api/migrations"
)

func main() {
	cfg, err := config.FromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, "banco:", err)
		os.Exit(1)
	}
	defer pool.Close()
	applied, err := db.Migrate(ctx, pool, migrations.FS)
	if err != nil {
		fmt.Fprintln(os.Stderr, "migração:", err)
		os.Exit(1)
	}
	fmt.Printf("migrações aplicadas: %d %v\n", len(applied), applied)
}
