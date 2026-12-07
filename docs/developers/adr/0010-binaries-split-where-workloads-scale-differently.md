---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# TSIGMA is split into binaries only where workloads scale differently

## Context and Problem Statement

TSIGMA's work scales on different measures: collection with the number of controllers
and how often they are polled, reads with the number of people and systems asking,
and ingest and scheduled work with the volume of events. A single process scales all
of it together; a service per feature multiplies processes, hops, and failure points
without a workload reason. The split has to follow the workloads.

## Decision Drivers

* Each part scales on its own measure, without carrying code it does not run.
* A small installation stays simple to run.
* Splits exist only where workloads differ, never by feature.

## Considered Options

* A binary per distinct workload, with core and api as roles of one binary
* A binary per distinct workload, with core and api as separate binaries
* One binary for everything
* A service per feature
* One binary with roles for everything

## Decision Outcome

Chosen option: "A binary per distinct workload, with core and api as roles of one
binary", because each binary matches a workload that scales on its own measure, and
an instance's role, not its binary, decides what it does within one.

A new binary is added when a new workload scales differently from the existing ones,
and is recorded with that reason. The number of binaries is not fixed. Today they are:

* **tsigma** -- one binary. Every instance runs the same binary, and leadership
  decides its role (ADR-0011):
  * the **leader is the core** -- ingest, poller coordination, scheduled work, and
    every write (ADR-0006, ADR-0009). It holds the read-write connections.
  * **every other instance is api** -- reports, the data API, configuration and
    administration, and auth. It reads with read-only connections and forwards writes
    to the leader (ADR-0006). Adding instances adds api capacity.
  * in a single-instance deployment, the one instance is both.
* **ui** -- serves the user interface, which talks only to the api. Owns no data and
  holds no database login. As many instances as users need.
* **poller** -- one binary per controller type; collects from that type's controllers
  and publishes to the bus (ADR-0008). As many instances as polling needs.
* **lake** -- exports event data to Parquet and reads it back,
  started on demand (ADR-0016).

Every binary is built from one repository and released together. A small installation
runs one instance of each it needs.

### Consequences

* Good, because each binary scales on its own measure, and a scaled instance carries
  only its own code.
* Good, because one binary runs everything in a small installation, and in a large
  one any instance can become the core when the leader is lost.
* Good, because the core and api share code they both need -- signal configuration,
  queries, auth -- without a library boundary between two binaries.
* Bad, because even the smallest installation runs several processes beside the bus
  and the database, and needs packaging that hides it.
* Bad, because any instance may become the core, so every instance holds read-write
  credentials; only the leader may open read-write connections.
* Bad, because every instance must handle changing role while running, from api to
  core.
* Neutral, because each further split needs its own workload reason and record.

### Confirmation

Review: no binary imports another binary's packages except shared libraries, the ui
holds no database login, and no tsigma instance opens a read-write connection unless
it holds leadership.

## Pros and Cons of the Options

### A binary per distinct workload, with core and api as roles of one binary

* Good, because splits follow code footprint, and leadership assigns the role.
* Bad, because api instances carry core code they run only if elected.

### A binary per distinct workload, with core and api as separate binaries

* Good, because an api instance carries no core code.
* Bad, because core and api share most of their code, and splitting them adds an
  artifact for little reduction in footprint, and loses failover by election.

### One binary for everything

* Good, because it is the simplest to deploy.
* Bad, because every scaled instance carries everything, and scaling polling scales
  reports with it.

### A service per feature

* Good, because each feature deploys alone.
* Bad, because it adds processes and network hops with no workload reason, and the
  services end up depending on each other.

### One binary with roles for everything

* Good, because there is one artifact to build and release.
* Bad, because a scaled poller instance carries the core, api, and ui.

## More Information

* ADR-0006
* ADR-0007
* ADR-0008
* ADR-0009
* ADR-0011
* ADR-0016
