// Package migrations embute o SQL do esquema, copiado do projeto original (drizzle/0000 a 0008).
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
