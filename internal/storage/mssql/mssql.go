// Package mssql is the Microsoft SQL Server engine of the storage facade. It
// is the only package that imports the go-mssqldb driver and Bun's
// mssqldialect, and the only place SQL Server-specific SQL is written.
//
// Binaries blank-import it to ship the engine:
//
//	import _ "github.com/OpenPhase-Labs-Org/tsigma/internal/storage/mssql"
package mssql

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"strconv"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// userKey is the session-context key that carries the transaction user. It
// is set by SetUser, cleared by ResetUser and read by CurrentUser (and by
// the audit triggers).
const userKey = "tsigma.user"

func init() {
	storage.Register(storage.MSSQL, &Driver{})
}

// Compile-time checks.
var (
	_ storage.Driver      = (*Driver)(nil)
	_ storage.Dialect     = (*Dialect)(nil)
	_ storage.Partitioner = partitioner{}
	_ schema.Dialect      = (*bunDialect)(nil)
)

// Driver is the SQL Server storage.Driver.
type Driver struct {
	dialect Dialect
}

// Open opens a go-mssqldb pool for cfg. Params are passed as connection
// parameters (encrypt, TrustServerCertificate, app name, ...).
func (d *Driver) Open(_ context.Context, cfg storage.Config) (*sql.DB, error) {
	connector, err := mssql.NewConnector(connURL(cfg))
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(connector), nil
}

// connURL renders cfg as a sqlserver:// URL with the database as the
// "database" parameter. net/url escapes every part, so a password or
// parameter value may hold any character.
func connURL(cfg storage.Config) string {
	q := url.Values{}
	for k, v := range cfg.Params {
		q.Set(k, v)
	}
	if cfg.Database != "" {
		q.Set("database", cfg.Database)
	}
	u := url.URL{
		Scheme:   "sqlserver",
		User:     url.UserPassword(cfg.User, cfg.Password),
		Host:     net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		RawQuery: q.Encode(),
	}
	return u.String()
}

// BunDialect returns Bun's SQL Server dialect with this engine's
// corrections (see bundialect.go).
func (d *Driver) BunDialect() schema.Dialect { return newBunDialect() }

// Dialect returns the SQL Server Dialect.
func (d *Driver) Dialect() storage.Dialect { return &d.dialect }

// Capabilities reports what SQL Server 2025 has in every edition:
// partition functions and schemes, and columnstore compression. There is no
// TimescaleDB.
func (d *Driver) Capabilities(context.Context, *sql.DB) (storage.Capabilities, error) {
	return storage.Capabilities{TimescaleDB: false, Partitioning: true, NativeCompression: true}, nil
}

// SetUser names user in the session context, passing it as a bound
// parameter. SQL Server has no transaction-scoped setting, so ResetUser
// clears it when the transaction's connection is released.
func (d *Driver) SetUser(ctx context.Context, tx bun.Tx, user string) error {
	if _, err := tx.Tx.ExecContext(ctx, "EXEC sp_set_session_context N'"+userKey+"', @p1", user); err != nil {
		return fmt.Errorf("set %s: %w", userKey, err)
	}
	return nil
}

// ResetUser sets the user in the session context back to NULL.
func (d *Driver) ResetUser(ctx context.Context, conn bun.Conn) error {
	if _, err := conn.Conn.ExecContext(ctx, "EXEC sp_set_session_context N'"+userKey+"', NULL"); err != nil {
		return fmt.Errorf("reset %s: %w", userKey, err)
	}
	return nil
}

// Partitioner returns the SQL Server partitioner: the RANGE RIGHT
// partitions of a table on a partition scheme.
func (d *Driver) Partitioner() storage.Partitioner { return partitioner{} }
