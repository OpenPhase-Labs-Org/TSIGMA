package mysql

import (
	"fmt"
	"time"

	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// Dialect is the MySQL/MariaDB storage.Dialect. Every identifier is
// validated with storage.ValidIdentifier before it is backtick-quoted into
// SQL; the only other text placed in SQL is a Go int.
type Dialect struct {
	engine storage.Engine
}

func quoteIdent(s string) string { return "`" + s + "`" }

func validIdents(names ...string) error {
	for _, n := range names {
		if err := storage.ValidIdentifier(n); err != nil {
			return err
		}
	}
	return nil
}

// Engine returns the configured engine, storage.MySQL or storage.MariaDB.
func (d *Dialect) Engine() storage.Engine { return d.engine }

// Qualify returns table qualified by namespace (a database); both must be
// valid identifiers.
func (*Dialect) Qualify(namespace, table string) (schema.QueryAppender, error) {
	if err := validIdents(namespace, table); err != nil {
		return nil, err
	}
	return schema.Safe(quoteIdent(namespace) + "." + quoteIdent(table)), nil
}

// epochOrigin is the Unix epoch as a DATETIME(6), the origin every bucket
// is aligned to.
const epochOrigin = "CAST('1970-01-01 00:00:00' AS DATETIME(6))"

// TimeBucket floors column to a multiple of b since the Unix epoch in UTC.
// The offset from the epoch is counted in microseconds and floored with
// integer arithmetic (MOD keeps the dividend's sign, so the remainder is
// made non-negative first), which is exact for instants before the epoch
// too. The column holds a UTC wall clock, so no time zone is involved.
func (*Dialect) TimeBucket(column string, b storage.Bucket) (schema.QueryAppender, error) {
	if err := validIdents(column); err != nil {
		return nil, err
	}
	if !b.Valid() {
		return nil, fmt.Errorf("%w: bucket %v", storage.ErrUnsupported, b)
	}
	step := int64(b.Duration() / time.Microsecond)
	diff := "TIMESTAMPDIFF(MICROSECOND, " + epochOrigin + ", " + quoteIdent(column) + ")"
	return schema.Safe(fmt.Sprintf("DATE_ADD(%s, INTERVAL (%s - MOD(MOD(%s, %d) + %d, %d)) MICROSECOND)",
		epochOrigin, diff, diff, step, step, step)), nil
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
	return fmt.Sprintf("%s >= DATE_SUB(UTC_TIMESTAMP(6), INTERVAL %d HOUR)", quoteIdent(column), hours)
}

// CurrentUser is the user named for the current transaction, or NULL.
func (*Dialect) CurrentUser() schema.QueryAppender {
	return schema.Safe(userVar)
}

// CreateNamespaceSQL creates the database if it does not exist.
func (*Dialect) CreateNamespaceSQL(namespace string) ([]string, error) {
	if err := validIdents(namespace); err != nil {
		return nil, err
	}
	return []string{"CREATE DATABASE IF NOT EXISTS " + quoteIdent(namespace)}, nil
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
// the one bound parameter (?: the facade runs it through database/sql, not
// Bun). The cutoff arrives in UTC, which the driver sends as is.
func (*Dialect) PurgeBatchSQL(table, column string, batch int) (string, error) {
	if err := validIdents(table, column); err != nil {
		return "", err
	}
	if batch <= 0 {
		return "", fmt.Errorf("%w: purge batch size %d is not positive", storage.ErrInvalidConfig, batch)
	}
	return fmt.Sprintf("DELETE FROM %s WHERE %s < ? LIMIT %d", quoteIdent(table), quoteIdent(column), batch), nil
}
