# Fix progress

Log of the bug-fixing loop over pgms and pgmo restarted 2026-12-24 (night) on
branch `fix/open_threads` of both. Earlier logs are in git history
(`git show f9b1f14:docs/fix_progress.md` is the last). One entry per issue, with
any decision taken; what could not be decided is under § Needs the author.

## Fixed

1. **Rename was offered without CREATE on the schema** (pgms), which the server
   refuses for a relation, index, routine or statistics object ("permission
   denied for schema"), not for a type, a domain or a relation's part. Greyed
   with "needs CREATE on the schema" now. `TestLiveObjectOpsGate` has a schema
   the role may use but not create in; gate and server agree on pg15 to pg18.
2. **A `Search_Path` typed in capitals on a Parameters page stored one schema
   named "app, public"** (pgmo): `ParameterSetting.Values` split a list
   parameter's value only under the name's stored spelling, while the server
   takes any case. A test asserted the old behaviour as "not list-quoted"; the
   server disagrees (pg15).
3. **`db set` refused `role` and `session_authorization`** (pgms) as unknown
   parameters, though a database stores defaults for them and `db info` lists
   them: one could be neither set nor reset. `pg_settings` leaves the two out.
   Checked on pg15 and pg18.
4. **A negative number was taken for an option on the command line** (pgms):
   `server config set log_min_duration_statement -1` was "unknown option -1",
   though the command's help said only a value starting with `--` needs a `--`
   first. *Decision:* a token that is a number is a value everywhere, as no
   option's short name is a digit. The restart warning of a parameter whose
   running value is empty reads "runs empty until" now. Found by driving
   `server config set`, `reset`, `get` and `list` on scratch pg15 and pg18
   clusters.
5. **The plan viewer's Text tab left out a trigger's relation the server
   names** (pgms) where the trigger fired on a partition a row was routed to,
   or the statement modified several partitions. Found by comparing the
   rendered text with `EXPLAIN (FORMAT TEXT)` over PostgreSQL's regression
   suite on pg15 and pg18. *Decision:* where the second relation shows nowhere
   in the JSON (a foreign key's other table that fired nothing, a partition
   with a statement trigger alone) it stays unnamed: it cannot be told.
6. **An analyzed MERGE into a partitioned table did not open as a plan** (pgmo,
   pgms). The server's own JSON is invalid there (pg15 to pg18): "Tuples
   Inserted" and the other counts are inside the "Target Tables" array. The
   query window and `plan actual` dropped the plan with "a rule rewrites it to
   nothing"; a saved one gave a parse error. pgmo's new `RepairExplainJSON`
   moves the counts after the array, and a saved plan is valid JSON.
   *Decision:* only that one fault is repaired; any other invalid document is
   still refused.

## Needs the author

Nothing open.

## Stopped here

The author stopped the loop on 2026-12-25, before it ran out of places to look.
The MERGE plan it had found by then was fixed after.

Checked, nothing found:

- `db set`, `maint restore` (every format and option refusal) on throwaway
  databases, pg15 and pg18; the CLI's reads as a plain role, a `pg_monitor`
  member and a database's owner on scratch clusters;
- the regression suite's SQL (pg15's and pg18's) through the formatter
  (idempotent, same results) and the classifier (nothing classed read was
  refused in a read-only transaction but `lo_open` for writing, which alone
  writes nothing);
- pgms's live tests on pg16 and pg17, and its unit tests on Windows.

Not checked: the log viewer and Activity Monitor in the TUI as a role that is
not a superuser; pgmo's own live suite.
