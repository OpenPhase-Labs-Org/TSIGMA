// Package rawpool holds rawpool-rule violations and clean code.
package rawpool

import (
	"context"
	"database/sql" // want "import: database/sql"

	"github.com/uptrace/bun"
)

var errNoRows = sql.ErrNoRows // want "rawpool: ErrNoRows"

// Violations reach database/sql through Bun's embedding.
func Violations(db *bun.DB, tx bun.Tx) {
	_ = db.Stats()        // want "rawpool: Stats"
	db.SetMaxOpenConns(1) // want "rawpool: SetMaxOpenConns"
	_ = db.DB             // want "rawpool: DB embeds"
	_ = tx.Tx             // want "rawpool: Tx embeds"
	_ = errNoRows
}

// Clean builds queries and executes them.
func Clean(ctx context.Context, db *bun.DB) error {
	var n int
	if err := db.NewSelect().Column("n").Where("id = ?", 1).Scan(ctx, &n); err != nil {
		return err
	}
	_, err := db.NewInsert().Model(&n).Exec(ctx)
	return err
}
