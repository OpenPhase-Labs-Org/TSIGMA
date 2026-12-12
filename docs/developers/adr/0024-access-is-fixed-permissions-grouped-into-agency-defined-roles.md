---
status: proposed
date: 2026-12-12
decision-makers: jim@openphase-labs.com
---

# Access is granted by fixed permissions, grouped into roles the agency defines

## Context and Problem Statement

Different staff in an agency do different work: some manage users, some configure
signals and devices, some run reports, some only view. The Python baseline had two
roles, admin and viewer, which is too coarse. ATSPM 5.x grants separate permissions
for each area. API keys used by other software, such as MCP servers, need access
limits too.

## Decision Drivers

* An agency gives each person only the access their work needs.
* An agency's org chart does not have to be built into TSIGMA.
* Groups in the identity provider decide access, so the agency manages it in one
  place.
* Software calling the API is limited the same way people are.

## Considered Options

* Fixed permissions per area, grouped into roles the agency defines
* A fixed set of built-in roles
* Admin and viewer only

## Decision Outcome

Chosen option: "Fixed permissions per area, grouped into roles the agency defines",
because it gives fine-grained access without TSIGMA knowing how each agency is
organized.

* TSIGMA defines the permissions, one or more per area, such as users, roles, API
  keys, signals and devices, poller credentials, settings, reports and data. Code
  checks permissions, never role names.
* The agency defines roles, each a set of permissions, and assigns users to roles.
* A role can name groups from an identity provider. A user signed in through that
  provider holds the roles its groups map to, re-evaluated at every sign-in.
* An API key holds roles just as a user does, and never more than the user who
  created it.

### Consequences

* Good, because each agency shapes roles to its own organization.
* Good, because access follows identity-provider groups, so leavers lose access
  where the agency already manages it.
* Bad, because adding a permission is a TSIGMA change, and existing roles do not
  hold it until an administrator adds it.
* Neutral, because TSIGMA ships no default roles beyond the break-glass account's
  full access (ADR-0026).

### Confirmation

Review question: does any code check a role name rather than a permission?

## Pros and Cons of the Options

### Fixed permissions, agency-defined roles

* Good, because it fits any agency.
* Bad, because there is more to set up at first.

### A fixed set of built-in roles

* Good, because it needs no setup.
* Bad, because an agency whose staff don't fit the built-in roles gives someone
  too much access.

### Admin and viewer only

* Good, because it is the simplest.
* Bad, because anyone who configures anything can do everything.

## More Information

* ADR-0019, ADR-0023, ADR-0025, ADR-0026
