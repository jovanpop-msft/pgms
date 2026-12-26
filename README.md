# pgms
PostgreSQL Management Studio

**pgMS** is a terminal-based PostgreSQL management application, the
PostgreSQL counterpart of [goSSMS](https://github.com/radix29/gossms). It
builds as a single executable for Linux, macOS and Windows, with no
installer, client libraries or separate drivers.

> **Status: in development.** No release exists yet. What remains, in pgMS and its
> library [pgmo](https://github.com/radix29/pgmo), is in
> [`docs/open-threads.md`](docs/open-threads.md).

## What it does

- **Connect** to PostgreSQL 15 and later: saved connections with history and
  an encrypted password store, libpq service names, `~/.pgpass`, TLS modes
  (`sslmode`), connection strings and URIs.
- **Object Explorer** drawn in either of two tree styles, picked per color
  theme in Tools > Options > Tree style: **[+]** expanders (Dark, Light and
  Classic's default) or **lines**, Midnight Commander's connected branches
  (Midnight, Midnight Blue and Norton's default) with `/ Profile (server)` roots, `/Folder` names
  and a click on a branch's connector to expand or collapse it. Group by
  Schema, filters, a Details pane (with
  database, schema, table, materialized view and index sizes, and a
  database's space and row charts, and under Used by what depends on a
  table, view, routine, sequence, type, domain or foreign server, each with its
  definition; under
  the Midnight Blue theme, Midnight Commander's `/..` row and `/Folder` names) and
  Properties dialogs for databases, roles, schemas, tables, views,
  materialized views, indexes (a B-tree's Fragmentation page: leaf density
  and fragmentation from pgstattuple, a recommendation, and Reindex /
  Reindex Concurrently / Analyze at once), functions, procedures,
  sequences, types, extensions, tablespaces, foreign data wrappers, event triggers and server settings,
  and read-only ones for publications (their tables, column lists, row
  filters and what they publish) and subscriptions (their tables' sync
  state);
  New, Rename, Move to Schema and Delete on every family that has them
  (CASCADE only when ticked), each gated on what the connected role may do.
- **Query editor** with PostgreSQL highlighting (function, procedure and `DO` bodies included),
  completion that follows `search_path`, unknown table names underlined
  (an option, off by default), session controls in the title row (database,
  `search_path`, `statement_timeout`, Autocommit off; the active tab's
  database marked in Object Explorer, Use Database on a database node
  to move it there), Find and Replace, Go to Line, Word Wrap, Format Document, results to
  grid, text or file, notices and errors with SQLSTATE, optionally each result
  column's type, and Show Value for JSON, arrays and pictures in `bytea` cells.
- **Script As** and Generate Scripts for every object family.
- **Maintenance**: VACUUM (plain, ANALYZE, FREEZE, FULL), ANALYZE, REINDEX
  (and CONCURRENTLY), CLUSTER and REFRESH MATERIALIZED VIEW from Object
  Explorer, with live progress from `pg_stat_progress_*` and the lock a
  command waits for.
- **Activity Monitor** over `pg_stat_activity`, locks, blocking, I/O,
  waits and command progress (`pg_stat_progress_*`), with cancel and
  terminate; top queries from `pg_stat_statements`;
  the server log.
- **EXPLAIN viewer**: estimated and actual plans as a graph, a tree, JSON,
  text and a sortable node summary; saved and opened as `.json`, and two plans
  compared node by node.
- **Backup and restore** through `pg_dump`, `pg_restore` and `pg_dumpall`: Back Up
  Database... dumps a database to this machine in any of pg_dump's formats
  (custom, directory with parallel jobs, tar, plain SQL), schema or data
  only, limited to schemas and tables, compressed with gzip, lz4 or zstd,
  a plain script with or without owners, drops and CREATE DATABASE,
  as a Background Task whose progress is pg_dump's own;
  Restore Database... reads an archive (custom, directory or tar) with
  `pg_restore --list`, then restores it into an existing database, a new one,
  or with `--create` the dumped database itself — clean, if-exists, single
  transaction, parallel jobs, schema or data only, as another role, without
  owners, privileges, comments or tablespaces;
  Back Up Globals... (a server) writes the cluster's roles and tablespaces,
  which a database's dump leaves out, through `pg_dumpall --globals-only`
  as an SQL script for psql — with or without role passwords.
  PostgreSQL keeps no record of these runs, so pgMS keeps its own on this
  machine: View Backup History (a database or a server) lists the backups
  it ran, whichever address reached the server; Restore Database...'s History picks an archive from them, and
  Database Properties shows the last one.
- **Replication** (read-only): the server's Replication folder lists the
  cluster's replication slots, each database its Publications and
  Subscriptions, with their settings in Details; Show Dashboard on any of
  them opens the Replication Dashboard — primary or standby and its WAL
  position, the WAL senders and their lag, the slots and the WAL each holds
  back, the subscription workers and their errors, refreshed every few
  seconds; Enter goes from a sender or a subscription to its slot and back.
- **Replication Topology** (read-only): Tools → Replication Topology opens
  a snapshot of selected registered monitoring sessions across servers.
  See [Replication Topology](docs/replication-topology.md) for views,
  keyboard controls and the meaning of inferred and stale observations.
- **pg_cron** where installed: the server's pg_cron folder lists the jobs
  (their schedule, command, database, user and last run in Details) and
  Job History their runs; New Job..., Enable/Disable Job and Delete Job...
  schedule, switch and unschedule them, Job Properties changes one
  (cron.alter_job) and lists its runs, View History reads them into a
  query window.

The footer is a status line and, like Midnight Commander's function-key bar,
ten numbered buttons whose actions follow the focused pane (**1Help** and
**10Quit** always; **Alt+1..9** and **Alt+0** press them).

`pgms script.sql` (an existing `.sql` file as the one argument) starts the
interface with that file open in a query panel; the first server you connect
to connects it too. On Linux the desktop launcher declares `.sql` files, so
pgMS is offered under *Open with*.

Keybindings, menus and behaviour follow goSSMS wherever the feature exists in
both. There is also a [command line](#command-line).

## Building from source

During development pgMS builds against sibling checkouts of `pgmo`, `tuikit`
and `gokit` (`replace` directives in `go.mod`); see
[`CONTRIBUTING.md`](CONTRIBUTING.md).

```powershell
go build -o pgms.exe ./cmd/pgms
```

## Microsoft Entra sign-in

Server-root Connect offers **Microsoft Entra MFA** (browser) and **Microsoft Entra
Device Code** for Azure PostgreSQL and Fabric HorizonDB. Enter the explicit endpoint,
port, database and authorized PostgreSQL user. **Tenant ID and Client ID are optional:**
leave both blank to use the Azure Identity SDK's built-in development application and
`organizations` authority for work/school accounts. This follows goSSMS's default
public-client approach, without copying its SQL Server-specific tenant discovery.
The SDK recommends a registered application for production; enter its Client ID and,
for a single-tenant app or a specific resource tenant, Tenant ID as overrides.
No Azure CLI installation or persistent SDK cache is needed.
Device Code shows the provider URL/code in a dialog with Copy Code and Cancel Sign-in;
provider SSO can satisfy sign-in. pgMS does not force a new MFA challenge.

Fabric accepts canonical HorizonDB hosts, including daily endpoints, and only the
`postgres` database. Use the creator identity and exact service-provided user.
Blank Token Scope uses `https://ossrdbms-aad.database.windows.net/.default`,
as confirmed by the HorizonDB connection sample's `--resource-type oss-rdbms`.
A nonempty Token Scope remains an explicit override; pgMS never retries another
audience automatically. Both services require verified
TLS; supply a CA through the existing field when necessary. Conflicting driver or
trust-store environment settings are rejected before sign-in.

Only one Entra attempt/workspace is supported; ordinary workspaces can coexist.
Entra credentials and fields are unsaved: no profiles/history, connection strings or
external tools, including `pg_dump`. The in-process scripting engine remains available.
There is no token renewal: a physical connection needs at least 60 seconds of token
lifetime, while expiry alone does not close an established session.

Recover from a lost Entra session with server-root Disconnect/Connect, then open a
**new query tab** and copy SQL manually from old tabs. Disconnect preserves editor text
and displayed query results but ends workspace sessions; old tabs are not reattached.
Cancel is available during the five-minute sign-in and separate connection phase:
two minutes for HorizonDB preview, 30 seconds for Azure PostgreSQL.
Acceptance against the live services is still pending
([`docs/open-threads.md`](docs/open-threads.md)).

## Command line

Any argument but `--version` runs one command and exits, never the
interactive UI: `pgms profile test dev`, `pgms query run -p dev --file
report.sql -o json`. Profiles are the connections named in the Connect
dialog (Profile...); a script is classified before it connects and refused
above `--allow` (read by default) or the profile's ceiling. `query parse`
checks a script on the server and `plan estimated`/`plan actual` digest its
`EXPLAIN` plans, without keeping what they ran. AI agents start
with `pgms agent guide`. The contract — options, output formats, exit codes,
the safety classes — is [`docs/cli.md`](docs/cli.md).

## Documentation

| Document | |
| --- | --- |
| [`docs/upstream.md`](docs/upstream.md) | The sibling commits pgMS is modelled on, and the tuikit change log |
| [`ARCHITECTURE.md`](ARCHITECTURE.md) | Package map, layering, data flow |
| [`docs/cli.md`](docs/cli.md) | The command line: options, output, exit codes, safety |
| [`docs/testing.md`](docs/testing.md) | The PostgreSQL lab clusters used for testing |
| [`docs/verification.md`](docs/verification.md) | How a change is verified |
| [`CONTRIBUTING.md`](CONTRIBUTING.md) | How to contribute |

## License

pgMS is © 2026 Radu Colceriu and licensed under
[GPL-3.0-or-later](LICENSE).
