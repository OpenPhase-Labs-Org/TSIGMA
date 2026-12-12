package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// maxJSONPairs is how many key/value pairs one jsonb_build_object call
// takes: PostgreSQL functions take at most 100 arguments.
const maxJSONPairs = 50

// EnableAudit creates <table>_audit, a trigger function <table>_audit_fn
// and an AFTER INSERT OR UPDATE OR DELETE row trigger <table>_audit_trg on
// table, in one transaction. Each statement is idempotent (IF NOT EXISTS /
// OR REPLACE), so running it again leaves one trigger. row_key holds the
// key columns and old_values/new_values only the listed columns, as jsonb.
// changed_by is the transaction user, read with the same expression as
// Dialect.CurrentUser, so it is NULL without one.
func (d *Driver) EnableAudit(ctx context.Context, db *bun.DB, spec storage.AuditSpec) error {
	stmts, err := auditSQL(spec)
	if err != nil {
		return err
	}
	return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		for _, stmt := range stmts {
			if _, err := tx.Tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("enable audit on %s: %w", spec.Table, err)
			}
		}
		return nil
	})
}

// auditSQL renders the audit DDL for spec. Every name is validated before
// it is quoted into the SQL; JSON keys are the same validated names as
// string literals, which cannot hold a quote.
func auditSQL(spec storage.AuditSpec) ([]string, error) {
	audit := spec.Table + "_audit"
	fn := spec.Table + "_audit_fn"
	trg := spec.Table + "_audit_trg"
	if err := validIdents(spec.Table, audit, fn, trg); err != nil {
		return nil, err
	}
	if len(spec.KeyColumns) == 0 {
		return nil, fmt.Errorf("%w: audit: no key columns", storage.ErrInvalidIdentifier)
	}
	if err := validIdents(spec.KeyColumns...); err != nil {
		return nil, err
	}
	if err := validIdents(spec.Columns...); err != nil {
		return nil, err
	}

	createTable := "CREATE TABLE IF NOT EXISTS " + quoteIdent(audit) + " (" +
		"audit_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, " +
		"row_key jsonb NOT NULL, " +
		"operation text NOT NULL, " +
		"changed_by text, " +
		"changed_at timestamptz NOT NULL DEFAULT clock_timestamp(), " +
		"old_values jsonb, " +
		"new_values jsonb)"

	insert := func(op, keyRec, oldValues, newValues string) string {
		return "INSERT INTO " + quoteIdent(audit) +
			" (row_key, operation, changed_by, old_values, new_values) VALUES (" +
			jsonObject(keyRec, spec.KeyColumns) + ", '" + op + "', " + currentUserExpr + ", " +
			oldValues + ", " + newValues + ");"
	}
	oldCols := jsonObject("OLD", spec.Columns)
	newCols := jsonObject("NEW", spec.Columns)
	createFn := "CREATE OR REPLACE FUNCTION " + quoteIdent(fn) + "() RETURNS trigger " +
		"LANGUAGE plpgsql AS $tsigma_audit$\nBEGIN\n" +
		"IF TG_OP = 'INSERT' THEN\n" + insert("INSERT", "NEW", "NULL", newCols) + "\nRETURN NEW;\n" +
		"ELSIF TG_OP = 'UPDATE' THEN\n" + insert("UPDATE", "NEW", oldCols, newCols) + "\nRETURN NEW;\n" +
		"ELSE\n" + insert("DELETE", "OLD", oldCols, "NULL") + "\nRETURN OLD;\n" +
		"END IF;\nEND\n$tsigma_audit$"

	createTrg := "CREATE OR REPLACE TRIGGER " + quoteIdent(trg) +
		" AFTER INSERT OR UPDATE OR DELETE ON " + quoteIdent(spec.Table) +
		" FOR EACH ROW EXECUTE FUNCTION " + quoteIdent(fn) + "()"

	return []string{createTable, createFn, createTrg}, nil
}

// jsonObject renders a jsonb object of rec's columns, keyed by column name.
// Columns beyond one call's argument limit are merged with ||.
func jsonObject(rec string, columns []string) string {
	if len(columns) == 0 {
		return "'{}'::jsonb"
	}
	var parts []string
	for len(columns) > 0 {
		n := min(len(columns), maxJSONPairs)
		pairs := make([]string, 0, n)
		for _, c := range columns[:n] {
			pairs = append(pairs, "'"+c+"', "+rec+"."+quoteIdent(c))
		}
		parts = append(parts, "jsonb_build_object("+strings.Join(pairs, ", ")+")")
		columns = columns[n:]
	}
	return strings.Join(parts, " || ")
}
