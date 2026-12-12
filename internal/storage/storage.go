// Package storage is the engine-neutral database facade built on Bun.
//
// Callers build queries with Bun and compose the fragments a Dialect
// returns; every engine-specific detail (driver, Bun dialect, raw SQL) lives
// in an engine package under internal/storage that registers its Driver in
// init. See ADR-0012 (the six supported database configurations), ADR-0021
// (database access goes through a facade built on Bun) and ADR-0022
// (database drivers are pure Go).
package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/schema"
)

// Engine names a database engine.
type Engine string

// Supported engines.
const (
	Postgres Engine = "postgres"
	MSSQL    Engine = "mssql"
	Oracle   Engine = "oracle"
	MySQL    Engine = "mysql"
	MariaDB  Engine = "mariadb"
)

// Sentinel errors. Every error the facade returns for one of these causes
// wraps the matching sentinel, so callers test with errors.Is.
var (
	ErrInvalidConfig     = errors.New("storage: invalid config")
	ErrUnsupported       = errors.New("storage: unsupported")
	ErrInvalidIdentifier = errors.New("storage: invalid identifier")
	ErrUnavailable       = errors.New("storage: unavailable")
)

// Capabilities are engine features detected once at Open.
type Capabilities struct {
	TimescaleDB, Partitioning, NativeCompression bool
}

// Partition is one time-range partition of a table.
type Partition struct {
	Name       string
	Start, End time.Time
}

// AuditSpec describes an audited table.
type AuditSpec struct {
	Table               string
	KeyColumns, Columns []string
}

// TimeSeriesSpec describes a time-series table.
type TimeSeriesSpec struct {
	Table, TimeColumn    string
	Chunk, CompressAfter time.Duration
	SegmentBy, OrderBy   []string
}

// Dialect builds engine-specific SQL fragments.
type Dialect interface {
	Engine() Engine
	Qualify(namespace, table string) (schema.QueryAppender, error)
	TimeBucket(column string, b Bucket) (schema.QueryAppender, error)
	LookbackPredicate(column string, hours int) (schema.QueryAppender, error)
	CurrentUser() schema.QueryAppender
	CreateNamespaceSQL(namespace string) ([]string, error)
	DeleteWindowSQL(table, column string, hours int) (string, error)
	PurgeBatchSQL(table, column string, batch int) (string, error)
}

// Partitioner manages time-range partitions.
type Partitioner interface {
	List(ctx context.Context, db *bun.DB, table string) ([]Partition, error)
	Ensure(ctx context.Context, db *bun.DB, table string, start time.Time, interval time.Duration) error
	Drop(ctx context.Context, db *bun.DB, table string, p Partition) error
}

// Driver is one engine's implementation of the facade.
type Driver interface {
	Open(ctx context.Context, cfg Config) (*sql.DB, error)
	BunDialect() schema.Dialect
	Dialect() Dialect
	Capabilities(ctx context.Context, db *sql.DB) (Capabilities, error)
	SetUser(ctx context.Context, tx bun.Tx, user string) error
	ResetUser(ctx context.Context, conn bun.Conn) error
	Upsert(ctx context.Context, db bun.IDB, model any, key []string) error
	BulkInsert(ctx context.Context, tx bun.Tx, conn bun.Conn, table string, columns []string, rows [][]any) (int64, error)
	Partitioner() Partitioner
	EnableAudit(ctx context.Context, db *bun.DB, spec AuditSpec) error
	EnableTimeSeries(ctx context.Context, db *bun.DB, spec TimeSeriesSpec) error
}
