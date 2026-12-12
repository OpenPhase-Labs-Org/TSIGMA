package mssql

import (
	"fmt"
	"time"

	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// Dialect is the SQL Server storage.Dialect. Every identifier is validated
// with storage.ValidIdentifier before it is bracket-quoted into SQL; the
// only other text placed in SQL is a Go int.
type Dialect struct{}

func quoteIdent(s string) string { return "[" + s + "]" }

func validIdents(names ...string) error {
	for _, n := range names {
		if err := storage.ValidIdentifier(n); err != nil {
			return err
		}
	}
	return nil
}

// Engine returns storage.MSSQL.
func (*Dialect) Engine() storage.Engine { return storage.MSSQL }

// Qualify returns table qualified by namespace (a schema); both must be
// valid identifiers.
func (*Dialect) Qualify(namespace, table string) (schema.QueryAppender, error) {
	if err := validIdents(namespace, table); err != nil {
		return nil, err
	}
	return schema.Safe(quoteIdent(namespace) + "." + quoteIdent(table)), nil
}

// epochOrigin is the Unix epoch as a DATETIME2(6), the origin every bucket
// is aligned to.
const epochOrigin = "CAST('1970-01-01T00:00:00' AS DATETIME2(6))"

// TimeBucket floors column to a multiple of b since the Unix epoch in UTC
// with DATE_BUCKET. Every bucket is a whole number of minutes; counting
// minutes keeps the bucket arithmetic far from the int range.
func (*Dialect) TimeBucket(column string, b storage.Bucket) (schema.QueryAppender, error) {
	if err := validIdents(column); err != nil {
		return nil, err
	}
	if !b.Valid() {
		return nil, fmt.Errorf("%w: bucket %v", storage.ErrUnsupported, b)
	}
	minutes := int64(b.Duration() / time.Minute)
	return schema.Safe(fmt.Sprintf("DATE_BUCKET(MINUTE, %d, %s, %s)",
		minutes, quoteIdent(column), epochOrigin)), nil
}

// LookbackPredicate is true when column is within the last hours by the
// server's UTC clock.
func (*Dialect) LookbackPredicate(column string, hours int) (schema.QueryAppender, error) {
	if err := validIdents(column); err != nil {
		return nil, err
	}
	return schema.Safe(lookback(column, hours)), nil
}

func lookback(column string, hours int) string {
	return fmt.Sprintf("%s >= DATEADD(HOUR, %d, SYSUTCDATETIME())", quoteIdent(column), -hours)
}

// currentUserExpr is the SQL expression for the transaction user, or NULL.
// CurrentUser and the audit triggers both read it.
const currentUserExpr = "CAST(SESSION_CONTEXT(N'" + userKey + "') AS NVARCHAR(256))"

// CurrentUser is the user named for the current transaction, or NULL.
func (*Dialect) CurrentUser() schema.QueryAppender {
	return schema.Safe(currentUserExpr)
}

// CreateNamespaceSQL creates the schema if it does not exist. CREATE SCHEMA
// must be alone in its batch, so it runs through EXEC.
func (*Dialect) CreateNamespaceSQL(namespace string) ([]string, error) {
	if err := validIdents(namespace); err != nil {
		return nil, err
	}
	return []string{"IF SCHEMA_ID(N'" + namespace + "') IS NULL EXEC(N'CREATE SCHEMA " + quoteIdent(namespace) + "')"}, nil
}

// DeleteWindowSQL deletes the rows of table whose column is within the last
// hours by the server's UTC clock.
func (*Dialect) DeleteWindowSQL(table, column string, hours int) (string, error) {
	if err := validIdents(table, column); err != nil {
		return "", err
	}
	return "DELETE FROM " + quoteIdent(table) + " WHERE " + lookback(column, hours), nil
}

// PurgeBatchSQL deletes up to batch rows of table whose column is older than
// the one bound parameter (@p1: the facade runs it through database/sql,
// not Bun). The cutoff arrives in UTC and is compared as a DATETIME2(6).
func (*Dialect) PurgeBatchSQL(table, column string, batch int) (string, error) {
	if err := validIdents(table, column); err != nil {
		return "", err
	}
	if batch <= 0 {
		return "", fmt.Errorf("%w: purge batch size %d is not positive", storage.ErrInvalidConfig, batch)
	}
	return fmt.Sprintf("DELETE TOP (%d) FROM %s WHERE %s < CAST(@p1 AS DATETIME2(6))",
		batch, quoteIdent(table), quoteIdent(column)), nil
}
