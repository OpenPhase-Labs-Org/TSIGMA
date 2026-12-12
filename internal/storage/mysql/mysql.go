// Package mysql is the MySQL and MariaDB engine of the storage facade. It is
// the only package that imports the go-sql-driver/mysql driver and Bun's
// mysqldialect, and the only place MySQL- and MariaDB-specific SQL is
// written. It registers two engines, storage.MySQL and storage.MariaDB:
// they share the wire protocol and the driver, but they are separate
// configurations (ADR-0012), and Open refuses a server of the other one.
//
// Binaries blank-import it to ship the engines:
//
//	import _ "github.com/OpenPhase-Labs-Org/tsigma/internal/storage/mysql"
package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// userVar is the session user variable that carries the transaction user.
// It is set by SetUser, cleared by ResetUser and read by CurrentUser (and by
// the audit triggers).
const userVar = "@tsigma_user"

// timeZoneParam is the session variable every connection sets to UTC, so
// the server's NOW() and TIMESTAMP conversions agree with the UTC wall
// clocks the facade stores (decision 7), whatever Params says.
const timeZoneParam = "time_zone"

// maxAllowedPacketParam is the driver option naming the largest packet the
// driver sends. Unless Params sets it, the driver reads the server's
// max_allowed_packet at connect.
const maxAllowedPacketParam = "maxAllowedPacket"

func init() {
	storage.Register(storage.MySQL, &Driver{dialect: Dialect{engine: storage.MySQL}})
	storage.Register(storage.MariaDB, &Driver{dialect: Dialect{engine: storage.MariaDB}})
}

// Compile-time checks.
var (
	_ storage.Driver      = (*Driver)(nil)
	_ storage.Dialect     = (*Dialect)(nil)
	_ storage.Partitioner = partitioner{}
	_ schema.Dialect      = (*bunDialect)(nil)
)

// Driver is the MySQL/MariaDB storage.Driver. Its Dialect's engine is the
// configured engine: it fixes the Bun feature set and the server Open
// accepts.
type Driver struct {
	dialect Dialect
}

// Open opens a go-sql-driver pool for cfg and checks that the server is the
// configured engine: a MariaDB server opened as mysql, or a MySQL server
// opened as mariadb, is an error wrapping storage.ErrInvalidConfig. This is
// the only place the server version is read. Params are passed as driver
// options and session variables, except that the session time zone is
// always UTC, times are parsed in UTC and LOAD DATA LOCAL INFILE is never
// allowed.
func (d *Driver) Open(ctx context.Context, cfg storage.Config) (*sql.DB, error) {
	dc, err := driverConfig(cfg)
	if err != nil {
		return nil, err
	}
	connector, err := mysqldrv.NewConnector(dc)
	if err != nil {
		return nil, err
	}
	sqldb := sql.OpenDB(connector)
	if err := d.checkServer(ctx, sqldb); err != nil {
		if cerr := sqldb.Close(); cerr != nil {
			return nil, errors.Join(err, fmt.Errorf("close: %w", cerr))
		}
		return nil, err
	}
	return sqldb, nil
}

// driverConfig renders cfg as a driver Config. Params are parsed as a DSN
// query string, so they may name any driver option (tls, timeout, ...) or
// session variable; net/url escapes every value. The user and password are
// set on the parsed Config, never placed in a DSN string.
func driverConfig(cfg storage.Config) (*mysqldrv.Config, error) {
	q := url.Values{}
	for k, v := range cfg.Params {
		if strings.EqualFold(k, timeZoneParam) {
			continue
		}
		q.Set(k, v)
	}
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dc, err := mysqldrv.ParseDSN("tcp(" + addr + ")/?" + q.Encode())
	if err != nil {
		return nil, fmt.Errorf("%w: params: %v", storage.ErrInvalidConfig, err)
	}
	dc.User = cfg.User
	dc.Passwd = cfg.Password
	dc.DBName = cfg.Database
	dc.ParseTime = true
	dc.Loc = time.UTC
	dc.AllowAllFiles = false
	dc.InterpolateParams = false
	if _, ok := cfg.Params[maxAllowedPacketParam]; !ok {
		dc.MaxAllowedPacket = 0
	}
	if err := dc.Apply(mysqldrv.AddParam(timeZoneParam, "'+00:00'")); err != nil {
		return nil, fmt.Errorf("%w: %v", storage.ErrInvalidConfig, err)
	}
	return dc, nil
}

// serverEngine names the engine a VERSION() string belongs to: MariaDB
// reports itself in it ("12.3.1-MariaDB-..."), MySQL does not.
func serverEngine(version string) storage.Engine {
	if strings.Contains(strings.ToLower(version), "mariadb") {
		return storage.MariaDB
	}
	return storage.MySQL
}

// checkServer reads the server version and fails unless the server is the
// configured engine.
func (d *Driver) checkServer(ctx context.Context, sqldb *sql.DB) error {
	var version string
	if err := sqldb.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
		return fmt.Errorf("read server version: %w", err)
	}
	if got, want := serverEngine(version), d.dialect.engine; got != want {
		return fmt.Errorf("%w: server is %s (version %s), configured engine is %s",
			storage.ErrInvalidConfig, got, version, want)
	}
	return nil
}

// BunDialect returns Bun's MySQL dialect with this engine's feature set and
// corrections (see bundialect.go).
func (d *Driver) BunDialect() schema.Dialect { return newBunDialect(d.dialect.engine) }

// Dialect returns the MySQL or MariaDB Dialect.
func (d *Driver) Dialect() storage.Dialect { return &d.dialect }

// Capabilities reports RANGE COLUMNS partitioning and no TimescaleDB. MySQL
// partitions InnoDB tables natively and has no native columnar
// compression. On MariaDB partitioning is the partition plugin, and native
// compression is the ColumnStore engine; both are read from
// information_schema.
func (d *Driver) Capabilities(ctx context.Context, db *sql.DB) (storage.Capabilities, error) {
	if d.dialect.engine != storage.MariaDB {
		return storage.Capabilities{TimescaleDB: false, Partitioning: true, NativeCompression: false}, nil
	}
	var partitioning, columnstore int64
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM information_schema.PLUGINS WHERE PLUGIN_NAME = ? AND PLUGIN_STATUS = ?",
		"partition", "ACTIVE").Scan(&partitioning); err != nil {
		return storage.Capabilities{}, fmt.Errorf("read partition plugin: %w", err)
	}
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM information_schema.ENGINES WHERE UPPER(ENGINE) = ? AND SUPPORT IN (?, ?)",
		"COLUMNSTORE", "YES", "DEFAULT").Scan(&columnstore); err != nil {
		return storage.Capabilities{}, fmt.Errorf("read ColumnStore engine: %w", err)
	}
	return storage.Capabilities{
		TimescaleDB:       false,
		Partitioning:      partitioning > 0,
		NativeCompression: columnstore > 0,
	}, nil
}

// SetUser names user in a session user variable, passing it as a bound
// parameter. MySQL has no transaction-scoped variable, so ResetUser clears
// it when the transaction's connection is released.
func (d *Driver) SetUser(ctx context.Context, tx bun.Tx, user string) error {
	if _, err := tx.Tx.ExecContext(ctx, "SET "+userVar+" = ?", user); err != nil {
		return fmt.Errorf("set %s: %w", userVar, err)
	}
	return nil
}

// ResetUser sets the user variable back to NULL.
func (d *Driver) ResetUser(ctx context.Context, conn bun.Conn) error {
	if _, err := conn.Conn.ExecContext(ctx, "SET "+userVar+" = NULL"); err != nil {
		return fmt.Errorf("reset %s: %w", userVar, err)
	}
	return nil
}

// Partitioner returns the MySQL/MariaDB partitioner: the RANGE COLUMNS
// partitions of a table on its time column.
func (d *Driver) Partitioner() storage.Partitioner { return partitioner{} }
