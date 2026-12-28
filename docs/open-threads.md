# Open threads

Work left undone, deferred scope and what to watch. Close an item by deleting it.
§ Open work is planned; the rest is not being done, or is blocked.

## Open work

**Exit (v1):** pgms v0.1.0 installable through Homebrew, APT and the release
page, built on tagged pgmo, tuikit and gokit (`dev-with-local-pgmo` skill, check
in `upstream.md`).

Before v0.1.0, in order:

- [ ] W107 Drive the TUI on Windows.
- [ ] W108 Entra terminal checks T026/T027 (§ Entra sign-in).
- [ ] W48 Tag tuikit `main` (pgms calls new editor methods: `SelectionText`,
  `CursorColumn`, `CopyLine`, `SetWordRune`), gokit (`slicex`,
  `textenc.Windows1252`) and pgmo, then bump `go.mod`. tuikit v0.3.0 and gokit
  v0.0.3 are too old.
- [ ] W109 [author] Set `APT_REPO_GPG_KEY` (§ Release).
- [ ] W110 Tag v0.1.0 and watch the never-run jobs (§ Release).
- [ ] W111 On real installs, check APT and Homebrew, Check for Updates and the
  Linux `.sql` association.
- [ ] W112 Entra Device Code on Azure and Fabric, T028; not a blocker without an
  approved configuration.

After v0.1.0:

- [ ] W113 Drive the rest of § Not driven live.
- [ ] W119 P16.3 [both]: GSSAPI, `pgaudit`, logical replication writes (need a
  lab that has them).
- [ ] W120 P16.2 [both]: managed PostgreSQL (AWS IAM, Cloud SQL, service
  detection, non-superuser layouts, Entra persistence).

Store packaging (Microsoft Store, macOS `.app`/Cask, Windows `.sql` association)
waits until wanted.

## Known bugs

None recorded.

## Release

- `APT_REPO_GPG_KEY`: on radix29/pgms, from the author's repository key
  (`468B0CE5…61497D93`, published as `gossms.asc`).
- The Store job is commented out in `release.yml`; `msstore.yml` and MSIX are not
  ported.
- gossms and pgms pushing radix29/apt at once: re-run the failed `apt` job.
- The jobs have never run in Actions (dry-run locally only).
- Check for Updates has no live success until a release exists; APT detection
  and real Homebrew are unchecked, as is the Store (`AppxManifest.xml`) check.
- `.sql` association: none on macOS or Windows; Linux checked with `gio mime`
  only, usually invisible under Linuxbrew (`XDG_DATA_DIRS`).

## Entra sign-in

Offline tests pass; Browser is live-tested on Azure and MSIT Fabric.

- T026/T027: keyboard, reverse focus, Escape and resize in tmux.
- T028: Device Code with read-only SQL on Azure and Fabric. Fabric refused it by
  device policy (`530033`): do not bypass Conditional Access or count Browser
  success.
- Production should use a registered app. A blank Tenant ID is `organizations`;
  guest tenants may need an explicit one.

## Environment

`testing.md` is the source of truth. All clusters:

- `shared_preload_libraries = 'pg_stat_statements,pg_cron'`, `wal_level =
  logical`, `cron.database_name = 'radu'`, `cron.use_background_workers = on`;
  both extensions in `radu`.
- pg_cron jobs fail with "connection failed" (no SCRAM password): tests must
  unschedule them and delete their `cron.job_run_details` rows.
- No publication, subscription, slot or standby; tests create their own. Standby
  views are never read live.
- TLS is on with no CA known to the client: `verify-full` is untestable.
- No `pgaudit`, `pg_hint_plan`, `pg_partman`; contrib is there.
- `testing.md` (the author's to update) omits pg_stat_statements, pg_cron and
  logical replication, and says there is no TLS.

## Not driven live

- Health Report checks the lab cannot raise (fakes only): `trust` and unreadable
  `pg_hba.conf` lines, prepared transactions, lost or lagging slots, multixact
  age, a standby.
- pg_cron change/disable as a non-superuser with EXECUTE on `cron.alter_job`.
- Replication dashboard note without `pg_read_all_stats`.
- New Tablespace past the server's refusal; New dialogs on relations other than
  Index and Policy on pg15.
- Query window plans in the TUI on pg15–17; a grown Hash in a live plan.
- Drag onto the editor (tmux sends no mouse events).
- Latency charts after an outlier leaves.
- The TUI on Windows (unit tests pass).

## Connect dialog and status bar

- No fields for `sslcert`/`sslkey`, `target_session_attrs`, `connect_timeout` or
  per-host port; a connection string naming one is refused (a service may set
  them).

## Desktop file pickers

- macOS and Windows pickers not driven. On macOS and Linux an open one outlives
  pgMS.
- Quit does not re-ask about a transaction opened while a save window was up, on
  a panel already asked about.

## Object Explorer and Details

- Databases, roles and grants made outside pgMS have unknown privileges until
  Refresh.
- pg_cron's folder shows only from its own database to a role that cannot read
  `cron.database_name`. Job menus are not gated; no Script as or Delete key.
- Constraints omit NOT NULL; no primary-key glyph on columns; INHERITS children
  stay in Tables.
- No filter on foreign servers, user mappings or a relation's folders (pgmo
  takes no `ObjectFilter`); no Extension Member filter row.
- pgmo writes these, pgMS does not offer them: foreign wrapper sheet/New, foreign
  table New, Import Foreign Schema.
- A dropped routine inserts its name without signature.
- Sizes only in folder lists, database record, table pane, table/matview
  Properties. Row counts are estimates.
- Multi-line values are flattened.
- No Details column shows an interval; one would need its own `GridData.Compare`.
- Used-by lists only `pg_depend` and follows only pgMS's writes.

## Import, export and copy

- No East Asian multi-byte encodings; the TUI picks by extension (`.csv`, `.tsv`,
  `.jsonl`).
- No completion in Export Data's WHERE/ORDER BY.
- Copy Table: one table, no view, indexes, other constraints, triggers or grants.
- Guessed types cover sampled rows only: a later over-precise number is silently
  rounded in a `double precision` column.

## Properties, Server Settings and the gate

- "Blocked by session N" cannot tell this run from a later statement on the same
  connection.
- No Properties on a Details row or key; no server Properties; no sheet for
  foreign tables, triggers, rules, policies, statistics, aggregates, types,
  domains.
- REVOKE removes only the connected role's grants (no `SET ROLE`, no `GRANTED
  BY`; CLI membership revoke has `--granted-by`).
- Grantee and membership lists show every role, unfiltered.
- Database Properties: no default tablespace or role-in-database parameters. Role
  password state not shown.
- Columns and constraints read-only; no column privileges, `SET LOGGED/UNLOGGED`
  (not in pgmo) or per-index size.
- Fragmentation is B-tree only. Tablespace Options knows 15–18's four.
- Server Settings: no pending-reload marker, free-text values, no RESET ALL or
  parameter privileges; pending values need `pg_read_file_settings`.
- Gate: Parameters pages gate as a whole; owner changes check ownership only (the
  server also wants new-owner membership, CREATEDB for a database).

## Delete, Rename, Move and New dialogs

- Force delete does not get past prepared transactions, active logical slots or
  subscriptions.
- No Move to Schema for extensions or relation parts; view columns are not
  dropped.
- No DROP INDEX CONCURRENTLY or REASSIGN/DROP OWNED (pgmo has OWNED). One object
  at a time.
- New Sequence is ungated, no owner. No Parameters page on New Role/Database.
  Owner and Member Of pickers are not narrowed.
- Selection does not follow a created object.

## Editor and completion

- Reads the cursor's statement only, except the whole script after a two-edit
  key and a New Function PL/pgSQL body on each key.
- In a New dialog editor Tab leaves; Ctrl+R reloads in the query panel only.
- Unresolved: `U&"…"`, parenthesised join aliases, temporary tables.
- Bodies: none in single-quoted or nested dollar quotes; no `sql` parameters,
  `f.p_id`, record fields, `RAISE … USING`, `GET DIAGNOSTICS` items, condition
  names, `%ROWTYPE`.
- Not offered: FROM sequences; `BEGIN` modes; DDL names of languages, policies,
  rules, publications, foreign servers, collations, attributes, domain
  constraints, extensions to create, access methods, columns before their table.
- No option lists for publications, subscriptions, FDW `OPTIONS`, `CHECKPOINT`,
  extension access methods, nested lists.
- Nor system columns, select aliases in `ORDER BY`/`GROUP BY`, `old.`/`new.` in
  `RETURNING`, unaliased outer columns, composite fields, words no catalog lists
  (`ONLY`, `CURRENT_DATE`).
- No parameters for routine `SET`, `GRANT SET ON PARAMETER`, string values, `SET
  TRANSACTION`, session-loaded extensions.
- `*` expansion skips NATURAL, aliased parenthesised joins, `ROWS FROM`,
  `anyelement`, unnamed expressions.
- Pairing: none around `;` in parentheses; `THEN`/`ELSE`/`EXCEPTION` unmarked;
  long bodies scan from the start (22 ms at 20,000 lines).
- A body whose `LANGUAGE` follows it is coloured as PL/pgSQL.

## Query panel, results and formatting

- All rows up to Max fetch stay in memory; a cut inside a transaction runs
  without parallel workers.
- CLI `type` is null for user types, no modifiers.
- A mid-statement meta-command (`SELECT 1 \gx`) reaches the server.
- No picture sniffing under `bytea_output = escape`.
- Results To Text escapes unlike psql.
- Format leaves BEGIN ATOMIC, psql scripts, CTE SEARCH/CYCLE, MERGE RETURNING,
  TABLESAMPLE REPEATABLE.
- Grid sort is code-point; non-ISO dates and non-`postgres` intervals sort as
  text.
- No Reset to default; script `SET`s are not re-applied on reconnect; Autocommit
  off is not saved; a new `search_path` or temp table in an unqueried transaction
  reaches completion only after a query.

## Scripting and maintenance

- No tree nodes for casts, operators, collations, text search, languages. No
  ALTER script for foreign tables, sequences, types, domains.
- DML templates on foreign tables are checked as text only.
- An invalid partitioned index scripts back valid (`~/go/pgmo/OPEN-THREADS.md`
  § Scripter fidelity).
- pg_dump ignores Custom Properties (including `role`).
- A partial Generate Scripts is not closed under dependencies.
- pg_dump scripts: newer clients set things older servers refuse
  (`transaction_timeout`); a query window stops there. Thousands of `--table`
  args may pass Windows' limit (pg_dump 17 `--filter` would avoid it).
- Maintenance: no schema scope, database CLUSTER, foreign ANALYZE, VERBOSE,
  PARALLEL, SKIP_LOCKED, INDEX_CLEANUP, TABLESPACE. Modal progress.

## Activity Monitor, Top Queries and Server Log

- Latency outliers compress smaller values; Sample bars clip past 50 ms.
- No per-relation I/O view; `IOByProcess` is collected, not drawn.
- Long statements' TPS, tuples and WAL appear only at the end.
- Sample names cut at half the panel, no tooltip.
- Locks/Progress: no sort or filter; opened statements are cut at
  `track_activity_query_size`. Object locks show numeric `classid`; naming
  relations opens a pool per database.
- Top Queries windows reach back only while open; Show Plan uses pgMS's login and
  path; pgMS's own reads are counted; no footer/toolbar keys; reopening does not
  re-point the panel.
- Server Log: old stderr files are parsed with today's `log_line_prefix`; no
  severity selector, tree nodes or footer action; deadlocks read selected files
  only, non-English details show as text.
- Notifications: channels not remembered, no reconnect, no footer action.

## EXPLAIN

- A shared CTE/InitPlan is charged to its first user.
- Overestimates under a Merge Join or one-row subplan can go unreported.
- A never-run Gather gives its input one process.
- psql aligned output does not open as a plan.
- Text tab names a trigger's relation only with a second one; estimated Seq Scans
  are judged by expected rows; no statement text for EXPLAIN of several.
- Writes are told by keyword (writing functions do not prompt; a column `insert`
  does). Sequences, dblink and notices are not undone. No generic plan in the
  query window.
- Comparison pairs greedily by order, ignores times, no side-by-side graph. A
  `.json` plan cannot be opened as text.

## Backup, restore and replication

- Backup: no compression level, `--role`, `--inserts`, `--no-comments`,
  `--no-tablespaces`; one `--section`. A failed run forgets its folder.
- Restore: no selective restore; rough or no percentage; created databases take
  defaults; other sessions block `--create --clean`. Validate's Windows line is
  cmd's.
- Globals: no restore, no `--no-comments`.
- History: this machine's pgMS backups only, newest 1000, no prune; a record
  without system identifier matches by address.
- Replication: read only; no WAL Senders or Subscriptions folder or history; the
  dashboard uses Object Explorer's connection.

## Command line

- `script db --objects` takes no subset of kinds.
