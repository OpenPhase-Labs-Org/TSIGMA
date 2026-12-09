// Package postgres is the PostgreSQL engine of the storage facade. It is the
// only package that imports the pgx driver and Bun's pgdialect, and the only
// place PostgreSQL-specific SQL is written. PostgreSQL with and without
// TimescaleDB is one engine; TimescaleDB is a capability detected at Open.
//
// Binaries blank-import it to ship the engine:
//
//	import _ "github.com/OpenPhase-Labs-Org/tsigma/internal/storage/postgres"
package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// userSetting is the custom setting that carries the transaction user. It
// is set transaction-locally by SetUser and read by CurrentUser (and by the
// audit triggers).
const userSetting = "tsigma.user"

func init() {
	storage.Register(storage.Postgres, &Driver{})
}

// Compile-time checks.
var (
	_ storage.Driver      = (*Driver)(nil)
	_ storage.Dialect     = (*Dialect)(nil)
	_ storage.Partitioner = partitioner{}
)

// Driver is the PostgreSQL storage.Driver.
type Driver struct {
	dialect Dialect
}

// Open opens a pgx stdlib pool for cfg. Params are passed as connection
// parameters (sslmode, connect_timeout, application_name, ...).
func (d *Driver) Open(_ context.Context, cfg storage.Config) (*sql.DB, error) {
	cc, err := pgx.ParseConfig(connURL(cfg))
	if err != nil {
		return nil, err
	}
	return stdlib.OpenDB(*cc), nil
}

// connURL renders cfg as a postgres:// URL. net/url escapes every part, so a
// password or parameter value may hold any character.
func connURL(cfg storage.Config) string {
	q := url.Values{}
	for k, v := range cfg.Params {
		q.Set(k, v)
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(cfg.User, cfg.Password),
		Host:     net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		Path:     "/" + cfg.Database,
		RawQuery: q.Encode(),
	}
	return u.String()
}

// BunDialect returns Bun's PostgreSQL dialect.
func (d *Driver) BunDialect() schema.Dialect { return pgdialect.New() }

// Dialect returns the PostgreSQL Dialect.
func (d *Driver) Dialect() storage.Dialect { return &d.dialect }

// Capabilities reports TimescaleDB when the extension is installed in the
// database. Declarative partitioning is native; native compression comes
// with TimescaleDB.
func (d *Driver) Capabilities(ctx context.Context, db *sql.DB) (storage.Capabilities, error) {
	ts, err := hasTimescaleDB(ctx, db)
	if err != nil {
		return storage.Capabilities{}, err
	}
	return storage.Capabilities{TimescaleDB: ts, Partitioning: true, NativeCompression: ts}, nil
}

// hasTimescaleDB reports whether the timescaledb extension is installed in
// the database. It is the one place the extension is detected.
func hasTimescaleDB(ctx context.Context, db *sql.DB) (bool, error) {
	var ts bool
	err := db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'timescaledb')").Scan(&ts)
	if err != nil {
		return false, fmt.Errorf("detect timescaledb: %w", err)
	}
	return ts, nil
}

// SetUser names user for this transaction only (set_config with is_local),
// passing it as a bound parameter.
func (d *Driver) SetUser(ctx context.Context, tx bun.Tx, user string) error {
	if _, err := tx.Tx.ExecContext(ctx, "SELECT set_config('"+userSetting+"', $1, true)", user); err != nil {
		return fmt.Errorf("set %s: %w", userSetting, err)
	}
	return nil
}

// ResetUser clears the user setting on the connection. The setting is
// already transaction-local; the reset is the second guard that a user
// never reaches another transaction.
func (d *Driver) ResetUser(ctx context.Context, conn bun.Conn) error {
	if _, err := conn.Conn.ExecContext(ctx, "RESET "+userSetting); err != nil {
		return fmt.Errorf("reset %s: %w", userSetting, err)
	}
	return nil
}

// BulkInsert is not built yet.
func (d *Driver) BulkInsert(context.Context, bun.Tx, string, []string, [][]any) (int64, error) {
	return 0, fmt.Errorf("%w: postgres bulk insert", storage.ErrUnsupported)
}

// Partitioner returns the PostgreSQL partitioner.
func (d *Driver) Partitioner() storage.Partitioner { return partitioner{} }

// EnableAudit is not built yet.
func (d *Driver) EnableAudit(context.Context, *bun.DB, storage.AuditSpec) error {
	return fmt.Errorf("%w: postgres audit", storage.ErrUnsupported)
}

// EnableTimeSeries is not built yet.
func (d *Driver) EnableTimeSeries(context.Context, *bun.DB, storage.TimeSeriesSpec) error {
	return fmt.Errorf("%w: postgres time series", storage.ErrUnsupported)
}
