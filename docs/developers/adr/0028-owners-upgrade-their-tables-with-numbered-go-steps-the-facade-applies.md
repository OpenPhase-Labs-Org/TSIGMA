---
status: proposed
date: 2026-12-12
decision-makers: jim@openphase-labs.com
---

# Owners create and upgrade their tables with numbered Go steps that the facade applies at startup

## Context and Problem Statement

Every owner (ADR-0007) needs to create its tables and change them as TSIGMA is
upgraded, on all six supported database configurations (ADR-0012). Code above the
storage facade may not run SQL text (ADR-0021), so per-database script files would sit
outside the checks that keep every database supported. An HA installation starts
several instances at once, and only one may change a schema.

## Decision Drivers

* One definition of each schema change serves all six configurations.
* Schema changes pass the same facade checks as every other database access.
* Several instances starting together apply a change once.
* A DBA who wants to control when a schema changes can do so.
* Where an agency requires it, a DBA sees and approves every DDL statement before it
  runs.
* No schema change ever loses data.

## Considered Options

* Numbered Go steps built with Bun's query builders, applied by the facade
* Bun's migrate package
* Hand-written SQL scripts per database

## Decision Outcome

Chosen option: "Numbered Go steps built with Bun's query builders, applied by the
facade", because it is the only option that keeps one definition for every database
and stays inside the facade's checks.

* Each owner lists its schema steps, numbered in order, written in Go with Bun's query
  builders and the facade's engine-neutral operations. No step contains SQL text.
* The facade applies pending steps in order, holding a database lock, and records the
  version reached in a table in the owner's own namespace.
* A tsigma instance applies its owners' pending steps when it starts, unless startup
  apply is turned off. Only the instance holding the lock applies them; the others
  wait.
* A `migrate` command applies the same steps without starting the service, for an
  operator who wants the change done before an upgrade.
* **A DBA can see every statement before it runs.**
  * `migrate` can print, instead of run, the exact statements pending on a live
    database. It reads the database's catalog and the version table, and changes
    nothing.
  * It can also print the complete script for an empty namespace on a chosen
    database, without connecting, for a new installation reviewed before its database
    exists.
  * A printed script includes its rows for the version table, so after approval the
    DBA either runs `migrate` or runs the script by hand, and TSIGMA sees the same
    result.
  * A startup setting turns applying at startup off. With it off, an instance that
    finds steps pending refuses to start and names them, because its code needs them.
* **Steps only go forward and never lose data.** There are no down steps; undoing a
  change is a new step.
  * Tables and columns are only added, never dropped, renamed or emptied.
  * A column only changes within its type, and only to a larger size, never a
    smaller one.
  * An index may be dropped or replaced, since that loses no data. Its effect on
    the rest of TSIGMA must be checked first: a unique index can be what an upsert
    or a foreign key relies on, and any index can be what a query's speed relies on.
  * The facade offers steps only operations that obey these rules, so a step that
    breaks them cannot be written.
* **Every schema operation is idempotent.** It creates a table, column or index only
  if it is missing, drops an index only if it exists, and widens a column only if it
  is smaller. Running a step again changes nothing that is already in place, so a
  step that failed part-way is completed the next time steps run.

### Consequences

* Good, because one step definition serves all six configurations.
* Good, because storagecheck covers schema changes like any other access.
* Good, because an upgrade needs no separate step unless the operator wants one.
* Good, because an agency that requires DBA approval reviews the exact statements
  for its own database, and can run them itself.
* Good, because no upgrade can lose data.
* Bad, because a column or table that is no longer used stays in the schema for good.
* Bad, because a change Bun cannot express needs a facade operation first.
* Bad, because a printed script reflects the database when it was printed; a script
  approved long before it runs is printed again first.
* Neutral, because MySQL, MariaDB and Oracle commit each schema statement on its own,
  so a step that fails part-way leaves its earlier statements applied there until
  the step runs again.

### Confirmation

Test: an owner's steps reach the same version on all six configurations. Review
question: does any schema change bypass the owner's numbered steps, or drop, rename
or narrow anything? For a dropped or replaced index: what relied on it -- an upsert,
a foreign key, a query -- and does it still work? Test: every step applied twice
leaves the same schema as once. Test: a printed script, run by hand, leaves the same
schema and version as `migrate`.

## Pros and Cons of the Options

### Numbered Go steps applied by the facade

* Good, because it is one definition, checked like all other access.
* Bad, because the facade has to provide the lock and version table.

### Bun's migrate package

* Good, because it is ready-made.
* Bad, because its lock and version handling is untested on Oracle and SQL Server,
  and its SQL-file migrations are SQL text per database.

### Hand-written SQL scripts per database

* Good, because the DBA controls every statement.
* Bad, because six copies of every change drift apart, outside the facade's checks.

## More Information

* ADR-0007, ADR-0011, ADR-0012, ADR-0021
