---
status: proposed
date: 2026-12-12
decision-makers: jim@openphase-labs.com
---

# Settings live in the database, layered, with every change recorded and announced on the bus

## Context and Problem Statement

Many of TSIGMA's settings are tuning knobs an agency changes while it runs: poll
intervals, retention, report schedules, plugin settings. A setting read only at
startup needs a restart of every instance to change. Many settings also apply
installation-wide by default and differ for a controller type or a single signal,
as polling settings already do.

## Decision Drivers

* A setting changes without restarting anything.
* A value is set once at the broadest level that fits and overridden only where it
  differs.
* Anyone can see who changed a setting, when, and from what, and put it back.
* A binary can still start before it can reach the database.

## Considered Options

* Startup configuration for what a binary needs to start; everything else in the
  database, layered, recorded and announced on the bus
* Everything in startup configuration
* Settings in the database, re-read by each instance on an interval

## Decision Outcome

Chosen option: "Startup configuration for what a binary needs to start; everything
else in the database, layered, recorded and announced on the bus", because it makes
every other setting changeable while running, from one place.

* **Startup configuration** holds only what a binary needs before it can read the
  database: how to reach the databases and the bus, what to listen on, and its own
  credentials.
* **Everything else is in the database**, owned by its owner (ADR-0007, ADR-0025):
  installation settings, plugin configuration and per-user preferences.
* **Layers.** A setting may be set for the installation, then a controller type, then
  a signal; the narrowest value set wins. Which layers a setting allows is part of
  its definition.
* **History.** Every change records who made it, when, the old value and the new
  one. Restoring an old value is itself a recorded change.
* **Announced on the bus.** The owner publishes a notice after the change commits.
  Instances reload what they cached, and the core pushes changes to pollers and
  plugins, as it does assignments.

### Consequences

* Good, because nothing restarts for a setting change.
* Good, because every change is attributable and reversible.
* Good, because pollers and plugins receive configuration from the core, never from
  the database.
* Bad, because an instance that misses a notice serves a stale value until it
  reloads, so instances also reload when they reconnect to the bus.
* Bad, because settings are no longer in a file an operator can read or diff.

### Confirmation

Review question: does any binary read a tuning setting from startup configuration?
Test: changing a setting reaches a running poller without a restart.

## Pros and Cons of the Options

### Startup configuration plus database settings announced on the bus

* Good, because changes apply at once everywhere.
* Bad, because it depends on bus notices arriving.

### Everything in startup configuration

* Good, because configuration is files under the operator's control.
* Bad, because every change is a restart of every instance.

### Database settings re-read on an interval

* Good, because it needs no notices.
* Bad, because a change waits up to one interval, and every instance queries the
  database on every interval.

## More Information

* ADR-0007, ADR-0009, ADR-0011, ADR-0025
