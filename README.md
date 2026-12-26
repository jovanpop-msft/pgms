# pgms
PostgreSQL Management Studio

**pgMS** is a terminal-based PostgreSQL management application, the
PostgreSQL counterpart of [goSSMS](https://github.com/radix29/gossms). It
builds as a single executable for Linux, macOS and Windows, with no
installer, client libraries or separate drivers.

> **Status: in development.** No release exists yet. What remains, in pgMS and its
> library [pgmo](https://github.com/radix29/pgmo), is in
> [`docs/open-threads.md`](docs/open-threads.md).

## Installation

Available from the first release.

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
  pgMS `.jsonl` file into a table (columns matched and changeable, a preview,
  TRUNCATE first if ticked) or into a new table with its column types guessed;
  every row of a table or view to CSV, TSV, JSON or XML; a table to another
  schema, database or connected server. Each load is one transaction.
- **Script As** and Generate Scripts for every object family.
- **Maintenance**: VACUUM (plain, ANALYZE, FREEZE, FULL), ANALYZE, REINDEX
  (and CONCURRENTLY), CLUSTER, REPACK (PostgreSQL 19: plain, ANALYZE, by an
  index, CONCURRENTLY) and REFRESH MATERIALIZED VIEW from Object
  Explorer, with live progress from `pg_stat_progress_*` and the lock a
  command waits for.
- **Activity Monitor** over `pg_stat_activity`, locks, blocking, I/O,
  waits and command progress (`pg_stat_progress_*`), and on PostgreSQL 19 lock
  statistics and recovery status, with cancel and terminate; top queries from `pg_stat_statements`;
  the server log.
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

## SSH tunnel

The Connect dialog's **SSH Tunnel** page reaches a server that only a bastion
host can see: tick **Use SSH tunnel** and give the SSH host, port (22), user
and authentication — an SSH agent (not on Windows), a key file (OpenSSH
format; a PuTTY `.ppk` is refused with the `puttygen` command that converts
it) or a password, each secret optionally remembered. pgMS opens the tunnel
itself (no `ssh` client); connections through the same bastion and SSH user
share one SSH session. The tunnel carries PostgreSQL only:
`pg_dump`, `pg_restore` and `pg_dumpall` are refused on it, and a copied
connection string does not include it.

**First connect.** An SSH host pgMS has never seen opens **Unknown SSH Host
Key** with its key type and `SHA256:` fingerprint; the answer defaults to
No. Compare the fingerprint with one obtained through a trusted channel (for
example `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` run on the
bastion) before answering Yes. Yes pins the key in pgMS's own hashed
`known_hosts`, beside `config.json`; your `~/.ssh/known_hosts` and the
system file are read, never written. A key that later differs from the pin
is refused with no prompt, and the error prints the command that removes the
old pin, quoted for your platform, e.g. `ssh-keygen -R
'[bastion.example.com]:2222' -f '<config dir>/known_hosts'` (the token is the
bare host on port 22). A conflicting entry in an OpenSSH file is named by file
and line instead, for you to fix there. Run the command only once
you know why the key changed; the next connect asks again.

**Trust-store recovery.** The store has a marker file,
`known_hosts.marker`. A store without a marker (an interrupted first save,
or one copied in) is adopted on the next read. A marker without the store
means pins were lost: every SSH connect is refused (`ssh-trust-store`) until
you delete `known_hosts.marker`, after which each host asks again. A store
or marker that cannot be read, or that another user can write, is refused
the same way; fix the file's permissions or remove it.

**TLS.** A new SSH connection defaults to SSL Mode `verify-full`, which
checks the database server's certificate against the database host name.
Below it the bastion, or anything between it and the database host, could
stand in for the server: the page warns, and the command line prints
`pgms: warning: the SSH profile's TLS mode <mode> is below verify-full`.

**Upgrading.** SSH connections are kept in their own file,
`ssh_connections.json` beside `config.json`, with their saved secrets and
route authorization sealed by `pgms.key`. Older pgMS versions ignore that file
and keep working with `config.json`; close older instances before the first
SSH save. A seal detects an edited file (the connection then needs
**Re-authorize route…**), but it does not protect against a program running
as you, which can read `pgms.key`.

### Troubleshooting

An SSH failure names a typed reason (the CLI's `reason`) and an attempt id.
Send the error dialog's **Save diagnostics…** file
(`pgms-ssh-<attempt>.txt`), or from the command line `pgms … --verbose 2>
ssh-trace.txt` with the `-o json` output; both hold host and user names,
never secrets.

| Reason | Cause | Fix |
| --- | --- | --- |
| `ssh-unsupported` | A setting pgMS does not support: an SSH agent on Windows, a `.ppk` key, a host certificate, a socket-directory database host, an invalid saved record | Change the setting on the SSH Tunnel page (convert a `.ppk` with the printed `puttygen` command) |
| `ssh-tls-conflict` | `sslrootcert=system` with an SSL Mode below `verify-full` | Use `verify-full` (CLI `--sslmode verify-full`) |
| `ssh-unreachable` | DNS, network or firewall between you and the bastion | Check the SSH host and port, and that `ssh` reaches it from this machine |
| `ssh-timeout` | A phase ran out of time: `tcp`, `handshake`, `auth` or `channel` (the trace's `phase`) | Check the bastion's load and network; CLI: raise `--connect-timeout` (at most 30) |
| `ssh-handshake-failed` | No common algorithm (the trace names the family with `neg`/`ours`/`peer`) or a protocol error | Ask the bastion's administrator to enable a modern key exchange, cipher or host-key algorithm |
| `ssh-host-unknown` | The host key is not pinned — including an OpenSSH `known_hosts` entry whose host differs only in case: matching is case-sensitive | Verify the fingerprint and accept it in the TUI (the CLI never pins), or type the host exactly as the OpenSSH entry spells it |
| `ssh-host-key-mismatch` | The host key differs from the pinned or OpenSSH one | Find out why; then run the printed `ssh-keygen -R` command, or fix the named file and line |
| `ssh-host-key-revoked` | The key is marked `@revoked` | Use another key on the bastion; fix the named file and line if wrong |
| `ssh-trust-store` | pgMS's `known_hosts` or its marker is unreadable, malformed, not private, or the marker exists without the store | See Trust-store recovery above |
| `ssh-auth-failed` | The bastion refused the key, passphrase or password | Check the SSH user and credential |
| `ssh-auth-unsupported` | The bastion asked for MFA, a one-time code or another method pgMS does not support, or accepted no credential | Use a key file or password the bastion accepts |
| `ssh-secret-missing` | A remembered passphrase or password is not available (no key file, or the CLI, which never prompts) | Connect once in the TUI with the secret remembered |
| `ssh-route-not-authorized` | `ssh_connections.json` was edited or copied from elsewhere | Check the connection, then **Re-authorize route…** in the Connect dialog |
| `ssh-forwarding-refused` | The bastion forbids TCP forwarding (`AllowTcpForwarding`, `PermitOpen`) | Ask its administrator to allow forwarding to the database host and port |
| `ssh-target-unreachable` | The bastion could not reach the database host and port | Check the database host as the bastion resolves it, and its firewall |
| `ssh-channel-refused` | The bastion refused the channel for another reason, or the tunnel was lost | Retry; Query > Reconnect after a lost tunnel |
| `ssh-channel-limit` | 64 PostgreSQL connections already share the SSH session | Close query windows or monitors on that server |
| `ssh-service-stub` | pgMS could not write its private connection-service file | Check that the configuration directory is writable and private |

A failure after the tunnel is up (TLS, certificate name, PostgreSQL login)
is reported as a PostgreSQL error; its trace line says `phase=pg`.

## Command line

Any argument but `--version` runs one command and exits, never the
interactive UI: `pgms profile test dev`, `pgms query run -p dev --file
report.sql -o json`. Profiles are the connections named in the Connect
dialog (Profile...); an SSH profile dials its tunnel but never prompts or
pins a host key. A script is classified before it connects and refused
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
