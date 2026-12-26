# Fix progress

Log of the bug-fixing loop over pgms and pgmo restarted 2026-12-25 on branch
`fix/open_threads` of both, and again the same day from item 14. Earlier logs are in git history
(`git show 39a0143:docs/fix_progress.md` is the last). One entry per issue, with
any decision taken; what could not be decided is under § Needs the author.

## Fixed

1. **DROP And CREATE lost three links of an object without a word** (pgmo;
   Script As in pgms). The server drops them with the object and refuses
   nothing: a function's or operator's loose place in an operator family;
   `DEPENDS ON EXTENSION` on a function, procedure, index, trigger or
   materialized view, which `CREATE OR REPLACE` loses too, so an ALTER script
   did as well; and a table's place in a subscription. Found by running every
   object's own script over PostgreSQL's regression database and comparing
   `pg_dump` before and after, on pg15 and pg18. *Decision:* the script restates
   the first two; the third is a warning naming `ALTER SUBSCRIPTION … REFRESH
   PUBLICATION`, since that copies the table's rows again and cannot run in a
   transaction.
2. **A name typed in a list page and never added was dropped by OK** (pgms),
   which said "Properties saved" or created the object: a parameter on every
   Parameters and Storage page, a column in New Table, and the like on the other
   New dialogs' lists. OK, Apply and Script Changes refuse it now, naming it:
   "press Add, or clear the name". *Decision:* refused, not added in its place:
   an item added blind has no value or type yet. Done in pgms; gossms, on the
   same tuikit editor, has it since `08958ab`.
3. **The query window refused a COPY to or from a server file that names
   anything `stdin` or `stdout`** (pgms), such as `COPY (SELECT a FROM stdin) TO
   '/tmp/x'`. Only the word after COPY's own FROM or TO counts now. The server
   takes `FROM STDOUT` as `FROM STDIN`, so the rows after one are data to the
   editor's tab expansion and table names too.
4. **Revoking a privilege on a table silently took it off its columns** (pgms).
   The server's REVOKE on a table, view or materialized view also revokes the
   same privilege granted on single columns, which the Privileges page does not
   show. It asks first now, naming the role and the columns. *Decision:* "may
   lose", as a column grant made by another grantor stays. The command line
   already counted them.
5. **Properties and the New dialogs dropped the server's warnings** (pgmo,
   pgms). A role holding the grant option for SELECT alone that granted UPDATE
   on the Privileges page read "Properties saved": the server grants nothing and
   says so only as a WARNING. pgmo's new `WithNotices` delivers what a write
   raises; the success message carries the first two warnings now. *Decision:*
   warnings only, as a NOTICE says what the write did.
6. **"All columns" after a `*` offered the wrong list in two cases** (pgms).
   In `CREATE TABLE t AS SELECT *` and `SELECT * INTO TABLE t` the table being
   made counted as one being read: with a `t` already there the text did not
   run, without one nothing was offered. `CREATE … AS WITH …` found none of its
   CTEs either. And the columns a recursive CTE's `SEARCH` and `CYCLE` clauses
   add were left out; they complete by name now too. Found by describing 3,172
   expansions over the regression suite's SQL on pg15 and pg18 beside the
   original: none differs now.
7. **The results grid sorted `ctid` as text** (pgms), `(0,10)` before `(0,2)`.
   By block and item now, as the server orders it.

8. **The command line classed a pg_cron function call as a plain write** (pgms),
   so `SELECT cron.schedule(…)` passed where the `job` commands need admin. Any
   function called in schema `cron` is `admin` with `exec` now. (Found
   uncommitted in the tree when this loop started, with three doc touch-ups;
   tested and committed.)

9. **`CREATE SCHEMA … GRANT` was classed `ddl`** (pgms command line): its
   schema elements may be GRANTs, so `--allow ddl` granted privileges. `admin`
   now.

10. **Script To File proposed one name for two overloads** (pgms). A routine's
    name carries its argument types now. *Decision:* for every routine with
    arguments, not only overloaded ones: the tree does not know which are, and
    the types are its identity, as the node's label shows.

11. **The query window's settings read broke `SET TRANSACTION`** (pgms). The
    `SELECT` sent after every run was the first query of a block that had only
    begun: `SET TRANSACTION ISOLATION LEVEL …` in the next run was refused
    (25001), and a `REPEATABLE READ` block took its snapshot before the user's
    first query. Such a block is asked by `SHOW` now. The reads in a block also
    run under a savepoint, so a short `statement_timeout` no longer fails the
    user's transaction. *Decision:* the schemas and temporary relations, which
    need a query, stay as last read until the block has run one.

12. **A partitioned table listed as 0 B** (pgmo, pgms Details). `TableSizes`
    has a `Tree` sum now, which the Tables folder shows for one. *Decision:*
    the folder list only; the table's own pages and `db table-sizes` keep
    saying its partitions hold the rows, as documented.

13. **Review of items 10 and 11** (pgms). A failed `SAVEPOINT` read as empty
    settings; a block ended by the commit prompt left the next one asked by a
    query; the `SHOW` read ran outside the savepoint; and overloads differing
    only past the file name's length limit still shared a name, which ends in a
    hash of the types when cut now.

14. **The Privileges grid offered PUBLIC "Grant With Grant"** (pgms), which the
    server always refuses (0LP01), after the page's plain grants had landed.
    PUBLIC's cell goes from Grant to (none) now, as the command line refuses it.

15. **Names and text of a database not in UTF-8 were read and written wrong**
    (pgmo, pgms). No `client_encoding` was asked for, so a LATIN1 database's
    `tablé` was listed mangled and never found, and an `é` typed in was stored
    as two characters. pgmo's new `UseUTF8` is on every connection now, the
    Entra ones included. *Decision:* a SQL_ASCII database keeps passing its
    bytes as stored: the server cannot convert there, and one name that is no
    UTF-8 would fail a whole listing. Text already stored wrong is not repaired.

16. **A script's own `SET client_encoding` had the same effect** (pgms), as
    every `pg_dump` script of a LATIN1 database has one. The session puts it
    back after the statement and says so in Messages.

17. **After `DISCARD ALL` or `DEALLOCATE ALL` the query window kept showing the
    old `search_path` and timeout** (pgms) until the next run: its own read had
    been prepared, and those drop it. Its reads are not prepared now, so
    `pg_prepared_statements` lists only the script's own.

18. **A backup's include or exclude pattern past ASCII matched nothing in a
    database of another encoding** (pgms), so an excluded table was in the dump.
    `pg_dump` sends its patterns, which are UTF-8, in the encoding it dumps in.
    *Decision:* such a dump alone is written in UTF-8 (`--encoding=UTF8`); any
    other stays in the database's own, whose every byte can be dumped.

19. **Listing the sizes of thousands of tables spent seconds compiling its own
    query** (pgmo): the partition sums added by item 12 ran per table, which
    took the planner's estimate past `jit_above_cost` from about 4,000 tables.
    They run over the partitioned tables of the listing alone now: at 30,000
    tables the estimate falls from 760,000 to 13,000. The sizes themselves still
    take the server some 10 s there.

20. **The first connection to a server took a second longer than it needed**
    (pgmo): the pg_cron setup read, sent as the Object Explorer connects, joined
    `pg_settings` seven times, and the server's estimate of that had it spend
    1.1 s compiling the statement, in an empty database too. The server log's
    settings read was written the same way. Both read `pg_settings` once now:
    `job list` on the scratch pg18 went from 1.2 s to 0.05 s, with the same
    output as a superuser and as a plain role.

Restarted 2026-12-26 on branch `fix/open_thread` of both.

21. **Enter after a quoted name typed in full added the schema instead of
    breaking the line** (pgms), as after `FROM "Orders"` with `sales."Orders"`
    off the `search_path`. The check compared the name's length without its
    quotes; it compares the candidate's last part now. A regression of
    2026-12-26, found in review.

22. **Listing thousands of tables was slow** (pgmo), the first of § Not checked
    yet: the extension, comment and parents were read in subqueries per table,
    which took the planner's estimate past `jit_above_cost`. They are joins now,
    in the views' listings too: 30,000 tables on pg15 and pg18 went from 5.1 s to
    0.8 s, every row the same. By name the parents stay a subquery.

23. **Ticking one option of a membership another role granted turned on others**
    (pgms, Member Of and Members, PostgreSQL 16+). With `INHERIT FALSE, SET FALSE`
    from another grantor, ticking Admin sent `GRANT … WITH ADMIN TRUE`: a second
    grant, whose options left out take the defaults, so the member could inherit
    and `SET ROLE` too. Those shown off are written `FALSE` now, and turning one
    off is `REVOKE … OPTION FOR`, which adds no grant. *Decision:* turning off an
    option only another grantor gave changes nothing, and the server's warning
    says so. The CLI's `add-member` keeps `GRANT`'s own meaning; its warning says a
    grant may be added now. Every change is round-tripped live by
    `TestLiveRoleMembershipRoundTrip` (pg15, pg16, pg18).

24. **A function's `COST 0.1` read as `0.10000000149011612`** (pgmo; Function
    Properties and Details in pgms). `procost` and `prorows` are `real`, widened
    by the read; they are the numbers they were written as now.
25. **IntelliSense offered nothing inside a `LATERAL` query or a parenthesised
    join's `ON`** (pgms). A `LATERAL` query reads the items before it, and a
    derived table or CTE of a correlated subquery the queries around it; both
    read nothing. `FROM (a JOIN b ON a.|)` was taken for a place for a table,
    and `((SELECT …) s JOIN b …)` for one query, `s` lost. An outer query's
    alias is offered too, not only its columns after `alias.`. Found by asking
    for every name of the regression suite's `select` and `join` queries by its
    first letter, 993 of them.
26. **IntelliSense offered no names in a `VALUES` row, a `WINDOW` clause or what a
    `MERGE` inserts** (pgms): `VALUES (no|)` not even `now()`. They take an
    expression like any other place now, `DEFAULT` too in a row; a MERGE's
    insert list completes as an INSERT's, and each `WHEN` offers only the side
    the server lets it read. Decision: what the same search showed missing as a
    feature (system columns, output names in `ORDER BY`, `old.`/`new.`) is in
    `open-threads.md`, not added.
27. **A commit cut off by a lost connection was called rolled back** (pgms).
    `query run --transaction commit` answered `rolled-back`, and closing a query
    window "the server rolled the transaction back", with the row committed on
    pg18. It is `unknown` now, exit 3, and the window says to check the data. An
    unwrapped script's hint said "Run the script again", what it had committed
    or not; it says to check first.
28. **A failed connect's status line gave no reason** (pgms; Activity Monitor,
    the Replication Dashboard and the topology's too). With `sslmode=prefer`, the default, pgx tries twice and
    writes each reason on a line of its own; the line shown was the heading,
    ``failed to connect to `user=… database=…`:``. The last try's reason is shown.
29. **Activity Monitor's charts froze without a word when the server went away**
    (pgms). The message beside the controls was drawn whole or not at all, and a
    connection's error never fits. It is cut to fit, `Stale:` ahead of it while
    old samples show, and the status history has it whole. gossms is not affected:
    a row of its own under the heading has the error.

## Needs the author

Nothing open.

## Checked, nothing found

- **W99**, on a scratch pg18 primary and standby failed over twice: a
  connection is pinned to the server that answered (pgmo `Endpoint`), so its
  identity cannot go stale; the dashboard's role follows a promotion at its next
  reading, a failed read says so and keeps the last; lag never measured is "—".
- The CLI's reads, refusals, backups and corruption check against a standby; the
  Activity Monitor on one.
- The Server Log viewer and Activity Monitor in the TUI as a plain role and a
  `pg_monitor` member, with and without EXECUTE on the log functions.
- pgmo's whole live suite on pg15 to pg18.
- Every Properties page of the regression database (1383 objects, 7488 pages):
  each loads, is clean, and writes nothing unedited.
- An edit of every text, check and picker row on every kind of Properties page,
  applied, read back and undone: each lands, and moves nothing it should not
  (a sequence's type moves its default maximum). Grids (privileges, parameters)
  and the Comment editor were not in it.
- The whole tree and its Details over the regression database (pg15, pg18) and
  one of odd names: no error, no two nodes with one key.
- Generate Scripts of the whole regression database (1,491 objects) and one of
  odd names, replayed into an empty database on pg15 and pg18: no error, and
  `pg_dump` differs only by the documented gaps (inherited column order, an
  invalid partitioned index).
- What the New dialogs' tests script, run on pg15 and pg18: no statement the
  server cannot parse.
- The editor's unknown-table marks over the regression suite's SQL on pg15 and
  pg18: of 15,341 names in statements the server accepts, none is marked.
- The statement splitter against what psql sends, over the regression suite's
  446 scripts (90,845 statements): the only differences are psql's own (its
  variables and inline meta-commands, COPY's rows).
- `data export` and `import` of odd names and values in CSV, TSV and JSON Lines.
- Fix 1 again over the regression database's functions and operators, pg15 and
  pg18: nothing is lost now.
- pgms's live tests on pg15 and pg18, and its unit tests on Windows.
- Privilege grids, parameter lists and the Comment editor on every kind of
  Properties sheet (odd names, pg15 and pg18), each edit applied, read back and
  undone: only item 14.
- Session defaults set odd (`bytea_output`, `IntervalStyle`, `DateStyle`,
  `extra_float_digits`, serializable, `quote_all_identifiers`, an empty
  `search_path`): both live suites fail only where a test expects the default's
  text. `standard_conforming_strings` off is the documented refusal.
- Back Up Globals in the TUI as a plain role, pg18: passwords left out, and said
  so; the CLI's on pg15 and pg18.
- What the gate says of signalling a process against what the server answers,
  for every process and six roles on pg15 and pg18: they agree.
- The pg_cron folder and New Job as a role with only USAGE on `cron`; `job list`
  and `job create` as four roles.
- `query run` of odd values and column names in text, JSON, CSV, Markdown and
  JSON Lines.
- Seven fuzz targets of pgms, 150 s each: nothing found.
- The race detector over both repos, and pgms's unit tests on Windows, at
  `45a7683` (2026-12-26).
- `data import` and `export` of non-ASCII in a LATIN1 database, CSV and JSON
  Lines, one character it lacks among them.
- The `job` commands (pg15, pg18) and the job's menu, Properties and Delete in
  the TUI (pg18) as a role with only USAGE on `cron`. One granted EXECUTE on
  `cron.alter_job` was not tried: that is a grant on the lab's own extension.
- The tablespace Properties pages: options edited, applied and read back (pg15,
  pg18).
- The other CLI reads against 30,000 tables: nothing else is compiled; sizes cost
  the server its file reads.
- What a query is classed as (read, write, …) against some 80 statements meant to
  slip through, and leaving a read-only session (`RESET ALL`, `DISCARD ALL`,
  `set_config`), pg18.
- The formatter over 50,270 statements of the regression, contrib and PL/pgSQL
  suites, parsed by pg18 before and after: nothing changes meaning, and
  formatting twice changes nothing.
- The plan's Text tab against the server's own text over the regression suite on
  pg15 and pg18 (39,390 plans on pg18): run-to-run noise, the trigger relation
  open-threads.md records, and `Rows Removed by Filter: 0`, which the server
  writes for an average that rounds to 0 and the JSON does not tell from none.
- `maint backup` and `restore` in every format, with and without `--clean` and
  `--create`, of databases named to break a connection string or a shell (pg15,
  pg18): `pg_dump` of the copy is that of the original.
- Every name of 70 regression suites' queries typed by its first letter, pg18
  (some 14,000, after items 25 and 26): what completion does not offer is a new name
  being declared or a gap `open-threads.md` lists.
- The link cut, refused or hung through a proxy, pg18: `query run`, a query tab
  (Reconnect works), Object Explorer (gives up at 30 s, F5 recovers), Activity
  Monitor; items 27 to 29 came of it.
- gossms has fix 2 since `08958ab`. The two cases it adds (a value typed with
  nothing selected, a new name typed over the selected item's) cannot arise in
  pgms: the value is locked without a selection, and a new name has its own field.
- gosmo's three commits after the baseline (`b2a9dbd`, `6e7fbb5`, `c36ada7`):
  their fixes are of go-mssqldb's message stream and SQL Server's modules.
- Everything again after item 29: lint, both repos under `-race`, pgms's unit
  tests on Windows, both live suites on pg15 and pg18. Two of pgmo's live tests
  failed by their own fault and are fixed: a LATIN1 fixture written without
  `client_encoding`, and a log read from its start within 5 s.
- gossms for items 21, 23 and 29: none applies. Enter after `[Order Lines]`, bare,
  bracketed or qualified, breaks the line; a SQL Server membership has no options.

## Not checked yet

Nothing left of what was listed.
