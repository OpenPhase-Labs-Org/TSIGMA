---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# Retention drops whole partitions, and deletes in batches where partitioning is unavailable

## Context and Problem Statement

Event data past its retention age has to leave the database. At GDOT's volume, about
1.25 billion rows a day, deleting one day's rows from SQL Server in batches of
100,000, with table locks off and a half-second pause every hundred batches, takes
about eight hours. That is how GDOT removes aged data today on SQL Server 2012, run
between 20:00 and 06:00, with no loss of ingest. Dropping a whole partition removes
the same day in seconds. GDOT is the largest agency, at about 10,000 signals; the
next largest run about 2,000 to 2,500. Some supported databases (ADR-0012) have
partitioning only as a separately licensed option, which an agency may not hold.

## Decision Drivers

* Removing a day of data takes seconds, not hours, wherever the database allows it.
* An agency without a partitioning licence can still run TSIGMA.
* Retention keeps up with ingest at the largest agency's volume on every configuration.

## Considered Options

* Drop whole partitions where partitioning is available; delete in batches otherwise
* Drop whole partitions, and require partitioning on every configuration
* Delete in batches everywhere

## Decision Outcome

Chosen option: "Drop whole partitions where partitioning is available; delete in
batches otherwise", because it makes retention nearly free where the database allows
it, without excluding an agency that has not licensed partitioning.

* **Preferred:** event data is partitioned by time, and retention drops or truncates
  whole partitions: TimescaleDB chunks, or each database's native partitioning.
* **Fallback:** where partitioning is not available, such as Oracle without its
  Partitioning option, retention deletes in bounded batches with pauses between them,
  in a time window the operator sets, so ingest and reads continue alongside it.
* TSIGMA reports which method a configuration uses when it is configured.

### Consequences

* Good, because on a partitioned configuration retention changes metadata only, at
  any volume.
* Good, because every supported configuration has working retention.
* Good, because batched deletion is already proven at GDOT's volume.
* Bad, because there are two retention paths to build and test.
* Bad, because batched deletion runs for hours a day at large volume, so it is held to
  low-traffic hours.
* Neutral, because the partition layout becomes part of each configuration's schema.

### Confirmation

Review: on every configuration with partitioning, retention removes data only by
dropping or truncating partitions; on every configuration without it, retention
deletes in bounded batches; and setup reports which method is in use.

## Pros and Cons of the Options

### Drop whole partitions where partitioning is available; delete in batches otherwise

* Good, because it is fast where possible and works everywhere.
* Bad, because it keeps two paths.

### Drop whole partitions, and require partitioning on every configuration

* Good, because there is one retention path.
* Bad, because an Oracle agency without the Partitioning option cannot run TSIGMA.

### Delete in batches everywhere

* Good, because it needs no partitioning.
* Bad, because at GDOT's volume it runs about eight hours a day where dropping a
  partition would take seconds.

## More Information

* ADR-0012
