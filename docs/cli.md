# Command line

The command-line contract: how pgms is invoked without its interface, how it
parses arguments, what it writes and how it exits. Agents and scripts depend
on every rule here, so a change to one is a change to this file in the same
commit.

pgMS's command line is goSSMS's (`~/go/gossms/docs/cli.md` at the baseline in
`CLAUDE.md`), ported: the parser, the envelope and its formats, the exit
codes, help, the agent guide and schema, profiles and the audit log are
unchanged; the connection options, the safety classifier and the
transaction wrapper are PostgreSQL's.

**This document grows per phase.** It states only what is implemented. Today
(P16.1, W15) the commands are `version`, `help`, `agent guide/schema/context`,
`profile list/show/test`, `server info`, `server log`, `server config
list/get/set/reset`, `db list/info/space/table-sizes`, `object
list/search/describe/definition/dependencies/indexes/stats`, `query
classify/run/parse`,
`plan estimated/actual`, `script object/db`, `data
top/sample/profile/count/export`, `monitor
sessions/blocking/waits/top-queries/kill` and `security roles
list/role-members/permissions/grant/revoke/role add-member/role remove-member`, `maint
backup/backup-globals/backup-history/restore/checkdb/vacuum/repack/update-stats/index-rebuild/index-fragmentation/health` and `job
list/show/history/create/set/stop/delete`; the formats `text`, `json`,
`jsonl`, `csv`, `tsv` and `markdown`. `profile test`, the `server`, `db`,
`object`, `script`, `data`, `monitor`, `security`, `maint` and `job` commands, `query run`, `query parse`, the `plan` commands,
`agent context` and `agent guide` given a connection connect; nothing else
does. gossms's
`--continue-on-error`, `--statistics`,
`plan cached`, `server memory`, `server volumes`, `db files`, `db
log-usage`, `monitor querystore`, `monitor deadlocks`, `job start` and `security
logins list/users list` are not ported.

Code: `cmd/pgms/main.go` (mode switch), `internal/cli` (`Main`, help),
`internal/cli/spec` (the command tree as data), `internal/cli/args` (the
parser), `internal/cli/output` (envelope, renderers, exit codes),
`internal/cli/connect` (connection options and resolution),
`internal/cli/safety` (the SQL classifier and its check),
`internal/cli/audit` (the audit log), `internal/cli/cmd` (the handlers),
`internal/cli/agent` (`agent guide` and `agent schema`, built from the tree).
The command tree itself is `internal/cli/tree.go`.

## Modes

| Invocation | Behaviour |
|---|---|
| `pgms` (no argument at all) | Starts the interactive UI — but only with **both stdin and stdout on a terminal**. Otherwise it exits `1` at once, with one stderr line pointing at `pgms agent guide` |
| `pgms --version` / `-version` / `-v` | The version block (`TestPrintVersionFormat` pins its bytes). Extra arguments are ignored |
| `pgms <file>.sql` (one argument, an existing regular file, extension in any case) | Starts the interactive UI with the file open in a query panel, under the same terminal check. The panel waits disconnected for the Connect dialog's first connect. A missing file, a directory or any further argument goes to the command line |
| `pgms <anything else>` | The command line. The interactive UI is never started, the TUI's log file is never opened, and the terminal is never put in raw mode |

The rule: **no argument means the UI, any argument means the command line**;
the exceptions are the version flags, kept for compatibility, and a lone `.sql`
file, which no command or option is spelled like.

Without the terminal check, bare pgms with piped stdio inside a terminal
session would open `/dev/tty` (`CONIN$` on Windows) and wait for keys no one
sends. On Windows, `term.IsTerminal` is console-mode based: under mintty
without ConPTY the stdio are pipes and the UI is refused, which is also the
case where tcell could not have read keys.

## Syntax

```text
pgms <command> [arguments] [options]
pgms <group> <command> [arguments] [options]
pgms help [<group>] [<command>...]
pgms <command> --help
```

- The command is the deepest path the positional words spell. Global options
  may precede it (`pgms -o json version`).
- A group alone (`pgms <group>`) is a usage error whose hint lists its
  commands.
- Only options and no command (`pgms -p dev`, `pgms --quiet`) is a usage
  error — *no command given* — listing the commands. This holds whatever
  options later phases add.

### Options

- `--name value` and `--name=value` are the same; a short alias is `-x value`
  or `-x=value`.
- A bool is `--name`, or `--no-name` for false; it takes no value
  (`--quiet=yes` is an error).
- A list option may repeat and/or take comma-separated items; one with a fixed
  vocabulary refuses an item outside it.
- A non-list option given twice is an error — there is no "last one wins".
- `-` is a value or a positional argument (stdin where a file is expected),
  never an option; so is a negative number (`-1`). A value may start with `-` but not `--`; spell such a value
  `--name=--value`.
- `--` ends the options: every later token is positional.
- An option absent from the command line takes its environment variable (where
  one is defined), else its default.

### Response files

`@path` (relative to the working directory) is replaced by the file's lines,
which avoids shell quoting:

- A line starting with `-` is one option: split at its first whitespace into
  option and value, unless written `--name=value`.
- Any other line is one token, so command words go on separate lines.
- Blank lines are skipped; a UTF-8, UTF-16 or UTF-32 byte-order mark and CRLF line ends are tolerated.
- No recursion: `@x` inside a response file is a literal token. So is `@x`
  after `--`, and `@x` as the value of an option that takes one.

```text
version
-o json
```

In PowerShell, quote it (`pgms '@args.txt'`): a bare `@name` is PowerShell's
splatting operator, a parse error before pgms runs.

### Errors

Everything the parser refuses is `USAGE_ERROR`, exit `2`: unknown command or
option, missing or extra arguments, a missing value, a value the type rejects
(not an integer, not in the enum), a repeated option, an unreadable response
file. **Unknown options are never ignored.** Where a command or option name is
close (edit distance ≤ 2), the hint is a did-you-mean: `Did you mean
\`pgms version\`?`.

## Global options

| Option | Alias | |
|---|---|---|
| `--output <text\|json\|jsonl\|csv\|tsv\|markdown>` | `-o` | Output format (default `text`). The list grows only as renderers are implemented — a format is never advertised before it works |
| `--quiet` | `-q` | Text and markdown: leave out the header block. A JSON envelope is always whole |
| `--verbose` | | Diagnostic logging to stderr. No short alias: `-v` is `--version` |
| `--no-color` | | Accepted; nothing is coloured yet |
| `--help` | `-h` | The command's help (text) |
| `--max-rows <n>` | | Rows kept per result set on stdout (default 200; `0` keeps all) |
| `--max-col-width <n>` | | Characters kept per cell (default 256; `0` keeps all) |
| `--max-output-bytes <n>` | | Cap on stdout (default 1048576; `0` is no cap) |
| `--null-text <text>` | | How text and markdown show NULL (default `NULL`) |
| `--no-headers` | | Leave out column headers (text, csv, tsv) |
| `--csv-neutralize-formulas` | | csv and tsv: prefix `'` to a text cell a spreadsheet would run as a formula (§ `csv` and `tsv`) |
| `--no-messages` | | Leave out server notices and command tags |
| `--out-file <path>` | | Write every row to a file; stdout gets the summary |
| `--force` | | Replace an existing `--out-file`, `--plan-file` or `--script-file` |

The output options are global: every command's answer goes through the same
limits, so `profile list --max-rows 5` is cut like a query's result
(§ Limits). `--headers` and `--messages` are the positive spellings; there is
no `--include-messages`.

## Help

`pgms --help`, `pgms help`, `pgms help <group> [<command>]` and
`<command> --help` print plain text for people, outside the envelope, exit `0`.
All of it is generated from the command tree: usage line, description,
arguments, options, global options, examples.

The first line of the top-level help is the pointer for AI agents: *AI
agents: run `pgms agent guide` for complete usage instructions.* The
no-command usage error (`pgms -p dev`) and bare pgms's no-terminal
refusal name it too. `TestCommandMentionsParse` fails on any `pgms …` named
in a hint, help text, example or message that the tree cannot parse, so a
pointer can never name a command that does not exist.

Help with `--output json` is the command schema of the same topic — exactly
what `pgms agent schema [<group> [<command>]]` prints (§ Agent schema).
Help in any other format is refused (`USAGE_ERROR`).

### Agent guide

`pgms agent guide` is the manual an AI agent reads before its first call,
printed outside the envelope, exit `0`. Sections, in this fixed order (each id
is also a `--topic`):

| Id | Section | Source |
|---|---|---|
| `overview` | What pgms is | `internal/cli/agent/guide/overview.md` |
| `rules` | Rules you must follow | `guide/rules.md` |
| `calling` | How to call it | `guide/calling.md` |
| `output` | Output contract | `guide/output.md` |
| `exit-codes` | Exit codes | generated from the exit-code table |
| `commands` | The command index: command, operation class, summary. In `--brief`, one row per group naming its commands, a non-`read` one marked with its class, and the group's summary — so the brief guide stays under its cap as commands are added | generated from the command tree |
| `recipes` | Check a connection, read data, change data safely, export a large result | `guide/recipes.md` |

The first lines are the title and `pgms <version> · CLI schema <n>`, so a
cached guide can be told stale.

| Option | |
|---|---|
| `--brief` | The condensed guide for a system prompt (under 6,000 bytes, about 1,500 tokens): no recipes, each hand-written section up to its `<!-- full -->` line, the exit codes as one line |
| `--topic <id\|group>` | One section; or a command group (`profile`, `query`): each of its commands, with description, class, usage, arguments, its own options and examples. The connection options are named once at the top |
| `-o markdown` | The default for this command (whatever `--output`'s global default is) |
| `-o text` | The same content as plain lines: headings underlined, tables aligned, code indented, no markup |
| `-o json` | `{"schemaVersion", "pgmsVersion", "title", "brief", "topic", "sections": [{"id", "title", "body"}]}`, `body` in markdown, `topic` null for the whole guide. Not the envelope: its `data` holds only strings |

`jsonl`, `csv` and `tsv` are refused (`USAGE_ERROR`).

**Your environment.** Given a profile, `--server` or `--service` — on the
command line or through `PGMS_PROFILE`, `PGMS_SERVER`, `PGMS_SERVICE` — the
guide takes every connection option, connects, and adds a last section, id
`environment`, titled `Your environment (profile: <name>)` (`Your
environment` ad hoc): `agent context`'s answer for the same connection, its
record as a list and each set as a table (in `--brief`, each table's first 15
rows and a count of the rest). It is added after a `--topic`'s section too.
When the context fails the guide still prints, the section names the error
code, message and hint, the summary line goes to stderr and the exit code is
the error's — an agent never takes a guide without its environment for one
with it.

Only the rules and the recipes are prose that can go stale, and
`TestAgentGuideMentionsParse` renders every topic, brief and full, and fails
on any backticked `pgms …` or code-block line starting `pgms ` that names
a missing command or does not parse — so a recipe can name only implemented
commands.

### Agent context

`pgms agent context [--target-database <name>] [-p <profile>] [connection options]` connects as every
command will and answers what an agent should know before it acts. Header
`DATABASE` is the connection's.

Record:

| Key | |
|---|---|
| `profile` | The profile; null ad hoc |
| `address` | Where the connection went, as the header's `SERVER` |
| `serverVersion`, `majorVersion` | `server_version_num` as `PostgreSQL 18.1`, and `18` (as `profile test`) |
| `inRecovery` | `pg_is_in_recovery()`: a standby refuses every write |
| `managedService` | The managed service the server shows the marks of (`rds`, `aurora`, `azure`, `cloudsql`, `alloydb`), empty for none |
| `role` | `current_user`, the role privileges are checked against |
| `isSuperuser` | `rolsuper` |
| `roleAttributes` | Those of `CREATEROLE`, `CREATEDB`, `REPLICATION`, `BYPASSRLS` the role has, comma-separated — as stored, so a superuser may show none and still do all four |
| `predefinedRoles` | The predefined roles whose privileges the role holds (`pg_monitor`, `pg_read_all_settings`, `pg_read_all_stats`, `pg_signal_backend`, `pg_read_server_files`, `pg_checkpoint`, `pg_stat_scan_tables`, `pg_maintain` from 17): membership inherited, so a NOINHERIT member reads as not holding it |
| `database` | The connection's database |
| `databasePrivileges` | Those of `CREATE`, `CONNECT`, `TEMPORARY` the role holds there |
| `targetDatabase` | The database `missing_permissions`' database rows answer for: `--target-database`, else the connection's |
| `defaultAllow` | `read` |
| `maxAllow`, `maxAllowSource` | The ceiling `--allow` cannot pass, and where it comes from: `profile`, `default` (the profile sets none), or ad hoc (`admin`) |

Named sets:

- `databases` — `name`, `accessible` (the role holds CONNECT and the database
  takes connections: false for `template0`, for one closed by `ALLOW_CONNECTIONS
  false` and for one an interrupted `DROP DATABASE` left invalid; `pg_hba.conf`
  and connection limits are not visible, so the server may still refuse),
  `create`, `temporary`, `is_template`. Every database is listed, whatever the
  role's privileges; the three privilege columns are NULL when the privileges
  were not read, or for a database created since.
- `missing_permissions` — `permission`, `scope` (`cluster`, or `database
  <name>`), `commands`,
  `effect`: each privilege a command needs beyond connecting that the role
  is known to lack. Today nine rows, seven of them the cluster's: `pg_read_all_settings (role)`, for
  `server info` (the file paths) and `server config list/get` (the
  superuser-only parameters); `pg_read_all_stats (role)`, for `db list`
  and `db info` (the size of a database the role holds no CONNECT on) and
  the four `monitor` commands (other roles' sessions and statements) and
  `maint health` (`old-transactions`);
  `pg_monitor (role)`, for `server log` (listing the log directory; the
  EXECUTE grants reading a file also needs are not probed);
  `pg_stat_scan_tables (role)`, for `object indexes` (`--fragmentation`),
  `maint index-fragmentation` and `maint health` (`--check bloat`);
  `pg_signal_backend (role)`, for `monitor kill` and `job stop`; `ADMIN OPTION on a role, or
  CREATEROLE`, for `security role add-member/remove-member` — listed when the
  role administers no other role, since the need is per role; `CREATEDB (role
  attribute)`, for `db create` and `maint restore`. Two answer for
  `--target-database <name>` (exact; unknown: exit 8), else the connection's
  database: `ownership of the database`, for `db set` and `db drop`, and
  `CONNECT on the database`, for `maint backup`, `script db`, `db space` and
  `db table-sizes`; an owner or privilege not read lists nothing.
  A superuser holds all nine; a role whose
  capabilities were not probed lists nothing, since "not probed" is not "not
  held".
- `profiles` — `name`, `server`, `database`, `max_allow`: the saved profiles,
  read ad hoc too.

A read that fails is a warning, not an error, and what it would have said is
null (exit `0`).

### Agent schema

`pgms agent schema` prints the machine-readable catalog an agent builds tool
definitions from: JSON, outside the envelope, exit `0`. It is JSON for `-o
text` (the default) and `-o json`; any other format is `USAGE_ERROR`. The
output options do not apply. A group, or a group and a command, narrows
`groups` and `commands` to what is under it; an unknown one is `USAGE_ERROR`
with a did-you-mean.

| Key | |
|---|---|
| `schemaVersion` | The envelope's version (`version`'s `cliSchema`) |
| `pgmsVersion` | The build's version, so a cached catalog can be told stale |
| `formats` | The `--output` values |
| `exitCodes[]` | `exit`, `code`, `meaning` — the whole § Exit codes table |
| `globals[]` | The global options, shaped as a command's `options[]` |
| `groups[]` | `name`, `summary` of each command group |
| `commands[]` | `path` (`"query run"`), `summary`, `description` (null when none), `operationClass` (`read\|write\|ddl\|admin`), `arguments[]` {`name`, `help`, `format`, `required`, `repeat`}, `options[]`, `examples[]` |

An option is `name` (`"--max-rows"`), `short` (`"-o"` or null), `type`
(`bool\|string\|int\|enum\|list\|repeat`), `enum` (`[]` when none; on a
list, each item's values), `default` typed by `type` (a bool, a number, a
string, an array for a list; null when none), `negation` (a bool's
`--no-<name>`, null otherwise), `env` (null when none) and `help`. Every key
is always present. Hidden commands are left out.

All of it is generated from the command tree and the exit-code table; nothing
is hand-written. `TestAgentSchemaListsEveryCommand` fails on a command missing
from it, and `internal/cli/testdata/agent_schema.json.golden` pins the whole
document (`go test ./internal/cli -run AgentSchemaGolden -update` once a
change is meant).

## Profiles

A profile is a saved connection the user has named in the TUI: the Connect
dialog's **Profile...** button, on the History row selected, sets

- **Profile Name** — letters, digits, `-`, `_`, `.`, starting with a letter or
  digit (a leading `-` would read as an option), at most 64 characters, unique
  ignoring case. Clearing it makes the entry a plain recent connection again.
- **Allowed Operations** — the ceiling (`max_allow`): `read`, `write`, `ddl`
  or `admin` (the default, and what a missing field means). A value this
  build does not know reads as `read`.

Both are stored on the connection in `config.json` (`profile`, `max_allow`),
outside the data a saved password is sealed to, so naming a connection never
invalidates its password (`internal/config/profile.go`).

A command takes the profile **name**, ignoring case; the generated name of an
unnamed recent connection (`host,port,database,user`, with ` (service x)`
when it reads a service, as `profile list --all` shows it) is accepted too,
so a connection can be used before it is named.

**The command line only reads the configuration** (`config.LoadReadOnly`): it
never writes `config.json`, never creates the key file, never sweeps temp
files, never re-seals a password, and never opens `pgms.log`. Without the key
file every saved password stays sealed (`password: unreadable`). A
`config.json` that exists but cannot be read or parsed is `GENERAL_ERROR`, not
an empty list.

| Command | Answer |
|---|---|
| `profile list [--all]` | One row per profile: `name`, `kind` (`profile`, or `recent` with `--all`), `host`, `port`, `database`, `user`, `service`, `max_allow`, `password` (`saved`, `none`, `unreadable` — never the password) |
| `profile show <name>` | The record: `name`, `kind`, `generatedName`, `host`, `port`, `database`, `user`, `service`, `sslmode`, `sslrootcert`, `extraProperties` (the Custom Properties' keys only: a value may be a secret), `maxAllow`, `password` |
| `profile test <name>` | Connects as every command will and reports `profile`, `address` (the host and port the connection resolved to), `inRecovery`, `managedService`, `serverVersion`, `role`, `connectedDatabase`, `passwordSource`, `maxAllow`, `latencyMs` |

## Connecting

A command that connects (`profile test`, `query run`) takes these options.
The precedence is **command line > environment variable > profile >
libpq's chain** — what all of them leave empty comes from the service
file's entry, the `PG*` variables, the password file (`~/.pgpass`) and
libpq's defaults, as the TUI's Connect dialog dials (`db.ToOptions`, D7).

`query run` names the profile with `--profile <name>` (`-p`, env
`PGMS_PROFILE`); `profile test` takes it positionally. Without one the call
is ad hoc and has no ceiling beyond `--allow`; it must name its server with
`--server` or `--service` — libpq's fallbacks alone (`PGHOST`, a local
socket) would connect an agent to whatever answers there.

| Option | Alias | Env variable | |
|---|---|---|---|
| `--server <host>` | `-S` | `PGMS_SERVER` | libpq's `host`: a name, an IP address, a Unix-socket directory, or a comma-separated list |
| `--port <n>` | | | 1 to 65535 |
| `--database <name>` | `-d` | `PGMS_DATABASE` | The database: PostgreSQL has no `USE`, so a call works in this one |
| `--user <name>` | `-U` | `PGMS_USER` | The role to log in as |
| `--service <name>` | | `PGMS_SERVICE` | An entry in `~/.pg_service.conf` (`PGSERVICEFILE`) supplying what is not given |
| `--password-env <VAR>` | | | Name of the variable holding the password |
| `--password-stdin` | | | First line of stdin is the password |
| `--sslmode <mode>` | | `PGMS_SSLMODE` | `disable`, `allow`, `prefer`, `require`, `verify-ca`, `verify-full` |
| `--sslrootcert <path>` | | | The CA file `verify-ca` and `verify-full` check against |
| `--connect-timeout <sec>` | | | 1 to 30, default 15 |

They are options of the commands that connect, not globals: `pgms version
--server x` is an unknown option.

- **No password on the command line, ever** — it would reach process lists,
  shell history and agent logs. A profile's saved password (Remember
  Password) is used as the TUI uses it; otherwise `--password-env` or
  `--password-stdin` (not both), else libpq's chain (`PGPASSWORD`, the
  service file, the password file). A connection may need none (peer,
  trust, cert), so a missing password is not refused before dialling: the
  server says whether it wanted one (`AUTH_FAILED`).
- **A saved password goes only where it was saved for.** An override of the
  host (ignoring case), port, user or service — from an option or its
  environment variable — or one that weakens TLS (`--sslmode` lower than
  saved, another `--sslrootcert`) leaves the saved password out, with a
  warning. The database and a stronger `--sslmode` keep it.
- **Entra sign-in is refused**: Browser and Device Code prompt a person,
  and the TUI never saves them; a saved connection always dials with
  ordinary authentication.
- The session's `application_name` is `pgMS - CLI`.
- **A run held at `read` sends `default_transaction_read_only=on`** (§
  Safety) as a startup parameter. A pooler that refuses startup parameters
  it does not know must be told to take it (PgBouncer's
  `ignore_startup_parameters`, which drops it: the server then holds
  nothing). `target_session_attrs` `read-write` and `read-only`, from the
  service file or `PGTARGETSESSIONATTRS`, test that setting, so for such a
  run they mean `primary` and `standby`.

A failed connect maps to an exit code by SQLSTATE and error type, never by
message text: `28P01` (wrong password) and `28000` (no `pg_hba.conf` entry,
a role that may not log in) are `AUTH_FAILED`; `3D000` (no such database)
`NOT_FOUND`; the attempt outliving `--connect-timeout` (or a network timeout)
`TIMEOUT`; anything else `CONNECTION_FAILED`.

### SSH profiles

A connection saved with an SSH tunnel (README § SSH tunnel) is an **SSH
profile**, kept in `ssh_connections.json` beside `config.json`. It is chosen
as any profile: `-p <name>` (`--profile`, `PGMS_PROFILE`) or `profile test
<name>`. An alias wins over a generated name; an unnamed one is the
generated name `profile list --all` shows. `profile show` adds `sshHost`,
`sshPort`, `sshUser`, `sshAuth` and `sshSecret` (`saved` or `none`; the
seals stay shut) and leaves out `generatedName` and `service`. While
`ssh_connections.json` cannot be read, every `-p` name is `GENERAL_ERROR`
(it could hide an SSH alias of that name) and `profile list` warns.

- **The command line never prompts and never pins a host key.** An unknown
  SSH host key is refused (`ssh-host-unknown`): connect once in the TUI to
  verify and pin it. A key file's passphrase and an SSH password come only
  from what the TUI remembered (`ssh-secret-missing` otherwise). The only file
  it may write is the trust store's marker, when it adopts a store without
  one. The SSH agent is refused on Windows.
- **The route cannot be overridden.** `--server`, `--port`, `--user`,
  `--service`, `--sslrootcert` and `PGMS_SERVER`, `PGMS_USER`,
  `PGMS_SERVICE`, `PGMS_SSLROOTCERT` are refused when present, even empty
  (`USAGE_ERROR`: `an SSH profile's route cannot be overridden: <list>`).
  `--sslmode` (or `PGMS_SSLMODE`) takes only `verify-full`. `--database`
  is allowed.
- The database password is `--password-env`/`--password-stdin`, else the
  profile's saved one, else libpq's chain, as for any profile.
- `maint backup`, `backup-globals` and `restore` run a client tool, which
  cannot use an SSH profile: refused (`USAGE_ERROR`).
- A TLS mode below `verify-full` writes `pgms: warning: the SSH profile's TLS
  mode <mode> is below verify-full` to stderr only; the envelope and exit code
  are unchanged.

An SSH failure's error carries two more members: `reason`, the typed cause,
and `attemptId`, the `attempt=` of the trace line that failed (both omitted
when empty; `text` prints them as `REASON:` and `ATTEMPT:`). A refusal before
any dial — an invalid profile, a client tool, a missing secret, an
unauthorized route — has a `reason` but no `attemptId`; a refused override
has neither. README § Troubleshooting maps each reason to its fix.

| Exit code | `reason` |
|---|---|
| `USAGE_ERROR` | `ssh-unsupported`, `ssh-tls-conflict` |
| `AUTH_FAILED` | `ssh-auth-failed`, `ssh-auth-unsupported`, `ssh-secret-missing`, `ssh-route-not-authorized` |
| `TIMEOUT` | `ssh-timeout` (hint: raise `--connect-timeout`) |
| `CONNECTION_FAILED` | `ssh-unreachable`, `ssh-handshake-failed`, `ssh-host-unknown`, `ssh-host-key-mismatch`, `ssh-host-key-revoked`, `ssh-trust-store`, `ssh-forwarding-refused`, `ssh-target-unreachable`, `ssh-channel-refused`, `ssh-channel-limit`, `ssh-service-stub` |

A PostgreSQL failure behind the tunnel (TLS, certificate name, login) maps
as any connect failure above: no `reason`, but its `attemptId`.

**`--verbose` writes the SSH trace to stderr**, one line per phase
(`ssh: attempt=… phase=… result=… dur_ms=…`); the command line never opens
`pgms.log`. Read the last `result=fail` line of the `attemptId`: its `phase`
(`tcp`, `handshake`, `hostkey`, `auth`, `channel`, `pg`) says where it stopped.
No secret and no text the bastion sends is written, only lengths and typed
codes. For a bug report: `pgms … -o json --verbose 2> ssh-trace.txt`.

## Output

Results go to **stdout** in the `--output` format; errors too, so the caller
parses one stream. On an error, stderr also gets one line,
`pgms: <CODE>: <message>`. Output is UTF-8 without a BOM, `\n` line ends on
every OS, independent of the locale. Windows PowerShell 5.1 and PowerShell 7
both decode a native command's output with `[Console]::OutputEncoding` (the
OEM code page by default; PowerShell 7's UTF-8 `$OutputEncoding` covers only
what is piped *into* pgms), so a
script that captures non-ASCII output sets it to UTF-8 first; a console window
shows it correctly either way. Library logging is discarded unless
`--verbose`, so nothing else appears on stderr.

### The envelope

Every command returns the same envelope: a header (status, command, server,
database, duration, rows affected, out file), then a record (`data`, for
answers such as `version`), result sets, or both (`query classify`: a summary
record and one row per statement), then messages, warnings and errors.

`status` is `ok`, `error`, `blocked` or `cancelled`. The first error decides
the exit code.

### `text`

`KEY: value` header lines, then sections separated by a blank line. Section
markers are fixed so a caller can split the output.

```text
STATUS: OK
COMMAND: version
DURATION_MS: 0

VERSION: v1.0.2
COMMIT: 72a0e3c
CLI_SCHEMA: 1.0
```

- `SERVER` and `DATABASE` appear only when set; `ROWS_AFFECTED` only when the
  server reported a count, `OUT_FILE` only with `--out-file`; `RESULT_SETS: n`
  only when there are sets.
- A record prints as `KEY: value` lines; the key is the JSON key in
  `UPPER_SNAKE` (`cliSchema` → `CLI_SCHEMA`). A null value prints `KEY:`, as
  an empty one does.
- A multi-line record value (`object definition`'s `definition`, the only
  one) is not a `KEY:` line: it follows the record as its own
  section, `=== DEFINITION (n lines) ===` and then exactly n lines.
- A result set is `=== RESULT n (r rows, truncated: no) ===` (or `r of t rows,
  truncated: yes`); a command that returns several fixed sets names each,
  `=== RESULT 2: indexes (…) ===`. Then a header row, a `-+-` rule and the rows, aligned by
  display width; the last column is unpadded. NULL prints `--null-text`. A
  set cut by a limit is followed by its `NOTE:` line (§ Limits); a set sent to
  `--out-file` is its marker only, `(n rows, sent to --out-file)`.
- Then `=== MESSAGES ===` and `=== WARNINGS ===` when non-empty, and each error
  as an `ERROR_CODE:` / `MESSAGE:` / `HINT:` block; a server error adds
  `SQLSTATE:`, `SEVERITY:` (untranslated: `ERROR`, `FATAL`), and when the
  server gave them `LINE:` (the script line its position points at),
  `DETAIL:` and `WHERE:` (its context: inside a function body) after
  `ERROR_CODE:`. The server's `HINT` is the error's `HINT:`.
- Every value is one line: line breaks and tabs become spaces, so no value can
  forge a marker. An empty value prints `KEY:` — no line ends in a space.
- Control characters never reach the terminal as themselves: ESC, BEL and the
  other C0 controls, DEL, the C1 range (not NEL) and the bidi overrides
  (U+202A–U+202E, U+2066–U+2069) print as their JSON spelling (`\u001b`,
  `\u202e`) in `text` and `markdown`, in every value, column name, message and
  verbatim block. `json` and `jsonl` spell DEL, the C1 range (NEL too) and the
  bidi overrides the same way always, terminal or not (`encoding/json` escapes
  only C0); the value decodes unchanged.

### `json`

```json
{
  "schemaVersion": "1.0",
  "status": "ok",
  "command": "version",
  "server": null,
  "database": null,
  "durationMs": 0,
  "rowsAffected": null,
  "outFile": null,
  "data": {
    "version": "v1.0.2",
    "commit": "72a0e3c",
    "cliSchema": "1.0"
  },
  "resultSets": [],
  "messages": [],
  "warnings": [],
  "errors": []
}
```

- Keys always appear in this order, and every key is always present (`null` or
  `[]`) — except `data`, which appears only for a record answer, its fields in
  the command's fixed order. A `data` value is a string, or `null` where the
  command says so.
- `rowsAffected` is the sum of the counts in the `INSERT`, `UPDATE`,
  `DELETE`, `MERGE` and `COPY` command tags, `null` when there were none (a
  `SELECT`'s count is rows returned, and `CREATE TABLE … AS` reports
  `SELECT n` too, so neither is summed); `outFile` the `--out-file` written,
  else `null`.
- An error is `{"code", "message", "hint"}`; a message `{"type", "text"}`; a
  warning a string. An error with a server error behind it is `{"code",
  "sqlState", "severity", "line", "detail", "where", "message", "hint"}`
  (`line`, `detail` and `where` `null` when the server gave none). An SSH
  failure adds `reason` and `attemptId` (§ SSH profiles).
- A result set is `{"name", "columns": [{"name", "type", "nullable"}], "rows",
  "rowCount", "totalRowCount", "truncated", "truncatedBy", "rowsAffected"}`.
  `name` says what a command's fixed set holds; `null` for a script's sets
  and every set today's commands return.
  `rowCount` is the rows in this output, `totalRowCount` the rows the server
  returned; `truncatedBy` is `max-rows` or `max-output-bytes` (the last limit
  that removed rows), `null` when whole. With `--out-file` the rows are in the
  file and `rows` is `[]`.
- A cell is the server's text output for its type (`docs/decisions.md`
  § Results), typed in JSON by the column's type, which `type` names as pgx
  and `pg_type` spell it (`int4`, `text`; `null` for a user type): `int2`,
  `int4`, `int8`, `float4`, `float8`, `oid`, `xid`, `cid` a number (an
  integer beyond ±2^53−1 is a string, as a parser would round it); `bool`
  `true`/`false` (the server's `t`/`f`); NULL `null`; `json` and `jsonb` a
  JSON value, never cut by `--max-col-width`; everything else — `numeric`
  and `money` included, which most parsers would round as a float — the text
  as a string. A domain reports its base type.
- `nullable` is always `true` for a script's columns: the protocol does not
  say.
- Two-space indent, no HTML escaping, one trailing newline.
- `schemaVersion` (also `pgms version`'s `cliSchema`) changes only when the
  structure breaks compatibility.

A usage error is rendered in the format the raw command line asks for
(`-o json`), although parsing failed.

### `jsonl`

One JSON object per line, written as the rows arrive:

```text
{"_resultSet":{"index":1,"name":null,"columns":[{"name":"id","key":"id","type":"int4","nullable":true}]}}
{"id":1}
{"id":2}
{"_summary":{"schemaVersion":"1.0","status":"ok",…,"resultSets":[{"name":null,"columns":[…],"rowCount":2,"totalRowCount":2,"truncated":false,"truncatedBy":null,"rowsAffected":null}],…}}
```

- Each set starts with a `_resultSet` line; each row is an object keyed by
  column, its values typed as in `json`. A key is the column name; a nameless
  column is `column<n>`, and a duplicate (or a name that would read as
  `_resultSet`/`_summary`) gets `_<n>` appended, `n` its 1-based position —
  the `_resultSet` line maps every name to its key.
- The last line is `_summary`: the `json` envelope with each set's rows left
  out. It is always written, also on an error or a cancel.

### `csv` and `tsv`

Rows only on stdout, written by the TUI's Results To File writer: RFC 4180,
NULL an empty field, the empty string `""`, every set (header row, then rows) separated by a blank line. TSV is
the same with a tab, quoting a field that holds a tab, quote or line break.
Cells are never clipped. Bytes are kept exactly, except that stdout on a
terminal spells control characters out as in `text`; `--out-file` and a pipe
keep every byte. Everything else — the header block, each set's
marker and truncation note, messages, warnings, errors — goes to **stderr** as
the text format's summary, on success too; the exit code carries the status. That stderr summary honours `--no-messages`.

`--csv-neutralize-formulas` (off by default) guards a file meant for a
spreadsheet against formula injection: a text cell, header included,
starting with `=`, `+`, `-`, `@`, a tab or a carriage return gets a leading
`'` (OWASP's rule), which Excel and LibreOffice hide. A numeric column
(`int2`, `int4`, `int8`, `float4`, `float8`, `numeric`, `money`, …) is
exempt, so `-5` stays a number. It applies to stdout and to a `.csv`/`.tsv`
`--out-file`. Off keeps the bytes lossless.

### `markdown`

The text envelope with each set as a GitHub table, after a blank line: `|`
and `\` escaped, `&`, `<` and `>` as `&amp;`, `&lt;` and `&gt;` (GitHub
renders HTML in a cell, so an `xml` value would otherwise vanish), line
breaks as `<br>` — the only markup a cell holds, so a value containing the
text `<br>` reads `&lt;br&gt;`. The inline-Markdown characters
`` ` `` `*` `_` `[` `]` `!` `~` are backslash-escaped, so a value cannot
render as an image, a link, emphasis or code once posted; the cost is that
the raw source reads `order\_id` for a column named `order_id`. Read raw,
the source shows the entities and escapes.
`--no-headers` does not apply (a GitHub table needs its header row).

### Limits

Rows past a limit are dropped from the output, never from the run: the whole
script runs, and `totalRowCount` stays exact.

- **`--max-rows n`** keeps each set's first `n` rows on stdout and counts the
  rest. The rows kept are held in memory until the command ends, so `0` on a
  large result holds every row; `--out-file` and `-o jsonl` keep none.
  `NOTE: Output truncated by --max-rows 200. Use --max-rows 0 or --out-file to
  get all rows.`
- **`--max-col-width n`** cuts a cell to `n` characters (Unicode code points)
  and marks the rest: `…[+12,345 chars]`. A cell is cut only when that saves
  more characters than the marker adds, so a cut cell is always shorter than
  the whole one and a cell up to about `n + 12` characters is kept whole. Text, markdown, json and jsonl only;
  csv, tsv and `--out-file` are lossless. A typed number or boolean is never cut.
- **`--max-output-bytes n`** caps stdout. Text, json, markdown, csv and tsv
  drop whole trailing rows — the last set's first — until the document fits,
  so JSON is never cut inside a value; `NOTE: Output truncated by
  --max-output-bytes …`. If even no rows fit (a huge message), the rowless
  document is written anyway, with a warning. `jsonl` stops writing rows at
  the cap; its `_summary` line is exempt.

### `--out-file`

`--out-file <path>` writes every row — no row, column-width or byte limit — to
the file, in the format its extension names: `.csv`, `.tsv`, `.jsonl` (rows,
then the summary line), `.json`, `.md`, `.txt` (the whole envelope); anything
else is a usage error. `--null-text`, `--no-headers` and `--no-messages` apply
as on stdout. stdout gets the summary in the `-o` format, its sets with no rows
and `outFile` naming the path.

- It is checked before the command runs: an unknown extension, a directory, or
  an existing file without `--force` is `USAGE_ERROR` (never a prompt).
- The rows go to a temporary file beside the target, renamed over it only when
  the command succeeds. On an error or a cancel the destination is left as it
  was, and a warning says so.
- A `.json`, `.md` or `.txt` file is rendered at the end, so its rows are held
  in memory; prefer `.csv`, `.tsv` or `.jsonl` for large results.

## Exit codes

| Code | Name | Meaning |
|---|---|---|
| 0 | `OK` | Success (output may still be truncated; check `truncated`) |
| 1 | `GENERAL_ERROR` | Unexpected or internal error (a recovered panic: stack on stderr under `--verbose`) |
| 2 | `USAGE_ERROR` | Invalid or unknown arguments |
| 3 | `CONNECTION_FAILED` | Server unreachable, TLS or network error |
| 4 | `AUTH_FAILED` | Authentication failed or credentials are missing |
| 5 | `SQL_ERROR` | The server returned an error (severity ERROR or higher) |
| 6 | `TIMEOUT` | Command or connect timeout |
| 7 | `BLOCKED` | Refused by the safety model or a missing `--confirm` |
| 8 | `NOT_FOUND` | Profile, database or object does not exist |
| 9 | `PERMISSION_DENIED` | The role lacks the required privilege |
| 10 | `PARTIAL` | Some statements succeeded and some failed |
| 11 | `UNSUPPORTED` | The server's version or extensions do not support the operation |
| 130 | `CANCELLED` | Ctrl+C or SIGINT |

All are defined now so a caller's handling never depends on the phase it met;
10 (`PARTIAL`) is `maint checkdb` with a relation it could not check (there is
no `--continue-on-error`); 11 (`UNSUPPORTED`) is, among others, `server log`
without the logging collector, and `object indexes --fragmentation`, `maint
index-fragmentation` and `maint checkdb` without their extension. The table is `output.ExitCodes`, the one
place a code's number is spelled.

**Ctrl+C** (also on Windows) cancels the running command's context: the result
is `CANCELLED`, exit `130`, whatever error the command itself returned. A
second Ctrl+C kills the process.

## Commands

| Command | Class | |
|---|---|---|
| `version` | read | The `--version` fields keyed for JSON, plus `cliSchema` |
| `help [<group>] [<command>]` | read | § Help |
| `agent guide` / `agent schema` / `agent context` | read | § Agent guide, § Agent schema, § Agent context |
| `profile list/show/test` | read | § Profiles |
| `server info` | read | § Server |
| `server log` | read | Record: the file read; one row per entry, oldest first (§ Server log) |
| `server config list` / `server config get <name>...` | read | § Server |
| `db list` / `db info <name>` | read | § Databases |
| `db space <name>\|--all` / `db table-sizes <name>` | read | § Databases |
| `db set <name>` / `db create <name>` | admin | § Databases |
| `db drop <name> --confirm <name>` | admin | § Databases |
| `object list` / `object search <text>` | read | § Objects |
| `object describe <object>` / `object definition <object>` | read | § Objects |
| `object dependencies <object>` / `object indexes <object>` / `object stats <object>` | read | § Objects |
| `data top <object>` / `data sample <object>` | read | Record: `object`, `type`, `sql`; then the rows (§ Data) |
| `data profile <object>` / `data count <object>` | read | § Data |
| `data export [<object>]` | read | Every row to `--out-file`, which it requires (§ Data) |
| `data import <table>` | write | Load a file with COPY; `--truncate-first` is ddl (§ Data) |
| `monitor sessions` / `monitor blocking` | read | § Monitoring |
| `monitor waits` / `monitor top-queries` | read | Record, then the sets (§ Monitoring) |
| `monitor kill <pid> --confirm <pid>` | admin | Record: `action`, `dryRun`, `sql` (dry run), `signalled`, `ended` (after a real terminate); set `session` (§ Monitoring) |
| `security roles list` / `security role-members <role>` | read | § Security |
| `security permissions <role>` | read | Record: `role`, `type`, `superuser`, `scope`, `mode`, `memberOf`; set `permissions` (§ Security) |
| `security grant <privilege>… --on <object> --to <role>` / `security revoke <privilege>… --on <object> --from <role>` | admin | Record: `verb`, `permission`, `class`, `object`, `objectCount`, `owner`, `columns`, `principal`, `principalType`, `modifier`, `dryRun`, `sql` (dry run); set `permissions` (§ Security) |
| `security role add-member <role> <member>` / `security role remove-member <role> <member>` | admin | Record: `role`, `member`, `memberType`, `wasMember`, `dryRun`, `sql` (dry run), `isMember` (real run); set `grants` (§ Security) |
| `maint backup <database>` | admin | § Maintenance |
| `maint backup-globals` | admin | § Maintenance |
| `maint backup-history [<database>]` | read | § Maintenance |
| `maint restore <database> --from <path>` | admin | § Maintenance |
| `maint vacuum [<object>]` / `maint repack [<object>]` / `maint update-stats [<object>]` | ddl | § Maintenance |
| `maint index-rebuild <object>` | ddl | § Maintenance |
| `maint checkdb` | admin | Record: the options, `tablesChecked`, `indexesChecked`, `corruptRelations`, `corruptionErrors`; set `errors` (§ Maintenance) |
| `maint index-fragmentation` | read | Record, then the set `indexes` (§ Maintenance) |
| `maint health` | read | Record, then the sets `findings` and `checks` (§ Maintenance) |
| `job list` / `job show <job>` / `job history <job>` | read | § Jobs |
| `job create <name>` / `job set <job>` / `job stop <job>` | admin | § Jobs |
| `job delete <job> --confirm <job>` | admin | § Jobs |
| `query classify` | read | Classifies a script without connecting (§ Safety) |
| `query run` | read | Runs a script, gated by `--allow` on what it does (§ Running SQL); `--param` binds `$n` (§ Parameters) |
| `query parse` | read | Record: `valid`, `statementCount` (statements the server checked), `detectedClass`; each error a `SQL_ERROR` with its script line (§ Checking SQL) |
| `plan estimated` | read | Record: `planType` (`estimated`), `detectedClass`, `statementCount`, `planJson`/`planText` with those formats, `planFile` when written; named sets per format, after `cost_comparison` and `whatif_indexes` with `--hypothetical-index`, `--hide-index` or `--suggest-indexes` (§ Execution plans) |
| `plan actual` | read | Runs the script as `query run` does, each statement EXPLAIN takes under `EXPLAIN ANALYZE` and rolled back. Record as `plan estimated`'s (`planType` `actual`), then a wrapped run's `transaction`; the format's sets, then `result_sets` (§ Execution plans) |

### SQL input

Every `query` and `plan` command takes its SQL from exactly one of `--sql`
(`-Q`, inline), `--file` (`-i`; `-` reads stdin) or `--sql-base64` (Base64 of
the UTF-8 text, safe from any shell quoting). None, or two, is a usage
error. A file or stdin is UTF-8, or UTF-16/UTF-32 with a byte-order mark;
text that does not decode cleanly is refused whole (a run must not send
U+FFFD where the file had bytes). At most 64 MB. Line ends are kept as
written: folding them would change the line breaks inside literals (gossms
56a219c). `--file -` and `--password-stdin` both read stdin and are refused
together.

Statements end at `;` by psql's rule (`sqltext.SplitStatements`: outside
parentheses and a `BEGIN ATOMIC` body); there is no `GO`. `COPY … FROM
STDIN`, `COPY … TO STDOUT` and psql's meta-commands (`\d`, each ended by its
line) are refused by the executor, as in the query editor.

## Server

`server info` is a record of what the server is (pgmo `Server.Info`):
`serverVersion` and `majorVersion` as `agent context`'s, `versionString`
(`server_version`, the packager's suffix kept), `versionNum`, `banner`
(`version()`), `inRecovery`, `managedService`, `clusterName` (null when not
set), `encoding`, `dataChecksums`, `maxConnections`,
`superuserReservedConnections`, `startTime`, `uptimeSeconds` (on the
server's own clock: `statement_timestamp()` less the start),
`configLoadTime` (the last reload), and `dataDirectory`, `configFile`,
`hbaFile` — paths on the server's host. Times are UTC,
`2026-12-01 08:00:00.000Z`. The paths need a superuser or
`pg_read_all_settings`: without it they are null with one warning (exit
`0`). gossms's `server memory` and `server volumes` read SQL Server's DMVs;
PostgreSQL shows neither through SQL, so they have no counterpart.

`server config list` is `pg_settings` (gossms's `sp_configure` list), one
row per parameter the role may see, by name: `name`, `value` (this
session's, in `unit`: `shared_buffers` reads `16384` in `8kB`), `unit`,
`default` (`boot_val`), `source`, `context`, `type`, `min`, `max`,
`pending_restart`, `category`. The value is the session's, so one its
database, role or connection set shows as that, `source` saying so.
`--name` and `--category` keep the rows containing the text (ASCII letters
folded, as the server compares names); `--non-default` the rows whose
`source` is not `default`, `override` (the server's own computed value) or
`client` (the connection's own: `application_name`); `--pending-restart`
the rows waiting for a restart. A role neither superuser nor member of
`pg_read_all_settings` does not see the superuser-only parameters (the file
locations, `log_directory`, …): a warning says so.

`server config get <name>...` is the list's row for each parameter named,
in the order given (named twice, shown once), plus `reset_value`, `allowed`
(`on, off`; an enum's values; a range with its unit), `description`,
`source_file` and `source_line` (when `source` is `configuration file` and
the role may see them), `can_alter_system`. A name matches as the server
matches one (`timezone` is `TimeZone`). An unknown one is `NOT_FOUND` (exit
`8`), the hint naming up to three parameters that contain it and, for a
role that cannot see the superuser-only ones, that it may be one of them.
gossms's aliases (`maxdop`) and CPU/memory context are SQL Server's and are
not ported: PostgreSQL's names are already the short ones.

`server config set <name> <value>...` and `server config reset <name>...` are
`ALTER SYSTEM SET`/`RESET` and `pg_reload_conf`, as Server Properties'
Settings page applies its edits; class `admin`, `--dry-run` (§ Writing
commands), no `--confirm` (each undoes the other). A value is the server's
own text (`64MB`, `5min`); a list parameter takes its elements
comma-separated in one value. Every name is read first, and nothing is sent
for: an odd argument count or a name set twice (exit `2`), an unknown name
(`8`), a `context` `internal` parameter (`11`), one the role may not
`ALTER SYSTEM` (`9`). The statements cannot share a transaction: a value the
server refuses is `SQL_ERROR` (exit `5`) with the earlier ones written and
reloaded. The `change` set: `name`, `before`, `requested` (null for
`reset`), `after` (this session's value, read back), `unit`, `source`,
`context`, `pending_restart`; `--dry-run` has `planned_change` (`name`,
`current`, `new`, `unit`, `context`) and the `sql`. Warnings: overridden by
the server's command line (`source` `command line`), where neither a reload
nor a restart applies it, waits for a restart (for
`shared_preload_libraries`, that a library that cannot load stops the server
starting), taken by new sessions only, masked in this
session by a database, role or connection value, the reload not seen within
2 s. A role without `EXECUTE` on `pg_reload_conf` still writes: no reload is
sent, and a warning says the values wait for one or for a restart. The reload applies every changed line of the
configuration files, others' edits included. There is no `RESET ALL`, and
gossms's `--accept-risk` and `--override` are SQL Server's.

### Server log

`server log` reads the logging collector's files (pgmo `ServerLog`,
`LogFiles`, `LogFile.Read`, `LogParser`) — gossms's `server log` over
PostgreSQL's log, as the Server Log viewer reads it. It reads one file,
its last 16 MB at most (a warning says when the file is longer), and
filters here: `xp_readerrorlog` searched on the server,
`pg_read_binary_file` only returns bytes.

- **Which file.** `--log-format stderr|csvlog|jsonlog` picks the files —
  the collector writes the same entries once per format in
  `log_destination` — default the richest written now (csvlog, jsonlog,
  then stderr). `--archive n` (default 0) is that format's file: 0 the one
  written now, 1 the one before it, and so on. A format with no file, or
  an archive past the last, is `NOT_FOUND`, the hint naming the range.
- **Record**: `file` (its name in the log directory), `logFormat`,
  `current` (the collector writes it now), `fileSize`, `readFrom` (the
  offset the read began at, 0 for the whole file), `logTimeZone`
  (log_timezone), `matched` (the entries the filters kept, before
  `--lines`).
- **Set**, one row per entry, oldest first: `time` (in log_timezone, to
  the millisecond, with its offset: `2026-12-16 10:00:00.000+01:00`, UTC
  as `Z`), `severity`, `sqlstate`, `pid`, `user`, `database`,
  `application`, `message`, `detail`, `hint`, `context`, `statement` —
  NULL where the entry has none. The stderr format has only what
  `log_line_prefix` writes (no SQLSTATE without `%e`).
- **`--search <text>`** (repeatable) keeps the entries holding the text,
  ignoring case, in the severity, SQLSTATE, a message, detail, hint,
  context, the statement or internal query, the role, database,
  application, process type or PID; given several times, all must match.
  **`--since <time>`** keeps the entries from that moment on:
  `YYYY-MM-DD[THH:MM[:SS]]` (a space may stand for the `T`), read in
  log_timezone, or with a zone (`Z`, `+01:00`) as given. A line the server
  did not format (a child process's) goes with the entry before it.
  An entry the server is still writing is left out, as in the viewer.
  **`--lines n`** (default 100, `0` every one) keeps the last n matching.
- **Access**, checked before reading: without the logging collector the
  log goes to the server's stderr, which SQL cannot read — `UNSUPPORTED`,
  exit 11. Listing the directory needs a superuser or `pg_monitor`
  (`pg_ls_logdir`); without it a role that may name the current files
  (`pg_current_logfile`: `pg_monitor` from 17) reads `--archive 0` only.
  Reading needs a superuser, or EXECUTE on `pg_read_binary_file` and
  `pg_stat_file`. Each refusal is `PERMISSION_DENIED`, exit 9. A file
  removed between the listing and the read is `NOT_FOUND`.
- gossms's `--agent` (SQL Server Agent's log) has no counterpart.

## Databases

The `db` group is gossms's read commands over `pg_database` (pgmo
`Server.Databases`, `Database.Size`, `SpaceByKind`, `TableSizes`). A
database name is matched **exactly**, case included, as `--database` and
libpq match it (`Radu` is not `radu`); not on the server is `NOT_FOUND`
(exit `8`). Sizes are bytes on disk shown in MB with two decimals; `db
space` and `db table-sizes` take `--unit kb|mb|gb` (default `mb`; `kb` as
integers), which the size columns' names end in. Every size is statted by
the server on each call.

- **`db list`**, one row per database by name: `name`, `oid`, `owner`,
  `encoding`, `locale_provider` (`libc`, `icu`, `builtin`), `collate`,
  `ctype`, `locale` (the ICU or builtin locale, NULL under libc),
  `tablespace`, `connection_limit` (`-1` none), `allow_connections`,
  `is_template`, `invalid` (an interrupted `DROP DATABASE`: it can only be
  dropped), `can_connect` (CONNECT held, connections allowed, not invalid;
  NULL when the privileges were not read), `size_mb`
  (`pg_database_size`), `comment`. Template databases are left out unless
  `--include-templates` (gossms's `--include-system`: PostgreSQL has no
  system databases; its templates are what a listing of the user's
  databases leaves out). gossms's `--state` has no counterpart.
- **`db info <name>`**, a record: the list's facts plus `icuRules`,
  `collationVersion`, `canConnect`, `sizeMb`, then `tablesMb`, `indexesMb`,
  `toastMb`, `otherMb` (as `db space`'s, read inside the database),
  `aclDefault` (the ACL was never set and reads as PostgreSQL's default)
  and `comment`. Named sets `settings` (`name`, `value`: what `ALTER
  DATABASE … SET` stored for every role) and `privileges` (`grantee`,
  `privilege`, `grantable`, `grantor`; `PUBLIC` for every role).
- **`db space <name>|--all`**, one row per database: `total`
  (`pg_database_size`), `tables` (tables' and materialized views' main
  data, free space and visibility maps, system catalogs included),
  `indexes` (every index's, TOAST indexes included), `toast`, `other` (the
  rest: sequences, files no relation owns; never negative). The cluster's
  shared catalogs are in no database's figures. Exactly one of `<name>`
  and `--all` (neither or both is `USAGE_ERROR`).
- **`db table-sizes <name>`**, one row per table, partitions included,
  system catalogs and `information_schema` left out: `schema`, `table`,
  `rows` (the planner's estimate, `reltuples`, NULL before the first
  VACUUM or ANALYZE — not a count), `total` (`pg_total_relation_size`),
  `data` (`pg_table_size`: TOAST included), `indexes`
  (`pg_indexes_size`). A partitioned table's own sizes are 0.
  `--sort-by total|rows|data|indexes` (largest first, ties by schema and
  name), `--top n` (default 20, `0` every table), `--schema <name>` (folded
  as an identifier: `Sales` keeps `sales`, `'"Sales"'` keeps `Sales`).
- **Access.** `pg_database_size` needs CONNECT on the database or
  `pg_read_all_stats`: without either, `db list` and `db info` show the
  size NULL with one warning naming the databases. `db info`'s space, `db
  space` and `db table-sizes` connect to the database itself (PostgreSQL
  has no `USE`), so they need it to take connections: under `--all` a
  database it cannot is a warning; named, it fails — `PERMISSION_DENIED`
  (exit `9`) without CONNECT, `NOT_FOUND` (exit `8`) for one closed by
  `ALLOW_CONNECTIONS false` or left invalid (gossms's not-`ONLINE`).
  `db info` stands with those fields NULL and a warning.
- **`db set <name>`** (§ Writing commands), one `ALTER DATABASE` per
  `--option`, `--parameter` and `--reset`, in that order. `--option
  KEY=VALUE`: `OWNER`, `TABLESPACE` (exact names), `ALLOW_CONNECTIONS`,
  `IS_TEMPLATE` (`ON|OFF`), `CONNECTION_LIMIT` (`-1` or more).
  `--parameter NAME=VALUE` and `--reset NAME` are the stored per-database
  defaults; a list value is comma-separated. Checked before the first
  statement: an unknown parameter is exit `8` (a dotted, extension name is
  let through), one with context internal, postmaster or sighup exit `11`,
  `TABLESPACE` or `ALLOW_CONNECTIONS=OFF` on the connection's own database
  exit `2`. Not one transaction: a refused statement leaves the earlier
  ones (exit `5`), and a database in use is `BLOCKED`. `--timeout` (default
  60, `0` none). Sets `planned_change` (`option`, `current`, `new`; dry
  run) or `change` (`option`, `before`, `requested`, `after`); NULL is a
  parameter not stored.
- **`db create <name>`**: `--owner`, `--template`, `--tablespace`,
  `--encoding`, `--locale-provider libc|icu|builtin`, `--locale`,
  `--lc-collate`, `--lc-ctype`, `--icu-locale`, `--icu-rules` (16+),
  `--builtin-locale` (17+), `--connection-limit`; one not given is the
  server's default. A name taken or over 63 bytes is exit `2`, a missing
  template exit `8`. Record: `name`, `owner`, `encoding`, `localeProvider`,
  `collate`, `ctype`, `locale`, `tablespace`, `connectionLimit`, `dryRun` —
  read back, or on `--dry-run` worked out from the template, with `sql`.
  Needs CREATEDB.
- **`db drop <name> --confirm <name>`**: a template database is `BLOCKED`,
  the connection's own exit `2`, and one in use `BLOCKED` unless
  `--close-connections` (`WITH (FORCE)`). Record, read before the drop:
  `name`, `oid`, `owner`, `tablespace`, `sizeMb`, `invalid`,
  `closeConnections`, `dryRun` (and `sql`), then `dropped`. gossms's
  snapshot, availability-group and last-backup checks have no counterpart
  (PostgreSQL records no backups).
- Not ported: gossms's `db files` (PostgreSQL keeps a directory per
  tablespace, not files a database lists) and `db log-usage` (the WAL is
  the cluster's, not a database's).

## Objects

The `object` group is gossms's discovery commands over the connection's
database (the profile's, or `-d`; the header's `DATABASE` names it — there
is no per-command database argument). They read pgmo's object search
(`Database.Search`, `SearchDefinitions`, `SearchColumns`) and each family's
read. Every role reads the catalog whole, so nothing is left out for want
of a privilege; a read the server refuses is `PERMISSION_DENIED` (exit
`9`).

- **Kinds** (`--type`, and every `type` column and field): `table`
  (partitioned ones and partitions too), `view`, `materialized_view`,
  `foreign_table`, `sequence`, `function`, `procedure`, `aggregate`,
  `trigger`, `type` (enum, composite, range, base — a table's row type and
  the array types are left out), `domain`, `schema` (listing only).
  gossms's `synonym` has no counterpart.
- **Object names.** `<object>` is `schema.name`, or `name` alone when one
  object has it (looked up in every schema, the system ones included:
  `pg_class` is `pg_catalog.pg_class`), or `database.schema.name` when the
  database is the connection's (else a usage error naming `-d`: PostgreSQL
  has no cross-database reference). Each part folds as the server folds
  an identifier — unquoted ASCII lower-cased, `"Quoted"` kept as is —
  never compared case-insensitively. A routine's overload is picked by its
  argument types, `name(int, text)`, resolved by the server
  (`to_regtype`: `int` is `integer`, an unqualified user type found on the
  search_path); a trigger, named per table, by `trigger ON
  [schema.]table`, as `DROP TRIGGER` spells it. `identity` (below) is
  accepted back as written. `--type` narrows to one kind when a name is
  another kind's too (a range type and its constructor functions). Two or
  more matches are `USAGE_ERROR` (exit `2`) listing each `kind identity`
  with how to pick one; none is `NOT_FOUND` (exit `8`) with up to five
  user objects whose names contain it, case ignored (`orders` suggests
  `"Orders"`), equal-but-for-case first. More than three parts, an empty
  part, an unclosed quote or argument list is `USAGE_ERROR`.
- **`object list`**, one row per object by kind (in `--type`'s order),
  schema, name: `schema` (NULL for a schema row), `name`, `type`,
  `identity` (`pg_identify_object`'s, schema-qualified whatever the
  search_path: `app.total(integer,pg_catalog.date)`, `audit on
  app."Orders"`), `table` (a trigger's), `is_system`, `extension` (the
  extension it belongs to). `--type` takes a list; `--schema` (equal) and
  `--name` (contains) fold as an identifier, no wildcards — a schema row
  matches either by its own name. Objects in the system schemas
  (`pg_catalog`, `information_schema`, `pg_toast`) and those schemas only
  with `--include-system`.
- **`object search <text> [--in name|definition|column]`**: `name`
  (default) — the objects `object list` lists, schemas aside, whose name
  contains the text folded as an identifier; `definition` — views,
  materialized views, functions and procedures whose definition contains
  the text **as written, case included** (a view's query as
  `pg_get_viewdef` renders it, a routine's body; a C or internal function
  has none); `column` — the columns of tables, views, materialized views
  and foreign tables whose name contains the text folded, adding `column`,
  `column_number`, `data_type`. `%` and `_` are literal. Rows: `schema`,
  `name`, `type`, then `identity` and `table`, or the column's. System
  schemas only with `--include-system`. Empty text is `USAGE_ERROR`.
  A name may be qualified, as in Find Object: `schema.name`, for a column
  `table.column` or `schema.table.column`; what is before a dot is matched
  exactly (folded), `app.` finds all of a schema, and more parts are
  `USAGE_ERROR`. A name holding a dot goes in double quotes.
- **`object describe <object> [--type <kind>]`**, a record: `schema`,
  `name`, `type`, `identity`, `oid`, `owner` (not a trigger's),
  `isSystem`, `extension`, `comment`, then per kind — table
  `partitioned`, `persistence`, `rowEstimate` (`reltuples`, NULL before
  the first ANALYZE), `partitionKey`, `partitionBound`, `inherits`,
  `tablespace`, `rowSecurity`, `forceRowSecurity`; view `checkOption`,
  `securityBarrier`, `securityInvoker`; materialized view `populated`,
  `rowEstimate`, `tablespace`; foreign table `server`, `options`,
  `partitionBound`, `inherits`; sequence `dataType`, `startValue`,
  `increment`, `minValue`, `maxValue`, `cache`, `isCycling`, `ownedBy`,
  `isIdentity`; function `language`, `returns`, `volatility`, `strict`,
  `securityDefiner`, `leakproof`, `parallel`, `settings`; procedure
  `language`, `securityDefiner`, `settings`; aggregate `returns`,
  `transitionFunction`, `stateType`, `finalFunction`, `combineFunction`,
  `parallel`; trigger `table`, `timing`, `events`, `updateColumns`,
  `level`, `function`, `enabled`, `isConstraint`, `hasCondition`,
  `inherited`; type `kind`, and `labels` (enum) or `subtype`,
  `multirange` (range); domain `baseType`, `notNull`, `default`,
  `collation`. Named sets — table: `columns`, `constraints`, `indexes`,
  `triggers`; view: `columns`, `triggers`; materialized view: `columns`,
  `indexes`; foreign table: `columns`; function, procedure, aggregate:
  `parameters`; composite type: `attributes`; domain: `constraints`.
  `columns`: `number`, `name`, `data_type`, `not_null`, `default`,
  `identity` (`ALWAYS`, `BY DEFAULT`), `generated` (the expression,
  `STORED` or `VIRTUAL` marked), `collation` (when not the type's),
  `primary_key`, `comment`. `constraints`: `name`, `type` (`PRIMARY KEY`,
  `UNIQUE`, `FOREIGN KEY`, `CHECK`, `EXCLUDE`, and from 18 `NOT NULL`),
  `columns`, `references` (`schema.table (cols)`), `on_delete`,
  `on_update`, `definition`, `validated`, `deferrable`. `indexes`: `name`,
  `method`, `unique`, `primary_key`, `key_columns`, `included_columns`,
  `predicate`, `constraint`, `valid`, `definition`. `triggers`: `name`,
  `timing`, `events`, `level`, `function`, `enabled`. `parameters`:
  `ordinal`, `name`, `mode` (`IN`, `OUT`, `INOUT`, `VARIADIC`, `TABLE`),
  `data_type`, `default`. gossms's `created`/`modified` have no
  counterpart (the catalog keeps no dates), nor its hidden-definition
  warnings. Types and expressions are rendered as the session's
  search_path shows them, as psql's `\d` does.
- **`object definition <object> [--type <kind>]`**, a record: `schema`,
  `name`, `type`, `identity`, `definition` (verbatim, § `text`) — a view's
  or materialized view's query (`pg_get_viewdef`), a function's or
  procedure's `CREATE OR REPLACE` (`pg_get_functiondef`), a trigger's
  `CREATE TRIGGER` (`pg_get_triggerdef`). The server's rendering, not the
  text as typed: PostgreSQL keeps a view parsed. Any other kind is
  `USAGE_ERROR` (exit `2`).
- **`object dependencies <object> [--direction uses|used-by|both]
  [--depth n] [--type <kind>]`**, a record — `schema`, `name`, `type`,
  `identity`, `direction`, `depth` — and the set `dependencies`, one row
  per edge as `DROP` sees them (pgmo's `Dependencies`/`Dependents`:
  `pg_depend`, and `pg_shdepend` for roles and tablespaces): `direction`,
  `level`, `via` (the object at the level before, `identity` form),
  `type` and `identity` (`pg_identify_object`'s), `kind` (`normal`,
  `auto`, `internal`, `extension`, `owner`, `privilege`, …), `part` and
  `via_part` (the piece of each end the edge is recorded on, its type
  first: `table column sales.orders.id`, `trigger audit on sales.orders`,
  `rule "_RETURN" on sales.big`). `uses`: what the object depends on;
  `used-by`: what depends on it; `both` (default) lists `uses` first.
  `--depth` 1–5 (default 1, else `USAGE_ERROR`) follows the edges out
  breadth first; an object reached twice is followed once; a role or
  tablespace is listed, not followed. A view reading three columns is
  three edges. What the server does not record is not listed: a PL/pgSQL
  body's references (a SQL-standard `BEGIN ATOMIC` body's are), anything
  on initdb's objects. Every role reads it all.
- **`object indexes <object> [--fragmentation] [--unit kb|mb|gb]`** — a
  table (partitioned too) or materialized view, else `USAGE_ERROR`. The
  record, then the set `indexes`, by name: `name`, `method`, `unique`,
  `primary_key`, `constraint` (the one it backs), `key_columns`,
  `included_columns`, `predicate`, `valid`, `size_<unit>`, then
  `pg_stat_all_indexes`' counters since the last reset (any role):
  `scans`, `last_scan` (16 and later; NULL before and for never),
  `tuples_read`, `tuples_fetched`. A partitioned table's own index has no
  storage and no counter row: size 0, counters NULL. With `track_counts`
  off for the connection nothing is counted, and a warning says so.
  `--fragmentation`
  adds each B-tree's `pgstatindex` (it reads every page, so it is off by
  default): `avg_leaf_density_pct`, `leaf_fragmentation_pct`,
  `leaf_pages`, `deleted_pages`; NULL for other methods. It needs the
  `pgstattuple` extension in the database (`UNSUPPORTED`, exit `11`,
  hinted, without it) and a superuser or `pg_stat_scan_tables`
  (`PERMISSION_DENIED`, hinted; a `missing_permissions` row).
- **`object stats <object>`** — a table or materialized view. The record
  adds `rowEstimate` (`reltuples`, NULL before the first ANALYZE),
  `lastAnalyze`, `lastAutoanalyze`, `analyzeCount`, `autoanalyzeCount`,
  `modifiedSinceAnalyze` (`pg_stat_all_tables`). Set `columns`, one row
  per column and `inherited` value (pgmo's `ColumnStatistics`,
  `pg_stats`): `number`, `column`, `inherited` (the statistics of the
  table with its children or partitions — a partitioned table has only
  those), `null_frac`, `avg_width`, `n_distinct` (above 0 a count, below
  minus a fraction of the rows), `correlation`, `common_values`,
  `histogram_bounds` (the lists' lengths), `statistics_target` (-1 the
  default). Set `statistics`, one row per extended statistics object
  (`CREATE STATISTICS`; `pg_stats_ext`): `schema`, `name`, `kinds`,
  `columns` (columns and expressions), `statistics_target`, `built`,
  `inherited`, `ndistinct` and `dependencies` (as the server prints them,
  keyed by column number), `common_values`. What the role may not read —
  a column without SELECT, an object on a table whose owner's role it is
  not in, anything under row security — and what was never analyzed have
  the statistics columns NULL, each cause warned with its count.

## Running SQL

`query run` runs the script on one session, as a query window does:
temporary tables, prepared statements and `SET` carry across its statements,
and nothing carries across calls.

1. The script is read and classified (§ Safety), and checked against
   `--allow` (default `read`) and the profile's ceiling **before anything
   connects**: a refused script never reaches the server (`BLOCKED`, exit 7,
   naming each statement that is too high and why). `--dry-run` answers the
   same classification and check, and connects to nothing.
2. A script above `read` checks the audit log is writable first (§ Audit
   log).
3. It connects — read-only when the run is held at `read` (§ Safety) —,
   opens a session in the database, and sends each statement
   through the extended protocol, results in text format. The rows stream
   to the output Sink as they arrive, so the output limits bound memory
   (§ Limits).
4. **The first statement that fails stops the script**, with a warning
   naming how many statements were sent: inside a transaction block
   PostgreSQL rejects everything after an error anyway, and outside one,
   running on is how a half-applied script happens. There is no
   `--continue-on-error`.
5. `--timeout <sec>` (default 60, `0` none) bounds the run; the statement
   running is cancelled on the server (`TIMEOUT`, exit 6). Ctrl+C cancels it
   the same way (`CANCELLED`, exit 130).

Server errors are `SQL_ERROR` (exit 5) with their SQLSTATE, severity, script
line, detail and context; `42501` (insufficient privilege) is
`PERMISSION_DENIED` (exit 9). A connection lost mid-run is
`CONNECTION_FAILED`. Notices (`RAISE NOTICE`), `LISTEN` notifications and each
statement's command tag are `messages`.

### Transactions

`--transaction <auto|rollback|commit>`:

- `auto` (the default): each statement commits itself, unless the script
  opens its own block.
- `rollback`: `BEGIN` before the script, `ROLLBACK` after it, whatever
  happened. `rowsAffected` says what the change would touch. PostgreSQL's
  DDL is transactional, so `--allow ddl --transaction rollback` tries a
  migration and leaves nothing behind.
- `commit`: `BEGIN`, the script, then `COMMIT` only when every statement
  succeeded; otherwise `ROLLBACK`.

The record's `transaction` field says what happened: `committed`,
`rolled-back`, or `ended-by-script` — the block found closed after the run,
reported as `SQL_ERROR` because the changes may have been committed (the
script cannot end it: see below; a procedure called inside a block cannot
`COMMIT`), or `unknown` — the connection was lost before the server answered
`COMMIT`, reported as `CONNECTION_FAILED`: all of it was kept or none.

Under `rollback` or `commit` the script is refused (`BLOCKED`) when it
controls transactions itself (`BEGIN`, `START TRANSACTION`, `COMMIT`, `END`,
`ROLLBACK`, `ABORT`, `PREPARE TRANSACTION`, `COMMIT`/`ROLLBACK PREPARED`) —
`SAVEPOINT`, `RELEASE` and `ROLLBACK TO SAVEPOINT` stay inside the block and
are allowed — or holds a statement PostgreSQL refuses in a transaction block
(`VACUUM`, `CREATE`/`DROP DATABASE`, `CREATE`/`DROP TABLESPACE`, `ALTER
SYSTEM`, `… CONCURRENTLY`, `REINDEX SYSTEM`/`DATABASE`, `CLUSTER` of every
table, `DISCARD ALL`, `CREATE`/`DROP SUBSCRIPTION`, `ALTER SUBSCRIPTION …
REFRESH`, `ALTER DATABASE … SET TABLESPACE`).

`nextval` and `setval` advance their sequence outside any transaction: a
rolled-back run that called one warns that the values it took are gone.

`--max-rows-affected <n>` (`query run` only) wraps the script the same way and
commits only when every statement succeeded and `rowsAffected` is at most `n`;
over it the transaction is rolled back and the answer is `BLOCKED`, exit 7.
With `--transaction rollback` it rolls back either way. It trusts the command
tags' counts, so it refuses (exit 7) a script they do not cover:

- **Before connecting**: `DO`, `CALL`, a function that is not a built-in, an
  `EXECUTE` of a statement not prepared in the script; anything flagged
  `uncounted` — a write in a `WITH` or a `COPY (…)`, or under `EXPLAIN
  ANALYZE`, `TRUNCATE`, `DROP TABLE`, `DROP … CASCADE`, `DROP OWNED`, an
  extension's DDL, `ALTER TABLE` that drops a column or changes its type or
  expression, a large-object write; and, beside a write, `rewires-writes` DDL
  (`CREATE TRIGGER`/`RULE`, enabling or disabling one, adding a foreign key,
  attaching, inheriting, renaming, `SET SCHEMA`), which the next check would
  miss.
- **After connecting, before the script is sent**: each written table with an
  enabled trigger or rule the write fires, or referenced by a foreign key
  whose `ON DELETE`/`ON UPDATE` action for it is `CASCADE`, `SET NULL` or `SET
  DEFAULT`. Without `ONLY`, its partitions' and children's row triggers and
  referencing keys count too, and an `UPDATE` of a partitioned table counts as
  an insert and a delete there (a row may move). A view, a foreign table and
  an unknown name the script does not create first are refused. A name without
  a schema is looked for in every schema, so a same-named table elsewhere can
  refuse a write.

Rows a script puts in a table it creates by `CREATE TABLE … AS`, `SELECT INTO`
or `REFRESH MATERIALIZED VIEW` are not in `rowsAffected`, and are not limited.

### Parameters

`--param n=value:type` (repeatable; `query run`, `plan estimated`, `plan
actual`) binds `$n` of the script as a parameter of type `type`, through the
extended protocol's Bind, so a value is never pasted into the SQL:

```bash
pgms query run -p dev --file by-id.sql --param 1=42:int4 --param "2=O'Brien:text"
```

- The number runs to the first `=` (a leading `$` is optional), the type
  starts after the last `:`, so a value may contain both
  (`1=2026-01-02 10:00:00+01:timestamptz`).
- **The script is one statement** — the protocol binds one statement's
  parameters — and the `$n` it uses (outside literals, comments and quoted
  identifiers) are exactly the `--param`s given: a missing or an unused one
  is `USAGE_ERROR`, before connecting. The script is classified as written.
- The type is any type name SQL accepts (`int4`, `timestamptz`, `text[]`, a
  domain, `public.my_type`), resolved on the run's session by
  `to_regtype`, so the search_path the script sees finds it. A name that
  names no type is `NOT_FOUND` (exit 8), one the server cannot parse
  `USAGE_ERROR`. **No length, precision or scale**: the server binds a
  parameter by type alone, so `numeric(9,2)` would round nothing — it is
  refused offline.
- The value is the type's text input, read by its input function on the
  server; a value it refuses is `SQL_ERROR` (`22P02` and the like) and
  nothing ran. There is no NULL value: write `NULL` in the script.
- **Dates are ISO 8601**: a type that is or holds (through a domain, array,
  range, multirange or composite) `date`, `timestamp` or `timestamptz`
  refuses a value with a numeric date other than `YYYY-MM-DD`
  (`01/02/2026`, `02.01.2026`, `26-01-02`), since the server reads those by
  the session's `DateStyle`. A number run after `:` is a time's seconds or
  zone and is not checked.
- **`money` is refused**, held in another type too: its input reads
  separators and the currency sign by `lc_monetary`, so `12.50` can be 1250.
  Bind `numeric` and cast in the SQL (`$1::numeric::money`).
- The audit log records each value as `sha256:<hex>` (§ Audit log).

## Checking SQL

`query parse` is gossms's (`SET PARSEONLY ON`) without the mode: PostgreSQL
has none. Each statement goes to the server as the extended protocol's
Parse message (with Describe), on the unnamed statement, and is never bound
or executed. So it needs no `--allow`, and the profile's ceiling does not
apply; `detectedClass` says what running it would need.

- **What is checked.** The syntax of every statement. A statement the
  server plans — `SELECT`, `INSERT`, `UPDATE`, `DELETE`, `MERGE`, `VALUES`,
  and the query inside `EXPLAIN`, `CREATE TABLE … AS`, `DECLARE` and `CALL`
  — also has its names and types resolved, as `PREPARE` does: a missing
  table or column is an error here, unlike gossms's. Every other statement
  (`CREATE`, `ALTER`, `SET`, `DO`) is checked for syntax alone: `CREATE
  TABLE t (a nosuchtype)` passes.
- **Nothing runs**, so a statement that uses a table the script creates
  earlier fails (`42P01`); the error's hint says so.
- **Every statement is checked**, the ones after an error too, so every
  error comes back in one call, each a `SQL_ERROR` with its script line.
  A psql meta-command or `COPY … STDIN`, which `query run` refuses, is an
  error too (§ SQL input).
- `$n` needs no `--param`: the server infers each parameter's type from
  where it is used, as for `PREPARE` without types (`SELECT $1` passes, as
  text).

## Execution plans

PostgreSQL's plans are `EXPLAIN`'s: the query editor's Estimated Execution
Plan and Include Actual Execution Plan (`docs/decisions.md` § Query window
plans), on the command's own session. Each statement `EXPLAIN` takes —
`SELECT`, `INSERT`, `UPDATE`, `DELETE`, `MERGE`, `VALUES`, `WITH`, `TABLE`,
`EXECUTE`, `DECLARE`, `CREATE TABLE` or `MATERIALIZED VIEW … AS` — is
explained in a transaction
that is then rolled back: a block of its own, or a savepoint (`pgms_explain`)
inside `--transaction`'s. A message names each plan (`Plan 1: SELECT planned,
not executed.`).

`plan estimated` sends each such statement under `EXPLAIN` and runs
nothing; every other statement (`CREATE TABLE`, `CREATE VIEW`, `SET`,
`PREPARE`, and `REFRESH MATERIALIZED VIEW`, which has no plan) is
skipped, with a message. So it needs no `--allow` and the profile's ceiling
does not apply, whatever the script does; `detectedClass` says what running
it would need.

- A statement that uses a table the script creates earlier, or a setting a
  skipped `SET` would have made, is planned without it: the first fails
  (`42P01`, with a hint), the second plans under the session's defaults.
- **`--param`** binds `$n` of a one-statement script as `query run` does
  (§ Parameters): the plan is the one for those values. gossms has none, for
  a SQL Server reason.
- The role needs the privileges the statements would: `42501` is
  `PERMISSION_DENIED`, exit 9.
- **`--hypothetical-index <ddl>`** and **`--hide-index <name>`** (`plan estimated`
  only, both repeatable) are the TUI's What-If Index: the script is planned
  twice, as things are and then as if those indexes existed, or did not, through
  the `hypopg` extension on the command's own session. Nothing is built or
  dropped, so the class stays `read`. The format's sets, `planJson` and
  `--plan-file` are the second plan's; two sets come before them:
  `cost_comparison` — `stmt`, `cost_before`, `cost_after`, `change_pct` (NULL from
  a cost of 0); `whatif_indexes` — `n`, `kind` (`hypothetical` or `hidden`),
  `index` (as given), `used` (a hypothetical index by any second plan, a hidden
  one by any first), `size_bytes` (HypoPG's estimate; NULL for a hidden index and
  on a partitioned table), `plan_name` (what the plan calls it), `extends` (of a
  suggested index, the existing ones it could replace; else NULL).
  Anything but `CREATE INDEX` is `USAGE_ERROR` before connecting; HypoPG takes
  B-tree, hash, BRIN and bloom. Without the extension, or below 1.4.0 with
  `--hide-index`, `UNSUPPORTED`, exit 11; an unknown index to hide is
  `NOT_FOUND`. The role needs `SELECT` on each table indexed.
- **`--suggest-indexes`** (`plan estimated` only) is the TUI's Suggest Indexes:
  pgMS looks for the indexes itself, for a script of one statement, and answers
  as if they had been given, their `kind` being `suggested`. Each is a B-tree
  index the plan uses that takes at least 20% off the estimated cost;
  `whatif_indexes` is empty, and the plan the one as things are, when there is
  none. The messages say what was tried and what an estimate leaves out. Not
  with the other two (`USAGE_ERROR`); more than one statement is
  `GENERAL_ERROR`; without the extension `UNSUPPORTED`, exit 11.
- **`--plan-format summary`** (default), three named sets:
  `statements` — `n`, `leader` (the statement's first keyword), `cost` (the
  root's total cost), `est_rows` (the root's), `actual_rows` (over every
  loop), `planning_ms`, `execution_ms`, `warnings` (its nodes'), `text` (one
  line, cut to 200 characters) — a utility statement (the `NOTIFY` a rule
  adds, a `CREATE TABLE IF NOT EXISTS … AS` of a table that exists) has no
  plan: `text` is its name, `cost` 0, `est_rows` NULL;
  `operators` — every node (`--top <n>` keeps the n costliest), highest own
  estimated cost first across all statements (the plan viewer's ranking,
  `explain.Plan.Rank`): `stmt`, `node` (its preorder id, the root 0),
  `operation` (as `EXPLAIN`'s text names it: `Hash Left Join`,
  `HashAggregate`), `label` (with what it reads: `Index Scan using i on t`),
  `relation`, `index`, `cost_pct` (its own cost's share of its statement's),
  `est_rows` (per loop), `actual_rows` (over every loop), `loops`, `own_ms`
  (its time less its children's), `total_ms` (with them), `parallel`
  (Parallel Aware), `warnings` (the plan viewer's: most time, worst row
  estimate, a large sequential scan, a spill), `misestimate` (actual rows
  per loop more than 10× the estimate, either way; NULL on a node that did
  not run);
  `warnings` — `stmt`, `node`, `operation`, `warning`. gossms's
  `missing_indexes` has no PostgreSQL counterpart; `--suggest-indexes` is
  pgMS's own. The actual columns are
  NULL on an estimated plan, and so are `planning_ms` and `execution_ms`
  (`EXPLAIN` without `ANALYZE` reports neither).
- **`tree`**: one set, `tree`, every node in preorder statement by
  statement, with `depth` and `parent` (node id) before the operator columns
  — a column, since text keeps each row on one line.
- **`json`**: the plan document as the verbatim field `planJson` — one
  `EXPLAIN (FORMAT JSON)` array, an entry per statement led by its `Query
  Text` (a utility statement's is its bare name), as the plan viewer holds
  it. gossms's `xml`.
- **`text`**: the verbatim field `planText`, the plan as `EXPLAIN`'s text
  format writes it, a statement after another.
- **`--plan-file <path>`** writes the JSON document, UTF-8, exactly as the
  plan viewer's Save does; the plan viewer opens it. An existing file is
  `USAGE_ERROR` before connecting unless `--force`. It is written only when
  the command succeeds; otherwise a warning says it was not.
- No plan at all (a script of `SET`s) is a warning, `statementCount` 0.

`plan actual` runs the script as `query run` does, and everything `query
run` checks applies unchanged: the class against `--allow` and the ceiling,
`--transaction`, `--param`, stop at the first failing statement,
`--timeout`, `--dry-run` (§ Running SQL, § Transactions). What differs is
PostgreSQL's:

- **Each statement `EXPLAIN` takes runs under `EXPLAIN (ANALYZE, BUFFERS,
  TIMING, SUMMARY)`, with `IO` from PostgreSQL 19, and is rolled back.** It really executes — the plan has
  its actual rows, loops and times — and what it changed is undone, as the
  query editor's actual plan is. `EXPLAIN ANALYZE` returns the plan instead
  of the rows, so the rows are not returned (`query run` is for them), and
  an explained statement adds nothing to `ROWS_AFFECTED`.
- **A write still needs `--allow write`**: a trigger or a function it calls
  can act outside the transaction (`dblink`, a sequence's `nextval`), and the
  classifier does not trust the rollback.
- **Every other statement runs as `query run` runs it and keeps its
  effect** (`CREATE TABLE`, `SET`, `DO`): a `CREATE TEMP TABLE` before the
  `INSERT` it plans is there; under `--transaction commit` such statements
  are committed, the explained ones still rolled back. Set `result_sets`,
  after the format's sets: `n`, `rows`, `columns` (comma-separated), one row
  per set those statements returned (a `SHOW`).
- The formats are `plan estimated`'s, the actual columns filled. A failed or
  timed-out run answers the plans of the statements before it.

## Scripting

`script object` and `script db` answer the text Object Explorer's Script As
generates — the same table (`internal/scripting`) and pgmo's default script
options (schema-qualified names, owner, comments, privileges) — so the
script equals what the TUI's Script <Object> as ▸ <verb> ▸ File... writes
for the same object. Nothing is run; both are class `read`.

- **Kinds** (`script object`): table, view, materialized view, foreign
  table, sequence, function, procedure, aggregate, trigger, type, domain —
  the objects the `object` commands resolve (§ Objects: `schema.name`, an
  overload as `f(int, text)`, a trigger as `trg ON schema.table`; `--type`
  narrows an ambiguous name), in the connection's database (`-d`). A
  constraint, index, policy, rule or statistics object is not resolved
  (`NOT_FOUND`): its table's CREATE carries it. Schemas, extensions and the
  cluster-wide objects (roles, tablespaces) are not covered.
- **`--as`** (default `create`): `create`, `alter`, `drop`,
  `drop-and-create`, `select`, `insert`, `update`, `delete`, `execute`,
  `refresh`, `vacuum`, `analyze`, `reindex`, each where Object Explorer
  offers it — every kind `create`, `drop`, `drop-and-create`; `alter`
  (`CREATE OR REPLACE`) a view, function, procedure, aggregate or trigger;
  `select`/`insert`/`update`/`delete` a table, view or foreign table;
  `select` a materialized view or a function (its call); `execute` (`CALL`)
  a procedure; `refresh` a materialized view; `vacuum`, `analyze`,
  `reindex` a table or materialized view. A verb the kind lacks is exit 2,
  the message listing the kind's verbs. A system object (`pg_catalog`,
  `information_schema`) offers only `select` or `execute`: initdb created
  it, so its CREATE or DROP is a script no one runs; a system trigger,
  sequence, type, domain or aggregate offers nothing (exit 2). `script db`
  takes `create`, `drop`, `drop-and-create`.
- **`script db <name>`** is the database's own script — encoding, locale,
  tablespace, options, owner — the name matched exactly (`NOT_FOUND`, exit
  8, otherwise). Its CREATE opens with a comment that it runs outside a
  transaction block, from a session on another database.
- **`script db <name> --objects`** scripts the database's objects instead
  (pgmo's `ScriptDatabaseObjectList`, via `scripting.DatabaseObjects`, as
  Generate Scripts does): one script that replays into an empty database,
  in pgmo's creation order. `--include-permissions` adds every object's
  GRANTs and the database's default privileges; it needs `--objects`, as
  `--as` other than `create` is incompatible with it (both exit 2, before
  connecting). The named database is read through its own pool, so it need
  not be the connection's. The script opens with a header naming what is
  not scripted (data, the database itself, roles and tablespaces, system
  objects, extension members, sequences' current values), then pgmo's
  session settings. `objects` counts the objects scripted — not the
  entries that restate part of another (a shell type, a dummy view, a
  sequence's OWNED BY, a detached default, operators added to an existing
  operator family, default privileges), nor those that could only
  be a comment, which the record's `notes` lists. pgmo's warnings (each
  dependency loop broken) are in the header and the envelope's `warnings`.
- **Output.** No script carries a database context: PostgreSQL has no
  `USE`. In text the script prints after the record under `=== SCRIPT (n
  lines) ===`, line breaks kept and uncut by `--max-col-width`; in JSON it
  is one string.
- **Refusals.** pgmo's errors map as every read's: a definition the role
  may not see (`ErrDefinitionHidden`) is
  `PERMISSION_DENIED`, exit 9; what pgmo or the server version cannot
  script is `UNSUPPORTED`, exit 11.
- **`--script-file <path>`** also writes the script, as the TUI's File...
  does: the text exactly, UTF-8, LF line ends, replaced atomically. An
  existing file is `USAGE_ERROR` before connecting unless `--force`; nothing
  is written when the script fails. It is not `--out-file`, which is for
  rows.

## Data

`data top`, `data sample`, `data count`, `data profile` and `data export`
(the reads; `data import` is below) compose SELECTs over a table, view, materialized view or foreign table
(partitions and partitioned tables are tables) and run them on a query
session, as `query run` would: cells are the grid's text, JSON types them,
`--max-rows` and `--out-file` apply. They are class `read`; the role needs
SELECT on the object (or on the columns read) and USAGE on its schema
(`42501` is `PERMISSION_DENIED`, exit 9, hinted so), and row-level security
applies. The object resolves as § Objects' do, in the connection's database;
a sequence, function or other kind is exit 2 naming its kind, anything else
`NOT_FOUND`, exit 8. An unpopulated materialized view is the server's
`SQL_ERROR`.

- **`data top`** is the TUI's Select Top 1000 Rows (`SELECT *` … `LIMIT
  n`) with `--rows` (default 100; 0 returns the columns alone). `--columns
  a,"Order Date"` lists column names, each folded as an identifier
  (unquoted lower-cased, `"Quoted"` kept; `pgsql.SplitIdentifiers`) and
  matched exactly to the object's columns, then sent quoted where needed in
  the catalog's spelling. A name matching none is `NOT_FOUND`, exit 8,
  naming those that contain it (ASCII case ignored) or every column; a
  column named twice, or a malformed list, is exit 2. `--rows` above
  `--max-rows` needs `--max-rows 0` or `--out-file` to show every row.
- **`data sample`** is `data top` with `ORDER BY random()`: a uniformly
  random `--rows` of the rows `--where` keeps, different on every call. It
  reads and sorts all of them (a full scan); `TABLESAMPLE` is not used — it
  samples pages, returns nothing on a small table and refuses a view.
- **`data profile`** is one aggregate SELECT (one per 100 columns) answered
  as set `columns`: `column`, `type`, `rows` (those `--where` keeps),
  `nulls` (`count(*) - count(c)`, which a composite whose fields are all
  NULL does not fool), `null_pct` (two decimals, NULL with no rows),
  `distinct`, `min`, `max`, `min_len`, `max_len`. What a column gets is
  what the server accepts for its type, asked first by preparing each
  aggregate on the session (`Session.Parse`: parsed, never run, no row
  read; a refusal is SQLSTATE `42883`): `distinct` is `count(DISTINCT c)`,
  `min`/`max` `min(c)`/`max(c)` where the type sorts (`point[]` prepares and
  then fails) or else `bool_and`/`bool_or` (boolean's),
  `min_len`/`max_len` `char_length` (characters: text, `char(n)` without
  its padding, `name`) or else `octet_length` (bytes: `bytea`, bit
  strings). So json, `point` and `xml` get `rows` and `nulls` alone, `uuid`
  and ranges `distinct` without `min`/`max`, and `bytea` `min`/`max` from
  18 — the server's version and extensions decide, not a type list. Any
  other refusal (`42501`) fails the profile. `--top-values n` adds set
  `top_values`: each column with `distinct`, its `n` most frequent values
  (NULL counts as one) by count, then value, one `SELECT … GROUP BY …
  LIMIT n` per column. `count(DISTINCT)` sorts every column, so on a large
  table narrow it with `--columns` or `--where`. `sql` is the aggregate
  SELECTs, `;` after each.
- **`data count`** is `SELECT count(*)`, exact. `--approximate` reads the
  planner's estimate (`pg_class.reltuples`, pgmo's `RowEstimate`; no scan,
  no session) and refuses `--where`, a view and a foreign table (exit 2);
  before the first VACUUM, ANALYZE or CREATE INDEX (a partitioned table's:
  ANALYZE of the table itself) `rows` is NULL with a warning.
- **`data export`** writes every row to `--out-file`, which it requires
  (exit 2 without, before connecting); the extension is the format (§
  `--out-file`). Give an object — `SELECT *` of it with `data top`'s
  `--columns`, `--where` and `--order-by` and no LIMIT — or the SQL in
  `--sql`/`--file`/`--sql-base64` (with `--param` as `query run`'s), which
  runs as `query run` held at `read`: a script above read is `BLOCKED`,
  exit 7, before connecting, its hint pointing at `query run --allow`; the
  run stops at the first failing statement. Every result set goes to the
  file. An object together with SQL, or `--columns`/`--where`/`--order-by`
  without an object, is exit 2. A failed export leaves an existing file as
  it was.
  An object's dates, intervals and floats are written the same way whatever
  the database's `DateStyle`, `IntervalStyle` and `extra_float_digits` (ISO,
  `postgres`, shortest exact), so the file loads back anywhere; SQL's result
  follows the session's own settings.
- **`data import <table>`** loads `--in-file` into a table through `COPY …
  FROM STDIN` (pgmo `Database.CopyFrom`). It is class `write` (§ Writing
  commands); `--truncate-first` makes it `ddl`. The file is what `data
  export` writes, one result set: `.csv`/`.tsv` with a header row, read with
  the writer's NULL convention (an empty field NULL, `""` the empty string),
  or pgms's `.jsonl`. A UTF-8 byte order mark is dropped. `.json` is
  refused: export to `.jsonl`. `--in-format` names the format for
  `--in-file -` (stdin, not with `--password-stdin`) or another extension. A
  second result set, a wrong field count or a malformed field is exit 2
  naming the line, and so is a `.jsonl` with rows or text missing: its
  `_summary` says a limit cut the rows or the command failed, or a cell ends
  as `--max-col-width` cuts one. No `_summary` at all is a warning. Only a
  table (partitioned included) is loaded.
  - **Columns.** Matched by name, exactly; a name the table lacks, or given
    twice, is exit 2. Generated columns in the file are skipped with a
    warning, so an export loads back; columns the file lacks take their
    defaults. An identity column in the file keeps the file's values,
    `GENERATED ALWAYS` too, and a warning says its sequence did not move.
    Set `columns`: `file_column`, `column`, `type`, `action` (`load`,
    `skipped (generated)`, `default`).
  - **Values** go as text and the server parses each as its column's type.
    A refused one (SQLSTATE class 22) is exit 2, `line n, column c: …`, `n`
    the file's line. A constraint violation is `SQL_ERROR`, its hint naming
    the line when the server names the row. In `.jsonl`, a `json`/`jsonb`
    column takes its cell's JSON as written — except `null`, which is SQL
    NULL: the export writes a jsonb `null` and NULL alike. A one-column CSV
    writes NULL as `""`, so its `""` cells load as empty strings, with a
    warning.
  - **The load** is one statement, all or nothing (`rows` `0` on failure).
    Constraints are checked and triggers fire. It needs INSERT on the columns
    loaded; a table with row-level security takes no `COPY FROM` from a role
    subject to it. `--timeout` (default 60 s) bounds the load, not the
    catalog reads before it.
  - **`--truncate-first`** runs `TRUNCATE TABLE` in the load's transaction,
    so a failed load keeps the old rows. It needs `--allow ddl`, TRUNCATE on
    the table and `--confirm` with the table exactly as given (`BLOCKED`,
    exit 7, before connecting). There is no CASCADE: a table referenced by a
    foreign key is refused by the server.
  - **`--dry-run`** reads the whole file, counts `rows` and loads nothing;
    `sql` is the TRUNCATE (if any) and the COPY statement. Values are not
    checked: only the server parses them, on a load.
- **Fragments.** `--where` is spliced as `WHERE (<expr>` + line break +
  `)`, `--order-by` (top, export) as `ORDER BY <list>` with the next clause
  on a new line, so a trailing `--` comment ends at its line. A fragment
  that is blank or leaves a string, quoted name, dollar quote or block
  comment open is exit 2. The composed SELECT must classify (§ Safety) as
  one read `SELECT` with no `;` outside a literal or comment and no flag,
  else `BLOCKED`, exit 7, before connecting — the record names the
  statements found: a second statement, `FOR UPDATE`/`FOR SHARE`, `nextval`
  or a function that is not a built-in read cannot slip in. `data profile`
  checks each SELECT it sends. What the condition reads is the role's
  privileges' business.

## Monitoring

`monitor` reads what the server is doing — pg_stat_activity, pg_locks'
blockers and pg_stat_statements, through pgmo, the TUI's Activity Monitor's
and Top Queries' reads. Every `monitor` command is `read` but `kill`, `admin`.

- **Permissions.** Any role may run them. Without `pg_read_all_stats` (or
  the privileges of the role concerned) the server shows another role's
  session with its pid, database, role and application only: the row is
  kept, `details_hidden` true, state, wait and query NULL, and a warning
  counts them — unlike gossms, which refused without VIEW SERVER STATE,
  since the session DMVs then hid the other sessions entirely. Its blockers
  are found all the same (pg_locks is not filtered). In `top-queries`
  another role's statements keep their counters and lose `query` and
  `query_id`, warned. `agent context` lists `pg_read_all_stats` for all
  four.
- **`-d` is the connection.** pg_stat_activity is cluster-wide: every
  database's sessions, whichever `-d` reaches. The filters naming a
  database are `--session-database` (`sessions`) and `--statement-database`
  (`top-queries`); `top-queries` reads pg_stat_statements through the
  connection's database. Names match exactly.
- **Times** are against the server's clock at the read
  (`statement_timestamp()`, pgmo's `Session.SampledAt`), never the
  client's: `xact_ms` how long the transaction has been open, `query_ms`
  how long the running statement has run (NULL when the session runs
  none).
- **`sessions`.** Client sessions by pid, the CLI's own left out;
  `--include-system` adds the server's own processes. `client` is
  `address:port`, `[local]` for a Unix socket. `blocked_by` is
  `pg_blocking_pids`, comma-separated: the holders of the lock it waits for
  and the waiters queued ahead of it; 0 is a prepared transaction. `query`
  is the running statement or an idle session's last, cut at
  `track_activity_query_size`. `--active` (state `active` or a fastpath
  call; a hidden session is left out, warned), `--session-database`,
  `--role` (gossms's `--login`) and `--application` (`--program`) filter.
- **`blocking`.** pgmo's `BlockingTree` over every process, as rows: each
  chain's head, then the processes waiting on it, depth first, by pid;
  chains by head pid. PostgreSQL's waits form a graph — a process waits on
  every holder and every waiter queued ahead — but each is listed once,
  under the blocker nearest a head (the lowest pid of several),
  `blocked_by` naming them all: a queue on one lock is its holder at depth
  0 and every waiter at depth 1. A cycle — a
  deadlock before `deadlock_timeout` breaks it — is headed by its lowest
  pid, `cycle` true on its members only. A head not read (pid 0, a
  prepared transaction; or ended between) has NULL details.
- **`waits`.** PostgreSQL keeps no cumulative wait times
  (`sys.dm_os_wait_stats` has no counterpart), so this samples: one
  pg_stat_activity read, or with `--interval n` (1–300) one a second for
  n seconds, n+1 reads, averaged. It counts the processes at work by
  `wait_event_type`/`wait_event`, a working one waiting on nothing as CPU —
  `internal/activity`'s count, the TUI's Waits chart's — so `sessions` is
  average active sessions. `--all` adds the idle processes on what they
  idle in (Client: ClientRead, Activity's main loops), gossms's benign
  waits. Record `since` (first read), `elapsedMs` (to the last), `samples`.
  Set `waits` most sessions first, `--top` (default 20, 0 all); `pct` is of
  every process counted. Set `categories` by `wait_event_type` (CPU for
  none): every type the Waits chart plots, 0 when unseen, and any other
  seen. A hidden session cannot be counted: warned with the most one read
  left out. Ctrl+C during `--interval` is exit 130.
- **`top-queries`.** pg_stat_statements' `Top`, one row per statement per
  role, database and nesting level, totals since `stats_since` (1.11+);
  record `rankedBy`, `extensionVersion`, `track`, `trackPlanning`, `max`,
  `deallocations`, `statsReset`. `--by` `total-time` (execution and
  planning; default), `mean-time`, `calls`, `rows`, `shared-blocks`,
  `blocks-read`, `temp-blocks` — the TUI's Order selector; gossms's `--avg`
  has no counterpart beyond `mean-time`. `--top` at least 1 (default 20).
  Times in ms, three decimals. The extension missing from the connection's
  database, or the module from `shared_preload_libraries`, is
  `UNSUPPORTED`, exit 11, the message naming which and the hint where to
  connect. An unknown `--statement-database` is exit 8. Evictions since the
  reset (`deallocations`) are warned: those statements' history is gone.
- **Not ported.** `monitor querystore`: PostgreSQL has no Query Store
  (pg_stat_statements is the one history; it has no time windows or
  plans). `monitor deadlocks`: PostgreSQL records a deadlock only in the
  server log (`server log --search deadlock`).
- **`kill <pid>`.** A writing command (§ Writing commands), `admin`, with
  `--confirm <pid>` exactly as given. `pg_terminate_backend`, or with
  `--cancel` `pg_cancel_backend`: the statement fails, the session stays.
  The session is read first and returned as the set `session` (`sessions`'
  columns): gone is exit 8; a server process (`backend_type` other than
  `client backend`) exit 7; the command's own session exit 2 — nothing sent
  in each case. `signalled` is the function's answer; false is exit 8, the
  session having ended since the read. After a terminate the pid is watched
  for up to 5 s: `ended` false, warned, if the process is still there (a
  new session on the pid counts as ended). A cancel is not watched; one of
  a session running nothing is warned about. Signalling another role's
  session needs that role's privileges or `pg_signal_backend`, a
  superuser's a superuser: exit 9.

## Security

`security` reads who may do what, through pgmo — what the TUI's Roles
folders and a role's Details pages show — and changes privileges and role
memberships. Every `security` command is `read` but `grant`, `revoke`, `role
add-member` and `role remove-member`, `admin`.

- **One kind of principal.** PostgreSQL has roles, cluster-wide, where SQL
  Server has logins, server roles, database users and database roles. So
  gossms's `logins list`, `users list` and `roles list` are one `roles
  list` (`--type login` is the logins; no database has users of its own),
  and `-d` changes nothing in `roles list` and `role-members`. `--scope`
  says where `permissions` reads privileges, not what the principal is.
- **Names match exactly**, as libpq matches a role (`App` is not `app`);
  not found is `NOT_FOUND`, exit 8.
- **Visibility.** pg_roles, pg_auth_members and every ACL are readable by
  any role, and `has_*_privilege` answers about any role: no reading
  `security` command needs a privilege beyond CONNECT, and nothing is hidden — unlike
  gossms, where a login without VIEW DEFINITION saw only itself. `agent
  context` lists nothing for them.
- **`roles list`.** Set `roles`, by name: `name`, `oid`, `type` (`login`;
  `group`, NOLOGIN; `predefined`, the pg_* roles, only with
  `--include-system` or `--type predefined`), the attributes `superuser`,
  `can_login`, `inherit`, `create_role`, `create_db`, `replication`,
  `bypass_rls`, then `connection_limit` (NULL for none), `valid_until` (the
  password's expiry: NULL for none, `-infinity` for always expired),
  `member_count`, `members` and `member_of` (direct grants, each role once,
  comma-separated), `comment`. Whether a role has a password is not read:
  pg_roles hides it.
- **`role-members <role>`.** Record `role`, `type`, `memberCount`. Set
  `members`, one row per grant (16+ records one per grantor), by member
  then grantor: `name`, `type`, `grantor`, `admin` (WITH ADMIN OPTION),
  `inherit`, `set` — each grant's options from 16; before 16 `inherit` is
  the member's attribute and `set` always true. A member role is not
  expanded. pg_database_owner lists none, warned: its one member, per
  database, is the owner.
- **`permissions <role>`.** Record `role`, `type`, `superuser`, `scope`,
  `mode` (`explicit`, `effective`), `memberOf` (direct roles; null for
  none); a superuser is warned about, since no check applies to it.
  Explicit (default): set `permissions` — `database` (NULL for a shared
  object), `type` and `object` (pg_identify_object's: `table`,
  `public.t`), `column` (a column grant's), `privilege`, `grantor`,
  `grantable` — the ACL entries naming the role as grantee (pgmo
  `RolePrivileges`: the TUI's Privileges page less the grants the role
  made to others and the policies naming it). `--scope database`
  (default): the connection database's objects; `server`: databases,
  tablespaces, parameters; `all`: both, in every database whose
  pg_shdepend names the role, each through its own connection — a database
  not read is a warning, the rest listed. What membership, ownership or
  superuser gives is not a grant: ask about each `memberOf` role.
  `--effective`: set `permissions` — `type`, `name`, `privilege` — the
  server's `has_database_privilege`, `has_schema_privilege` and kin for
  the role (pgmo `EffectivePrivileges`): CONNECT, CREATE, TEMPORARY on the
  connection's database, USAGE and CREATE on each non-system schema; with
  `--scope server` the same on every database (whatever its
  `datallowconn`), CREATE on each tablespace, SET and ALTER SYSTEM on each
  parameter pg_parameter_acl records, and USAGE and MEMBER of each other
  role (a superuser holds every one). Tables and other objects inside a
  schema are not asked. `--effective --scope all` is exit 2. gossms
  impersonated (EXECUTE AS) and so refused a role, and a caller without
  IMPERSONATE; PostgreSQL's functions take any role, so neither applies.
- **`grant <privilege>… --on <object> --to <role>`**, **`revoke
  <privilege>… --on <object> --from <role>`.** Writing commands (§ Writing
  commands), `admin`, no `--confirm`: each undoes the other. Privileges are
  comma-separated, any case; `ALL [PRIVILEGES]` stands alone; `TEMP` is
  `TEMPORARY`. All go in one statement: all or none.
  - `--on`: a bare name is a table, view, sequence, routine, type or domain
    of the connection's database, resolved as § Objects does. `<class>::<name>`
    picks the kind: `TABLE` (views and foreign tables too), `SEQUENCE`,
    `FUNCTION` (aggregates too), `PROCEDURE`, `ROUTINE`, `TYPE` (domains
    too), `DOMAIN`, `OBJECT` (any of these), `SCHEMA`, `LANGUAGE`, `FOREIGN
    DATA WRAPPER`, `FOREIGN SERVER`, and any `DATABASE` or `TABLESPACE` of
    the cluster; `DATABASE` alone is the connection's. Names fold as
    identifiers.
  - `PARAMETER::<name>` (`SET`, `ALTER SYSTEM`; any ASCII case, not folded or
    split at dots) and `LARGE OBJECT::<oid>` name the rest. A dotted
    parameter no library defines is granted on with a warning, as the server
    does, and so is `SET` on one that is not a superuser's to set.
  - `'ALL TABLES IN SCHEMA::<schema>'` — or `SEQUENCES`, `FUNCTIONS`
    (aggregates too), `PROCEDURES`, `ROUTINES` — is every such object the
    schema holds now, `TABLES` its views and foreign tables too.
    `objectCount` says how many; none is a warning. Grants on columns are
    not read.
  - `'DEFAULT TABLES'` — or `SEQUENCES`, `FUNCTIONS` (every routine), `TYPES`,
    `SCHEMAS`, `LARGE OBJECTS` (18; exit 11 before) — is `ALTER DEFAULT
    PRIVILEGES`: what objects created later start with, anywhere in the
    database, or with ` IN SCHEMA::<schema>` (not the last two) there.
    `--for-role` is the role creating them (exact; default the connected
    role), the record's `owner`. While nothing is set the entries are the
    server's own default, `PUBLIC`'s `EXECUTE` on functions among them. A
    schema's entry only adds to the database-wide one, so a `revoke` there of
    what that gives changes nothing, warned.
  - `--to`/`--from`: a role exactly as stored, or `PUBLIC`, every role.
  - `--columns a,b` narrows to a table's or view's columns. `--with-grant-option`
    on `grant`; `--cascade` and `--grant-option-only` on `revoke`. A grant
    option for `PUBLIC` is exit 2.
  - Object, columns and role are read first (missing: exit 8). A privilege
    the object does not take is exit 2, listing those it does; `MAINTAIN`
    before 17 exit 11; dependent grants without `--cascade` exit 5; not
    allowed to grant exit 9.
  - Set `permissions`: the role's own entries on the object and its columns
    (`object`, `column`, `privilege`, `grantor`, `grantable`; `object` is
    NULL but with `ALL … IN SCHEMA`), after the change or,
    dry, as they stand. Warned: a change that changes nothing; a privilege
    not there after a GRANT (the server grants what it may and only warns);
    after a REVOKE, an entry of another grantor, and what the role still
    holds through `PUBLIC` or, for a column, on the whole table. What it
    holds through its roles is not looked at.
- **`role add-member <role> <member>`**, **`role remove-member <role>
  <member>`.** Writing commands (§ Writing commands), `admin`, no
  `--confirm`: each undoes the other. `GRANT role TO member` and `REVOKE`,
  both roles read first (missing: exit 8). `add-member`: `--admin`,
  `--inherit`, `--set` write that option, their `--no-` forms clear it, one
  not given is left to the server; `--inherit`, `--set` and `--no-admin`
  need 16 (exit 11). `remove-member`: `--option admin|inherit|set` revokes
  that option alone, `--cascade` also the grants the member made (without
  it, exit 5 while one exists). `--granted-by` on both: from 16 a REVOKE
  takes back one grantor's grant only, so a member that stays one is a
  warning naming the grantors left. Set `grants`: the member's grants of the
  role, a row per grantor (`grantor`, `admin`, `inherit`, `set`), after the
  change or, dry, as they stand. A change that changes nothing is a warning.
- **Not ported.** `logins list` and `users list` (above), `deny`
  (PostgreSQL has none).

## Safety

`internal/cli/safety` classifies every statement into an operation class —
`read` < `write` < `ddl` < `admin` — and the script takes its highest. It is a
guardrail, not the security boundary: the role's privileges are. **It fails
closed**: a statement it does not recognise is `write`.

It lexes with pgms's one lexer (`internal/sqltext`), so a keyword inside a
comment, a literal, a dollar quote or a quoted identifier means nothing, and
splits by `SplitStatements`, so a statement is exactly what the executor
sends. Keywords fold in ASCII only (`ın` is a name, not `IN`). Names compare
as the server compares them: a bare one folded, a quoted one exact with its
`U&` escapes undone, both cut to 63 bytes, a setting's in any case. A name
whose escapes cannot be read counts as the higher class.

**By leader:**

| Class | Statements |
|---|---|
| read | `SELECT`, `VALUES`, `TABLE`, `WITH`, `SHOW`, `EXPLAIN` without `ANALYZE` (nothing runs), `DECLARE`, `FETCH`, `MOVE`, `CLOSE`, `LISTEN`, `UNLISTEN`, `PREPARE` (nothing runs until `EXECUTE`), `DEALLOCATE`, `DISCARD`, `RESET`, `SET` (a session or transaction setting, `SET ROLE` included, as gossms's `EXECUTE AS`; the exceptions are below), `SAVEPOINT`, `RELEASE`, `ROLLBACK TO SAVEPOINT`, `COPY … TO STDOUT`, `WAIT FOR LSN` |
| write | `INSERT`, `UPDATE`, `DELETE`, `MERGE`, `COPY … FROM STDIN`, `LOCK`, `NOTIFY`, `CALL` (its body is unseen), `DO` (code the classifier cannot see), `EXECUTE` of a statement not prepared in the script, `BEGIN`/`START TRANSACTION`/`COMMIT`/`END`/`ROLLBACK`/`ABORT` (as gossms's `BEGIN TRAN`) |
| ddl | `CREATE`, `ALTER`, `DROP` of anything not admin, `SELECT … INTO`, `TRUNCATE`, `VACUUM`, `ANALYZE`, `CLUSTER`, `REPACK`, `REINDEX`, `REFRESH MATERIALIZED VIEW`, `COMMENT ON`, `IMPORT FOREIGN SCHEMA` |
| admin | `CREATE`/`ALTER`/`DROP` of a database, role, user, group, tablespace, subscription, publication, server, foreign-data wrapper, user mapping, extension (its script runs as its installer), event trigger, language or access method; `ALTER SYSTEM`; `ALTER DEFAULT PRIVILEGES`; `DROP OWNED`; `REASSIGN OWNED`; `GRANT`, `CREATE SCHEMA`'s own included; `REVOKE`; `SECURITY LABEL`; `CHECKPOINT`; `LOAD`; `REINDEX SYSTEM`/`DATABASE`; `PREPARE TRANSACTION`; `COMMIT`/`ROLLBACK PREPARED`; `COPY` to or from a server file or `PROGRAM`; `SET session_replication_role`, quoted or not, or by `set_config` (it switches off triggers and foreign-key checks) |

`EXPLAIN ANALYZE` runs its statement and takes its class. `EXECUTE` of a
statement the script prepared takes that statement's class — the higher one
when the name is prepared twice — and its arguments are read as below.
`CREATE TABLE … AS` and `CREATE MATERIALIZED VIEW … AS` run their query now,
so it is read as below, and so are the other expressions DDL evaluates at
once: in `ALTER TABLE` an added column's or constraint's, a new column
type's `USING`, a partition's bounds; a `CHECK` added to a domain; the
`WHERE` of `COPY … FROM`. A new table's column default, an index expression,
a view's or a function's body runs later, and is not.

Turning `standard_conforming_strings` off, by `SET` or `set_config`, is
`write` with `dynamic-sql`: a backslash then escapes a quote, so the
classifier cannot tell where a literal ends. A `set_config` whose setting is
not a literal is `write`. So is what could lift a read-only session: `SET`,
`RESET` or `set_config` of `transaction_read_only` or
`default_transaction_read_only`, to any value, and `SET TRANSACTION` or `SET
SESSION CHARACTERISTICS` with `READ WRITE`. `RESET ALL` and `DISCARD ALL`
return to read-only and stay `read`.

**Function calls.** A PostgreSQL function can write, so a `SELECT` is `read`
only when every function it calls is a built-in that cannot:

- A `pg_catalog` function with no volatile overload on pg15 to pg19 only
  reads: PostgreSQL refuses `INSERT`/`UPDATE`/`DELETE` in a `STABLE` or
  `IMMUTABLE` SQL or PL/pgSQL function, and the built-ins keep the promise.
  `scripts/gen-safety-funcs.sh` writes their names from the lab clusters into
  `internal/cli/safety/funcs_gen.go`; run it when a new major version joins
  the lab.
- The volatile built-ins are listed by what they do (`tables.go`): clocks,
  randomness, sizes, advisory locks, `set_config`, the server's state and
  files read; `nextval`/`setval` are `write` and flag `sequence-advance`;
  large-object writes, `pg_notify` and BRIN summaries `write`;
  `pg_terminate_backend`, `pg_cancel_backend`, `pg_reload_conf`, WAL,
  replication-slot and statistics-reset functions, `lo_import`/`lo_export`
  `admin`; `query_to_xml`, `ts_stat` and `dblink` run SQL the classifier
  cannot see (`write`, `dynamic-sql`). A volatile built-in on no list is
  `write`.
- pg_cron's functions, any called in schema `cron`, are `admin` with `exec`,
  as the `job` commands are.
- Any other function — the user's, an extension's, one schema-qualified
  outside `pg_catalog`, or a quoted name — is `write` with `exec`: its body
  is unseen.

Every name followed by `(` is a call but where the grammar takes something
else: after `AS` or `::` (a type, an alias), after a name, a literal or `)`
(an alias's column list: `FROM f() g(i)`; not after `DISTINCT ON (…)`,
`OPERATOR(…)` or `RETURNING WITH (…)`), a `WITH` query's column list, and
the keywords that take parentheses themselves (`CAST`, `EXTRACT`,
`numeric(10,2)`). A keyword that can name a function (`search`, `options`)
is one unless it stands where the grammar takes the keyword (`GROUP BY CUBE
(…)`). The keywords come from `pg_get_keywords()` on the lab clusters
(`keywords_gen.go`, the same script).

**What it cannot see**, and calls `read`: a user function behind an
operator, a cast, a view or `t.f` (the attribute notation of `f(t)`); one
that shadows a built-in through `search_path`, or on an older server has the
name of a newer one's keyword (`json_exists` on 15); and a server, database
or role that sets `standard_conforming_strings` off before the script starts.

**A read run is read-only on the server too.** When the allowed class (the
lower of `--allow` and the ceiling) is `read`, `query run` and `plan actual`
open their session with `default_transaction_read_only` on, and `data top`,
`sample`, `count`, `profile` and `export` always do. The server then refuses
what the classifier missed — table writes, DDL, `nextval`, row locks — with
`25006`: `SQL_ERROR`, exit 5, hinted. With `--allow write` the session is an
ordinary one, whatever the script's class, and a script classed `read` is
still not audited. A read-only transaction does not stop `NOTIFY`, the
administration functions (`pg_terminate_backend`), a change of settings
(hidden in a function, one that lifts it for the statements after),
temporary tables' rows, or what a function does over another connection
(`dblink`) or outside the database.

**The floor.** An `INSERT`, `UPDATE`, `DELETE` or `MERGE` anywhere in a
reading statement raises it to `write` (a data-modifying `WITH`, `COPY
(DELETE … RETURNING) TO STDOUT`), as does `FOR UPDATE`/`FOR SHARE` (row locks).
These words are unreserved in PostgreSQL, so a column named `update` raises
its statement too: fail closed.

**Flags** (the `flags` column and field): `transaction-control`,
`not-in-transaction` (§ Transactions), `dynamic-sql`, `exec`,
`sequence-advance`, `uncounted` (rows changed that no command tag counts)
and `rewires-writes` (DDL that changes what a write to a table sets off);
§ Transactions has both.

`query classify` answers one row per statement — `line`, `class`, `leader`,
`object`, `reason`, `flags` — and the summary record `detectedClass`,
`flags`, `statementCount`; with `--allow` it applies a run's check and
answers `BLOCKED` when the script would be refused. A refusal names the
lower of `--allow` and the profile's ceiling, each refused statement as
`UPDATE sales.t (line 3): reason`, and a hint: re-run with `--allow <class>`,
or — when the ceiling is what refuses — use a profile whose ceiling allows
it.

## Writing commands

A command that changes the server itself (`internal/cli/cmd/write.go`), as
against `query run`, whose class is its script's:

- **`--allow`.** Its class is fixed. Above `--allow` (default `read`) or the
  profile's ceiling it is `BLOCKED`, exit 7, before connecting, the record
  naming `detectedClass` and `allowedClass`. `--dry-run` is refused alike.
- **`--confirm <target>`**, where no opposite command undoes the change
  (`monitor kill`, `db drop`, `job delete`, `data import --truncate-first`): the target exactly as given, checked before `--allow`;
  missing or different is exit 7.
- **`--dry-run`** connects and reads what the change needs, then prints the
  SQL pgmo would send as the `sql` section (pgmo `WithScript`: the same code
  the real run takes) without sending it. `dryRun` is in the record either
  way.
- A change that cannot be audited is not made (§ Audit log).

## Maintenance

### Backup and restore

`pg_dump`, `pg_restore` and `pg_dumpall`, run as the TUI's dialogs run
them (`internal/dump`): on **this** machine, so every path is local. The
programs are found in `client_tools_dir`, else on `PATH`; none found, or one
older than the server, is `UNSUPPORTED` (exit 11). Passwords never reach a
command line. No Microsoft Entra sign-in. Gated as § Writing commands.

| Command | Does |
|---|---|
| `maint backup <database> [--to <path>] [--format custom\|directory\|tar\|plain] [--contents all\|schema\|data\|pre-data\|post-data] [--compression …] [--jobs n] [--schema\|--exclude-schema\|--table\|--exclude-table\|--exclude-table-data <pattern>]… [--no-privileges] [--no-owner] [--create] [--clean] [--if-exists]` | Dumps the database |
| `maint backup-globals [--to <path>] [--contents all\|roles\|tablespaces] [--no-role-passwords] [--no-privileges]` | Dumps the cluster's roles and tablespaces |
| `maint backup-history [<database>\|--all] [--last] [--since <time>] [--top n]` | Reads the local backup history |
| `maint restore <database> --from <path> [--create] [--clean] [--if-exists] [--single-transaction] [--jobs n] [--contents …] [--disable-triggers] [--role <role>] [--no-owner] [--no-privileges] [--no-comments] [--no-tablespaces]` | Restores an archive |

- `backup` without `--to` writes `<database>_<yyyymmdd_hhmmss>.<ext>` in the
  current directory. An existing file is exit 2 unless `--init --confirm
  <database>`, the one `--confirm` checked before connecting. A directory dump
  takes an absent or empty folder. `--no-owner`, `--create`, `--clean` and
  `--if-exists` are for `--format plain` (exit 2): an archive's are
  `restore`'s. An exclude pattern that matches nothing is a warning, not
  checked on a dry run; an included one fails the dump. Record: `database`, `to`, `format`,
  `contents`, `client`, `dryRun`, then `command` (dry run) or `sizeBytes`,
  `start`, `finish`.
- `backup-globals` writes an SQL script for `psql -f`, by default
  `<server>_globals_<yyyymmdd_hhmmss>.sql` in the current directory; an
  existing file is exit 2, with no `--init`. The roles' password hashes are in
  it, which only a superuser reads: another role needs `--no-role-passwords`
  (exit 9). Record: `to`, `contents`, `rolePasswords`, `client`, `dryRun`,
  then as `backup`'s.
- `backup-history`: PostgreSQL records no backup, so this is
  `backup_history.json`, which the TUI, `maint backup` and `maint backup-globals` write, filtered to
  the server connected to: by its system identifier, whatever address reached
  it (a standby or a copy of it shares that), or by the same host and port.
  Set `backups`: `database`, `kind`, `format`,
  `contents`, `start`, `finish`, `size_bytes`, `path`, `exists`, `client`,
  `user`, `server` (the address it was taken at); `--last` is one row per database, NULL and warned when it has none.
- `restore` creates `<database>` from `template0` when the server has none.
  With `--create` `pg_restore` creates the archive's own database, which
  `<database>` must name. **A database that exists needs `--confirm
  <database>`** (exit 7), dry run included. Record: `database`, `from`,
  `format`, `sourceDatabase`, `entries`, `createsDatabase`, `client`,
  `dryRun`, and on a dry run `sql` (the `CREATE DATABASE`) and `command`.
  A failed run keeps what was restored, unless `--single-transaction`.
  `--contents data` and `post-data` need the tables there: not with
  `--create` (exit 2), and a missing database is `NOT_FOUND`.
  `--disable-triggers` is for `--contents data` (exit 2) and needs a superuser.

### Vacuum, repack, analyze and reindex

These run what the TUI's Maintenance menu runs (`internal/maintenance`), on a
session of its own in the connection's database. All four are class `ddl`,
gated as § Writing commands, without `--confirm`.

| Command | Runs |
|---|---|
| `maint vacuum <object>\|--all [--full] [--freeze] [--analyze]` | `VACUUM` of a table or materialized view, or the database |
| `maint repack <object>\|--all [--analyze] [--concurrently] [--index <name>] [--using-index]` | `REPACK` of a table or materialized view, or the database (PostgreSQL 19; before it exit 11) |
| `maint update-stats <object>\|--all` | `ANALYZE` of a table, materialized view or foreign table, or the database |
| `maint index-rebuild <object> [--index <name>] [--concurrently]` | `REINDEX TABLE`, or `REINDEX INDEX` of the exact name |

- One of `<object>` or `--all` (exit 2). `<object>` as `object describe`'s;
  another kind is `NOT_FOUND`.
- The server's `WARNING` and `NOTICE` messages are the result's warnings. A
  relation the role may not vacuum or analyze is **skipped with a warning, not
  an error** (exit 0): read them.
- `vacuum`, `update-stats`: record `schema`, `name`, `type`, `identity`,
  `operation` (`--all`: `database`, `operation`), `dryRun`, `sql` (dry run);
  set `statistics`: `phase` (`before`, and `after` on a real run),
  `live_tuples`, `dead_tuples`, `modified_since_analyze`, `last_vacuum`,
  `last_analyze`, `data_bytes`, `index_bytes`. None for a foreign table or
  `--all`. `VACUUM FULL` reports nothing to the statistics, so after it only
  the sizes change.
- `repack`: as `vacuum`, its record with `index` too (null: none named).
  `--index` not on the relation is `NOT_FOUND`, listing them; it and
  `--using-index` (the index last clustered on) exclude each other, and `--all`
  takes neither `--index`, `--analyze` nor `--concurrently` (exit 2). With
  `--all` a relation the role may not maintain is skipped with a warning, under
  `--using-index` silently: PostgreSQL says nothing.
- `index-rebuild`: record adds `index` (null: all); set `indexes`: `name`,
  `valid`, `size_bytes_before`, `size_bytes_after` (real run). No index is
  exit 2; `--index` not on the relation is `NOT_FOUND`, listing them. A failed
  `--concurrently` may leave an invalid `…_ccnew` index, which the hint names.

### Corruption and fragmentation

Both work in the connection's database (`-d`), change nothing, and read one
relation after another; one dropped meanwhile is passed over.

- **`maint checkdb [--no-index] [--skip none|all-visible|all-frozen]
  [--heapallindexed] [--parent-check [--rootdescend]] [--checkunique]`** —
  `amcheck`, as `pg_amcheck` runs it: `verify_heapam` (TOAST pointers
  included) on every table, materialized view and TOAST table,
  `bt_index_check` on every valid B-tree, the system catalogs' too. Class
  `admin`, since it reads the whole database; no `--confirm`. `--parent-check`
  blocks writes to each table meanwhile and is refused on a standby (exit
  11), as is `--checkunique` before amcheck 1.4. Without the extension exit
  11; without a superuser or EXECUTE on its functions exit 9 (not probed for
  `missing_permissions`).
  Record: `database`, `amcheckVersion`, the options, `dryRun`,
  `tablesChecked`, `indexesChecked`, `corruptRelations`, `corruptionErrors`.
  Set `errors`: `schema`, `name`, `type` (`table`, `materialized_view`,
  `toast_table`, `index`), `table` (an index's), `block`, `offset`,
  `attribute`, `message`, `detail`; an index's check stops at its first
  problem. **Corruption is an answer, not a failure**: exit 0, with a
  warning; test `corruptionErrors`. A relation the server would not check (a
  lock timeout, a missing file) is in the set `unchecked` (`sqlstate`,
  `message`), the rest are still checked, and the command ends `PARTIAL`,
  exit 10. An error every relation would meet ends it at once, what was found
  kept. `--dry-run` answers the set `relations` (`estimated_pages`: `relpages`) instead: there
  is no one statement to print. It never repairs.
- **`maint index-fragmentation [--min-percent 30] [--min-pages 1000]
  [--schema <name>] [--top 50]`** — `pgstatindex` on each valid B-tree outside
  the system schemas. Listed: those with `--min-pages` leaf pages or more
  whose leaf fragmentation, or whose free leaf space (100 less the density),
  is at least `--min-percent`, ordered by the greater. Record: `database`,
  `minPercent`, `minPages`, `indexesMeasured`; set `indexes`: `schema`,
  `table`, `index`, `avg_leaf_density_pct`, `leaf_fragmentation_pct`,
  `leaf_pages`, `deleted_pages`, `size_bytes`, `suggestion` (`rebuild` below
  50 % density or above 30 % fragmentation, as Index Properties; else
  `none`). An index that could not be measured is a warning. Needs
  `pgstattuple` (exit 11) and a superuser or `pg_stat_scan_tables` (exit 9).

### Health report

- **`maint health [--check <id>,...] [--min-severity info|warning|critical]`** —
  the TUI's Health Report (`internal/health`): read-only checks of the
  connection's database (`-d`), then of its server, each with a time limit of
  30 seconds. Record: `database`, `standby`, `statsReset` (a time, `never` or
  `unknown`), `checksPassed`, `checksFound`, `checksNotChecked`, `critical`,
  `warning`, `info`. Set `findings`, the most severe first: `severity`,
  `check`, `kind`, `schema`, `name`, `table` (an index's), `evidence`,
  `counted`, `counted_since`, `explanation`, `fix`. Set `checks`, one row per
  check run: `check`, `title`, `scope` (`database`, `server`), `status`
  (`passed`, `found`, `not_checked`), `findings`, `reason`, `duration_ms`.
- **Findings are an answer, not a failure** (exit 0): test `critical` and
  `warning`, which count every finding, those `--min-severity` left out
  included (a warning says how many).
- **`not_checked` is not `passed`**: the server is too old or a standby, the
  role lacks a privilege, or the check ran out of time; `reason` says which. A
  warning names those checks; when `--check` named one, the command ends
  `PARTIAL` (exit 10). A check that `found` something may have a `reason` too:
  it saw only part.
- **`counted` true** rests on the cumulative statistics: on what this server,
  not its standbys, has counted since `counted_since` (NULL: never reset).
- **`fix` is text**, never run: DDL and maintenance to read first; it may be
  comments only, where there is a choice to make. NULL when there is none.
- **Checks**: `invalid-indexes`, `duplicate-indexes`, `unused-indexes`,
  `unindexed-foreign-keys`, `no-primary-key`, `vacuum-overdue`,
  `autovacuum-score` (PostgreSQL 19), `table-age`, `sequence-limit`,
  `public-create`, `cache-hit`, `temp-files`, `bloat`, `database-age`,
  `old-transactions` (`pg_read_all_stats` for other roles' sessions),
  `replication-slots`, `checkpoints`, `hba-rules` and `md5-passwords` (a
  superuser), `superuser-logins`. `bloat` reads the tables
  (`pgstattuple_approx`, up to 10 minutes), so runs only when named; it needs
  the extension and a superuser or `pg_stat_scan_tables`.

## Jobs

pg_cron's jobs (1.4 or later), as the TUI's pg_cron folder shows and changes
them — gossms's `job` group over the scheduler PostgreSQL has as an extension.

- **Where.** The database `cron.database_name` names, whichever `-d` reaches;
  the envelope's `database` is that one. A role that may not read the setting
  (`pg_read_all_settings`) must connect to it. No pg_cron, or one before 1.4,
  is exit 11; no USAGE on its schema `cron` exit 9 (not probed for
  `missing_permissions`). A role sees its own jobs and runs only, a superuser
  every one: pg_cron's row-level security.
- **`<job>`** is the name, exactly, or the job's id: a whole number is always
  an id. Several users' jobs of one name are exit 2.
- **Times** are printed, and `--since` and `--failed-since` without a zone
  read, in UTC. Schedules are in `cron.timezone`.
- With the module not preloaded (no job runs), or `cron.log_run` off (no run
  recorded), a warning says so where the role may see the settings.

| Command | Answers |
|---|---|
| `job list [--active] [--job-database <name>] [--failed-since <time>]` | Set `jobs`: `job_id`, `name` (NULL: unnamed), `active`, `schedule`, `database`, `username`, `last_run`, `last_status`, `last_duration_ms`, `command`; with `--failed-since` also `failed_runs`, `last_failure` |
| `job show <job>` | Record: `jobId`, `name`, `active`, `schedule`, `jobDatabase`, `jobUser`, `command`, `lastRunId`, `lastStatus`, `lastRun`, `lastDurationMs`, `lastMessage` |
| `job history <job> [--top 20] [--since <time>] [--failed]` | Set `history`, newest first: `run_id`, `status`, `start`, `end`, `duration_ms`, `pid`, `message` |

The changes are `admin`, gated as § Writing commands: a job is SQL that runs
again and again unattended.

- **`job create <name> --schedule <s> --command <sql> [--job-database <name>]
  [--job-user <role>] [--inactive]`** — `cron.schedule`; the last three need
  `cron.schedule_in_database`, whose EXECUTE is not PUBLIC's (exit 9). A name
  the same user's job has is exit 2: pg_cron would replace that job. So is a
  name that is a number. A database or role that does not exist is exit 8. The
  schedule is checked by pg_cron on the real run only (exit 5). Record: the
  job, `jobId` null on a dry run.
- **`job set <job>`** with `--schedule`, `--command`, `--job-database`,
  `--job-user`, `--active` or `--no-active` — one `cron.alter_job` (EXECUTE
  not PUBLIC's). Set `change` (`option`, `before`, `requested`, `after`), on a
  dry run `planned_change` (`option`, `current`, `new`). pg_cron has no rename.
- **`job stop <job>`** — `pg_cancel_backend` on the process of each unfinished
  run, if it is still that run's. A background worker's run counts as
  unfinished while the worker is there: pg_cron records it `succeeded` as each
  of its statements ends. pg_cron records the run failed. `stopped` is
  whether every run had ended within 5 s; nothing running is `stopped` false,
  warned, exit 0. The job stays scheduled. Set `runs`.
- **`job delete <job> --confirm <job>`** — `cron.unschedule`. Its runs stay in
  `cron.job_run_details`. pg_cron cancels one under way, warned: a background
  worker is ended, its transaction rolled back; over libpq
  (`cron.use_background_workers` off) only the connection is closed, and the
  command may run to its end. `job set --no-active` does the same.

gossms's `job start` is not ported: pg_cron runs a job on its schedule only.

## Audit log

Every call that reaches a class above `read`, and every refusal (`BLOCKED`),
appends one JSON line to `audit.jsonl` beside `config.json`
(`os.UserConfigDir()/pgms/`), created owner-only (`0600`). Reads are not
logged. The log is always on: no option, environment variable or profile
field turns it off (`internal/cli/audit`).

```json
{"ts":"2026-12-16T09:12:44.031Z","profile":"dev","server":"db1:5433","database":"app","login":"agent","command":"query run","class":"write","dryRun":false,"args":["--sql=sha256:5f1c…","--profile=dev","--allow=write"],"sqlSha256":"5f1c…","outcome":"ok","exit":0}
```

- `class` is what the call reached: the script's class for `query run`;
  for a refusal, the class detected. `outcome` is the envelope's status, `exit` the exit code.
- `server`, `database` and `login` are the connection's, read without
  connecting, so a refusal has them too (the fields as given: a service's
  own host shows as `service <name>`); once connected, the server, database
  and role the connection reached.
- `args` is the command line rebuilt from the parse — positional arguments,
  then each option given (on the command line or by its environment
  variable) as `--name=value` — so a response file or a short alias records
  alike. The options that carry SQL or values — `--sql`, `--sql-base64` and
  `--param` — are recorded as `sha256:<hex>` of their value;
  `sqlSha256` is the hash of the script as read (the file's text for
  `--file`, whose path is recorded as given). A password never reaches the
  command line (`--password-env` names a variable; `--password-stdin` reads
  stdin), so it never reaches the log.
- Lines are appended under the file's lock (`config.json`'s `WithLock`), so
  calls running at once never interleave.
- **A change the log cannot record is not made.** Before a call above
  `read` connects — after its `--allow` check, its dry run included — the
  log is opened for appending; if that fails the call is refused with
  `GENERAL_ERROR`, exit 1, naming the reason. Reads still run. Should the
  append itself then fail, the result carries a warning.
- The log is rotated by size: the line that would take `audit.jsonl` past
  10 MiB first renames it to `audit.jsonl.1` — replacing an older `.1`, the
  one generation kept — and starts a new file, under the same lock, so no
  line is lost or split across the two. A line longer than the cap still
  lands in an empty log. A rename that fails fails the append (the line is
  not written past the cap), which surfaces as the warning above.

## The import rule

`internal/cli` never imports `internal/tui`, any `tuikit` package, or tcell:
the command line runs without a screen. The lexer it shares with the editor is
the stdlib-only `internal/sqltext`. `TestNoTUIImports` holds it.
