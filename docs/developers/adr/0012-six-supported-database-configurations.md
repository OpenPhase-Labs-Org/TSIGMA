---
status: proposed
date: 2026-12-03
decision-makers: jim@openphase-labs.com
---

# TSIGMA supports six database configurations, with PostgreSQL and TimescaleDB as the baseline

## Context and Problem Statement

Agencies run the databases their IT departments mandate. Many run PostgreSQL, some
are required to use Microsoft SQL Server or Oracle, and some run MySQL or MariaDB.
Event volume at state scale is in the billions of rows a day, which is where
time-series features such as hypertables, compression, and continuous aggregates
matter most, and where TimescaleDB provides them. TSIGMA has to run on the database
an agency already has without that choice reaching into reports, the API, or ingest.

## Decision Drivers

* An agency is not excluded by its database standard.
* One build of TSIGMA serves every supported database; no fork per database.
* The best-supported path uses the features that make state-scale volume practical.
* Code above the storage layer does not know which database it is running on.
* A feature a database lacks degrades in a known, stated way, never silently.

## Considered Options

* Six configurations behind one storage facade, with PostgreSQL and TimescaleDB as
  the baseline
* PostgreSQL with TimescaleDB only
* PostgreSQL only, with or without TimescaleDB

## Decision Outcome

Chosen option: "Six configurations behind one storage facade, with PostgreSQL and
TimescaleDB as the baseline", because agencies keep their mandated database while
the baseline uses the time-series features that state-scale volume needs.

TSIGMA supports the following, each from its current long-term-support release when
this was decided; a short-term release is never the minimum:

* **PostgreSQL 18 with TimescaleDB** -- the baseline: the reference configuration,
  the first to receive a feature, and the most tested;
* **PostgreSQL 18 without TimescaleDB**;
* **Microsoft SQL Server** 2025;
* **Oracle** AI Database 26ai;
* **MySQL** 9.7 LTS;
* **MariaDB** 12.3 LTS.

MySQL and MariaDB are separate configurations; they have diverged too far to be one.

PostgreSQL 18 is the minimum and PostgreSQL 19 is preferred, in both PostgreSQL
configurations. TimescaleDB is used in a release that supports the PostgreSQL version
it runs on.

All database access goes through one storage facade, with one implementation per
database. Code above the facade does not branch on the database. Where a database
lacks a capability the baseline uses, its implementation provides the same result by
other means, or the capability is reported as unavailable when TSIGMA is configured,
never at query time.

### Consequences

* Good, because an agency adopts TSIGMA on the database it already runs.
* Good, because the baseline gets TimescaleDB's time-series features without a
  lowest-common-denominator design.
* Good, because adding or improving a database is contained in its implementation.
* Good, because a current minimum lets every implementation use each database's
  present features rather than work around old releases.
* Bad, because there are six configurations to build and test, and the five that are
  not the baseline will be less proven.
* Bad, because each part that owns data (ADR-0007) has its storage written for six
  configurations.
* Bad, because an agency on an older release, such as SQL Server 2012, upgrades
  before adopting TSIGMA.
* Neutral, because a namespace is a schema on four of them and a separate database on
  MySQL and MariaDB (ADR-0007).

### Confirmation

Review: no code outside the storage facade imports a database driver or writes
database-specific SQL; every supported configuration runs the same test suite, and a
capability that is missing on one is listed for that configuration.

## Pros and Cons of the Options

### Six configurations behind one storage facade, with PostgreSQL and TimescaleDB as the baseline

* Good, because it covers the databases agencies are mandated to run.
* Bad, because of the facade's design cost and six configurations to test.

### PostgreSQL with TimescaleDB only

* Good, because there is one configuration to build and test.
* Bad, because agencies required to run SQL Server, Oracle, MySQL, or MariaDB
  cannot adopt TSIGMA.

### PostgreSQL only, with or without TimescaleDB

* Good, because there is one dialect of SQL.
* Bad, because it still excludes agencies on SQL Server, Oracle, MySQL, or MariaDB.

## More Information

Retention is ADR-0013; rollups are ADR-0014; compression is ADR-0015.

* ADR-0007
