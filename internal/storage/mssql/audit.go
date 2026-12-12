package mssql

import (
	"context"
	"fmt"
	"strings"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// EnableAudit creates <table>_audit and an AFTER INSERT, UPDATE, DELETE
// trigger <table>_audit_trg on table, in one transaction. Each statement is
// idempotent (created only when missing / CREATE OR ALTER), so running it
// again leaves one trigger. The trigger writes one audit row per affected
// row from the inserted and deleted sets; row_key holds the key columns and
// old_values/new_values only the listed columns, as JSON. changed_by is the
// transaction user, read with the same expression as Dialect.CurrentUser,
// so it is NULL without one.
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
// it is quoted into the SQL or written as a string literal, which therefore
// cannot hold a quote. Each statement runs as its own batch: CREATE OR
// ALTER TRIGGER must be the first statement of one.
func auditSQL(spec storage.AuditSpec) ([]string, error) {
	audit := spec.Table + "_audit"
	trg := spec.Table + "_audit_trg"
	if err := validIdents(spec.Table, audit, trg); err != nil {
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

	createTable := "IF OBJECT_ID(N'" + audit + "', N'U') IS NULL CREATE TABLE " + quoteIdent(audit) + " (" +
		"audit_id BIGINT IDENTITY(1,1) NOT NULL PRIMARY KEY, " +
		"row_key JSON NOT NULL, " +
		"operation NVARCHAR(10) NOT NULL, " +
		"changed_by NVARCHAR(256) NULL, " +
		"changed_at DATETIME2(6) NOT NULL DEFAULT SYSUTCDATETIME(), " +
		"old_values JSON NULL, " +
		"new_values JSON NULL)"

	insert := func(op, keyRec, oldValues, newValues, from string) string {
		return "INSERT INTO " + quoteIdent(audit) +
			" (row_key, operation, changed_by, old_values, new_values) SELECT " +
			jsonObject(keyRec, spec.KeyColumns) + ", N'" + op + "', @user, " +
			oldValues + ", " + newValues + " FROM " + from + ";\n"
	}
	var join []string
	for _, k := range spec.KeyColumns {
		join = append(join, "[i]."+quoteIdent(k)+" = [d]."+quoteIdent(k))
	}
	createTrg := "CREATE OR ALTER TRIGGER " + quoteIdent(trg) + " ON " + quoteIdent(spec.Table) +
		" AFTER INSERT, UPDATE, DELETE AS\nBEGIN\nSET NOCOUNT ON;\n" +
		"DECLARE @user NVARCHAR(256) = " + currentUserExpr + ";\n" +
		"IF EXISTS (SELECT 1 FROM inserted) AND EXISTS (SELECT 1 FROM deleted)\n" +
		insert("UPDATE", "i", jsonObject("d", spec.Columns), jsonObject("i", spec.Columns),
			"inserted AS [i] JOIN deleted AS [d] ON "+strings.Join(join, " AND ")) +
		"ELSE IF EXISTS (SELECT 1 FROM inserted)\n" +
		insert("INSERT", "i", "NULL", jsonObject("i", spec.Columns), "inserted AS [i]") +
		"ELSE IF EXISTS (SELECT 1 FROM deleted)\n" +
		insert("DELETE", "d", jsonObject("d", spec.Columns), "NULL", "deleted AS [d]") +
		"END"

	return []string{createTable, createTrg}, nil
}

// jsonObject renders a JSON object of rec's columns, keyed by column name.
func jsonObject(rec string, columns []string) string {
	if len(columns) == 0 {
		return "N'{}'"
	}
	cols := make([]string, 0, len(columns))
	for _, c := range columns {
		cols = append(cols, "["+rec+"]."+quoteIdent(c)+" AS "+quoteIdent(c))
	}
	return "(SELECT " + strings.Join(cols, ", ") + " FOR JSON PATH, WITHOUT_ARRAY_WRAPPER, INCLUDE_NULL_VALUES)"
}
