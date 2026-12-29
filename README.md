# pgms
[![Discord](https://img.shields.io/badge/Discord-join-5865F2?style=flat&logo=discord&logoColor=white)](https://discord.gg/JKdf7NQucR)

PostgreSQL Management Studio

**pgMS** is a terminal-based PostgreSQL management application, the
PostgreSQL counterpart of [goSSMS](https://github.com/radix29/gossms). It
builds as a single executable for Linux, macOS and Windows, with no
installer, client libraries or separate drivers.

## Installation

```bash
brew install radix29/tap/pgms          # macOS, Linux

# Debian/Ubuntu (amd64, arm64): add the signed APT repository once, then install.
# The key is shared with goSSMS, hence its name.
sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://radix29.github.io/apt/gossms.asc \
  | sudo tee /etc/apt/keyrings/gossms.asc > /dev/null
echo "deb [signed-by=/etc/apt/keyrings/gossms.asc] https://radix29.github.io/apt stable main" \
  | sudo tee /etc/apt/sources.list.d/gossms.list > /dev/null
sudo apt-get update && sudo apt-get install pgms
```

**Direct download:** Windows, Linux and macOS archives (amd64 and arm64) at
**https://github.com/radix29/pgms/releases/latest**. Extract and run `./pgms`
(`pgms.exe` on Windows). `checksums.txt` is signed with
[cosign](https://github.com/sigstore/cosign).

## What it does

- **Connect** to PostgreSQL 15 and later: saved connections with history and
  an encrypted password store, libpq service names, `~/.pgpass`, TLS modes
  (`sslmode`), connection strings and URIs, and an
  [SSH tunnel](#ssh-tunnel) through a bastion host.
- **Color themes**: Dark by default; change it in Tools > Options or on the
  Connect dialog.
- **SQL script folder**: where File > Open and a new query's first Save start
  (Tools > Options; empty is the working directory).
- **File prompts** use the desktop's own file window where there is one (on
  Linux through `zenity`), and pgMS's File dialog over SSH, without a desktop
  or by option.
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
  sequences, extensions, tablespaces, foreign servers, user mappings and server settings,
  and read-only ones for publications (their tables, column lists, row
  filters and what they publish) and subscriptions (their tables' and sequences' sync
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
  column's type, Copy As `INSERT` statements, an `IN (...)` list or a Markdown
  table, and Show Value for JSON, arrays and pictures in `bytea` cells.
- **Find Object** (Ctrl+P): a database's objects by name as you type, by a
  column's name, or by the text of a view's or routine's definition; Enter shows
  one in Object Explorer or opens the definition at the match.
- **Health Report** of a database and its server: invalid, duplicate and unused
  indexes, foreign keys without one, overdue vacuums, transaction ID age,
  sequences about to run out, old transactions, replication slots, security and
  more, by severity, each with its figures and, where there is one, a script to
  fix it that opens in a query window; exported, or as `pgms maint health`.
- **Import, export and copy of data** from Object Explorer: a `.csv`, `.tsv` or
  pgMS `.jsonl` file into a table (any common delimiter, encoding, with or
  without a header row; columns matched and changeable, a preview, TRUNCATE first
  if ticked) or into a new table with its column types guessed; a table or view,
  whole or by WHERE, ORDER BY and columns, to CSV, TSV, JSON, XML or `.jsonl`; a
  table to another
  schema, database or connected server. Each load is one transaction.
- **Script As** and Generate Scripts for every object family; Generate Scripts
  takes all or some objects and, through `pg_dump`, their data.
- **Maintenance**: VACUUM (plain, ANALYZE, FREEZE, FULL), ANALYZE, REINDEX
  (and CONCURRENTLY), CLUSTER, REPACK (PostgreSQL 19: plain, ANALYZE, by an
  index, CONCURRENTLY) and REFRESH MATERIALIZED VIEW from Object
  Explorer, with live progress from `pg_stat_progress_*` and the lock a
  command waits for.
- **Activity Monitor** over `pg_stat_activity`, locks, blocking, I/O,
  waits and command progress (`pg_stat_progress_*`), and on PostgreSQL 19 lock
  statistics and recovery status, with cancel and terminate; top queries from `pg_stat_statements`;
  the server log, followed as it is written, and the deadlocks it records, each
  as its cycle: who waited for which lock, held by whom, running what.
- **Notifications**: what a database's sessions `NOTIFY` on the channels you
  choose, shown as it arrives, filtered and exported.
- **EXPLAIN viewer**: estimated and actual plans as a graph, a tree, JSON,
  text and a sortable node summary; saved and opened as `.json`, and two plans
  compared node by node. What-If Index plans a query as if other indexes
  existed, or without some that do, and compares the plans, building nothing;
  Suggest Indexes looks for B-tree indexes that would lower a statement's
  estimated cost (both need the `hypopg` extension).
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

The footer is a status line (the active query tab's server and database, then
the last message) and, like Midnight Commander's function-key bar,
ten numbered buttons whose actions follow the focused pane (**1Help** and
**10Quit** always; **Alt+1..9** and **Alt+0** press them).

`pgms script.sql` (an existing `.sql` file as the one argument) starts the
interface with that file open in a query panel; the first server you connect
to connects it too. On Linux the desktop launcher declares `.sql` files, so
pgMS is offered under *Open with*.

Keybindings, menus and behaviour follow goSSMS wherever the feature exists in
both. There is also a [command line](#command-line).

## Building from source

With Go 1.27:

```sh
go build -o pgms ./cmd/pgms      # pgms.exe on Windows
```

To build against local checkouts of `pgmo`, `tuikit` and `gokit`, see
[`CONTRIBUTING.md`](CONTRIBUTING.md).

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
Browser sign-in is tested against Azure PostgreSQL and Fabric HorizonDB; Device
Code is not yet verified there
([`docs/open-threads.md`](docs/open-threads.md)).

## SSH tunnel

The Connect dialog's **SSH Tunnel** tab reaches a server only a bastion host
can see: tick **Use SSH tunnel** and give the SSH host, port (22), user and
authentication: **Password**, **Key File** (OpenSSH format, with its
passphrase when encrypted; a PuTTY `.ppk` is refused with the `puttygen`
command that converts it) or **SSH Agent** (`SSH_AUTH_SOCK`; not on Windows).
**Remember SSH Password/Passphrase** saves the secret sealed like the
database password. The first tab's Host and Port are the database as the
bastion sees it (`postgres:5432` in `scripts/ssh_lab.docker.yaml`).

pgMS opens the SSH session itself (no `ssh` client) and runs every
connection of that server through it: Object Explorer, query windows, other
databases, monitors and cancel requests; connections with the same SSH
settings share one session, and a dropped session is replaced on the next
connect. `pg_dump`, `pg_restore` and `pg_dumpall` are refused on it (they
would connect around the tunnel), and a copied connection string does not
include it. The bastion must allow TCP forwarding (`AllowTcpForwarding yes`).

Object Explorer names the bastion after the server (`db1 via bastion (…)`).
Recent Connections ends such a row in `via bastion`, or `key@bastion` and
`agent@bastion` for those sign-ins.

**First connect.** An SSH host pgMS has never seen opens **Unknown SSH Host
Key** with its key type and `SHA256:` fingerprint; the answer defaults to No.
Compare the fingerprint with one obtained through a trusted channel (for
example `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the bastion)
before answering Yes, which pins the key, hashed, in `known_hosts` beside
`config.json`. `~/.ssh/known_hosts` and the system file are read, never
written. A key that later differs is refused, with the `ssh-keygen -R`
command that removes pgMS's pin; a `@revoked` key is refused.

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
| [`RELEASE.md`](RELEASE.md) | What changed in the current release |
| [`CHANGELOG.md`](CHANGELOG.md) | The full history |
| [`docs/upstream.md`](docs/upstream.md) | The sibling commits pgMS is modelled on, and the tuikit change log |
| [`ARCHITECTURE.md`](ARCHITECTURE.md) | Package map, layering, data flow |
| [`docs/cli.md`](docs/cli.md) | The command line: options, output, exit codes, safety |
| [`docs/testing.md`](docs/testing.md) | The PostgreSQL lab clusters used for testing |
| [`docs/verification.md`](docs/verification.md) | How a change is verified |
| [`CONTRIBUTING.md`](CONTRIBUTING.md) | How to contribute |

## Links

- [Discord server](https://discord.gg/JKdf7NQucR)

## Contributors

- [Claudio Ferrari](https://github.com/cferr72)

## License

pgMS is © 2026 Radu Colceriu and licensed under
[GPL-3.0-or-later](LICENSE).
