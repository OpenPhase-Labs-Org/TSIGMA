---
status: proposed
date: 2026-12-08
decision-makers: jim@openphase-labs.com
---

# Database drivers are pure Go, so TSIGMA builds and runs without cgo or a database vendor's client libraries

## Context and Problem Statement

One build of TSIGMA serves every supported database (ADR-0012), so every driver is
linked into every binary. Some Go database drivers, including the one Oracle
publishes, call the vendor's C client library through cgo. Using one would make every
build need a C toolchain and that vendor's client libraries, and every host that runs
TSIGMA need the client libraries, whether or not the agency uses that database --
or it would force a separate build per database, which ADR-0012 rules out.

## Decision Drivers

* One build serves every supported database (ADR-0012).
* Building TSIGMA needs only the Go toolchain.
* A host that runs TSIGMA needs no database vendor's software installed.
* Every driver works with the standard `database/sql` interface the facade builds on
  (ADR-0021).

## Considered Options

* Pure-Go drivers for every database
* Pure-Go drivers, except the vendor's cgo driver for Oracle
* ODBC for every database

## Decision Outcome

Chosen option: "Pure-Go drivers for every database", because it is the only option
that keeps one build for every configuration without a vendor's client libraries.

* PostgreSQL, with or without TimescaleDB: pgx.
* Microsoft SQL Server: go-mssqldb.
* Oracle: go-ora.
* MySQL and MariaDB: go-sql-driver/mysql.

TSIGMA builds with cgo disabled. A driver that needs cgo is not added.

### Consequences

* Good, because one statically linked binary serves every configuration.
* Good, because building and running TSIGMA needs no database vendor's software or
  licence.
* Good, because every driver plugs into the same facade through `database/sql`.
* Bad, because the Oracle driver is a community project, not Oracle's own, and may
  trail Oracle's features.
* Bad, because an Oracle feature the pure-Go driver lacks is unavailable unless the
  facade provides it another way (ADR-0012), or reported as unavailable.
* Neutral, because GORM is ruled out by its Oracle support, not by its design
  (ADR-0021).

### Confirmation

TSIGMA builds with cgo disabled. Review question: does the change add a database
driver that needs cgo?

## Pros and Cons of the Options

### Pure-Go drivers for every database

* Good, because builds and hosts need nothing beyond Go.
* Bad, because the Oracle driver is not the vendor's.

### Pure-Go drivers, except the vendor's cgo driver for Oracle

* Good, because Oracle access uses the vendor's own client.
* Bad, because every build and every host then needs Oracle's client libraries, or
  Oracle gets its own build.

### ODBC for every database

* Good, because one driver interface reaches every database.
* Bad, because it needs cgo and an ODBC driver manager plus a vendor driver on every
  host.

## More Information

* ADR-0012
* ADR-0021
