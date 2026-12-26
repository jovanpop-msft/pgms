# Decisions

Settled decisions and deliberate exclusions — what stops a settled question
being reopened. Each entry names what was decided and why. Work knowingly
left undone, and the work still planned, is in `open-threads.md`.

## Foundations

Decided with the author. The IDs are stable: code cites them.

| # | Decision | Choice | Why |
|---|---|---|---|
| D1 | Driver | **pgx v5, native** (`pgxpool` + `pgconn`), not `database/sql` | COPY, notices interleaved with results, per-statement cancel, `LISTEN/NOTIFY`, OIDs and typed decoding. pgmo exposes its own narrow connection interface instead of `*sql.DB`, which is also what `pgmotest` fakes. |
| D2 | Minimum server | **PostgreSQL 15** | The oldest lab cluster: every version gate is live-testable. PG 14 is past EOL. |
| D3 | Module layout | Separate modules, **active `replace => ../pgmo`, `../tuikit` and `../gokit`** in pgms `go.mod` during development, commented out to tag | gossms's workflow and skill, unchanged. No `go.work` (both repos ignore it). |
| D4 | v1 scope beyond the core | **EXPLAIN plan viewer**, **backup/restore through `pg_dump`/`pg_restore`**, **read-only replication view**, **pg_cron jobs** (create, change and delete too), **the command line** | Writes for logical replication are P16.3. |
| D5 | Naming | Binary `pgms`; display name `pgMS`; config `~/.config/pgms/config.json` (`%APPDATA%\pgms`); `application_name` `pgMS`, `pgMS - Query`, `pgMS - Activity Monitor`; library package `pgmo`, its stdlib-only text layer `pgmo/pgsql`, its test kit `pgmotest` | Mirrors goSSMS / gosmo / `tsql` / `gosmotest`. |
| D6 | Sibling reuse | **tuikit** (UI), **gotuipic** (picture viewer for `bytea` cells), **homebrew-tap + apt repo** for distribution | No Discord docs for now. |
| D7 | libpq files | pgms honours **`~/.pgpass` and `~/.pg_service.conf`** (service name in the Connect dialog; password falls back to `.pgpass` when none is saved) **plus** its own AES-256-GCM store, as goSSMS | Matches the lab setup (`docs/testing.md`) and every PostgreSQL user's habits. |
| D8 | Docs set | Mirror gossms (root + `docs/`), and gosmo for pgmo | `docs/testing.md` is kept as the lab connectivity doc; goSSMS's "how to verify" content goes to `docs/verification.md`. |
| D9 | Licences | pgmo **MIT** (as gosmo), pgms **GPL-3.0-or-later** (as gossms) | Already the `LICENSE` files in each repo. |
| D11 | Shared non-TUI helpers | **Module `github.com/radix29/gokit`** (`~/go/gokit`): `fileutil`, `textenc`, `textutil`, `slicex`, `export` and the JSON/XML formatters | pgms and gossms both import it. It stays app-neutral: it refers to neither pgms nor pgmo, its README names no consuming app, and pgms-specific mapping (PostgreSQL types to `export.Kind`, the SQL formatter) stays in pgms. |
| D12 | `pg_dump` runner | pgms `internal/dump` | pgmo stays a pure SQL library. |
| D13 | Object Explorer | One server node; each database expands on its own lazily opened pool (capped, LRU) | SSMS parity. |
| D14 | Quoting in generated text | Quote only when needed (`quote_ident` rule) | What `pg_dump` and PostgreSQL users write. |
| D15 | Keybindings | Identical to goSSMS; PostgreSQL-only actions on free keys only | goSSMS's F1 help is the reference. |

## Dropped goSSMS features

Not carried over because PostgreSQL has no counterpart. Do not re-raise
without a new PostgreSQL feature to point at:

- Windows/Kerberos auth in v1 (GSSAPI deferred to P16), named instances and
  SQL Browser.
- Trace flags, Database Mail, Resource Governor (replaced by per-role/per-
  database settings), endpoints, mirroring.
- Certificates, asymmetric/symmetric keys, master key, Always Encrypted, TDE.
- Audits in v1 (`pgaudit` not in the lab).
- Detach/attach, snapshots, change tracking, compatibility level, recovery
  model, files/filegroups (replaced by tablespaces).
- Synonyms, XML schema collections, CLR assemblies (replaced by languages and
  extensions), plan guides, Service Broker (v1).
- Extended Events and the XEvent viewer; deadlock graphs (v1); Live Query
  Statistics (replaced by `pg_stat_progress_*`); the server's own missing-index
  suggestions (§ Index suggestions has pgMS's).
- SQL Server Agent alerts, operators, categories.
- Azure SQL Managed Instance and Fabric DW layouts.
- The `GO` batch separator: PostgreSQL scripts are split on `;`.

## Transactions do not nest

pgmo's `InTransaction` refuses a call whose context is already inside one —
on the same Server or another — with `ErrInvalidRequest`, where gosmo joins
the outer transaction. A joined inner call's "commit" commits nothing, which
hides where atomicity ends; a caller composes the steps in one `fn`, with a
savepoint (`Begin` on the `pgx.Tx`) for a step allowed to fail. PostgreSQL's
own nested `BEGIN` is only a warning, so the refusal is pgmo's, made before
anything is sent.

## A scripted transaction is scripted as one

`InTransaction` under `WithScript` captures `BEGIN`, `fn`'s writes and
`COMMIT` (`ROLLBACK` when `fn` fails), where gosmo runs `fn` and scripts no
transaction. PostgreSQL's DDL is transactional, so the script keeps the
all-or-nothing the call promised. It refuses what a real transaction
refuses — nesting, another database, statements refused in a transaction
block — so a script never holds a statement the real call would not have
run.

## Passwords: SCRAM verifiers, prepared as the server prepares them

pgmo never sends a password: a password write sends the SCRAM-SHA-256
verifier it computes (psql's `\password`), so the cleartext is in no server
log, `pg_stat_statements` entry or `pg_stat_activity` row. It is always SCRAM,
whatever `password_encryption` says — md5 is deprecated in PostgreSQL 18, and
a SCRAM verifier also serves an `md5` `pg_hba.conf` line. The password is
prepared with PostgreSQL's own SASLprep (NFKC), not pgx's login preparation
(NFC), so a password pgmo sets is exactly the one the server would have set
from the cleartext; where the two clients disagree, the server and psql win.

## The password placeholder is bare

A captured password write reads `ALTER ROLE app PASSWORD <insert password
here>`, unquoted, where gosmo writes `N'<insert password here>'`. SQL
Server's password policy rejects that literal; PostgreSQL would accept it
and set a password anyone can read in pgmo's source. Bare, the script fails
to parse until the placeholder is replaced.

## Names match exactly; typed names are folded first

pgmo matches an object name exactly — SQL by `=`, Go by `matchName` — with no
case-insensitive fallback, where gosmo's `matchName` falls back to
`EqualFold`. SQL Server compares names under a usually case-insensitive
collation; PostgreSQL folds only unquoted *input* and stores the result, so
`orders`, `"Orders"` and `"ORDERS"` are three objects and a folded match
answers with the wrong one. A name a person types (a search box, "go to
object") is turned into the stored name first with `pgsql.FoldIdent`, the
server's own rule (`parse_ident`: quoted → unquoted, bare → ASCII lowered
only). A filter's text is folded the same way (below).

**On the command line, what names an object inside a database folds** (the
`<object>` argument, `--schema`, `--name`, `data`'s `--columns`), by
`pgsql.SplitIdentifiers`. **The rest is exact, as typed**: databases, roles,
tablespaces and applications, which libpq, `createdb` and `psql -U` take as
stored names and not as SQL text; also `data import`'s file columns, an
`--index` and a job. So `App` is `app` in the TUI's Restore dialog and `App`
in `maint restore`: a dialog's field is read as SQL, an argument as libpq
reads it. A NOT_FOUND hint alone ignores ASCII case, to point `orders` at
`"Orders"`.

## Filters fold typed text, then match exactly

An Object Explorer filter (pgmo `ObjectFilter`) reads its text as PostgreSQL
reads an identifier — `pgsql.FoldIdent`, psql's `\d` pattern rule — and then
matches exactly: `cust` and `CUST` find `customers`; `"Cust"` finds
`Customers` alone. goSSMS's filter is case-insensitive (`LOWER()` on both
sides); here that would list objects the same text typed into a statement
does not name, need `lower()`/`ILIKE` that the catalog's `"C"` collation
folds for ASCII only, and break the exact-names rule above. Comparisons are
`strpos`/`=`, not `LIKE`, so `%`, `_` and `\` are literal. "System" is a
schema named `pg_*` (a reserved prefix) or `information_schema`.

## Extension members are not system objects

pgmo flags an object two ways, independently (`Origin`): `IsSystem` — its
schema is `pg_*` or `information_schema`, the rule `ObjectFilter.System`
already applies — and `Extension` — the extension it is a member of,
`pg_depend` deptype `'e'` only (`'x'`, `DEPENDS ON EXTENSION`, is not
membership). A member is not counted as system: it lives where the user
installed the extension, usually a user schema (`pg_stat_statements` in
`public`, pg_cron's `cron`), and psql's `\d` lists it without `S`. What sets
it apart is that its DDL belongs to the extension — `pg_dump` writes `CREATE
EXTENSION`, and dropping a member alone is refused — so pgMS marks or hides
members through their own flag (`ObjectFilter.ExtensionMember`) rather than
folding them into "system". A member installed into `pg_catalog` (`plpgsql`)
has both flags set. The session's own `pg_temp_N` objects are system by the
schema rule (§ Object Explorer layout).

## Routines are three types; their bodies are read on demand

pgmo reads functions (plain and window), procedures and aggregates as three
types — `Function`, `Procedure`, `Aggregate` — as views are split from
materialized views: each is its own CREATE statement with its own clauses,
and pgMS shows them as three folders. Each by-name read takes the argument
type OIDs (`nil` → the name must be unique in that family, else
`ErrAmbiguous`); `Database.RoutineByName` finds any kind. A routine's body
(`prosrc`, `pg_get_functiondef`) is not a listing field but
`Function.Body`/`Procedure.Body`: one listing of pg_catalog's 3,100
functions would carry 577 KB of definitions, a PL/pgSQL-heavy database many
times that, and the Object Explorer needs none of it to draw the tree.

## A sequence's last value is read on demand

`Database.Sequences` carries catalog state only; the last value is
`Sequence.LastValue(ctx)`, not a field. `pg_sequence_last_value` — what
`pg_sequences.last_value` calls — answers by role and version: without
SELECT or USAGE it raises 42501 on pg15 and returns NULL on pg18; for
another session's temporary sequence it returns NULL; and NULL is also
"never called". A listing carrying it would differ by role (where every
other listing is identical for every role) and could not say which NULL it
got. `LastValue` asks first and refuses the cases it cannot answer
(`ErrDefinitionHidden`, `ErrUnsupported`), returning `called = false` only
for a sequence that has given no value. It opens the sequence, so a tree
of thousands does not pay for it; a properties pane does.

## A trigger is addressed by schema, relation and name

`Database.TriggerByName(ctx, schema, table, name)` and
`TriggerRef(schema, table, name)` take three names, where gosmo's take a
schema and a name. A PostgreSQL trigger has no schema of its own: its name
is unique on its relation only (two tables of one schema may each have a
`touch` trigger), and every statement names it `name ON schema.relation`.
Its `Origin` is its relation's — it is created, dumped and dropped with it,
and `ALTER EXTENSION … ADD` takes no trigger — so an ObjectFilter's Schema,
System and ExtensionMember apply to the relation, and Name to the trigger.

## An extension's members are named, not read

`Extension.Members` returns each member's catalog, OID, kind and
`pg_identify_object` identity — not a `Function`, `Type` or `Table`. An
extension can own any kind of object (casts, operator classes, languages,
schemas, foreign data wrappers), most with no pgmo family yet, and one
statement per kind would turn a properties pane into a dozen reads. The
identity is schema-qualified and quoted whatever the `search_path` and is
the text `ALTER EXTENSION … DROP` takes; the catalog and OID are what a
family's read is keyed by, and every family already flags its own members
(`Origin.Extension`, `ObjectFilter.ExtensionMember`), so a typed view of
one kind is that family's listing filtered. `pg_identify_object`'s `schema`
and `name` are not used: the server returns them quoted.

## Casts and operators are read by type OIDs, handled by type names

`Database.CastByTypes(ctx, source, target OID)` and
`OperatorByName(ctx, schema, name, left, right OID)` take OIDs; their Refs,
`CastRef(source, target string)` and `OperatorRef(schema, name, left,
right string)`, take type names as DDL writes them. A cast has no name and
an operator is overloaded, so the operand types are the identity; the
catalog keys on their OIDs, which name a type exactly whatever the
`search_path`. A Ref exists to write through, and DDL names the types
(`DROP CAST (app.mood AS integer)`, `DROP OPERATOR app.!! (NONE,
integer)`), so it holds the text its `Signature` writes — as `FunctionRef`
holds argument type names while `FunctionByName` takes OIDs. A
cast's listing ignores the filter's Name and Schema: it has neither, and
one column cannot hold both type names.

## User mappings are read from `pg_user_mappings`, withheld options flagged

`Database.UserMappings` reads the `pg_user_mappings` view, not the
`pg_user_mapping` catalog: the catalog is readable by superusers alone
(its options hold passwords), and a read failing with 42501 for every
other role would leave pgMS's least-privileged user no mappings at all.
The view lists every mapping to every role and withholds the options as
the server decides; pgmo neither shows more nor redacts what the view
shows (a password the mapped role may read is its own). Because the view
returns the same NULL for "none" and "withheld", `UserMapping.OptionsHidden`
restates its condition over what any role can read, so pgMS can show
"hidden" rather than an empty list; the live test holds the restatement to
the view, role by role. A mapping has no name: it is addressed by
server and role, `""` for PUBLIC (`UserMappingByName(ctx, server, user)`),
as `PrivilegeGrant.Grantee` names PUBLIC.

## Database writes refuse the Server's own database; FORCE is never a default

`Database.Drop` forces only when `DropDatabaseOptions.Force` says so —
`WITH (FORCE)` terminates other people's sessions, a choice the user makes
in the Delete dialog, not pgmo. `Drop`, `Rename` and `SetTablespace` of the
database the Server is connected to are refused with `ErrInvalidRequest`
before anything is sent, under `WithScript` too: the server would refuse
them from that session (55006/0A000), and a captured script recording that
database as where it runs could never run. Before those three, pgmo closes
its own idle pool on the target (`releaseDatabase`), since a read through
`DatabaseQuerier` is otherwise the session that blocks the statement; a pool
in use is left, as it is a session the caller holds. Parameter settings are
written as one literal per value and read back through
`ParameterSetting.Values()`, which splits list-quoted parameters as pg_dump
does, so a stored setting round-trips.

## Role writes leave the server's refusals to it; release gaps are refused

pgmo refuses before sending only what no server takes (an empty name, a
connection limit below -1, an expiry outside years 1–9999) and what the
connected release cannot write: a membership's `INHERIT`/`SET` options and
`WITH ADMIN FALSE` are 16+, so on 15 they are `ErrUnsupportedVersion` —
emitting them would be a syntax error, and silently dropping them would
grant something other than what was asked (15's way to clear the admin
option is `RemoveMember` with `MembershipAdmin`). Everything the server
refuses with a clear SQLSTATE — predefined roles, `pg_` names, the session
user, a role still holding privileges — is left to the server, as pgMS
maps SQLSTATEs anyway and pgmo would only restate the server's rules
(and get 15's leniency on the bootstrap superuser wrong). Attributes share
one `RoleAttributes` between `CreateRole` and `Role.Alter`, a `*bool` per
attribute, so a create writes only what was chosen; `ValidUntil`'s zero
`Time` writes `'infinity'` and `ValidUntilNegativeInfinity` `'-infinity'`,
the values the read maps them from. Memberships are not mirrored onto the
handle: the server picks the grantor.

## Object writes: CASCADE opt-in, caller SQL as given, silent server leniency refused

Every database-scoped drop takes `DropOptions{Cascade}` and writes CASCADE
only when it is set, so the Delete dialog offers it explicitly. A
request's names are quoted by pgmo; the fields that are SQL by nature — a
type, a default, a check, a generation or partition clause, a view's query,
a WHEN, an index expression — are written as given and documented as SQL,
since no quoting could make them anything else, and a routine body is
dollar-quoted (`pgsql.QuoteDollar`) so it reads exactly as typed. pgmo
refuses before sending what no server takes, what this release cannot
write (`ErrUnsupportedVersion`), and what a server would accept but not do:
a table-level `NOT VALID` in CREATE TABLE is taken and the constraint
stored validated, so `CreateTable` refuses it rather than return success
for something it did not do. The rest is left to the server's SQLSTATEs,
as for roles. `CreateFunction`/`CreateProcedure` return the handle when
overloads share the name: the request's type text cannot be matched to the
catalog's names without asking the server, and the handle's `Signature()`
addresses the right overload.

## Privilege writes: one statement per call, an allowlist for privileges, no GRANTED BY

pgmo's `ApplyPermission` equivalent is `ApplyPrivileges(ctx, Securable,
PrivilegeChange)`, on `Database` for everything inside a database and on
`Server` for the shared objects (database, tablespace, parameter), as
gosmo splits server-scoped from database-scoped. One call is one GRANT or
REVOKE of a set of privileges to a set of grantees on one securable (or
ALL … IN SCHEMA); PostgreSQL has no DENY. A privilege is a keyword that
cannot be quoted, so each securable kind accepts only its own privileges
from an allowlist — the one thing pgmo must check, since it keeps a
caller's text out of the SQL. A routine is always named by its argument
types (never by bare name, which resolves only while unoverloaded), and
every family handle gives its own `Securable()`, so pgMS never builds one by
hand. `GRANTED BY` is not offered: PostgreSQL 15–18 accept only the current
user there (0A000); 19 also accepts a role the current user is a member of
(any, for a superuser), which pgMS leaves to a query window. Everything else the server refuses — an unknown role,
a grant option to PUBLIC, a used grant option revoked without CASCADE, a
policy on a view — is left to its SQLSTATE, as for roles and objects.
Grants are not mirrored onto the handle: the server merges them into its
ACL, and a revoke back to the default leaves an explicit ACL where there
was NULL — so "changed from default" compares privileges, not
`PrivilegesDefault`.

## Dependencies: folded to the objects a person names, parts kept; definition search as written

`Dependencies`/`Dependents` answer SSMS's Object Dependencies about the
objects pgMS shows, not about `pg_depend`'s rows: a view's edges are its
`_RETURN` rule's, a foreign key its constraint's, so read raw a view would
depend on nothing and a table's dependents would be its own constraints.
Both ends are folded into their object along internal edges (but from a
sequence) and automatic edges from a default, constraint, rule, trigger,
policy or index, and each `Dependency` keeps the piece the edge is recorded
on (`Part`, `OwnPart`), so nothing is lost. A sequence — identity or OWNED
BY — is never folded: it has its own folder and can be named by a function.
An object is addressed as `pg_depend` addresses it (`ObjectAddress`, every
handle's `Address()`), and the reads split as the catalogs do: a database's
own edges and its edges to roles and tablespaces on `Database`, the shared
objects' edges among themselves on `Server`, which also names the databases
holding a role's dependents — no read can resolve another database's
objects. `SearchDefinitions` matches text as written, case and all (it is
SQL text, not a name): SQL case folding is refused by pgmo's guard and would
fold ASCII alone in the catalog's collation.

## Scripter: fixed rendering, OR REPLACE as ALTER, no guard blocks, secrets never scripted

Every `Script…` reads its object in a rolled-back transaction of its own that
pins `search_path` (`pg_catalog, pg_temp`), `standard_conforming_strings`,
`DateStyle`, `IntervalStyle` and `extra_float_digits`, as `pg_dump` sets them,
so the server's `pg_get_*` text — taken wherever PostgreSQL renders a part
— means the same in any session; with `SchemaQualify` off the object's
schema goes first on that path. `ScriptAlter` is `CREATE OR REPLACE` for the
kinds PostgreSQL restates whole that way (views, functions, procedures,
aggregates, triggers, rules, languages, transforms) and CREATE for the rest,
as gosmo falls back for non-module objects. `IfNotExists` uses PostgreSQL's own `IF NOT EXISTS`
only: a `DO` block guard would hide what the script does and is not what
`pg_dump` writes. A role's password cannot be read and a user mapping's is a
secret: the first is a note, the second the bare placeholder (§ The password
placeholder is bare). An extension's member is never
scripted on its own — a note names its extension — as `pg_dump` leaves it to
`CREATE EXTENSION`.

## Fidelity oracle: pg_dump of both restores, gaps enumerated; materialized views stay WITH DATA

pgmo's whole-database script is held against `pg_dump --schema-only` by
restoring each into a database of its own and diffing `pg_dump` of the two
restores: `pg_dump` then normalises both texts, and only real catalog
differences remain. Every known difference is an entry in the test
(`fidelityGaps`), version-gated, so a new difference and a closed gap both
fail it. The test shells out to `pg_dump`; pgmo's code never does (D12). A
populated materialized view is scripted `WITH DATA`: in the whole-database
script its tables are still empty, so the query is cheap and the view is
left scannable as in the source — `pg_dump --schema-only` writes `WITH NO
DATA` because its data section's `REFRESH` populates it later.

## EXPLAIN: always rolled back, unbound, one statement

pgmo's `Database.Explain` runs every EXPLAIN in a transaction of its own (a
savepoint inside `InTransaction`) and rolls it back unless the caller sets
`KeepEffects` with `Analyze` — not only for a "writing" statement, because a
SELECT may call a function that writes and pgmo cannot tell. The text is
sent as written over the simple protocol, never bound: a generic plan
(`GENERIC_PLAN`) of `oid = $1` with `$1` bound to NULL is planned as a
constant-false `Result`, so a bound parameter falsifies the plan. Since the
simple protocol runs every statement in the text, a second statement is
refused before anything is sent. Every ungated option is sent explicitly
true or false, so release defaults (18's `BUFFERS` under `ANALYZE`) never
change a plan's shape — but `ANALYZE` only when on (§ What-If Index).

## Saved connections: libpq fields, a fresh password binding

`config.Connection` is libpq's target, not gossms's: `Host` (name, address,
socket directory or comma list), `Port` (0 defers to the service/`PGPORT`/
5432 chain and is spelled 5432 in names and keys), `Database`, `User`,
`Password`, `Service`, `SSLMode` (`pgmo.SSLMode`, "" defers), `SSLRootCert`
and `ExtraProperties` (runtime parameters). No auth method is saved: the
server picks it, and a password is never "required" (peer, trust, `.pgpass`
all sign in without one), so gossms's `NeedsPassword` has no counterpart. The
one choice pgMS offers, Entra, is runtime-only (§ Entra sign-in). A connection
string typed in the Connect dialog is parsed into these fields, never stored
whole, so a password in it is sealed like any other.

The generated name (dedup key) is `host,port,database,user`, plus
` (service NAME)` when a service is set — the service can supply every
field left empty. `InstanceKey` lowercases host names but not socket
directories; `IdentityKey` adds the user and the service.

Passwords are AES-256-GCM under `pgms.key` with the AAD
`pgms-connection-v1` binding host, port, user, service, sslmode, sslrootcert
and the extra properties (not the name, the database, Remember Password or
the profile), behind the prefix `v1:`. pgms has no earlier format, so
gossms's v2/v3/unprefixed fallbacks and `NeedsReseal` are not ported: an
unprefixed value never opens. A later binding takes `v2:` and keeps opening
`v1:`.

## Entra sign-in: runtime-only, a server-root connection

Microsoft Entra Browser and Device Code are methods of the Connect dialog
(`config.AuthMethod`, `json:"-"`), for Azure PostgreSQL and Fabric HorizonDB.

- **Nothing of it is saved**: no profile, history or connection string, and
  `AddOrUpdate` ignores such a connection. The token stays in the process, so
  no client tool (`pg_dump`, `pg_restore`) runs over it; Generate Scripts
  keeps its own engine.
- **One Entra workspace at a time, no token renewal**: a lost session is
  recovered with Disconnect and Connect on the server, then a new query tab.
- **TLS is verify-full**, and the token scope is never retried with another
  audience.
- **Runtime-only is v1's rule**: persisting an Entra connection (profiles,
  history) is P16.2.

## The Connection String tab is editable

goSSMS's Connection String tab is a read-only preview; pgMS's takes a libpq
string, keyword/value or URI, and parses it into the fields when it is left
(pgmo `ParseConnectionString`). PostgreSQL users carry connection strings
around (`psql "postgres://…"`), and the fields stay the one stored form
(`config.Connection`), so a password in a pasted string is sealed like a typed
one. A parameter no field holds is refused, never dropped, and the masked
password (`pgmo.MaskedPassword`) reads as "the password typed".

## Connect is not gated on empty fields

goSSMS greys Connect until a server is named. libpq needs nothing: an empty
host is the local socket, an empty user the operating-system user, and a
Service supplies the rest — a bare `psql` connects. pgMS's Connect is live
with every field empty, and the dial's error says what is missing.

## Object Explorer layout: goSSMS's families, system objects in a folder

goSSMS's shape, not pgAdmin's (the author): a database's folders are the object
families, each listing `schema.name`; Schemas lists the schemas themselves;
Alt+G regroups a family by schema as in goSSMS. The folders are ordered most
used first, Tables and Views on top (the author). A family's system
objects (pg_catalog, information_schema, pg_toast, every session's
pg_temp_N) are in a "System …" folder first, as SSMS's System Tables — the
split is pgmo's `ObjectFilter.System`, not a pgMS test (`db-rules.md`);
families with no system objects (Materialized Views, Foreign Tables,
Procedures, Sequences) list everything, temporary objects included. The
`datistemplate` databases go in Template Databases, SSMS's System Databases.
An extension's members stay in the user folders, marked `[extension]`.

## Object Explorer Details re-runs the tree's loaders

goSSMS's Details runs its own query per family. pgMS has none: pgmo's
listings already return every catalog field a Details row or record shows,
so each tree loader attaches the row it builds (`nodeDetail`) and the pane
re-runs that loader — a folder's own, an object's listing parent's narrowed
by Name and Schema to that object. One read path per family keeps
the tree and the pane from disagreeing, and a record is as fresh as its
fetch rather than the tree's last expand. What a listing does not read
(sizes, tuple counts) comes from dedicated pgmo reads added with the columns
that show it rather than by widening the listings.

## Properties: privileges as grantee × privilege, Script Changes to a query window

gossms's Permissions page cycles Grant / Grant With Grant / Deny per
principal and permission. PostgreSQL has no DENY, and its ACL holds one item
per grantee *and grantor*: pgMS's Privileges page shows one cell per
grantee and privilege — held if any grantor gave it, with the grant option if
any gave that — and its Grantor column names them. Each grantee's changes
become at most four statements (GRANT, GRANT … WITH GRANT OPTION, REVOKE
GRANT OPTION FOR, REVOKE), never CASCADE: a revoke the server refuses
(2BP01) says so rather than cascading by default (`db-rules.md`). The
privileges a kind offers are pgmo's (`SecurableKind.Privileges`), so the
page and the GRANT it sends cannot disagree.

Script Changes runs the apply closures under `pgmo.WithScript`, as gossms.
The script opens in a query window on the dialog's connection and database,
as gossms's `openQueryWithText` — Properties, New dialogs, Delete's and
Maintenance's Script alike.
Which pages reached the server before a failure comes from pgmo's
`WithStatementObserver` (inside `InTransaction` it reports only after
COMMIT).

## Properties: one Role sheet, no renaming page, folders reload after a write

gossms has Login, Server Role, User and Database Role Properties. PostgreSQL
has one kind of principal, so pgMS has one Role Properties for Login Roles
and Group Roles alike, its memberships on two toggle-grid pages
(Member Of, Members) rather than gossms's per-kind pages. No sheet edits the
object's name: Rename stays the tree's for every family, so gossms's
renaming General page (`propPage.renames`) is not ported. A write that moves
or restyles the object in the tree — LOGIN, IS_TEMPLATE, ALLOW_CONNECTIONS —
reloads its folders after Apply (`showReloading`, gossms's), never after
Script Changes.

## Permission gate: PostgreSQL's rules, gated inside the load, no DENY

The gate (`internal/tui/gate`) keeps goSSMS's shape — `Right`, one
`RightsAllow`, fail open, `Item` for menus, `RequiresText` for the banner —
but its rights are PostgreSQL's: ownership (the owner's privileges,
inherited), a grant option, CREATEROLE/ADMIN OPTION on a role (moved at 16),
the role's own attributes, SUPERUSER. Ownership needs to know which roles'
privileges the connected role holds, so pgmo's `Capabilities` has
`Roles` (every role's `pg_has_role` USAGE and ADMIN answers, one read with
the existing probe) rather than a per-object probe. A page is gated inside its
load, where the owner is known, not before it as goSSMS's `requires`; the
gated page keeps its rows, read-only, under the banner. PostgreSQL has no
DENY, so goSSMS's `ObjectDenial`, `Site` and the per-scope DENY arms have no
counterpart. The rules are in `docs/db-rules.md` § Permission gating.

## Delete, Rename, Move to Schema: CASCADE asked each time, typed names folded, state withholds before rights

Ports goSSMS's `objectOp` table, flows and Details-pane batch Delete.
The CASCADE checkbox is offered only where the DROP takes one and is
unticked on every showing (pgmo's `DropOptions.Cascade` is never a
default); a database's Delete is the typed confirmation, a role and a
database are deleted one at a time. Rename's prompt takes a typed name (§ Names
match exactly) and starts at the old name quoted, so accepting it unchanged
is no change and `"Sales"` keeps its case.
Object state withholds before the gate (`objectWithheld`: system, extension
member, template, connected database or role), so a greyed item never sends
the user after a privilege that cannot help. The rights are PostgreSQL's
(`docs/db-rules.md` § Permission gating); two joined the gate for it:
`RelationOwnership` (DROP STATISTICS by the table's owner) and
`DatabaseCreate` (ALTER SCHEMA … RENAME TO).

## New dialogs: one shell, typed names folded, PUBLIC's defaults shown, the CREATE first

Ports goSSMS's `newObjectDialog`: one prefetch builds every page, and
OK/Apply/Script Changes run each page's apply in order — the CREATE (with
every option it takes, so one statement where PostgreSQL allows: CREATE ROLE
… IN ROLE/ROLE/ADMIN, CREATE DATABASE … WITH, CREATE TABLESPACE … WITH),
then the grants and the comment on the created object. A failure after the
CREATE counts the object as created and names the page that did not land.
The name is a typed one (§ Names match
exactly), refused over 63 bytes rather than truncated by the server. A field
left at the server's or the template's default is left out of the statement,
so Script Changes shows what was chosen. The Privileges page starts PUBLIC
at its kind's defaults (pgmo's `SecurableKind.PublicDefaults`: CONNECT and
TEMPORARY on a database, EXECUTE on a routine, USAGE on a type), so
revoking PUBLIC's CONNECT is unticking it. The menus gate on the CREATE's
rights (`docs/db-rules.md` § Permission gating); what only the dialog can
know (a schema's ACL, an extension's trust, joining a role) it refuses at
OK. New Database is also on the server node, as goSSMS has it.

## PostgreSQL lexing: one lexer, psql's `;` rule, the server's token edges

`internal/sqltext` keeps goSSMS's shape — `Next` is the one lexer, line
resumable through `State` (which here also carries a dollar quote's tag) — and
the executor's `SplitStatements`, Ctrl+Enter's `StatementAt`, the highlighter
and IntelliSense all walk text with it.

- **Statements end where psql ends them**: a `;` outside parentheses and
  outside a `CREATE [OR REPLACE] FUNCTION|PROCEDURE … BEGIN ATOMIC` body
  (psqlscan.l's heuristic: BEGIN, CASE inside one, END). No verb-based cut as
  goSSMS's, except in completion (§ Completion): PostgreSQL needs the `;`. Unlike psql, empty statements (`;;`) and
  comment-only ones are dropped rather than sent. A leading `--` comment is
  dropped and a leading block comment kept, as psql does (a `pg_hint_plan`
  hint lives there).
- **Ctrl+Enter right after a `;` picks the statement it ends** (`SELECT 1;|`),
  where goSSMS picks the next one; every PostgreSQL statement ends in `;`, so
  the goSSMS rule would select the wrong one after typing a statement. So does
  a cursor on the rest of that row when it holds only white space or comments
  (`SELECT 1; -- o|ne`). A cursor in white space
  on a later row still picks the next.
- **A statement picked with the mouse** (triple-click, or double-click on a
  line number) follows the same rules, but a blank row picks nothing.
  goSSMS's rule for a click in the indentation is not needed: without its
  verb-based cut, that gap already belongs to the statement after it.
- **Token edges are the server's, not the previous byte's.** A prefix (`E'`,
  `N'`, `B'`, `X'`, `U&'`, `U&"`), `$n` or dollar quote starts only where
  scan.l starts a token. Since PostgreSQL 15 a word glued to a number or `$n`
  is the "trailing junk" error token, so `1.E'x'` is junk then a plain
  literal, `1e--x` is the junk `1e-` and no comment, and `1$$x$$` is a number
  then a dollar quote. pgmo's `pgsql.Spans`
  reads them by the same rule; `FuzzLexersAgree` pins the two. Where 15 and 16
  differ (`1_000.5`), the newer reading wins.
- **Any non-ASCII rune is a word rune**, as any byte ≥ 0x80 is to the
  server: `a<NBSP>b` is one name, and only `' ' \t \r \n \f \v` are
  white space.

## Highlighting: the server's words, routine bodies as code

`internal/tui/sqledit` is goSSMS's, colouring what `sqltext.Next`
lexes.

- **The keyword set is what the server reports**, not a list from memory
  (`keywords.go` holds the queries): every `pg_get_keywords()` category,
  unreserved included, since INSERT, UPDATE, BEGIN and most verbs are
  unreserved; built-in type names from `pg_type` (pseudo types such as
  `void`, `record`, `trigger` too, and the `serial` shorthands); aggregate
  and window functions from `pg_proc`. pg15's and pg18's lists are merged,
  so a word either knows is coloured. Common column names (`name`, `type`,
  `value`) are coloured with them, as goSSMS colours `PATH` or `KEY`.
- **Four palette roles split that set, never widen it**:
  operators and the operator words, the aggregate and window functions, and
  `pg_catalog.x`/`information_schema.x`. A role equal to `Text` emits no run,
  so the themes without them colour what they did.
- **A routine's body is coloured as code** (the author). `sqltext.BodyHead`
  tells a body — the dollar quote after `AS` in CREATE FUNCTION/PROCEDURE, or
  a DO's — from a string, and lexes inside it with a second `sqltext.State`
  the line cache carries. `sqltext.Next` is unchanged: to the executor,
  Ctrl+Enter and the formatter a body is still one token. What a body is lives
  in `sqltext/body.go` since completion reads it too. Any other dollar quote,
  one inside a body included, stays a string.
- **PL/pgSQL's own keywords** (LOOP, RAISE, PERFORM) colour only in a
  `plpgsql` body; they are the keyword strings in the server's
  `plpgsql.so`, as no catalog lists them.
- **The body's language is a LANGUAGE clause before it**, as
  `pg_get_functiondef` writes; with none it is taken for `plpgsql`. A body in
  another language stays a string. Colouring and pairing only look back, since
  the cached line states do; completion reads a clause after the body too, as
  it lexes the statement whole. The difference is accepted.
- **The token at the caret is marked with its partner** (`pairs.go`, over
  tuikit's `SetPairFinder`): `()`, `[]`, `CASE`/`END`, a dollar quote's two
  delimiters, `BEGIN ATOMIC`/`END`, and in PL/pgSQL `BEGIN`, `IF`, `LOOP` and
  the `CASE` statement with their `END`. A closer left of the caret wins, then
  an opener right of it. An unpaired token marks nothing, any other `BEGIN` of
  a script included: it is a transaction's.
  - A PL/pgSQL word opens a block only at the start of its statement, so the
    `IF` of `DROP TABLE IF EXISTS` does not. A word after `.` or `AS` is a name.
  - Brackets and a `CASE` expression end at a `;`: one left open must not take
    a later statement's closer. Nothing pairs into or out of a body.
  - The search starts at the caret's statement, found from the cached line
    states, not at the top of the script. The states count the open
    `BEGIN ATOMIC` bodies, the one thing outside a dollar quote that reaches
    over a `;`.
  - In the query panel (SQL only), the New View/Materialized View query, New
    Function/Procedure body and pg_cron Command editors; not the read-only
    definitions, as in gossms.
- **`"` is the only sigil that opens completion**: `#` and `@` are
  operators in PostgreSQL, and `$` starts a parameter, not a name.

## Completion: one catalog snapshot, the server's search_path, names exact

IntelliSense is goSSMS's shape (`sqlparse` → provider → per-database
inventory) over one pgmo read, `Database.Catalog`.

- **One snapshot per identity and database**, system schemas included:
  `pg_catalog` is on every path, so `pg_class` and `now()` are the
  editor's names as much as the user's tables. Only the TOAST and other
  sessions' temporary schemas are left out. An editor opened after the
  snapshot was read reloads it once, so a just-created object is offered;
  the old snapshot answers meanwhile.
- **The search_path is the server's**: `current_schemas(true)` on the
  database's pool, `$user` expanded and the implicit `pg_catalog` placed
  where the server places it. A bare name offers what it resolves to
  (the first schema holding it); a shadowed or off-path user relation is
  offered schema-qualified; `information_schema` and other system schemas
  off the path only after their name. A query tab's own session path
  replaces the pool's (§ Session settings).
- **Names are exact** (§ Names match exactly; a bare word is folded, a
  quoted one kept); matching the *typed prefix* is
  case-insensitive, as a convenience. Every insert goes through
  `pgsql.QuoteIdent`; keyword-named built-ins (`left`, `substring`,
  `current_user`) are written bare, and the SQL value functions without
  parentheses (`current_user()` is a syntax error on pg15 and pg18).
- **Underlining unknown table names is an option, off by default**: a stale
  snapshot marks names that exist. It never starts a load, and marks nothing
  from a snapshot older than the tab. A bare name is known only through the
  tab's `search_path` (gossms: in any schema). The session's temporary
  relations are read with its settings after every run
  (`Settings.TempRelations`), since the snapshot is another connection's. Bare
  names are left alone in a script that changes the path or the role, and
  every name after a psql command (`sqlparse.TableNames` has the full list).
- **Completion quotes a name when it needs it or the user typed `"`**
  (gossms's `[`). After an open `"` every part the commit inserts is quoted
  (`"lea` gives `"sales"."leads"`, `quoteNameParts`); parts already typed are
  left as they are. Inside a closed `"…"` no candidate is Soft: Enter would
  split the name. pgms-only, as a quoted word is always a name: no keyword or
  grammar-spelled type (`"integer"` does not exist) is offered there, and
  `"current_user"()` takes its parentheses. A later `"` closes the name only
  on the cursor's line and with no word touching it (`closesName`); otherwise
  it opens the next name, and a commit must not eat what is between.
- **A CTE hides a relation of the same name**, as the server resolves it;
  a CTE body resolves against every visible CTE, itself included (WITH
  RECURSIVE), with a depth cap ending a self-reference.
- **A relation is offered only where the server reads it**
  (`sqlparse/position.go`): an INSERT's target not in the query it inserts
  from, `excluded` only from DO UPDATE SET up to RETURNING, a function's
  arguments in FROM and a `LATERAL` query only the items before it, a MERGE's
  `WHEN NOT MATCHED` only the source (`BY SOURCE`, the target). The left of a SET's `=`, in
  UPDATE and MERGE too, takes the target's columns alone; a join's USING list,
  each column both sides have, once.
- **A join's ON offers its foreign keys' conditions first**
  (`completion_joins.go`), right after the ON only (or a parenthesis opened
  there): past `AND` or `i.` the user is writing their own. The joined
  relation leads, `i.order_id = o.id`, unless what is typed starts only the
  other side. A join relates its own two sides: in `a JOIN b JOIN c ON` a is
  out of reach. A partition has the keys of the tables it is a partition of,
  on either side (pgmo leaves the server's copies out). A `PERIOD` key's last
  pair (18) is `&&`: equality would lose the rows it covers. A name both sides
  share offers nothing. A failed key read is a status line; the snapshot
  stays.
- **An argument's start offers the call's parameters first**, `name => `
  (`completion_arguments.go`, `sqlparse/call.go`). The names are the union
  over the overloads that fit what is given, on either side of the cursor,
  from every schema on the path. After a named argument only names are
  offered, and before a positional one none: the server refuses both orders.
  An overload whose unnamed parameter is still missing offers nothing. A
  procedure's OUT argument is offered, a function's not; `VARIADIC` is
  inserted with its name, last only. Aggregates refuse named arguments. A name
  after `FUNCTION`, `INTO`, an alias and the like is no call. A parameter
  typed in full is Soft: it may be a column.
- **Ctrl+Space right after `*` or `o.*` writes the columns out**
  (`completion_expand.go`, `sqlparse/star.go`), only as a whole item of a
  select or RETURNING list. All of them or nothing: a name nothing finds, a
  `NATURAL` join, a parenthesised join's alias, a column the server names its
  own way (`sum(x) OVER w`), a function whose columns its arguments decide and
  a name that would be ambiguous each end it. Several relations qualify every
  column; `o.*` repeats the qualifier as typed. A `USING` list's columns come
  once, first and bare; MERGE's `RETURNING *` (17+) has the source ahead of
  the target. The row is Soft: Enter after a `*` typed with the popup open is
  still a line break.
- **An INSERT's empty column list offers "all columns" first**,
  without generated columns and identities, `BY DEFAULT` ones too: their
  default is the point. Tables only: a view's column does not say that the one
  under it is generated.
- **A statement's target is a table even when a CTE has its name**
  (`FromRef.IsTarget`).
- **A constraint is offered only where the server takes it**
  (`takesConstraint`), from its own table: no inherited one after `DROP
  CONSTRAINT`, no inherited CHECK or NOT NULL after `RENAME` (a partition's
  copy of a key may be renamed), CHECK, FOREIGN KEY and NOT NULL after
  `VALIDATE`, FOREIGN KEY and NOT NULL of the table's own after `ALTER`, keys,
  UNIQUE and EXCLUDE that are not deferrable after `ON CONFLICT ON
  CONSTRAINT`. NOT NULL ones have rows from 18. A failed read is a status
  line.
- **`CALL` offers procedures on the path, and schemas**; after
  `CALL s.`, that schema's.
- **Completion also splits statements at the next statement's verb**, beyond
  the `;` they end at elsewhere (§ PostgreSQL lexing) (`sqlparse/statement.go`, gossms's
  `NarrowToDMLStatement`; the author).
  PostgreSQL refuses two statements with no `;` between, but a script being
  written has them, and `SELECT *|` in one wrote out the other's columns.
- **A routine's body completes in its own language** (`sqltext.BodyAt`,
  `sqlparse/plpgsql.go`, `completion_plpgsql.go`): `sql` and `plpgsql`,
  nothing in any other. A PL/pgSQL statement is turned into the SQL the server
  runs for it (`IF a > |` is `SELECT a > |`, a FOR's query stands alone, an
  INTO's targets go) and completes as any other, so the scope parser knows
  nothing of PL/pgSQL. A statement starts after `;`, `BEGIN`, `THEN`, `ELSE`,
  `LOOP` and a label, not after the THEN or ELSE of a CASE expression or a
  MERGE; its first words are the block's (`END IF` only directly in an IF). A
  declaration offers types.
- **A PL/pgSQL body's own names are read from the text above the cursor**
  (`sqlparse/plpgsql_names.go`), New
  Function's parameters from its Arguments page. A declaration sees those above
  it, ends with its block's `END`, and hides an outer one of its name. A `FOR`
  over a range or a bound cursor declares its variable, for the loop only; over
  a query it does not. They follow the columns wherever the server evaluates an
  expression, `VALUES`, `LIMIT` and a `CALL`'s arguments included, and in no
  utility statement but `CREATE TABLE … AS SELECT`. A place that writes a
  variable (an assignment, INTO, GET DIAGNOSTICS) offers no constant and, of
  PL/pgSQL's own names, only `NEW` and `OLD`; OPEN, FETCH, MOVE and CLOSE offer
  cursors. A FOR's variable is Soft: it may be a new name. A variable of a
  relation's row (`t%ROWTYPE`, or the type `t`) has its columns after the dot; a
  query's own alias of that name comes first. A `record`'s and `NEW`'s fields
  are not known, so nothing is offered.
- **DDL offers the kind of object it names** (`sqlparse/ddl.go`,
  `completion_ddl.go`): `DROP TABLE` no view, `TYPE` domains too, an index's
  table a materialized view too, a foreign key's a table only. The server's
  own objects are offered where they can be meant (`GRANT`, `COPY`, `LOCK`,
  `ANALYZE`, `LIKE`), elsewhere only after `pg_catalog.`. A routine is written
  with its argument types when its name alone is several of that kind on the
  path, an aggregate after `DROP AGGREGATE` always; a procedure's `OUT` ones
  are marked, and no arguments is `(*)` after `AGGREGATE` alone. A `CHECK` or
  `PRIMARY KEY` in a `CREATE TABLE` offers the columns typed above it, a
  `DEFAULT` none. A new name, and a kind completion has no names of, offers
  nothing. A query inside DDL completes as any other.
- **`SET`, `SHOW` and `RESET` offer the parameters the server lets them have**
  (`sqlparse/setting.go`, `completion_settings.go`): `SHOW` all of them;
  `SET`, and `ALTER DATABASE` and `ROLE`'s, those of context `user` and
  `superuser`, whatever the role's own rights; `RESET` the same without
  `transaction_*` (refused from 16); `ALTER SYSTEM` all but the internal ones,
  `transaction_*`, `data_directory`, `config_file` and `allow_alter_system`.
  `pg_settings` is read once per server identity, the first time a position
  needs it, and again on Ctrl+R. A value is bare only where that means it:
  `log_statement = all` is a syntax error and `log_error_verbosity = default`
  the default, so those are `'all'` and `'default'`. `DateStyle` is written
  unquoted: the server ignores its case.
- **`ALTER TABLE t DROP type` is an action, `DROP TYPE x` after it a new
  statement** (`sqlparse.actsInAlter`): the next word tells.
- **Keywords are positional and short**: a statement's first word, what
  follows a FROM item, an expression's operators (only once a prefix is
  typed); not the server's whole list. Functions in FROM are the
  set- or row-returning ones; routines returning `internal`, `trigger` and
  the other handler pseudo-types are never offered.
- **The words after a keyword are offered with nothing typed, and no name
  beside them** (`completion_follow.go`): after a set operator, a `WITH`'s
  list, `INSERT`, `DELETE`, `MERGE`, `REFRESH`, `EXPLAIN` and its options,
  `COMMIT`, `ROLLBACK` and a finished sort item. A `WITH` in a subquery, an
  `INSERT` or a view leads into a query only; a PL/pgSQL `COMMIT` takes no
  `PREPARED`; an aggregate's or a window's `ORDER BY` takes no `LIMIT`. A
  started word after a sort item may also be an operator.
- **A fully typed word that can end a statement is Soft**
  (`statementFinalWords`, gossms's): `COMMIT⏎` is a line break, Tab still
  commits.
- **Enter commits a keyword at an alias position**: `FROM orders wh⏎` gives
  `WHERE `, as Tab does; only the nothing-typed position is Soft for keywords
  (`FROM orders o ⏎` is a line break). An alias typed without `AS` at the end
  of a line needs Escape before Enter — gossms's accepted cost, since Enter
  that commits some keywords and not others read as broken. A name typed in
  full is Soft, also when the candidate would only add its schema (`FROM
  leads⏎` with `sales.leads` off the path).

## Query execution: a session per tab, one statement at a time, stop at the first error

The executor is goSSMS's `query.Session` shape over PostgreSQL's
protocol.

- **A tab owns a connection and a session.** The connection
  (`db.RoleQuery`, `application_name` `pgMS - Query`) is a pgmo `Server`
  whose pool serves the tab's IntelliSense; the session is a connection of
  its own from `Server.OpenSession`, which routes notices to that tab only
  (`docs/db-rules.md` § Query execution). Two backends per tab, as
  goSSMS's tab holds a pool and a session; catalog reads never queue
  behind a running query.
- **Each statement is sent on its own** through the extended protocol
  (`ExecParams`, results in text format), as `sqltext.SplitStatements`
  cuts them by psql's `;` rule. The simple protocol would run
  `SELECT 1; SELECT 2` as one message, merging what pgx reports.
- **The first error stops the script.** Inside a transaction block
  PostgreSQL refuses every later statement (25P02) anyway; outside one,
  going on is how a half-applied script happens. psql's
  `ON_ERROR_STOP` habit; goSSMS ran every GO batch, but PostgreSQL has
  no batches.
- **Messages are psql's words**: `ERROR:  42P01: …` (VERBOSITY verbose's
  SQLSTATE), `LINE n:` with a caret under the position, `QUERY`,
  `DETAIL`, `HINT`, `CONTEXT`; command tags verbatim (`INSERT 0 5`,
  `SELECT 3`). A notice leaves out CONTEXT, as psql's default
  `SHOW_CONTEXT errors` does. Fields in libpq's order (LINE/caret,
  DETAIL, HINT, QUERY, CONTEXT); an error in a function's query gets its
  LINE/caret in the QUERY text from the internal position, and no editor
  line. LOCATION and the SCHEMA/TABLE/… NAME fields are left out.
- **A notice's SQLSTATE is shown unless it is 00000**: psql's
  verbose `NOTICE:  00000: n1` on every plain `RAISE NOTICE` says
  nothing, a WARNING's `25P01` or a NOTICE's `42P07` does.
- **Messages colours extend gossms's, never replace them**: error
  lines red as in gossms; a WARNING's lines in the theme's warning colour;
  NOTICE/INFO/LOG/DEBUG are the script's own output (SSMS's PRINT), kept
  plain but for the severity label in the info colour. Severity is matched
  untranslated (`SeverityUnlocalized`), so a localized server colours alike.
- **An error goes to its column, not only its line**: gossms's
  Enter/double-click on an error line, plus the position's column. An
  executed selection is mapped back through `query.Origin` (its top row
  and each line's start column), so Ctrl+Enter on a line's second
  statement or a block selection lands on the offending character.
- **Transaction state is the server's**: pgconn's `TxStatus` after each
  statement, never inferred from the SQL. A failed block is shown as such
  and left to the user's `ROLLBACK`; closing, reconnecting or quitting
  offers commit or rollback (only rollback for a failed block, and a
  COMMIT the server answers with `ROLLBACK` is reported as the failure it
  is).
- **Cancel is a cancel request**, never closing the session: the
  statement fails with 57014, the session keeps its state.
- **Refused before sending**: `COPY … FROM STDIN`/`TO STDOUT` (the copy
  sub-protocol needs a file the editor does not have; psql's `\copy` or a
  server-side file instead) and psql meta-commands (`\d`, `\i`), which are not
  SQL. One that begins a statement ends with its line, as in psql: the
  statement after it is its own.

## Results: the server's text, kinds by OID, psql's text layout

- **Cells are the server's text output**, never re-formatted. It already is
  psql's rendering of every type: `numeric` to its last digit (`NaN`, `1e30`
  in full), `timestamptz` in the session's `TimeZone`, `interval` per
  `IntervalStyle`, arrays, ranges, `json` as stored and `jsonb` normalised,
  `bytea` per `bytea_output` (`\x…` by default), `uuid`, `inet`/`cidr`,
  geometric types, `money` in the session's `lc_monetary`. Formatting a second
  time could only disagree with psql and the session's settings.
- **The type OID decides the rest** (`query.ColumnKind`): numbers
  (int2/4/8, float4/8, oid, xid, xid8, cid) and decimals (numeric, money)
  right-align, as psql's `column_type_alignment`; json/jsonb, xml and
  bytea pick Show Value's panel; the kind types an export (gokit
  `export.Kind`: decimals as JSON strings, bool `t`/`f` as true/false).
  RowDescription reports a domain's base type, so a domain over int4
  aligns as int4; an enum or other user type is text.
- **Max fetch rows stops reading and ends the statement**, which runs as
  typed, with no cursor. The script stops there, as goSSMS's does (a cut set
  means the run was not seen whole).
  - Outside a transaction block it is cancelled, on a context of its own so
    the cancel is pgmo's cancel request (the session survives, 57014
    swallowed as asked-for).
  - Inside one, any cancel would fail the block, so the cut is a row-limited
    portal: `Execute` asks for one row more than the cap and the portal is
    closed after it, so the transaction goes on. pgconn sends no row limit, so
    the statement's messages are queued ahead of an empty `ExecParams`
    (`internal/query/portal.go`). Rejected: a savepoint around the statement,
    under which a typed statement can fail (`pg_export_snapshot()`). What
    differs from the cancel: an `INSERT … RETURNING` cut at the cap has done
    all its work, where a cancelled one is undone; and the server launches no
    parallel workers.
- **A user type's name is read on the tab's own session**, right after the
  statement that returned it (`format_type`): the pool would not see a type
  the open transaction created, and a later statement may drop it. Asked once
  a run, only when a set has a type pgx does not name, under a savepoint in a
  transaction block.
- **A built-in type's modifier is decoded here** (`builtinModifier`), or every
  `varchar(50)` column would cost a query; a live test holds it to the
  server's `typmodout`. A user type's comes with its name.
- **Output Column Metadata is gossms's Meta toggle**: off at startup, read
  when a run ends, and for retained sets only — `Result.Sets` is empty under
  Results To File. Names go through `QuoteIdent`; types are `ColumnTypes`.
- **Results To Text is psql's aligned format** (border 1): centred
  headers, numbers right, the last column unpadded, `+` where a cell's
  line break goes on, `(n rows)` — a golden test holds it to psql -X's
  bytes (NULL aside, below). goSSMS's SSMS look would be foreign to a
  PostgreSQL user, as
  Messages are psql's words for the same reason. Columns are cut at
  Options' max text column length, with no ellipsis, as goSSMS does.
- **NULL is goSSMS's convention**: the grid and text show `NULL` (psql's
  default shows nothing), a NULL is told from the string `'NULL'` by the
  set's null bitmap; in a CSV file a NULL is an empty field, an empty
  string `""` (gokit `export.RecordWriter`, PostgreSQL COPY CSV's rule).
- **Show Value by type, then by shape**: json/jsonb open pretty-printed
  (gokit `format.JSON`, half a second at most on the UI goroutine), xml
  highlighted, a bytea whose first bytes are a picture in gossms's
  picture viewer. A text column is sniffed only for shapes PostgreSQL's
  own output cannot take: `{"key":` (an array is `{a,b}`), `[` … `]`
  starting like a JSON element, `<` opening a tag (a circle is
  `<(0,0),2>`).

## Format Document, files, export: goSSMS's, PostgreSQL's words

- **One SQL style, goSSMS's Standard layout** (`internal/format`): clause
  per line, leading commas, a subquery indented as a statement of its own,
  a CREATE TABLE column per line; statements without rules (CREATE
  FUNCTION, ALTER, GRANT, COPY, …) keep their own line breaks and only get
  their indent and spacing fixed. No Lowercase style and no
  `SQLFormatStyle` setting. T-SQL's control flow and
  GO are gone: PL/pgSQL lives in dollar quotes, one token, never touched.
  Statement starts are psql's `;` rule (`sqltext.Splitter`), so a BEGIN
  ATOMIC body stays one statement; the query of CREATE VIEW / MATERIALIZED
  VIEW / TABLE … AS starts its own line, EXPLAIN's, PREPARE … AS's and
  DECLARE … FOR's stays on theirs.
- **Keyword case is style, not safety, and follows pg_get_viewdef**:
  PostgreSQL folds an unquoted name and keywords are case-blind, so
  re-casing an ASCII word never changes meaning. Reserved (R) and
  type/function-name (T) keywords are upper-cased wherever unqualified;
  column-name (C) ones when called (`COALESCE(`) or BETWEEN/EXISTS/SETOF/
  VALUES; unreserved (U) ones only where the layout knows them as keywords
  (a statement's first word, a clause, a window frame, a column
  constraint, a DDL statement outside parentheses and its name positions).
  Type names, interval fields and called functions keep the case written
  (`int`, `text`, `count(*)`). The word lists are `pg_get_keywords()` on
  pg15 and pg18 merged.
- **The guard compares layout tokens**: an operator's runes written
  together are one token (`<>`, `->>`, `::`), so a split or merge is
  refused as well as any change but whitespace and a keyword's ASCII case.
- **Files are goSSMS's**: File > Open decodes by the BOM only (gokit
  `textenc`) and Save writes the same encoding and majority line ending
  back, through `fileutil.WriteAtomic`. Windows-1252 is never guessed: it is
  the user's pick (File > Reopen as Windows-1252), and Save asks before
  replacing undecodable bytes (`QueryPanel.fileLossy`). F5 runs such a file,
  with a note in Messages, where the command line refuses it. A picture is
  opened by its bytes; `pgms file.sql` opens it in the TUI (gossms's
  `modeOpenFile`), connected by the first connect. Close and quit ask to save unsaved text after the
  transaction question, as SSMS orders them.
- **The grid sort compares by type OID**: integers and floats by value
  (NaN last, as PostgreSQL), numeric exactly by its digits with ±Infinity
  and NaN at the ends, dates and timestamps by instant across offsets,
  intervals by length, inet, cidr, pg_lsn and tid by value, everything
  else case-insensitively by code point; NULL last both ways. money goes by
  its digits and sign, whatever `lc_monetary`'s form. Display only:
  Results To Text and a re-run show the server's order.
- **Export Results writes the set on screen in the order shown**, kinds by
  OID (numbers bare in JSON, numeric as a string, json as a value).
- **Recovered tabs are goSSMS's**: EmergencySave writes every unsaved
  query panel to `config.RecoveredDir` under its title (a file's name once
  it has one); reopening one is File > Open, as in goSSMS. No automatic
  restore at the next start.

## Session settings: in the connection bar, set_config, psql's AUTOCOMMIT off

- **In the connection bar** (the author): the database is the header's action,
  as in gossms; the transaction state, search_path, Timeout and Autocommit are
  at its right, each a value on its cell. The Query menu reaches each control
  through the same gate, for the keyboard. The app's icon Toolbar holds no
  values.
- **The database picker is a new connection**: PostgreSQL has no USE.
  Choosing a database (the picker, or Object Explorer's Use Database —
  gossms's item, above New Query, with the active window's database
  emphasised) asks about an open transaction as Reconnect does, then dials
  `RoleQuery` again with the database replaced; a failed dial leaves the
  tab where it was. Every database is listed, one nobody may connect to
  withheld with the reason.
- **search_path and statement_timeout go through
  `set_config($1, $2, false)`**: bound values, no quoting, and the server
  validates them (its message, DETAIL and HINT in an alert). Refused inside
  a transaction block: a bad value would fail the user's transaction, and a
  ROLLBACK would undo the shown setting. A value set there is pinned and set
  again on the tab's next session (Reconnect, a database change), as SSMS
  re-issues a window's query options.
- **What the bar shows is read, not remembered**: `current_setting`
  for both and `current_schemas(true)` after every run (a script's own SET
  shows) and after a close/reconnect prompt's COMMIT or ROLLBACK — except
  in a failed transaction, which answers only ROLLBACK; the last reading
  stands there.
- **Autocommit off is psql's AUTOCOMMIT off**: a BEGIN, unannounced,
  before a statement run while the session is idle, except those psql's
  `command_no_begin` exempts (transaction control, and what calls
  PreventInTransactionBlock: VACUUM, CLUSTER without arguments, CREATE/DROP
  DATABASE and TABLESPACE, `… INDEX CONCURRENTLY`, REINDEX DATABASE/SYSTEM
  and `… CONCURRENTLY`, ALTER SYSTEM, DISCARD ALL); SAVEPOINT gets one, as
  in psql. The block stays open for the user's COMMIT or ROLLBACK; the
  close, reconnect and quit prompts guard it as any other. It is the
  window's choice, read at each run, and turning it back on leaves an open
  block open.

## Script As: gossms's table, PostgreSQL's verbs, no USE

- **gossms's `internal/scripting`, ported**: one family → verbs →
  generator table over pgmo's `Scripter`/`ServerScripter`, read by Object
  Explorer and the command line. Families are Object
  Explorer's (database, schema, the database folders, role, tablespace,
  and a relation's constraint, index, trigger, policy, rule and statistics
  object, foreign server and user mapping); a cast, operator, collation,
  text search object or language has a pgmo script but no tree node yet.
- **ALTER is offered only where pgmo's is CREATE OR REPLACE** (§ Scripter)
  — view, function, procedure, aggregate, trigger, rule; for any other
  family it would write the CREATE again.
- **The templates are gosmo's, added to pgmo** (`scripter_dml.go`):
  SELECT/INSERT/UPDATE/DELETE with `<name, type,>` placeholders that do not
  parse (42601), so an unfilled template fails rather than writes a guess.
  INSERT and UPDATE leave out generated columns and `GENERATED ALWAYS`
  identities, which refuse a value; a `BY DEFAULT` identity stays, as a
  serial column does. A materialized view offers SELECT alone. A
  function's SELECT is `SELECT f(…)` or, for rows or OUT arguments,
  `SELECT * FROM f(…)`; SSMS's EXECUTE To is a procedure's `CALL`, `NULL`
  for each OUT argument.
- **Maintenance replaces Rebuild/Reorganize/Update Statistics**: a table
  offers VACUUM, ANALYZE, REINDEX TABLE; a materialized view REFRESH,
  VACUUM, ANALYZE, REINDEX; an index REINDEX INDEX and CLUSTER … USING.
  Plain forms, collected from pgmo's own write methods under
  `WithScript`, so the script is what the Maintenance menu would run.
- **A system object is offered its SELECT or CALL template alone**: pgmo
  can read a system view's definition (gosmo could not read a system
  module's), but a CREATE or DROP of what initdb made is a script no one
  runs, while SELECT To `pg_stat_activity` is everyday. A system database
  is offered whole, as gossms's.
- **No database context in the text**: PostgreSQL has no USE, so the
  script is bare and the destination supplies the database: the query window
  opens on the object's database; a database's own script opens on the
  connection's database, since CREATE and DROP DATABASE run from another.
  File and Clipboard carry the bare text.
- **A routine is named by its argument type OIDs** (`Target.Args`, pgmo's
  identity; the tree's `nodeData.ArgTypes`, never nil), not resolved again from
  the type names, so the script names the overload the row shows, a
  zero-argument one included.
- **Object Explorer's cascade is gossms's `scripting.go`, ported**: Script
  <Noun> as ▸ verb ▸ New Query Editor Window / File... / Clipboard, spliced
  above Rename/Delete. Login and group roles are both "Script Role as". Not
  gated: every role reads the catalogs pgmo scripts from.

## Generate Scripts: gossms's sheet, an Objects page of kinds, pg_dump as a second engine

- **gossms's script-only sheet, ported**: Generate Scripts... under Script
  Database as, not gated (it reads the catalog); Script closes the sheet
  and the run is a Background Task with progress and Cancel and no
  timeout. Tools > Background Tasks and the status bar's "N tasks
  running" are gossms's `tasks.go` and `tasks_dialog.go`.
- **The "objects picker" picks kinds**, on an Objects page: one row per
  `scripting.ObjectGroups` entry, Object Explorer's words, passed to
  pgmo's `ObjectScriptOptions.Kinds`. A kind that only restates a link
  (a sequence's OWNED BY) is scripted when both its groups are; the
  database's default privileges follow Include privileges. A subset's
  header names its groups and says to run it where the rest exists.
  Nothing ticked is refused. No per-object picker: pgmo filters by kind.
- **pg_dump is a second engine, not a replacement**: offered when one is
  found (§ Client tools) whose major version is at least the server's
  (pg_dump refuses a newer server), greyed with the reason otherwise. It
  scripts every kind,
  so a subset is refused with it. Include privileges maps to the absence
  of `--no-privileges`; owners are scripted by both engines.
- **The query window gets the dump without `\restrict`/`\unrestrict`**
  (pg_dump 17.6+): psql meta-commands the server would refuse as SQL. A
  file keeps them, for psql. `--encoding=UTF8` whatever the database's.
- **The status message waits for the window's connection**
  (`openQueryWithTextThen`, gossms's), so "Connected to …" does not
  overwrite "Scripted N objects".

## Maintenance: gossms's confirm-then-progress, a session of the run's own

- **gossms's index maintenance, ported as a cascade**: Object Explorer's
  Maintenance ▸ verb, above Script <Noun> as (where SSMS keeps Tasks), on a
  database, table, materialized view and index; confirmed with what the
  command locks, Script on the confirmation (Delete's), then the progress
  dialog — modal, as gossms's Rebuild, not a Background Task. Options are
  verbs (Vacuum Full, Reindex Concurrently), not a dialog of checkboxes:
  the combinations worth a click are few, and the rest is a script.
- **A database offers no FULL or FREEZE**, a system object nothing (the
  database-wide commands cover the catalogs), a foreign table nothing, a
  database allowing no connections nothing (withheld, saying so).
- **The run opens a session of its own** (`OpenSession`, then a pgmo
  `Server` over that one connection, so pgmo's write runs there): its PID
  is what picks the command's row from the cluster-wide progress views — an
  autovacuum on the same table would otherwise answer — and its notices are
  the run's. A VACUUM or ANALYZE of a relation the role may not touch is a
  WARNING, not an error; even the database owner's VACUUM skips the shared
  catalogs, one warning each. They are shown in a text dialog afterwards,
  the status line counting them.
- **Progress is read once a second on the pool**, `Database.Progress` and
  `SessionByPID`: one sentence, the phase and its counts where the view
  counts them, a database-wide command's current relation, and a lock wait
  with its holders' PIDs (no view counts that, and it is why a maintenance
  command looks stuck). REFRESH has no view: the sentence stays, the
  elapsed time runs.
- **No timeout**: the length is the data's. Cancel sends pgmo's cancel
  request; the run's session is closed either way.
- **The gate**: VACUUM and ANALYZE of a relation are
  its owner's or the database owner's; REINDEX, CLUSTER and REFRESH the
  relation owner's alone; a database's its owner's; from 17 MAINTAIN on the
  relation or pg_maintain as well. MAINTAIN is read from the relation's ACL,
  which tables, materialized views and their parts now carry
  (`nodeData.Grants`); the database's owner from the tree's database node.
  All but a database's also need USAGE on the schema (`nodeData.SchemaGrants`).

## Activity collection: gossms's collector, PostgreSQL's counters, waits as a gauge

- **gossms's collector and store, ported as they are**: one Collector per
  monitored server, its rate, pause, Trigger and coalesced controls, the
  failure backoff, a 30-minute store whose newest 60 samples keep their
  Detail. gossms's TempDB collector, Poller, helper procedures (sp_block,
  sp_WhoIsActive), memory clerks and schedulers have no PostgreSQL
  counterpart here: temp files are `pg_stat_database`'s, the blocking tree
  is pgmo's `BlockingTree`.
- **No permission gate or prologue**: every statistics view is readable by
  any role, so the menu items need only an open connection.
  What `pg_stat_activity` withholds without `pg_read_all_stats` (another
  role's state and wait) is counted as `SessionStats.Hidden` — a partial
  picture the dashboard can say so of — not refused as gossms refuses
  without VIEW SERVER STATE.
- **Waits are a gauge**: PostgreSQL keeps no cumulative wait totals, so a
  sample counts the processes working at the read by `wait_event_type` (CPU
  for a working one that waits on nothing) — sampled average active sessions,
  as pg_activity and Performance Insights show them. Working: state active or
  fastpath; a stateless server process unless it waits on Activity (its idle
  main loop) or Extension (an extension's idle worker, pg_cron's launcher);
  never an Activity wait (a WAL sender reports active while idle). The reading
  session is left out. The categories are the server's own type names, so
  labels read as `pg_stat_activity` does.
- **Rates over the server's clock**: each reading's `SampledAt`
  (`statement_timestamp()`), not the client's, so a slow round trip does
  not dilute them. A counter that went backwards, or a row whose
  `stats_reset` moved, contributes nothing for that interval; a database or
  `pg_stat_io` row absent from the previous read too.
- **I/O on 15 is cluster blocks**: reads, hits and read time from
  `pg_stat_database`, writes from the background writer's, the backends' and
  the checkpoints' buffers (`IOFromBlocks`); `pg_statio_*` counts the same per
  relation in each database. From 16 `pg_stat_io`, WAL's rows (18) kept out of
  the data total and counted as WAL writes/syncs, which 18 moved there from
  `pg_stat_wal`; backend buffer writes from `pg_stat_io` from 16, from
  `pg_stat_bgwriter` on 15.
- **Cache hit with no lookups is 100%**: nothing missed the cache; a 0 would
  draw an idle server as a cold one.
- **The monitor's own reads count**: each is its own transaction, about
  three a second at the 2-second rate, in TPS and buffer hits — as
  gossms's own batches count in Batch Requests/sec.

## Activity Monitor dashboards: gossms's History and Sample, PostgreSQL's sections

- **gossms's panel and dashboards, ported**: History (the store's 30
  minutes) and Sample (its newest sample) as fixed-size canvases through a
  viewport, one collector feeding both, rate/Pause/Retry, a History click
  pinning the column's values. Overview, I/O, Waits and Checkpoints/WAL are
  four sections each tab draws, as
  gossms's are Activity, Waits, Memory and Database IO, rather than four
  tabs: a tab per dashboard would split one instant over four screens.
- **Sections**: Server Activity (sessions by state stacked, transactions,
  cache hit, tuples, temp MB), Waits (full width on History: wait patterns
  need horizontal history), Data I/O, Checkpoints / WAL. Tuples written are
  one series (inserted + updated + deleted) on History so the legend fits;
  Sample splits them.
- **Latency is an estimate**: the monitoring session's `track_io_timing`
  setting does not establish timing coverage for other sessions. Partial
  coverage can underestimate observed time per operation. PostgreSQL 15 write
  latency is unavailable because its time and count populations do not match;
  intervals with incompatible reset epochs or missing denominators are gaps.
- **Sessions by state**: Active (with fastpath), Idle in transaction, Idle
  in transaction (aborted), Idle; Disabled is in the Sessions total only.
  Hidden sessions (no `pg_read_all_stats`) are a KPI shown only when there
  are some.
- **Checkpoints as counts**: checkpoints are rare, so per-second rates
  would chart as noise; the KPI counts the timed and requested ones over
  the samples held ("Checkpoints in 12 min").
- **Header names the server as Object Explorer does** (host[:port], the
  profile where there is one) and its release; `ServerConn.Address` is
  `Label` without the user.
- **The `dashboard` package is pgms's own**, gossms's shape: the SQL-agnostic
  canvas is already tuikit's `charts`.

## Processes and Blocking tabs: gossms's Sessions and Block, over pgmo's reads

- **Two tabs, as gossms's two**: Processes (gossms's Sessions, sp_WhoIsActive)
  is `pg_stat_activity` as a grid; Blocking (Block, sp_block) is pgmo's
  `BlockingTree` drawn in its first column, head blockers at the left and each
  waiter under what it waits on (§ Command line: monitor sessions, …).
  gossms's `amProcTab` is ported with its procedures replaced by
  `Server.Sessions`: read when first shown, on R and on each switch; no timer.
- **The panel's own connection**, not one per tab: gossms gave each
  procedure a connection so a slow one could not delay the dashboards'
  tick; a `pg_stat_activity` read is a moment and the connection is a pool.
- **Switches**: Idle Sessions (I; off leaves out state `idle` — an idle
  session in a transaction stays, as sp_WhoIsActive's default keeps a
  sleeping session holding one) and System Processes (S; off reads
  `ClientSessions`). Blocking reads every process: an autovacuum worker can
  block. The monitor's own reading session is left out.
- **Columns are `pg_stat_activity`'s names** where they are its columns, so
  they read as psql shows them; `client` (host:port, `local` over a socket),
  `blocked_by`, `xact_age` and `state_age` are derived. Ages run from the
  read's own `query_start` — the server's clock — not the client's. A value
  the server left empty (no wait, withheld from this role) is a NULL.
- **Cancel Query and Terminate Session** (gossms's Kill Process) re-read the
  process first (a PID is reused) and ask, default No; Terminate waits up
  to 5 s for the exit so the refresh shows it gone. The monitor's reading
  session is refused; its other pooled connections are not told apart (a
  terminated one is replaced by the pool).
- **The gate**: a process of a role whose privileges the connected role holds,
  or any with `pg_signal_backend` — but a superuser role's process, and one
  with no role (the autovacuum launcher), a superuser's alone ("must be a
  superuser to cancel superuser query" on 15, "permission denied to cancel
  query" on 18). Auxiliary processes (checkpointer, background writer,
  walwriter, io workers) are no one's: the server answers false with a
  WARNING, and the status line says the process was not signalled. From 18
  `pg_signal_autovacuum_worker` signals autovacuum workers. The gate is
  `gate.Signal`; the target role's SUPERUSER comes from the capability probe,
  which pgmo's `RoleAccess.Superuser` reads.

## Locks and Progress tabs: two more grids of the same tab, a session read beside each

gossms has neither tab (SQL Server's Activity Monitor shows neither
as a grid), so these are pgMS's own, built as Processes' `amProcTab` is.

- **One tab type**: Locks and Progress are `amProcTab` kinds — read when
  first shown and on R, a grid with the query panel's cell menu, Cancel
  Query and Terminate Session on the selected row's process.
- **A `pg_stat_activity` read beside each**, after the view's own: pg_locks
  and pg_stat_progress_* carry no role, query or wait, and the signals are
  gated on the process's role. Two statements, not a snapshot: a process
  ended in between shows NULLs and an ungated menu (the server answers).
- **Locks are pg_locks' columns**, in pgmo's order (PID, granted first),
  `t`/`f` as psql shows them; the object columns only where pg_locks sets
  them for the type; `wait_age` from `waitstart`, on the server's clock. A
  prepared transaction's lock has a NULL pid and no process. Waiting Only
  (W, off) narrows to the awaited locks; the monitor's own are left out.
- **Progress is one grid for six views**, in PID order — a CLUSTER or VACUUM
  FULL rebuilding indexes shows in two, so twice. The phase and its counts
  read as the maintenance dialog's sentence (`maintenance.…Step`, one wording;
  COPY's bytes and rows and a base backup's streamed bytes added); `done` is
  the counted share, NULL for a phase that counts nothing. A command the
  server hides from the role shows its PID, command and database alone.
- **Auto Refresh, on the Progress tab only, on at first**: progress is
  what moves. It rides the dashboards' collector — a re-read per sample
  while the tab shows — so it has the panel's rate and stops with its
  Pause, with no timer of its own; skipped while a read is in flight or
  the grid's menu or value popup is open (a new source closes both). Locks has
  none: a lock list changes under the reader too fast to act on.
- **Relations of other databases are named in their own database**:
  pg_locks and pg_stat_progress_* are cluster-wide but a name is only in
  its database's catalog, and the panel's connection is on one. The OIDs a
  read left unnamed are grouped by database and read with pgmo's
  `Database.RelationNames` (one `pg_class` read, through that database's
  pool); a database the role may not connect to keeps its OIDs.

## Top Queries: gossms's Query Store panel, one ranking of pg_stat_statements

gossms's `QueryStorePanel` ported as `TopQueriesPanel`: its two
tool rows, chart over a ranking grid over a second pane, the gesture
routing, the busy latch and `latest` reads, the Show Value of the whole
statement. What differs is PostgreSQL's:

- **One ranking, not seven reports**: pg_stat_statements has counters
  since a reset, no intervals and no plans. The selectors are Order
  (pgmo's every `StatementOrder`), Window, Database (the one opened on, or
  all), Top (10/25/50/100) and Statements (all, or top level only).
  Window "Since reset" shows the cumulative counters; the others (5 m …
  30 d, gossms's) are the difference of the newest reading and the latest
  one that old, from readings the panel takes itself (one a minute while
  open, of every statement of the cluster, so the selectors filter
  afterwards). Plot History plots the selected statement's differences on
  a uniform axis.
- **Read through one database, per (connection, database)**: the
  extension must be installed in the database read from, and its counters
  are the cluster's. A database node's Top Queries reads through that
  database and lists its statements; Tools > Top Queries and the server's
  context menu read through the connection's database and list every
  database's. A database without the extension says so and where to go.
  The reads use Object Explorer's connection (pgmo's pool for the
  database), as gossms's panel used its host connection.
- **The second pane is the selected statement's every counter**, where
  gossms had its plans: from memory, Top read them all.
- **Show Plan is EXPLAIN of the normalised text in the statement's own
  database**, never ANALYZE: a generic plan (`GENERIC_PLAN`) when the text
  has `$N`, which only 16+ can plan unbound (a bound value would fold into
  the plan, § EXPLAIN); a parameterised statement on 15 is refused with the
  reason, a parameter-free one planned. Statements EXPLAIN cannot take are
  refused by their first keyword (a CREATE without AS too). The plan opens
  in a `PlanPanel`.
- **Open in Query Window** gives the normalised text, on its database, to
  fill in and run — not Show Plan's route: the query window's extended
  protocol cannot send an unbound `$1` ("bind message
  supplies 0 parameters").
- **Reset Statement… and Reset All…**, confirmed, behind the progress
  dialog; gated on pgmo's `StatStatements.CanReset` (EXECUTE on any
  overload of `pg_stat_statements_reset`: a superuser by default, or a
  grantee). A statement is its role, database and query id together, so all
  three are named; a hidden statement (no query id) is refused, since a
  zero query id resets every statement.

## Server Log viewer: gossms's Log File Viewer over the log directory's files

gossms's `LogViewer` ported (its viewer shell, tuikit's `GridDetailView`,
toolbar row with More, Filter field, merge checklist, details pane, Export,
the busy latch and `latest` reads, the gesture routing), over pgmo's server
log (`ServerLog`, `LogFiles`, `LogFile.Read`, `LogParser`, `RotateLogFile`).
What differs is PostgreSQL's:

- **Formats, not families**: the collector writes the same entries once
  per format in `log_destination`, so the Format selector (stderr, csvlog,
  jsonlog — those with a file) takes gossms's family selector's place and
  files of two formats are never merged. The first read picks csvlog, then
  jsonlog, then stderr, among the formats written now: the first two carry
  every field, stderr only what `log_line_prefix` writes. The File
  selector lists that format's files, newest first, with size, last write
  and "(current)"; Select Files... merges several (File column).
- **No Search dialog**: `xp_readerrorlog` searched server-side;
  `pg_read_binary_file` returns bytes, so a file is read and parsed here
  and the Filter field narrows it, over severity, SQLSTATE, every message
  text, statement, role, database, application and PID. Each file is read
  to its last 16 MB (`log_rotation_size` defaults to 10 MB), the parser
  resynchronising on the first whole entry; the status line says so.
- **Follow** (F, or the cell) is new: every 2 s it reads from where the
  last read ended, merging the new entries at the top — the cursor stays
  on its entry, or on the newest when it was there. A file shorter than
  that offset was truncated and is read again; a current file other than
  the one followed means a rotation: the old file is finished and the new
  one read from its start, both on screen. Follow goes on while the
  selection holds the current file, and stops on a failed read or when an
  older file alone is chosen. A stderr entry is shown only at a line's
  end (continuation lines come in the same write: the collector writes an
  entry whole).
- **Grid columns follow the format**: Time (log_timezone, to the
  millisecond), Severity, PID, User, Database, Message; the three middle
  ones only when some entry has them (a stderr prefix without %p, %u,
  %d). A line the server did not format (a child process's) sorts with
  the entry before it. The details pane shows every field the entry has
  and each text (Message, Detail, Hint, Context, Statement with its error
  position, Internal query, Location) as written.
- **Recycle is Rotate...** (`pg_rotate_logfile`), confirmed, behind the
  progress dialog, waiting up to 2 s for the collector to name its new
  files (the function only signals it); then the new current file is
  shown, or while following the next step adds it. Gated on pgmo's
  `ServerLog.CanRotate` (SUPERUSER or EXECUTE on the function).
- **Access is said before reading**: listing needs SUPERUSER or pg_monitor
  (`pg_ls_logdir`); without it, a role that may name the current files
  (`pg_current_logfile`, pg_monitor from 17) gets those; reading needs
  SUPERUSER or EXECUTE on `pg_read_binary_file` and `pg_stat_file`. A
  collector that is off is pgmo's `Available` message.
- **Opened from Tools > Server Log and the server's context menu** (where
  gossms's View SQL Server Log is), one panel per connection; Object
  Explorer has no Management folder of log files.
- **The Filter field keeps its room** while the row is twice its width:
  a file name fills the File selector, and the buttons going behind More
  costs less than the filter going (gossms drops the field first).

## EXPLAIN plan model: gossms's showplan over pgmo's parser

`internal/explain` is gossms's `showplan` (`Plan`, `Statement`, `Node`,
`Rank`) without a parser of its own: pgmo's `ParseExplainJSON` reads
the document, and `Statement` and `Node` embed its `QueryPlan` and
`PlanNode`, so every typed field and every key in document order reach the
viewer unchanged. What the package adds is what a viewer derives:

- **Time is on the processes' wall clock.** Actual Total Time is an
  average per loop, so a node's inclusive time is that × loops, divided
  below a Gather by its processes — the Gather input's loops per Gather
  loop, which counts the leader only when it took part. Exclusive time is
  inclusive less the children's, at least zero; buffers the same, out of
  pgmo's (inclusive) counts. Own times and buffers sum to the root's.
- **A SubPlan of the Gather itself is not divided**: the Gather's own
  expressions run in the leader. It can run while the workers scan, so the
  Gather's children may take more than the Gather did: its own time is then
  zero and the own times sum to more than the root's.
  The buffers still sum. A share of the time is of that sum (`TimeShare`).
- **An InitPlan is charged where it ran**, not to the node it is listed under:
  a CTE to the first CTE Scan of it, a scalar subquery to the first node
  (preorder) whose keys reference it — `$N` before 17 (from its "(returns
  $N)"), `(InitPlan N)` from 17. A reference only in an Index Cond (Order By,
  TID Cond) of a Nested Loop's inner side goes to the Nested Loop: those keys
  are evaluated on rescan, which the Nested Loop does before the scan is
  timed. A reference below a Gather goes to the Gather, which evaluates what
  its input needs before it starts the workers; up to 16 its "Params
  Evaluated" says so, from 17 nothing does. Last, on a timed plan, a node that
  took less than the InitPlan moves the charge up. Unreferenced (an
  Output-only use without VERBOSE): the node it is listed under.
- **Own cost is gossms's**: total less the children's. A SubPlan's cost is
  charged per call to its caller, so a caller keeps every call's cost but
  the first; PostgreSQL's costs cannot separate them. Where children cost
  more than their parent, which did not read them to the end (a Limit, a
  Merge Join), they count for the part its cost includes
  (`Node.spreadCost`): a scan under a Limit showed thousands of percent.
- **The estimate's error is per loop**, actual over planned, each at least
  one row (`EstimateRatio`; `EstimateFactor` either way). A node that ran
  zero times has none, nor one a Limit stopped early (`cutShort`): its few
  rows say nothing of the estimate. A Limit that came up short read its input
  to the end, so its nodes keep theirs.
- **Names are FORMAT TEXT's** (`DisplayOp`, `Label`): the aggregate
  strategy and partial mode, join type, set-operation command, ModifyTable
  operation, Parallel/Async, Backward, "using index", "on schema.relation
  alias", quoted with `pgsql.QuoteIdent`.
- **auto_explain's plan opens**: a lone `{"Query Text", "Plan"}` object is
  one statement with its text (pgmo, `QueryPlan.QueryText`); a UTF-16 file
  with a BOM is decoded first (gokit `textenc`), as gossms reads .sqlplan.
- **`Rank` has `RankByEstimate`** for the worst-estimate highlight.
  Comparison: § Plan comparison and plan files.

## EXPLAIN plan viewer: gossms's planview, five tabs, shares of time

`internal/tui/planview` is gossms's planview over `internal/explain`:
the same control (tab bar, statement selector, graph canvas and Properties
strip, tree with details, Properties/Node Summary section, search, gesture
routing, clipboard), its names and keys. What differs is PostgreSQL's:

- **Five tabs**: Plan, Tree, JSON (the document, laid out when it came on
  one line), Text, Summary. Commands are toolbar buttons, not letter keys. Text is EXPLAIN (FORMAT TEXT) rebuilt from
  the JSON (`explain.Plan.Text`), following explain.c's text branches for
  15–18: zero counts and false flags left out, Sort Method/Buckets/
  Batches/Buffers/WAL/Heap Blocks/Hits/Storage/Tuples folded on one line,
  workers as "Worker N:", grouping sets, target tables, triggers, JIT,
  Settings, Planning, Serialization; an unknown key as "Key: value".
  `TestLiveTextMatchesFormatText` holds it to the server's. Two things
  the JSON does not say are guessed: a trigger's relation is named when
  the plan shows a second one, "Inner Unique" only on a VERBOSE
  plan (one with Output lists).
- **Shares are of time on a timed plan**, of cost otherwise: the
  percentage on a tile and a row, and the 🔴/🟠/🟡 badges (gossms's 80/40/20
  thresholds), rank by `Statement.TimeShare` when EXPLAIN ANALYZE timed the
  nodes — time is what a reader of an analyzed plan is after; the details
  show both Cost % and Time %.
- **Warnings are explain's** (`Node.Warnings`, gossms's slot for SQL
  Server's): the node with the most own time (a timed plan of two nodes or
  more), the worst row estimate when 10× or more off (`BadEstimateFactor`,
  per loop, the first in preorder on a tie), a Seq Scan of 100,000 rows or
  more (`LargeScanRows`: read, its filter's removals included, when
  analyzed; expected, on an estimated plan, which does not say what the
  filter removes), and a sort, hash or hashed aggregate that spilled to
  disk (in the node or a worker). They take gossms's ⚠, warning colour,
  Status column, and the toolbar's Next Warning.
- **Names are FORMAT TEXT's**: a tile shows `DisplayOp` over what it reads
  (the rest of `Label`), a tree row the subplan it heads, `DisplayOp` and
  the rest of `Label`. Tiles are 28 wide (gossms's 20): PostgreSQL's names
  run longer.
- **The details are explain's figures**: operation, object, relationship,
  Cost %, Time %, the cost range and own cost, rows estimated per loop and
  actual over every loop, the estimate's error ("49× under"), own and total
  time, processes, workers, own buffers, width, parallel, warnings. The
  bottom Properties section lists every key EXPLAIN reported.
- **Summary** follows the plan: actual rows, own time and the row
  estimate's error (`RankByEstimate`) only when analyzed.
- **The graph layout stays in pgms**: gossms's `graph_layout.go`, ninety lines
  with one tuning constant changed; a tuikit package for two callers is not
  worth an API to keep stable.
- **PlanPanel** is gossms's, the plan viewer's window; Top Queries' Show
  Plan opens one instead of the JSON in a query window.

## Query window plans: EXPLAIN on the session, the actual plan rolled back

Ports gossms's Estimated Execution Plan and Include Actual Execution
Plan: the Query menu items (after Refresh IntelliSense Cache, as gossms
places them, no key — Ctrl+L stays Delete Line), the toolbar's Est.Plan
and Act.Plan (DropRank 5 and 6), the App-wide toggle off at startup, the
results area's Execution Plan tab (before Messages; alone with Messages
for an estimated plan) and its `[ Expand ]` to a PlanPanel. What differs
is PostgreSQL's:

- **EXPLAIN runs on the window's own session** (`query.Session`), never
  pgmo's `Database.Explain` and its pool: the statement may read the
  session's temporary tables, follow its search_path, or sit in its open
  transaction. The head is pgmo's (`ExplainOptions.Prefix`), so the options stay explicit as
  `Explain` sends them, but for an `ANALYZE` that is off (§ What-If Index).
- **Every EXPLAIN is rolled back** (§ EXPLAIN): on an idle session in a
  `BEGIN … ROLLBACK` of its own, inside an open block to a savepoint
  (`pgms_explain`), released after — so a failing EXPLAIN does not fail
  the user's block. A failed block gets neither; the server refuses the
  EXPLAIN and says why. The ROLLBACK is sent after a cancel too. Under
  Autocommit off, the plan's statement opens no block of the user's.
- **An actual plan replaces the statement's rows.** EXPLAIN ANALYZE
  returns the plan, not the result, and SQL Server's both-at-once has no
  PostgreSQL counterpart a non-superuser can use (auto_explain's
  `log_level` is superuser-only). Running the statement twice, once for
  rows and once for the plan, was rejected: a write would happen twice
  and the timings would be of a warm second run. So with the toggle on,
  Execute sends each statement EXPLAIN takes (`query.Explainable`: SELECT,
  INSERT, UPDATE, DELETE, MERGE, VALUES, WITH, TABLE, EXECUTE, DECLARE,
  CREATE TABLE or MATERIALIZED VIEW … AS) under `EXPLAIN (ANALYZE, BUFFERS,
  TIMING, SUMMARY)` (and `IO` from 19) and rolls it back; every other statement (CREATE TABLE,
  CREATE VIEW, SET, DO) runs as Execute runs it and is kept. REFRESH
  MATERIALIZED VIEW is one of those: EXPLAIN takes it but has no plan for it
  ("Utility Statement"). Results To File ignores the toggle, as
  gossms's does.
- **A script that writes asks first** (`query.Writes`: INSERT, UPDATE,
  DELETE, MERGE, a WITH holding one, CREATE … AS, SELECT … INTO, EXECUTE),
  naming the verbs, Yes the default: the user who pressed Execute on an
  UPDATE gets it undone. A SELECT is rolled back too (a function it calls
  may write) but does not ask.
- **The estimated plan skips what EXPLAIN cannot take**, with a Messages
  note, and runs nothing; a statement that depends on a skipped one (a
  SELECT from a table the script creates) fails, as SSMS's does.
- **One document**: the run's EXPLAIN documents are merged into one JSON
  array, each entry led by its `"Query Text"` (auto_explain's key, which
  pgmo and the viewer already read), laid out as EXPLAIN lays out its own:
  the statement selector names each statement, and the JSON tab holds a
  document the viewer reads back. Messages number the document's entries, not
  the statements: a `DO ALSO` rule gives a statement several plans, a
  `DO INSTEAD NOTHING` rule none, which its note says.
- **An error's position is the statement's**: the EXPLAIN head's length is
  taken off, so the caret and Messages' go-to-line point into the editor.
- **One keyword classifier** (`internal/query`: `Explainable`, `Writes`),
  Top Queries' too, over `internal/sqltext`'s `FirstKeyword`, `HasWord` and
  `ObjectType`, which read `sqltext.Next` tokens (`x2into` holds no `INTO`)
  and fold in ASCII only.

## Plan comparison and plan files: gossms's Compare Showplan, a .json plan

Ports gossms's Compare Showplan (`showplan/compare.go`,
`PlanComparePanel`, `plan_compare_open.go`), its .sqlplan Save/Open and
`cmd/plandemo`: the same two grids (statement properties over paired
nodes), the per-side statement pickers and their `[ ]` / `{ }` keys,
Enter (or the row's right-click) opening a side's plan at the node, the
Query menu's Compare Showplan... and Compare with ▸, the plan's right-click
menu, File > Save Execution Plan As.... What differs is PostgreSQL's:

- **Nodes pair by type, strategy, subplan name and what they read**
  (schema, relation or function/CTE name, alias) — gossms's physical
  operator and object. A HashAggregate and a GroupAggregate are different
  operations (Strategy), a Hash Join and a Hash Left Join the same with a
  changed join type, two Index Scans of a table the same with a changed
  index; a Bitmap Heap Scan become an Index Scan is two one-sided lines.
  Roots always pair, as gossms's do.
- **Changes are EXPLAIN's figures**: index, join type, Parallel, workers
  planned, estimated rows and total cost (gossms's 1% tolerance), and on
  two analyzed plans the counts exactly — actual rows over every loop,
  loops, the node's own shared buffers hit + read (gossms's logical
  reads; cached or not, the pages it touched). **Times are never
  compared** per node: no two runs take the same time, and every node
  would read Changed. The statement's planning and execution times are in
  the property grid, beside the top node, cost, rows, node count, workers,
  warnings, query identifier, shared hit/read and temp written (a dash
  where EXPLAIN reported none, not a zero), and SETTINGS — two plans made
  under different planner settings say so. Memory grant and missing
  indexes have no counterpart.
- **No Query Store way in**: pg_stat_statements keeps no plans, so Top
  Queries has no Compare Plans; its Show Plan's panel is comparable like
  any other.
- **A plan file is `.json`**, EXPLAIN (FORMAT JSON)'s document as the
  viewer holds it (`explain.Plan.JSON`: a query window's merged document
  with each statement's Query Text), written as UTF-8 with a final newline;
  a UTF-16 file with a BOM opens. File > Open shows a `.json` in a plan
  panel only when it parses as a plan (explain.Parse); any other JSON opens
  as text, as before. A dedicated extension was rejected: `.json` is what
  psql -At and every other tool write, and a plan must stay readable as
  JSON.
- **Compare Showplan... starts in the plan file's directory** with its
  separator: tuikit's FileDialog reads a start path without one as a directory
  and a name to select, so gossms's `filepath.Dir` start opens one level up
  with the folder's name in the File field.
- **plandemo** is gossms's without `-live`: one PlanView full-screen over a
  plan file.

## Client tools: one configured directory, else PATH, else the usual install directories

- **One directory for all three tools**, not a path per tool: pg_dump,
  pg_restore and pg_dumpall ship together in one bin directory on every
  platform. Tools > Options > Client Tools, `client_tools_dir` in
  config.json; empty is the default. When set it is the only place looked,
  so a typo is reported rather than silently replaced by another client.
- **Unset: PATH, then the usual install directories**, newest major
  version first: a Windows installer (EDB) does not put its bin directory
  on PATH, and a second client installed beside the distribution's is
  common on Linux. Matched by glob, ordered by the wildcard's number.
- **Refused before running**: a client whose major version is older than
  the server's, for every tool (pg_dump and pg_dumpall refuse one; what
  pg_restore emits is not known to an older client). The version is read
  again before every run (`Client.Recheck`) on a copy of the client a
  dialog found, so an upgrade or removal in between is caught.

## Client tool credentials: the run's own password file, named by passfile

- **The password goes in a file of the run's own** (`os.CreateTemp`,
  0600, the user's temporary directory, one `*:*:*:*:` line), removed when
  the tool exits — not on the command line (any user reads a process
  list) and not as `PGPASSWORD` (inherited by everything the tool starts,
  and discouraged by libpq's documentation for that reason).
- **Named by the `passfile` keyword, not `PGPASSFILE`**: the keyword beats
  a `PGPASSFILE` the user set, and is last on the connection text so it
  wins over a `passfile` in the connection string. Only an inherited
  `PGPASSWORD` beats it, so it is removed from the environment when pgMS
  has a password; with none it stays, with `~/.pgpass` and the service
  file, as pgMS's own connection read them.
- **A password in the service's entry beats the file too**, where pgMS's own
  connection takes the one typed: a run with a password reads the entry from
  a copy without it (`PGSERVICEFILE`, 0600, removed with the password file).
  The entry's other keywords stay off the command line.
- **One path for every tool** (`Client.command`): the connection is read
  back through pgmo's parser first, so a password inside a connection
  string is moved out too; `sslpassword`, which libpq reads from nothing
  but the connection text, is refused rather than shown.

## Backup dialog: gossms's dialog over pg_dump, a staging path, no prompt

- **gossms's Back Up Database, ported**: the option form and the in-place
  progress view of a Background Task (Hide keeps it running; Cancel Backup;
  Close), Validate, the generated destination regenerated only while the
  user has not set one, an existing file asked about. Dropped with BACKUP:
  the backup type, verify, checksum, copy-only, the server's filesystem.
  No Script: the run is a command, not SQL — Validate shows the
  pg_dump command line instead (no password: the run's own file holds it).
- **The destination is on this machine** (pg_dump writes where it runs):
  Browse is the local file dialog; the generated name goes in the last
  backup's folder, the home directory until one ran in the session.
- **A staging path beside the destination**, renamed over it when pg_dump
  succeeds: pg_dump truncates its `--file` before it has even connected, so
  writing the destination directly destroyed the file to be replaced on a
  failed connection, and left a half-written dump on a cancel. The staging
  file is 0600 (a dump holds the data), as pg_dump makes a directory
  format's folder 0700. A directory destination may exist only empty.
- **`--no-password` on every client tool**: with no password anywhere,
  libpq would prompt on the terminal the TUI is drawing on.
- **Progress is pg_dump's `--verbose` stderr**, one line as the task's
  message (a table count once data is being dumped), throttled to one post
  per 100 ms with the latest held back rather than dropped, so a pg_dump
  waiting on a lock shows where. No percentage: pg_dump announces no total.
  Error, detail and hint lines (with libpq's indented continuations) are the
  failure's message; warnings are listed on success.
- **Patterns are comma-separated**, a comma inside double quotes part of the
  name, each passed as its own argument: pg_dump folds and matches them
  (psql's rules), so the dialog does not. Each included one must match
  something (`--strict-names`): by default pg_dump fails only when none
  does, and a mistyped table was missing from a backup reported as done.
  Tables are not included together with schemas, which pg_dump ignores then.
- **An exclude pattern that matches nothing is asked about** (No the default),
  and a warning of `maint backup`, which may exclude tables that are only
  sometimes there (the author). pg_dump does the matching
  (`UnmatchedExcludes`): run with the patterns as included ones under
  `--strict-names`, interrupted at "reading extensions", before it locks a
  table. pgMS matching them itself could differ from the dump.

## Restore dialog: gossms's dialog over pg_restore, the target created or recreated, refusals greyed

- **gossms's Restore Database, ported**: the option form, Analyze's Backup
  Information view, the in-place progress view of a Background Task (Hide
  keeps it running; Cancel Restore; Close), Validate (the pg_restore
  command line, no password), an unedited target following the analyzed
  backup, an existing database behind retyping its first four characters.
  Dropped with RESTORE: the backup sets, file relocation, recovery state,
  point in time, tail-log backup. msdb's history is replaced by pgMS's own
  (§ Backup history).
- **The archive is on this machine** (pg_restore reads it where it runs):
  Browse is the local file dialog, and a directory-format dump is picked by
  its toc.dat, which stands for the folder. Its format is read from its
  first bytes before anything runs, so a plain SQL script is refused with
  where to run it (psql, a query window) rather than with pg_restore's
  error.
- **A missing target is created by pgMS, from template0**, after a Yes/No:
  pg_restore without `--create` needs the database to exist, and template1's
  own additions would collide with the archive's. `--create` is the way to
  keep the dumped database's name, encoding and locale: the target field is
  greyed to the archive's name, pg_restore connects to postgres (else
  template1), an existing database is refused without `--clean`, and the
  database pgMS's own connection is on is refused (it cannot be dropped);
  pgMS's idle connections to it are released first.
- **pg_restore's refusals are the form's rules**: `--if-exists` greyed
  without `--clean`; a single transaction greyed with `--create`, and for a
  pg_restore 17+ into a server before 17 (its `SET transaction_timeout`
  fails there, and a single transaction stops at it); jobs forced to 1 in a
  single transaction; jobs over a tar archive said at Start.
- **Progress is a percentage of the archive's entries**: `--verbose` lines
  announcing an entry restored (created, data loaded, a sequence set) over
  the `--list` count, capped at 99 until pg_restore exits; the latest line
  is the task's message (Backup's throttle).
- **pg_restore goes on past a failed statement**; its exit status then fails
  the restore with its first error. The one exception is the
  `transaction_timeout` error of a v17+ client on an older server, listed
  as a warning when it is the only kind.

## Backup and restore switches, and Validate's quoting

- **A plain script's switches are refused for an archive** (`--no-owner`,
  `--clean`, `--if-exists`, `--create`): pg_dump ignores them there without a
  word, and pg_restore is where they are chosen. `--no-privileges` and
  `--exclude-table-data` go with every format.
- **Contents that hold no tables need the target to have them**: data and
  post-data are refused with `--create` and for a database that does not
  exist, rather than failing in one just created. `--clean` is refused with
  data alone, as the tools do; `--disable-triggers` is for data alone, the
  one case pg_restore does not ignore it in.
- **The command line shown is quoted for the platform's shell**: POSIX, or cmd
  on Windows. Not PowerShell: no one quoting serves both once an argument
  holds a `"`, and cmd's needs no `&`.
- **The forms have no blank rows**, to keep every row on an 80×24 terminal.

## Back Up Globals: its own dialog on a server, an SQL script, passwords left out for a role that cannot read them

- **A dialog of its own on a server's menu**, not a Back Up Database
  option: globals are the cluster's, not a database's, and pg_dumpall's
  globals take none of pg_dump's format, jobs, compression or patterns.
  gossms has no counterpart (SQL Server's logins are in master, which its
  Back Up Database covers), so it is Back Up Database's dialog cut down —
  the form, Validate, the progress view, Hide / Cancel Backup / Close.
- **Always a plain SQL script**, replayed with `psql -f`: pg_dumpall writes
  no archive format. It goes through Backup's staging file, whose 0600 it
  keeps — with passwords the script holds every role's hash.
- **Passwords**: pg_dumpall reads them from pg_authid, which only a
  superuser can read. A role probed as not one has `--no-role-passwords`
  checked and greyed; unprobed, the box is the user's, and pg_dumpall's
  refusal comes back with "back up without them".
- **Progress is the step**: `--verbose` prints the queries it runs, so
  the catalog each reads names the step (roles, role settings, role
  memberships, parameter privileges, tablespaces), said once per change.

## Backup history: gossms's msdb consumers over a local file

- **A file of its own beside config.json**, `backup_history.json`, by
  gossms's `tracked.go` mechanism (an unreadable file write-protected, a
  corrupt one kept aside, unsaved records replayed under the file lock):
  history is neither profile nor setting, and a config save would rewrite
  the password file. 0600: paths and database names are the user's.
- **Successes only**, as msdb's backupset holds the sets written: the list
  is for restoring from, and a failed run has no output.
- **Found by system identifier or by address** (`BackupRecord.Of`; the
  author): a server reached by name and by IP address has one history. A
  standby or a file copy has its original's identifier and shares it, which
  survives a failover, so a backup taken at another address says which. The
  resolved host and port (`ServerConn.ClusterKey`) still match alone: a record
  older than the identifier has none, pg_upgrade gives a server a new one, and
  a role can be refused it. A different
  server set up at the same address lists the earlier one's. The user who ran
  it is a field, not part of the match.
- **gossms's three readers, ported**: View Backup History on a database
  (gossms opens a query on msdb; here a list whose Restore... opens Restore
  Database on the archive), the Restore dialog's Backup History source (a
  History button beside Browse — the form has no row for a source radio —
  listing every cluster's archives, since a dump is often restored
  elsewhere), Database Properties' Last database backup. A server's View
  Backup History is new: globals belong to no database, so nothing else
  lists them.

## Replication: read only, a database's folders, a dashboard and a topology

D4 keeps v1 read only.

- **Where each object lives in the tree**: a publication is its
  database's object, and a subscription belongs to the database it applies
  changes in (subdbid), so both are folders of a database, after Foreign
  Data Wrappers. Slots are the cluster's: the server's Replication folder,
  after Settings, holds Replication Slots (gossms hangs Replication after
  Server Objects). A slot whose WAL is lost or that was invalidated is
  dimmed; a disabled subscription is dimmed and marked "(Disabled)".
- **One Replication Dashboard per connection, the cluster's**, opened by Show Dashboard
  (SSMS's label) on any replication node: every view it reads is cluster-wide.
  gossms's Always On dashboard ported — its refresh loop, rates, pause,
  deferred readings, gestures and Tab rule — with a section per PostgreSQL
  view instead of top and bottom grids: WAL senders (time lag as the server
  measures it, byte lag as the WAL position less the replay position read
  together), replication slots (retained WAL, safe WAL size, issues worst
  first), subscription workers (with their error and, on 18, conflict
  counters). Its header is Activity Monitor's shared monitor header.
- **Drill-down is Enter between the grids**: a sender or a subscription to
  its slot, a slot to the sender holding it — the slot is what ties a
  consumer to the WAL it keeps. A slot not on this server (a subscription's
  on another publisher) or held by a non-sender says so on the status bar.
- **A publication's and a subscription's members are Properties pages**
  (gossms's read-only Publication Properties): a publication's
  General, Tables (the FOR TABLE list with column lists and row filters,
  and the TABLES IN SCHEMA schemas), Filter Rows and Published Tables (the
  server's expansion); a subscription's General and Tables (sync state).
  No child folders: the members are not catalog objects of their own.
- **Replication Topology spans connections** (Tools menu,
  `docs/replication-topology.md`): one read-only panel over the open
  connections the user chooses, which it borrows; no discovered endpoint is
  connected. Its links are inferred from matching route or slot evidence,
  and an unmatched peer stays unresolved.

## Foreign servers and user mappings nest under their wrapper

- **pgAdmin's nesting, through folders**: a wrapper holds a Foreign Servers
  folder, a server a User Mappings folder, as a table holds Columns — each
  folder lists through Details with columns and a batch Delete, and the
  object's own record lists its folder first. A server belongs to one
  wrapper, so there is no flat Foreign Servers folder of the database.
- **A user mapping has no name** (§ User mappings): its node's Name is the
  role, `""` for PUBLIC, and Table its server (both in nodeKey); the label, Details and
  dialogs say `PUBLIC` or the quoted role, the drag and the Delete dialog
  pgmo's `FOR role SERVER server`. No Rename; Delete has no CASCADE, as
  DROP USER MAPPING has none.
- **A password option is masked in Details** (`password=********`), as
  pgmo's script writes its placeholder: a secret is not put on screen.
  Options the server withholds read `(hidden)`.
- **Script As offers CREATE, DROP and DROP And CREATE** for both:
  PostgreSQL has no CREATE OR REPLACE for either.

## Index Fragmentation: pgstatindex, actions through Maintenance

After gossms's Index Properties Fragmentation page.

- **pgstatindex's leaf density and leaf fragmentation stand for
  sys.dm_db_index_physical_stats**. The recommendation is Reindex when the
  leaf density is below 50% (a B-tree is built fillfactor full, 90 by
  default: below half is mostly space a REINDEX gives back) or the leaf
  fragmentation above 30% (gossms's rebuild threshold); otherwise None.
  gossms's Reorganize has no PostgreSQL counterpart.
- **What cannot be measured is a note, not a failed page**: another
  access method, a partitioned index, pgstattuple not installed or not
  permitted. The actions stay offered.
- **The actions are Reindex, Reindex Concurrently and Analyze** (of the
  relation), run at once through `internal/maintenance` as the tree's
  cascade runs them, with progress in the page's status row
  (gossms's `asyncStatusButton`). Each is offered only while the gate
  permits it (MAINTAIN rights; ANALYZE also the database owner's).
  Unlike the cascade (§ Maintenance) there is no confirmation, on purpose,
  as gossms's page: the button is pressed beside the figures that call for
  it. Unlike gossms there is no 30 s timeout on an action: a REINDEX takes as
  long as it takes; closing the dialog cancels it.

## Command line: gossms's contract, PostgreSQL's classifier

`docs/cli.md`.

- **The contract is gossms's, unchanged**: the parser, the envelope and its
  six formats, the exit-code table (meanings reworded for PostgreSQL),
  help, `agent guide/schema`, profiles read-only, the audit log. A server
  error carries `sqlState`, `severity`, `line`, `detail`, `where` in place
  of SQL Server's number, state and procedure.
- **A function call is classified by what it can do.** PostgreSQL functions
  write, unlike T-SQL scalar functions, so a `SELECT` is `read` only when
  every function it calls is a `pg_catalog` built-in with no volatile
  overload (generated from the lab, pg15–pg18), or a volatile built-in
  listed as reading. The user's own functions, extensions' and unlisted
  volatile built-ins are `write`; `pg_terminate_backend` and its kind, and
  pg_cron's (§ Command line: the job group), `admin`. Fail closed, as gossms's
  procedure allow-list.
- **The call scan lists where a call cannot be, not where it can**: a position
  nobody thought of is a call, so an omission costs a false `write`, never an
  admin call taken for `read`. `callPlaces` (`safety/calls_test.go`) has a
  statement per position; `TestLiveCallPlaces` has the servers parse them.
- **`standard_conforming_strings` off is `write` with `dynamic-sql`, not
  `admin`**: like DO, it is SQL the classifier cannot see, not
  administration.
- **A read run is read-only on the server**:
  `default_transaction_read_only=on` as a startup parameter
  (`db.RoleCLIRead`), not a `SET`, which `RESET ALL` would undo. It follows
  the *allowed* class, not the script's: `--allow write` is how a write the
  classifier cannot see is run on purpose. The whole connection has it.
  `target_session_attrs` `read-write`/`read-only` test this very setting (one
  would refuse every server, the other take any), so they become
  `primary`/`standby` for such a run.
- **Utility statements:** VACUUM, ANALYZE, CLUSTER, REINDEX, TRUNCATE,
  REFRESH are `ddl` (gossms's UPDATE STATISTICS and TRUNCATE TABLE);
  extensions, roles, databases, tablespaces, replication, foreign servers,
  GRANT/REVOKE, CHECKPOINT, COPY to or from a server file or program are
  `admin`; DO and CALL are `write` with their bodies unseen; EXPLAIN
  without ANALYZE and PREPARE run nothing (`read`); EXECUTE takes the class
  of the statement the script prepared. BEGIN/COMMIT are `write`, as
  gossms's BEGIN TRAN.
- **`--transaction` wraps in BEGIN … ROLLBACK/COMMIT**, DDL included
  (PostgreSQL's is transactional); a script that controls transactions, or
  holds a statement PostgreSQL refuses in a block, is refused under it.
- **Ad hoc needs `--server` or `--service`**: libpq's fallbacks alone would
  connect an agent to whatever answers on PGHOST or the local socket. A
  missing password is not refused before dialling (peer, trust, cert and
  `.pgpass` need none on the command line).
- **Dropped from gossms:** `--continue-on-error` (pgms stops at the first
  error, § Query execution), `--statistics` (no STATISTICS IO/TIME).

## Command line: query parse and plans

gossms's `query parse` and `plan` group (`docs/cli.md` § Checking
SQL, § Execution plans).

- **`query parse` is the protocol's Parse message** (`query.Session.Parse`,
  pgconn's `Prepare` on the unnamed statement), each statement on its own,
  every one checked. PostgreSQL has no `SET PARSEONLY`; `PREPARE` takes
  only SELECT and DML, the Parse message any statement. What it checks
  differs from gossms's: a planned statement's names and types are
  resolved too (a missing table is an error), a utility statement's syntax
  only. A missing object's error gets a hint that nothing ran.
- **The plans are the query window's** (§ Query window plans):
  `ExplainEstimated` and `WithActualPlan` on the command's session, rolled
  back as there. So `plan actual` undoes the writes it measures, where
  gossms's keeps them unless `--transaction rollback`; it still applies `--allow` as `query run` does (a trigger or function can
  act outside the transaction), and the statements it does not explain run
  and keep their effect. Both share `query run`'s `runScript`, as in
  gossms.
- **`--plan-format` is summary, tree, json, text**: json is gossms's xml
  (the document the plan viewer saves; `--plan-file` writes it), text is
  `EXPLAIN`'s text format, which agents read well. No `missing_indexes`
  set: PostgreSQL's planner suggests none (`--suggest-indexes` is pgMS's own,
  § Index suggestions). Operator columns are
  PostgreSQL's (`loops`, `own_ms`, `total_ms`, `label`); the ranking and
  warnings are the plan viewer's (`internal/explain`).
- **`plan estimated` takes `--param`**: gossms dropped it because SQL
  Server plans `sp_executesql` as the EXEC alone; PostgreSQL's EXPLAIN binds
  parameters and plans for their values.
- **No `plan cached`**: PostgreSQL keeps no plan readable by a handle, and
  pg_stat_statements stores none.

## Command line: the server group

gossms's `server info` and `server config list/get` (`docs/cli.md` §
Server).

- **`server config` is `pg_settings`**, gossms's `sp_configure`. Its
  values are the session's, as the Server Settings sheet's; `default` is
  `boot_val`. gossms's aliases and CPU/memory context are dropped:
  PostgreSQL's names are already short, and its memory figures are
  parameters of the same list.
- **`--non-default` goes by `source`**, not by value against `boot_val`:
  it keeps what a file, the command line, a database, a role or a session
  set, and leaves out `default`, `override` (computed by the server:
  `wal_buffers`) and `client` (the connection's own `application_name`,
  `client_encoding`), which are not the server's configuration. A file
  line that restates the default is still listed: someone set it.
- **Uptime is on the server's clock**: pgmo's `ServerInfo.ReadTime`
  (`statement_timestamp()`) less `StartTime`, as gossms's
  is measured by SQL Server's own clock.
- **`missing_permissions`** names `pg_read_all_settings` for the paths and the
  superuser-only parameters. A need is missing only when the capabilities were
  probed and the server defines the role; a superuser holds every predefined
  role.
- **No `server memory`, no `server volumes`**: SQL Server's DMVs have no
  PostgreSQL counterpart a role can read through SQL.

## Command line: server log

gossms's `server log` over pgmo's server log reader (`docs/cli.md`
§ Server log), sharing the Server Log viewer's choices (§ Server Log
viewer).

- **Read and filtered as the viewer does** (§ Server Log viewer), a file cut
  short said as a warning. So `--search` is not capped at two strings
  (every one given must match, as gossms's two), and it looks where the
  viewer's Filter looks.
- **`--log-format` takes `--agent`'s place**: the collector writes the same
  entries once per format, so the choice is the files, not a log. The default
  is pgmo's `ServerLog.PreferredFormat` (csvlog, jsonlog, stderr: the richest
  written now), which the viewer uses too. `--archive n` is the format's n-th
  file, the one written now 0.
- **Times carry their zone**: the log writes log_timezone's, so an entry's
  time shows with its offset (gossms's had none to show), and `--since`
  without a zone is read in log_timezone; with one (`Z`, `+01:00`), as
  given. A zoneless `--since` when this system lacks log_timezone's zone
  data is refused rather than guessed.
- **More columns than gossms's three**: SQLSTATE, role, database,
  application, detail, hint, context and statement are what an agent
  needs to act on an error; csvlog and jsonlog carry them.
- **Collector off is `UNSUPPORTED`** (exit 11), pgmo's `Available`
  message naming the fix; the access checks are said before reading
  (`PERMISSION_DENIED`), as the viewer says them.
- **`missing_permissions` includes `pg_monitor`** for listing the directory;
  the EXECUTE grants reading also needs are not probed by `agent context`,
  and its effect text says so.

## Command line: the db read group

gossms's `db list`, `db info`, `db space` and `db table-sizes`
(`docs/cli.md` § Databases).

- **`--include-templates` replaces `--include-system`**: PostgreSQL has no
  system databases; the templates (`datistemplate`) are what a listing of
  the user's databases leaves out. `--state` is dropped: a database has
  none. What it has instead — `allow_connections`, `invalid`,
  `can_connect` — are columns.
- **Readable means connectable.** gossms's `ONLINE` and user-access checks
  become ALLOW_CONNECTIONS, invalid and CONNECT
  (`Server.DatabasePrivileges`), since every read inside a database
  connects to it. A named database nobody can connect to is `NOT_FOUND`
  (gossms's not-`ONLINE`), a missing CONNECT `PERMISSION_DENIED`.
- **`db space` is pgmo's `SpaceByKind`**: total, tables, indexes, TOAST,
  other — PostgreSQL's split, not `sp_spaceused`'s reserved/unused, which
  have no counterpart (a relation's files hold no unallocated extents).
- **`db table-sizes` ranks on `pg_total_relation_size`** and reports the
  planner's `reltuples` as `rows`, NULL before the first ANALYZE: a count
  would scan every table. pgmo's `TableSizeRow.RowEstimate`, read in the same
  round trip.
- **Not ported:** `db files` (no files a database lists; a tablespace is a
  directory) and `db log-usage` (the WAL is the cluster's).

## Command line: the object read group

gossms's `object list`, `object search`, `object describe` and
`object definition` (`docs/cli.md` § Objects).

- **`--in definition` is pgmo's `SearchDefinitions`** (§ Dependencies).
- **Overloads by argument types, triggers by table.** A schema holds many
  routines of one name and triggers are named per table, so a name alone
  is often ambiguous where gossms's never is. `name(int, text)` resolves
  each type on the server (pgmo `Database.TypeOIDs`, `to_regtype`: the
  SQL aliases, an unqualified user type on the search_path, as `DROP
  FUNCTION` resolves it); `trigger ON [schema.]table` is `DROP TRIGGER`'s
  spelling. `pg_identify_object`'s identity, which `object list` prints,
  parses back as either form. `--type` covers the rest (a range type and
  its constructor functions share a name).
- **Three parts are database.schema.name** only for the connection's
  database, as gossms; PostgreSQL refuses any other database in a name
  too. A three-part trigger table (`trg ON db.schema.table`) likewise.
- **The kinds are the schema's Object Explorer folders**, read through one
  pgmo `Search` (one round trip, extension membership and system origin
  included), plus `schema` from `Schemas`. `synonym` has no counterpart;
  `materialized_view`, `foreign_table`, `aggregate`, `domain` are
  PostgreSQL's. The kind words use `_` for pgmo's spaces, as gossms's
  `system_table`.
- **Name lookups include the system schemas** (`object describe pg_class`
  works, as `\d pg_class`); listings and searches leave them out unless
  `--include-system`, as gossms's `--include-system`.
- **`object definition` is the server's rendering**: a view is stored
  parsed, so `pg_get_viewdef` is all there is; a routine's is
  `pg_get_functiondef`'s `CREATE OR REPLACE`, a trigger's
  `pg_get_triggerdef`. Aggregates, sequences, types and the rest are
  refused (gossms refuses tables alike): `script object` is their command.
- **No hidden-definition warnings**: PostgreSQL shows every role every
  catalog row and definition, unlike SQL Server's metadata visibility.
  gossms's `created`/`modified` have no counterpart.
- **`object search --in column` is pgmo's `SearchColumns`**, the
  column criteria folded as a name filter's and the relation filtered by
  an `ObjectFilter`, gosmo's `SearchColumns` in pgmo's filter idiom.

## Command line: object dependencies, indexes and stats

gossms's `object dependencies`, `object indexes` and `object stats`
(`docs/cli.md` § Objects).

- **Dependencies are folded as § Dependencies says**, the piece an edge is
  recorded on given as `part`/`via_part`. One row per edge (a view reading
  three columns is three), as gosmo's. gossms's
  `schema_bound`/`caller_dependent` have no counterpart; `kind` (`normal`,
  `auto`, `owner`, …) says how the edge binds instead. Roles and tablespaces
  are listed but never followed: the database's reads refuse a shared object,
  and a role's dependents are the cluster's. No hidden-definition warning:
  every role reads `pg_depend` whole.
- **Index usage is `pg_stat_all_indexes`, any role's.** gossms's seeks,
  scans, lookups and updates are one `idx_scan` here, with
  `idx_tup_read`/`idx_tup_fetch`; `last_scan` exists from 16 only (NULL
  before, not an error). No heap row: PostgreSQL has no heap index. A
  `size_<unit>` column (pgmo's `IndexSizes`, `--unit` as the db commands)
  is pgms's addition: it is cheap here, and the first question about an
  index.
- **`--fragmentation` is a flag over `pgstatindex`.** gossms's enum picks
  `sys.dm_db_index_physical_stats`'s scan mode; `pgstatindex` has one, a
  full read of a B-tree, so the option keeps its name and loses the
  values. It reports leaf density and leaf fragmentation (gossms's page
  fullness and fragmentation) with leaf and deleted pages; other access
  methods are NULL. Missing `pgstattuple` is `UNSUPPORTED` and a missing
  privilege `PERMISSION_DENIED`, each hinted — the command fails, as
  gossms's does on its DMF: the flag was asked for. pgmo's
  `ProbedPredefinedRoles` holds `pg_stat_scan_tables` so `agent context`
  can name it in `missing_permissions`.
- **Statistics are per column, plus the extended objects.** SQL Server's
  statistics objects are per index or column set with one histogram each;
  PostgreSQL keeps `pg_stats` per column and `CREATE STATISTICS` objects
  for column combinations. So `object stats` has two sets — `columns`
  (pgmo's `ColumnStatistics`) and `statistics` (`StatisticsObjects`
  with `ExtendedStatistics`) — and the table's last (auto)analyze
  and modification count go to the record (`pg_stat_all_tables`), where
  gossms has them per statistic. Values print at `real` precision
  (pgmo reads them as `float32`): `-0.15`, not `-0.15000000596046448`.
- **Hidden reads apart from never analyzed.** `pg_stats` and
  `pg_stats_ext` silently drop what the role may not read; pgmo starts
  from the catalog and reports `Visible` with the view's own test, so
  each NULL row is warned with its cause, as gossms's "no properties"
  warning — which cannot tell the two apart.

## Command line: script object and script db

gossms's `script` group (`docs/cli.md` § Scripting).

- **One table with the TUI.** `script object` maps the `object` commands'
  kinds onto `internal/scripting`'s families and offers each family's
  verbs as `--as` values, so the command line and Script As cannot
  disagree on what is scripted. PostgreSQL's maintenance verbs (`refresh`,
  `vacuum`, `analyze`, `reindex`) are `--as` values too: Script As offers
  them, and they are text here as there. `cluster` is an index's verb, and
  no index is named alone, so it is not offered.
- **A system object is scripted as its template, not refused** as gossms
  does: Script As's rule (§ Script As, `scripting.OfferedVerbs`).
- **The routine's overload by OID.** The object argument resolves to one
  OID (`f(int)` picks it); its `ArgumentTypes` become `Target.Args`, never
  nil, so a zero-argument overload beside others is scripted rather than
  refused by pgmo as ambiguous.
- **No USE, and `--objects` on any database.** The script carries no
  database context (§ Script As), where gossms prefixes `USE`; the
  envelope's `database` says where it was read. `script db --objects`
  reads the named database through pgmo's per-database pool, as the TUI's
  Generate Scripts does, rather than requiring `-d`.
- **No scriptError.** gossms's hints were for VIEW DEFINITION and
  encrypted modules; neither exists here (every role reads the catalog
  pgmo scripts from), so `readError`'s mapping stands.

## Command line: data top, sample, profile, count and export

gossms's `data` group but `data import` (`docs/cli.md` § Data).

- **The server says what a column's profile gets.** gossms keyed the
  aggregates on a list of SQL Server's types. PostgreSQL's differ by version
  (`min(bytea)` and `min(record)` are 18's), uuid has no `min`, boolean's are
  `bool_and`/`bool_or`, and an extension's type brings its own; a list would
  be wrong somewhere. So each aggregate is prepared on the session first
  (`Session.Parse`: no row read) and kept where the server accepts it, `42883`
  meaning it does not. Up to five prepares per column, once per call. gossms's
  (max) rule — no distinct or min/max on a LOB — has no counterpart: `text` is
  every string's type here.
- **Nulls are `count(*) - count(c)`**, not `c IS NULL`, which is also true
  of a composite whose fields are all NULL.
- **LIMIT, random(), reltuples.** TOP is `LIMIT` after the ORDER BY, as the
  TUI's Select Top 1000 Rows; NEWID() is `random()`; partition statistics
  are the planner's `reltuples`, NULL with a warning before the first
  VACUUM/ANALYZE (gossms's count never had none). A foreign table has no
  estimate pgmo reads, so `--approximate` refuses it with the view.
- **Every relation kind, system catalogs included.** gossms refused a
  synonym and SQL Server's system tables; PostgreSQL's catalogs are plain
  tables a SELECT reads, so `data top pg_catalog.pg_class` works as in the
  TUI. Another kind is exit 2 naming it, found by a second, kind-free
  resolution only after the first failed (`resolveObjectOf`).
- **The record says `sql`**, not `tsql`; a profile's statements are joined
  with `;` where gossms put GO.

## Command line: monitor sessions, blocking, waits and top-queries

gossms's `monitor` group but `kill` (`docs/cli.md` § Monitoring).

- **No permission refusal.** gossms asked for VIEW SERVER STATE first
  because without it the DMVs hid the other sessions and an empty list read
  as "nothing running". PostgreSQL keeps another role's rows and withholds
  their details, so the rows stay, `details_hidden` marks them, and a
  warning counts them; `pg_read_all_stats` joins `agent context`'s list.
- **Ages against the server's clock.** pgmo's `Session.SampledAt` is
  `statement_timestamp()`, so `xact_ms`/`query_ms` never mix the client's
  clock with the server's.
- **Blocking lists each process once.** PostgreSQL's waits are a graph
  (the holders and the queue ahead): pgmo's `BlockingTree` places each
  process once, under the blocker nearest a head, the lowest PID of several,
  for the CLI and the TUI's Blocking tab alike (repeating a waiter under each
  blocker is 2^(n-1) nodes for n sessions queued on one lock).
  `blocked_by` lists every blocker.
- **Waits are sampled** (§ Activity collection), so `--interval`
  means "sample once a second for n seconds", not gossms's "difference two
  reads"; the count is `internal/activity`'s (`CountWaits`, exported for
  it), so the CLI and the Waits chart agree. Categories are the server's
  `wait_event_type` names, not `activity.WaitCategory`, whose Other would
  swallow Activity under `--all`.
- **`--role` and `--application`** are gossms's `--login` and `--program`,
  in PostgreSQL's words.
- **`top-queries` is pg_stat_statements'** `Top` with the TUI's orders as
  `--by`; gossms's `--avg` is `mean-time` alone (pgmo ranks no other mean),
  `--plan-database` is `--statement-database`. Missing extension or module
  is pgmo's `ErrUnsupported`, exit 11.
- **Not ported:** `querystore` (no Query Store), `deadlocks` (only in the
  server log: `server log --search deadlock`). `kill` is a writing command (§
  Command line: the write gate).

## Command line: security roles list, role-members and permissions

gossms's `security` reads (`docs/cli.md` § Security).

- **One `roles list`.** PostgreSQL has one principal, the cluster's role,
  as the TUI's one Role Properties already settled. gossms's `logins
  list` and `roles list --scope server` would both list pg_roles, and
  `users list` has nothing to list, so they are one `roles list` with
  `--type login|group|predefined` (the TUI's Login Roles, Group Roles and
  System Roles folders). Predefined roles are system objects
  (`--include-system`, as `object list`); gossms listed its fixed roles
  always, but PostgreSQL's dozen pg_* roles are noise in most answers.
- **`--scope` is where privileges are read**: `database` (the
  connection's, default), `server` (shared objects), `all` (both, in
  every database pg_shdepend names the role — the TUI's Privileges page's
  walk). `role-members` has no `--scope`: a role is the cluster's.
- **Explicit means granted to the role.** pgmo's `RolePrivileges` (and the
  TUI page) lists grants made by the role too, and policies naming it;
  `security permissions` answers gossms's question — the principal's own
  entries — so it keeps the grantee rows only. An owner's grants to others
  would otherwise drown them.
- **`--effective` asks the server, impersonating nothing.** gossms ran
  `fn_my_permissions` under EXECUTE AS, needing IMPERSONATE and refusing
  roles. PostgreSQL's `has_*_privilege` and `pg_has_role` take any role and
  need no privilege, so it is pgmo's `Database.EffectivePrivileges` and
  `Server.EffectivePrivileges`. The database form adds the schemas (USAGE,
  CREATE): CREATE on a schema is PostgreSQL's CREATE TABLE, which gossms's
  database-level list carried. Not per table: has_table_privilege over every
  relation is an object listing, and `--effective --scope all` would mean a
  connection per database for little more than `--scope server`'s CONNECT
  rows, so it is a usage error.

## Command line: what the writing commands share

- **`--confirm` only where something is lost or ended** that no other command
  puts back: `monitor kill`, `db drop`, `job delete`, `data import
  --truncate-first`, `maint restore` into an existing database, `maint backup
  --init` over an existing file. A setting, a grant or a maintenance run asks
  for none.
- **`missing_permissions` lists the needs known without naming an object**: a
  predefined role, a role attribute, the target database's. A need on the one
  object named, such as ownership, MAINTAIN, a grant option or ALTER SYSTEM on
  a parameter, has no row: the server's refusal names it.

## Command line: the write gate, monitor kill and role membership

`docs/cli.md` § Writing commands.

- **gossms's `write.go` as is**: gate before connecting, `applyWrite` over
  pgmo's `WithScript`. The dry run's field is `sql`, not `tsql`. gossms's
  `gateClass` (a class that depends on options) serves `data import`.
- **`monitor kill` terminates; `--cancel` cancels.** KILL has one form,
  PostgreSQL two signals. It is sent without the server's own wait, whose
  false means "not a session" or "still exiting" alike; the CLI watches the
  pid instead, for the TUI's 5 s.
- **Client sessions only.** The server would signal an autovacuum worker or
  a WAL sender; gossms refuses system sessions, and `query run --allow
  admin` remains for the deliberate case. The TUI differs on purpose: its
  tabs signal whatever the gate allows, autovacuum workers included, a person
  having read the row first.
- **No permission refusal before the signal**, unlike gossms's VIEW SERVER
  STATE check: another role's session is still listed without
  `pg_read_all_stats`, so an absent pid really is gone.
- **Role membership has no `--scope`** (one kind of role) and gains the
  grant's own options, `--granted-by` above all: from 16 a superuser's
  REVOKE takes back the bootstrap superuser's grant alone, and succeeds
  with a mere warning when the grant is another's.

## Command line: security grant and revoke

gossms's `security grant/deny/revoke` (`docs/cli.md` § Security).

- **`--on` keeps gossms's `CLASS::name`**, with GRANT's own class words. An
  object may share its name with a function here, so the kinds are classes
  too; `SERVER` has no counterpart, and `DATABASE::` takes any database, the
  ACL being a shared catalog's.
- **One statement for several privileges**, where gossms sends one each and
  may stop half-way.
- **No refusal of an ineffective REVOKE, a warning instead**: PostgreSQL
  succeeds silently when the privilege comes from PUBLIC (every function's
  EXECUTE), from the whole table, or from another grantor.

## Component adoption: what stays in the host

gossms's settled calls:

- **Connect, Back Up and Restore keep their own mouse handling** where the
  dialog is more than one `Form`.
- **Expanding or collapsing a group row stays the host's rebuild.**
- **No App-level `layout.Shell` router.**

## Tabs in the editor: expanded in code, kept in data

gossms's rule, over tuikit's `Editor.SetTabExpansion` (the author).

- **`sqledit.TabData` says which tabs are data**: string literals, dollar
  quotes and quoted identifiers. Elsewhere in SQL, comments included, a tab
  becomes spaces on load, paste, Replace and completion.
- **COPY … FROM STDIN's rows are data too** (pgms-only), up to `\.`, as psql
  reads them; also after `\copy`. `TabData` keeps its own line states: a lone
  quote in a row opens no literal. A meta-command's line ends it, a quote it
  left open included (`\echo don't`), and a statement `\g` or `\gset` sends.
- **A routine's body keeps its tabs**, code or not: it is a string the server
  stores as written, and in PL/Python a tab is syntax.
- **An editor without SQL keeps every tab**: JSON, XML, comments, a new
  routine's body, Results To Text. A kept tab is drawn as a fixed indent width
  of blanks, not to a tab stop. The Tab key types spaces.

## Command line: server config set and reset

`docs/cli.md` § Server.

- **ALTER SYSTEM and a reload, as the Settings page**, the reload always: a
  value left in the file unapplied is what nobody expects of `set`. Except for
  a role that may not reload (ALTER SYSTEM granted on a parameter does not
  carry it): both write, send no reload and say the value waits.
- **Checks from `pg_settings` come before the first write**; values are left
  to the server, which checks type and range. The statements are not atomic,
  so a refused value leaves the earlier ones, reloaded and reported.
- **No `--accept-risk`.** gossms's blocks are memory and CPU figures the
  server takes and suffers from; here the range check covers them, and the
  one value that stops a start (`shared_preload_libraries`) is warned about.
- **No `RESET ALL`.**

## Command line: maint vacuum, update-stats and index-rebuild

`docs/cli.md` § Maintenance.

- **gossms's names where it has the command** (`update-stats` is ANALYZE,
  `index-rebuild` REINDEX); `vacuum` is new, PostgreSQL's own.
- **`internal/maintenance` runs them**, as the TUI, for its session and its
  notices; `--dry-run` collects the same pgmo statement.
- **A skipped relation is a warning, not exit 9**: the server reports success,
  and its message is in the server's language, not to be matched.
- **`--concurrently` for `--online`**; no `--reorganize`, `--maxdop`,
  `--fill-factor` or sampling options: PostgreSQL has no counterpart here.

## Command line: maint backup, backup-history and restore

`docs/cli.md` § Maintenance.

- **`pg_dump`/`pg_restore` through `internal/dump`**, on the client: paths are
  local, so no server default directory, URL, credential or checksum option.
- **gossms's `--to`, `--init`, `--confirm`, `--last`, `--since`, `--top`,
  `--all`**; `--from` for RESTORE's device. An existing file is refused
  rather than appended to: a dump file holds one backup.
- **History is the TUI's `backup_history.json`**, kept by cluster; the
  command line records its backups there.
- **A missing database is created**, since the caller named it; an existing
  one takes `--confirm` whatever the switches (§ Command line: what the
  writing commands share).

## Command line: data import

`docs/cli.md` § Data.

- **gossms's command and file readers over `COPY`** (pgmo `CopyFrom`).
- **No cell parsers.** Values go as text and the server parses them; it
  names the row and column, mapped back to the file's line. So `--dry-run`
  checks the file's shape, not its values: the only server-side check is a
  load, whose triggers and sequences a rollback does not wholly undo.
- **`--truncate-first` is one transaction with the load**, unlike gossms's:
  TRUNCATE is transactional, so a failed load keeps the rows. Still `ddl`
  with `--confirm`. No CASCADE; identities are not restarted.
- **No `--no-check-constraints`, `--fire-triggers`, `--tablock`**: COPY
  always checks and fires, and locks as an INSERT does.
- **A warning, not a `setval`, for identity values**: moving a sequence is a
  second change the command was not asked for.
- **A `.jsonl` `null` is SQL NULL** in a json column too: the export writes
  both alike.

## Command line: db set, create and drop

`docs/cli.md` § Databases.

- **`db set` takes what Database Properties writes**: five `--option` keys,
  and `--parameter`/`--reset` for ALTER DATABASE … SET, PostgreSQL's
  counterpart of gossms's scoped configurations. No rename (the dialogs'
  own action).
- **No `--rollback-immediate`**: ALTER DATABASE ends no sessions.
- **`db drop --close-connections` is `WITH (FORCE)`**; a template is refused
  rather than cleared, and there is no last-backup warning: the
  server records none, and pgMS's history holds only the backups pgMS ran on
  this machine, so it cannot say a database has none.
- **`db create` takes New Database's options** bar strategy, ALLOW_CONNECTIONS
  and IS_TEMPLATE (`db set` has the last two).

## Command line: maint checkdb and index-fragmentation

`docs/cli.md` § Corruption and fragmentation.

- **A loop over pgmo's `StorageRelations`**, as `pg_amcheck`: PostgreSQL has
  no whole-database statement for either, and one relation's error must not
  lose the others' answers. `pg_amcheck` itself is not run: its report is
  text, and it is one more client program to find.
- **`checkdb` keeps gossms's class, `admin`**, though it changes nothing: it
  reads the whole database, for hours on a large one. Corruption stays exit
  0; `PARTIAL` is for what could not be checked.
- **`pg_amcheck`'s option names** for what CHECKDB has no counterpart of;
  gossms's `--no-index`. No `--physical-only`, `--data-purity`, `--maxdop`.
- **The connection's database, no `<database>` argument** (gossms has one):
  as `maint vacuum` beside it.
- **`--min-percent` filters the list; the advice is the verdict.** The filter
  compares the worse of fragmentation and free leaf space, default 30 for
  gossms's 10: a new B-tree is 10% free by its fillfactor. The advice is
  `maintenance.ReindexAdvice`, Index Properties' own (density below 50% or
  fragmentation above 30%), so an index 40% free is listed with no
  suggestion, on purpose. No `--mode` (`pgstatindex` has one scan) and no
  `reorganize`.

## Command line: the job group

`docs/cli.md` § Jobs.

- **No `job start`**: pg_cron has no call that runs a job now, and running its
  command in the CLI's own session would be another role, another session and
  no recorded run. `query run` does that openly.
- **`job stop` cancels the run's process** (`pg_cancel_backend`; the run is
  recorded failed). It is its own command, since `monitor kill` refuses
  pg_cron's background workers as server processes. The pid is signalled only
  while its session is the run's database and user.
- **`create`, `set` and `delete` are additions to gossms's group**: the TUI has
  them, and a pg_cron job is small enough to give as options.
- **`admin`**, gossms's class for the group, and `query run`'s for any call in
  schema `cron`, so a `write` limit cannot schedule by that route. Unqualified,
  through `search_path`, it reads as a user function (`write`).
- **A whole number is always a job id**, and `create` refuses such a name;
  `create` also refuses the replacement pg_cron would make, as New Job does.
- **Zoneless times are UTC**, as printed; gossms's server local time is msdb's.

## Command line: wide grants and backup-globals

`docs/cli.md` § Security, § Maintenance, § Agent context.

- **Wide grants are `--on` classes**, not commands or switches: `PARAMETER::`,
  `LARGE OBJECT::`, `'ALL TABLES IN SCHEMA::s'`, `'DEFAULT TABLES IN
  SCHEMA::s'`, the words GRANT and ALTER DEFAULT PRIVILEGES use. `--for-role`
  is the one option added.
- **`ALL … IN SCHEMA` reads every object before and after**, so that a grant
  the server skipped is named; its columns' own grants are left out (a read
  per table).
- **Default privileges with no entry read as the server's own default**
  (`acldefault`): without it, revoking EXECUTE from PUBLIC would look like a
  change of nothing.
- **`maint backup-globals` is a command of its own**: `maint backup` takes a
  database. No `--init`: there is no database name to confirm.
- **`--target-database` answers for ownership and CONNECT only**; whether a
  dump may read every table is not probed.

## PostgreSQL 19: compatibility

- **Wait types `BufferPin` (15–18) and `Buffer` (19) are one class**, "Buffer",
  in the TUI and the CLI's `category`: 19 renamed the type and added the
  buffer-lock events to it.
- **Rewrite progress reads `pg_stat_progress_repack` on 19.** The old
  `pg_stat_progress_cluster` is still there but labels a REPACK as CLUSTER or
  VACUUM FULL.
- **`REPACK` is `ddl`, `WAIT FOR LSN` is `read`** to the CLI classifier: the
  latter returns a row and changes nothing.
- **Autocommit off sends no BEGIN before** a `REPACK` without a table or with
  `ANALYZE` or `CONCURRENTLY`: the server refuses those in a transaction block.
- **`oid8` is a number**, as `oid` is, in the grid and in exports.
- **Backing up a 19 server needs `pg_dump` 19**; nothing is bundled.

## PostgreSQL 19: new features

All hidden before 19.

- **Repack sits beside Vacuum Full and Cluster**, which stay. "Repack
  Concurrently" is greyed, saying why, on what the server refuses: no identity
  index (primary key or replica identity), REPLICA IDENTITY FULL or NOTHING,
  unlogged, partitioned, a materialized view, a table access method other than
  heap. A table with an invalid index is left to the server's error.
- **A database-wide Repack has no Analyze or Concurrently**: the server refuses
  both without a table.
- **Lock Stats and Recovery are Activity Monitor tabs of their own**, read on
  show and on R, not dashboard panels: both are cumulative or slow-moving, and
  neither names a process. Recovery stays on a primary, saying it is one. A role
  without `pg_read_all_stats` gets no `pg_stat_recovery` row, so its fields are
  NULL, never "f" or 0.
- **The table pane's Autovacuum Priority is the server's own score** and what it
  says is due. A score above 1 with nothing due is a table autovacuum is off for.
- **Actual plans always ask for `IO`** on 19: it costs nothing the
  `BUFFERS` count does not, and Node Properties shows every key EXPLAIN reports.
- **New settings need no list**: completion and Server Properties read
  `pg_settings`.

## Find Object

Tools > Find Object... (`Ctrl+P`), pgMS's own: gossms has none.

- **Enter is one rule**: hits that do not answer the form yet are searched for,
  hits that do are acted on. Names and columns also search 250 ms after the last
  key; definitions on Enter alone, since the server renders each view.
- **On a definition hit Enter opens the definition**, the first match in its body
  selected and set as the editor's search (F3); in the other modes it shows the
  object in Object Explorer. Every action is on every hit's context menu.
- **All hits are read, ranked here, and the first 1000 shown**, the full count
  said. A limit on the server would cut before the ranking and lose an exact
  match. Substring matching only, no fuzzy.
- **A name may be qualified**: `schema.name`, or for a column `table.column`
  and `schema.table.column`. What is before a dot is matched exactly, as SQL
  reads it, and the last part as a substring; `app.` lists the schema. A name
  holding a dot is typed in double quotes. `object search` reads it the same
  way (`internal/objsearch`).
- **One kind or all**, a dropdown rather than ticks; a definition has only the
  kinds that have one.
- **A column's Script As and Properties are its relation's.**
- **One database at a time**: PostgreSQL binds a connection to one, so "all"
  would open a pool per database.
- **A filter is never lifted to show a hit**: the status line names it and its
  folder is selected, for Remove Filter.

## Health Report

pgMS's own: gossms has none. `internal/health`, for the panel and
`maint health` alike.

- **Not checked is a result of its own**, listed after the findings and counted
  in the summary: a refused privilege, an older server, a standby, a time limit.
  A check that saw only part and found nothing is not checked either.
- **The server decides what a role may run**: a check is tried and the refusal
  worded, not gated by a probe.
- **No finding rests on an estimate of bloat.** Bloat is measured with
  `pgstattuple_approx`, on request, since it reads the table.
- **Autovacuum is overdue at twice its threshold**, the table's own: a table is
  past it once before every vacuum. With autovacuum off for the table, at once.
  Age is overdue at 1.5 times `autovacuum_freeze_max_age` for the same reason,
  and critical at `vacuum_failsafe_age`'s default.
- **Duplicate means the same index**: columns, included ones, operator classes,
  collations, order, expressions, predicate. An index that is a prefix of
  another is not reported: dropping it can slow the queries that fit it. A
  unique index goes only where the one kept is as strict.
- **Unused indexes under 1 MB are left out**, and a warning only from 100 MB
  with a week or more of statistics: small ones cost little, and the counts of
  standbys and the age of an index are not known.
- **A partitioned table's index or key is reported once, on the parent**, its
  partitions' figures added up; what is attached cannot be dropped by itself.
- **The panel runs nothing.** A fix opens as text in a query window under what
  it is for; a choice the user has to make (columns of a key, which way to end a
  prepared transaction) stays in comments. No script for a password: the report's
  fix scripts write no `PASSWORD` clause.
- **A run stopped or failed never replaces a whole report.**
- **Thresholds are not options** (`health.DefaultLimits`) until someone needs
  one changed.

## What-If Index

pgMS's own: gossms has none. `query.Session.ExplainWhatIf`, for the
Query menu, the plan menu and `plan estimated` alike.

- **Any `ANALYZE` option turns HypoPG off, `ANALYZE false` included**: it looks
  for the word, not its value. So pgmo sends `ANALYZE` only when on.
- **Estimated plans only.** `EXPLAIN ANALYZE` ignores a hypothetical index, so
  the dialog says so and there is no actual form.
- **The plan before is the session as it is**, the user's own hypothetical and
  hidden indexes included; only what pgMS adds differs between the two.
- **A partitioned index is hidden through its partitions'**: hiding the parent
  alone changes no plan. A hypothetical index on a partitioned table reaches
  every partition, but its size gets no figure: HypoPG's is far too small there.
- **An EXECUTE is planned with `force_custom_plan`**, for both plans: HypoPG does
  not reach a generic plan the session has cached.
- **HypoPG's functions, not its views**: the views are not granted to PUBLIC. A
  role needs USAGE on the extension's schema and SELECT on the whole table.
- **A definition that is not `CREATE INDEX` is refused here**: HypoPG only warns
  and goes on. Access methods and columns are left to HypoPG's own errors.
- **The draft from a plan node is a starting point**, not advice: the scanned
  table and the columns of its conditions, those compared with `=` first; with no
  condition, the join columns. The schema is the one the statement writes, since
  `EXPLAIN` names none. It plans the node's statement, not the editor's text.
- **The index used is matched by the name the plan gives**, so a hidden index
  that shares its name with one in another schema can read as used.
- **CLI: the plan answered is the one with the indexes**, after the sets
  `cost_comparison` and `whatif_indexes`; `--plan-file` writes that one.

## Index suggestions

pgMS's own. `internal/indexadvice` proposes from the plan and the
catalog, `query.Session.SuggestIndexes` tests with HypoPG; for Query > Suggest
Indexes, the plan menu and `plan estimated --suggest-indexes`.

- **One statement at a time.** An advisor over `pg_stat_statements` is out of
  scope.
- **Reported only if used and 20% cheaper** (`Margin`), each further index
  against what the ones before it left; at most three rounds. One that a later
  one makes unused is dropped.
- **Never a column unique by itself**: `(id, placed_at)` beside the primary key
  won on cost alone.
- **Within 10% of the lowest cost the narrowest wins** (`NearTie`), then one that
  extends an existing index.
- **The sides of an `OR` are one candidate**: neither index is used alone. A side
  served already adds none; one that cannot be served drops the candidate.
- **A filter alone must keep under 10% of the table** (`Selective`); joins and
  sorts are tried whatever they keep. Tables under 1,000 rows get nothing.
- **Columns compared with `=` start with an existing index's**, so the new one can
  replace it, and are otherwise in the plan's order.
- **The analysed plan is `VERBOSE`**: it names schemas and qualifies every column.
  A partition's index goes on the partitioned table.
- **The limits are said each time** (`query.SuggestionLimits`): estimates only,
  this statement's values, no expression, partial or trigram index.

## Import Data, Export Data, Copy Table and Copy As

pgMS's own. `internal/dataload` holds the file readers and the
column plan, shared with the CLI's `data import`.

- **A load has a session of its own**, not the pool's: pgmo's `InTransaction`
  reaches the Server's own database alone, and a table made with its load, or
  emptied before it, must roll back with it.
- **The file is chosen before the sheet opens**, so the sheet can show its
  columns, types and first rows.
- **Types are guessed from the first 100,000 rows**, the narrowest every value
  fits unchanged: a leading zero makes text, and only ISO dates are dates
  (`01/02/2026` depends on `DateStyle`). A later value that does not fit fails the
  load, naming its line. A `.jsonl` names its types itself.
- **A new table keeps the file's column names exactly**, quoted where needed, so an
  export loads back; the table's name is made a plain one.
- **File columns match by exact name, then by case alone**, as a proposal shown
  before the load. The CLI, which shows none, matches exactly only.
- **Import is not gated in the menu**: INSERT on the columns loaded is enough, and
  the tree reads the table's ACL alone.
- **Copy Table uses COPY's text format**: binary needs the same types, down to an
  extension's version, on both sides. The source's settings are pg_dump's;
  `row_security = off` makes a policy an error rather than missing rows.
- **It copies columns, defaults and the primary key**, no more; a `nextval` default
  is left out and said so. A new table's identity sequences are moved past the
  rows; an existing table's are not, as with an import.
- **An exported object's values do not follow the database's settings**
  (`dataload.ExportSettings`: `DateStyle` ISO, `IntervalStyle` postgres, exact
  floats; Export Data and `data export <object>`): `01/02/2026` written under one
  `DateStyle` loads as another day under the next. A script's results do follow them.
- **Export Data writes Export Results' formats**, formula neutralization included
  (Tools > Options), so text starting with `=` loads back changed unless that is
  off.
- **Copy As INSERT names the table only when the script reads exactly one**;
  otherwise `table_name`, and the status bar says to replace it.

## SSH tunnel login (2026-12-26)

`README.md` § SSH tunnel, `docs/cli.md` § SSH profiles. The full record,
D1–D158, is `specs/001-ssh-tunnel-login/research.md`; these are its settled
answers.

- **The tunnel is in-process** (`golang.org/x/crypto/ssh`, no `ssh` client):
  one `direct-tcpip` channel per PostgreSQL connection over an SSH session
  shared by bastion endpoint, user and authentication, handed to pgx as its
  dial and to pgmo through `WithTransport` (D1–D3). Fixed keep-alive; a lost
  session is retired and the next dial opens a new one, single-flight
  (D10, FR-052).
- **SSH profiles live in `ssh_connections.json`**, beside `config.json`, so an
  older pgMS never sees or rewrites them (D4). Their secrets and route
  authorization are `v2:` seals bound to purpose, record id and the canonical
  route (D5); a mismatch is `ssh-route-not-authorized`, and Re-authorize
  route… seals again after the user has checked the route.
- **Host keys are trust on first use** with an out-of-band check, in pgMS's
  own hashed `known_hosts` with a marker; `~/.ssh/known_hosts` and the system
  file are read, never written (D6, D20, D126–D128). Matching is exact and
  case-sensitive; `@cert-authority` lines are not trusted (refused in
  pgMS's store) and a host certificate is refused. The CLI never prompts and never pins (D21).
- **Authentication**: agent (not on Windows, D8), OpenSSH key file (`.ppk`
  refused with the `puttygen` hint), password, with keyboard-interactive only
  for a single password prompt (D7). No MFA/OTP.
- **TLS stays end to end**: an SSH draft defaults to `verify-full` against the
  database host name; below it pgMS warns (D117–D119).
- **`pg_dump`, `pg_restore` and `pg_dumpall` are refused on an SSH route**;
  the in-process scripting engine stays (D9, D64).
- **Every failure is a typed `reason`** with an attempt id; text from the
  bastion or the network is never shown or logged, only lengths and typed
  codes (D23–D33, D52–D59). The trace reuses `pgms.log` and `--verbose`.
- **Driver errors are made safe centrally** on an SSH route: pgmo's error
  mapper (`db.MapDriverError`) keeps a server error's SQLSTATE and severity
  and a fixed text; every display site keeps its `err.Error()`, and a direct
  route is unchanged (D158).
- **Private files fail closed**: helpers check ownership and mode (Unix) or
  the DACL (Windows) without a new dependency, refuse links, and publish
  durably (D11, D86, D157 for the accepted Windows/macOS residual).

**Threat model.** The seal stops someone who can edit `config.json` or
`ssh_connections.json` from moving a saved secret or authorization to a
route, record or purpose of their choosing. It does not protect against code
running as the pgMS user, who can read `pgms.key` and already controls
`client_tools_dir` and the `PG*` environment: the seals detect tampering of
`ssh_connections.json`, nothing more. The bastion learns the database host
and port and sees the PostgreSQL traffic, which is why `verify-full` is the
default: below it the bastion could stand in for the server. The trust store
protects the SSH hop: a changed or revoked host key is refused without a
prompt, a lost store (marker without store) refuses every SSH host until the
user acts, and only the user's out-of-band check makes a first key trusted.
