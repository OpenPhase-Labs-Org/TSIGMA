---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# Rollups recompute every time bucket that new events touched

## Context and Problem Statement

Reports read pre-computed rollups of event data. Events routinely arrive late: a
poller collecting a controller's backlog, events held in the bus through an outage of
the core, and events replayed from the bus. Current ATSPM releases do not recompute a
rollup once it has been built, and a scheduled refresh of a fixed recent window has
the same flaw: an event older than the window never reaches its rollup, and the
report is silently wrong. Rollups are built by metric plugins, each in its own
namespace (ADR-0017), not by the core; TimescaleDB offers continuous aggregates, and
the other supported configurations (ADR-0012) have no equivalent.

## Decision Drivers

* A rollup reflects every event stored for its bucket, however late the event came.
* Refresh work grows with what changed, not with the size of a window.
* A rollup's owner needs no access to the core's data to keep it complete.

## Considered Options

* Recompute every bucket that new events touched
* Refresh a fixed recent window on a schedule
* Build each rollup once and never recompute it

## Decision Outcome

Chosen option: "Recompute every bucket that new events touched", because it is the only
option under which a late event still reaches its rollup.

* Every rollup belongs to the metric plugin that builds it (ADR-0017). The core
  streams each committed batch to it, late events included, so the plugin knows
  which signals and time buckets the batch touched.
* The plugin recomputes the touched buckets in its own tables, replacing each rollup
  row with a merge or upsert.
* On TimescaleDB, a plugin may keep its rollups as continuous aggregates over its own
  tables; their refresh covers every changed range, not only a recent window. No
  plugin defines them over the core's events.
* A plugin's rollup tables have one shape on every configuration, and reads do not
  depend on how they were refreshed.

### Consequences

* Good, because late, backfilled, and replayed events are reflected in reports.
* Good, because a refresh does no work for buckets nothing has changed.
* Good, because the core does no rollup work, and a plugin needs nothing from the
  core but the batches it is fed.
* Bad, because a large backfill queues a large refresh.
* Neutral, because a plugin on TimescaleDB and one elsewhere may refresh in two ways
  behind one table shape.

### Confirmation

A test stores an event older than any refresh window and shows each metric
plugin's rollup updated, on every configuration. Review: the core writes no rollup,
and no rollup is defined over the core's events.

## Pros and Cons of the Options

### Recompute every bucket that new events touched

* Good, because rollups are always complete.
* Bad, because every rollup owner has to track touched buckets itself.

### Refresh a fixed recent window on a schedule

* Good, because it is simple.
* Bad, because events older than the window never reach their rollups, and each run
  recomputes the whole window whether or not anything changed.

### Build each rollup once and never recompute it

* Good, because it is the least work.
* Bad, because every late event leaves its rollup wrong for good.

## More Information

* ADR-0006
* ADR-0012
* ADR-0017
