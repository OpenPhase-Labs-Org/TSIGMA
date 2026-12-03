---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# One installation serves one agency; there is no tenancy in the database or the application

## Context and Problem Statement

Agencies run TSIGMA themselves; the largest, GDOT, self-hosts it. Some smaller
agencies may have TSIGMA run for them. Serving several agencies from one
installation would put a tenant into every table, every query, every bus subject,
every credential, and every plugin call, and a mistake in any of them would show one
agency's data to another. The Python baseline's plugin contract carried a "tenant
context" for that reason.

## Decision Drivers

* One agency's data can never reach another's through a defect in TSIGMA.
* An installation stays as simple as its one agency needs.
* An agency hosted by someone else runs the same TSIGMA as one that hosts itself.

## Considered Options

* One installation per agency, with no tenancy anywhere
* One installation for many agencies, with a tenant on every row and request

## Decision Outcome

Chosen option: "One installation per agency, with no tenancy anywhere", because
separate installations keep agencies apart by construction rather than by code.

* An installation -- its database, bus, and every TSIGMA binary -- serves one
  agency.
* Nothing in TSIGMA's database or application carries a tenant. Access within an
  installation is the agency's own policy for its own users.
* Serving several agencies means running several installations, whoever runs them.

### Consequences

* Good, because no defect in a query, subject, or plugin can mix agencies' data.
* Good, because no table, request, or plugin call carries a tenant.
* Good, because a hosted agency and a self-hosted one run the same thing.
* Bad, because whoever hosts several agencies runs and upgrades several
  installations.
* Neutral, because sharing data between agencies is an integration between
  installations, through their APIs or buses, not a query.

### Confirmation

Review: no schema, query, bus subject, or plugin message carries a tenant or agency
identifier.

## Pros and Cons of the Options

### One installation per agency, with no tenancy anywhere

* Good, because isolation is structural.
* Bad, because there is one installation to operate per agency.

### One installation for many agencies, with a tenant on every row and request

* Good, because a host operates one installation for many agencies.
* Bad, because every part of TSIGMA has to carry and check the tenant, and any lapse
  exposes one agency's data to another.

## More Information

* ADR-0007
* ADR-0010
