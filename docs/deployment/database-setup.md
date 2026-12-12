# Database setup

This guide is for the DBA or operator preparing a database server for TSIGMA. It covers
which databases are supported, what to create before TSIGMA first starts, the privileges
each TSIGMA login needs, and the connection settings TSIGMA will ask for.

Every script below was checked by running TSIGMA's storage conformance suites logged in
as the login the script creates, on the versions listed.

## Supported databases

Choose one ([ADR-0012](../developers/adr/0012-six-supported-database-configurations.md)):

| Configuration | Minimum version | Notes |
|---|---|---|
| PostgreSQL with TimescaleDB | PostgreSQL 18 (19 preferred) | The reference configuration, first to get new features and the most tested |
| PostgreSQL | 18 (19 preferred) | |
| Microsoft SQL Server | 2025 | |
| Oracle AI Database | 26ai | Partitions need the Partitioning option |
| MySQL | 9.7 LTS | |
| MariaDB | 12.3 LTS | Partitions need the `partition` plugin active |

TSIGMA works without partitioning. Where the database cannot partition, old data is
removed by batched deletes instead of dropping partitions
([ADR-0013](../developers/adr/0013-retention-drops-partitions-and-deletes-in-batches-without-them.md)).
TSIGMA detects this when it connects, so nothing needs configuring.

## Namespaces and logins

TSIGMA is made of parts, such as the core, the Parquet exporter and metric plugins. Each
part that stores data **owns** it
([ADR-0007](../developers/adr/0007-each-part-owns-its-data-not-its-database.md)):

- It gets its own **namespace**: a schema on PostgreSQL, SQL Server and Oracle, and a
  database on MySQL and MariaDB.
- It gets its own **login**, which can create and change tables in its namespace and holds
  no grant on any other part's namespace.

The owners can share one database server. How many servers to run is your choice.

**You create each namespace and login before that part first starts.** A TSIGMA login
cannot create namespaces or logins, and is not given the rights to.

The scripts below use these placeholders. Run a script once per owner.

| Placeholder | Meaning |
|---|---|
| `<namespace>` | the owner's namespace name |
| `<owner_login>` | the owner's login name |
| `YOUR_PASSWORD` | the login's password; generate one per login and keep it in your secret store |

Each part's documentation gives its real namespace and login names. Use only lower-case
letters, digits and underscores, starting with a letter, at most 63 characters.

## PostgreSQL

As a superuser, once per server:

```sql
CREATE DATABASE tsigma;
```

Connected to `tsigma` as a superuser, once:

```sql
-- No login may create objects in public. PostgreSQL 15 and later already default to this.
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
```

Then, per owner:

```sql
CREATE ROLE <owner_login> LOGIN PASSWORD 'YOUR_PASSWORD';
GRANT CONNECT ON DATABASE tsigma TO <owner_login>;
CREATE SCHEMA <namespace> AUTHORIZATION <owner_login>;
ALTER ROLE <owner_login> SET search_path = <namespace>, public;
```

The login owns its schema, so it can create its tables, partitions, audit tables and
triggers there, and nothing else.

`public` stays on the search path so the login can call TimescaleDB's functions, which
live there. The login still cannot create anything in `public`.

### With TimescaleDB

Install TimescaleDB for your PostgreSQL version. Use the community edition (Timescale
License): the Apache-2 edition does not include the compression TSIGMA uses.

In `postgresql.conf`, then restart PostgreSQL:

```
shared_preload_libraries = 'timescaledb'
```

Connected to `tsigma` as a superuser, before any owner's first start:

```sql
CREATE EXTENSION IF NOT EXISTS timescaledb;
```

TSIGMA uses TimescaleDB when the extension is installed in its database, and plain
PostgreSQL when it is not. The owner logins need no further grant.

## Microsoft SQL Server

As a sysadmin, once per server:

```sql
CREATE DATABASE tsigma;
```

Per owner, at server level:

```sql
CREATE LOGIN <owner_login> WITH PASSWORD = 'YOUR_PASSWORD', CHECK_POLICY = ON;
```

Then in the `tsigma` database:

```sql
USE tsigma;
CREATE USER <owner_login> FOR LOGIN <owner_login> WITH DEFAULT_SCHEMA = <namespace>;
CREATE SCHEMA <namespace> AUTHORIZATION <owner_login>;
GRANT CREATE TABLE TO <owner_login>;
GRANT ALTER ANY DATASPACE TO <owner_login>;
```

`ALTER ANY DATASPACE` lets the login create the partition functions and schemes its
partitioned tables use. On SQL Server these belong to the database, not to a schema, so
this grant covers the whole database. It is the one place a SQL Server login reaches
beyond its own namespace. It does not give access to other owners' tables or data.

## Oracle

On Oracle a schema is a user. Each owner's namespace and login are one user with the same
name, so `<owner_login>` and `<namespace>` are the same here.

Connected to the pluggable database (PDB) that will hold TSIGMA's data, as an
administrator:

```sql
CREATE USER <namespace> IDENTIFIED BY "YOUR_PASSWORD"
  DEFAULT TABLESPACE USERS
  QUOTA UNLIMITED ON USERS;
GRANT CREATE SESSION, CREATE TABLE, CREATE SEQUENCE, CREATE TRIGGER TO <namespace>;
```

- **Tablespace:** it must use automatic segment space management. Oracle refuses its
  native JSON type, which TSIGMA's tables use, in a manually managed tablespace
  (ORA-43853). `USERS` is automatic by default. `SYSTEM` is not, so never give an owner
  `SYSTEM` as its default.
- **`CREATE SEQUENCE`:** audit tables use identity columns, which Oracle backs with a
  sequence.
- **Partitioning:** needs the Partitioning option. Without it TSIGMA still works and
  removes old data by batched deletes.

TSIGMA connects to the PDB by its service name, such as `FREEPDB1` on Oracle Free.

## MySQL

As an administrator, per owner:

```sql
CREATE DATABASE <namespace>;
CREATE USER '<owner_login>'@'%' IDENTIFIED BY 'YOUR_PASSWORD';
GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER, DROP, INDEX, TRIGGER, LOCK TABLES
  ON <namespace>.* TO '<owner_login>'@'%';
```

Narrow `'%'` to the hosts TSIGMA connects from.

**Binary logging.** It is on by default in MySQL. While it is on, MySQL lets a login create
triggers only if it has `SUPER`, or if the server allows it with this setting. TSIGMA
creates triggers for its audit tables. Set it once, as an administrator:

```sql
SET PERSIST log_bin_trust_function_creators = ON;
```

This is a server-wide setting. Use it instead of granting `SUPER`, which TSIGMA logins
must never hold.

## MariaDB

Per owner, the same as MySQL:

```sql
CREATE DATABASE <namespace>;
CREATE USER '<owner_login>'@'%' IDENTIFIED BY 'YOUR_PASSWORD';
GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER, DROP, INDEX, TRIGGER, LOCK TABLES
  ON <namespace>.* TO '<owner_login>'@'%';
```

- **Binary logging:** off by default in MariaDB. If you turn it on, MariaDB applies the same
  trigger rule as MySQL, and you set `log_bin_trust_function_creators = ON` the same way.
- **Partitioning:** needs the `partition` plugin active. Check with:

```sql
SELECT PLUGIN_STATUS FROM information_schema.PLUGINS WHERE PLUGIN_NAME = 'partition';
```

Configure TSIGMA as `mariadb`, not `mysql`. TSIGMA checks which server it reached and
refuses to start if it is the other one.

## Connection settings

TSIGMA asks for these for each owner. The exact flag or environment-variable names are set
when each part's database configuration is added; this section will name them then.

| Setting | Value |
|---|---|
| Engine | `postgres` (with or without TimescaleDB), `mssql`, `oracle`, `mysql` or `mariadb` |
| Host, port | The server. Default ports: 5432, 1433, 1521, 3306 |
| User, password | The owner's login from the script above |
| Database | PostgreSQL and SQL Server: `tsigma`. Oracle: the PDB service name. MySQL and MariaDB: the owner's `<namespace>` database |
| Namespace | The owner's `<namespace>` |
| Max open connections | The owner's pool size per process. Default 10 |
| Max idle connections | Connections kept open while idle. Default: the max open connections |
| Connection lifetime | How long a connection is used before it is replaced. Default 30 minutes |
| Driver parameters | Options passed to the database driver, mainly TLS (below) |

TSIGMA logs each default it applies when it connects.

### Connections

Every process of every owner keeps its own pool, so the most connections TSIGMA opens is:

```
sum over owners of (processes x max open connections)
```

For example, 3 core processes at the default 10 is 30 connections for the core. Make sure
the server's connection limit (`max_connections` on PostgreSQL and MySQL, `PROCESSES` and
`SESSIONS` on Oracle) covers that total, plus your own administrative connections.

A small pool is usually enough. Raise it when TSIGMA's logs or the server show requests
waiting for a connection, not in advance. TSIGMA does not need a connection pooler such
as PgBouncer in front of the database.

### Encryption in transit

Turn TLS on with driver parameters:

| Engine | Parameters |
|---|---|
| PostgreSQL | `sslmode=verify-full`, with `sslrootcert` naming your CA file |
| SQL Server | `encrypt=true`; `hostnameincertificate` if the certificate names another host. Use `TrustServerCertificate=true` only for testing |
| Oracle | `SSL=true` and `SSL VERIFY=true`; `WALLET` naming the wallet directory when you use one |
| MySQL, MariaDB | `tls=true` to verify the server certificate against the system CAs |

### Fixed by TSIGMA

You don't set these:

- **Times are UTC.** TSIGMA stores every time in UTC with microseconds, whatever the
  server's time zone. On MySQL and MariaDB it sets the session time zone to UTC, and on
  Oracle the driver's server location to UTC, on every connection.
- **No local file loading.** MySQL's `LOAD DATA LOCAL INFILE` is never allowed.
- **Who changed what.** Audit tables record the TSIGMA user behind each change, not the
  database login, so one owner login serves every TSIGMA user.

## Checking the setup

Before starting TSIGMA, log in as each owner login and confirm that:

- it connects to the database named in its connection settings;
- an unqualified `CREATE TABLE` lands in its own namespace, and it can drop that table;
- it cannot create a table in another owner's namespace.
