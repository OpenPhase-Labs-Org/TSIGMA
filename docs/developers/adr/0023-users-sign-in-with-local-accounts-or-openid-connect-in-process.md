---
status: proposed
date: 2026-12-12
decision-makers: jim@openphase-labs.com
---

# Users sign in with local accounts or OpenID Connect, run in-process behind the Contract's auth shape

## Context and Problem Statement

Agencies sign their staff in through Microsoft Entra ID, Google or Okta, and some
need local accounts. The TSIGMA Contract makes auth a privileged plugin subsystem, but
how a plugin is authorized to act as auth is still open in the Contract. TSIGMA needs
sign-in before that question is settled.

## Decision Drivers

* Entra ID, Google, Okta and local accounts all work.
* Sign-in does not wait on the Contract's open privileged-tier question.
* A provider can later move out to an auth plugin without changing anything that
  uses it.
* A provider never asserts an identity TSIGMA cannot check.

## Considered Options

* In-process providers behind a Go interface shaped like the Contract's auth
  subsystem, moving to plugins later
* Auth plugins over the Contract now
* In-process providers for good, without the Contract's shape

## Decision Outcome

Chosen option: "In-process providers behind a Go interface shaped like the Contract's
auth subsystem, moving to plugins later", because it delivers sign-in now and keeps the
plugin boundary intact.

* Two provider kinds run inside tsigma: **local** (username and password) and
  **OpenID Connect**. Entra ID, Google and Okta are configurations of the OpenID
  Connect provider, not separate code.
* OpenID Connect uses the authorization code flow with PKCE, and TSIGMA verifies the
  ID token itself.
* An installation can enable several providers at once.
* The interface mirrors the Contract's auth subsystem: a provider handles its own
  sign-in routes and returns a principal; TSIGMA creates the session, provisions the
  user and writes the audit record. Moving a provider to a plugin changes where it
  runs, not what calls it.

### Consequences

* Good, because sign-in is built now, without settling the Contract's open question.
* Good, because one OpenID Connect provider covers all three identity providers and
  any other that follows the standard.
* Good, because the boundary matches the Contract, so moving a provider out does not
  reshape TSIGMA.
* Bad, because until providers are plugins, adding a non-standard provider means
  changing TSIGMA.

### Confirmation

Review question: does anything outside the auth package depend on which provider
signed a user in, other than the principal it returned?

## Pros and Cons of the Options

### In-process providers behind the Contract's shape

* Good, because it is available now and can move later.
* Bad, because in-process providers run with all of tsigma's privileges.

### Auth plugins over the Contract now

* Good, because providers are separate from the start.
* Bad, because no plugin can be authorized as auth until the Contract decides how.

### In-process providers for good

* Good, because it is the simplest.
* Bad, because a provider TSIGMA does not ship can never be added without changing
  TSIGMA.

## More Information

* ADR-0024, ADR-0025, ADR-0026
* OpenID Connect Core 1.0; RFC 7636 (PKCE)
