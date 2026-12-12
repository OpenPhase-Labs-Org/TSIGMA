---
status: proposed
date: 2026-12-12
decision-makers: jim@openphase-labs.com
---

# Identity data has its own owner, written by every tsigma instance, with sessions that can be revoked at once

## Context and Problem Statement

Every tsigma instance serves the api, but only the leader is the core, and the api
forwards writes to the core. Signing in writes a session. If the core owned identity
data, nobody could sign in while a new leader was being elected, including during the
outage a break-glass account exists for. Password and API-key hashes are also more
sensitive than anything else TSIGMA stores.

## Decision Drivers

* Signing in works without a leader.
* Disabling a user, or changing their roles, takes effect at once.
* The database login that reaches signal and event data cannot read credential
  hashes.
* Identity can move to an auth plugin later, taking its data with it.

## Considered Options

* A separate identity owner, written by every tsigma instance, with sessions stored
  as rows
* The core owns identity, and every write goes to the leader
* The core owns identity, and sessions are signed tokens with no rows

## Decision Outcome

Chosen option: "A separate identity owner, written by every tsigma instance, with
sessions stored as rows", because it is the only option where signing in survives the
loss of the leader and access can be cut off at once.

* Users, roles, role-to-group mappings, API keys and sessions belong to an
  **identity** owner, with its own namespace and login (ADR-0007).
* Every tsigma instance writes the identity data directly. This is the one exception
  to the api forwarding writes to the core; the database's transactions keep
  concurrent writers consistent.
* A session is a row. The browser holds only an opaque session id, in a cookie the
  page's scripts cannot read. Signing out, disabling a user or deleting a session
  ends it immediately.
* A change to a user, role or API key is announced on the bus, so every instance
  drops what it cached at once.
* The core still owns signals and devices, poller credentials, settings and plugin
  configuration.

### Consequences

* Good, because signing in and checking sessions keep working while the leader
  changes.
* Good, because the core's login holds no grant on credential hashes.
* Good, because a future auth plugin takes over a namespace that is already separate.
* Bad, because the DBA creates one more namespace and login.
* Bad, because identity data has several writers, unlike every other owner's data.

### Confirmation

The identity namespace is reached only with the identity login, and no query from
the core's packages names it. Review question: can anything sign a user in while no
leader is elected?

## Pros and Cons of the Options

### A separate identity owner, written by every instance

* Good, because it survives leader loss and revokes at once.
* Bad, because it is one more owner to provision.

### The core owns identity, writes go to the leader

* Good, because every write still has one writer.
* Bad, because nobody can sign in during an election.

### The core owns identity, sessions are signed tokens

* Good, because signing in writes nothing.
* Bad, because access cannot be cut off before a token expires without a revocation
  list, which is state again.
* Bad, because its main benefit is for single-page apps, and TSIGMA's UI is not one.

## More Information

* ADR-0007, ADR-0011, ADR-0023, ADR-0024, ADR-0026
