---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# Each part owns its data, and parts share an API and the bus, never tables

## Context and Problem Statement

TSIGMA is a platform that ingests and stores signal data, with applications on top of
it -- reports, metrics, and monitoring -- that all work from the same events. When
parts share tables, any part can overwrite another's data, a schema change in one
breaks every reader, and a hand-off through the database turns separately deployed
services into one system that cannot be changed piece by piece. Giving each part its
own database instead would store the raw events once per reader.

## Decision Drivers

* Every piece of data has exactly one writer.
* A part can change how it stores its data without breaking any other part.
* Raw events are stored once.
* A small installation runs on one database server.

## Considered Options

* Each part owns its data, shared only through its API and the bus
* One shared database that every part reads and writes
* A database per part

## Decision Outcome

Chosen option: "Each part owns its data, shared only through its API and the bus",
because it gives every piece of data one writer without copying the raw events per
reader.

A part owns its data: the tables, their schema, and every write to them.

* Only the owner writes its data. Another part reads it through the owner's API or
  the events the owner publishes on the bus.
* An owner's data lives in its own namespace, reached with its own login: a schema
  where the database server has them, or a separate database on the same server
  where it does not. No part's login holds a grant on another part's namespace.
* A part that needs another's data in a different shape keeps its own derived copy,
  built from that API or bus, and owns the copy.

One exception: wherever export of event data to Parquet is turned on (ADR-0015),
lake holds a read-only login on the core's event tables,
so it can export them without the rows passing through the core (ADR-0016). It never
writes them; the core removes exported rows.

A plugin that keeps data of its own, such as a metrics platform plugin (ADR-0017), is
an owner like any other part: it writes its own namespace with its own login, and is
given no access to another part's.

Owning data is not owning a database. Owners may share one database server; how many
servers an installation runs is a deployment choice, not an architectural one.

### Consequences

* Good, because no part can overwrite another's data, and the database's grants
  enforce it rather than discipline.
* Good, because a part changes its schema without coordinating with its readers.
* Good, because a small installation runs one database server, and a large one moves
  owners onto separate servers without changing code.
* Good, because the rule needs only a namespace and a login per owner, which every
  supported database server provides.
* Bad, because a read that crosses owners goes through an API, which is slower than a
  join; bulk reads of raw events depend on that API being built for volume.
* Bad, because data one part derives and another needs is held twice, once per owner.
* Neutral, because reporting across owners uses an API or a derived copy, never a
  query across namespaces.

### Confirmation

Each part's database login holds grants on its own namespace only, except
lake's read-only grant on the core's event tables. Review question: does any
query name a namespace its part does not own, other than that export?

## Pros and Cons of the Options

### Each part owns its data, shared only through its API and the bus

* Good, because ownership is enforced by the database, not by convention.
* Bad, because every cross-owner read needs an API that serves it.

### One shared database that every part reads and writes

* Good, because any part can join any data directly.
* Bad, because every part depends on every other part's schema, and nothing stops one
  part overwriting another's data.

### A database per part

* Good, because it isolates parts completely.
* Bad, because every reader of the raw events stores its own copy of the largest data
  set in the system.

## More Information

Open, to be settled while building: whether owning data means others never read it,
or only that each part alone writes it while others read what it publishes, such as
a plugin reading TSIGMA's configuration and past events, or the api reading a
plugin's report results.

* ADR-0006
* ADR-0015
* ADR-0016
* ADR-0017
