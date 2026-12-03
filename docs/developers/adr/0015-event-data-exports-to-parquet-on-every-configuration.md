---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# Event data can be exported to Parquet on every configuration, and moves there where native compression is missing

## Context and Problem Statement

Event data compresses heavily: event codes and parameters repeat. TimescaleDB, SQL
Server's clustered columnstore index, and MariaDB's ColumnStore compress it in place
and keep it queryable in the database. Plain PostgreSQL, MySQL on premises, and Oracle
without its Advanced Compression option have nothing equivalent (ADR-0012). The
Python baseline filled that gap by run-length-encoding rows inside the database, which
leaves them readable only through TSIGMA's own decoder. Configurations without native
compression need a way to keep older data compact without that cost. Separately,
agencies want event data in an open format that analytics tools such as BigQuery and
BI platforms can read directly, before it leaves the database.

## Decision Drivers

* Older data stays queryable by standard tools.
* No compression format that only TSIGMA can read.
* An agency that provides no file store can still run TSIGMA.
* Analytics tools outside TSIGMA can read event data without going through it.

## Considered Options

* Move older data to Parquet in the file store, or leave it uncompressed
* Run-length-encode older rows inside the database
* Leave older data uncompressed on configurations without native compression

## Decision Outcome

Chosen option: "Move older data to Parquet in the file store, or leave it
uncompressed", because Parquet is columnar, compresses this data well, and is
readable by any tool that reads Parquet.

* **Export, on every configuration:** an agency may turn on export of event data to
  Parquet in its file store. Data is exported before it leaves the database, so the
  file store holds it for analytics tools to read directly.
* Where a configuration has native compression, older data is compressed in place in
  the database.
* Where it does not, older data moves to Parquet in the file store, if the agency
  provides one.
* An agency that provides no file store does not compress; older data stays in the
  database uncompressed.
* Late events for data already in Parquet are appended to the matching file as new
  row groups; files are compacted from time to time.

### Consequences

* Good, because no data is held in a TSIGMA-only format.
* Good, because Parquet is open to other tools, such as BigQuery and BI platforms,
  without going through the database or TSIGMA.
* Bad, because a report spanning recent and older data reads from both the database
  and the file store.
* Bad, because many late appends fragment a file into small row groups until it is
  compacted.
* Neutral, because an agency choosing neither native compression nor a file store
  pays for the storage of uncompressed data.

### Confirmation

Review: export to Parquet is available on every configuration; no code writes
run-length-encoded event rows to the database; on a configuration without native
compression, older data is either in Parquet or uncompressed; and a late event for
exported data is readable after it is appended.

## Pros and Cons of the Options

### Move older data to Parquet in the file store, or leave it uncompressed

* Good, because Parquet is an open, columnar format.
* Bad, because reads span two stores.

### Run-length-encode older rows inside the database

* Good, because the data stays in one store.
* Bad, because only TSIGMA can read it, and a late event means unpacking and repacking
  its rows.

### Leave older data uncompressed on configurations without native compression

* Good, because it is the simplest.
* Bad, because an agency at scale pays for storage it does not need to.

## More Information

* ADR-0012
* ADR-0013
* ADR-0014
