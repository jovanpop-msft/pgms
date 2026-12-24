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

## Needs the author

Nothing open.
