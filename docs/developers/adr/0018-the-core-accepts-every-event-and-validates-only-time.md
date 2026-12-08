---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# The core accepts every event, and validates only its time

## Context and Problem Statement

The core's only input is its JetStream subscription (ADR-0006). A poller, a sidecar,
and a controller that publishes for itself look the same on the bus: each has already
collected and decoded its controller's data into the canonical format before
publishing, and the core has no way to tell from a message which kind of source
published it. The core cannot see how data was fetched, from which device, or through
which decoder, so checks that depend on managing collection -- file provenance,
device addresses, decoder behaviour -- do not belong to it. What remains is to decide
what the core can still check from a message alone, and what it does with a message
that fails.

## Decision Drivers

* No event a source published is lost.
* The core checks only what a message itself carries.
* A finding tells an operator where a problem came from.
* TSIGMA has no authority over controllers; it can state a problem, not fix one.

## Considered Options

* Accept every event; validate only its time
* Validate identity, sequence, time, and content against configuration at the core
* Reject events that fail validation

## Decision Outcome

Chosen option: "Accept every event; validate only its time", because time is the
only property of a message the core can judge, and everything else is either settled
before the message arrives or is a matter of how it is stored.

* **Identity** is the subject. NATS permissions decide which publisher may publish
  to which intersection's subject; the core does not check it again.
* **Every event is stored**, including events for detectors or phases the signal is
  not configured with, and codes or parameters outside the IHR specification, as
  observed.
* **Repeats** are inserted with no effect, as an insert that does nothing on
  conflict. An event repeats only when signal, sequence, time, code and parameter
  all match; the sequence alone is not the key. Missing sequences do not stop anything; gaps
  show in the sequence itself as a measure of completeness, not as a validation
  failure.
* **Time** is stored as observed and never changed. Only the obvious cases are
  flagged, with the batch's clock source:
  * an event time later than the time JetStream received the message;
  * time going backwards, or leaping, between consecutive sequences of an
    intersection;
  * a clock change the controller reports itself.

  A steady offset cannot be told from a message, and TSIGMA does not guess at one.
  Correcting a controller's clock is the agency's; TSIGMA only states that there is
  a problem, and its data from then on shows whether it was fixed.
* A message that does not decode is acknowledged so the stream continues.

### Consequences

* Good, because no published event is withheld or dropped.
* Good, because the core does no work on checks it cannot act on.
* Good, because a time finding names its source.
* Bad, because a controller whose clock is steadily wrong produces data TSIGMA cannot
  flag; its accuracy depends on the agency's own time management.
* Bad, because events for unconfigured detectors are stored alongside configured
  ones; reads that need only configured detectors filter them.
* Neutral, because checks that need a device, such as detecting a replaced
  controller, belong to whatever collects from that device.

### Confirmation

Review: the core rejects no decoded event; a repeated intersection and sequence
changes nothing; the only findings the core attaches at ingest are the obvious time
cases; and no code, in TSIGMA or its poller, changes an event's time.

## Pros and Cons of the Options

### Accept every event; validate only its time

* Good, because it is simple and loses nothing.
* Bad, because content problems surface only in the metrics that read the data.

### Validate identity, sequence, time, and content against configuration at the core

* Good, because more problems are flagged in one place.
* Bad, because identity is already settled by NATS, sequence handling is storage
  behaviour, and unconfigured content must be accepted anyway.

### Reject events that fail validation

* Good, because the store holds only clean data.
* Bad, because it loses the evidence of what a source actually sent.

## More Information

* ADR-0006
* ADR-0009
