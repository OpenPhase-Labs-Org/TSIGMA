---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# The core ingests events only from its JetStream subscription

## Context and Problem Statement

TSIGMA ingests traffic-signal event data from sources it cannot trust to be correct:
controllers with wrong clocks, stale configuration, swapped hardware, and vendors that
violate their own published formats. Events arrive from legacy controllers that must be
polled, from sidecars beside a single controller, and from next-generation controllers
that publish for themselves. Whatever reaches the store has to have passed one
validation, at one boundary, regardless of where it came from.

## Decision Drivers

* Data integrity is the product; an analytic over silently corrupted events is worse
  than none.
* Every source of events is treated the same, whoever built it.
* A defect or crash in acquisition cannot corrupt the store.
* Acquisition scales separately from storage and reporting.

## Considered Options

* The core consumes only from a NATS JetStream subscription
* The core hosts the acquisition plugins and receives their events directly
* Each acquisition path persisting for itself
* The integrity spine decomposed into independently deployed services

## Decision Outcome

Chosen option: "The core consumes only from a NATS JetStream subscription", because it
gives every source one route into the store and keeps acquisition out of the core.

The **core** is the part of TSIGMA that owns:

* **the event store** -- its connections, credentials, and schema;
* **the integrity spine** -- consume, validate, flag, persist;
* **signal configuration** -- everything reports and validation need to know about a
  signal;
* **configuration and audit**.

The core is the only writer of this data. It holds the platform's read-write database
connections, and every change, including an edit to signal configuration, is written
by it.

The core is a role, not a binary: it is the elected leader among tsigma instances
(ADR-0010, ADR-0011). Every other instance is **api**: it serves reads with read-only
database connections and forwards every write to the core. Core and api together are
one owner of the platform's data (ADR-0007), with one writer.

The core's only input for events is its durable JetStream subscription. Anything that
publishes events to the bus in the canonical format, under a signal identity the core
recognises, is a source: a poller, a sidecar, or a controller publishing for itself.
The core does not reach devices and runs no acquisition code.

Events reach the store only through the core's consumer. No source has database access.

### Consequences

* Good, because one point resolves identity, one point applies validation, and one
  route leads into the store.
* Good, because every source is equal to the core; a new kind of source needs no core
  change.
* Good, because a source that crashes or stops publishing shows as a gap, not as
  corruption.
* Bad, because ingestion is asynchronous: a successful poll means the events are in the
  stream, not in the store, and consumer lag has to be monitored.
* Bad, because the core cannot verify completeness against a source it never saw; what
  it guarantees begins at consume.
* Good, because reads continue while the core is down; only writes and ingest wait,
  and the bus holds events until the core returns.
* Bad, because nothing can be edited while the core is down.
* Neutral, because the core is useless without a source, so TSIGMA ships its own
  poller (ADR-0008).

### Confirmation

Review: no code path outside the core's consumer writes events to the store, no part
of the core opens a connection to a device, and an instance running only the API holds no
write grant.

## Pros and Cons of the Options

### The core consumes only from a NATS JetStream subscription

* Good, because the bus is durable, acknowledged, and replayable, so a busy store does
  not stop acquisition.
* Good, because any other subscriber receives the same events without asking the core.
* Bad, because it adds a bus to every installation.

### The core hosts the acquisition plugins and receives their events directly

* Good, because it removes a hop between acquisition and the store.
* Bad, because acquisition scales only with the core.
* Bad, because the core carries plugin lifecycle and device connections it does not
  otherwise need.

### Each acquisition path persisting for itself

* Good, because it is the shortest path to the store.
* Bad, because identity and validation live in as many places as there are formats,
  and each can lapse independently.

### The integrity spine decomposed into independently deployed services

* Good, because it gives maximal isolation.
* Bad, because it splits validate and persist across a network boundary, the one thing
  this decision keeps whole.

## More Information

* ADR-0007
* ADR-0008
* ADR-0010
