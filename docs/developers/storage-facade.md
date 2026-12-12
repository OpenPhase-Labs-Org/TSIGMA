# Using the storage facade

Every database access in TSIGMA goes through the storage facade in `internal/storage`
([ADR-0021](adr/0021-database-access-goes-through-a-facade-built-on-bun.md)). This guide
is for developers writing code that reads or writes the database. It covers opening a
connection, writing models and queries, transactions, the operations the facade adds on
top of Bun, and testing.

The same code runs unchanged on all six supported configurations
([ADR-0012](adr/0012-six-supported-database-configurations.md)): PostgreSQL 18 with and
without TimescaleDB, SQL Server 2025, Oracle 26ai, MySQL 9.7 and MariaDB 12.3. Code above
the facade never branches on the database.

## The rules

These are enforced by the `storagecheck` analyzer. It runs in the test suite
(`TestModuleHasNoFacadeBypass`), so `go test ./...` fails on any violation outside
`internal/storage`. It has no allowlist and honours no suppression comment.

| Rule | What it rejects outside the facade |
|---|---|
| `import` | importing `database/sql`, a database driver, or a Bun dialect or driver |
| `rawpool` | using anything declared in `database/sql`, including the pool Bun exposes through embedding |
| `rawexec` | `NewRaw`, `Exec`, `Query`, `QueryRow`, `Prepare`, `Conn`, `Begin`, `RunInTx` and their `...Context` forms on a Bun `DB`, `Tx`, `Conn`, `IDB` or `IConn` |
| `querytext` | passing a string that is not a compile-time constant where Bun expects query text |
| `safetext` | converting non-constant text to `bun.Safe` or `schema.Safe` |

So:

- Build every query with Bun's builders (`NewSelect`, `NewInsert`, `NewUpdate`,
  `NewDelete`, `NewCreateTable`, ...).
- Query text is always a constant. Values go in as arguments, names as `bun.Ident`.
- Never format SQL with `fmt.Sprintf` or string concatenation.

If you need something the facade does not offer, add a method to the facade. Don't work
around it. See [Adding to the facade](#adding-to-the-facade).

## Opening a database

```go
import "github.com/OpenPhase-Labs-Org/tsigma/internal/storage"
import _ "github.com/OpenPhase-Labs-Org/tsigma/internal/storage/postgres" // registers the engine

db, err := storage.Open(ctx, storage.Config{
	Engine:   storage.Postgres,
	Host:     "db.example.org",
	User:     "core_owner",
	Password: password,
	Database: "tsigma",
	Params:   map[string]string{"sslmode": "verify-full"},
})
if err != nil {
	return fmt.Errorf("open database: %w", err)
}
defer db.Close()
```

An engine package registers itself in `init`, so the binary imports the engine packages
it supports for their side effect: `postgres`, `mssql`, `oracle` and `mysql` (the last
registers both `mysql` and `mariadb`). Only `main` packages do this.

`Open` validates the config, opens the pool, pings the server and detects capabilities
once. It never returns an error containing the password, and `Config` redacts the
password when it is printed or logged.

| Field | Meaning |
|---|---|
| `Engine` | `storage.Postgres`, `MSSQL`, `Oracle`, `MySQL` or `MariaDB` (TimescaleDB is detected, not configured) |
| `Host`, `Port` | Server address. `Port` 0 means the engine's default port (5432, 1433, 1521, 3306) |
| `User`, `Password` | The owner's login |
| `Database` | The database; for Oracle, the service name (a PDB such as `FREEPDB1`) |
| `Namespace` | The owner's namespace; validated and logged |
| `MaxOpenConns` | Pool size. 0 means 10, logged at Info |
| `MaxIdleConns` | Idle connections kept. 0 means the effective `MaxOpenConns`, logged at Info |
| `ConnMaxLifetime` | Connection recycling. 0 means 30 minutes, logged at Info; negative means never |
| `Params` | Driver options passed through: TLS, timeouts and the like |

The facade owns the pool. Open one `*storage.DB` per owner per process and share it. A
`DB` is safe for concurrent use. Don't open one per request.

The owner's namespace is reached through the login's default schema or database, which
the DBA sets up ([database setup](../deployment/database-setup.md)). An unqualified
table name therefore lands in the owner's namespace. To name a table in a namespace
explicitly, use `db.Dialect().Qualify(namespace, table)`.

## Models

Tables are Bun models. A model carries **no database-specific column type**: the engine's
dialect chooses it.

```go
type DetectorEvent struct {
	bun.BaseModel `bun:"table:detector_events"`

	ID       int64          `bun:"id,pk"`
	TS       time.Time      `bun:"ts,notnull"`
	SignalID string         `bun:"signal_id,notnull"`
	Code     int64          `bun:"code,notnull"`
	Meta     map[string]any `bun:"meta"`
}
```

What each Go type becomes, and what to rely on:

| Go type | Stored as | Notes |
|---|---|---|
| `time.Time` | a timestamp with microseconds, in UTC | Pass any zone; the facade writes UTC. Read values back in UTC. Precision beyond microseconds is dropped |
| `map[string]any` | the engine's native JSON type | On MariaDB, `LONGTEXT` with a `JSON_VALID` check |
| `[]byte` | the engine's binary type | On Oracle, a value written through a query is limited to 2000 bytes |
| `string` | the engine's string type | Don't rely on telling `""` from `NULL`: Oracle stores an empty string as `NULL` |
| `int64`, `bool`, `float64` | integer, boolean or number | |

Column names are lower case with underscores. On Oracle every name the facade or Bun
writes is quoted, so `signal_id` stays `signal_id`.

## Queries

```go
var rows []DetectorEvent
err := db.Bun().NewSelect().
	Model(&rows).
	Where("? = ?", bun.Ident("signal_id"), signalID).
	Where("? >= ?", bun.Ident("ts"), from).
	Order("ts").
	Limit(1000).
	Scan(ctx)
```

- Write names with `bun.Ident`, even where a bare name would work on PostgreSQL. Oracle
  folds unquoted names to upper case and would not find the column.
- Write `? (ts)`, not `?(ts)`. Bun reads `?(` as a named placeholder.
- Group by the expression, not by its alias: SQL Server and Oracle do not accept an
  alias in `GROUP BY`. Quote aliases with `bun.Ident` too.
- Paging with `Limit` and `Offset` works on every engine when the query has an `Order`;
  SQL Server requires one, and the facade renders Oracle's `OFFSET ... FETCH`.

### Engine-neutral fragments

`db.Dialect()` (or `tx.Dialect()`) builds the fragments that are written differently on
each engine. Each returns a value you pass to Bun as an argument.

| Method | Returns |
|---|---|
| `Qualify(namespace, table)` | a table name in a namespace, for `TableExpr` or `ModelTableExpr` |
| `TimeBucket(column, bucket)` | `column` floored to a bucket of 1, 5, 15 or 30 minutes, 1 hour or 1 day, aligned to the Unix epoch in UTC |
| `LookbackPredicate(column, hours)` | a condition true for rows within the last `hours` by the **database server's** clock |
| `CurrentUser()` | the application user named for the current transaction (see [Transactions](#transactions)) |

```go
bucket, err := db.Dialect().TimeBucket("ts", storage.FifteenMinutes)
if err != nil {
	return err
}
err = db.Bun().NewSelect().
	TableExpr("?", bun.Ident("detector_events")).
	ColumnExpr("? AS ?", bucket, bun.Ident("bucket")).
	ColumnExpr("COUNT(*) AS ?", bun.Ident("n")).
	Where("? = ?", bun.Ident("signal_id"), signalID).
	GroupExpr("?", bucket).
	Scan(ctx, &counts)
```

Every name these methods take is checked with `storage.ValidIdentifier`: a letter or
underscore, then letters, digits or underscores, at most 63 bytes. A bad name returns an
error wrapping `storage.ErrInvalidIdentifier` and nothing runs.

## Transactions

```go
err := db.InTx(ctx, storage.TxOptions{User: userName}, func(tx *storage.Tx) error {
	if _, err := tx.Bun().NewUpdate().Model(&signal).WherePK().Exec(ctx); err != nil {
		return fmt.Errorf("update signal: %w", err)
	}
	return tx.Upsert(ctx, &detectors, "signal_id", "channel")
})
```

`InTx` runs the function in one transaction on a dedicated connection:

- `nil` commits. An error rolls back and is returned; a rollback error is joined to it.
- A panic rolls back and is re-raised. So is `runtime.Goexit`, which is what
  `t.Fatal` calls, so a failing test never leaves a transaction open.
- The connection always goes back to the pool.
- Build every query in the function on `tx.Bun()`, not `db.Bun()`. A query on `db.Bun()`
  runs outside the transaction, on another connection.

`TxOptions`:

- `User` names the application user (the person or service making the change) for this
  transaction only. The audit triggers record it, and `Dialect().CurrentUser()` reads it.
  It is cleared when the transaction ends, so it never leaks to the next user of the
  connection. A connection that fails to clear it is discarded.
- `ReadOnly` starts a read-only transaction.

### Upsert

`tx.Upsert(ctx, model, key...)` writes one model or a slice of them. A row whose key
columns match no existing row is inserted. An existing row has every non-key column
updated. `key` names the conflict columns by their SQL names, and the table needs a
primary key or unique constraint on exactly those columns. MySQL and MariaDB detect a
collision on any of the table's unique keys, not only the one named, so a table you upsert
into should have no other unique key that rows could collide on.

### Bulk insert

```go
n, err := tx.BulkInsert(ctx, "detector_events",
	[]string{"id", "ts", "signal_id", "code"},
	[][]any{{int64(1), ts, "sig-1", int64(82)}, ...})
```

`BulkInsert` loads many rows inside the transaction with each engine's fastest bound-
parameter path: `COPY` on PostgreSQL, bulk copy on SQL Server, array binding on Oracle,
and multi-row `INSERT` batches sized to `max_allowed_packet` on MySQL and MariaDB. Every
value is a bound parameter. One failing row fails the call, and the transaction rolls
back as a whole.

## Operations

These are methods on `*storage.DB`. Each validates its names first and changes nothing
when one is invalid.

| Method | Use |
|---|---|
| `EnsurePartition(ctx, table, start, interval)` | Make sure `table` has a partition for `[start, start+interval)` in UTC. Does nothing if it exists |
| `ListPartitions(ctx, table)` | The table's time-range partitions, oldest first |
| `DropPartition(ctx, table, p)` | Drop partition `p` and every row in it ([ADR-0013](adr/0013-retention-drops-partitions-and-deletes-in-batches-without-them.md)) |
| `Purge(ctx, PurgeOptions{...})` | Delete rows older than a cutoff in batches, one transaction per batch, with optional pauses. Default batch 100000. For tables without partitions |
| `DeleteWindow(ctx, table, column, hours)` | Delete rows within the last `hours` by the server's clock |
| `EnableAudit(ctx, AuditSpec{...})` | Create `<table>_audit` and triggers recording every insert, update and delete with the transaction's user, old and new values. Safe to run again |
| `EnableTimeSeries(ctx, TimeSeriesSpec{...})` | Make a table a TimescaleDB hypertable with compression. Safe to run again |
| `CreateNamespace(ctx, name)` | Create a namespace. Needs admin rights, so it is for setup tooling and tests, not for an owner at run time |

`db.Capabilities()` reports what the server offers, detected once at `Open`:

| Capability | True on |
|---|---|
| `TimescaleDB` | PostgreSQL with the `timescaledb` extension installed in the database |
| `Partitioning` | PostgreSQL, SQL Server, MySQL; Oracle with the Partitioning option; MariaDB with the `partition` plugin active |
| `NativeCompression` | TimescaleDB; SQL Server; MariaDB with ColumnStore |

An operation the server cannot do returns an error wrapping `storage.ErrUnavailable`.
Check capabilities when TSIGMA is configured, and choose the path then: for example,
drop partitions where `Partitioning` is true and `Purge` where it is not. Never fail at
query time ([ADR-0012](adr/0012-six-supported-database-configurations.md)).

### Errors

Every facade error for these causes wraps a sentinel; test with `errors.Is`.

| Sentinel | Cause |
|---|---|
| `storage.ErrInvalidConfig` | a `Config` that fails `Validate`, or a server of the wrong engine |
| `storage.ErrInvalidIdentifier` | a table, column or namespace name that is not a safe identifier |
| `storage.ErrUnavailable` | an operation the engine or server does not offer |
| `storage.ErrUnsupported` | a value the facade does not handle, such as an unknown bucket |

Every error is checked, in tests and in code.

### Current limits

- **No migrations yet.** Nothing tracks schema versions. An owner creates its tables with
  `NewCreateTable().Model(...).IfNotExists()`.
- **No partitioned-table creation yet.** Bun cannot write `PARTITION BY`. A table that
  must be partitioned from the start needs a facade method, which does not exist yet.
  `EnsurePartition` adds partitions to a table that is already partitioned.

## Testing

**Unit tests with a fake.** `storagetest.NewFake()` is an in-memory `storage.Driver`.
It records statements, commits, rollbacks and bulk inserts, and can be made to fail at
open, ping, begin, commit, rollback, setting the user or any statement matching a substring
(`FailOpen`, `FailBegin`, `FailExecMatching`, ...).
Register it for one test with `storagetest.Swap`, which restores the previous driver
when the test ends:

```go
f := storagetest.NewFake()
storagetest.Swap(t, storage.Postgres, f)
db, err := storage.Open(ctx, storage.Config{Engine: storage.Postgres, Host: "h", User: "u", Database: "d"})
```

**Tests against real databases.** Only code inside `internal/storage` does this.

- `containertest.Start(t, engine)` starts a throwaway podman container per engine and
  test binary, and returns its `Config()`. A package's `TestMain` calls
  `containertest.Main(m)`, which removes the containers when the tests finish.
- Containers are named `tsigma-storagetest-<engine>-<random>`. Podman kills and removes
  each after 30 minutes even if the test process dies.
- If a container fails to start, later tests for that engine fail at once instead of
  starting another.
- PostgreSQL tests use `postgres/pgtest`, which runs a local PostgreSQL 18 from the host's
  binaries, with or without TimescaleDB.

**Conformance suites.** `storagetest.RunCore`, `RunQueries` and `RunOps` run the same
behaviour checks against every configuration. Each engine package runs them against its
container.

**Running the tests:**

```sh
go test ./...                                         # everything, starting containers
TSIGMA_SKIP_CONTAINERS=1 go test ./internal/storage/... # skip the container tests
```

The container tests need podman and enough memory for one database at a time. SQL Server
and Oracle each need about 2 GB. Run container-heavy test jobs one after another, not in
parallel.

## Adding to the facade

When code needs something the facade does not offer:

1. Add the method to `storage` (`DB`, `Tx` or `Dialect`), with the engine-specific part on
   `storage.Driver` or `storage.Dialect`.
2. Implement it in **every** engine package: `postgres`, `mssql`, `oracle`, `mysql`.
   Engine packages share no code; each keeps its own helpers.
3. Add it to the conformance suites, so every configuration proves the same behaviour.
4. Raw SQL text is allowed only inside the engine packages. Every name in it goes through
   `bun.Ident` or the engine's quoting, and every value is a bound parameter.

Where a Bun dialect gets something wrong for an engine, correct it in that engine's
`bundialect.go` and pin it with a test that fails without the correction. Then list it in
[storage-bun-corrections.md](storage-bun-corrections.md), so it can be offered to Bun
upstream.
