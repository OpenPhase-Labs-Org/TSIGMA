---
status: proposed
date: 2026-12-12
decision-makers: jim@openphase-labs.com
---

# A break-glass account always exists, and only a command-line tool creates it or resets its password

## Context and Problem Statement

When an identity provider is down, or its configuration in TSIGMA is broken, nobody
who signs in through it can reach TSIGMA to fix it. An agency needs one account that
works anyway. The Python baseline seeded a default admin password, which ends up
unchanged in production.

## Decision Drivers

* There is always a way in that does not depend on an identity provider.
* Its password is never in configuration or in a default.
* A lost password can be recovered.
* Every use is visible.

## Considered Options

* Created once by the CLI, password shown once and sealed by the agency, reset by
  the CLI
* Password supplied in startup configuration
* No standing password; the CLI issues a temporary sign-in in an emergency

## Decision Outcome

Chosen option: "Created once by the CLI, password shown once and sealed by the agency,
reset by the CLI", because the password lives only where the agency seals it, and a
lost one is recoverable by someone who already holds the database credentials.

* The break-glass account is a local account with every permission.
* A tsigma command-line command creates it, generates its password and prints it
  once. The agency stores the password sealed, in a vault or an envelope.
* The same command resets the password when it is lost, using the identity owner's
  database credentials. Nothing in the UI or the api can reset it.
* The UI and the api cannot delete, disable or demote it, and no identity provider
  manages it.
* The local sign-in route stays available even where every other user signs in
  through an identity provider.
* Every sign-in with it is flagged in the audit record and sends a notification.

### Consequences

* Good, because no default or configured password exists to leak.
* Good, because a lost password is recoverable without a back door in the UI.
* Bad, because recovering it needs shell access and the identity database
  credentials.
* Bad, because local sign-in is always reachable, so it must be protected against
  password guessing.

### Confirmation

Review question: can any api call change the break-glass account? Test: a fresh
installation has no account until the command is run.

## Pros and Cons of the Options

### Created by the CLI, sealed, reset by the CLI

* Good, because the password is held only where the agency seals it.
* Bad, because recovery needs the database credentials.

### Password in startup configuration

* Good, because it can never be lost.
* Bad, because anyone who can read the deployment configuration can read it.

### No standing password

* Good, because there is nothing to steal.
* Bad, because every emergency needs shell and database access.

## More Information

* ADR-0023, ADR-0024, ADR-0025
