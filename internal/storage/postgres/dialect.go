package postgres

import (
	"fmt"
	"time"

	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// Dialect is the PostgreSQL storage.Dialect. Every identifier is validated
// with storage.ValidIdentifier before it is double-quoted into SQL; the only
// other text placed in SQL is a Go int.
type Dialect struct{}

func quoteIdent(s string) string { return `"` + s + `"` }

func validIdents(names ...string) error {
	for _, n := range names {
		if err := storage.ValidIdentifier(n); err != nil {
			return err
		}
	}
	return nil
}

// Engine returns storage.Postgres.
func (*Dialect) Engine() storage.Engine { return storage.Postgres }

// Qualify returns table qualified by namespace; both must be valid
// identifiers.
func (*Dialect) Qualify(namespace, table string) (schema.QueryAppender, error) {
	if err := validIdents(namespace, table); err != nil {
		return nil, err
	}
	return schema.Safe(quoteIdent(namespace) + "." + quoteIdent(table)), nil
}

// TimeBucket floors column to a multiple of b since the Unix epoch in UTC.
// date_bin (PostgreSQL 14+) needs no TimescaleDB.
func (*Dialect) TimeBucket(column string, b storage.Bucket) (schema.QueryAppender, error) {
	if err := validIdents(column); err != nil {
		return nil, err
	}
	if !b.Valid() {
		return nil, fmt.Errorf("%w: bucket %v", storage.ErrUnsupported, b)
	}
	secs := int64(b.Duration() / time.Second)
	return schema.Safe(fmt.Sprintf(
		"date_bin(make_interval(secs => %d), %s, TIMESTAMPTZ '1970-01-01 00:00:00+00')",
		secs, quoteIdent(column))), nil
}

// LookbackPredicate is true when column is within the last hours by the
// server clock.
func (*Dialect) LookbackPredicate(column string, hours int) (schema.QueryAppender, error) {
	if err := validIdents(column); err != nil {
		return nil, err
	}
	return schema.Safe(lookback(column, hours)), nil
}

func lookback(column string, hours int) string {
	return fmt.Sprintf("%s >= now() - make_interval(hours => %d)", quoteIdent(column), hours)
}

// CurrentUser is the user named for the current transaction, or NULL. A
// custom setting that was ever set in the session reads as the empty string
// afterwards, so the empty string is mapped to NULL.
func (*Dialect) CurrentUser() schema.QueryAppender {
	return schema.Safe(currentUserExpr)
}

// currentUserExpr is the SQL expression for the transaction user, or NULL.
// CurrentUser and the audit triggers both read it.
const currentUserExpr = "NULLIF(current_setting('" + userSetting + "', true), '')"

// CreateNamespaceSQL creates the schema if it does not exist.
func (*Dialect) CreateNamespaceSQL(namespace string) ([]string, error) {
	if err := validIdents(namespace); err != nil {
		return nil, err
	}
	return []string{"CREATE SCHEMA IF NOT EXISTS " + quoteIdent(namespace)}, nil
}

// DeleteWindowSQL deletes the rows of table whose column is within the last
// hours by the server clock.
func (*Dialect) DeleteWindowSQL(table, column string, hours int) (string, error) {
	if err := validIdents(table, column); err != nil {
		return "", err
	}
	return "DELETE FROM " + quoteIdent(table) + " WHERE " + lookback(column, hours), nil
}

// PurgeBatchSQL deletes up to batch rows of table whose column is older than
// the one bound parameter ($1: the facade runs it through database/sql, not
// Bun). PostgreSQL has no DELETE ... LIMIT, so the rows are picked in a
// subquery keyed on (tableoid, ctid): ctid alone is not unique across the
// partitions of a partitioned table or the chunks of a hypertable.
func (*Dialect) PurgeBatchSQL(table, column string, batch int) (string, error) {
	if err := validIdents(table, column); err != nil {
		return "", err
	}
	if batch <= 0 {
		return "", fmt.Errorf("%w: purge batch size %d is not positive", storage.ErrInvalidConfig, batch)
	}
	t := quoteIdent(table)
	return fmt.Sprintf("DELETE FROM %s WHERE (tableoid, ctid) IN "+
		"(SELECT tableoid, ctid FROM %s WHERE %s < $1 LIMIT %d)",
		t, t, quoteIdent(column), batch), nil
}
