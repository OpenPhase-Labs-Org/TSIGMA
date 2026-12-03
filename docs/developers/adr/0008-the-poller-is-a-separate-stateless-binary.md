---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# The poller is a separate, stateless TSIGMA binary that polls many controllers

## Context and Problem Statement

Most controllers in service cannot publish to the bus themselves; their logs have to
be collected, and some fill their buffers in under five minutes. Until controllers and
sidecars publish natively, TSIGMA has no data without something that polls them. At
state scale that is thousands of controllers, so polling has to scale out on its own,
separately from the core (ADR-0006).

## Decision Drivers

* TSIGMA works out of the box against controllers that cannot publish.
* Polling scales by adding instances, without scaling anything else.
* An instance that scales carries only what it runs.
* An instance can start or stop at any time without losing state.

## Considered Options

* A separate poller binary, shipped with TSIGMA, holding no store of its own
* A poll role inside the core's binary
* A separate poller binary with its own store
* A poller outside the TSIGMA product

## Decision Outcome

Chosen option: "A separate poller binary, shipped with TSIGMA, holding no store of
its own", because it scales alone, carries only polling code, and loses nothing when
an instance stops.

The **poller** is part of TSIGMA: built from the same repository and released with it.
It is its own binary, and it contains no core code.

* It is a sidecar for many controllers. It reaches each assigned controller, collects
  its log, and runs the controller's format plugin per the TSIGMA Contract.
* It publishes decoded events to the bus in UTC, under the core's signal identity, as
  any other source does.
* It holds no database and no local store. Its assignments, connection details,
  credentials, time zones, and high-water marks come from the core (ADR-0009).
* If the core is unreachable, it keeps polling its last assignment.

A sidecar beside a single controller is a different source and may keep its own local
configuration; this decision does not govern it.

### Consequences

* Good, because every poller instance is identical and disposable; scaling is starting
  another one.
* Good, because a poller image carries no report, API, or database code.
* Good, because TSIGMA's own poller is one source among many, on the same footing as
  sidecars and controllers.
* Bad, because the poller depends on the core for what to poll, and a long outage of
  the core leaves new or changed signals unpolled.
* Neutral, because a small installation runs the poller as one more process beside the
  core.

### Confirmation

Review: the poller binary imports no core package, opens no database connection, and
writes no file it needs after a restart.

## Pros and Cons of the Options

### A separate poller binary, shipped with TSIGMA, holding no store of its own

* Good, because it is small, stateless, and scales alone.
* Bad, because it needs the core to coordinate it.

### A poll role inside the core's binary

* Good, because a small installation runs one process.
* Bad, because every scaled poller instance carries the whole core.

### A separate poller binary with its own store

* Good, because it runs without the core.
* Bad, because signals are configured twice, and instances that scale need a shared
  store to divide the work.

### A poller outside the TSIGMA product

* Good, because it keeps TSIGMA to consuming the bus.
* Bad, because TSIGMA alone collects nothing from the controllers agencies run today.

## More Information

* ADR-0006
* ADR-0009
