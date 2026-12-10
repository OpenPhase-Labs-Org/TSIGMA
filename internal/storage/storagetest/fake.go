// Package storagetest provides test doubles for package storage: a fake
// storage.Driver over an in-memory database/sql driver, and Swap, which
// registers a driver for the length of one test.
//
// It is a non-test package, imported only by _test.go files.
//
// ASSUMPTIONS:
//   - package storage exports SwapDriver(engine Engine, d Driver) (prev Driver), a test hook that
//     replaces (d != nil) or removes (d == nil) a registration under the registry mutex, without
//     Register's panics, and returns the previous driver (nil when there was none).
//   - Bucket is an integer type, so fmt's %v prints it.
package storagetest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/schema"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
)

// DriverName is the database/sql driver name the in-memory driver is
// registered under.
const DriverName = "storagetest-fake"

var (
	registerOnce sync.Once

	errUseFake          = errors.New("storagetest: open through Fake.Open, not sql.Open")
	errQueryUnsupported = errors.New("storagetest: queries are not supported by the fake driver")
	errUnknownPartition = errors.New("storagetest: unknown partition")
	errBadInterval      = errors.New("storagetest: partition interval must be positive")
)

func registerSQLDriver() {
	registerOnce.Do(func() { sql.Register(DriverName, sqlDriver{}) })
}

// Compile-time checks.
var (
	_ storage.Driver      = (*Fake)(nil)
	_ storage.Dialect     = (*fakeDialect)(nil)
	_ storage.Partitioner = (*fakePartitioner)(nil)

	_ driver.Connector         = (*connector)(nil)
	_ driver.Conn              = (*conn)(nil)
	_ driver.ConnBeginTx       = (*conn)(nil)
	_ driver.ExecerContext     = (*conn)(nil)
	_ driver.QueryerContext    = (*conn)(nil)
	_ driver.Pinger            = (*conn)(nil)
	_ driver.Validator         = (*conn)(nil)
	_ driver.SessionResetter   = (*conn)(nil)
	_ driver.NamedValueChecker = (*conn)(nil)
	_ driver.Tx                = (*tx)(nil)
	_ driver.Stmt              = (*stmt)(nil)
	_ driver.Driver            = sqlDriver{}
)

// Swap registers d under engine for the length of the test and restores
// the previous registration (or its absence) on cleanup. A nil d removes
// the registration, so the engine is unregistered for the test.
func Swap(t testing.TB, engine storage.Engine, d storage.Driver) {
	t.Helper()
	prev := storage.SwapDriver(engine, d)
	t.Cleanup(func() { storage.SwapDriver(engine, prev) })
}

// Stmt is one statement the fake executed, with its arguments.
type Stmt struct {
	Query string
	Args  []any
}

type execRule struct {
	substr string
	err    error
}

// Fake is a storage.Driver over an in-memory database/sql driver. It
// records every executed statement and can be told to fail. It is safe for
// concurrent use.
type Fake struct {
	mu sync.Mutex

	engine     storage.Engine
	caps       storage.Capabilities
	lastConfig storage.Config

	openCalls int
	capCalls  int

	failOpen      error
	failPing      error
	failCaps      error
	failBegin     error
	failCommit    error
	failRollback  error
	failSetUser   error
	failResetUser error
	execRules     []execRule

	rowsAffected []int64
	stmts        []Stmt

	begins         int
	readOnlyBegins int
	committed      int
	rolledBack     int

	connected int
	closed    int
	discarded int

	bulkConnInTx []bool

	dialect     *fakeDialect
	partitioner *fakePartitioner
}

// NewFake returns a Fake whose dialect reports storage.Postgres and whose
// capabilities are all false.
func NewFake() *Fake {
	registerSQLDriver()
	f := &Fake{engine: storage.Postgres}
	f.dialect = &fakeDialect{f: f}
	f.partitioner = &fakePartitioner{parts: map[string][]storage.Partition{}}
	return f
}

// SetEngine sets the engine the fake's Dialect reports.
func (f *Fake) SetEngine(e storage.Engine) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.engine = e
}

// SetCapabilities sets what Capabilities returns.
func (f *Fake) SetCapabilities(c storage.Capabilities) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.caps = c
}

// FailOpen makes Open return err. A nil err clears it.
func (f *Fake) FailOpen(err error) { f.set(&f.failOpen, err) }

// FailPing makes every connection's Ping return err. A nil err clears it.
func (f *Fake) FailPing(err error) { f.set(&f.failPing, err) }

// FailCapabilities makes Capabilities return err. A nil err clears it.
func (f *Fake) FailCapabilities(err error) { f.set(&f.failCaps, err) }

// FailBegin makes beginning a transaction return err. A nil err clears it.
func (f *Fake) FailBegin(err error) { f.set(&f.failBegin, err) }

// FailCommit makes Commit return err. A nil err clears it.
func (f *Fake) FailCommit(err error) { f.set(&f.failCommit, err) }

// FailRollback makes Rollback return err. A nil err clears it.
func (f *Fake) FailRollback(err error) { f.set(&f.failRollback, err) }

// FailSetUser makes SetUser return err. A nil err clears it.
func (f *Fake) FailSetUser(err error) { f.set(&f.failSetUser, err) }

// FailResetUser makes ResetUser return err. A nil err clears it.
func (f *Fake) FailResetUser(err error) { f.set(&f.failResetUser, err) }

func (f *Fake) set(dst *error, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*dst = err
}

// FailExecMatching makes every executed statement whose text contains
// substr return err. The statement is still recorded. A nil err removes
// the rules for substr.
func (f *Fake) FailExecMatching(substr string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		kept := f.execRules[:0]
		for _, r := range f.execRules {
			if r.substr != substr {
				kept = append(kept, r)
			}
		}
		f.execRules = kept
		return
	}
	f.execRules = append(f.execRules, execRule{substr: substr, err: err})
}

// RowsAffected queues the rows-affected values returned by successive
// successful Execs. With the queue empty an Exec affects 0 rows.
func (f *Fake) RowsAffected(n ...int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rowsAffected = append(f.rowsAffected, n...)
}

// Statements returns every executed statement, in order.
func (f *Fake) Statements() []Stmt {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Stmt, len(f.stmts))
	for i, s := range f.stmts {
		out[i] = Stmt{Query: s.Query, Args: append([]any(nil), s.Args...)}
	}
	return out
}

// Committed reports how many transactions committed.
func (f *Fake) Committed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.committed
}

// RolledBack reports how many transactions rolled back.
func (f *Fake) RolledBack() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rolledBack
}

// Begins reports how many transactions began.
func (f *Fake) Begins() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.begins
}

// ReadOnlyBegins reports how many transactions began read-only.
func (f *Fake) ReadOnlyBegins() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.readOnlyBegins
}

// OpenConns reports how many driver connections are open right now.
func (f *Fake) OpenConns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected - f.closed
}

// DiscardedConns reports how many connections database/sql closed while
// they were checked out, that is, without first returning them to the
// pool. A connection marked bad (driver.ErrBadConn, for example from
// (*sql.Conn).Raw) is discarded; closing an idle pooled connection, as
// Close and the idle limit do, is not.
func (f *Fake) DiscardedConns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.discarded
}

// BulkInsertConnInTx reports, one entry per BulkInsert call in call
// order, whether the connection BulkInsert was given had a transaction
// open.
func (f *Fake) BulkInsertConnInTx() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bool(nil), f.bulkConnInTx...)
}

// OpenCalls reports how many times Open was called.
func (f *Fake) OpenCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.openCalls
}

// CapabilitiesCalls reports how many times Capabilities was called.
func (f *Fake) CapabilitiesCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capCalls
}

// LastConfig returns the Config the most recent Open received.
func (f *Fake) LastConfig() storage.Config {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastConfig
}

// run records a statement, applies FailExecMatching and pops the
// rows-affected queue.
func (f *Fake) run(query string, args []any) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stmts = append(f.stmts, Stmt{Query: query, Args: args})
	for _, r := range f.execRules {
		if strings.Contains(query, r.substr) {
			return 0, r.err
		}
	}
	var n int64
	if len(f.rowsAffected) > 0 {
		n = f.rowsAffected[0]
		f.rowsAffected = f.rowsAffected[1:]
	}
	return n, nil
}

func (f *Fake) failure(src *error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *src
}

// Open implements storage.Driver. Each call returns a new *sql.DB over the
// in-memory driver.
func (f *Fake) Open(_ context.Context, cfg storage.Config) (*sql.DB, error) {
	f.mu.Lock()
	f.openCalls++
	f.lastConfig = cfg
	err := f.failOpen
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(&connector{f: f}), nil
}

// BunDialect implements storage.Driver.
func (f *Fake) BunDialect() schema.Dialect { return pgdialect.New() }

// Dialect implements storage.Driver.
func (f *Fake) Dialect() storage.Dialect { return f.dialect }

// Capabilities implements storage.Driver.
func (f *Fake) Capabilities(_ context.Context, _ *sql.DB) (storage.Capabilities, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.capCalls++
	if f.failCaps != nil {
		return storage.Capabilities{}, f.failCaps
	}
	return f.caps, nil
}

// SetUser implements storage.Driver. It records "storagetest: set user"
// with the user as its one argument.
func (f *Fake) SetUser(_ context.Context, _ bun.Tx, user string) error {
	if err := f.failure(&f.failSetUser); err != nil {
		return err
	}
	_, err := f.run("storagetest: set user", []any{user})
	return err
}

// ResetUser implements storage.Driver. It records "storagetest: reset user".
func (f *Fake) ResetUser(_ context.Context, _ bun.Conn) error {
	if err := f.failure(&f.failResetUser); err != nil {
		return err
	}
	_, err := f.run("storagetest: reset user", nil)
	return err
}

// Upsert implements storage.Driver. It records "storagetest: upsert" with
// the model and the key columns as arguments.
func (f *Fake) Upsert(_ context.Context, _ bun.IDB, model any, key []string) error {
	_, err := f.run("storagetest: upsert", []any{model, append([]string(nil), key...)})
	return err
}

// BulkInsert implements storage.Driver. It records
// "storagetest: bulk insert <table>" with the columns and rows as
// arguments and reports len(rows) inserted. It notes whether bc, the
// connection the transaction was begun on, has that transaction open; see
// BulkInsertConnInTx.
func (f *Fake) BulkInsert(_ context.Context, _ bun.Tx, bc bun.Conn, table string, columns []string, rows [][]any) (int64, error) {
	if err := storage.ValidIdentifier(table); err != nil {
		return 0, err
	}
	if err := bc.Raw(func(dc any) error {
		c, ok := dc.(*conn)
		if !ok {
			return fmt.Errorf("storagetest: bulk insert: connection is %T, not the fake's", dc)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.bulkConnInTx = append(f.bulkConnInTx, c.inTx)
		return nil
	}); err != nil {
		return 0, err
	}
	if _, err := f.run("storagetest: bulk insert "+table, []any{append([]string(nil), columns...), rows}); err != nil {
		return 0, err
	}
	return int64(len(rows)), nil
}

// Partitioner implements storage.Driver. It keeps partitions in memory.
func (f *Fake) Partitioner() storage.Partitioner { return f.partitioner }

// EnableAudit implements storage.Driver. It records
// "storagetest: enable audit <table>" with the spec as its argument.
func (f *Fake) EnableAudit(_ context.Context, _ *bun.DB, spec storage.AuditSpec) error {
	if err := storage.ValidIdentifier(spec.Table); err != nil {
		return err
	}
	_, err := f.run("storagetest: enable audit "+spec.Table, []any{spec})
	return err
}

// EnableTimeSeries implements storage.Driver. It records
// "storagetest: enable time series <table>" with the spec as its argument.
func (f *Fake) EnableTimeSeries(_ context.Context, _ *bun.DB, spec storage.TimeSeriesSpec) error {
	if err := storage.ValidIdentifier(spec.Table); err != nil {
		return err
	}
	_, err := f.run("storagetest: enable time series "+spec.Table, []any{spec})
	return err
}

// fakeDialect is the Fake's storage.Dialect. Identifiers are validated with
// storage.ValidIdentifier and double-quoted.
type fakeDialect struct {
	f *Fake
}

func quoteIdent(s string) string { return `"` + s + `"` }

func validIdents(names ...string) error {
	for _, n := range names {
		if err := storage.ValidIdentifier(n); err != nil {
			return err
		}
	}
	return nil
}

func (d *fakeDialect) Engine() storage.Engine {
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	return d.f.engine
}

func (d *fakeDialect) Qualify(namespace, table string) (schema.QueryAppender, error) {
	if err := validIdents(table); err != nil {
		return nil, err
	}
	if namespace == "" {
		return schema.Safe(quoteIdent(table)), nil
	}
	if err := validIdents(namespace); err != nil {
		return nil, err
	}
	return schema.Safe(quoteIdent(namespace) + "." + quoteIdent(table)), nil
}

func (d *fakeDialect) TimeBucket(column string, b storage.Bucket) (schema.QueryAppender, error) {
	if err := validIdents(column); err != nil {
		return nil, err
	}
	if !b.Valid() {
		return nil, fmt.Errorf("%w: bucket %v", storage.ErrUnsupported, b)
	}
	secs := int64(b.Duration() / time.Second)
	return schema.Safe(fmt.Sprintf("storagetest_bucket(%s, %d)", quoteIdent(column), secs)), nil
}

func (d *fakeDialect) LookbackPredicate(column string, hours int) (schema.QueryAppender, error) {
	if err := validIdents(column); err != nil {
		return nil, err
	}
	return schema.Safe(fmt.Sprintf("%s >= storagetest_now() - %d", quoteIdent(column), hours)), nil
}

func (d *fakeDialect) CurrentUser() schema.QueryAppender {
	return schema.Safe("storagetest_current_user()")
}

func (d *fakeDialect) CreateNamespaceSQL(namespace string) ([]string, error) {
	if err := validIdents(namespace); err != nil {
		return nil, err
	}
	return []string{"CREATE SCHEMA IF NOT EXISTS " + quoteIdent(namespace)}, nil
}

func (d *fakeDialect) DeleteWindowSQL(table, column string, hours int) (string, error) {
	if err := validIdents(table, column); err != nil {
		return "", err
	}
	return fmt.Sprintf("DELETE FROM %s WHERE %s >= storagetest_now() - %d",
		quoteIdent(table), quoteIdent(column), hours), nil
}

func (d *fakeDialect) PurgeBatchSQL(table, column string, batch int) (string, error) {
	if err := validIdents(table, column); err != nil {
		return "", err
	}
	return fmt.Sprintf("DELETE FROM %s WHERE %s < ? LIMIT %d",
		quoteIdent(table), quoteIdent(column), batch), nil
}

// fakePartitioner keeps partitions per table in memory.
type fakePartitioner struct {
	mu    sync.Mutex
	parts map[string][]storage.Partition
}

func (p *fakePartitioner) List(_ context.Context, _ *bun.DB, table string) ([]storage.Partition, error) {
	if err := validIdents(table); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]storage.Partition(nil), p.parts[table]...), nil
}

func (p *fakePartitioner) Ensure(_ context.Context, _ *bun.DB, table string, start time.Time, interval time.Duration) error {
	if err := validIdents(table); err != nil {
		return err
	}
	if interval <= 0 {
		return errBadInterval
	}
	start = start.UTC()
	name := table + "_" + start.Format("20060102T150405")
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, existing := range p.parts[table] {
		if existing.Name == name {
			return nil
		}
	}
	p.parts[table] = append(p.parts[table], storage.Partition{Name: name, Start: start, End: start.Add(interval)})
	return nil
}

func (p *fakePartitioner) Drop(_ context.Context, _ *bun.DB, table string, part storage.Partition) error {
	if err := validIdents(table); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	list := p.parts[table]
	for i, existing := range list {
		if existing.Name == part.Name {
			p.parts[table] = append(list[:i:i], list[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("%w: %s", errUnknownPartition, part.Name)
}

// sqlDriver is the database/sql driver registered as DriverName. Fakes
// open through a per-Fake connector instead of a DSN.
type sqlDriver struct{}

func (sqlDriver) Open(string) (driver.Conn, error) { return nil, errUseFake }

type connector struct {
	f *Fake
}

func (c *connector) Connect(context.Context) (driver.Conn, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.connected++
	return &conn{f: c.f}, nil
}

func (c *connector) Driver() driver.Driver { return sqlDriver{} }

// conn is one in-memory connection. Its fields are guarded by f.mu.
type conn struct {
	f      *Fake
	pooled bool
	closed bool
	inTx   bool
}

func (c *conn) markUsed() {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.pooled = false
}

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return &stmt{c: c, query: query}, nil
}

func (c *conn) Close() error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	c.f.closed++
	if !c.pooled {
		c.f.discarded++
	}
	return nil
}

func (c *conn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *conn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.pooled = false
	if c.f.failBegin != nil {
		return nil, c.f.failBegin
	}
	c.f.begins++
	if opts.ReadOnly {
		c.f.readOnlyBegins++
	}
	c.inTx = true
	return &tx{f: c.f, c: c}, nil
}

func (c *conn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.markUsed()
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	n, err := c.f.run(query, vals)
	if err != nil {
		return nil, err
	}
	return driver.RowsAffected(n), nil
}

func (c *conn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	c.markUsed()
	return nil, errQueryUnsupported
}

func (c *conn) Ping(context.Context) error {
	return c.f.failure(&c.f.failPing)
}

// IsValid is called by database/sql only when it returns the connection to
// the pool, so it marks the connection pooled.
func (c *conn) IsValid() bool {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.pooled = true
	return !c.closed
}

// ResetSession is called by database/sql when it takes a pooled
// connection out again.
func (c *conn) ResetSession(context.Context) error {
	c.markUsed()
	return nil
}

// CheckNamedValue accepts every argument unchanged, so Statements records
// what the caller bound.
func (c *conn) CheckNamedValue(*driver.NamedValue) error { return nil }

type tx struct {
	f *Fake
	c *conn
}

func (t *tx) Commit() error {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.c.inTx = false
	if t.f.failCommit != nil {
		return t.f.failCommit
	}
	t.f.committed++
	return nil
}

func (t *tx) Rollback() error {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.c.inTx = false
	if t.f.failRollback != nil {
		return t.f.failRollback
	}
	t.f.rolledBack++
	return nil
}

type stmt struct {
	c     *conn
	query string
}

func (s *stmt) Close() error  { return nil }
func (s *stmt) NumInput() int { return -1 }

func (s *stmt) Exec(args []driver.Value) (driver.Result, error) {
	s.c.markUsed()
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a
	}
	n, err := s.c.f.run(s.query, vals)
	if err != nil {
		return nil, err
	}
	return driver.RowsAffected(n), nil
}

func (s *stmt) Query([]driver.Value) (driver.Rows, error) {
	s.c.markUsed()
	return nil, errQueryUnsupported
}
