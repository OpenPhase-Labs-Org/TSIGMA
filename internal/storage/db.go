package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/uptrace/bun"
)

// DB is an open database handle: a Bun DB over the engine driver's pool,
// with the engine's Dialect and the capabilities detected at Open.
type DB struct {
	sqldb  *sql.DB
	bun    *bun.DB
	driver Driver
	caps   Capabilities
}

// Open validates cfg, opens the registered engine driver's pool, pings it
// and detects the engine's capabilities once. Port 0 is replaced by the
// engine default before the driver sees the config; an unset pool size or
// connection lifetime is defaulted and logged at Info. No returned error contains the password.
func Open(ctx context.Context, cfg Config) (*DB, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	d, ok := lookup(cfg.Engine)
	if !ok {
		return nil, fmt.Errorf("%w: no driver registered for engine %q", ErrUnsupported, string(cfg.Engine))
	}
	openDefaulted := cfg.MaxOpenConns == 0
	idleDefaulted := cfg.MaxIdleConns == 0
	lifetimeDefaulted := cfg.ConnMaxLifetime == 0
	cfg = cfg.withDefaults()
	if openDefaulted {
		slog.Info("storage: max_open_conns not set; using default", "engine", string(cfg.Engine), "max_open_conns", cfg.MaxOpenConns)
	}
	if idleDefaulted {
		slog.Info("storage: max_idle_conns not set; using default", "engine", string(cfg.Engine), "max_idle_conns", cfg.MaxIdleConns)
	}
	if lifetimeDefaulted {
		slog.Info("storage: conn_max_lifetime not set; using default", "engine", string(cfg.Engine), "conn_max_lifetime", cfg.ConnMaxLifetime)
	}

	sqldb, err := d.Open(ctx, cfg)
	if err != nil {
		return nil, redact(fmt.Errorf("storage: open %s: %w", cfg.Engine, err), cfg.Password)
	}
	applyPool(sqldb, cfg)

	if err := sqldb.PingContext(ctx); err != nil {
		return nil, closeOnError(sqldb, redact(fmt.Errorf("storage: ping %s: %w", cfg.Engine, err), cfg.Password))
	}
	caps, err := d.Capabilities(ctx, sqldb)
	if err != nil {
		return nil, closeOnError(sqldb, redact(fmt.Errorf("storage: detect %s capabilities: %w", cfg.Engine, err), cfg.Password))
	}
	return &DB{
		sqldb:  sqldb,
		bun:    bun.NewDB(sqldb, d.BunDialect()),
		driver: d,
		caps:   caps,
	}, nil
}

// applyPool applies the config's pool settings. Open has already defaulted
// the open and idle sizes and the connection lifetime; a negative
// ConnMaxLifetime leaves the database/sql default.
func applyPool(sqldb *sql.DB, cfg Config) {
	if cfg.MaxOpenConns > 0 {
		sqldb.SetMaxOpenConns(cfg.MaxOpenConns)
	}
	if cfg.MaxIdleConns > 0 {
		sqldb.SetMaxIdleConns(cfg.MaxIdleConns)
	}
	if cfg.ConnMaxLifetime > 0 {
		sqldb.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	}
}

// closeOnError closes a pool Open is abandoning and joins any close error
// to err.
func closeOnError(sqldb *sql.DB, err error) error {
	if cerr := sqldb.Close(); cerr != nil {
		return errors.Join(err, fmt.Errorf("storage: close: %w", cerr))
	}
	return err
}

// redactedError hides a password a driver error may have echoed (in a DSN,
// for example) while keeping the error chain for errors.Is and errors.As.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// redact returns err with every occurrence of password in its text
// replaced by REDACTED.
func redact(err error, password string) error {
	if password == "" || !strings.Contains(err.Error(), password) {
		return err
	}
	return &redactedError{msg: strings.ReplaceAll(err.Error(), password, redacted), err: err}
}

// Bun returns the underlying Bun handle, for building queries.
func (db *DB) Bun() *bun.DB { return db.bun }

// Engine returns the engine in use, as the driver's Dialect reports it.
func (db *DB) Engine() Engine { return db.driver.Dialect().Engine() }

// Dialect returns the engine's dialect.
func (db *DB) Dialect() Dialect { return db.driver.Dialect() }

// Capabilities returns the capabilities detected at Open.
func (db *DB) Capabilities() Capabilities { return db.caps }

// Close closes the connection pool.
func (db *DB) Close() error {
	if err := db.sqldb.Close(); err != nil {
		return fmt.Errorf("storage: close: %w", err)
	}
	return nil
}

// Ping checks that the database answers.
func (db *DB) Ping(ctx context.Context) error {
	if err := db.sqldb.PingContext(ctx); err != nil {
		return fmt.Errorf("storage: ping: %w", err)
	}
	return nil
}

// CreateNamespace creates namespace if it does not exist; running it again
// is not an error. An invalid name returns an error wrapping
// ErrInvalidIdentifier and runs nothing.
func (db *DB) CreateNamespace(ctx context.Context, namespace string) error {
	if err := ValidIdentifier(namespace); err != nil {
		return fmt.Errorf("storage: create namespace: %w", err)
	}
	stmts, err := db.Dialect().CreateNamespaceSQL(namespace)
	if err != nil {
		return fmt.Errorf("storage: create namespace: %w", err)
	}
	if _, err := db.execStatements(ctx, stmts); err != nil {
		return fmt.Errorf("storage: create namespace %s: %w", namespace, err)
	}
	return nil
}

// DeleteWindow deletes the rows of table whose column falls within the last
// hours by the database server's clock, and returns how many it deleted.
// An invalid table or column returns an error wrapping
// ErrInvalidIdentifier and runs nothing.
func (db *DB) DeleteWindow(ctx context.Context, table, column string, hours int) (int64, error) {
	if err := ValidIdentifier(table); err != nil {
		return 0, fmt.Errorf("storage: delete window table: %w", err)
	}
	if err := ValidIdentifier(column); err != nil {
		return 0, fmt.Errorf("storage: delete window column: %w", err)
	}
	query, err := db.Dialect().DeleteWindowSQL(table, column, hours)
	if err != nil {
		return 0, fmt.Errorf("storage: delete window: %w", err)
	}
	n, err := db.execStatements(ctx, []string{query})
	if err != nil {
		return 0, fmt.Errorf("storage: delete window %s: %w", table, err)
	}
	return n, nil
}
