---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# Batch reports are part of TSIGMA and run in the core or in a job started for the run

## Context and Problem Statement

Per-signal views are metrics (ADR-0017). What remains as reports are runs over many
signals and long ranges that read derived data and produce a document: alerts, the
left-turn gap report, aggregate summaries, scheduled exports. ATSPM runs these as
nightly jobs started from outside its own code, by a task scheduler or a cloud job
runner. They are occasional and can be heavy, and the core also does ingest.

## Decision Drivers

* Reports are part of TSIGMA, not something an agency wires up beside it.
* Every scheduled report runs exactly once.
* A heavy report need not compete with ingest.
* A small installation needs nothing beyond tsigma to run reports.

## Considered Options

* Part of TSIGMA, scheduled by the core, run in the core or in a job started for the
  run
* Always run in the core
* Always run in a separate job
* Left to an outside scheduler, as ATSPM does

## Decision Outcome

Chosen option: "Part of TSIGMA, scheduled by the core, run in the core or in a job
started for the run", because it keeps reports inside TSIGMA while letting a
deployment move heavy runs off the core.

* Reports are TSIGMA's, implemented against the report subsystem of the TSIGMA
  Contract.
* The core schedules them, so each scheduled run happens once (ADR-0011); a report
  can also be requested.
* A run executes either in the core, as a child process, or in a job started for
  that run, such as a pod on Kubernetes, which ends when the run does. Which one is a
  deployment choice.
* Either way, a report reads derived data -- the results of metric plugins -- through
  the api, and never the core's tables directly.

### Consequences

* Good, because an agency gets reports without a scheduler or job runner of its own.
* Good, because a deployment with heavy reports can keep them off the core.
* Good, because a report behaves the same wherever it runs.
* Bad, because the core has to be able to start a job as well as a child process.
* Neutral, because where finished documents are kept, and for how long, is a separate
  decision.

### Confirmation

Review: the core is the only scheduler of reports; a report reads only through the
api; and the same report produces the same document run in the core or in a job.

## Pros and Cons of the Options

### Part of TSIGMA, scheduled by the core, run in the core or in a job started for the run

* Good, because it covers a small installation and a heavy one.
* Bad, because there are two ways to start a run.

### Always run in the core

* Good, because it is the simplest.
* Bad, because a heavy report shares the core with ingest.

### Always run in a separate job

* Good, because reports never touch the core's resources.
* Bad, because a small installation needs a job runner just for reports.

### Left to an outside scheduler, as ATSPM does

* Good, because TSIGMA schedules nothing.
* Bad, because every agency has to build and maintain the schedule, and it lives
  outside the product.

## More Information

* ADR-0010
* ADR-0011
* ADR-0017
