# Fix progress

Log of the bug-fixing loop over pgms and pgmo restarted 2026-12-24 (evening) on
branch `fix/open_threads` of both. Earlier logs are in git history
(`git show 08792fd^:docs/fix_progress.md`, `git show 7db46e3:docs/fix_progress.md`).
One entry per issue, with any decision taken; what could not be decided is under
§ Needs the author.

## Fixed

1. **The results grid sorted intervals, addresses and WAL positions as text, and
   dates outside years 1-9999 wrongly** (pgms): `10 days` came before `2 days`,
   `10.0.0.10` before `10.0.0.2`, and a `-infinity` or BC timestamptz after every
   other. They sort by value now, in the order pg15 and pg18 give. *Decision:*
   only IntervalStyle `postgres` and DateStyle ISO are read; others stay text.
2. **A click on a plan view's tool could act on a plan that had just replaced
   the one on screen** (pgms; port of gossms 827ac42).
3. **`pg_catalog.` at the end of a line left the object on the next line
   uncoloured** (pgms; the idea of gossms 09adb2e).
4. **A foreign table that is a partition came back with its parent's column
   order** (pgmo; fix 5 of the last loop, for foreign tables). Found by
   scripting every contrib module's regression database whole on pg15 and pg18
   (95 databases) and comparing with pg_dump: this was the only difference.
5. **Object Explorer offered actions the server or pgmo always refuses** (pgms).
   Found by running every Delete, Rename, Move and Script As of the whole tree
   over PostgreSQL's regression database, on pg15 and pg18, in transactions
   rolled back. Greyed with the reason now: Delete and Rename on what a child
   table or partition inherits (columns, constraints, triggers), on an index
   attached to a parent's or backing a constraint, on a typed table's columns;
   Move on a sequence a column owns; Delete on an identity's sequence and a
   multirange type; Script As on an inherited constraint or trigger and a
   constraint's index; SELECT To on a trigger function. `pgms script object` on
   one exits 2, not 1. A live test checks they are withheld exactly where the
   server refuses. *Decision:* a partition key's column and a range type's
   constructor functions stay offered: the listings do not tell them, and the
   server's message does. The same crawl loaded every Details pane and
   Properties page without an error, and no unedited page writes anything.
6. **Delete was withheld from a schema's owner** (pgms) on objects in the schema
   that another role owns, though PostgreSQL lets them drop any (tables, views,
   routines, sequences, types, domains, indexes, statistics). The gate knew only
   the object's own owner. The same crawl as in 5, run as five roles that are
   not superusers on pg15 and pg18, now finds the gate and the server agreeing
   on every object. *Decision:* the schemas' owners are read only when a listing
   holds an object the role could not otherwise drop, so a superuser's tree
   costs no extra query.
7. **The Maintenance menu offered commands the server always refuses** (pgms,
   pgmo): Reindex Concurrently on an exclusion constraint's index (also from 18
   a WITHOUT OVERLAPS key's), and Refresh Data Concurrently on a materialized
   view that is not populated or has no unique index on plain columns. Both are
   greyed with the reason, and the index's Fragmentation page has no Reindex
   Concurrently button there. pgmo reads the view's fact as the new
   `MaterializedView.ConcurrentKey`. Found by running every command the menu
   offers on every table, view and index of two databases on pg15 and pg18.
   *Decision:* Reindex Concurrently on a **table** with such an index stays
   offered: the server rebuilds the rest and says what it skipped.
8. **Index Properties' Fragmentation page hid Reindex and Analyze from a role
   granted MAINTAIN** (pgms, PostgreSQL 17 and later), while the tree's menu
   offered them: the page did not pass the relation's privileges to the
   permission check.
9. **The Maintenance menu was offered on objects in a schema the role has no
   USAGE on** (pgms, pgmo), which the server refuses ("permission denied for
   schema"). Seen in the crawl of entry 7 as a database owner's Vacuum and
   Analyze; it holds for every command on a table, view or index, their own
   owner's and the schema's owner's included. Greyed with "needs USAGE on the
   schema" now, on Index Properties' Fragmentation page too. pgmo's probe also
   reads `pg_read_all_data` and `pg_write_all_data`, which stand in for it. A
   live test runs every command as such roles on pg15 to pg18.
10. **Delete, Rename and Move to Schema had the same gap** (pgms), on every kind
   of object in a schema and on a relation's parts (columns, constraints,
   indexes, triggers, policies, rules, statistics). Greyed the same way; a live
   test runs each on every kind. *Decision:* a listing of objects in a schema,
   or of parts of a relation the role owns, reads the schemas once for a role
   that is not a superuser.

## Needs the author

Nothing open.

## Stopped here

The author stopped the loop on 2026-12-24, before it ran out of places to look.

Checked, nothing found: `data export` then `data import` of every small table of
two databases in CSV, TSV and JSON Lines (a one-column CSV loads NULL as an
empty string, as `docs/cli.md` says); `security grant` and `revoke` on
every kind of object in a schema, on a schema and on a database, read back, on
pg15 and pg18; completion after a join's comma (gossms be56b1c), already here.

Not checked:

- the CLI's `db set`, `server config` changes and `maint restore`;
- plan text over the regression suite's EXPLAINs, and its SQL through the
  formatter and classifier on pg15;
- the log viewer and Activity Monitor as a role that is not a superuser;
- the permission crawls on pg16 and pg17, and anything on Windows.
