---
status: proposed
date: 2026-12-08
decision-makers: jim@openphase-labs.com
---

# Database access goes through a storage facade built on Bun, and going around it fails the build

## Context and Problem Statement

ADR-0012 puts every database access behind one storage facade, with one implementation
per database, but does not say how code above the facade expresses a query. Writing
SQL per database in every caller is what ADR-0012 rules out. The Python baseline
answered with an ORM, SQLAlchemy: callers compose queries once, and a dialect per
database compiles them. Go has no SQLAlchemy; Bun 1.3 is the closest, with dialects for
all five database engines, thin outside PostgreSQL. A facade is also only as good as
the code that uses it: developers bypass one when opening their own connection looks
easier, and a review does not reliably catch it.

## Decision Drivers

* Code above the facade writes a query once, for every supported configuration.
* A value never becomes SQL text, so SQL injection is prevented by construction.
* A table is one structured model, not a data-transfer object per query.
* Each database's native fast paths, such as bulk copy and dropping a partition, stay
  available.
* Going around the facade is caught by a machine, not left to review.
* No fork of a third-party library.

## Considered Options

* A facade built on Bun: callers compose Bun queries; the facade supplies each
  database's driver, dialect, and the operations Bun cannot express
* Repositories per owner, with hand-written SQL per database inside the facade
* A query builder written for TSIGMA
* GORM

## Decision Outcome

Chosen option: "A facade built on Bun", because it gives Go code the same shape as the
baseline's ORM -- queries written once, values always bound, tables as models --
without TSIGMA writing a query compiler.

* Bun is the query layer. Callers build queries with Bun and work with tables as Bun
  models. They never import a database driver or a Bun dialect, never write SQL text,
  and never pass a string that is not a compile-time constant where Bun expects query
  text; values go in as arguments.
* The facade has one part per database engine. Each is the only place its driver and
  its Bun dialect are used, and the only place raw SQL text is written.
* The facade supplies what Bun cannot express the same way on every engine: upsert,
  bulk insert, time buckets, lookback windows, batched purge (ADR-0013), partitions,
  audit, time-series setup, and naming the application user for one transaction only.
* A model carries no database-specific column type; the engine's dialect chooses it.
* Where a Bun dialect is wrong for an engine, the correction is made in that engine's
  part of the facade, pinned by a test that fails without it, and offered to Bun
  upstream. Bun is not forked.
* Every supported configuration runs the same conformance suites.
* An analyzer, `storagecheck`, runs with the test suite and fails on any of these
  outside the facade: a driver or Bun dialect import, any use of the standard
  `database/sql` package, raw execution through Bun, query text that is not a constant
  in any of Bun's text parameters, or non-constant text marked as safe SQL. It has no
  allowlist and honours no suppression. Code that needs what the
  facade lacks gets it added to the facade.

### Consequences

* Good, because a query is written once and runs on all six configurations.
* Good, because injection is prevented by construction and the analyzer rejects the
  ways around it.
* Good, because a table's shape lives in one model, used for reads and writes.
* Good, because a fix for one database is contained in its part of the facade.
* Good, because corrections sent upstream improve Bun for its other users and shrink
  what TSIGMA carries.
* Bad, because Bun's dialects other than PostgreSQL's are thin, so TSIGMA carries
  corrections until Bun accepts them.
* Bad, because callers use Bun's API directly, so replacing Bun later touches every
  caller.
* Bad, because the rare query Bun cannot express waits for a facade method rather
  than being written in place.
* Bad, because the analyzer is code to maintain, and its exempt list is a place to
  weaken it.
* Neutral, because Bun exposes the raw connection pool through embedding; only the
  analyzer stops its use.

### Confirmation

`storagecheck` runs in the test suite and reports nothing on the module; the
conformance suites pass on every supported configuration. Review question: does the
change widen the analyzer's exempt list or weaken a conformance suite?

## Pros and Cons of the Options

### A facade built on Bun

* Good, because it matches the baseline's proven shape and keeps SQL text out of
  callers.
* Bad, because TSIGMA depends on, and corrects, a third-party project's dialects.

### Repositories per owner, with hand-written SQL per database inside the facade

* Good, because every query can use its database's best form.
* Bad, because every owner writes every query five times, and SQL text is everywhere
  in the facade.
* Bad, because there are no shared models; each query carries its own data shapes.

### A query builder written for TSIGMA

* Good, because it covers exactly what TSIGMA needs.
* Bad, because TSIGMA would write and maintain a query compiler for five databases.

### GORM

* Good, because it is widely used and has models and dialects.
* Bad, because its Oracle support needs a cgo driver, which ADR-0022 rules out.

## More Information

* ADR-0007
* ADR-0012
* ADR-0013
* ADR-0022
