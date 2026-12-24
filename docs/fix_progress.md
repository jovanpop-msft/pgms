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
5. **Delete and Rename were offered on what a child table or partition inherits,
   and always failed** (pgms): its inherited columns, constraints and triggers,
   an index attached to the parent's, and an index backing a constraint. They
   are greyed with the reason now, as is Script Trigger as on a partition's copy
   (`pgms script object` on one exits 2, not 1). A live test runs every Delete
   and Rename on pg15 and pg18 and checks they are withheld exactly where the
   server refuses. *Decision:* a partition key's column stays offered, the tree
   not knowing the key's columns.

## Needs the author

Nothing open.
