package mysql

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	"github.com/uptrace/bun"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// EnableAudit creates <table>_audit and three AFTER row triggers on table,
// <table>_audit_ins, <table>_audit_upd and <table>_audit_del (MySQL allows
// one event per trigger). The audit table is created only when missing;
// the triggers are replaced, with both tables write-locked so no statement
// on table runs between a trigger's drop and its re-creation. Running it
// again leaves one trigger per event. Each trigger writes one audit row per
// affected row; row_key holds the key columns and old_values/new_values
// only the listed columns, as JSON. changed_by is the transaction user,
// read from the same variable as Dialect.CurrentUser, so it is NULL
// without one.
func (d *Driver) EnableAudit(ctx context.Context, db *bun.DB, spec storage.AuditSpec) (err error) {
	createTable, triggers, err := auditSQL(spec)
	if err != nil {
		return err
	}
	if _, err := db.DB.ExecContext(ctx, createTable); err != nil {
		return fmt.Errorf("enable audit on %s: %w", spec.Table, err)
	}

	conn, err := db.DB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("enable audit on %s: %w", spec.Table, err)
	}
	locked := false
	defer func() {
		if locked {
			if _, uerr := conn.ExecContext(ctx, "UNLOCK TABLES"); uerr != nil {
				err = errors.Join(err, fmt.Errorf("enable audit on %s: unlock: %w", spec.Table, uerr))
				// A connection that may still hold the locks is closed, not pooled.
				if rerr := conn.Raw(func(any) error { return driver.ErrBadConn }); rerr != nil && !errors.Is(rerr, driver.ErrBadConn) {
					err = errors.Join(err, rerr)
				}
			}
		}
		if cerr := conn.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("enable audit on %s: %w", spec.Table, cerr)
		}
	}()

	if _, err := conn.ExecContext(ctx, "LOCK TABLES "+quoteIdent(spec.Table)+" WRITE, "+
		quoteIdent(spec.Table+"_audit")+" WRITE"); err != nil {
		return fmt.Errorf("enable audit on %s: lock: %w", spec.Table, err)
	}
	locked = true
	for _, stmt := range triggers {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("enable audit on %s: %w", spec.Table, err)
		}
	}
	return nil
}

// auditSQL renders the audit DDL for spec: the audit table, then a drop and
// a create for each trigger. Every name is validated before it is quoted
// into the SQL or written as a string literal, which therefore cannot hold
// a quote.
func auditSQL(spec storage.AuditSpec) (string, []string, error) {
	audit := spec.Table + "_audit"
	if err := validIdents(spec.Table, audit, spec.Table+"_audit_ins", spec.Table+"_audit_upd", spec.Table+"_audit_del"); err != nil {
		return "", nil, err
	}
	if len(spec.KeyColumns) == 0 {
		return "", nil, fmt.Errorf("%w: audit: no key columns", storage.ErrInvalidIdentifier)
	}
	if err := validIdents(spec.KeyColumns...); err != nil {
		return "", nil, err
	}
	if err := validIdents(spec.Columns...); err != nil {
		return "", nil, err
	}

	createTable := "CREATE TABLE IF NOT EXISTS " + quoteIdent(audit) + " (" +
		"`audit_id` BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, " +
		"`row_key` JSON NOT NULL, " +
		"`operation` VARCHAR(10) NOT NULL, " +
		"`changed_by` VARCHAR(256) NULL, " +
		"`changed_at` DATETIME(6) NOT NULL, " +
		"`old_values` JSON NULL, " +
		"`new_values` JSON NULL)"

	trigger := func(suffix, event, keyRec, oldValues, newValues string) []string {
		name := quoteIdent(spec.Table + "_audit_" + suffix)
		return []string{
			"DROP TRIGGER IF EXISTS " + name,
			"CREATE TRIGGER " + name + " AFTER " + event + " ON " + quoteIdent(spec.Table) +
				" FOR EACH ROW INSERT INTO " + quoteIdent(audit) +
				" (`row_key`, `operation`, `changed_by`, `changed_at`, `old_values`, `new_values`) VALUES (" +
				jsonObject(keyRec, spec.KeyColumns) + ", '" + event + "', " + userVar + ", UTC_TIMESTAMP(6), " +
				oldValues + ", " + newValues + ")",
		}
	}
	var stmts []string
	stmts = append(stmts, trigger("ins", "INSERT", "NEW", "NULL", jsonObject("NEW", spec.Columns))...)
	stmts = append(stmts, trigger("upd", "UPDATE", "NEW", jsonObject("OLD", spec.Columns), jsonObject("NEW", spec.Columns))...)
	stmts = append(stmts, trigger("del", "DELETE", "OLD", jsonObject("OLD", spec.Columns), "NULL")...)
	return createTable, stmts, nil
}

// jsonObject renders a JSON object of rec's columns (NEW or OLD), keyed by
// column name; a NULL value stays a JSON null.
func jsonObject(rec string, columns []string) string {
	pairs := make([]string, 0, len(columns))
	for _, c := range columns {
		pairs = append(pairs, "'"+c+"', "+rec+"."+quoteIdent(c))
	}
	return "JSON_OBJECT(" + strings.Join(pairs, ", ") + ")"
}
