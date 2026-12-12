// Package postgres stands for a facade engine package: it does every
// forbidden thing and is never reported.
package postgres

import (
	"context"
	"database/sql"
	_ "github.com/jackc/pgx/v5"

	"github.com/uptrace/bun"
)

var errNoRows = sql.ErrNoRows

// Bypass goes around the facade every way the analyzer knows.
func Bypass(ctx context.Context, db *bun.DB, text string) error {
	_ = db.Stats()
	_ = db.DB
	_, _ = db.ExecContext(ctx, "SELECT 1")
	_ = db.NewRaw(text)
	_ = bun.Safe(text)
	_ = errNoRows
	return db.NewSelect().Where(text).Scan(ctx)
}
