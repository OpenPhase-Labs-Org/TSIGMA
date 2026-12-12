// Package oracle is the Oracle engine of the storage facade. It is the only
// package that imports the go-ora driver and Bun's oracledialect, and the
// only place Oracle-specific SQL is written.
//
// Binaries blank-import it to ship the engine:
//
//	import _ "github.com/OpenPhase-Labs-Org/tsigma/internal/storage/oracle"
package oracle

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	go_ora "github.com/sijms/go-ora/v2"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// userKey is the CLIENTCONTEXT attribute that carries the transaction user.
// It is set by SetUser, cleared by ResetUser and read by CurrentUser (and
// by the audit triggers).
const userKey = "TSIGMA_USER"

// serverLocation is the go-ora connection option naming the zone a plain
// TIMESTAMP is read in. Every instant is stored as a UTC wall clock
// (decision 7), so it is always UTC, whatever the server's own zone.
const serverLocation = "SERVER LOCATION"

func init() {
	storage.Register(storage.Oracle, &Driver{})
}

// Compile-time checks.
var (
	_ storage.Driver      = (*Driver)(nil)
	_ storage.Dialect     = (*Dialect)(nil)
	_ storage.Partitioner = partitioner{}
	_ schema.Dialect      = (*bunDialect)(nil)
)

// Driver is the Oracle storage.Driver.
type Driver struct {
	dialect Dialect
}

// Open opens a go-ora pool for cfg; Database is the service name. Params are
// passed as go-ora URL options, except that plain TIMESTAMP values are
// always read as UTC.
func (d *Driver) Open(_ context.Context, cfg storage.Config) (*sql.DB, error) {
	return sql.OpenDB(go_ora.NewConnector(connURL(cfg))), nil
}

// connURL renders cfg as an oracle:// URL. go-ora's BuildUrl escapes the
// user, password, service and option values, so they may hold any
// character.
func connURL(cfg storage.Config) string {
	opts := make(map[string]string, len(cfg.Params)+1)
	for k, v := range cfg.Params {
		if strings.EqualFold(k, serverLocation) {
			continue
		}
		opts[k] = v
	}
	opts[serverLocation] = "UTC"
	return go_ora.BuildUrl(cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password, opts)
}

// BunDialect returns Bun's Oracle dialect with this engine's corrections
// (see bundialect.go).
func (d *Driver) BunDialect() schema.Dialect { return newBunDialect() }

// Dialect returns the Oracle Dialect.
func (d *Driver) Dialect() storage.Dialect { return &d.dialect }

// Capabilities reads the Partitioning option from v$option. Oracle has no
// TimescaleDB, and its native compression (Advanced Compression) is not
// used by the facade.
func (d *Driver) Capabilities(ctx context.Context, db *sql.DB) (storage.Capabilities, error) {
	var value string
	if err := db.QueryRowContext(ctx,
		"SELECT value FROM v$option WHERE parameter = :1", "Partitioning").Scan(&value); err != nil {
		return storage.Capabilities{}, fmt.Errorf("read v$option Partitioning: %w", err)
	}
	return storage.Capabilities{
		TimescaleDB:       false,
		Partitioning:      strings.EqualFold(strings.TrimSpace(value), "TRUE"),
		NativeCompression: false,
	}, nil
}

// SetUser names user in the session's CLIENTCONTEXT, passing it as a bound
// parameter. The context is session-scoped, not transaction-scoped, so
// ResetUser clears it when the transaction's connection is released.
func (d *Driver) SetUser(ctx context.Context, tx bun.Tx, user string) error {
	if _, err := tx.Tx.ExecContext(ctx,
		"BEGIN DBMS_SESSION.SET_CONTEXT('CLIENTCONTEXT', '"+userKey+"', :1); END;", user); err != nil {
		return fmt.Errorf("set %s: %w", userKey, err)
	}
	return nil
}

// ResetUser clears the user from the session's CLIENTCONTEXT.
func (d *Driver) ResetUser(ctx context.Context, conn bun.Conn) error {
	if _, err := conn.Conn.ExecContext(ctx,
		"BEGIN DBMS_SESSION.CLEAR_CONTEXT('CLIENTCONTEXT', NULL, '"+userKey+"'); END;"); err != nil {
		return fmt.Errorf("reset %s: %w", userKey, err)
	}
	return nil
}

// Partitioner returns the Oracle partitioner: the partitions of an
// interval-partitioned table.
func (d *Driver) Partitioner() storage.Partitioner { return partitioner{} }
