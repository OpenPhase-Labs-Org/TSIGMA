---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# The core coordinates pollers over a long-lived gRPC stream

## Context and Problem Statement

Pollers hold no state of their own (ADR-0008), and several run at once. Something has
to decide which poller polls which controller, hand over what each needs to reach it,
notice when a poller is gone, and keep each controller's high-water mark. The core
already owns signal configuration (ADR-0006), so the question is how pollers and the
core talk.

## Decision Drivers

* Every controller is polled by exactly one poller at a time.
* A poller that stops is noticed and its controllers are reassigned quickly.
* A change to a signal reaches its poller without waiting for a timer.
* An outage of the core never stops collection.
* Controller credentials go only to pollers.

## Considered Options

* A long-lived gRPC stream from each poller to the core
* Pollers ask a request-response API on a timer, holding time-limited leases
* WebSockets from each poller to the core
* Pollers divide the work among themselves through the bus's key-value store

## Decision Outcome

Chosen option: "A long-lived gRPC stream from each poller to the core", because the
connection itself shows liveness, changes are pushed as they happen, and the messages
are typed and checked like the rest of TSIGMA's protobuf.

Each poller opens one stream to the core and keeps it open. Every kind of poller has a
method id, set by the operator, and serves one controller type. Each running instance has
its own credential, and the core's configuration binds that credential to a method id. The
poller states its method id when it connects, and the core refuses the stream when the
credential has no method id or the two differ. Each controller type names the method id
that collects its controllers, and a signal may name another, for example to move a few
controllers to a newer poller. The core assigns a controller only to pollers of its method
id: the signal's own if it names one, else its type's. A controller with neither is
recorded as unpollable and assigned to no one.

* **Down the stream:** where the poller publishes, and the poller's assigned
  controllers, with each one's connection details, credentials, format, poll
  frequency, poll timeout, time zone, and last high-water mark; and every later change
  to them. A controller's settings are its type's defaults with the signal's own on
  top, so the poller receives them complete.
* **Up the stream:** each controller's new high-water mark once the bus has
  acknowledged its events, poll results, and health.

Within each method id, the core assigns controllers through a fixed set of hash
slots, as Redis and Valkey clusters do. A controller's slot is a hash of its signal id,
so placing a new controller or checking who polls one is a lookup, never a rebalance.
The core assigns slots, not controllers, to the connected pollers, balancing them by
load: a slot's weight is the polls per second of the controllers in it, so a slot of
controllers polled every minute weighs more than one polled every five. Slots move only
when a poller connects, which takes a share of the load and, among slots with no
controllers yet, an even share of the slots, so controllers added later spread across
pollers; or when a stream has been gone past a short grace period, whose slots go to the
remaining pollers. Adding, removing, or polling a controller moves none.

The core keeps each controller's latest poll state - its high-water mark, last
successful poll, consecutive errors and silent polls, and last error - and a history of
failed polls. A controller that cannot be polled at all, because of its configuration,
is recorded there too, with the reason. The high-water mark is the last event time, where
the next poll starts; with it the core keeps the highest event sequence collected, so lost
events show as a gap in the sequence when a controller is not polled often enough.

Between polls, a poller polls each controller from the mark its last poll reached, held
in memory only; any assignment from the core replaces it. If its stream drops, a poller
keeps polling its last assignment, reconnects, and reports the high-water marks it held
back.

Credentials are stored encrypted by the core and sent only to an authenticated poller
identity, never to a user session.

### Consequences

* Good, because the core knows at every moment which poller polls which controller and
  when each was last collected.
* Good, because a dead poller is noticed when its stream drops, not when a lease runs
  out.
* Good, because the core holds every high-water mark; a poller holds only, in memory,
  the marks its own polls reached since its last assignment.
* Good, because adding a controller costs the same at any scale: the core is sized for
  100,000 controllers and each poller for 20,000 within one five-minute interval, so one
  installation with a few pollers can poll every networked signal in the country.
* Good, because one instance of a method id can carry every controller of that method
  id alone, so an agency running three instances survives losing any two of them.
* Good, because a controller never reaches a poller that cannot decode it, whoever
  wrote that poller.
* Bad, because balancing by slot is only as even as the slots: a slot's weight drifts as
  controllers are added or change frequency, and is corrected only when a poller
  connects or leaves.
* Bad, because the core stores and serves controller credentials.
* Bad, because a poller and the core can briefly disagree on an assignment after a
  reconnect, so two pollers may poll one controller once; the bus's duplicate
  detection absorbs it.
* Neutral, because pollers need a service identity separate from user logins.

### Confirmation

Review: no controller is assigned to two connected pollers, no high-water mark is
advanced before the bus acknowledges, and credentials leave the core only on a poller
stream.

## Pros and Cons of the Options

### A long-lived gRPC stream from each poller to the core

* Good, because liveness, push, and both directions share one connection.
* Good, because messages are protobuf, checked with the same toolchain as the
  TSIGMA Contract.
* Bad, because a long-lived connection needs keepalives and reconnect handling.

### Pollers ask a request-response API on a timer, holding time-limited leases

* Good, because it is the simplest to build.
* Bad, because a dead poller is noticed only when its lease runs out, and changes wait
  for the next request.

### WebSockets from each poller to the core

* Good, because it gives the same push and liveness as a stream.
* Bad, because its messages are untyped unless TSIGMA adds its own framing, and its
  main benefit, reaching a browser, does not apply.

### Pollers divide the work among themselves through the bus's key-value store

* Good, because the core is not involved in polling at all.
* Bad, because signal configuration then has to reach the pollers some other way, and
  the core no longer knows who polls what.

## More Information

* ADR-0006
* ADR-0007
* ADR-0008
