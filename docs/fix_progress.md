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

## Needs the author

Nothing open.
