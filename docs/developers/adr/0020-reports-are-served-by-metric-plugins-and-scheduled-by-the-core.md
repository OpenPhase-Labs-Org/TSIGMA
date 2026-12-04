---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# Reports are served by metric plugins, which always run, and scheduled by the core

## Context and Problem Statement

ATSPM calls its per-signal charts metrics, and its aggregate charts, alerts, and
summaries reports, but they are one thing: views of data derived from events. Each
is read from the data a metric plugin builds (ADR-0017), and the same holds for a
metrics platform brought into TSIGMA. ATSPM runs its batch reports as nightly jobs
started from outside its own code, by a task scheduler or a cloud job runner.

A report has to be listed with its parameters before anyone runs it, and answered
when someone asks for it, so whatever serves it has to be running. Per-signal charts
drawn from raw events, such as the PCD, are a separate case: the api returns one
signal's events for a time range and a metric module draws them.

## Decision Drivers

* Reports are part of TSIGMA, not something an agency wires up beside it.
* A report is served by whatever owns the data it reads.
* Every report can be listed and requested at any time.
* Every scheduled report runs exactly once.

## Considered Options

* Served by the metric plugin whose data it reads, always running, and scheduled by
  the core
* A separate report plugin, started in the core or in a job for each run
* Left to an outside scheduler, as ATSPM does

## Decision Outcome

Chosen option: "Served by the metric plugin whose data it reads, always running, and
scheduled by the core", because a report is a view of a metric's data and has to be
available whenever it is asked for.

* A metric plugin declares the reports it serves, with their parameters, and runs
  them from its own data, for one signal or many (ADR-0017).
* Metric plugins run continuously, so their reports can be listed and requested at
  any time.
* The api decides who may run a report and calls the plugin for it.
* The core schedules runs that produce a document, such as nightly alerts and
  summaries, so each happens once (ADR-0011), and calls the plugin the same way.

### Consequences

* Good, because an agency gets reports without a scheduler or job runner of its own.
* Good, because a report reads the data it needs where it is kept, with no second
  read path.
* Good, because a report is the same whether requested or scheduled.
* Bad, because every metric plugin is a process that always runs, even when nobody
  is asking for its reports.
* Neutral, because where finished documents are kept, and for how long, is a separate
  decision.

### Confirmation

Review: every report is served by a metric plugin; the core is the only scheduler of
reports; and a scheduled run produces the same document as the same request made on
demand.

## Pros and Cons of the Options

### Served by the metric plugin whose data it reads, always running, and scheduled by the core

* Good, because a report and its data have one owner.
* Bad, because heavy reports run in the same process that keeps the plugin's data
  current.

### A separate report plugin, started in the core or in a job for each run

* Good, because a heavy run never shares a process with anything.
* Bad, because a plugin that exists only during a run cannot list its reports or
  answer a request, and it reads its data across a second boundary.

### Left to an outside scheduler, as ATSPM does

* Good, because TSIGMA schedules nothing.
* Bad, because every agency has to build and maintain the schedule, and it lives
  outside the product.

## More Information

* ADR-0010
* ADR-0011
* ADR-0017
