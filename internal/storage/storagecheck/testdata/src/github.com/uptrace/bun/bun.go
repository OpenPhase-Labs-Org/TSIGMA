// Package bun is a test stub of github.com/uptrace/bun with the real signatures.
package bun

import (
	"context"
	"database/sql"

	"github.com/uptrace/bun/schema"
)

// Ident is a quoted SQL identifier.
type Ident string

// Safe is SQL text emitted verbatim.
type Safe = schema.Safe

// Order is a sort direction.
type Order = schema.Order

// IConn is a common interface for *sql.DB, *sql.Conn and *sql.Tx.
type IConn interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// IDB is a common interface for *DB, Conn and Tx.
type IDB interface {
	IConn
	NewSelect() *SelectQuery
	NewInsert() *InsertQuery
	NewRaw(query string, args ...any) *RawQuery
	BeginTx(ctx context.Context, opts *sql.TxOptions) (Tx, error)
	RunInTx(ctx context.Context, opts *sql.TxOptions, f func(ctx context.Context, tx Tx) error) error
}

// DB embeds the raw pool, as the real one does.
type DB struct {
	*sql.DB
}

func (db *DB) NewSelect() *SelectQuery                    { return &SelectQuery{} }
func (db *DB) NewInsert() *InsertQuery                    { return &InsertQuery{} }
func (db *DB) NewRaw(query string, args ...any) *RawQuery { return &RawQuery{} }
func (db *DB) Exec(query string, args ...any) (sql.Result, error) {
	return nil, nil
}
func (db *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return nil, nil
}
func (db *DB) Query(query string, args ...any) (*sql.Rows, error) { return nil, nil }
func (db *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return nil, nil
}
func (db *DB) QueryRow(query string, args ...any) *sql.Row { return nil }
func (db *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return nil
}
func (db *DB) Conn(ctx context.Context) (Conn, error)  { return Conn{}, nil }
func (db *DB) Prepare(query string) (*sql.Stmt, error) { return nil, nil }
func (db *DB) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return nil, nil
}
func (db *DB) Begin() (Tx, error)                                           { return Tx{}, nil }
func (db *DB) BeginTx(ctx context.Context, opts *sql.TxOptions) (Tx, error) { return Tx{}, nil }
func (db *DB) RunInTx(ctx context.Context, opts *sql.TxOptions, f func(ctx context.Context, tx Tx) error) error {
	return nil
}

// Tx embeds the raw transaction, as the real one does.
type Tx struct {
	*sql.Tx
}

func (tx Tx) NewSelect() *SelectQuery                    { return &SelectQuery{} }
func (tx Tx) NewInsert() *InsertQuery                    { return &InsertQuery{} }
func (tx Tx) NewRaw(query string, args ...any) *RawQuery { return &RawQuery{} }
func (tx Tx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return nil, nil
}
func (tx Tx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return nil, nil
}
func (tx Tx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return nil
}
func (tx Tx) BeginTx(ctx context.Context, opts *sql.TxOptions) (Tx, error) { return Tx{}, nil }
func (tx Tx) RunInTx(ctx context.Context, opts *sql.TxOptions, f func(ctx context.Context, tx Tx) error) error {
	return nil
}
func (tx Tx) Commit() error   { return nil }
func (tx Tx) Rollback() error { return nil }

// Conn embeds the raw connection, as the real one does.
type Conn struct {
	*sql.Conn
}

func (c Conn) NewSelect() *SelectQuery { return &SelectQuery{} }
func (c Conn) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return nil, nil
}

// RawQuery is a query from SQL text.
type RawQuery struct{}

func (q *RawQuery) Scan(ctx context.Context, dest ...any) error { return nil }

// SelectQuery builds a SELECT.
type SelectQuery struct{}

func (q *SelectQuery) DB() *DB                                           { return nil }
func (q *SelectQuery) Model(model any) *SelectQuery                      { return q }
func (q *SelectQuery) Table(tables ...string) *SelectQuery               { return q }
func (q *SelectQuery) Column(columns ...string) *SelectQuery             { return q }
func (q *SelectQuery) ColumnExpr(query string, args ...any) *SelectQuery { return q }
func (q *SelectQuery) Where(query string, args ...any) *SelectQuery      { return q }
func (q *SelectQuery) JoinOn(cond string, args ...any) *SelectQuery      { return q }
func (q *SelectQuery) Having(having string, args ...any) *SelectQuery    { return q }
func (q *SelectQuery) OrderBy(colName string, sortDir Order) *SelectQuery {
	return q
}
func (q *SelectQuery) Scan(ctx context.Context, dest ...any) error { return nil }

// InsertQuery builds an INSERT.
type InsertQuery struct{}

func (q *InsertQuery) Model(model any) *InsertQuery          { return q }
func (q *InsertQuery) On(s string, args ...any) *InsertQuery { return q }
func (q *InsertQuery) Value(column, expr string, args ...any) *InsertQuery {
	return q
}
func (q *InsertQuery) Exec(ctx context.Context, dest ...any) (sql.Result, error) {
	return nil, nil
}
