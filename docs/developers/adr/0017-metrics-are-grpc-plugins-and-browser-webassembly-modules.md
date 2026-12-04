---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# Metrics are gRPC plugins on the server and WebAssembly modules in the browser

## Context and Problem Statement

TSIGMA's core collects and stores raw events; it is the collector, not the analytics.
Everything computed from those events is a metric, and it is needed in two places.

On the server, aggregations and rollups -- the tables ATSPM's aggregate charts and
reports read, and the derived tables of metrics platforms that agencies run beside
ATSPM -- have to be built as events arrive. A platform outside the data path has to
pull from the database on a timer and, because it cannot know what changed, process
behind a watermark and repeatedly reconcile past windows to find late data. Such
platforms are to be brought into TSIGMA, and some are not open source, so their code
cannot become TSIGMA's.

In the browser, ATSPM 4.x and 5.x compute every per-signal chart -- the Purdue
Coordination Diagram, split monitor, split failures, arrivals on red, turning
movement counts, pedestrian delay, timing and actuations -- on the server, per
request, for one signal and about a day of raw events, and send a finished snapshot.
A PCD in particular is about as large as the events behind it, so computing it on the
server saves no transfer.

## Decision Drivers

* The core collects and stores; it computes no metrics.
* Derived results are produced from the events as they are stored, late events
  included, so nothing has to pull, watermark, or reconcile.
* A metric source -- TSIGMA or another party -- keeps its code, schema, and release
  cycle its own.
* No metric can hold up ingest.
* Per-signal charts update as events arrive and recompute locally when parameters
  change.
* A calculation needed both on the server and in the browser is written once.

## Considered Options

* gRPC metric plugins on the server, and WebAssembly modules in the browser
* Metrics compiled into the core
* One WebAssembly kind of metric, run both in the browser and on the server
* Metric plugins that return rows for the core to write
* Metrics computed on the server per request

## Decision Outcome

Chosen option: "gRPC metric plugins on the server, and WebAssembly modules in the
browser", because it keeps the core a collector, lets any party bring its metrics
without its code entering TSIGMA, and puts per-signal charts where they are cheapest
and live.

**Metric plugins** build aggregations and rollups on the server. TSIGMA's own
aggregations are one, and a metrics platform is another. Each is a gRPC plugin under
the TSIGMA Contract:

* Each plugin declares the events it needs: event codes, optionally narrowed to
  specific parameters of a code. After each commit, the core streams each plugin
  exactly the committed events it declared. The core keeps each plugin's position,
  so a slow or stopped plugin never holds up ingest and catches up when it returns.
* A plugin owns its data (ADR-0007): its own namespace and login, its own tables and
  their schema, which it writes itself. TSIGMA never gives a plugin access to
  TSIGMA's data in the database.
* A plugin learns from the batches it is fed which time buckets changed, late events
  included, and recomputes them (ADR-0014).
* A plugin serves the reports read from its data -- aggregate charts, alerts,
  summaries, a metrics platform's measures -- for one signal or many (ADR-0020).
  The api reads a plugin's results by calling it, never its tables.
* A plugin runs continuously, either as a child process of the leader or as its
  own server that the leader streams to; which is a deployment choice.

**Metric modules** draw per-signal charts in the browser. Each is a WebAssembly
module behind an interface defined in the TSIGMA Contract: it takes a signal's events
and parameters, and returns its points, over a whole window or incrementally.

* The browser fetches the signal's events from the api and runs the module; changing
  parameters recomputes locally.
* An api instance subscribes to the viewed signal's subject on the bus and relays its
  new events over Server-Sent Events; the module takes them incrementally. Nothing is
  republished: the bus already carries every event to any subscriber, and the core
  stores every event it receives (ADR-0018).
* A module runs in the browser's sandbox, with only the events and parameters it is
  given.

Where a calculation is needed in both places, such as TSIGMA's own PCD, it is one Go
package, compiled into the metric plugin and compiled to WebAssembly for the module.

A per-signal chart drawn from raw events, such as the PCD, is not served by a
plugin: it is an api call for one signal's events over a time range, drawn by a
module.

### Consequences

* Good, because the core stays a collector, and no metric can slow ingest.
* Good, because derived tables are current as soon as their events are stored, late
  events included, with no pull, watermark, or reconcile.
* Good, because a metrics platform keeps its code, schema, and release cycle its own,
  open source or not.
* Good, because a chart stays current as events arrive, and parameter changes are
  instant.
* Good, because api instances serve events instead of computing charts, and tsigma
  carries no WebAssembly runtime.
* Bad, because there are two metric interfaces in the Contract to keep.
* Bad, because a calculation used in both places is built twice, as a plugin and as a
  module, from one package.
* Bad, because each metric plugin holds database credentials for its own namespace.
* Neutral, because how quickly a live chart updates depends on its source: once per
  poll for a polled controller, within seconds for one that publishes for itself.

### Confirmation

Review: the core runs no metric code; no metric plugin is given access to another
part's namespace; and a calculation used in both a plugin and a module comes from
one package. A test runs such a calculation as a plugin and as a module on the same
events and gets identical results.

## Pros and Cons of the Options

### gRPC metric plugins on the server, and WebAssembly modules in the browser

* Good, because each kind fits where it runs.
* Bad, because there are two interfaces.

### Metrics compiled into the core

* Good, because there is no plugin boundary.
* Bad, because the core becomes the analytics, a platform's code enters TSIGMA's open
  repository, and every change to a metric is a TSIGMA release.

### One WebAssembly kind of metric, run both in the browser and on the server

* Good, because there is one interface.
* Bad, because tsigma carries a WebAssembly runtime, and a sandboxed module cannot
  own and write its own tables.

### Metric plugins that return rows for the core to write

* Good, because only the core writes to the database.
* Bad, because the core has to create, migrate, and write tables whose schema belongs
  to someone else.

### Metrics computed on the server per request

* Good, because it is how ATSPM works today.
* Bad, because every chart is a snapshot, every parameter change is a round trip,
  and derived tables wait for a request.

## More Information

Open, to be settled while building:

* Whether TSIGMA's own metrics are plugins or modules inside tsigma that an agency
  turns on.
* How the api reaches a plugin, whether it runs as a child process of the leader or
  as its own server.
* How a plugin gets signal configuration, and how a newly installed plugin gets
  past events.
* The metric module interface in the TSIGMA Contract.

Related:

* ADR-0006
* ADR-0007
* ADR-0010
* ADR-0014
* ADR-0018
* ADR-0020
