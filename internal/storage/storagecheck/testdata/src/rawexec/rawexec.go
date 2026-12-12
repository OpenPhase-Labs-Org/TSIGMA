// Package rawexec holds rawexec-rule violations and clean code.
package rawexec

import (
	"context"

	"github.com/uptrace/bun"
)

// Violations run SQL text or open connections and transactions directly.
func Violations(ctx context.Context, db *bun.DB, tx bun.Tx, conn bun.Conn, idb bun.IDB, ic bun.IConn) {
	_ = db.NewRaw("SELECT 1")                   // want "rawexec: NewRaw on bun.DB"
	_, _ = db.ExecContext(ctx, "SELECT 1")      // want "rawexec: ExecContext on bun.DB"
	_, _ = db.QueryContext(ctx, "SELECT 1")     // want "rawexec: QueryContext on bun.DB"
	_ = db.QueryRowContext(ctx, "SELECT 1")     // want "rawexec: QueryRowContext on bun.DB"
	_, _ = db.Exec("SELECT 1")                  // want "rawexec: Exec on bun.DB"
	_, _ = db.Query("SELECT 1")                 // want "rawexec: Query on bun.DB"
	_ = db.QueryRow("SELECT 1")                 // want "rawexec: QueryRow on bun.DB"
	_, _ = db.Conn(ctx)                         // want "rawexec: Conn on bun.DB"
	_, _ = db.Begin()                           // want "rawexec: Begin on bun.DB"
	_, _ = db.BeginTx(ctx, nil)                 // want "rawexec: BeginTx on bun.DB"
	_ = db.RunInTx(ctx, nil, nil)               // want "rawexec: RunInTx on bun.DB"
	_, _ = db.Prepare("SELECT 1")               // want "rawexec: Prepare on bun.DB"
	_, _ = db.PrepareContext(ctx, "SELECT 1")   // want "rawexec: PrepareContext on bun.DB"
	_, _ = tx.ExecContext(ctx, "SELECT 1")      // want "rawexec: ExecContext on bun.Tx"
	_ = tx.NewRaw("SELECT 1")                   // want "rawexec: NewRaw on bun.Tx"
	_, _ = conn.ExecContext(ctx, "SELECT 1")    // want "rawexec: ExecContext on bun.Conn"
	_ = idb.NewRaw("SELECT 1")                  // want "rawexec: NewRaw on bun.IDB"
	_, _ = ic.QueryContext(ctx, "SELECT 1")     // want "rawexec: QueryContext on bun.IConn"
	_, _ = db.NewSelect().DB().Exec("SELECT 1") // want "rawexec: Exec on bun.DB"
}

// Clean executes built queries, which is not reported.
func Clean(ctx context.Context, db *bun.DB, tx bun.Tx) error {
	var n int
	if err := db.NewSelect().Where("id = ?", 1).Scan(ctx, &n); err != nil {
		return err
	}
	if _, err := tx.NewInsert().Model(&n).Exec(ctx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return tx.Rollback()
}
