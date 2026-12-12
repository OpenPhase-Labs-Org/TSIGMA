package oracle

import (
	"fmt"
	"time"

	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// Dialect is the Oracle storage.Dialect. Every identifier is validated with
// storage.ValidIdentifier before it is double-quoted into SQL, so it keeps
// its exact (lower) case; the only other text placed in SQL is a Go int.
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

// Engine returns storage.Oracle.
func (*Dialect) Engine() storage.Engine { return storage.Oracle }

// Qualify returns table qualified by namespace (a schema user); both must be
// valid identifiers.
func (*Dialect) Qualify(namespace, table string) (schema.QueryAppender, error) {
	if err := validIdents(namespace, table); err != nil {
		return nil, err
	}
	return schema.Safe(quoteIdent(namespace) + "." + quoteIdent(table)), nil
}

// epochOrigin is the Unix epoch as a TIMESTAMP, the origin every bucket is
// aligned to.
const epochOrigin = "TIMESTAMP '1970-01-01 00:00:00'"

// utcNow is the server's clock in UTC, as a plain TIMESTAMP.
const utcNow = "SYS_EXTRACT_UTC(SYSTIMESTAMP)"

// TimeBucket floors column to a multiple of b since the Unix epoch in UTC.
// The interval since the epoch is converted to (fractional) minutes, which
// keeps sub-second instants in the bucket below; every bucket is a whole
// number of minutes.
func (*Dialect) TimeBucket(column string, b storage.Bucket) (schema.QueryAppender, error) {
	if err := validIdents(column); err != nil {
		return nil, err
	}
	if !b.Valid() {
		return nil, fmt.Errorf("%w: bucket %v", storage.ErrUnsupported, b)
	}
	minutes := int64(b.Duration() / time.Minute)
	since := "(" + quoteIdent(column) + " - " + epochOrigin + ")"
	total := fmt.Sprintf("(EXTRACT(DAY FROM %[1]s) * 1440 + EXTRACT(HOUR FROM %[1]s) * 60 + "+
		"EXTRACT(MINUTE FROM %[1]s) + EXTRACT(SECOND FROM %[1]s) / 60)", since)
	return schema.Safe(fmt.Sprintf("(%s + NUMTODSINTERVAL(FLOOR(%s / %d) * %d, 'MINUTE'))",
		epochOrigin, total, minutes, minutes)), nil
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
	return fmt.Sprintf("%s >= %s - NUMTODSINTERVAL(%d, 'HOUR')", quoteIdent(column), utcNow, hours)
}

// currentUserExpr is the SQL expression for the transaction user, or NULL.
// CurrentUser and the audit triggers both read it.
const currentUserExpr = "SYS_CONTEXT('CLIENTCONTEXT', '" + userKey + "')"

// CurrentUser is the user named for the current transaction, or NULL.
func (*Dialect) CurrentUser() schema.QueryAppender {
	return schema.Safe(currentUserExpr)
}

// CreateNamespaceSQL creates the schema user if it does not exist. The user
// has no password (NO AUTHENTICATION): nobody logs in as it. Its default
// tablespace is the database's, with an unlimited quota so tables can be
// created in it. The tablespace name comes from the data dictionary.
func (*Dialect) CreateNamespaceSQL(namespace string) ([]string, error) {
	if err := validIdents(namespace); err != nil {
		return nil, err
	}
	return []string{"DECLARE ts VARCHAR2(128); BEGIN " +
		"SELECT property_value INTO ts FROM database_properties " +
		"WHERE property_name = 'DEFAULT_PERMANENT_TABLESPACE'; " +
		"EXECUTE IMMEDIATE 'CREATE USER IF NOT EXISTS " + quoteIdent(namespace) +
		" NO AUTHENTICATION DEFAULT TABLESPACE \"' || ts || '\" QUOTA UNLIMITED ON \"' || ts || '\"'; " +
		"END;"}, nil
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
// the one bound parameter (:1: the facade runs it through database/sql, not
// Bun). go-ora binds a time.Time as TIMESTAMP WITH TIME ZONE, so the cutoff
// is converted to a UTC TIMESTAMP before it is compared.
func (*Dialect) PurgeBatchSQL(table, column string, batch int) (string, error) {
	if err := validIdents(table, column); err != nil {
		return "", err
	}
	if batch <= 0 {
		return "", fmt.Errorf("%w: purge batch size %d is not positive", storage.ErrInvalidConfig, batch)
	}
	return fmt.Sprintf("DELETE FROM %s WHERE %s < SYS_EXTRACT_UTC(:1) AND ROWNUM <= %d",
		quoteIdent(table), quoteIdent(column), batch), nil
}
