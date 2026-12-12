# Architecture Decision Records

Records of TSIGMA's significant architecture and design decisions, one file per
decision, in the order they were made.

A record states a decision as of its date. It does not describe how the system works
today.

## Index

Numbers are permanent and never reused, so a gap in the sequence is normal.

| # | Title | Status |
|---|-------|--------|
| [0001](0001-why-decisions-are-recorded.md) | Architecture decisions are recorded, and a record states one as of its date | accepted |
| [0002](0002-madr-is-the-record-format.md) | MADR is the record format, numbered sequentially with the number as identity | accepted |
| [0003](0003-when-a-decision-earns-a-record.md) | A decision earns a record when reversing it is expensive or constrains work not yet done | accepted |
| [0004](0004-a-record-is-superseded-never-rewritten.md) | A record is superseded, never rewritten, and the test is whether a reader would build differently | accepted |
| [0005](0005-records-are-cited-and-cite-nothing-outward.md) | Documents and code cite records; records cite nothing outward | accepted |
| [0006](0006-the-core-ingests-only-from-the-bus.md) | The core ingests events only from its JetStream subscription | proposed |
| [0007](0007-each-part-owns-its-data-not-its-database.md) | Each part owns its data, and parts share an API and the bus, never tables | proposed |
| [0008](0008-the-poller-is-a-separate-stateless-binary.md) | The poller is a separate, stateless TSIGMA binary that polls many controllers | proposed |
| [0009](0009-the-core-coordinates-pollers-over-a-stream.md) | The core coordinates pollers over a long-lived gRPC stream | proposed |
| [0010](0010-binaries-split-where-workloads-scale-differently.md) | TSIGMA is split into binaries only where workloads scale differently | proposed |
| [0011](0011-core-ha-elects-one-leader.md) | tsigma instances elect one leader, which is the core, through an external coordination service | proposed |
| [0012](0012-six-supported-database-configurations.md) | TSIGMA supports six database configurations, with PostgreSQL and TimescaleDB as the baseline | proposed |
| [0013](0013-retention-drops-partitions-and-deletes-in-batches-without-them.md) | Retention drops whole partitions, and deletes in batches where partitioning is unavailable | proposed |
| [0014](0014-rollups-recompute-every-bucket-new-events-touched.md) | Rollups recompute every time bucket that new events touched | proposed |
| [0015](0015-event-data-exports-to-parquet-on-every-configuration.md) | Event data can be exported to Parquet on every configuration, and moves there where native compression is missing | proposed |
| [0016](0016-parquet-work-runs-in-its-own-on-demand-service.md) | Writing and reading Parquet runs in its own service, started on demand over gRPC | proposed |
| [0017](0017-metrics-are-grpc-plugins-and-browser-webassembly-modules.md) | Metrics are gRPC plugins on the server and WebAssembly modules in the browser | proposed |
| [0018](0018-the-core-accepts-every-event-and-validates-only-time.md) | The core accepts every event, and validates only its time | proposed |
| [0019](0019-one-installation-serves-one-agency.md) | One installation serves one agency; there is no tenancy in the database or the application | proposed |
| [0020](0020-reports-are-served-by-metric-plugins-and-scheduled-by-the-core.md) | Reports are served by metric plugins, which always run, and scheduled by the core | proposed |
| [0021](0021-database-access-goes-through-a-facade-built-on-bun.md) | Database access goes through a storage facade built on Bun, and going around it fails the build | proposed |
| [0022](0022-database-drivers-are-pure-go.md) | Database drivers are pure Go, so TSIGMA builds and runs without cgo or a database vendor's client libraries | proposed |
| [0023](0023-users-sign-in-with-local-accounts-or-openid-connect-in-process.md) | Users sign in with local accounts or OpenID Connect, run in-process behind the Contract's auth shape | proposed |
| [0024](0024-access-is-fixed-permissions-grouped-into-agency-defined-roles.md) | Access is granted by fixed permissions, grouped into roles the agency defines | proposed |
| [0025](0025-identity-data-has-its-own-owner-written-by-every-tsigma-instance.md) | Identity data has its own owner, written by every tsigma instance, with sessions that can be revoked at once | proposed |
| [0026](0026-a-break-glass-account-always-exists-and-only-the-cli-creates-or-resets-it.md) | A break-glass account always exists, and only a command-line tool creates it or resets its password | proposed |
| [0027](0027-settings-live-in-the-database-layered-recorded-and-announced-on-the-bus.md) | Settings live in the database, layered, with every change recorded and announced on the bus | proposed |
| [0028](0028-owners-upgrade-their-tables-with-numbered-go-steps-the-facade-applies.md) | Owners create and upgrade their tables with numbered Go steps that the facade applies at startup | proposed |

## Adding a record

Copy [template.md](template.md) to the next number, fill it in, and add a row to the
index.
