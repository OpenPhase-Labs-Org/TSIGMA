# TSIGMA design overview

## What we are doing

We are building the next generation of ATSPM (Automated Traffic Signal Performance
Measures), using UDOT's ATSPM 4.x and 5.x as our baseline. Kimley-Horn's continued
updates to 4.x are part of that baseline too.

UDOT's work defined what ATSPM is: the high-resolution controller event log, the
performance measures built from it, and how agencies use those measures to operate
their signals. TSIGMA does not reinvent any of that. It re-implements it in Go, under
MPL-2.0, on an architecture built for what agencies need next.

**What we keep from the baseline**

- The measures and reports, with the same meaning and the same calculations, so a
  result in TSIGMA can be checked against the same result in ATSPM.
- The high-resolution event semantics: event codes, parameters, and how measures
  read them.
- The operational patterns: signals, detectors and phases configured per signal,
  logs collected from controllers on a schedule, and reports run per signal or
  across many.

The baseline tells us *what* TSIGMA must do. It is a capability reference, not a
design to port: *how* TSIGMA does it is decided here and recorded in ADRs.

**What changes**

- **An open, published interface.** Pollers, metrics and other plugins build against
  the TSIGMA Contract, not TSIGMA's source. A controller vendor can ship a poller for
  its own controllers, and a third party can ship its own measures, without either
  entering TSIGMA's code.
- **Statewide scale.** Collection scales out by adding pollers; the platform runs
  highly available; storage targets thousands of signals per installation with data
  kept long enough to analyse.
- **Integrity first.** Every event goes through one route, a message bus, into a store
  with one writer. Nothing a source sends is lost, repeats are absorbed, and suspect
  clock times are flagged rather than silently corrected.
- **Measures as plugins.** Each measure family is a plugin that keeps its own results
  up to date as events arrive, late events included. An agency runs the reports it
  wants, and per-signal charts update live in the browser.
- **The agency's choice of database**, from PostgreSQL with TimescaleDB to SQL Server,
  Oracle, MySQL and MariaDB, with older data exportable to Parquet for outside tools.

This page is a starting point, not the authority. Decisions are recorded as ADRs
under [`adr/`](adr/), and where this page and an ADR disagree, the ADR wins. Almost
every architectural ADR is still **proposed**: the design is settled enough to build
against, but records change in place until they are accepted.

## Two repositories

Two repositories make up the project:

- **TSIGMA** (this one): the host. The core, api, pollers, and the other binaries.
- **TSIGMA Contract**: the published, language-neutral interface every plugin builds
  against. It holds `.proto` service definitions, the plugin wire protocol, and the
  wire-type conventions. A vendor builds a plugin from the Contract alone, without
  reading TSIGMA's source. The Contract is a draft (`0.1.0-draft`) and changes in
  place until its first release.

## The shape

```
 controllers                                             users
     |                                                     |
     | HTTP pull (per vendor type)                        ui
     v                                                     |
 +---------+   events (protobuf)   +-----------+   +--------------+
 | poller  | --------------------> |   NATS    |   |   api        |
 | (one    |   cel.<signal>        | JetStream |   | (read-only,  |
 | binary  |                       +-----------+   |  forwards    |
 | per     |                             |         |  writes)     |
 | type)   |                             v         +--------------+
 |         | <-- assignments ---  +-----------+          |
 |         | --- marks, health -> |   core    | <--------+
 +---------+   (gRPC stream)      | (leader)  |
                                  +-----------+
                                    |       |
                         event store|       |committed batches
                                    v       v
                             +----------+ +----------------+
                             | database | | metric plugins |--> reports
                             +----------+ +----------------+
                                    |
                                    v
                               lake (Parquet, on demand)
```

### Binaries

TSIGMA splits into binaries only where workloads scale differently
([ADR-0010](adr/0010-binaries-split-where-workloads-scale-differently.md)):

- **tsigma.** Every instance runs the same binary. One instance is elected leader and
  is the **core**; every other instance is **api**
  ([ADR-0011](adr/0011-core-ha-elects-one-leader.md)). A single instance is both. HA
  deployments run three or more, and elect through NATS by default.
- **poller.** One binary per controller type, such as `poller-maxtime`
  ([ADR-0008](adr/0008-the-poller-is-a-separate-stateless-binary.md)). Run as many
  instances as polling needs.
- **ui.** Serves the user interface, talks only to the api, and owns no data.
- **lake.** Exports event data to Parquet and reads it back. It is started on demand
  ([ADR-0016](adr/0016-parquet-work-runs-in-its-own-on-demand-service.md)).

One installation serves one agency. Nothing in TSIGMA carries a tenant
([ADR-0019](adr/0019-one-installation-serves-one-agency.md)).

## How an event gets in

1. **The core assigns controllers to pollers.** Each poller dials the core and keeps
   one gRPC stream open
   ([ADR-0009](adr/0009-the-core-coordinates-pollers-over-a-stream.md)).
   - Each poller instance has its own credential, bound to a method id such as
     `maxtime`. The poller states its method id when it connects, and the core refuses
     the stream if they differ.
   - The core only assigns a poller controllers of its method id: the signal's own
     `method_id` if it names one, else its controller type's.
   - Controllers are placed through a fixed set of hash slots, balanced by polls per
     second. Slots move only when a poller connects or one has been gone past a grace
     period.
   - Down the stream, the poller gets where to publish, and each controller's complete
     settings: address, credentials, poll interval and timeout, time zone, and last
     high-water mark. Later changes are pushed as they happen.
2. **The poller collects and decodes.** It polls each controller on its own schedule,
   decodes the vendor log into the canonical event format, and converts times to UTC.
3. **The poller publishes to NATS JetStream.**
   - Events go to `cel.<signal>`; a log that will not decode goes to
     `cel_fail.<signal>`.
   - The payload is an OpenPhase `CompactEventBatch` (protobuf).
   - The signal id is an opaque string. In a subject, every byte outside `A-Z`, `a-z`,
     `0-9`, `_` and `-` is written as uppercase `%XX`.
   - Headers carry how it was collected (`Tsigma-Method`, `Tsigma-Decoder`) and the
     OpenPhase protocol version. They never carry a software, firmware or build
     version.
4. **The poller reports its mark.** Only after JetStream acknowledges the batch does
   the poller report the new high-water mark up the stream.
   - It keeps that mark in memory and polls next from it.
   - The core holds the durable copy. Its assignment always replaces the poller's
     mark, and a restarted poller starts from the core's.
   - If the core is unreachable, the poller keeps polling its last assignment.
5. **The core consumes from JetStream** and is the only writer of the event store
   ([ADR-0006](adr/0006-the-core-ingests-only-from-the-bus.md)).
   - It accepts every event and validates only time
     ([ADR-0018](adr/0018-the-core-accepts-every-event-and-validates-only-time.md)).
   - A repeat is a no-op insert. An event repeats only when signal, sequence, time,
     code and parameter all match.
   - Suspect times are flagged, never changed.

Anything that publishes canonical events under a signal identity the core knows is a
source. That includes a TSIGMA poller, a vendor's poller, a sidecar, or a controller
publishing for itself. The core never reaches a device.

## Data ownership

Each part owns its data, not a database
([ADR-0007](adr/0007-each-part-owns-its-data-not-its-database.md)):

- Only a data's owner writes it. Others read through the owner's API or the bus.
- Each owner has its own namespace and its own login. No login holds a grant on
  another part's namespace.
- Owners may share one database server. How many servers to run is a deployment
  choice.

The one exception is lake, which has a read-only login on the core's event tables so
exports do not pass every row through the core.

### Storage

- **Supported databases**
  ([ADR-0012](adr/0012-six-supported-database-configurations.md)): PostgreSQL 18 with
  TimescaleDB is the baseline. PostgreSQL without TimescaleDB, SQL Server, Oracle,
  MySQL and MariaDB are also supported, all behind one storage facade. Code above the
  facade never branches on the database.
- **Retention**
  ([ADR-0013](adr/0013-retention-drops-partitions-and-deletes-in-batches-without-them.md)):
  drops whole partitions where possible, and otherwise deletes in batches.
- **Older data**
  ([ADR-0015](adr/0015-event-data-exports-to-parquet-on-every-configuration.md)): can
  be exported to Parquet in the agency's file store, where any Parquet tool can read
  it.

## Metrics and reports

The core collects and stores; it computes no metrics
([ADR-0017](adr/0017-metrics-are-grpc-plugins-and-browser-webassembly-modules.md)).

- **Metric plugins** (server). Each declares the events it needs, and the core
  streams it every committed batch that contains them, late events included.
  - The plugin owns its own tables and recomputes every time bucket that new events
    touched ([ADR-0014](adr/0014-rollups-recompute-every-bucket-new-events-touched.md)).
  - A slow plugin never holds up ingest.
  - Plugins serve the reports read from their data. The api calls them for reports,
    and the core schedules the ones that run on a timer
    ([ADR-0020](adr/0020-reports-are-served-by-metric-plugins-and-scheduled-by-the-core.md)).
    Keeping reports separate lets an agency choose which ones it runs.
- **Metric modules** (browser). WebAssembly modules draw per-signal charts from
  that signal's events, so a calculation needed on both sides is written once.

## Plugins and the Contract

A plugin is any component built against the TSIGMA Contract rather than TSIGMA's
source: pollers ("methods"), metric plugins, notification, auth and storage. In the
draft Contract:

- **Every plugin dials the host.** The host serves each subsystem's service, and
  plugins are gRPC clients. Whether the operator or the host starts the process is a
  deployment choice, and the connection is the same either way.
- **Identity comes from the token** the plugin authenticates with, never from a
  message field.
- **The method (poller) service** in the Contract is the same assignment stream
  described above. A vendor can write a poller for its own controller type from the
  Contract alone.
- **Trust differs by subsystem.** Methods and notification are safe to take from any
  vendor. Auth and storage are privileged, and the operator must authorize them.
  Validation is never a plugin.

So far only the method service is written this way. The notification, auth, storage
and metric services are still to be written.

## What exists today

The repository is early. Working, tested code covers the ingest path's front half:

| Area | Package | State |
|------|---------|-------|
| Signal configuration and controller types | `internal/core/signals` | in memory; no database yet |
| Slot assignment and per-method-id pools | `internal/core/assign` | done |
| Method stream, core side (the Contract's `tsigma.method.v1`) | `internal/core/coord` | done |
| JetStream stream setup | `internal/core/stream` | done |
| MaxTime poller: fetch, decode, local time to UTC, as an SDK `Source` | `internal/poller/maxtime` | done |
| End-to-end tests (core, pollers, embedded NATS) | `internal/e2e` | done |
| Storage facade: config, engine registry, transactions, purge, partitions, audit, bulk insert | `internal/storage` | done; no migrations or owner tables yet |
| Storage engines: PostgreSQL (with or without TimescaleDB), SQL Server, Oracle, MySQL, MariaDB | `internal/storage/postgres`, `mssql`, `oracle`, `mysql` | done; Bun dialect corrections in [storage-bun-corrections.md](storage-bun-corrections.md) |
| Facade check: analyzer that fails `go test` on database access around the facade | `internal/storage/storagecheck`, `cmd/storagecheck` | done |
| Event store, ingest consumer, time validation | - | not started |
| api, ui, lake, metric plugins, reports | - | not started |

TSIGMA generates no protobuf code of its own. The core speaks the Contract's
`tsigma.method.v1`, imported from the published
[TSIGMA Contract](https://github.com/OpenPhase-Labs-Org/tsigma-contract) module. The bus
conventions (subjects, batches, headers, publishing), the OpenPhase types and the poller
client come from the [TSIGMA SDK](https://github.com/OpenPhase-Labs-Org/tsigma-sdk), the
same SDK a vendor uses to write a poller, so `poller-maxtime` is built exactly as theirs
would be.

## Working in the repository

- Go 1.26. Build: `go build ./...`. Test: `go test -race ./...`. The tests start an
  embedded NATS server, so they need no NATS service.
- The storage engine tests run against throwaway database servers only: PostgreSQL
  clusters from the binaries in `TSIGMA_PG_BIN` (default `/usr/pgsql-18/bin`), and
  SQL Server, Oracle, MySQL and MariaDB in podman containers. Without the binaries or
  podman, or with `TSIGMA_SKIP_CONTAINERS=1`, those tests skip and say why.
- `go test ./...` also runs the `storagecheck` analyzer over the module
  ([ADR-0021](adr/0021-database-access-goes-through-a-facade-built-on-bun.md)). Outside
  `internal/storage` and its engine and test-support packages, it fails on five rules:
  `import` (database/sql, a driver or a Bun dialect), `rawpool` (anything from
  database/sql, including the pool Bun embeds), `rawexec` (SQL text, connections or
  transactions run directly on a Bun DB, Tx or Conn), `querytext` (non-constant text in
  a Bun text parameter) and `safetext` (non-constant text converted to `bun.Safe`). It
  has no allowlist and honours no suppression comment. `go run ./cmd/storagecheck ./...`
  runs it on its own.
- Every change comes with unit tests, and every error is checked, in tests as well as
  code.
- A significant decision gets an ADR before or with the code that depends on it. See
  [ADR-0003](adr/0003-when-a-decision-earns-a-record.md) for what counts, and
  [`adr/template.md`](adr/template.md) for the format.

## Open questions

Each of these is marked open in an ADR or the Contract, and is decided by the
maintainers rather than by an implementation:

- How notification, auth, storage and metric plugins hold their connection to the
  host: one long-lived stream, or a stream plus ordinary calls.
- Token format and environment variables for host-started plugins; TLS requirements
  for plugins on other machines; how the host asks a plugin to shut down.
- How the privileged tier (auth, storage) is enforced, given that a deployment may be
  run by a vendor, an integrator, or an agency.
- How a listening method (one that receives pushed events rather than polling) reports
  that it is ready.
