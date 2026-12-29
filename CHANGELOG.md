# Changelog

All notable changes to pgMS are documented in this file. Format loosely
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
`RELEASE.md` carries the current release only.

## [0.1.0] - 2026-12-29

The first release: a terminal Management Studio for **PostgreSQL 15 and
later**, the PostgreSQL counterpart of goSSMS. One executable for Linux, macOS
and Windows (amd64 and arm64), with no client libraries or drivers. Built on
pgmo v0.1.0, tuikit v0.3.1, gokit v0.0.4 and gotuipic v0.0.4.

### Added

**Connecting**

- Connect dialog with saved connections, history and an encrypted password
  store; libpq service names, `~/.pgpass`, `sslmode`, connection strings and
  URIs, and named profiles with an operation ceiling.
- SSH tunnel through a bastion host (password, key file or agent), with host
  key pinning.
- Microsoft Entra MFA (browser) and Device Code sign-in for Azure PostgreSQL
  and Fabric HorizonDB.

**Object Explorer and Details**

- Every object family, two tree styles, Group by Schema, folder filters and
  drag to the editor.
- Object Explorer Details with sizes, charts, dependencies ("Used by") and
  tabbed views for schemas, tables, views, routines and roles.
- Properties dialogs, including index fragmentation and server settings.
- New, Rename, Move to Schema and Delete, gated on what the role may do.
- Script As and Generate Scripts, with data through `pg_dump`.
- Find Object (Ctrl+P): by name, column or definition text.

**Query editor**

- PostgreSQL highlighting, PL/pgSQL bodies included; one dedicated session per
  tab, with database, `search_path`, `statement_timeout` and Autocommit
  controls and a visible open transaction.
- IntelliSense that follows `search_path`: DDL, joins from foreign keys, `*`
  expansion, routine parameters, settings and PL/pgSQL names; optional
  underlining of unknown table names.
- Format Document, Find and Replace, Go to Line, Word Wrap and column select.
- Results to grid, text or file; Export Results; Copy As `INSERT`, `IN (...)`
  or Markdown; Show Value for JSON, XML and pictures in `bytea`.
- Optional confirmation of destructive statements.

**Plans and indexes**

- Estimated and actual `EXPLAIN` plans as graph, tree, JSON, text and summary;
  save, open and compare.
- What-If Index and Suggest Indexes (need `hypopg`).

**Data, backup and maintenance**

- Import `.csv`, `.tsv` or `.jsonl` into a new or existing table; export to
  CSV, TSV, JSON, XML or `.jsonl`; copy a table to another connected server.
- Back up, restore and back up globals through `pg_dump`, `pg_restore` and
  `pg_dumpall`, with a local backup history.
- VACUUM, ANALYZE, REINDEX, CLUSTER, REPACK (19) and materialized view
  refresh, with live progress.
- Background Tasks.

**Monitoring**

- Activity Monitor: dashboards, processes, blocking, locks, progress, and on
  PostgreSQL 19 lock statistics and recovery.
- Top Queries over `pg_stat_statements`.
- Server Log viewer with deadlock reports.
- Health Report with fix scripts, and Notifications (`LISTEN`/`NOTIFY`).
- Replication folder, Replication Dashboard and Replication Topology
  (read-only).
- pg_cron jobs: create, change, enable, disable, delete and history.

**Command line**

- Profiles, server, database, object, data, monitoring, security, maintenance,
  job, query and plan commands, with safety classes, an audit log and an AI
  agent guide ([`docs/cli.md`](docs/cli.md)).

**Application**

- Color themes, Options, Picture Viewer, desktop file dialogs, Check for
  Updates, `pgms file.sql`, and recovery of unsaved query text.

### Known limitations

- Entra Device Code is not yet verified against the live services.
- The interface is not yet exercised by hand on Windows.
- `.sql` file association on Linux only.
- SSH Agent authentication is not available on Windows.
