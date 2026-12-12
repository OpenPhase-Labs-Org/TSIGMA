// Package querytext holds querytext-rule violations and clean code.
package querytext

import (
	"context"

	"github.com/uptrace/bun"
)

const idColumn = "id"

// Violations pass non-constant text to Bun's text parameters.
func Violations(ctx context.Context, db *bun.DB, text string, v any) error {
	q := db.NewSelect().
		Where(text, v).                // want "querytext: argument 1 of Where"
		ColumnExpr(text).              // want "querytext: argument 1 of ColumnExpr"
		JoinOn(text).                  // want "querytext: argument 1 of JoinOn"
		Having("count(*) > "+text, v). // want "querytext: argument 1 of Having"
		Where(idColumn + text)         // want "querytext: argument 1 of Where"
	if err := q.Scan(ctx); err != nil {
		return err
	}
	_, err := db.NewInsert().
		On(text, v).           // want "querytext: argument 1 of On"
		Value("col", text, v). // want "querytext: argument 2 of Value"
		Exec(ctx)
	return err
}

// Clean passes constant query text, and names where Bun takes names.
func Clean(ctx context.Context, db *bun.DB, colVar string, dir bun.Order, v any) error {
	q := db.NewSelect().
		Table(colVar).
		Column(colVar, idColumn).
		Where("id = ?", v).
		Where(idColumn+" = ?", v).
		JoinOn("a.id = b.id AND b.x = ?", v).
		Having("count(*) > ?", v).
		ColumnExpr("?", bun.Ident(colVar)).
		OrderBy(colVar, dir)
	if err := q.Scan(ctx); err != nil {
		return err
	}
	_, err := db.NewInsert().
		On("CONFLICT (id) DO NOTHING", v).
		Value(colVar, "?", v).
		Exec(ctx)
	return err
}
