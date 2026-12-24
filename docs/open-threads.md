# Open threads

Work knowingly left undone, deferred scope and what to watch. Close an item by
deleting it. § Open work is what is still planned; the rest is what is *not*
being done, or is blocked.

## Open work

P0–P15 are done; what each left out is in the sections below. IDs such as
`P8.5` or `W48` name steps of the retired plan (`git log -- docs/PLAN.md`).

- [ ] W48 [pgms] Tag tuikit `main` (399d209 or later; v0.3.0 is too old) and gokit (with `722e108`; v0.0.3 is too old), then bump `go.mod`. v0.1.0 needs both.
- [ ] P4.13.5 [pgmo] Writes for the remaining families (e.g. FDW — pgmo `OPEN-THREADS.md`).
- [ ] P16.2 [both] Managed PostgreSQL: AWS IAM, Cloud SQL, managed-service detection, non-superuser layouts, Entra persistence (profiles/history). Entra Browser and Device Code sign-in are in; acceptance pending (§ Minimal Entra MFA).
- [ ] P16.3 [both] Deferred families: GSSAPI auth, `LISTEN/NOTIFY` viewer, deadlock reports from the log, `pgaudit`, writes for logical replication.

**Exit (v1):** pgms v0.1.0 installable through Homebrew, APT and the release page, built on tagged pgmo and tuikit. Packaging is done; tagging uses the `dev-with-local-pgmo` skill and the check in `upstream.md`.

## Minimal Entra MFA: acceptance pending

Entra Browser and Device Code sign-in are tested offline, and Browser live on Azure
PostgreSQL and MSIT Fabric. Remaining:

- **Terminal acceptance (T026/T027):** finish the built-executable keyboard, reverse
  focus, Escape and resize checks through a reliable tmux terminal.
- **Device Code acceptance (T028):** obtain separate successful sign-in and read-only
  SQL results for Azure and Fabric. Fabric has been refused by a managed-device
  policy (`530033`). Confirm an organization-approved configuration before further policy-blocked checks;
  do not bypass Conditional Access or count Browser success as Device Code acceptance.

Production should use a registered app: the SDK's default development client does not
bypass tenant policy, consent or database role provisioning. A blank Tenant ID is
`organizations`; guest and resource tenants may need an explicit one. The rest of the
managed-service work is § Open work P16.2.

## Environment: what the lab can and cannot do

`testing.md` is the source of truth for hosts and access. State of all four
clusters:

- `shared_preload_libraries = 'pg_stat_statements,pg_cron'`, `wal_level = logical`,
  `cron.database_name = 'radu'`, `cron.use_background_workers = on`; both
  extensions created in `radu` (`pg_stat_statements` 1.10 on 15/16, 1.11 on 17,
  1.12 on 18 — a P6.3 version gate; `pg_cron` 1.6).
- pg_cron jobs fail with "connection failed" (the worker has no SCRAM
  password): tests that schedule jobs must unschedule them and delete their
  `cron.job_run_details` rows.
- No publication, subscription, slot or standby exists; P14 tests create and
  drop their own (a `pgoutput` slot works on each cluster).
- `ssl = on` everywhere; `verify-full` needs a CA the client trusts (open).
- `logging_collector` is set, with `log_destination = 'stderr,csvlog,jsonlog'`,
  but **a restart is still pending**: the `radu` sudo rule for
  `pg_ctlcluster` is refused by sudo-rs 0.2.13, so a restart needs the password.
- Not available (deferred families only): `pgaudit`, `pg_hint_plan`, `pg_partman`.
- Available and enough for v1: `amcheck`, `pgstattuple`, `pg_buffercache`,
  `pg_visibility`, `pg_walinspect`, `postgres_fdw`, `dblink`, `file_fdw`, the rest of contrib.

Missing:

- A physical standby: physical replication views (P14.1) are read only on
  primaries with nothing attached.
- `sslmode=verify-full`: TLS is on, but no CA for the server certificate is
  known to the client side.

`testing.md` mentions neither `pg_stat_statements`, pg_cron nor logical
replication. Left for the author, since that file is preserved as is.

`testing.md`'s note that `sslmode=disable` "assumes the lab clusters have no
TLS configured" is out of date: every cluster has `ssl = on` and negotiates
TLSv1.3. Left for the author to update (that file is preserved as is).

## P7.4 frame: what is not there

- **The status bar's "N servers connected"** suffix.

## P7.5 Connect dialog: what it does not offer

- No field for `sslcert`/`sslkey` (client certificates), `target_session_attrs`,
  `connect_timeout` or a different port per host: `config.Connection` has none,
  so a connection string naming one is refused on the Connection String tab
  rather than dropped. A service entry may still set them; pgx applies them.

## P7.6 capability probe: what is not read yet

- A database created outside pgMS is unknown — offered — until a Refresh of
  the server, a databases folder or a database: `DatabasePrivileges` does not
  re-probe for a name it did not see.

## P8.1 Object Explorer: what the tree leaves out

- **pg_cron's folder**: a role that may not read `cron.database_name`
  (neither a superuser nor a member of `pg_read_all_settings`) sees it only
  when connected to pg_cron's database: from any other, nothing tells where
  the extension is (`Server.Cron` reads the connected one). Its job menus are
  not gated — pg_cron's EXECUTE grants and row-level security are the
  server's to refuse — and a job has no Script as or Delete-key path. Not
  driven as a non-superuser in the TUI (pgmo's live tests cover that role).
- **Relation parts** (P8.2): a table's Constraints leave out its NOT NULL
  constraints (from 18 a named row per such column; the column's label says
  "not null") — Table Properties' Constraints page (P8.5) is where they show.
  A column has no primary-key glyph (gossms's `IsPrimaryKey` override): the
  Columns folder reads columns only. Inheritance children (INHERITS, not
  partitions) stay in Tables; the Partitions folder is a partitioned
  table's alone. A schema is a leaf: its folders are tabs in Details only.
- **Foreign servers and user mappings** have no Properties sheet, no New
  item and no folder filter (pgmo writes no CREATE/ALTER of either; the
  listings take no `ObjectFilter`). A server's foreign tables stay in Foreign
  Tables, not under the server (pgmo has no `ForeignServer.ForeignTables`).
- **Settings** is a flat list of names (a pending restart marked) in the
  tree; values are Details' and the Server Settings sheet's.

## P8.4 folder filter: what it does not offer

- **A relation's folders** (Columns, Indexes, Triggers…) take no filter:
  pgmo's part reads (`Table.Columns` and the rest) have no `ObjectFilter`,
  and pgMS filters no rows itself (`docs/db-rules.md`). gossms filters a
  table's Triggers client-side. A pgmo feature first, if wanted.
- **No System or Extension Member row**: `ObjectFilter.System` and
  `ExtensionMember` exist, but the System folders already split the first;
  a True/False row (gossms's Is Memory Optimized kind) would carry the
  second. Not in gossms, so not ported.
- **No Creation Date**: PostgreSQL records none.
- **Session only**, as gossms: nothing is saved to the config.

## P8.4b node drag: what it leaves out

- **Only the active query panel's editor takes a drop** (P9.4); anywhere
  else says where to drop. tmux sends no mouse events, so the drop is
  unit-tested only.
- **A routine drops its name alone** (`app."Total"`), not its signature:
  what follows in a query is the caller's to write, as in gossms. A
  `DROP FUNCTION` needs the arguments when the name is overloaded.

## P8.4c Details pane: what it leaves out

- **Sizes in folder lists and a database's record only**: the Databases,
  Schemas, Tables, Materialized Views and Indexes folders' columns (P8.4c2,
  W10). A table's, materialized view's, schema's or index's own record has
  none (pgmo has `Table.Size`, `MaterializedView.Size`; the schema read is
  whole-folder only, the index read per table, `Table.IndexSizes`). A schema's Size sums its tables,
  materialized views, sequences and TOAST tables with their indexes;
  `pg_toast`'s repeats the TOAST tables its owners' schemas count.
- **A partitioned table's size is its own, 0 B**: its rows are in its
  partitions, which the Tables folder does not list (pgmo
  `OPEN-THREADS.md` § databases: summing the tree is a pgmo feature first).
- **A database's record reads its size on every fetch**: `SpaceByKind`
  stats every file of the database, as `pg_database_size` does; its size and
  strip land after the rest. The Databases
  folder fans one `Database.Size` per row (8 at a time), not one read for
  all.
- **ROWS counts estimates** (`n_live_tup`/`n_dead_tup`), up to a second
  late, TOAST chunks left out; a database never analyzed may show none.
- **Delete** from the pane is the grid menu's, over the selected rows
  (P8.7a); there is no Delete key, as gossms.
- **Multi-line values are flattened** to one line (a comment, a view's
  definition): the full text is Properties' (P8.5) and Script As's (P10).
  A function's, procedure's, trigger's and event trigger's definition is
  the object view's (`detail_browser_object_pane.go`); a
  view's is the composite View Details'.
- **A body whose LANGUAGE follows it is coloured as PL/pgSQL**
  (`docs/decisions.md` § Highlighting): the line states only look back, so a
  typed `AS $$ … $$ LANGUAGE plpython3u` reads as SQL. A single-quoted body
  (`AS 'SELECT 1'`) stays a string.
- **Used by lists what PostgreSQL records** (`pg_depend`): not a PL/pgSQL or
  string-bodied SQL function that reads the object, nor anything on an
  object initdb created. The list says so; a text search of function bodies
  would be a feature of its own. A schema, extension and foreign data
  wrapper have no Used by folder: it would repeat their contents.
- **Used by follows pgMS's own writes only**: DDL run in a query tab or by
  another client shows on Refresh, as everywhere in the tree.
- **A relation's part folders re-read the whole part list** for a record
  (pgmo's part reads take no `ObjectFilter`, § P8.4 folder filter): one
  table's columns, cheap, but not narrowed.

## P8.5a Properties framework: what it leaves out

- **No "blocked by session N" on the spinner**: gossms's `watchBlocking`
  finds its own blocked requests by client process id; PostgreSQL has none
  in `pg_stat_activity`, and pgMS cannot yet tell its own backends from
  another pgMS's (a pgmo read of the pool's backend PIDs would). A write
  waiting on a lock spins until Cancel.
- **Not ported until a sheet needs it**: planned dialogs.
- **Properties is on the tree's context menu only**: not on a Details row's
  menu, not on a key (gossms has neither key).
- **REVOKE takes away only the connected role's grants** (a superuser's:
  the owner's); a grant another grantor made stays and shows again after
  Apply. The Grantor column names who made each; revoking "as" another
  grantor needs `SET ROLE`, which pgMS does not offer.
- **The grantee list is every role**, PUBLIC first: on a cluster of
  thousands of roles the filter is the way in.

## P8.5b Database, Role, Tablespace, Extension Properties: what they leave out

- **A database's default tablespace is shown, not changed**: `ALTER
  DATABASE … SET TABLESPACE` needs no session in the database, and pgMS
  holds one (its pool, the Details charts). P8.7's database actions
  (offline-style "close pgMS's sessions first") are where it belongs.
- **Database Parameters lists the database-wide defaults only**: the
  role-in-database ones (`ALTER ROLE … IN DATABASE`) are on each role's
  Parameters page; pgmo's `Database` does not read them.
- **Membership grants and revokes as the connected role** (`GRANTED BY`
  not offered): a membership another grantor also gave stays after a
  revoke, and the row shows it again — as Privileges' REVOKE (§ P8.5a). From
  16 a superuser's grant is recorded as the bootstrap superuser's, and so is
  its revoke.
- **Membership pages list every role**, held first: no filter row yet (the
  Privileges page's filter is the pattern if a cluster's roles make it
  long). Members leaves out predefined roles not already members; neither
  offers `pg_database_owner`.
- **A role's password state is not shown**: `rolpassword` is superuser-only
  (`pg_authid`), so the page cannot say whether one is set; Remove the
  password clears it either way.
- **Extension owner is static**: PostgreSQL has no `ALTER EXTENSION …
  OWNER`. The Version picker lists `pg_extension_update_paths` targets
  (pgmo `Extension.UpdateTargets`), downgrades included where scripts give
  one.
- **Tablespace Options knows the four parameters of 15–18**; one a later
  release adds is shown read-only until added to `tablespaceOptions`.

## P8.5c Table, Index, View, Function Properties: what they leave out

- **Columns and Constraints are read-only**: adding, altering or commenting
  a column or a constraint, and VALIDATE CONSTRAINT, are offered nowhere
  (Rename and Delete are the tree's; New Table creates them). pgmo has every
  write (`AlterColumn`, `AddConstraint`, `ValidateConstraint`,
  `SetColumnComment`…).
- **No column privileges editor**: a column's own grants are shown in the
  Columns detail (`GRANT SELECT (col)`), not edited; the Privileges page is
  the table's.
- **No persistence change** (`ALTER TABLE … SET LOGGED/UNLOGGED`): it
  rewrites the table; not in pgmo yet.
- **A definition is not edited**: a view's query, a function's or
  procedure's body are shown read-only; CREATE OR REPLACE is Script As's
  (P10). A routine's arguments, a function's return type and an index's key
  cannot be altered by PostgreSQL at all.
- **No per-index size on General or Storage**, though pgmo's
  `Table.IndexSizes` reads it; a B-tree's Fragmentation page shows
  pgstatindex's, read only with pgstattuple installed.
- **Fragmentation measures B-trees only**: pgstatindex refuses other
  methods and partitioned indexes, which get a note. pgstattuple's
  `pgstathashindex` and `pgstatginindex` are not in pgmo yet. The read is
  exact (every page), not gossms's SAMPLED; a page load is cut at 30 s
  like any other. No Script button for the actions: the tree's Maintenance
  cascade has one.
- **A foreign table has no sheet**, nor its indexes (it has none), its
  triggers, rules, policies, statistics, aggregates, types, domains: their
  sheets are not in P8.5's list.
- **The Storage page's tablespace list is read when the page loads**; a
  tablespace created meanwhile appears after F5. pg_global is never offered.

## P8.5d Server Settings: what it leaves out

- **Apply always reloads** (pg_reload_conf) after its ALTER SYSTEM writes, as
  gossms's apply always ran RECONFIGURE: there is no "write the file only".
  It then waits up to 2 s for the reload to take effect (pgmo
  `ReloadConfigurationAndWait`) so the re-read page is current.
- **No pending-reload marker**: a line written by hand to a file and not yet
  reloaded is not flagged. Configuration Files shows the line.
- **New value is free text** for every type: no picker for a bool or an
  enum. A bool's word and a plain number's range are checked before sending;
  an enum is left to the server, which takes values pg_settings does not list
  (`synchronous_commit = true`).
- **No ALTER SYSTEM RESET ALL** (pgmo `AlterSystemResetAll`): it also removes
  what packaging or an operator wrote (`shared_preload_libraries`); offered,
  it wants a confirmation.
- **The SET and ALTER SYSTEM privileges on a parameter** (`GRANT SET ON
  PARAMETER`, pg_parameter_acl) are not shown or edited; ALTER SYSTEM allowed
  shows only `has_parameter_privilege`.
- **A parameter pending a restart starts New value at the files' value**
  only when the role may read pg_file_settings; otherwise at the running
  value, and writing that back is no change.
- **The server node has no Properties** (gossms's Server Properties:
  General, Memory, Connections…). Its facts are Details'; its parameters
  this sheet's.

## P8.6 permission gate: what it leaves out

- **A role created since the probe is unknown, so offered**, as is an object
  it owns; a Refresh of the server or a role folder re-probes. Grants made
  since likewise reach the gate only after a Refresh.
- **The banner says "this role"**: it is `current_user`, which a `role=`
  custom property (SET ROLE at login) makes differ from the user the tree's
  root names.
- **Parameters pages are gated as a whole**: a database owner or a role's
  own defaults cover user-context parameters; a superuser-context one
  (`log_statement`) is refused by the server, not withheld.
- **Owner changes are gated on ownership only**: the server also wants
  membership (from 16, SET) in the new owner, and CREATEDB for a database;
  it refuses the change if those are missing.

## P8.7a Delete, Rename, Move to Schema: what they leave out

- **Known bug: Rename is offered without CREATE on the schema.** RENAME TO of a
  table or function needs it besides USAGE ("permission denied for schema",
  pg15 and pg18), a column's does not; the menu asks ownership and USAGE only.
- **Force on Delete Database** (WITH (FORCE), never ticked when it opens)
  signals the other sessions; it does not get past a prepared transaction, an
  active logical slot or a subscription in the database, and a role that may
  not signal them is refused by the server.
- **No Move to Schema for an extension** (Extension Properties' SET SCHEMA,
  relocatable ones only) nor for a relation's parts, which follow their
  relation; a statistics object moves on its own. **No rename for an
  extension**: PostgreSQL has none.
- **A view's or materialized view's column renames but is not dropped**
  (ALTER TABLE … DROP COLUMN refuses one); Constraints exist on tables and
  foreign tables only.
- **Move to Schema lists every user schema** of the database but the
  object's own; CREATE on the target is the server's to refuse (the gate asks
  only ownership).
- **No DROP INDEX CONCURRENTLY**, no REASSIGN OWNED / DROP OWNED helper before
  a role's drop (pgmo has `Database.ReassignOwned`/`DropOwned`).
- **One object at a time from the tree** (a single selection), a batch from
  the Details pane; Rename and Move are the tree's alone, as gossms.

## P8.7b New dialogs: what they leave out

- **New Sequence is not gated in the menu**: CREATE is per schema and the
  menu holds no schema's ACL; the dialog refuses a schema the role may not
  create in (`schemaCreateRefusal`). Its picker lists every non-system
  schema, those included.
- **No owner on New Sequence** (gossms has none either): Sequence
  Properties changes it. **No Parameters page** on New Role or New Database
  (ALTER … SET after the CREATE): their Properties have it.
- **The Owner picker lists every role but the predefined ones**: the server
  refuses one the connected role is not a member of (16: with SET); the
  picker does not narrow to those.
- **Member Of offers every role but `pg_database_owner`**; a row the role
  may not grant is locked, and refused at OK (`RoleGrantor`) if the facts
  were probed again since. New Role's
  memberships take the server's default options (16: INHERIT from the new
  role's Inherit, SET true); Role Properties' Member Of sets them per grant.
- **The selection does not follow the created object** to its new node; the
  folder reloads (gossms does the same).
- **New Tablespace was driven only to the server's refusal** (a missing
  directory): creating one needs an empty directory the server's account
  owns on the lab hosts, which pgMS's sessions cannot make. Its statement is
  covered by the Script Changes test.
- **New Extension lists only what the database has not installed**, from
  the server's control files; no extension the server lacks can be named.

## P8.7c New dialogs on schemas and relations: what they leave out

- **`TO someone, PUBLIC` is stored as PUBLIC alone** by the server (it
  warns); New Policy sends what was typed and does not warn first.
- **Only New Index and New Policy were driven on pg15**; the others on
  pg18. pgmo's `TestLiveObjectWrites` runs every CREATE on pg15 and pg18.

## P9.3 completion: what it leaves out

- **Where it runs**: the query panel (P9.4) and the New View/Materialized
  View query and New Function/Procedure body editors, all through
  `App.installCompletion`. The object view and Properties Definition pages
  are read-only and get none.
- **Per-keystroke cost** is the cursor's statement plus a copy of the
  script: `sqlparse.SpanCache` (gossms's `PrefixCache` without "GO")
  resumes from the last `;` before both the cursor and the edit; 0.13 ms on a
  5000-statement script against 2.4 ms lexing from the top. Still O(script):
  flattening the lines (`FlattenLinesInto`) on each call. A keystroke that
  bumps the version twice (typing over a selection) costs one cold scan.
- **In a New dialog's editor Tab leaves the editor** with the popup open, Enter
  commits: tuikit's `propsheet.EditorRow` takes Tab before the editor sees it.
- **Ctrl+R reloads in the query panel only** (P9.4); a dialog opened after
  a change reloads on its own.
- **Not resolved**: `U&"…"` names (escapes undecoded);
  a parenthesised join's alias; columns added by a recursive CTE's
  `SEARCH`/`CYCLE`; temporary
  tables (the session's are read by name, for underlining only).
- **In a routine's body**: a `BEGIN ATOMIC` one is read as part of its CREATE;
  a single-quoted one, and a dollar quote inside a body (`EXECUTE $q$ … $q$`),
  offer nothing. A `sql` body's parameters are not offered. In PL/pgSQL a name
  qualified by its block's label or the function's name (`f.p_id`), a `record`'s
  fields even when its query is known, and those of a standalone composite type
  are not either. A `RAISE … USING`'s
  options, `GET DIAGNOSTICS`' items, condition names but `OTHERS`, and
  `t%ROWTYPE` are not offered. A PL/pgSQL statement is found by lexing the body
  from its start: 0.22 ms per keystroke 500 statements in, 2.2 ms 5000 in; 30
  declarations in scope add 0.04 ms.
- **Not offered**: option words inside `WITH (…)` and `EXPLAIN (…)`; sequences
  as FROM items; the modes after `BEGIN`; after a sort item's `AT TIME ZONE` or
  a window's `ORDER BY`, the zone's and frame's words.
- **In DDL** (`sqlparse/ddl.go`), what the snapshot has no names of: indexes,
  sequences, roles, databases, extensions, languages, access methods,
  triggers, policies, a composite type's attributes. A table's constraints are
  offered, but not a domain's, nor after `SET CONSTRAINTS`; `COMMENT ON
  CONSTRAINT` offers them only with its `ON t` already past the cursor. Nor the
  columns ahead of their table (`GRANT SELECT (|) ON t`, a trigger's `UPDATE OF
  |`), a `CREATE STATISTICS`' columns, a range type's `SUBTYPE`, or a routine
  argument's first word, which may be its name or its type. `COPY` offers no
  materialized view, though 18 copies one out.
- **Of configuration parameters** (`completion_settings.go`): a routine's own
  `SET` clause, `GRANT SET ON PARAMETER`, a string parameter's values (the
  schemas of a `search_path`), `SET TRANSACTION`'s modes, and the parameters an
  extension defines once its library is loaded in the tab's session but not in
  the pool's. A read that failed is not retried until Ctrl+R or a reconnect.
- **`*` is not written out** (`completion_expand.go`) over a `NATURAL` join, a
  parenthesised join with an alias, `ROWS FROM`, a function returning
  `anyelement` (`unnest` too), or a derived column named by an expression the
  parser does not know the name of. A MERGE's `INSERT (` offers no "all
  columns".

## Paired tokens at the caret: what they leave out

- **Parentheses around a `;`**: a rule's `DO ALSO (SELECT 1; SELECT 2)` marks
  nothing (`sqledit/pairs.go`): brackets end at a `;`.
- **`THEN`, `ELSE`, `EXCEPTION` and the word after `END`** (`END IF`) are not
  marked; the caret must touch the `END` or its opener.
- **A body whose `LANGUAGE sql` follows it** pairs as PL/pgSQL, as it is
  coloured.
- **Cost**: 1 µs in a 20,000-statement script, but a body is read from its
  start: 22 ms at the end of one of 20,000 lines, once per caret position on a
  pairing token.

## P9.4 query panel: what it leaves out

- **Every row is kept** in memory up to Max fetch rows (Options, 0 for
  none; P9.5).

## P9.5 results: what they leave out

- **A Max fetch rows cut inside a transaction block runs without parallel
  workers**: the server launches none for a row-limited `Execute`, so a
  parallel plan can be slower there than outside a block.
- **Column type names are shown nowhere**: `ColumnTypes` has them, user types
  included, for a header tooltip or Output Column Metadata to come. The
  command line's `type` is still null for a user type (`docs/cli.md`): its
  sink names the columns before the first row, while the session is busy.
- **A psql meta-command inside a statement** (`SELECT 1 \gx`) goes to the
  server, whose syntax error it is; only one that begins a statement is
  refused by pgMS.
- **bytea_output 'escape'** cells are not sniffed for pictures (only `\x…`
  hex is).
- **Results To Text** shows tabs and control characters as the editor
  does, not as psql escapes them; a header with a line break is laid out
  like a cell.

## P9.7 Format Document, files, export: what they leave out

- **A BEGIN ATOMIC body is not laid out**: CREATE FUNCTION has no clause
  rules, so its body keeps the source's lines, as any routine header
  does. A dollar-quoted body is never formatted (one token).
- **A psql script is refused whole** at its first meta-command or COPY
  data's `\.` line; a selection of its SQL statements still formats. A
  selection of COPY rows alone has no backslash to see, and is laid out as
  SQL.
- **CTE SEARCH/CYCLE clauses, MERGE's RETURNING (17+), TABLESAMPLE's
  REPEATABLE, OVERRIDING in odd places** are laid out inline and their
  unreserved words keep their case.
- **The grid sort is code-point order**, not the column's collation; a
  date or timestamp of a non-ISO DateStyle, and an interval of an
  IntervalStyle other than `postgres`, fall back to text.

## P9.8 session settings: what they leave out

- **No Reset to the role's default**: `RESET` in the editor.
- **A script's own SET is not pinned**: Reconnect and a database change
  set again only what was chosen on the toolbar.
- **The settings read after a run is one more round trip**, inside an open
  transaction too; a `statement_timeout` short enough to cancel
  `current_setting` there would fail the transaction.
- **Other settings** (`work_mem`, `role`, `timezone`, `application_name`)
  have no cell: SET in the editor.
- **Autocommit off is not saved** with the window or in Options: each tab
  starts with it on, as psql starts.

## P10.1 scripting: what it leaves out

- **Families without a tree node** (cast, operator, collation, text search
  objects, language) are scripted by pgmo but
  not in the table until Object Explorer lists them.
- **No ALTER for a foreign table, sequence, type or domain**: PostgreSQL's
  ALTERs there change one property each; the Properties sheets' Script
  Changes is that script.
- **Maintenance scripts are the plain forms**; options (FULL, FREEZE,
  CONCURRENTLY, VERBOSE) are typed in the editor, or chosen in the
  Maintenance cascade (P10.4). A foreign table offers no ANALYZE yet.
- **A foreign table's DML templates are checked as text only** in the live
  test: running them needs a wrapper with a handler.
- **Script To File proposes `schema.name.sql`** for a routine, as gossms
  does: two overloads propose one name, the second save asking to
  overwrite.

## P10.3 Generate Scripts: what it leaves out

- **Custom Properties do not reach pg_dump**: they are runtime parameters,
  which libpq refuses as connection keywords, and pg_dump sets the session
  it needs. A `role` set there is not assumed.
- **A partial script is not closed under its dependencies**: a table
  ticked without the types or sequences it uses names them as if present.
  The header says so; closing the set would be a pgmo feature.

## P10.4 Maintenance: what it leaves out

- **Not in the Details pane**: the cascade is Object Explorer's; a Details
  row's menu has Delete and friends only.
- **No schema scope** (REINDEX SCHEMA), no database-wide CLUSTER, no
  ANALYZE of a foreign table, no VERBOSE, PARALLEL, SKIP_LOCKED,
  INDEX_CLEANUP or TABLESPACE: a script (Script on the confirmation, then
  edit).
- **Modal**: a long VACUUM FULL holds the window until it finishes or is
  cancelled; a Background Task form (P10.3's) would free it.

## P11.1 activity collection: what it leaves out

- **Latency timing coverage is unverified**: session settings may differ, so
  the observed ratios can underestimate latency; unavailable intervals are gaps.

## P11.2 dashboards: what they leave out

- **Latency history outliers compress small values**: the adaptive scale
  includes all retained values, so a large outlier can make smaller values
  difficult to see until it leaves history. Scale contraction after removing
  an outlier was not verified visually.
- **Latency Sample bars retain a 0–50 ms reference scale**: values beyond
  the scale are clipped as bars, though their numeric readouts remain visible.
- **No per-relation I/O view on 15** (`pg_statio_*`): it is per database,
  so a cluster-wide view needs a pool per database. Nor a per-process I/O panel from
  `SampleDetail.IOByProcess` on 16+, collected but not drawn.
- **A long statement's work shows when it ends**: a backend reports its
  counters to the cumulative statistics when it goes idle, so one CALL or
  statement running for minutes adds nothing to TPS, tuples or WAL until it
  finishes, then all at once. The waits (a gauge) show it working
  meanwhile; the screen does not say so.
- **Sample's names are cut past half their panel's width** (a database's, a
  wait event's); the full name is not offered.
- **No tooltip on Sample**: its bars carry their values, so a click there
  pins nothing (gossms's pins its memory composition bar, which pgms has no
  counterpart of).

## P11.3 Processes and Blocking: what they leave out

- **The non-superuser gate is unit-tested, not driven**: the lab logins are
  superusers and a second login needs a password; the rule itself was
  probed with `SET ROLE` on pg15 and pg18.
- **No sorting or filtering** of the grids (gossms's have none either), no
  auto-refresh, and no "open the query in an editor".

## P11.4 Locks and Progress: what they leave out

- **No blocking view of locks**: the Locks grid lists, it does not pair a
  waiter with the lock it waits behind (Blocking has the tree by process).
  An `object` lock's `classid` is a number, not the catalog's name.
- **Naming opens a pool per database** with unnamed relations, kept until
  pgmo evicts it; those idle connections show on Processes with Idle
  Sessions on, as the monitor's own application name.

## P11.5 Top Queries: what it leaves out

- **A window reaches back only as far as the panel has been open**: the
  readings (one a minute, thinned to a quarter hour after an hour and four
  hours after a day, kept 30 days) live in the panel and go with it; a window
  longer than that says what it covers. No readings between sessions, none of
  other roles' statements (the server withholds their ids), and a window's
  rows carry only the differenceable counters (no min/max/stddev, I/O times,
  JIT). A cluster of thousands of statements keeps hundreds of readings of
  them in memory.
- **Show Plan plans as pgMS's login** with the database's default
  `search_path`, not the original session's: an unqualified name the
  original resolved elsewhere fails or plans another relation.
- **pgMS's own reads are counted** among the statements (the setup read,
  Top, EXPLAIN): the extension cannot be told to skip a session.
- **No footer actions** for the panel, and no keyboard path to the toolbar
  but F5 (as gossms's Query Store panel).
- **An open panel is not re-pointed** by opening Top Queries again on the
  same database from the server (all) or the node (one): it is raised with
  its own Database choice.

## P11.6 Server Log viewer: what it leaves out

- **The non-superuser paths are unit-tested, not driven** (pg_monitor's
  listing, the current files alone, Rotate withheld): the lab logins are
  superusers (§ P11.3).
- **A file is parsed with today's `log_line_prefix`**: an older stderr
  file written under another prefix parses as unformatted lines. csvlog
  and jsonlog are unaffected.
- **No severity selector**: the Filter matches text ("ERROR"), not a
  severity and above.
- **No Object Explorer nodes for log files**, and no footer action.

## P12.1 EXPLAIN plan model: what it leaves out

- **A CTE read by several CTE Scans** is charged in full to the first;
  the others keep the share of its work they pulled.
- **An InitPlan used by several nodes** is charged to the first in
  preorder, which may not be where it ran first.
- **A real overestimate can go unreported** on a node its parent may have
  stopped reading (`cut_short.go`): either side of a Merge Join, a subplan
  returning one row.
- **A Gather that never ran** gives its input one process.
- **psql's aligned output** ("QUERY PLAN" header, "+" continuations) is not
  a plan document: saving needs `-At` or `\o` of unaligned output.

## P12.2 EXPLAIN plan viewer: what it leaves out

- **The Text tab's two guesses** (`docs/decisions.md` § EXPLAIN plan viewer):
  the server also names a trigger's relation for one fired on a table the
  statement did not modify.
- **A large Seq Scan on an estimated plan** is judged by the rows the
  planner expects it to return: a filter that removes most of a large
  table hides it.
- **A Hash whose batches grew** ("Batches: 4 (originally 1)") is checked
  against explain.c and a unit test, not a live plan: the live cases did
  not make one.
- **The statement bar's text** is auto_explain's Query Text; EXPLAIN's own
  plan of several statements (a rule's rewrite) shows none.

## P12.3 Query window plans: what they leave out

- **Writes are told by keyword**: a SELECT calling a function that writes
  runs without the prompt (rolled back all the same), and a WITH whose
  column or alias is named `insert`, unquoted, asks needlessly.
- **What a rollback cannot undo is not undone**: sequences advanced by
  nextval, work through dblink, a notice sent.
- **No generic plan**: a statement holding `$1` fails as Execute's would;
  Top Queries' Show Plan is the way to GENERIC_PLAN.
- **Driven on pg18 only**; the session code is live-tested on pg15–pg18
  (`TestLiveExplainEstimated`, `TestLiveActualPlan`).

## P12.4 Plan comparison: what it leaves out

- **Pairing is greedy by sibling order**: an Append whose partitions were
  pruned differently pairs what matches and leaves the rest one-sided; a
  subtree that moved under another parent shows twice, once a side.
- **Node times are not compared**, only shown in each plan; a comparison
  of two analyzed runs says nothing about which node got slower.
- **No graph side by side**: the comparison is gossms's two grids; Enter
  opens a side in its own plan panel.
- **A `.json` that is a plan cannot be opened as text** from File > Open;
  its JSON tab holds the document, and Copy takes it.

## P13.3 Backup dialog: what it leaves out

- **No per-method compression level** (`gzip:9`, `zstd:19`): the method's
  default level only. pg_dump 15 gets gzip at 6 and refuses lz4/zstd.
- **No other pg_dump switches** (`--role`, `--inserts`, `--no-comments`,
  `--no-tablespaces`, `--exclude-table-data-and-children`…); `--section` as
  the pre-data and post-data contents alone, one at a time.
- **The last folder is the session's, then the history's** (P13.6): a
  backup that failed is not recorded, so only a success carries its folder
  to the next session.

## P13.4 Restore dialog: what it leaves out

- **No selective restore**: no entry picker over the `--list` (`--use-list`),
  no `--schema`/`--table`: only the contents (schema, data, pre-data,
  post-data).
- **A restore of some contents shows no percentage**: `--list` does not say
  which section an entry is in.
- **A database pgMS creates takes the server's defaults** (encoding, locale,
  owner = the connected role): `--create` is the way to keep the dumped
  database's.
- **Other sessions on a `--create --clean` target are not terminated**:
  pgMS releases its own idle connections; another session makes
  pg_restore's DROP DATABASE fail, which is the failure shown.
- **The percentage is approximate**: a few entries (an ACL, the encoding)
  print no step line, so a run can jump from below 100.
- **Validate's command line on Windows is cmd's**: in PowerShell a quoted
  program path needs `& ` before it, and an argument holding `"` or `%` is
  escaped with carets, which PowerShell does not read.

## P13.5 Back Up Globals: what it leaves out

- **No restore of a globals script in pgMS**: it is replayed with psql;
  a query window would need its `\restrict` lines stripped (StripRestrict)
  and a role that exists already fails its CREATE ROLE.
- **No `--no-comments`, `--no-security-labels`, `--no-tablespaces`,
  `--binary-upgrade`** or a roles' filter: the plan named roles and
  tablespaces.
- **Not driven as a role that is not a superuser**: the Connect dialog
  would not open a session with a `role` Custom Property; the forced
  box is unit-tested over a probed fake, pg_dumpall's refusal live.

## P13.6 Backup history: what it leaves out

- **Only backups pgMS ran on this machine**: a `pg_dump` run elsewhere, or
  by another pgMS, is not in it; a restore is not recorded (gossms's msdb
  restorehistory has no counterpart read anywhere either).
- **No delete or prune** from the list: the file keeps the newest 1000; a
  missing file stays listed, marked.
- **A record without a system identifier** (an old one, or made by a role
  refused `pg_control_system()`) is listed only under the address it was
  made at.

## P14.3 Replication: what it leaves out

- **The standby half is unit-tested only**: no lab cluster is a standby
  (§ Environment), so the dashboard's standby summary (replayed and
  received positions, replay delay, the WAL receiver) and a standby's
  synced slots have never been driven live.
- **A role without pg_read_all_stats** was not driven live: the note
  saying the server withheld sender details, and the "—" cells, are
  unit-tested; pgmo's live suite covers the read.
- **Properties are read only** and only a publication's and a
  subscription's: a slot has none, Details shows every field pgmo
  reads. A publication's and subscription's tables are Properties pages,
  not child folders, and their leaf Details stays the record, not gossms's
  list of articles; a publication's comment is shown, not edited. gossms's
  Snapshot, Subscription Options and publisher-side Subscriptions pages
  have no PostgreSQL counterpart.
- **No WAL Senders folder** in the tree: a sender is a process, not a
  catalog object; its lag is the dashboard's. Nor a cluster-wide
  Subscriptions folder under Replication (gossms's Local Subscriptions):
  each database lists its own, and the dashboard lists every one.
- **Writes** (create or drop a slot, publication or subscription, enable,
  disable, refresh, skip) are P16.3's deferred family (D4: read-only v1).
- **The dashboard reads on Object Explorer's connection**, as gossms's
  Always On dashboard does, not on a connection of its own as Activity
  Monitor does: seven short reads per tick, every 10 s by default.
- **No history**: each reading replaces the last; lag over time would be
  an Activity Monitor–style collector.

## Command line: what it leaves out

- **`script db` has no object groups**: Generate Scripts' Objects page
  (`scripting.ObjectGroups`) has no option on the command line.

## Packaging: .sql file association

- **macOS has no `.sql` association** (as gossms). Linux lists pgMS under
  Open With via `MimeType=` in `packaging/linux/pgms.desktop`; pgms has no
  Windows Store package (out of plan), so the Windows archive registers
  nothing. A Homebrew formula cannot add one, because LaunchServices learns
  document types only from an `.app` bundle's `Info.plist`
  (`CFBundleDocumentTypes` plus a `UTImportedTypeDeclarations` entry for
  `.sql`). Closing this would take a launcher `pgMS.app` that runs
  `pgms <file>` in a terminal, a Homebrew Cask that installs it, and
  Developer ID signing plus notarization.
- **The Linux association was checked with `gio mime`, not a double-click in
  a desktop session** (P15.2.4), and under Linuxbrew it is usually invisible:
  `/home/linuxbrew/.linuxbrew/share` is not on `XDG_DATA_DIRS` by default.
  The same applies to the launcher itself.

## P15.2 packaging: what a release run still needs

- **Homebrew deploy key** (P15.2.2): the `homebrew` job checks out
  `radix29/homebrew-tap` with `secrets.HOMEBREW_TAP_DEPLOY_KEY`, which
  radix29/pgms does not have yet (it has no secrets at all), and the tap's
  only deploy key is gossms's. Before the first tag the author adds a
  write-enabled deploy key "pgms release workflow" on the tap and its
  private half as that secret on radix29/pgms. Until then the job fails at
  checkout, after the release itself has published (it does not block it).
- **APT deploy key and signing key** (P15.2.3): the `apt` job needs
  `secrets.APT_REPO_DEPLOY_KEY` (a write-enabled deploy key "pgms release
  workflow" on `radix29/apt`, whose only key is gossms's) and
  `secrets.APT_REPO_GPG_KEY` (the private half of the existing repository
  key, the one published as `gossms.asc` — the same value gossms holds).
  Both are the author's to add on radix29/pgms. Missing either fails the job
  at checkout or signing, after the release has published.
- **radix29/apt's README** documents only gossms, and its keyring/list
  file names are `gossms.*`. The workflow never touches it; the author adds
  a pgms install section (`apt-get install pgms`, same key and source line —
  one source line serves both packages).
- **Concurrent pushes to radix29/apt**: gossms and pgms both push there; if
  both release at once the second push is rejected (non-fast-forward) and
  its `apt` job fails — re-run it.
- **Never run in Actions**: the render, commit and verify steps were
  dry-run locally only; the first real run is the v0.1.0 tag.

## P15.2.5 Check for Updates by install channel: what was not exercised

- **No live success against radix29/pgms**: it has no published release, so
  the real check reports "github returned 404 Not Found" until v0.1.0. The success path was driven against gossms's releases API in a
  throwaway build.
- **APT detection was not run against a real install**: `pgms.list` matching
  is unit-tested on a stand-in list; installing the `.deb` needs root. The
  Homebrew path was driven from a fake `Cellar/pgms/<v>/bin` with the
  `bin/` symlink on Linux, not a real `brew install` or macOS.
- **The Store channel is still gossms's `AppxManifest.xml` file check**
  (`version.StoreInstall`), not `GetCurrentPackageFullName`: a Win32 call
  needs a `_windows.go` file, which the existing comment rules out. Hiding
  the menu item has not been seen in a real MSIX install (no Store package
  yet).
