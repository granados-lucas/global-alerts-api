package dbtest

import (
	"os"
	"testing"
)

func lookup(t *testing.T) string {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL não definida: teste com PostgreSQL real pulado (docker compose -f compose.test.yaml up -d)")
	}
	return url
}
