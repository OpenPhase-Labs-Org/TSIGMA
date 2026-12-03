---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# tsigma instances elect one leader, which is the core, through an external coordination service

## Context and Problem Statement

Three of the core's roles must run in exactly one place at a time: ingest, so each
signal's events are processed in order; poller coordination, so no controller is
assigned twice; and scheduled work, so no run happens twice (ADR-0010). A single tsigma
instance meets that trivially but stops all three when it fails. Several instances
need a way to agree which one runs them that cannot leave two in charge.

## Decision Drivers

* Never two leaders, including during a network partition.
* A failed leader is replaced without an operator.
* TSIGMA does not implement consensus itself.
* A small installation can still run one instance.

## Considered Options

* Elect one leader through an external coordination service; the leader runs ingest,
  coordination, and scheduling together
* Consensus implemented inside the core
* A lock in the database
* Roles placed on instances by static configuration
* Ingest elected separately from coordination and scheduling

## Decision Outcome

Chosen option: "Elect one leader through an external coordination service; the leader
runs ingest, coordination, and scheduling together", because it gives automatic
failover without split brain and without consensus code in TSIGMA.

* A high-availability deployment runs **three or more** tsigma instances, so a
  majority always exists and a partition cannot produce two leaders.
* Every instance takes part. The instances elect one leader through an external
  coordination service, behind a small interface: NATS by default, since every
  installation runs it; etcd or another service where an installation prefers.
* **The leader is the core.** It runs ingest, poller coordination, and
  scheduling together, and takes every write. Every other instance is api (ADR-0010).
* When the leader is lost, an api instance is elected and becomes the core.

A single instance, with no election, is a supported deployment. Whether to run
one instance or three or more is a deployment decision, not a requirement.

### Routing

Each instance reports its role on two health endpoints, the way Patroni does for a
database cluster:

* `/leader` answers success only on the leader. Writes are routed to it.
* `/api` answers success only on an api instance. Reads are routed to the api
  instances. The leader serves reads only when no api instance is available.

An instance that receives a write but is not the leader forwards it to the leader; a
leader that loses leadership stops writing before it does so.

On virtual machines or bare metal, a load balancer such as HAProxy routes on these
endpoints, with the leader as a backup server for reads. On Kubernetes, the leader
labels its own pod, and a write Service selects that label; readiness alone cannot do
this, because it is one answer per pod, not per Service.

### Consequences

* Good, because a leader's failure is recovered without an operator, and the bus holds
  events until the new leader resumes ingest.
* Good, because one leader runs all three single-place roles, so there is one election
  and one place to look.
* Good, because TSIGMA carries no consensus code.
* Bad, because ingest shares the leader's resources with scheduled work, such as
  retention or export runs.
* Bad, because high availability depends on the coordination service's own
  availability.
* Neutral, because every instance must be able to become the core, so each carries
  the core's code and credentials.
* Good, because ingest and scheduled work do not share the leader with report reads
  while any api instance is up.
* Neutral, because routing relies on health endpoints and a load balancer, or on
  Kubernetes Services, that the installation provides.

### Confirmation

Review: no core work starts without holding leadership, and it stops when leadership
is lost. A test partitions the instances and shows at most one leader. `/leader`
succeeds on exactly one instance, and `/api` never succeeds on the leader.

## Pros and Cons of the Options

### Elect one leader through an external coordination service

* Good, because it reuses a quorum the installation already runs.
* Bad, because it adds a dependency on that service for failover.

### Consensus implemented inside the core

* Good, because it needs nothing outside TSIGMA.
* Bad, because consensus is hard to get right, and its bugs surface only under failure.

### A lock in the database

* Good, because the database is already there.
* Bad, because leadership then depends on the database's own availability, and a lock
  outliving its holder can stall every single-place role.

### Roles placed on instances by static configuration

* Good, because it is the simplest.
* Bad, because a failed instance's roles stay down until an operator moves them.

### Ingest elected separately from coordination and scheduling

* Good, because ingest never shares a node with scheduled work.
* Bad, because two elections create states where one leader is present and the other
  is not, each needing its own handling.

## More Information

Open: on Kubernetes, how the leader serves reads when no api instance is available. A
Service has no backup member, so the read fallback above holds only behind a proxy.
Left until a deployment shows it is needed; the candidates are a reverse proxy in
front of the tsigma pods, the leader labelling itself for reads when it is the only
member, or no fallback, with a minimum number of api replicas.

* ADR-0006
* ADR-0009
* ADR-0010
