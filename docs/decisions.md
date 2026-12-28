# Decisions

Settled decisions and deliberate exclusions, so they are not reopened: what was
decided and why. How the code does it is in the code and `ARCHITECTURE.md`;
command behaviour is in `docs/cli.md`; work left undone is in `open-threads.md`.

## Foundations

Decided with the author. The IDs are stable: code cites them.

| # | Decision | Choice | Why |
|---|---|---|---|
| D1 | Driver | pgx v5 native (`pgxpool`, `pgconn`), not `database/sql` | COPY, interleaved notices, per-statement cancel, `LISTEN/NOTIFY`, OIDs. pgmo's narrow connection interface is what `pgmotest` fakes. |
| D2 | Minimum server | PostgreSQL 15 | The oldest lab cluster; 14 is past EOL. |
| D3 | Modules | Separate, with active `replace => ../pgmo`, `../tuikit`, `../gokit` in development, commented out to tag | gossms's workflow. No `go.work`. |
| D4 | v1 beyond the core | EXPLAIN viewer, backup/restore via `pg_dump`/`pg_restore`, read-only replication, pg_cron jobs, command line | Logical replication writes are P16.3. |
| D5 | Naming | `pgms` / `pgMS`; `~/.config/pgms/config.json` (`%APPDATA%\pgms`); `application_name` `pgMS`, `pgMS - Query`, `pgMS - Activity Monitor`; `pgmo`, `pgmo/pgsql` (stdlib text layer), `pgmotest` | Mirrors goSSMS/gosmo. |
| D6 | Reuse | tuikit (UI), gotuipic (`bytea` pictures), shared homebrew-tap and apt repo | |
| D7 | libpq files | `~/.pgpass` and `~/.pg_service.conf`, plus pgms's AES-256-GCM store | Every PostgreSQL user's habits. |
| D8 | Docs | Mirror gossms and gosmo; `docs/testing.md` is the lab doc, verification is `docs/verification.md` | |
| D9 | Licences | pgmo MIT, pgms GPL-3.0-or-later | As gosmo and gossms. |
| D11 | Non-TUI helpers | Module `gokit`: `fileutil`, `textenc`, `textutil`, `slicex`, `export`, JSON/XML formatters | Shared with gossms; app-neutral, names no consumer. |
| D12 | `pg_dump` runner | pgms `internal/dump` | pgmo stays a pure SQL library. |
| D13 | Object Explorer | One server node; each database on its own lazy pool (capped, LRU) | SSMS parity. |
| D14 | Quoting | Only when needed (`quote_ident`) | What `pg_dump` writes. |
| D15 | Keys | As goSSMS; PostgreSQL-only actions on free keys | |

## Dropped goSSMS features

No PostgreSQL counterpart; do not re-raise without a new feature to point at:
Windows/Kerberos auth (GSSAPI is P16), named instances, SQL Browser, trace
flags, Database Mail, Resource Governor (per-role/database settings instead),
endpoints, mirroring, certificates and keys, Always Encrypted, TDE, audits
(`pgaudit` not in the lab), detach/attach, snapshots, change tracking,
compatibility level, recovery model, files/filegroups (tablespaces), synonyms,
XML schema collections, CLR (languages, extensions), plan guides, Service
Broker, Extended Events, deadlock graphs, Live Query Statistics
(`pg_stat_progress_*`), server missing-index suggestions, Agent alerts,
operators and categories, Azure MI and Fabric DW layouts, `GO`.

## Transactions do not nest

pgmo's `InTransaction` refuses a nested call (`ErrInvalidRequest`), where gosmo
joins: a joined inner "commit" commits nothing and hides where atomicity ends.
Compose steps in one `fn`, with a savepoint for one allowed to fail.

## A scripted transaction is scripted as one

Under `WithScript`, `BEGIN`/`COMMIT` (or `ROLLBACK`) are captured, and what a
real transaction refuses is refused.

## Passwords: SCRAM verifiers, prepared as the server prepares them

pgmo never sends cleartext, only a SCRAM-SHA-256 verifier (psql's `\password`),
whatever `password_encryption` says. It is prepared with PostgreSQL's SASLprep
(NFKC), not pgx's login NFC: where they differ the server and psql win.

## The password placeholder is bare

`PASSWORD <insert password here>`, unquoted: PostgreSQL would accept a quoted
placeholder as a password. Bare, the script fails to parse.

## Names match exactly; typed names are folded first

No case-insensitive fallback (unlike gosmo): `orders`, `"Orders"` and `"ORDERS"`
are three objects. A typed name goes through `pgsql.FoldIdent`.

On the command line, what names an object inside a database folds (`<object>`,
`--schema`, `--name`, `data --columns`). Databases, roles, tablespaces,
applications, `data import`'s file columns, `--index` and jobs are exact, as
libpq and `createdb` take them. So a dialog field is read as SQL and an argument
as libpq reads it. A NOT_FOUND hint alone ignores ASCII case.

## Filters fold typed text, then match exactly

`cust` and `CUST` find `customers`; `"Cust"` finds `Customers` alone. goSSMS's
case-insensitive filter would list objects the same text would not name, and
`ILIKE` under the catalog's `"C"` collation folds ASCII only. `strpos`/`=`, not
`LIKE`. "System" is a `pg_*` or `information_schema` schema.

## Extension members are not system objects

`Origin.IsSystem` and `Origin.Extension` (`pg_depend` `'e'` only) are
independent: a member lives where the user installed it. Its DDL belongs to the
extension, so pgMS marks or hides it by its own flag.

## Routines are three types; their bodies are read on demand

`Function`, `Procedure`, `Aggregate`, each with its own folder; by-name reads
take argument type OIDs (nil → must be unique). Bodies are not listing fields:
pg_catalog's alone are 577 KB and the tree needs none.

## A sequence's last value is read on demand

`Sequence.LastValue`, not a field: `pg_sequence_last_value` returns NULL or
errors by role and version, which a listing could not tell from "never called".

## A trigger is addressed by schema, relation and name

Trigger names are unique per relation only. Its `Origin` is its relation's.

## An extension's members are named, not read

`Extension.Members` returns catalog, OID, kind and `pg_identify_object`
identity: an extension can own kinds with no pgmo family.

## Casts and operators are read by type OIDs, handled by type names

A cast has no name and operators overload, so operand types are the identity:
reads take OIDs, Refs take the type names DDL writes.

## User mappings are read from `pg_user_mappings`, withheld options flagged

The catalog is superuser-only. The view returns NULL for both "none" and
"withheld", so `OptionsHidden` restates its condition. Addressed by server and
role (`""` is PUBLIC).

## Database writes refuse the Server's own database; FORCE is never a default

`Drop`, `Rename` and `SetTablespace` of the connected database are refused, under
`WithScript` too. pgmo first closes its own idle pool on the target.
`WITH (FORCE)` ends other people's sessions: only the user chooses it.

## Role writes leave the server's refusals to it; release gaps are refused

pgmo refuses only what no server takes and what the release cannot write
(16+ `INHERIT`/`SET`/`ADMIN FALSE` on 15: `ErrUnsupportedVersion`). Everything
else is left to SQLSTATEs. Memberships are not mirrored onto the handle: the
server picks the grantor.

## Object writes: CASCADE opt-in, caller SQL as given, silent server leniency refused

CASCADE only when asked. Names are quoted; SQL-by-nature fields (types,
defaults, checks, queries) are written as given; bodies are dollar-quoted. What
a server accepts but ignores (table-level `NOT VALID` in CREATE TABLE) is
refused.

## Privilege writes: one statement per call, an allowlist for privileges, no GRANTED BY

A privilege keyword cannot be quoted, so each securable kind allowlists its own.
Routines are always named with argument types. No DENY. `GRANTED BY` is not
offered (15–18 accept only the current user). Grants are not mirrored, so
"changed from default" compares privileges, not `PrivilegesDefault`.

## Dependencies: folded to the objects a person names, parts kept; definition search as written

Rules, constraints, defaults, triggers, policies and indexes fold into their
object, the piece kept (`Part`, `OwnPart`); sequences are never folded. Database
edges are read on `Database`, shared ones on `Server`. `SearchDefinitions` is
case-sensitive: it is SQL text.

## Scripter: fixed rendering, OR REPLACE as ALTER, no guard blocks, secrets never scripted

Each script pins `search_path`, `standard_conforming_strings`, `DateStyle`,
`IntervalStyle` and float digits as `pg_dump` does. `ScriptAlter` is CREATE OR
REPLACE where PostgreSQL has it, else CREATE. `IfNotExists` is PostgreSQL's own,
never a `DO` guard. Role passwords are a note, mapping secrets the placeholder.
Extension members are not scripted alone.

## Fidelity oracle: pg_dump of both restores, gaps enumerated; materialized views stay WITH DATA

pgmo's database script and `pg_dump --schema-only` are restored and both
re-dumped and diffed; known gaps are `fidelityGaps`, version-gated. Populated
materialized views are scripted `WITH DATA`, so they stay scannable.

## EXPLAIN: always rolled back, unbound, one statement

Rolled back unless `KeepEffects`: a SELECT may write. Sent over the simple
protocol, never bound (a bound NULL falsifies a generic plan), so a second
statement is refused. Options are sent explicitly, except `ANALYZE` only when on
(§ What-If Index).

## Saved connections: libpq fields, a fresh password binding

`config.Connection` holds libpq's fields, not a stored connection string. No
PostgreSQL auth method is saved (the server picks it; a password is never
required). Name: `host,port,database,user` plus service and SSH route.
Passwords: AES-256-GCM, AAD `pgms-connection-v1` over the target fields (and the
bastion), prefix `v1:`; a later binding takes `v2:` and keeps opening `v1:`. No
legacy formats.

## SSH tunnel: pgMS's own SSH session, never a direct dial

- `x/crypto/ssh`, no `ssh` client; cancel requests go through it too.
- One bastion to one host: services, host lists, sockets and Entra are refused.
- Client tools are refused (they would bypass the tunnel).
- `known_hosts` is read, never written. Unknown keys are asked (default No) and
  pinned in pgMS's file; changed or revoked keys are refused; the CLI never
  trusts a new key.
- A refused password is not resent (lockout), so servers asking for more than a
  password are refused. No SSH agent on Windows.

## Entra sign-in: runtime-only, a server-root connection

Nothing is saved and the token stays in the process, so no client tools. One
workspace, no token renewal. TLS verify-full; no retry with another audience.
Persistence is P16.2.

## The Connection String tab is editable

Parsed into the fields on leaving it (users paste `psql` strings). A parameter no
field holds is refused, never dropped.

## Connect is not gated on empty fields

libpq needs nothing: a bare `psql` connects.

## Object Explorer layout: goSSMS's families, system objects in a folder

Not pgAdmin's shape (the author). Folders most-used first (the author). System
objects in a "System …" folder, by `ObjectFilter.System`; families with none
list everything, temporary objects included. Template databases in Template
Databases. Extension members stay in user folders, marked `[extension]`.

## Object Explorer Details re-runs the tree's loaders

One read path per family, so tree and pane cannot disagree. Extra figures (sizes,
counts) are dedicated reads, not wider listings.

## Properties: privileges as grantee × privilege, Script Changes to a query window

One cell per grantee and privilege across grantors, Grantor column naming them.
No DENY; never CASCADE (`db-rules.md`). Script Changes uses `WithScript`;
partial failure is known through `WithStatementObserver`.

## Properties: one Role sheet, no renaming page, folders reload after a write

PostgreSQL has one principal. Rename stays the tree's. Folders reload after
Apply, never after Script Changes.

## Permission gate: PostgreSQL's rules, gated inside the load, no DENY

Ownership, grant option, CREATEROLE/ADMIN, role attributes, SUPERUSER; role
memberships come from one capability read. Pages gate inside their load, where
the owner is known (`db-rules.md` § Permission gating).

## Delete, Rename, Move to Schema: CASCADE asked each time, typed names folded, state withholds before rights

CASCADE is unticked on every showing. A database's Delete is typed confirmation;
databases and roles go one at a time. Rename starts at the old name quoted.
Object state (system, extension, template, connected) withholds before the gate,
so a greyed item never sends the user after a privilege that cannot help.

## New dialogs: one shell, typed names folded, PUBLIC's defaults shown, the CREATE first

The CREATE takes every option it can, then grants and comment; a later failure
still counts as created. Names over 63 bytes are refused, not truncated. Fields
left at default are omitted. Privileges start PUBLIC at its defaults.

## PostgreSQL lexing: one lexer, psql's `;` rule, the server's token edges

One lexer (`internal/sqltext`) for executor, Ctrl+Enter, highlighter and
completion.

- Statements end as in psql (`;` outside parentheses and `BEGIN ATOMIC`); no
  verb cut except in completion. Empty and comment-only ones are dropped; a
  leading block comment is kept (`pg_hint_plan`).
- Ctrl+Enter right after a `;` (or in trailing comment on that row) picks the
  statement it ends, unlike goSSMS. Mouse picking likewise; a blank row picks
  nothing.
- Token edges are scan.l's; `FuzzLexersAgree` pins it to pgmo's. Where 15 and 16
  differ, the newer wins. Any non-ASCII rune is a word rune.

## Highlighting: the server's words, routine bodies as code

- Keywords, types and functions are what the server reports (15 and 18 merged),
  common column names included.
- Routine and DO bodies are coloured as code (the author); PL/pgSQL words only
  in `plpgsql`. With no earlier LANGUAGE clause it is `plpgsql`; a clause after
  the body affects completion only.
- Pair marking: brackets, CASE/END, dollar quotes, BEGIN ATOMIC, PL/pgSQL
  blocks; a closer left of the caret wins; nothing pairs across `;` or into or
  out of a body.
- Only `"` opens completion: `#`, `@`, `$` mean other things.

## Completion: one catalog snapshot, the server's search_path, names exact

- One `Database.Catalog` snapshot per identity and database, system schemas
  included; reloaded once for a later editor.
- The path is `current_schemas(true)`; a tab's own session path replaces it.
  Shadowed or off-path relations are offered qualified.
- Prefix matching ignores case; inserts go through `QuoteIdent`. After a typed
  `"` every inserted part is quoted, and no keywords or grammar-spelled types
  are offered.
- Unknown-table underline is off by default (a stale snapshot misleads).
- Offer only what the server would accept at that position: CTEs hide relations,
  join/ON/constraint/argument/option/setting candidates follow the server's
  rules and version. A statement's target is a table even if a CTE has its name.
- `*` expansion is all or nothing. An INSERT's "all columns" skips generated and
  identity columns.
- Also splits statements at the next verb (the author): a script being written
  lacks `;`.
- PL/pgSQL statements are rewritten into the SQL the server runs; `record` and
  `NEW` fields are unknown, so nothing is offered.
- Keywords are positional and short. A fully typed statement-ending word or name
  is Soft (Enter breaks the line). Enter commits a keyword at an alias position
  (`FROM orders wh⏎` gives `WHERE`); an alias without `AS` needs Escape first —
  gossms's accepted cost.

## Query execution: a session per tab, one statement at a time, stop at the first error

- A tab owns a pool (catalog reads never queue) and a session.
- One statement per extended-protocol call; the first error stops the script
  (`ON_ERROR_STOP`).
- Messages are psql's words (SQLSTATE, LINE/caret, libpq field order; notice
  SQLSTATE only when not 00000). Colours extend gossms's by untranslated
  severity.
- Transaction state is pgconn's `TxStatus`, never inferred. Cancel is a cancel
  request; the session survives.
- `COPY … STDIN/STDOUT` and psql meta-commands are refused before sending (no
  file mapping).

## Results: the server's text, kinds by OID, psql's text layout

- Cells are the server's text, never re-formatted. The type OID decides
  alignment, export kind and Show Value panel.
- Max fetch cancels the statement outside a transaction; inside one, a
  row-limited portal (`portal.go`), so the block survives. A savepoint was
  rejected (some statements fail under one). The cut `INSERT … RETURNING` has
  done all its work and no parallel workers run.
- User type names are read on the tab's session (uncommitted types).
- Results To Text is psql's aligned format (golden-tested), cut at the max column
  width without ellipsis. NULL shows as `NULL`; in CSV it is empty and `""` is
  the empty string.
- Show Value sniffs text only for shapes PostgreSQL's output cannot take.

## Format Document, files, export: goSSMS's, PostgreSQL's words

- One style (goSSMS Standard); statements without rules keep their line breaks.
  No Lowercase option. Dollar-quoted bodies are untouched.
- Keyword case follows `pg_get_viewdef`; names, types and functions keep theirs.
  The guard compares layout tokens.
- Files decode by BOM only; Windows-1252 is the user's pick, never guessed.
  Atomic save keeping encoding and line endings.
- Grid sort compares by type; display only. Export writes what is on screen.
- EmergencySave writes recovered tabs; no automatic restore.

## Session settings: in the connection bar, set_config, psql's AUTOCOMMIT off

- In the connection bar (the author). Picking a database dials a new connection.
- `search_path` and timeout go through `set_config` with bound values, refused
  inside a transaction, and re-applied on the tab's next session. The bar shows
  what `current_setting` reads, not what was set.
- Autocommit off is psql's: implicit `BEGIN` except before commands psql exempts.

## Script As: gossms's table, PostgreSQL's verbs, no USE

- One table (`internal/scripting`) for tree and CLI. ALTER only where CREATE OR
  REPLACE exists.
- DML templates use `<name, type,>` placeholders that fail to parse; generated
  and `ALWAYS` identity columns are left out.
- Maintenance verbs replace Rebuild/Reorganize, collected from pgmo's writes.
- System objects offer only SELECT/CALL templates.
- No database context in the text; the window opens on the right database.
- Routines are identified by argument OIDs. Not gated.

## Generate Scripts: gossms's sheet, a checklist of objects, pg_dump for data

- Not gated. Objects are picked one by one (W129); parts follow their table. A
  missing dependency is a header warning, not added. All ticked means no
  selection.
- pg_dump is a second engine, offered when its major version ≥ the server's.
  Data is pg_dump's alone (pgmo has no data scripter) and goes to a file.
- A pg_dump selection is `--table` with `--strict-names`, so only relations;
  other kinds are refused when definitions are included.
- `\restrict` lines are stripped for the query window, kept in files. UTF8.

## Maintenance: gossms's confirm-then-progress, a session of the run's own

- Verbs in a cascade (Vacuum Full, Reindex Concurrently), not a checkbox dialog.
  No FULL/FREEZE on a database; nothing on system or foreign tables.
- Own session, so its PID picks its progress row and its notices (skipped
  relations are warnings, shown afterwards). Progress once a second, with lock
  holders. No timeout; Cancel is a cancel request.
- Gate: owner (VACUUM/ANALYZE also database owner), or MAINTAIN /
  `pg_maintain` from 17, plus schema USAGE.

## Activity collection: gossms's collector, PostgreSQL's counters, waits as a gauge

- No gate: statistics views are readable by any role. What is withheld without
  `pg_read_all_stats` is counted as Hidden.
- No cumulative wait totals exist, so waits are sampled active sessions by
  `wait_event_type`; idle server processes and WAL sender Activity waits are
  excluded.
- Rates use the server's `statement_timestamp()`; counter resets contribute
  nothing. I/O on 15 comes from `pg_stat_database` and the writers, from 16
  `pg_stat_io`. Cache hit with no lookups is 100%. The monitor's reads count.

## Activity Monitor dashboards: gossms's History and Sample, PostgreSQL's sections

- Four sections per tab, not four tabs, so an instant stays on one screen.
- Latency is an estimate (others' `track_io_timing` is unknown); no write
  latency on 15.
- Checkpoints are counts, not rates. The `dashboard` package is pgms's own.

## Processes and Blocking tabs: gossms's Sessions and Block, over pgmo's reads

- Read on show, R and switch; Auto Refresh off at first. Columns keep
  `pg_stat_activity`'s names; ages use the server's clock.
- Idle Sessions off keeps idle-in-transaction. Blocking reads every process.
- Cancel/Terminate re-read the PID (reuse) and ask, default No.
- Gate: a held role's process or `pg_signal_backend`; superuser and role-less
  processes need superuser; auxiliary processes cannot be signalled (18+:
  `pg_signal_autovacuum_worker`).

## Locks and Progress tabs: two more grids of the same tab, a session read beside each

pgms-only. The views carry no role or query, so `pg_stat_activity` is read
beside them (not a snapshot). Progress is one grid for six views, auto-refreshing
on the dashboard's collector; Locks has no auto refresh. Relations of other
databases are named through that database's pool.

## Top Queries: gossms's Query Store panel, one ranking of pg_stat_statements

- pg_stat_statements has no intervals or plans: one ranking with selectors;
  windows are differences between readings the panel takes itself.
- Read per (connection, database) where the extension is installed.
- Show Plan is EXPLAIN only, `GENERIC_PLAN` for `$N` (16+; refused on 15, since a
  bound value changes the plan). Open in Query Window cannot send unbound `$1`.
- Reset is gated on `CanReset`; a zero query id would reset everything, so
  hidden statements are refused.

## Server Log viewer: gossms's Log File Viewer over the log directory's files

- Format selector (csvlog, jsonlog, stderr preferred in that order); formats are
  never merged.
- No Search dialog: files are read here and the Filter field narrows them; last
  16 MB of each.
- Follow handles truncation and rotation. Rotate... is gated on `CanRotate`.
- Access is stated before reading. One panel per connection, from Tools and the
  server menu; no tree folder.

## Deadlock reports: the server log narrowed, not a panel

PostgreSQL keeps no graph, only the 40P01 log entry, so it is a view (D) of the
log viewer. OIDs are named from today's catalogs, kept beside. English only.
`monitor deadlocks` has no graph options.

## Notifications: a session that only listens

Own session; it does not NOTIFY. Channels are identifiers. A lost session is not
reopened automatically (that would hide a gap). Channels are not saved.

## EXPLAIN plan model: gossms's showplan over pgmo's parser

- Time is wall clock: per-loop × loops, divided below a Gather by its processes.
  Exclusive is inclusive less children, at least zero.
- A SubPlan of the Gather itself is not divided; InitPlans are charged where they
  ran, not where listed.
- Costs are clipped where a parent did not read its children fully. Estimate
  error is per loop, and none for nodes a Limit cut short.
- Names are FORMAT TEXT's. auto_explain plans and UTF-16 files open.

## EXPLAIN plan viewer: gossms's planview, five tabs, shares of time

- Plan, Tree, JSON, Text (rebuilt from JSON, live-tested against the server),
  Summary. Shares are of time when analyzed, else cost.
- Warnings: most own time, worst estimate ≥10×, Seq Scan ≥100,000 rows, disk
  spill.
- Graph layout stays in pgms (not worth a tuikit API).

## Confirm destructive statements: only a WHERE limits, only what stays is asked about

Off by default; a warning about slips, not a guardrail. A join alone is no limit
(PostgreSQL cannot reference the target in USING/FROM joins), so only WHERE
counts. With actual plans, TRUNCATE and DROP are still asked. Temporary tables
named via `pg_temp` or created earlier in the script are exempt. DO, routines and
MERGE are not read.

## Query window plans: EXPLAIN on the session, the actual plan rolled back

- EXPLAIN runs on the tab's session (temp tables, path, transaction), never the
  pool; always rolled back (savepoint inside a block).
- An actual plan replaces the rows: running twice would write twice. Statements
  EXPLAIN cannot take run and are kept.
- A writing script asks first, default Yes. The estimated plan skips what
  EXPLAIN cannot take and runs nothing.
- Plans merge into one JSON array with Query Text.

## Plan comparison and plan files: gossms's Compare Showplan, a .json plan

- Nodes pair by type, strategy, subplan and what they read; roots always pair.
- Times are never compared per node. No Query Store entry point.
- Plan files are `.json` (no private extension, other tools read it); a `.json`
  opens as a plan only if it parses as one.

## Client tools: one configured directory, else PATH, else the usual install directories

One directory for all three tools; when set it is the only place looked, so a
typo is reported. Older-than-server clients are refused, rechecked each run.

## Client tool credentials: the run's own password file, named by passfile

A 0600 temp file named by the `passfile` keyword (beats `PGPASSFILE`), never the
command line or `PGPASSWORD`; an inherited `PGPASSWORD` and a service entry's
password are neutralised. `sslpassword` is refused.

## Backup dialog: gossms's dialog over pg_dump, a staging path, no prompt

- No Script; Validate shows the command line. Destination is local.
- Dump to a staging path, renamed on success: pg_dump truncates before it
  connects. `--no-password` always (a prompt would draw on the TUI).
- Progress is `--verbose` lines, no percentage.
- Include patterns use `--strict-names`; an unmatched exclude is asked about in
  the TUI and warned in the CLI (the author), matched by pg_dump itself.

## Restore dialog: gossms's dialog over pg_restore, the target created or recreated, refusals greyed

Local archive, format sniffed first. A missing target is created from template0.
pg_restore's refusals are greyed in the form. Progress is a share of the `--list`
entries. A restore continues past failed statements and then fails, except the
benign `transaction_timeout` warning.

## Backup and restore switches, and Validate's quoting

Plain-script switches are refused for archives (pg_dump ignores them silently).
Data-only contents need existing tables. Quoting is POSIX or cmd, not
PowerShell. No blank form rows (80×24).

## Back Up Globals: its own dialog on a server, an SQL script, passwords left out for a role that cannot read them

Globals are cluster-wide and pg_dumpall writes SQL only. Only superusers read
passwords, so others get `--no-role-passwords`. Staged, 0600.

## Backup history: gossms's msdb consumers over a local file

`backup_history.json` (0600), not in config.json (which holds passwords).
Successes only. Matched by system identifier or host:port (the author).

## Replication: read only, a database's folders, a dashboard and a topology

- v1 is read only (D4). Publications and subscriptions are database folders;
  slots are under the server's Replication folder.
- One cluster-wide Replication Dashboard per connection; Enter drills between a
  consumer and its slot.
- Members are Properties pages, not folders.
- Topology (`docs/replication-topology.md`) borrows open connections, connects to
  no discovered endpoint, and leaves unmatched peers unresolved.

## Foreign servers and user mappings nest under their wrapper

pgAdmin's nesting. Mappings have no name and Delete has no CASCADE. Password
options are masked, never read back; withheld options read `(hidden)` and make
the page read-only. Options are name/value, as each wrapper has its own.

## Index Fragmentation: pgstatindex, actions through Maintenance

Reindex is advised below 50% leaf density or above 30% fragmentation (never for a
one-page index). What cannot be measured is a note. Actions run without
confirmation and without timeout.

## Command line: gossms's contract, PostgreSQL's classifier

`docs/cli.md`. Parser, envelope, formats, exit codes, help, audit log are
gossms's.

- A `SELECT` is `read` only if every function is a non-volatile `pg_catalog`
  built-in or a listed reader; other functions are `write`, signalling and
  pg_cron ones `admin`. Fail closed: the scan lists where a call cannot be.
- `standard_conforming_strings` off is `write` (`dynamic-sql`).
- A read run sets `default_transaction_read_only=on` as a startup parameter
  (following the allowed class); `target_session_attrs` becomes primary/standby.
- VACUUM, ANALYZE, CLUSTER, REINDEX, TRUNCATE, REFRESH are `ddl`; extensions,
  roles, databases, grants, CHECKPOINT, server-file COPY are `admin`; DO, CALL,
  BEGIN/COMMIT are `write`.
- Ad hoc needs `--server` or `--service`. No `--continue-on-error`,
  `--statistics`.

## Command line: query parse and plans

`query parse` is the protocol's Parse message (no `SET PARSEONLY`). `plan actual`
rolls back its writes, unlike gossms. `plan estimated` takes `--param`. No `plan
cached`, no `missing_indexes`.

## Command line: the server group

`server config` is `pg_settings`; `--non-default` goes by `source`, not value. No
`server memory` or `server volumes`.

## Command line: server log

As the viewer: `--log-format` replaces `--agent`, times carry log_timezone's
offset (a zoneless `--since` without zone data is refused), more columns,
collector off is `UNSUPPORTED`.

## Command line: the db read group

`--include-templates` for `--include-system`; no `--state`. Readable means
connectable. `db space` is PostgreSQL's split. `rows` is `reltuples`, never a
count. No `db files`, `db log-usage`.

## Command line: the object read group

Overloads resolve by argument types, triggers as `trigger ON table`. Lookups
include system schemas, listings do not. No hidden-definition warnings.
`definition` covers views, routines, triggers; the rest is `script object`.

## Command line: object dependencies, indexes and stats

Dependencies are folded as § Dependencies. No heap row. `--fragmentation` is a
flag (`pgstatindex` has one mode) and fails if unavailable, since it was asked
for. Stats are per column plus extended objects; hidden rows are told apart from
never analyzed.

## Command line: script object and script db

One table with the TUI's Script As; system objects get templates; no `USE`.

## Command line: data top, sample, profile, count and export

Each profile aggregate is tried by preparing it (types differ by version and
extension), not from a type list. Nulls are `count(*) - count(c)`.
`--approximate` uses `reltuples`. System catalogs are allowed.

## Command line: monitor sessions, blocking, waits and top-queries

No permission refusal; hidden details are flagged. Blocking lists each process
once. `--interval` samples waits. No `querystore`.

## Command line: security roles list, role-members and permissions

One `roles list` (PostgreSQL has one principal). `permissions` shows the role's
own grants; `--effective` uses `has_*_privilege` (no impersonation), not per
table.

## Command line: what the writing commands share

`--confirm` only where something is lost or ended and nothing restores it.
`missing_permissions` lists only needs that name no object.

## Command line: the write gate, monitor kill and role membership

`kill` terminates, `--cancel` cancels; client sessions only (the TUI, where a
person reads the row, allows more). Membership has no `--scope` and takes
`--granted-by`.

## Command line: security grant and revoke

`--on CLASS::name`, one statement for several privileges. An ineffective REVOKE
is a warning, not refused.

## Component adoption: what stays in the host

gossms's calls: Connect/Back Up/Restore keep their mouse handling; group-row
expansion is the host's rebuild; no App-level `layout.Shell`.

## Tabs in the editor: expanded in code, kept in data

Over tuikit's `SetTabExpansion` (the author). Tabs are kept in literals, dollar
quotes, quoted identifiers, `COPY FROM STDIN` rows, routine bodies and non-SQL
editors; elsewhere they become spaces.

## Command line: server config set and reset

ALTER SYSTEM then reload (skipped, and said, for a role that may not). Checked
against `pg_settings` first; not atomic. No `--accept-risk`, `RESET ALL`.

## Command line: maint vacuum, update-stats and index-rebuild

gossms's names where the command exists. Skipped relations are warnings (the
message is localized). `--concurrently` for `--online`.

## Command line: maint backup, backup-history and restore

Client-side `pg_dump`/`pg_restore`; an existing file is refused, not appended.
History is the TUI's. A missing database is created.

## Command line: data import

Values go as text for the server to parse, so `--dry-run` checks shape only.
`--truncate-first` is one transaction with the load. No constraint/trigger/lock
switches. Identity sequences are warned about, not moved.

## Command line: db set, create and drop

`db set` mirrors Database Properties. No rename, `--rollback-immediate` or
last-backup warning (only pgMS's own backups are known).

## Command line: maint checkdb and index-fragmentation

`checkdb` loops over relations (not `pg_amcheck`, whose report is text) and is
`admin` for its cost; corruption is exit 0, `PARTIAL` is for unchecked. They use
the connection's database. `--min-percent` only filters; the advice is
`ReindexAdvice`.

## Command line: the job group

No `job start` (pg_cron cannot run a job now). `job stop` is its own command.
`admin`, as any `cron.` call. A whole number is a job id. Zoneless times are UTC.

## Command line: wide grants and backup-globals

Wide grants are `--on` classes; `ALL … IN SCHEMA` reads before and after to name
skipped objects. No default-privilege entry reads as `acldefault`.
`backup-globals` is its own command.

## PostgreSQL 19: compatibility

`BufferPin` and `Buffer` are one "Buffer" wait class; rewrite progress reads
`pg_stat_progress_repack`; `REPACK` is `ddl`, `WAIT FOR LSN` `read`; `oid8` is a
number; backup needs `pg_dump` 19.

## PostgreSQL 19: new features

Hidden before 19. Repack sits beside Vacuum Full and Cluster, "Concurrently"
greyed with the reason. Lock Stats and Recovery are their own monitor tabs.
Actual plans always ask for `IO`.

## Find Object

pgMS's own (`Ctrl+P`). Names and columns search as typed, definitions on Enter.
All hits are read and ranked here (a server limit would lose exact matches),
1000 shown; substring only. Qualifiers match exactly. One database at a time (a
pool each otherwise). A filter is never lifted to show a hit.

## Health Report

pgMS's own (`internal/health`).

- "Not checked" is its own result; the server decides access.
- No finding rests on a bloat estimate; `pgstattuple_approx` on request.
- Autovacuum overdue at 2× threshold, age at 1.5× `freeze_max_age`.
- Duplicate means identical indexes, prefixes are not reported. Unused indexes
  under 1 MB are left out; warning from 100 MB and a week of stats.
- The panel runs nothing: fixes open as text, choices stay commented, no
  `PASSWORD` clauses. A failed run never replaces a whole report.
- Thresholds are not options until needed.

## What-If Index

pgMS's own, over HypoPG.

- Any `ANALYZE` word, even `false`, turns HypoPG off; estimated plans only.
- "Before" is the session as is. A partitioned index is hidden through its
  partitions; no size for a hypothetical one.
- `EXECUTE` uses `force_custom_plan`. HypoPG's functions, not its
  (non-PUBLIC) views. Non-`CREATE INDEX` is refused.
- The draft from a plan node is a start, not advice. CLI answers the plan with
  the indexes.

## Index suggestions

pgMS's own (`internal/indexadvice`). One statement at a time (no
`pg_stat_statements` advisor). Reported only if used and 20% cheaper; no column
already unique; near ties go to the narrowest; `OR` sides are one candidate;
filters must keep under 10%; tables under 1,000 rows get nothing. Limits are
stated each time.

## Import Data, Export Data, Copy Table and Copy As

pgMS's own (`internal/dataload`).

- A load has its own session, so table creation or truncation rolls back with it.
- Types are guessed from 100,000 rows, narrowest lossless; only ISO dates.
  A later value the guess would change is refused, not rounded; a typed type is
  the user's and is not checked.
- New tables keep file column names. Matching is exact then by case (shown
  first); the CLI is exact only. Not gated in the menu.
- Encoding is the BOM's or chosen, never guessed.
- Copy Table uses COPY text with pg_dump's settings, `row_security=off`,
  `lc_monetary=C`; columns, defaults and primary key only.
- Exports pin `DateStyle`, `IntervalStyle`, floats and money; loads read money in
  C form only (the author): `12,50` would load as 1250, so refusal is preferred.
- Export keeps formula neutralization (Options). Copy As INSERT names the table
  only when exactly one is read.

## Default theme

Dark, not goSSMS's Classic (the author).
