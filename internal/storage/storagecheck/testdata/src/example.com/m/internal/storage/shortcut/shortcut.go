// Package shortcut is a new package under internal/storage that is not part
// of the facade: it does every forbidden thing and every line is reported.
package shortcut

import (
	"context"
	"database/sql"              // want "import: database/sql"
	_ "github.com/jackc/pgx/v5" // want "import: github.com/jackc/pgx/v5"

	"github.com/uptrace/bun"
)

var errNoRows = sql.ErrNoRows // want "rawpool: ErrNoRows"

// Bypass goes around the facade every way the analyzer knows.
func Bypass(ctx context.Context, db *bun.DB, text string) error {
	_ = db.Stats()                         // want "rawpool: Stats"
	_ = db.DB                              // want "rawpool: DB embeds"
	_, _ = db.ExecContext(ctx, "SELECT 1") // want "rawexec: ExecContext on bun.DB"
	_ = db.NewRaw(text)                    // want "rawexec: NewRaw on bun.DB" "querytext: argument 1 of NewRaw"
	_ = bun.Safe(text)                     // want "safetext: non-constant text"
	_ = errNoRows
	return db.NewSelect().Where(text).Scan(ctx) // want "querytext: argument 1 of Where"
}
