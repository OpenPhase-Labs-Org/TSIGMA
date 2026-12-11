# Bun dialect corrections

The storage facade uses Bun as its query layer (ADR-0021). Where a Bun dialect is wrong for an
engine, the correction is made in that engine's package of the facade, pinned by a conformance
test that fails without it, and listed here. Bun is not forked. This list is the record of what
to offer upstream to Bun as pull requests.

Bun version: v1.3.0.

## PostgreSQL (`pgdialect`)

None.

## SQL Server (`mssqldialect`)

The corrections are methods of the unexported `bunDialect` type in
`internal/storage/mssql/bundialect.go`, which embeds `*mssqldialect.Dialect`.

| Correction | Failing query | Fix | Pinned by |
|---|---|---|---|
| `time.Time` column type | `NewCreateTable().Model(m)` for a model with a `time.Time` field creates a `DATETIME` column, which keeps about 3 ms; a microsecond instant does not round-trip. | `OnTable` maps every field Bun discovered as `TIMESTAMP` to `DATETIME2(6)`. `bunDialect` keeps its own `schema.Tables` so Bun calls the corrected `OnTable`. | `TestMSSQLCorrectionTimeColumnIsDatetime2Micro` |
| `time.Time` literal | `NewInsert().Model(m)` (and any query with a `time.Time` argument) renders the instant as `'2006-01-02 15:04:05.999'`: milliseconds only, and the wall clock of the value's zone rather than UTC, so a non-UTC instant is stored hours off. | `AppendTime` converts to UTC and renders `'2006-01-02 15:04:05.999999'`. | `TestMSSQLCorrectionTimeRoundTripsUTCMicroseconds` |

Both tests are in `internal/storage/mssql/conformance_test.go` and run against SQL Server 2025.
