// Package safetext holds safetext-rule violations and clean code.
package safetext

import (
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/schema"
)

const fragment = "now()"

// Violations mark non-constant text as verbatim SQL.
func Violations(s string) []any {
	return []any{
		bun.Safe(s),       // want "safetext: non-constant text"
		schema.Safe(s),    // want "safetext: non-constant text"
		bun.Safe("x" + s), // want "safetext: non-constant text"
	}
}

// Clean quotes names and marks only constants as verbatim SQL.
func Clean(s string) []any {
	return []any{
		bun.Ident(s),
		bun.Safe("constant"),
		bun.Safe(fragment),
		schema.Safe(fragment + " AT TIME ZONE 'UTC'"),
	}
}
