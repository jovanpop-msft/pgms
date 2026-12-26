# Open threads

Work knowingly left undone, deferred scope and what to watch. Close an item by
deleting it. § Open work is what is still planned; the rest is what is *not*
being done, or is blocked.

## Open work

- [ ] W48 [pgms] Tag tuikit `main` (pgms calls its new editor methods, e.g. `SelectionText`, `CursorColumn`, `CopyLine` and `SetWordRune`) and gokit (with `slicex` and `textenc.Windows1252`), then bump `go.mod`. v0.1.0 needs both; v0.3.0 and v0.0.3 are too old.
- [ ] P4.13.5 [pgmo] Writes for the remaining families (e.g. FDW — `~/go/pgmo/OPEN-THREADS.md`).
- [ ] P16.2 [both] Managed PostgreSQL: AWS IAM, Cloud SQL, managed-service detection, non-superuser layouts, Entra persistence (profiles/history).
- [ ] P16.3 [both] GSSAPI auth, `LISTEN/NOTIFY` viewer, deadlock reports from the log, `pgaudit`, writes for logical replication.
- [ ] P16.4 [both] SSH tunnel login (`specs/001-ssh-tunnel-login`): implemented and green offline; the live lane (pg15/pg18 over a bastion, `internal/db/live_ssh_test.go`), the built-binary checklist and the Windows smoke wait for a reachable lab and bastion (waived 2026-12-24). What it leaves out: § SSH tunnel: what it leaves out.
- [ ] [pgms] CLI maintenance session start ignores `--connect-timeout`: it has no deadline of its own and falls back to the fixed 30 s limit in `internal/db/connection.go`, so the "Raise --connect-timeout" hint is misleading there (pre-existing at HEAD; found in the SSH S5 review).
- [ ] [pgms] `WriteUserFile` on Windows/macOS: a parent swapped for a junction or link between revalidation and an open, remove or create is an accepted residual risk; there is no handle-relative creation (D157 in `specs/001-ssh-tunnel-login/research.md`).
- [ ] [pgms] `TestBackfillRowsGoroutinesAreBounded` is load-sensitive: it can exceed its goroutine bound under a full parallel `go test ./...` on Windows, but passes alone and in `./internal/tui/` (pre-existing at HEAD; seen 2026-12-26).

**Exit (v1):** pgms v0.1.0 installable through Homebrew, APT and the release page, built on tagged pgmo and tuikit. Tagging uses the `dev-with-local-pgmo` skill and the check in `upstream.md`; § Release below is what the first run needs.

## Known bugs

None recorded.

## Release: what the first run needs

- **`APT_REPO_GPG_KEY`**: set it on radix29/pgms from the author's copy of the
  repository key (`468B0CE5…61497D93`, published as `gossms.asc`). Not on the
  dev machine. The deploy-key secrets are set.
- **READMEs** for `radix29/apt` and `radix29/homebrew-tap` name pgms; edited in
  the local checkouts, to be committed and pushed.
- **Microsoft Store**: the job is commented out in `release.yml`; `msstore.yml`
  and the MSIX packaging are not ported.
- **Concurrent pushes to radix29/apt** from gossms and pgms: the second `apt`
  job fails (non-fast-forward); re-run it.
- **Never run in Actions** (render, commit, verify were dry-run locally).
- **Check for Updates** has no live success until a release exists; APT
  detection was not run against a real install, Homebrew only from a fake
  `Cellar` on Linux. The Store check is gossms's `AppxManifest.xml` file test,
  never seen in an MSIX install.
- **`.sql` association**: none on macOS (needs a `pgMS.app` launcher, a Cask,
  signing and notarization) or Windows. Linux's was checked with `gio mime`
  only, and under Linuxbrew is usually invisible (`XDG_DATA_DIRS`).

## Entra sign-in: acceptance pending

Offline tests pass; Browser is live-tested on Azure PostgreSQL and MSIT Fabric.

- **Terminal (T026/T027):** keyboard, reverse focus, Escape and resize checks of
  the built binary in tmux.
- **Device Code (T028):** a successful sign-in and read-only SQL on Azure and on
  Fabric. Fabric refused it by managed-device policy (`530033`): confirm an
  approved configuration first; do not bypass Conditional Access or count
  Browser success.
- Production should use a registered app (the SDK's development client does not
  bypass tenant policy, consent or role provisioning). A blank Tenant ID is
  `organizations`; guest and resource tenants may need an explicit one.

## Environment: what the lab can and cannot do

`testing.md` is the source of truth for hosts and access. All clusters:

- `shared_preload_libraries = 'pg_stat_statements,pg_cron'`, `wal_level = logical`,
  `cron.database_name = 'radu'`, `cron.use_background_workers = on`; both
  extensions created in `radu` (`pg_stat_statements` 1.10 on 15/16, 1.11 on 17,
  1.12 on 18, 1.13 on 19; `pg_cron` 1.6).
- pg_cron jobs fail with "connection failed" (the worker has no SCRAM
  password): tests that schedule jobs must unschedule them and delete their
  `cron.job_run_details` rows.
- No publication, subscription, slot or standby exists; replication tests create
  and drop their own. Standby views are never read live.
- TLS is on, but no CA is known to the client: `verify-full` is untestable.
- Not available: `pgaudit`, `pg_hint_plan`, `pg_partman`. Contrib is.
- `testing.md` (preserved as is, the author's to update) omits
  `pg_stat_statements`, pg_cron and logical replication, and still says the
  clusters have no TLS.

## Not driven live

- **Health Report** checks the lab has no condition for, tested against fakes
  only: `trust` and unreadable `pg_hba.conf` lines, prepared transactions
  (`max_prepared_transactions = 0`), lost or far-behind slots, multixact age, a
  standby.
- **pg_cron jobs as a non-superuser with EXECUTE on `cron.alter_job`**: change
  and disable.
- **As a role without `pg_read_all_stats`**: the replication dashboard's note.
- **New Tablespace** past the server's refusal; New dialogs on relations other
  than Index and Policy on pg15.
- **Query window plans** in the TUI on pg15–17.
- **A grown Hash** ("Batches: 4 (originally 1)") in a live plan.
- **Drag onto the editor** (tmux sends no mouse events).
- **Latency charts**: coverage and scale contraction after an outlier leaves.
- The TUI on Windows (its unit tests pass there).

## Connect dialog and status bar

- No "N servers connected" suffix.
- No field for `sslcert`/`sslkey`, `target_session_attrs`, `connect_timeout` or
  a port per host; a connection string naming one is refused. A service entry
  may set them.

## Object Explorer and Details

- A database created outside pgMS is offered, its privileges unknown, until a
  Refresh. Likewise roles and grants made since the probe.
- pg_cron's folder shows only from its own database to a role that may not read
  `cron.database_name`. Job menus are not gated; no Script as or Delete key.
- A table's Constraints folder omits NOT NULL ones; a column has no primary-key
  glyph; INHERITS children stay in Tables.
- Foreign servers and user mappings have no sheet, New item or filter (pgmo
  writes no CREATE/ALTER); no foreign tables under a server.
- A relation's folders take no filter and re-read the whole part list (pgmo's
  part reads take no `ObjectFilter`). No Extension Member filter row.
- A dropped routine inserts its name without its signature.
- Sizes are in folder lists, a database's record, the table pane and a table's
  or materialized view's Properties only. Row counts are estimates.
- Multi-line values are flattened to one line.
- Used by lists only what `pg_depend` records, not function bodies, and follows
  only pgMS's own writes.

## Import, export and copy of data

- Import reads comma- or tab-separated UTF-8 with a header row: no other
  delimiter, encoding or headerless file.
- Export Data takes no filter or column list and writes no `.jsonl` (the CLI's
  `data export` does both).
- Copy Table copies one table, not a view, and none of its indexes, other
  constraints, triggers or grants.

## Properties, Server Settings and the gate

- No "blocked by session N" on the spinner: pgMS cannot tell its own backends
  apart (needs a pgmo read of the pool's PIDs).
- No Properties on a Details row or a key; no server Properties sheet.
- No sheet for foreign tables, triggers, rules, policies, statistics,
  aggregates, types or domains.
- REVOKE takes away only the connected role's grants and memberships (no
  `SET ROLE`); no `GRANTED BY` (but the CLI's membership revoke has
  `--granted-by`).
- Grantee and membership lists show every role, membership ones with no filter.
- A database's default tablespace and role-in-database parameters are not
  edited on Database Properties. A role's password state is not shown.
- Columns and constraints are read-only; no column privileges editor, no
  `SET LOGGED/UNLOGGED` (not in pgmo), no per-index size.
- Fragmentation is B-tree only (pgmo lacks `pgstathashindex`/`ginindex`).
- Tablespace Options knows the four parameters of 15–18.
- Server Settings: no pending-reload marker, free-text values, no RESET ALL,
  no parameter privileges. A pending-restart value starts at the running one
  for a role without `pg_read_file_settings`.
- Gate: Parameters pages are gated as a whole; owner changes on ownership only
  (the server also wants membership in the new owner, CREATEDB for a database).

## Delete, Rename, Move and New dialogs

- Force on Delete Database does not get past a prepared transaction, an active
  logical slot or a subscription.
- No Move to Schema for an extension (its Properties has it) or a relation's
  parts. A view's column renames but is not dropped.
- No DROP INDEX CONCURRENTLY, no REASSIGN/DROP OWNED helper (pgmo has both
  OWNED writes). One object at a time from the tree.
- New Sequence is not gated in the menu and has no owner. No Parameters page on
  New Role or New Database. Owner and Member Of pickers are not narrowed to
  what the server will accept.
- The selection does not follow a created object.
- New Policy says that `TO x, PUBLIC` stores PUBLIC alone only once it is
  created (the server's warning).

## Editor and completion

- Completion is O(script) per keystroke (lines are flattened each call).
- In a New dialog's editor Tab leaves the editor (tuikit `propsheet.EditorRow`).
  Ctrl+R reloads in the query panel only.
- Not resolved: `U&"…"` names, a parenthesised join's alias, temporary tables.
- Routine bodies: nothing in single-quoted bodies or nested dollar quotes; no
  `sql` parameters; no `f.p_id`, record or composite fields, `RAISE … USING`,
  `GET DIAGNOSTICS` items, condition names, `%ROWTYPE`.
- Not offered: `WITH (…)`/`EXPLAIN (…)` options, sequences in FROM, `BEGIN`
  modes; in DDL, names of indexes, sequences, roles, databases, extensions,
  languages, access methods, triggers, policies, attributes, domain
  constraints, and columns ahead of their table.
- Not offered either: system columns (`ctid`, `tableoid`), a select list's own
  names in `ORDER BY` and `GROUP BY`, `old.` and `new.` in `RETURNING` (18), an
  outer query's columns without its alias, a composite column's fields, and
  `ONLY`, `CURRENT_DATE` and the grammar's other words that no catalog lists.
- Parameters: none for a routine's `SET`, `GRANT SET ON PARAMETER`, string
  values, `SET TRANSACTION`, or extensions loaded only in the tab's session.
- `*` expansion gives up on NATURAL joins, aliased parenthesised joins,
  `ROWS FROM`, `anyelement` functions, unnamed expressions.
- Pairing: nothing around a `;` inside parentheses; `THEN`/`ELSE`/`EXCEPTION`
  unmarked; a long body is scanned from its start (22 ms at 20,000 lines).
- A body whose `LANGUAGE` follows it is coloured and paired as PL/pgSQL.

## Query panel, results and formatting

- Every row is kept in memory up to Max fetch rows.
- A Max fetch cut inside a transaction runs without parallel workers.
- The CLI's `type` is null for user types and leaves out modifiers.
- A meta-command inside a statement (`SELECT 1 \gx`) reaches the server.
- `bytea_output = escape` cells are not sniffed for pictures.
- Results To Text escapes unlike psql.
- Format Document leaves BEGIN ATOMIC bodies, psql scripts, CTE SEARCH/CYCLE,
  MERGE RETURNING and TABLESAMPLE REPEATABLE unformatted.
- Grid sort is code-point order; non-ISO dates and non-`postgres` intervals
  sort as text.
- Session settings: no Reset to default; a script's `SET` is not re-applied on
  reconnect; Autocommit off is not saved. In a transaction block that has run
  no query yet, a new `search_path` reaches completion, and a new temporary
  table the unknown-name marks, only after one.

## Scripting and maintenance

- No tree nodes for casts, operators, collations, text search objects,
  languages. No ALTER script for foreign tables, sequences, types, domains.
- DML templates on a foreign table are checked as text only.
- pg_dump ignores Custom Properties (including `role`).
- A partial Generate Scripts is not closed under dependencies.
- Maintenance: no schema scope, database CLUSTER, foreign table ANALYZE,
  VERBOSE, PARALLEL, SKIP_LOCKED, INDEX_CLEANUP or TABLESPACE. The progress
  dialog is modal.

## Activity Monitor, Top Queries and Server Log

- Large latency outliers compress smaller values; Sample bars clip past 50 ms.
- No per-relation I/O view; `IOByProcess` is collected but not drawn.
- A long statement's TPS, tuples and WAL appear only when it ends.
- Sample names are cut at half the panel; no tooltip.
- Processes/Blocking: no sort, filter or auto-refresh; a statement opens in a
  value pane, not a query window.
- Locks do not pair waiter with holder; an object lock's `classid` is a number.
  Naming relations opens an idle pool per database.
- Top Queries windows reach back only while the panel is open; Show Plan uses
  pgMS's login and `search_path`; pgMS's own reads are counted; no footer or
  toolbar keyboard path; reopening does not re-point the panel.
- Server Log: old stderr files are parsed with today's `log_line_prefix`; no
  severity selector, tree nodes or footer action.

## EXPLAIN

- A shared CTE or InitPlan is charged to its first user.
- An overestimate under a Merge Join or one-row subplan can go unreported.
- A Gather that never ran gives its input one process.
- psql's aligned output does not open as a plan.
- The Text tab names a trigger's relation only where the plan shows a second one; an estimated plan judges a Seq
  Scan by expected rows; no statement text for EXPLAIN of several.
- Writes are told by keyword (a writing function does not prompt; a column
  named `insert` does). Sequences, dblink and notices are not undone. No
  generic plan in the query window.
- Comparison pairs greedily by sibling order, ignores node times, has no side
  by side graph. A `.json` plan cannot be opened as text.

## Backup, restore and replication

- Backup: no compression level, no `--role`/`--inserts`/`--no-comments`/
  `--no-tablespaces` and the like, one `--section` at a time. A failed run does
  not carry its folder to the next session.
- Restore: no selective restore; no percentage for partial contents, and an
  approximate one otherwise; a created database takes server defaults; other
  sessions block `--create --clean`. Validate's Windows line is cmd's, not
  PowerShell's.
- Globals: no restore in pgMS; no `--no-comments` and the like.
- History: only pgMS's own backups on this machine; no prune (newest 1000
  kept); a record without a system identifier matches by address only.
- Replication: read only; no WAL Senders or cluster Subscriptions folder, no
  history; the dashboard reads on Object Explorer's connection.

## SSH tunnel: what it leaves out

Deferred (constitution Principle I), each a feature of its own:

- ProxyJump and multi-hop tunnels; `~/.ssh/config` is not read.
- Keyboard-interactive MFA/OTP, FIDO (`sk-*`) keys and certificate
  authentication; `@cert-authority` lines are not trusted (deferred).
- Pageant and the Windows SSH agent (the Agent method is absent on Windows).
- Unix sockets over SSH (`direct-streamlocal`); a socket-directory database
  host is refused.
- A local/remote port-forward UI, an SSH terminal, SFTP and file browsing,
  agent forwarding.
- Entra sign-in over SSH.
- `pg_dump`, `pg_restore` and `pg_dumpall` over SSH (refused).
- Converting a direct profile into an SSH profile in place.
- A "Test SSH" button, and a message for a save whose commit is uncertain.

## Command line

- `script db --objects` takes no subset of object kinds.
