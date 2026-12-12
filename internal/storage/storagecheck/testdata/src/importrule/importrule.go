// Package importrule holds import-rule violations and allowed imports.
package importrule

import (
	"context"
	_ "database/sql"            // want "import: database/sql"
	_ "github.com/jackc/pgx/v5" // want "import: github.com/jackc/pgx/v5"

	"github.com/uptrace/bun"
)

// Allowed builds and executes a query through Bun, which is not reported.
func Allowed(ctx context.Context, db *bun.DB) error {
	return db.NewSelect().Where("id = ?", 1).Scan(ctx)
}
