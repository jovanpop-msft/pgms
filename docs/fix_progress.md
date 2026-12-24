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

## Needs the author

Nothing open.
