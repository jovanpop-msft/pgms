# Database and permission rules

Rules for the code between the UI and pgmo — permission gating, emitted SQL,
Object Explorer filters, query execution. Each entry should name the bug that
made it a rule. goSSMS's `docs/db-rules.md` is the model; its rules apply
where the mechanism is the same.

## Permission gating

`internal/tui/gate` (P8.6), carried over from goSSMS's and rewritten for
PostgreSQL's rules:

- **The gate fails open.** An action is withheld only when the probe
  answered and every right that would permit it reads "no"; an unprobed
  connection, a failed probe, and a role created since the probe (absent
  from `Capabilities.Roles`) leave it offered — the server still refuses.
  A superuser is offered everything.
- **One function decides**: `gate.RightsAllow`. The Properties banner
  (`gated` in `prop_dialog.go`), a row made read-only (role attributes,
  Leakproof) and the menus (`gate.Item`, P8.7) all ask it; never a second
  copy.
- **Gate on Object Explorer's connection**, never a panel's own dial: its
  probe is the one `ServerConn.Capabilities` caches (Connect and a
  Refresh of the server node or a role folder). `DatabasePrivileges` is dropped by a Refresh of the
  server, a databases folder or a database: one read answers for all (W43).
- **What the server refuses whoever asks is withheld by the object's state,
  not the gate** (`objectWithheld`): a relation's inherited part, an index
  attached to a parent's or backing a constraint (`nodeData.NoDelete`,
  `NoRename`). `TestLiveRefusedActionsWithheld` runs each on the server.
- **A page is gated inside its load**, not before it as goSSMS's
  `requires`: ownership needs the owner the load reads. A gated page keeps
  its rows but is read-only under the banner and returns no apply.
- **Rights are what the server checks** — each checked live on pg15 and
  pg18 as a throwaway role holding it and one not (`gate/gate.go`,
  `gate/sets.go`). A right that withholds where the server allows hides a
  working action; one that offers what the server refuses only costs the
  server's error.
  - **Ownership** = holding the owner's privileges
    (`pg_has_role(…, 'USAGE')`): the owner or an *inheriting* member. A
    NOINHERIT member is refused "must be owner". ALTER, COMMENT ON, an
    index's writes (its table's owner), ALTER DATABASE (CONNECTION LIMIT,
    IS_TEMPLATE, ALLOW_CONNECTIONS, SET) all need it. No privilege grants it.
  - **GRANT/REVOKE**: ownership, or a privilege held WITH GRANT OPTION
    through a role whose privileges one holds (the grant is recorded as by
    the grant-option holder). PUBLIC cannot hold a grant option.
  - **Roles, before 16**: CREATEROLE manages (ALTER, COMMENT, SET) and
    grants every non-superuser role; ALTER ROLE … WITH on a role with
    REPLICATION is a superuser's ("must be superuser to alter replication
    roles"), COMMENT and SET on it are not. REPLICATION and BYPASSRLS are
    granted by a superuser alone.
  - **Roles, from 16**: ALTER, COMMENT and SET need CREATEROLE *and*
    ADMIN OPTION on the role; GRANT/REVOKE of a role needs ADMIN OPTION
    alone (CREATEROLE no longer suffices). CREATEDB, REPLICATION and
    BYPASSRLS are granted only by a role holding the attribute itself.
  - **Both**: a superuser role is a superuser's to alter, comment on or
    grant, ADMIN OPTION notwithstanding. A role changes its own password and
    its own `ALTER ROLE … [IN DATABASE …] SET` without CREATEROLE — not its
    attributes, VALID UNTIL, connection limit or comment.
  - **LEAKPROOF** is set by a superuser alone; the owner may clear it.
  - **DROP, RENAME TO, SET SCHEMA** (P8.7a) are the object's owner's; a
    relation's part's (column, constraint, index, trigger, policy, rule)
    its relation's owner's. **DROP** of anything in a schema (an index
    included, not the other parts) is the **schema's owner's** too, which the
    gate withheld until 2026-12-24 (`InSchemaDropRights`). SET SCHEMA also needs CREATE on the new schema
    (the server's to refuse). **DROP STATISTICS** is the statistics object's
    owner's, its table's or its schema's; its rename and move its own owner's alone.
    **DROP USER MAPPING** is the foreign server's owner's, or the mapped
    role's own with USAGE on the server — not a member's of the mapped role.
    **ALTER SCHEMA … RENAME TO** also needs CREATE on the database ("permission
    denied for database"), read from `DatabasePrivileges` (unknown: offered);
    DROP SCHEMA does not. **ALTER DATABASE … RENAME TO** needs ownership and
    CREATEDB; DROP DATABASE ownership alone. **DROP ROLE / ALTER ROLE …
    RENAME TO** are RoleManage (15: CREATEROLE; 16+: and ADMIN OPTION; a
    superuser role a superuser's); the connected role itself is refused both
    ("current user cannot be renamed") whatever it holds.
  - **Naming an object needs USAGE on its schema**, its owner's and the
    schema's owner's included ("permission denied for schema"):
    `gate.SchemaUsageRights`, a group of its own beside the right on the
    object. `pg_read_all_data` and `pg_write_all_data` stand in for it,
    `pg_maintain` does not. A part names its relation, so needs it too
    (`namedInSchema`); an extension and a database-wide command name nothing in
    a schema. The Maintenance cascade, Delete, Rename and Move to Schema were
    offered without it until 2026-12-24 (`TestLiveMaintenanceGate`,
    `TestLiveObjectOpsGate`).
  - **RENAME TO of a relation, index, routine or statistics object** needs
    CREATE on its schema too (`gate.InSchemaRenameRights`), which
    `pg_write_all_data` does not stand in for; a type's, a domain's and a part's
    does not. Offered without it until 2026-12-24.
  - **CREATE** (P8.7b, `gate.*CreateRights`): CREATE SCHEMA and a trusted
    extension need CREATE on the database; any other extension, and CREATE
    TABLESPACE, a superuser; CREATE DATABASE CREATEDB; CREATE ROLE
    CREATEROLE, each attribute as `RoleAttributeRights` says for a role not
    yet existing (15: CREATEDB with CREATEROLE alone; 16: CREATEDB,
    REPLICATION, BYPASSRLS held oneself; SUPERUSER, and on 15 REPLICATION and
    BYPASSRLS, a superuser's), IN ROLE r RoleGrantor on r, ROLE/ADMIN nothing
    more. An object in a schema needs CREATE on the schema (`SchemaCreate`,
    read from its ACL — PUBLIC's, the role's, or a held role's; the menu holds
    no ACL, so the dialog refuses). OWNER/AUTHORIZATION another role needs
    membership in it (16: SET), the server's to refuse. Nobody joins
    `pg_database_owner` (0A000, `Role.IsDatabaseOwnerRole`).
  - **ALTER SYSTEM** per parameter is the server's own answer
    (`has_parameter_privilege`, pgmo's `Setting.CanAlterSystem`), read with
    the setting: a row it refuses is read-only.
- **PostgreSQL has no DENY**: what a role may do is the sum of what it
  holds, so nothing in the gate withholds against a grant (goSSMS's
  `ObjectDenial` has no counterpart).

## SQL and filters

- **Identifiers** go through `pgmo/pgsql.QuoteIdent`, literals through
  `pgsql.QuoteLiteral`; a name inside a literal (`'schema.table'::regclass`)
  needs both: `QuoteLiteral(QualifiedName(s, n))`.
- **Bind parameters** (`$1`) wherever PostgreSQL accepts them; utility
  statements (DDL, `SET`, `VACUUM`) cannot take parameters.
- **Schema-qualify every catalog read** (`pg_catalog.…`); never rely on the
  user's `search_path` for pgMS's own reads. That includes function calls and
  cast types (`::pg_catalog.text`; keyword types like `integer` stay bare) —
  pgmo `ARCHITECTURE.md` § Name resolution.
- **`pg_catalog`, not `information_schema`.** `information_schema` hides
  objects the role cannot use, has no OIDs, omits materialized views,
  indexes and extensions, and merges constraints that share a name. pgMS
  reads object metadata through pgmo. Its own catalog reads, if any, use
  `pg_catalog` (pgmo `ARCHITECTURE.md` § Source of truth).
- **`regclass`/`regproc` casts fail on missing objects**: use `to_regclass`
  and friends where "not found" is an expected answer.
- **Functions are identified by signature**, never by name alone — overloads
  are ordinary. DDL names a routine by pgmo's `RoutineIdentity.Signature()`,
  never by `pg_get_function_identity_arguments` or `::regprocedure` text:
  both leave a type unqualified when the session's `search_path` finds it,
  so a script run under another path names another type (pgmo
  `ARCHITECTURE.md` § Identity).
- **Names match exactly.** Two names differing only by case are two
  objects; never `EqualFold`/`ToLower`/`lower()`/`ILIKE` to find an object
  by name. A name the user typed goes through `pgsql.FoldIdent` first
  (`Orders` → `orders`, `"Orders"` → `Orders`, ASCII only), except a command
  line's database and role arguments, which are exact (`docs/decisions.md`
  § Names match exactly); a name read from
  the catalog or a tree node is used as is (pgmo `ARCHITECTURE.md` § Name
  matching).
- **Filters are pushed into the query**, as goSSMS's Object Explorer filters:
  pgMS hands the folder filter to pgmo as an `ObjectFilter`, never filters
  rows itself. Its text is typed input — folded like an identifier, then
  matched exactly (`cust` finds `customers`, `"Cust"` only `Customers`), not
  goSSMS's case-insensitive match; a stored name pre-filled into a filter
  goes in as `pgsql.QuoteIdent(name)` (pgmo `ARCHITECTURE.md` § Object
  filters).
- **System and extension objects are two flags** on every pgmo object
  (`Origin`): `IsSystem` (schema `pg_*` or `information_schema`) and
  `Extension` (the owning extension, `pg_depend` deptype `'e'`). An extension
  member is **not** system — show it, marked, and offer the extension's
  `CREATE EXTENSION`, not the member's DDL, in Script As (its own `DROP` is
  refused, 2BP01). Hiding either is an `ObjectFilter` (`System`,
  `ExtensionMember`), never a pgMS-side test (pgmo `ARCHITECTURE.md` §
  System objects).
- **Writes that cannot run in a transaction** (`CREATE INDEX CONCURRENTLY`,
  `VACUUM`, `CREATE DATABASE`, `ALTER SYSTEM`) are refused inside
  `InTransaction` by pgmo (`refuseInTx`), not discovered by the server's
  error.
- **Passwords only through pgmo**, which sends a SCRAM verifier, never the
  cleartext; pgMS never builds a `PASSWORD` clause. A script shown to the
  user carries the bare `PasswordPlaceholder`; "run" paths that hand a
  script to the server use `WithScriptSecrets` (still a verifier). pgmo
  `ARCHITECTURE.md` § Secrets and passwords.
- **Script Changes is the apply path under `pgmo.WithScript`** — the same
  code the dialog's OK runs, never a second SQL builder, so what the user
  reads is what OK would execute (gossms `prop_apply.go`). Every pgmo write
  captures from handles alone, sends nothing and mirrors nothing there
  (P5.6, held by pgmo's `script_changes_test.go`). Reads still reach the
  server: a later page writes through the handle an earlier page's create
  returned, never an `XByName` of an object only scripted.
- **A multi-step change is one `InTransaction`**, every pgmo call inside it
  taking `fn`'s context. Calls do not nest (`ErrInvalidRequest`): a dialog
  composes its steps in one `fn`. A transaction reaches only its Server's
  current database; another database's step runs after it. A failure `fn`
  swallowed still rolls everything back (`pgx.ErrTxCommitRollback`) — the
  server aborted the transaction. pgmo `ARCHITECTURE.md` § Transactions.

## Query execution

- One dedicated connection per query tab; the session persists between runs.
- **What is opened from a connection stays on its server.** With several hosts
  (`host=a,b`) a second dial may reach another one: open a connection from a
  `ServerConn` with `db.ConnectChild`, and take a client tool's options from
  `ServerConn.Options`, never `ToOptions(sc.Opts, …)`. Only a new Connect, or
  a query tab's Reconnect, resolves the hosts again.
- A statement's notices arrive in order with its results: the tab's session
  comes from pgmo's `Server.OpenSession` (its `SessionHandlers`), never
  from a pool (a pool's connections cannot route notices to one tab).
- A `LISTEN`ing tab's notifications go to Messages in psql's words, after the
  statement they were read with. Always give the session an `OnNotification`:
  without one pgx buffers them for ever and nothing shows (W66). Nothing reads
  an idle tab, so one that arrives then shows with the next run.
- Cancel is the statement's context ending: on a session pgmo opened the
  server gets a cancel request, the statement fails with 57014
  (`pgmo.IsQueryCanceled`) and the session survives with its state (inside a
  transaction: *failed*). Never close or reopen the tab's session to cancel.
  pgmo's own reads also carry `context.Canceled`; a raw session's error is
  the 57014 alone. A cancelled statement returns only once its cancel
  request is over (at most 5 s), so it cannot hit the tab's next statement:
  never install pgx's own `CancelRequestContextWatcherHandler`, use
  `pgmo.UseCancelRequests`. pgmo `ARCHITECTURE.md` § Cancel.
- Never cancel a statement of an open transaction for pgMS's own reasons: any
  cancel fails the block. Max fetch rows cancelled there until W17; it is a
  row limit now (`execCapped`).
- After an error inside a transaction the session is in the *failed* state;
  pgMS shows it and does not auto-rollback.
- pgMS's own reads on a tab's session are statements of the user's
  transaction: one that fails (the script's `statement_timeout`, a cancel
  landing late) fails it. Read `TxStatus` after the last of them, never
  before (`Session.execute`, `endTransaction`).
- Those reads run `unprepared`: a script's `DISCARD ALL` or `DEALLOCATE ALL`
  drops what pgx prepared, and the next read failed.
- Every connection speaks UTF-8 (`pgmo.UseUTF8`; a SQL_ASCII database's text
  passes as stored). A script's `SET client_encoding` is put back after its
  statement (`Session.keepEncoding`), since the editor's text is sent as UTF-8
  whatever it says.
- `COPY … FROM STDIN` / `TO STDOUT` in the editor is refused with a message
  before anything is sent (no file mapping: `docs/decisions.md` § Query
  execution); psql meta-commands (`\d`, `\i`) are not SQL and are reported
  as such. A meta-command ends with its line: code walking statements asks
  `Splitter.MetaEnd` before `Feed`.
- The first error stops the script; a statement after it is never sent.
