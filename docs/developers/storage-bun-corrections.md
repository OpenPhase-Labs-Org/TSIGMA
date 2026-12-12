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

## Oracle (`oracledialect`)

The corrections are methods of the unexported `bunDialect` type in
`internal/storage/oracle/bundialect.go`, which embeds `*oracledialect.Dialect`.

| Correction | Failing query | Fix | Pinned by |
|---|---|---|---|
| `OFFSET ... FETCH` | `NewSelect().Model(&rows).Order("id").Limit(1).Offset(1)` renders `LIMIT 1 OFFSET 1`, which Oracle rejects: `oracledialect` does not declare `feature.OffsetFetch`. | `Features` adds `feature.OffsetFetch`, so Bun renders `OFFSET n ROWS FETCH NEXT m ROWS ONLY`. | `TestOracleCorrectionLimitOffsetUsesOffsetFetch` |
| `time.Time` literal | `NewSelect().Where("ts = ?", t)` (and any insert) renders `TO_TIMESTAMP('...')` from the wall clock of the value's zone rather than UTC, so a non-UTC instant matches nothing and is stored hours off. | `AppendTime` converts to UTC and renders `TIMESTAMP '2006-01-02 15:04:05.000000'`; the zero time stays `NULL`. | `TestOracleCorrectionTimeArgumentIsUTC`, `TestOracleCorrectionTimeRoundTripsUTCMicroseconds` |
| `map[string]any` column type | `NewCreateTable().Model(m)` for a model with a `map[string]any` field creates a `VARCHAR2(255)` column, not the native `JSON` type (decision 10). | `OnTable` maps every map field to `JSON`. `bunDialect` keeps its own `schema.Tables` so Bun calls the corrected `OnTable`. | `TestOracleCorrectionMapColumnIsNativeJSON` |
| `[]byte` literal | `NewInsert().Model(m)` (and any query with a `[]byte` argument) renders the bytes as `0x...` hex, which Oracle rejects (`ORA-00917`, or `ORA-00972` for a long value). | `AppendBytes` renders `HEXTORAW('<HEX>')` with upper-case digits; `nil` stays `NULL`. A literal holds at most 2000 bytes. | `TestOracleCorrectionBytesRenderAsHextoraw`, `TestOracleCorrectionBytesRoundTrip` |

All tests are in `internal/storage/oracle/conformance_test.go` and `bytes_test.go` and run against
Oracle 26ai Free. Not corrected, because nothing in the facade uses it: `feature.InsertOnConflict`
is declared though Oracle has no `ON CONFLICT` (do not use `Ignore()` on Oracle).

## MySQL / MariaDB (`mysqldialect`)

The corrections are methods of the unexported `bunDialect` type in
`internal/storage/mysql/bundialect.go`, which embeds `*mysqldialect.Dialect`. One `bunDialect`
is built per configured engine (`mysql` or `mariadb`).

| Correction | Failing query | Fix | Pinned by |
|---|---|---|---|
| Version sniff in `Init` | `bun.NewDB(sqldb, mysqldialect.New())` runs `SELECT version()` in `Init` to choose the feature set, outside the facade's `Open` (and panics on a nil `*sql.DB`). | `Init` is a no-op; `Open` reads the version once to check the server is the configured engine. | `TestMySQLBunDialectInitDoesNotQueryServer` |
| Feature set | Without the sniff, `mysqldialect` declares only its base features. | `Features` adds the configured engine's set: MySQL 9.7 `CTE`, `WithValues`, `DeleteTableAlias`; MariaDB 12.3 `CreateIndexIfNotExists`, `DeleteReturning`, `InsertReturning`. | `TestMySQLBunDialectFeatureSetFixedByEngine` |
| `time.Time` column type | `NewCreateTable().Model(m)` for a model with a `time.Time` field creates a `DATETIME` column, which keeps whole seconds; a microsecond instant does not round-trip. | `OnTable` maps every field Bun discovered as `TIMESTAMP` to `DATETIME(6)`. `bunDialect` keeps its own `schema.Tables` so Bun calls the corrected `OnTable`. | `TestMySQLCorrectionTimeColumnHasMicroseconds`, `TestMySQLCorrectionTimeRoundTripsUTCMicroseconds` |
| `time.Time` literal | `NewInsert().Model(m)` (and any query with a `time.Time` argument) renders the wall clock of the value's zone rather than UTC, so a non-UTC instant is stored hours off and matches nothing. | `AppendTime` converts to UTC and renders `'2006-01-02 15:04:05.999999'`. | `TestMySQLCorrectionTimeArgumentIsUTC` |
| `map[string]any` column type | `NewCreateTable().Model(m)` for a model with a `map[string]any` field creates a `VARCHAR(255)` column, not the `JSON` type (decision 10); invalid JSON is accepted. | `OnTable` maps every map field to `JSON` (on MariaDB an alias of `LONGTEXT` with a `JSON_VALID` check). | `TestMySQLCorrectionMapColumnIsNativeJSON` |
| String literal with a backslash | `NewInsert().Model(m)` (and any query with a string argument) writes `\` as `\\`, which is right only when `sql_mode` lacks `NO_BACKSLASH_ESCAPES`; with it set, every stored backslash comes back doubled. | `AppendString` writes a string that contains a backslash as `_utf8mb4 X'<HEX>'`, which reads the same in every `sql_mode`; NUL is dropped as before. Other strings are written as `mysqldialect` writes them. | `TestMySQLCorrectionStringWithBackslashRendersAsHex`, `TestMySQLCorrectionStringRoundTripsInBothSQLModes` |

All tests are in `internal/storage/mysql/conformance_test.go` and `strings_test.go` and run
against MySQL 9.7 and MariaDB 12.3. Not corrected, because nothing in the facade uses them: `feature.ValuesRow` is
declared for both engines, so `NewValues` renders `VALUES ROW(...)`, which MariaDB rejects (the
MariaDB upsert uses `NewInsert` instead).
