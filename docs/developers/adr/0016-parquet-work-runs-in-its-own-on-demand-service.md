---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# Writing and reading Parquet runs in its own service, started on demand over gRPC

## Context and Problem Statement

Event data is exported to Parquet in the file store wherever an agency turns export
on, and on configurations without native compression older data moves there
(ADR-0015); reports that reach back that far read it from there. Both jobs need a
columnar engine; the Python baseline used DuckDB, which in Go links a C library and
would end tsigma's build as a single static binary. Both are also occasional and
heavy: an export runs on a schedule, and a read happens only when a report reaches
past the database. Neither belongs in an instance that runs all the time.

## Decision Drivers

* tsigma carries no columnar engine and no C dependency.
* Parquet work uses resources only while it runs.
* Parquet work scales with its own demand, not with api or ingest.
* Export does not pass every row through the core.

## Considered Options

* A separate service, started on demand, that tsigma calls over gRPC
* A Contract storage plugin run as a child process of a tsigma instance
* Parquet work inside the tsigma binary

## Decision Outcome

Chosen option: "A separate service, started on demand, that tsigma calls over gRPC",
because it keeps the columnar engine out of tsigma and runs only when there is work.

* **lake** is the service's binary. It writes event data to Parquet in the file
  store and reads it back. It is started when there is work, such as a pod on
  Kubernetes, and stops when done.
* **Export:** the core tells lake over gRPC what to export. Lake reads
  those rows with a read-only login on the core's event tables -- the one exception
  to ADR-0007 -- writes them to Parquet, appends late events to existing files, and
  compacts them (ADR-0015). Only after lake confirms a write does the core
  remove those rows from the database (ADR-0013).
* **Read:** an api instance sends lake a query over gRPC, and lake
  returns the matching rows from Parquet.
* Lake holds file-store credentials and, wherever export is turned on, a read-only
  database login on the core's event tables. It writes nothing to the
  database.

### Consequences

* Good, because tsigma stays pure Go and carries no columnar engine.
* Good, because nothing runs and nothing is paid for while there is no Parquet work.
* Good, because lake can be replaced without changing tsigma, as long as the
  gRPC interface holds.
* Bad, because lake is the one part with a grant on another's namespace
  (ADR-0007), read-only and limited to the core's event tables.
* Neutral, because it is another binary, added for its own workload (ADR-0010).

### Confirmation

Review: tsigma imports no Parquet or DuckDB package, lake's database login is
read-only and limited to the core's event tables, and the core removes no exported
row until lake has confirmed its write.

## Pros and Cons of the Options

### A separate service, started on demand, that tsigma calls over gRPC

* Good, because it isolates the engine and runs only when needed.
* Bad, because it adds a binary.

### A Contract storage plugin run as a child process of a tsigma instance

* Good, because it reuses the plugin mechanism and needs no scheduler.
* Bad, because it runs on whichever instance hosts it and competes with that
  instance's work.

### Parquet work inside the tsigma binary

* Good, because there is no extra hop.
* Bad, because every tsigma instance carries a C dependency and a columnar engine it
  rarely uses.

## More Information

* ADR-0007
* ADR-0010
* ADR-0013
* ADR-0015
