# Architecture

pgMS is an application layer (`internal/tui`) that wires an
application-agnostic TUI library to PostgreSQL via `pgmo`. The TUI library is
`github.com/radix29/tuikit` (sibling `~/go/tuikit`), shared with goSSMS. The
layout mirrors goSSMS (`~/go/gossms/ARCHITECTURE.md`); where a section below
says "as goSSMS", goSSMS's text is the long-form *why* and applies unchanged.

## Why split this way

As goSSMS: `tuikit` holds all rendering, focus, scrolling and drag/resize
logic exactly once, over generic `Rect`s, `TreeNode`s with an `any` `Tag`, and
string rows. `tui` never re-implements widget mechanics; it supplies data and
callbacks.

**Invariant: tuikit imports nothing of pgMS or `pgmo`.** A widget mechanic
pgMS needs is added to tuikit, announced to the author first (`CLAUDE.md`),
never worked around silently.

**Invariant: `pgmo` knows nothing of pgMS.** pgMS-specific behaviour stays in
`internal/`; a missing capability is added to pgmo as a library feature.

**Invariant: `internal/cli` must not reach `internal/tui`, tcell, or any
tuikit package** — goSSMS's `TestNoTUIImports` holds it
(`internal/cli/imports_test.go`).

## Which document owns what

A rule stated twice drifts. State it once, in its owner; elsewhere summarize
and link.

| Document | Authoritative for |
|---|---|
| `CLAUDE.md` | Working rules for every task, the upstream baseline, and where to read next |
| `docs/open-threads.md` § Open work | What is still planned for pgmo and pgms |
| `docs/upstream.md` | Upstream baseline, checking for changes to port, the tuikit change log |
| `docs/testing.md` | The lab clusters: hosts, ports, versions, access methods, installed client tools |
| `docs/verification.md` | What counts as verification: tmux and live-cluster harnesses, race, fuzz, static checks |
| `docs/ui-rules.md` | The enforceable form of every `internal/tui` idiom (inherits goSSMS's) |
| `docs/db-rules.md` | Permission gating, emitted SQL, Object Explorer filters, query execution |
| `docs/cli.md` | The command-line contract (P16): invocation, options, output, exit codes, safety classes |
| `ARCHITECTURE.md` | Package map, layering, data flow, threading, and the *why* behind each idiom |
| tuikit's `README.md` / `ARCHITECTURE.md` | Everything inside the library |
| `docs/open-threads.md` | Work knowingly left undone, and what the lab lacks |
| `docs/decisions.md` | Settled decisions and exclusions — the "do not re-raise" record |

`README.md` is user-facing and owns features; the F1 help dialog is the
keyboard reference.

## How a query runs

Differs from goSSMS where PostgreSQL does:

1. The editor's text is split into statements by `internal/sqltext`
   (`;` outside quotes, dollar quotes and comments). There is no `GO`.
2. Each query tab owns one dedicated connection, opened by pgmo's
   `Server.OpenSession` outside its pools (`internal/query/session.go`), so
   session state (transaction, `SET`, temp tables, `LISTEN`) persists between
   runs, as a goSSMS query session does.
3. Each statement is sent on its own; results stream row by row to the grid's
   arena; the command tag, notices (`RAISE NOTICE`), notifications and errors
   are appended to Messages in order through the session's handlers.
4. An error stops the script; a failed transaction is reported as such and
   left for the user to `ROLLBACK` (PostgreSQL rejects every statement until
   then). The error's `position` maps back to an editor offset.
5. Cancel ends the run's context; the connection answers with a pgconn cancel
   request and keeps the session (`pgmo.UseCancelRequests`).

## Threading model

As goSSMS (`~/go/gossms/ARCHITECTURE.md` § Threading model) and tuikit's
`ARCHITECTURE.md` § Threading: one UI goroutine owns all state; work runs on
goroutines started through `loop.Runner` (`safego`), and results come back
through `loop.Poster` (`postAndWake`). A newer load supersedes an older one
through `loop.Latest`.

## Per-database connections

PostgreSQL binds a connection to one database. pgmo's `Server` keeps one pool
per database, opened lazily (P2.2.3). In pgMS:

- Object Explorer reads a database's catalog through that database's pool.
- A query tab's database picker reconnects the tab (no `USE`).
- The capability probe is per connection: `Capabilities` for the cluster
  scope, `DatabasePrivileges` for every database at once (`pg_database` is
  shared, so no per-database pool is needed to ask).

## Minimal Entra workspace

`internal/db/entra.go` owns explicit public-cloud Browser/Device Code acquisition.
Blank Tenant/Client ID use the SDK's documented `organizations` authority/development
public client; explicit overrides remain available. No client ID is hardcoded in pgMS.
Unlike goSSMS's TDS path, PostgreSQL does not supply SQL Server federation metadata.
The SDK recommends a registered application for production. No CLI cache is imported.
HorizonDB's connection sample confirms the `oss-rdbms` audience: blank scope uses the
same default as Azure PostgreSQL; an explicit override never triggers fallback probing.
The database layer validates and freezes endpoint/TLS configuration before acquisition.
`entra_connection.go` keeps token/expiry in a private owner shared by root and children.
The SDK credential is not retained. Every physical connection receives the token only
on its configuration copy after owner, cancellation and 60-second lifetime checks;
the pool's base configuration remains token-free. Children never reparse ambient inputs.
After the root is established, physical authentication rejections also carry root
Disconnect/Connect guidance on direct-session and replacement/per-database pool paths.
Physical PostgreSQL error fields redact echoed credentials before configured handlers
or direct-session/pool callers can observe them, not only in constructor wrappers.
DNS resolution and pending dialing retain the original request and owner cancellation
despite the pool's detached constructor context.

The UI owns one attempt/workspace slot, not a global authentication coordinator.
The frozen Entra configuration supplies the same connection budget to the driver,
backend request and UI watchdog: two minutes for HorizonDB preview, 30 seconds for Azure.
`connectEntra` posts phase/prompt changes, applies independent sign-in/dial deadlines
and rejects stale results. The Device Code callback returns immediately for SDK polling;
its dialog and cancellation are scoped to the originating attempt.

`config.Connection.AuthMethod` is a nonserialized runtime marker, not a profile format.
Entra completion/filter keys use workspace identity instead of ordinary coordinates.
Root Disconnect invalidates ownership before detaching query/monitoring children and
purging that workspace's cache/filter state; blocking closes run off the UI goroutine.
Editors and query results remain, but late results cannot reattach sessions or replace
them. Ordinary identity, profile persistence and disconnect behavior remain unchanged.

Standalone query sign-in, ordinary option conversion and external-tool discovery/run
reject Entra markers without a password fallback. Generate Scripts keeps its in-process
engine, with external engine gates repeated at execution. No renewal, pgMS account cache,
external credential transport or old-tab restoration is introduced.

## Package map

```
pgms/
├── cmd/
│   ├── pgms/                # main entry point: no argument → TUI; --version; a lone .sql file → TUI; other arguments → internal/cli
│   ├── plandemo/            # dev harness: hosts the EXPLAIN viewer full-screen against a plan file (not shipped)
│   └── amdemo/              # dev harness: Activity Monitor dashboards on mock data (not shipped); loadtest.sql, a psql load that moves every panel
├── packaging/linux/         # pgms.desktop + hicolor icons for archives, Homebrew and the .deb (P15)
├── scripts/                 # wintest.sh: run go on win11cli over ssh (P15)
├── internal/
│   ├── config/              # saved connections (JSON in the user config dir /pgms/), profiles, AES-256-GCM password store (pgms.key), libpq service/pgpass lookups (D7), the local backup history (backup_history.json, P13.6)
│   │   ├── fspolicy.go      # the private-file policy of the SSH files: PrivateDir (checks on the held handle, no-follow leaf below a retained directory), durable Publish/PublishPair, OS Lock, ReadKey (interrupted-link recovery), ReadKeyFile, the Sync barrier for a file another program wrote, ReadOpenSSHFile (owner and write-grant check of the read-only OpenSSH inputs)
│   │   ├── fspolicy_linux.go # its Linux primitives: directory fd, Openat/Renameat/Unlinkat, Fstat facts, Flock
│   │   ├── fspolicy_darwin.go # its macOS primitives: path operations between checks that the path still names the held directory
│   │   ├── fspolicy_unix.go # Linux and macOS: ReadOpenSSHFile's owner/mode check of an OpenSSH known_hosts file, the fsync barrier
│   │   ├── fspolicy_windows.go # its Windows primitives: CreateFile no-reparse, owner/DACL check, owner-only descriptor, MoveFileEx write-through, LockFileEx
│   │   ├── fspolicy_unsupported.go # any other GOOS: every private-file operation is ErrSSHPlatformUnsupported
│   │   ├── ssh_profiles.go  # ssh_connections.json: SSH records by id, ops replayed under its OS lock (set/clear by revision), aliases unique across both files (config.json's legacy lock tried, final age check before rename), per-file cap, Reauthorize, LoadMetadata
│   │   ├── ssh_route.go     # SSH profile settings: validator, normalizer, route token/snapshot, the effective TLS host and the SSH/TLS service conflict check
│   │   ├── ssh_seal.go      # route-bound AEAD seals (v2:) of the SSH secrets and the route marker, AuthorizeRoute, OpenCredentials, key creation
│   │   ├── ssh_secret.go    # SecretHolder: a redacted, droppable in-memory secret
│   │   └── ssh_service_stub.go # ServiceStubs: per-service "[name]" stub files under an instance lock, reference-counted, swept when their instance is gone
│   ├── db/                  # pgmo connection wrapper: config.Connection → pgmo.ConnectionOptions, per-role application_name, Custom Properties, the Connect preview, PasswordSource (D7); capability probe cached per connection over a keyed single-flight (flight.go)
│   │   ├── egress.go        # the driver-error boundary of an SSH route (D158): RouteKind, ErrText (classifier chain, server error class + SQLSTATE, fixed text), Rendered/RenderedError, MapDriverError (pgmo's error mapper on a transported server); direct output unchanged
│   │   ├── ssh_auth.go      # SSH credentials resolved before any dial (agent off Windows, 10 s; key file with passphrase, .ppk refused with the puttygen hint; password) and the handshake: tcp/handshake/auth phases, the timeout/cancel latch checked by AuthCallback and every credential callback, nil-vs-empty none reply, single hidden keyboard-interactive prompt, latch-checking signer wrappers keeping the algorithm interfaces, none_accepted refusal
│   │   ├── ssh_conn.go      # the channel adapter: tunnelConn (a net.Conn over one direct-tcpip channel, the abort cause stored before close: TunnelRetiredError or errOwnerClosed), the per-generation channel set with its 64 slots, the 10 s cleanup deadline and per-owner abort
│   │   ├── ssh_errors.go    # SSHError (provisional until published, no Unwrap, not a net.Error), the typed reasons and phases, SSHCause and the phase-dependent cause classifier, the PostgreSQL startup reasons (pg-tls/pg-cert-name/pg-auth)
│   │   ├── ssh_hostkeys.go  # the in-memory known_hosts matcher over the verified bytes: strict per-store parse (markers, control bytes, hashed |1| entries, pgMS-store patterns refused), x/crypto-equivalent check, endpoint dial/token/pin line, the combined host-key decision
│   │   ├── ssh_options.go   # an SSH route's pgmo.ConnectionOptions: the TLS pinned once (EffectiveSSHTLS) with its service stub reference, each key in one representation through ExtraKeywords, the pure read-only translation, the dial-time re-validation, SSHRouteHold
│   │   ├── ssh_tunnel.go    # the tunnel manager: sessions shared by key, leases, generations and retirement, the pooled DialFunc/LookupFunc with per-phase budgets and timeout classification, cancel over the originating generation, connectOverTunnel and refuseSSH (fail closed, no direct dial)
│   │   ├── ssh_trace.go     # AttemptRecorder: the operation's SSH trace carried in its context — attempt ids, parent=/session=, phase lines to an injectable sink, candidates committed by the boundary into one fail line and the final SSHError
│   │   ├── ssh_trust.go     # the pgMS trust store: fixed locations, adoption marker, TOFU commit under the trust lock bound to the committed decision, fresh-refresh handshake callback, published sessions rechecked at open, 2 s poller with watchdog fence and fence epoch, two-worker cap
│   │   └── sshtest/         # offline harness of the SSH tunnel tests, imported by tests only: pgstub.go, the PostgreSQL wire stub (startup, TLS accept/refuse, handoff, never-answer, 28P01); server.go, the SSH server on loopback TCP (auth scripts, direct-tcpip into Targets); fakechan.go, FakeChannel/FakeOpener for the channel adapter; faults.go, fault scripts and the counting/corrupting Proxy; counters.go, wire counters, the request recorder and counting signers/agents; agent.go, the ssh-agent stub on a Unix socket; leak.go, NoLeaks; pgfake.go, PGFake: a scripted PostgreSQL backend per connection (startup, then each query's answer by text), and FakeServer: a pgmo.Server whose connections a test serves in-process, over net.Pipe through WithTransport (the injected-route legs) or a loopback listener; stdlib, x/crypto/ssh(+agent), pgproto3 and pgmo only, never internal/db
│   ├── activity/            # Activity Monitor collection over pgmo's pg_stat_* readings: differencing, wait-event categories, 30-minute store, collectors
│   ├── dataload/            # rows into a table through COPY: the .csv/.tsv/.jsonl readers, the column plan and the file line behind a failure (cli data import, TUI Import Data), column types guessed from a file (sample.go), a table copied to another database or server (copytable.go). No TUI/CLI deps
│   ├── query/               # script executor: a Session per query tab (pgmo OpenSession), statements sent one by one (extended protocol), result sets, notices, command tags, psql-worded errors, transaction state, cancel; Max fetch rows (stop reading, cancel the statement; inside a transaction block a row-limited portal, portal.go), a RowSink for Results To File, column kinds per type OID (cells stay the server's text); plans on the session itself (plan.go: ExplainEstimated, WithActualPlan — EXPLAIN ANALYZE in a rolled-back block or savepoint — merged into one EXPLAIN JSON document with each statement's Query Text); parse.go: Parse, the syntax check through the protocol's Parse message
│   ├── topology/            # Replication Topology without a screen: collects each monitored server's replication observations and correlates them into nodes and links (model.go, collector.go)
│   ├── explain/             # parses EXPLAIN (FORMAT JSON) into an operator tree; derived figures and warnings; the plan as FORMAT TEXT; plan comparison. No TUI/DB deps
│   ├── dump/                # pg_dump / pg_restore / pg_dumpall runner: tool discovery, version check, the run's own password file (dump.go: P10.3's pg_dump --schema-only); runfiles.go: that file's end, by the run or, after a kill, by the next pgMS; backup.go: Dump in any format through a staging path renamed over the destination, --verbose lines as progress (P13.3); excludes.go: the exclude patterns that match nothing, by a pg_dump stopped once it has matched them; restore.go: the archive's format by its first bytes, pg_restore --list read into an Archive, Restore with pg_restore's refusals said first and its benign transaction_timeout error on servers before 17 set apart (P13.4); globals.go: DumpGlobals, pg_dumpall --globals-only/--roles-only/--tablespaces-only through the same staging (P13.5); quote.go: the command line shown, quoted for POSIX shells or cmd; the rest P13; decisions.md D12
│   ├── health/              # the health report without a screen: Checks (ID, minimum version, privilege, run) over pgmo's catalog-wide reads, each under its own time limit; findings with severity, figures, explanation and a fix script, and what was not checked and why; shared by the Health Report panel and `maint health`
│   ├── maintenance/         # the Maintenance menu without a screen: VACUUM/ANALYZE/REINDEX/CLUSTER/REPACK/REFRESH through pgmo's writes on a session of the run's own, its pg_stat_progress_* row (by PID) worded as one sentence, its notices kept
│   ├── indexadvice/         # the B-tree indexes worth testing for a statement, out of its EXPLAIN (VERBOSE) and its tables' catalog facts (Candidates), and the pick among tested ones (Best); query.Session.SuggestIndexes does the testing
│   ├── objsearch/           # the name typed to search objects by, qualified or not, read into pgmo's filter; shared by Find Object and `object search`
│   ├── scripting/           # Script As without a screen: per family, the verbs and their pgmo Scripter call; shared with the CLI
│   ├── serverlog/           # a server log file read as entries (its last 16 MB, an unfinished last entry held back) and followed; shared by the Server Log viewer and `server log`
│   ├── sqltext/             # the one PostgreSQL lexer: tokens, statement splitter, StatementAt, statement heads, CREATE INDEX statements, routine bodies, ASCII folding
│   ├── format/              # Format Document: the PostgreSQL SQL style; JSON and XML come from gokit
│   ├── version/             # pgms version metadata (ldflags → BuildInfo → "(devel)"; InstallChannel: Store/Homebrew/APT/release)
│   ├── cli/                 # the command line (P16, docs/cli.md): Main, help, tree.go; spec (the tree as data), args (parser), connect (options → config.Connection, failures → exit codes), output (envelope, renderers, Sink), safety (the PostgreSQL classifier; funcs_gen.go and keywords_gen.go from scripts/gen-safety-funcs.sh; calls.go the function calls in a statement, settings.go SET and set_config, names.go names as the server compares them; writes.go the table writes --max-rows-affected checks, on the server in cmd/query_writes.go), audit (audit.jsonl), agent (guide, schema), cmd (profile, query, plan handlers)
│   └── tui/                 # the application: app shell, Object Explorer, Details, Properties, query panels, dialogs
│       ├── generate_scripts_dialog.go # Generate Scripts... on a database: General (engine pgMS or the local pg_dump --schema-only, privileges, query window or file) and Objects (scripting.ObjectGroups ticks); runs as a Background Task
│       ├── sqledit/         # what makes a tuikit editor a PostgreSQL editor: highlighter (routine bodies as code), line states, Ctrl+Enter statement, indent, paired tokens at the caret, word rules, the tabs that are data (literals, COPY rows)
│       ├── sqlparse/        # completion scope: tokens, cursor context, the query tree (CTEs, derived tables, aliases, set operations, DML targets), clause state, PL/pgSQL statements as the SQL they run and the names they can use, what a DDL statement or GRANT takes, the incremental statement-span cache, the table names a script needs to exist (table_names.go)
│       ├── planview/        # EXPLAIN viewer control: a native TabGroup of Plan, Tree, JSON, Text and Summary pages; Plan/Tree share one operator child (operator_page.go) with Node Properties; toolbar commands (commands.go)
│       ├── topoview/        # placement of the Replication Topology graph's cards and routing of its links, on rectangles only: physical trees, layered and compact logical graphs, obstacle routing within a budget, badges
│       ├── dashboard/       # Activity Monitor dashboards as containers.ChartSections over a plain view model
│       ├── gate/            # may this connection be offered this action? privileges and role attributes; fails open
│       │
│       ├── activity_monitor.go # Activity Monitor panel (Tools menu, toolbar 📈, a server's context menu, footer Monitor): tabs, the one collector feed (rate, Pause, Retry), its own RoleActivityMonitor connection, layout; showActivityMonitorFor
│       ├── activity_monitor_canvas.go # the History and Sample pages: a charts.ChartCanvas per tab (canvasFor) bound to its size, amCanvasKey, renderer, scrolling and the pinned chart column
│       ├── activity_monitor_draw.go # its one TabGroup (tabBar: pages, header with the [⟳] button, tool row, collector text)
│       ├── activity_monitor_history.go # the store → dashboard.HistoryView: series per panel, KPIs, chart and wait colours
│       ├── activity_monitor_input.go # its keys (the group's Tab and page keys, then P, R, +/-, I/S/W/A) and mouse (all through the group)
│       ├── activity_monitor_locks.go # pg_locks and pg_stat_progress_* reads → the Locks and Progress grids' rows, each joined to its process; relations of other databases named (relNames)
│       ├── activity_monitor_processes.go # a pg_stat_activity read → the Processes and Blocking grids' rows (procRows): NULLs, ages on the server's clock, the blocking tree drawn
│       ├── activity_monitor_proctab.go # the Processes, Blocking, Locks and Progress tabs (amProcTab, gossms's Sessions/Block): read on show and R, Idle/System, Waiting Only and Auto Refresh switches, clipped values previewed on hover (Processes: the query), Cancel Query / Terminate Session gated on gate.SignalRights; each a TabGroup page (focus, clipboard, overlays)
│       ├── activity_monitor_sample.go # the newest sample → dashboard.SampleView: bars, top wait events, busiest databases
│       ├── activity_monitor_stats.go # the Lock Stats and Recovery tabs' rows (PostgreSQL 19: pg_stat_lock, pg_stat_recovery), the server's own state: no process, no signals
│       ├── activity_monitor_toolbar.go # its rate (a ChoiceSelector)/Pause/Retry row (a process tab's switches), placed by the group with the title's Refresh; the first-load spinner, header()
│       ├── activity_monitor_waits.go # the grid tabs' wait hints: a heavyweight-lock wait per event (lockWaits), any other by the server's description (pg_wait_events, read once per server, 17+) and its type (waitTypes); the blockers with their state (hintGridRows, a CellTooltipSource: the wait_event of Processes, Blocking and Progress, an awaited lock's locktype on Locks)
│       ├── activity_monitor_tooltip.go # a History chart's pinned readout (charts.Pin): bucket times, follow, drop
│       ├── app.go           # root App: NewApp, Run (tuikit loop.EventLoop via eventLoop), buildUI, layoutAll, draw, wake queue (postAndWake, drainPending), quit, setStatus/logStatus
│       ├── app_connections.go # Object Explorer's connections: connectServer (background dial, cancel), rememberConnection, Disconnect, closeConnections; activeServerConn/connOrFirst; connectForActivityMonitor (the panel's own RoleActivityMonitor connection)
│       ├── app_dialogs.go   # dialogOf lazy slots: one accessor per dialog type, registered in App.modals on first use; setScreen, builtDialog
│       ├── app_explorer_data.go # the App's side of Object Explorer: loadChildren (background, latest, repair on panic), selection → status bar, database-privilege priming and Details, the node context menu, refreshSelected
│       ├── app_events.go    # handleKey/handleGlobalKey (app-wide bindings), handleMouse, routeRelease, gesture ownership, overlay snapshot
│       ├── app_focus.go     # which half has the keyboard (PanelManager.Focused()): explorer/panels focus, hiding and showing Object Explorer, Ctrl+Tab cycle, next/prev/jump panel
│       ├── app_panel_actions.go # File > Open (several files at once, openChosenFiles; one already open is raised, activateOpenFile; openPath: a query file decoded by its BOM, a .json that parses as an EXPLAIN plan in a plan panel, or a picture file by its bytes), Reopen as Windows-1252, Save Execution Plan As... and a plan panel's Save, `pgms file.sql` (OpenAtStartup, connected by the first connect)
│       ├── app_panel_close.go # closing a panel (Disposable, memory reclaim), Ctrl+W and requestQuit with their open-transaction and unsaved-text prompts
│       ├── app_query_actions.go # query panels from the App: New Query, connectForQueryPanel/dialQueryPanel (own RoleQuery connection + session), File > Save/Save As (writeQueryFile, the file's own encoding and line ends), the Query menu, toolbar buttons, confirmOpenTransaction
│       ├── app_saves.go     # config.json saves off the UI goroutine (saveConfig, one job at a time) and FlushSaves after the loop
│       ├── backup_common.go # what the Backup, Restore and Globals dialogs share: form rows (server, path and buttons, two fields on a line), the status line and progress view's wording, the throttle on a client tool's progress lines, recording a backup that succeeded in the local history and the folder a generated destination goes in
│       ├── backup_history_dialog.go # Backup History (P13.6): the backups pgMS ran, from the local history — a database's View Backup History (Restore... opens Restore Database on one) and the Restore dialog's History (every cluster's archives; Restore... fills the form)
│       ├── backup_dialog.go # Back Up Database... (a database, the Databases folder): gossms's form over the local pg_dump — database, format, jobs, contents, compression, destination, schema/table patterns; the client found async
│       ├── backup_dialog_actions.go # the Backup dialog's Browse, Validate (the pg_dump command line), Start (destination and exclude pattern checks, their prompts), the run as a Background Task and its progress view
│       ├── backup_dialog_input.go # the Backup dialog's keys and mouse: FormDialog's, then the format's rules
│       ├── cell_value.go    # Show Value by column type OID: json/jsonb pretty-printed and xml in a highlighted value panel, a bytea picture in a PicturePanel, text sniffed by shape; setLanguage (format.Language → highlighter)
│       ├── clipboard.go     # Copy/Cut/Paste/Select All over the active target (dialog field or panel host), the text-field right-click menu
│       ├── completion_arguments.go # a call's parameters as `name => ` where an argument starts (the overloads that fit what is given), procedures after CALL
│       ├── completion_candidates.go # IntelliSense's popup rows: relations, schemas, routines, types, columns, references (pgsql.QuoteIdent on every insert; a typed `"` is kept by completion_provider.go's finishItems), nameMatch, sortItems, softenExactMatches
│       ├── completion_ddl.go # what DDL, GRANT, COPY and the maintenance statements take (sqlparse.DDLAt): objects of the kind named, routines with their argument types, a table's columns and the constraints each statement takes (takesConstraint; ON CONFLICT ON CONSTRAINT's too), types
│       ├── completion_expand.go # a `*`'s or `o.*`'s columns written out, all columns of an INSERT's empty list; all of them or nothing
│       ├── completion_follow.go # the fixed words after a statement's leading keyword, a set operator, a WITH's list or a sort item; statementFinalWords, Soft once typed in full
│       ├── completion_inventory.go # IntelliSense's metadata: one pgmo.Catalog, with the tables' constraints read beside it, per identity and database (completionKey), loaded on first use (latest, repair on panic), indexed by schema and name, search_path lookups, the editors waiting on a load
│       ├── completion_joins.go # a join's condition where its ON starts, from the foreign keys between its two sides (either direction, composite, a partition through its parents)
│       ├── completion_keywords.go # IntelliSense's keyword lists per position: a statement's first word, after a FROM item, beside an expression's columns
│       ├── completion_plpgsql.go # what a PL/pgSQL body adds to completion: its statements' first words by block, the words RETURN, FOR, RAISE and the like take, its own names and a row variable's fields
│       ├── completion_provider.go # the SQL editor's completion provider (installCompletion): the cursor's statement and scope (sqlparse), then relations, columns, members, types or keywords by position
│       ├── completion_relations.go # resolving a statement's references to columns: relations through the search_path, CTEs ahead of tables, derived tables' and CTE bodies' select lists, functions' result columns, alias column lists
│       ├── completion_settings.go # configuration parameters after SET, SHOW, RESET and ALTER SYSTEM/DATABASE/ROLE ... SET (sqlparse.SettingAt), an enum's or boolean's values; one pg_settings read per server identity, on first use
│       ├── column_meta.go   # Query > Output Column Metadata (toolbar Meta, a toggle): each result set's column names and types, added to a run's Messages
│       ├── connect_dialog.go # Connect to Server: the properties and Connection String pages (propsheet.Form in a controls.TabGroup) per authentication method, Service and SSL Mode choices (typed dropdown bindings), the options the form builds
│       ├── connect_dialog_buttons.go # its button row: the native ButtonGroup's actions and gates, Connect from the form
│       ├── connect_dialog_connecting.go # its attempt: the connecting state, spinner and cancel
│       ├── connect_dialog_connstr.go # its Connection String page: the masked string built from the fields, the typed string parsed back (pgmo.ParseConnectionString), its right-click menu
│       ├── connect_dialog_draw.go # its layout (two panes or one by terminal width), Custom Properties or Entra guidance, spinner
│       ├── connect_dialog_history.go # its History pane: saved connections, row labels, Delete and Profile...
│       ├── connect_dialog_ssh.go # its SSH Tunnel page: the draft's rows and notes, the SSH-mode preview, the submit that saves, authorizes and dials an SSH route, its " via <ssh host>" label suffix
│       ├── connect_dialog_ssh_prompts.go # its SSH prompts: the unknown-host-key (TOFU) confirmation and the key passphrase dialog, each retrying only while current
│       ├── connect_dialog_ssh_reauthorize.go # its Re-authorize action for a locked not-authorized SSH record: reads the trust decision off the UI goroutine, confirms the full route (control characters quoted), then rewrites the record under a new id in a worker; a stale owner, record or trust decision refuses
│       ├── ssh_error_dialog.go # SSH Connection Error dialog: the frozen attempt report and Save diagnostics… to a private file
│       ├── connect_dialog_input.go # its keys and mouse: the outer ring (History, the pages, Custom Properties, buttons), one gesture owner per press
│       ├── copy_table_dialog.go # Copy Table To (a table; pgMS's own): its rows into a new or existing table of any connected server and database, through dataload.CopyTable
│       ├── device_code_dialog.go # attempt-scoped Entra Device Code prompt: provider URL/code, Copy Code and Cancel Sign-in; no terminal stdout instructions
│       ├── cron_job_props.go # Job Properties of a pg_cron job (P14.5, gossms's agent_job_props*.go): General (schedule, command, database, user, active through one cron.alter_job; the latest run), History (its runs, the selected one's detail, View Full History)
│       ├── data_sheet.go   # what Import Data and Copy Table share: a node's data menu group (dataMenuItems) and dataSheet, a New dialog's shell whose OK runs one load in one transaction
│       ├── database_props.go # Database Properties: General (owner, encoding/locale, size), Options (ALLOW_CONNECTIONS, CONNECTION LIMIT, IS_TEMPLATE), Parameters, Privileges, Default Privileges (read-only), Comment
│       ├── detail_browser.go # Object Explorer Details: the always-present first panel (title bar, [⟳], grid), ShowNodeDetails, the per-node cache, Invalidate/Forget/PurgeConn, View > Object Explorer Details
│       ├── detail_browser_backfill.go # its slow columns: detailFill (Databases' per-row Size, Tables' one TableSizes read), runFill, backfillRows over fanOut
│       ├── detail_browser_charts.go # the chart strip under a database's record: SPACE BY KIND and ROWS bars, the pinned readout, the grid/strip split
│       ├── detail_browser_cron.go # Details of pg_cron (P14.5): the pg_cron folder's record (the scheduler's settings, the role's rights), a job's row and record, Job History's runs
│       ├── detail_browser_drill.go # its double-click: a row standing for a child selects it in the tree (DrillInto, waiting for the folder's load; landDrill drops one the user moved on from), Up's detailParent, childFolderRows
│       ├── detail_browser_group_schema.go # its Group by Schema views: a grouped folder's schemas counted, a group's objects narrowed from its folder's
│       ├── detail_browser_loaders.go # what it reads: fetchNodeDetails — the server's record, a folder's list and an object's record from the tree's own loaders re-run (an object's narrowed by its name, detailListing)
│       ├── detail_browser_module_definition.go # what the object view reads: a function's, procedure's, trigger's or event trigger's CREATE statement, an unreadable one's reason as SQL comments
│       ├── detail_browser_object_pane.go # its object view: objectDetailConfig per node type — a read-only SQL editor over the whole body in place of the grid, or a composite (a table's, view's, materialized view's, function's, procedure's): the metrics (a propsheet Form) or definition over a TabGroup with a tab per folder and one embedded browser listing the selected one (FocusGroup, mouse, clipboard, unchanged-refresh state)
│       ├── detail_browser_ops.go # its write path: the grid menu's Delete over the selected rows (selectedRowObjects, one confirmation for a batch, a solo type withheld with a note, gated per row)
│       ├── detail_browser_principal.go # a role's tabbed Details (gossms e87fac0, tuikit GridTabs): principalDetailPane — General a read-only Form, one read-only grid per other page under the panel's header bar, each page loaded when first shown, cached under a hidden folder node (embeddedFolders), its sort kept
│       ├── detail_browser_roles.go # a role's pages: General, Members, Member of (Server.RoleByName), Privileges (Server/Database.RolePrivileges: every grant to or by it, and the policies naming it) and Ownership (Server/Database.Dependents), across every database the role appears in
│       ├── detail_browser_replication.go # Details of the replication family (P14.3): a replication slot's, publication's and subscription's row and record
│       ├── detail_browser_rows.go # what it shows of each object: nodeDetail (a folder-list row, extra record rows) built by the tree loaders from their listing, detailColumns per folder
│       ├── detail_browser_runs.go # its fetch lifecycle: detailRuns (latest-only, pending per node), fetch dispatch, panicRepair, the cache write, a filled view's stages (postPartial, cacheOnly) and a database record's (postUsage)
│       ├── detail_browser_schema.go # the composite Schema Details: name, OID, owner, system flag and comment above Tables, Views, Procedures, Functions (its database's folders narrowed to the schema) and Privileges (Schema.Privileges) tabs, and which writes stale them
│       ├── detail_browser_sort.go # its rows in the grid's native view (DataGrid.SetView: header/menu sort, RowKey across a Refresh), the per-node order and rowObject mapping
│       ├── detail_browser_table_summary.go # what the composite Table Details shows above its folder tabs: owner, column count, partitioning, estimated live and dead rows, sizes, last vacuum and analyze
│       ├── detail_browser_tabs.go # a composite object view's folder tabs (gossms 8953d7ef): the node's folders as a controls.TabGroup under the splitter, sharing the one embedded browser that lists the active tab (setFolderTabs, detailTabsRect, layoutDetailTabs)
│       ├── detail_browser_view_summary.go # what the composite View Details shows above its folder tabs: a view's or materialized view's CREATE statement alone (pgmo ScriptViewDefinition)
│       ├── dialog_common.go # the focusable alias
│       ├── dialog_stack.go  # Dialog: alias of tuikit's dialogs.Dialog, the shape App.modals holds
│       ├── emergency_save.go # unsaved query text to config.RecoveredDir on a UI-goroutine panic (EmergencySave) or SIGHUP/SIGTERM (SaveOnSignal)
│       ├── explorer_drag.go # the node drag toward a query editor: isDraggableNode, explorerDragText (D14 quoting, schema objects qualified), dropExplorerNode (inserts at the drop point in the query editor), the ghost
│       ├── extension_props.go # Extension Properties: General (SET SCHEMA when relocatable, UPDATE TO a reachable version), Members (read-only), Comment
│       ├── explorer_filter.go # the folder filter's model: filterProps per folder type, nodeFilter → pgmo.ObjectFilter (objectFilter, server-side only), savedFilters by IdentityKey/database/type, applyNodeFilter
│       ├── explorer_group_schema.go # Group by Schema (Alt+G, View menu, the explorer's title button): a grouped folder's flat list re-parented under one NodeSchemaGroup per schema, in place, no query; listingParent
│       ├── explorer_dependencies.go # the Used by folder of a relation, routine, aggregate, sequence, type, domain and foreign server (gossms 97294eb): pgmo's Dependents grouped per object, the note standing for none, a reference's icon type and read-only definition
│       ├── explorer_loaders.go # childLoaders: NodeType → loader registry, fetchChildren, loaderCtx (node/folder builders, DatabaseRef), listChildren, errExplorerNode
│       ├── explorer_new_menu.go # a folder's New <object>... item (P8.7b): newObjectEntries (folder type → dialog, the gate's rights; a Sequences schema group too), showNewObject re-asking the gate
│       ├── explorer_object_actions.go # the Delete, Rename and Move to Schema flows: confirm (typed for a database, CASCADE unticked), Script (pgmo.WithScript), run behind the progress dialog, reload the listing folder, the selection following a rename/move
│       ├── explorer_object_menu.go # the Rename / Move to Schema / Delete menu group: objectWithheld (system, extension member, template, the connected database or role), objectGate (the gate's target and right groups per action), objectDataName
│       ├── explorer_object_ops.go # objectOps: per node type, the noun, pgmo's Drop/Rename/SetSchema, the CASCADE checkbox, warnings, typed/solo
│       ├── explorer_objects.go # a database's folders and their loaders: one schema.name list per family, its System folder first (pgmo's ObjectFilter.System), extension members marked
│       ├── explorer_relations.go # a table's, view's, materialized view's and foreign table's folders (Columns, Constraints, Indexes, Triggers, Policies, Partitions, Rules, Statistics, Used by) and their loaders
│       ├── explorer_replication.go # replication in Object Explorer (P14.3, read only): the server's Replication folder and its slots, a database's Publications and Subscriptions, their Show Dashboard
│       ├── explorer_reveal.go # a Find Object hit's place in the tree: locateObject reads the nodes it is listed under (a partition through its ancestors, a trigger or column through its relation) and the object as its folder's loader makes it; Reveal walks them as Details drills, reading a stale folder once more and naming a filter that hides it
│       ├── explorer_cron.go # pg_cron in Object Explorer (P14.5, gossms's Agent node): the server's pg_cron folder where installed, its Jobs and Job History, the jobs' menus (Enable/Disable, View History, Delete Job..., New Job...)
│       ├── explorer_server.go # cluster-scope loaders: server folders, Databases (Template Databases first), Roles (Login/Group/System), Tablespaces, Settings
│       ├── export_data.go  # Export Data (a relation; pgMS's own): every row streamed to CSV, TSV, JSON or XML on a session of its own, as a Background Task
│       ├── format_document.go # Edit > Format Document (Alt+Shift+F): the selection's lines or the whole text through internal/format, a selection guarded in the whole document, large texts off the UI goroutine (formatRun, abandonStaleFormat)
│       ├── filter_dialog.go # Filter Settings (a propsheet.FormDialog): one propsheet.FieldsRow per filterable property, a Name (and Schema): operator dropdown and value field, a value refused when it folds to no name
│       ├── find_object_dialog.go # Find Object (Tools, Ctrl+P, a database's context menu; pgMS's own): one database's objects by name, column or definition text; debounced and latest-only; Show in Object Explorer, Open Definition with the match selected, Script As, Properties
│       ├── find_object_search.go # what it searches (pgmo's Search, SearchColumns, SearchDefinitions), the ranking (exact, prefix, substring; the user's objects before the system's), the cut at findLimit and the grid's rows
│       ├── file_stamp.go   # fileStamp: a query file's size and mtime as last read or written, for Save's changed-on-disk question
│       ├── find_replace_dialog.go # Edit > Find/Replace: tuikit's dialogs.FindReplaceDialog aimed at the active query editor; F3/Shift+F3 (findNextInEditor) and Ctrl+F3 (findWordAtCursor) with it closed
│       ├── go_to_line.go   # Edit > Go to Line (Ctrl+G): the shared line prompt over the active query editor
│       ├── index_props.go   # Index Properties (a table's or materialized view's index): General (method, key, uniqueness, predicate, its CREATE INDEX read-only), Storage (tablespace, ALTER INDEX … SET (…)), Fragmentation (pgstatindex, recommendation, Reindex/Analyze actions via internal/maintenance), Comment; definitionRow
│       ├── globals_dialog.go # Back Up Globals... (a server, P13.5): pg_dumpall's roles and tablespaces to an SQL script on this machine — contents, without role passwords (forced for a role known not to be a superuser), without privileges; Validate, the run as a Background Task in an in-place progress view
│       ├── health_panel.go  # Health Report (Tools, a database's context menu; pgMS's own): one panel per connection and database over internal/health on the log viewer's shell (viewer_panel.go); the run in the background with its progress, Stop, and a report kept until the next is whole
│       ├── health_panel_actions.go # its toolbar and cell menu: Go to Object (healthObjectSteps, Reveal), Open Fix Script in a query window, Show Passed, Check Bloat, Export of every check
│       ├── health_panel_rows.go # its rows (findings by severity, then what was not checked, then the passed), the details pane's text and the export's table
│       ├── import_data_dialog.go # Import Data (a table) and Import File to New Table (the Tables folder): the file asked first, then General, Columns (the mapping, or the new table's columns with guessed types) and Preview; \copy as the script
│       ├── help_dialog.go   # F1 help: the keyboard and mouse reference (helpLines) in a tuikit TextDialog
│       ├── latest.go        # latest: alias of tuikit's loop.Latest, the latest-only load lifecycle
│       ├── log_viewer.go    # Server Log viewer (P11.6, gossms's Log File Viewer): one panel per connection over pgmo's server log — state (format, selected files, follow tail) and construction on tuikit's GridDetailView
│       ├── log_viewer_draw.go # its draw and the details pane's text (the entry's every field and text)
│       ├── log_viewer_files.go # its Format and File selectors, the merge checklist (tuikit's staged ChecklistSelector), Export; Tools > Server Log and the server menu's entry (showLogViewerFor)
│       ├── log_viewer_input.go # its own keys (F5, F for Follow, Esc in the filter) around the composition's, and the flush of a held follow step
│       ├── log_viewer_load.go # its read (ServerLog, LogFiles, each file's last 16 MB through LogParser), Follow's step (new bytes, truncation, rotation; held during a gesture or popup), Rotate (pg_rotate_logfile)
│       ├── log_viewer_rows.go # its grid columns (optional ones by what the entries carry), the filter, the summary line, the sort
│       ├── log_viewer_toolbar.go # its toolbar cells, Rotate's gate (ServerLog.CanRotate), the selectors' labels
│       ├── maintenance.go   # Object Explorer's Maintenance cascade (database, table, materialized view, index): verbs, gate (owner, database owner, MAINTAIN/pg_maintain on 17+, USAGE on the schema), confirmation with Script, the run behind the progress dialog, server notices shown after (NoticesDialog)
│       ├── menu.go          # the menu bar (buildMenus, newMenuBar; Global items own their shortcut, reportDisabledShortcut), Edit's Undo/Redo, About pgMS
│       ├── new_cron_job_dialog.go # New Job (pg_cron): name, schedule, command, database, user, active — one cron.schedule or cron.schedule_in_database
│       ├── new_database_dialog.go # New Database: General (name, owner, template, tablespace, strategy, encoding and locale), Options (connections, Is template) — one CREATE DATABASE — Privileges, Comment
│       ├── new_extension_dialog.go # New Extension: an extension the database has not installed, its version, schema and CASCADE (the control file's facts shown), Comment; an untrusted one refused to a non-superuser
│       ├── new_in_schema.go # what the P8.7c New dialogs for an object in a schema share: the prefetch (schemas, pgmo UsedNames, roles), the Name/Schema rows and their check (taken per namespace, CREATE on the schema), typed name lists (SplitIdentifiers), relFolderDialog for a relation's folder
│       ├── new_index_dialog.go # New Index (a table's or materialized view's Indexes): General (name or the server's, method, UNIQUE, NULLS NOT DISTINCT, CONCURRENTLY, INCLUDE, WHERE), Columns (keys or (expressions), order, nulls, opclass, collation), Storage — one CREATE INDEX — Comment; readRelation, shared with Trigger and Policy
│       ├── new_object_dialog.go # newObjectDialog[P]: the shell every New dialog is built on — one prefetch building every page, OK/Apply/Script Changes running each page's apply in order, a half-done create reported (createFailed); dbFolderDialog for a database's folder
│       ├── new_object_lists.go # itemList: the list page of the P8.7c New dialogs (columns, keys, arguments, labels, attributes, checks) — a ListEditor over new items, detail rows locked with none selected, Move Up/Down where order is the object's
│       ├── new_object_pages.go # what the New dialogs share: the typed name (FoldIdent, 63 bytes, taken), the Owner picker, the Privileges and Comment pages run after the CREATE
│       ├── new_policy_dialog.go # New Policy (a table's Policies): name, permissive/restrictive, command, roles, USING/WITH CHECK checked per command, the table's row level security shown — one CREATE POLICY — Comment
│       ├── new_role_dialog.go # New Role: General (attributes gated per right, password, expiry), Member Of (IN ROLE, gated), Members (ROLE / ADMIN) — one CREATE ROLE — Comment
│       ├── new_routine_dialog.go # New Function / New Procedure: General (name, schema, language — USAGE from its ACL, an untrusted one a superuser's — a function's result), Arguments (modes, types, defaults, ordered), Definition (the body, dollar-quoted), a function's Options, Parameters (SET clauses into the CREATE) — one CREATE — Privileges, Comment
│       ├── new_schema_dialog.go # New Schema: General (name, AUTHORIZATION owner), Privileges, Comment
│       ├── new_sequence_dialog.go # New Sequence: General (name, schema — refused without CREATE on it — UNLOGGED, every CREATE SEQUENCE option, bounds checked as the server works them out), Privileges, Comment
│       ├── new_table_dialog.go # New Table: General (name, schema, UNLOGGED, PARTITION BY), Columns (type, NOT NULL, default/identity/generated, Primary key ticks), Constraints (PK, UNIQUE, CHECK, FK, EXCLUDE; rows locked by kind), Storage (tablespace, WITH) — one CREATE TABLE — Privileges, Comment
│       ├── new_tablespace_dialog.go # New Tablespace: General (name, owner, location), Options (the four planner/I/O parameters), Privileges, Comment
│       ├── new_trigger_dialog.go # New Trigger (a table's, view's or foreign table's Triggers: timing, events, UPDATE OF, row/statement, WHEN, a function returning trigger and its arguments, constraint trigger, transition tables; TRIGGER on the relation from its ACL) and New Event Trigger (event by version, tags, a function returning event_trigger) — one CREATE — Comment
│       ├── new_type_dialog.go # New Type ▸ Enum (labels, ordered) / Composite (attributes) / Range (subtype and its options), and New Domain (base type, collation, default, NOT NULL, CHECKs) — one CREATE — Privileges, Comment
│       ├── new_view_dialog.go # New View (columns, check option, security barrier/invoker, the query) and New Materialized View (columns, WITH NO DATA, the query, Storage) — one CREATE — Privileges, Comment
│       ├── object_explorer.go # Object Explorer pane: explorerNode, the TreeView driven by a controls.TreeModel (rows, Reload, SetChildren, selection survival by nodeKey), ReloadFolders and ReloadListing after a write, roots per connection, node paths
│       ├── options_dialog.go # Tools > Options (icons, color theme, cell/text lengths, indent, fetch rows, IntelliSense, export) and applyColorTheme
│       ├── panel_title.go   # connectionHeader, and the ⟳ title HeaderBar a TitleFrame panel keeps (newRefreshHeader, setRefreshHeader, panelHeader)
│       ├── prop_apply.go    # the Properties OK/Apply/Script Changes pipeline: dirty pages' applies in order, pgmo's statement observer telling which reached the server (those reload), Details staleness; the script opened in a query window on the dialog's connection and database
│       ├── prop_comment.go  # the Comment page every sheet shows (COMMENT ON; clearing removes it): commentPage for an object its owner writes, over commentForm
│       ├── prop_dialog.go   # PropDialog: the Properties dialog over tuikit's propsheet.PropertySheet — propPage, show and its reloading forms, page loads (latest per page, repair on panic), requireConn
│       ├── prop_grid_helpers.go # helpers Properties pages share: redrawGrid/resetGrid, autoAlignFormGrids, the Owner picker's stand-in
│       ├── prop_parameters.go # the Parameters list editor: ALTER DATABASE/ROLE … SET defaults (a role's per-database ones under a Database column), a routine's SET clauses, a relation's or index's storage parameters (literal values, under a Storage page's lead rows)
│       ├── prop_privileges.go # the Privileges page: grantees (PUBLIC, every role) over the privileges a securable kind accepts, cells cycling Grant / Grant With Grant / (none), one GRANT or REVOKE per change kind and grantee
│       ├── picture_panel.go # PicturePanel: a bytea cell's picture (\x… hex) decoded off the UI goroutine and rendered by gotuipic, zoom, tone, sextant/ASCII, sniffPictureHex
│       ├── picture_panel_draw.go # the picture panel's toolbar facts and the art, centred or scrolled
│       ├── picture_panel_input.go # the picture panel's toolbar, keys, mouse and Save As (the original bytes)
│       ├── profile_dialog.go # Connection Profile (a propsheet.FormDialog): names a saved connection for the command line and sets its operation ceiling (Connect's Profile...)
│       ├── plan_compare_open.go # Compare Showplan... (against a .json plan) and Compare with ▸ (another open plan): the Query menu's and a plan's right-click menu
│       ├── plan_compare_panel.go # PlanComparePanel: two plans' statement properties and paired nodes (explain.CompareStatements), per-side statement pickers, Enter opens a side's plan at the node; a containers.ReportRegions
│       ├── plan_panel.go    # PlanPanel: a top-level window over one planview.PlanView (Top Queries' Show Plan, the Execution Plan tab's Open Source Plan in New Panel, File > Open of a .json plan), openPlanPanel; Save writes its .json
│       ├── progress_job.go  # runWithProgress: a menu-driven write behind tuikit's progress dialog (Cancel, the reveal delay, serverWriteTimeout)
│       ├── query_panel.go   # QueryPanel (P9.4): editor over results behind a splitter, its connection/session/transaction-state fields, Results To Grid/Text/File mode, Dirty/Text, layout, focus
│       ├── query_panel_draw.go # the connection bar's data (a controls.HeaderBar: server | user (pid), the database as its action; the transaction state's text), the results status line (the grid's own row, the TabGroup's footer under the other pages) and its Max fetch rows alert; the panel's label and hover preview in the tab drop-down (ListTitle, ListPreview)
│       ├── query_panel_exec.go # Execute/Execute Selection on the session in the background, Cancel (cancel request), Reconnect, Close, endTransaction, setResult
│       ├── query_panel_input.go # keys (F5, Ctrl+Enter, Ctrl+R, Ctrl+PgUp/PgDn, splitter) and mouse routing with drag zones: connection bar, editor, splitter, or the results TabGroup (which owns capture inside the results area)
│       ├── query_panel_export.go # Results To File (the destination asked first, rows streamed to CSV through a temp file committed only by a clean run) and Export Results (the set on screen, in the order shown, to CSV/TSV/JSON/XML; gokit export, kinds by type OID)
│       ├── query_panel_copy_as.go # Copy As (the results grid's cell menu; pgMS's own): the selected rows as INSERT statements, an IN (...) list or a Markdown table
│       ├── query_panel_names.go # unknown table names underlined (option, off by default): sqlparse.TableNames read after a pause in typing, checked on Draw against the inventory already loaded, the session's search_path and its temporary relations
│       ├── query_panel_plan.go # Query > Estimated Execution Plan and Actual Execution Plan (toolbar Est.Plan / Act.Plan): the Execution Plan tab (a planview.PlanView, Open Source Plan in New Panel to a PlanPanel at the selected node), the prompt before an actual plan of a script that writes
│       ├── query_panel_session.go # the session's half of the connection bar (P9.8): the header's database picker (a new connection — no USE; Use Database on a database node, the active window's database emphasised) and sessionStrip, its right-hand content: transaction state, search_path and statement_timeout (set_config, set again on the next session), Autocommit off (psql's); the Query menu's items for them
│       ├── query_panel_sort.go # the results grid's native sort bound to typed comparison (DataGrid.OnSortRequest): by type OID (NULL last), display-only permutation, large sets off the UI goroutine
│       ├── query_panel_sort_values.go # cells whose text order is not their value's, read into sort keys: dates and timestamps (BC, long years, ±infinity), intervals, inet/cidr, pg_lsn
│       ├── query_panel_tabs.go # result tabs as one persistent controls.TabGroup (bindResultTabs): a page per set borrowing the shared grid (or text), the Execution Plan and Messages as children of their own (error lines coloured, Enter/double-click goes to the error's line), alignment by column kind
│       ├── query_panel_text.go # Results To Text: a set in psql's aligned format (centred headers, numbers right, "+" continuations, "(n rows)"), large sets formatted off the UI goroutine
│       ├── query_panel_whatif.go # Query > What-If Index..., Query > Suggest Indexes and the plan menu's What-If Index / Hide Index / Suggest Indexes (pgMS's own): the run through launch, an index drafted from a plan node (explain.Node.ConditionColumns), the CREATE EXTENSION script offered when hypopg is missing
│       ├── replication_dashboard.go # Replication Dashboard (P14.3, gossms's Always On dashboard): state, the refresh loop and its reads, rows applied in place, Show Dashboard's entry point
│       ├── replication_dashboard_draw.go # its regions (containers.ReportRegions: header, three section grids sized to their rows, hint), drawing, keys and the Enter drill between senders, slots and subscriptions
│       ├── replication_dashboard_rows.go # its grid rows and derived figures (lag, retained WAL, issues), the role summary: pure functions of one reading
│       ├── topology_collection.go # Replication Topology: a collection pass, cancelled by a new choice of servers; its outcome held while a gesture or popup is open; the last sample marked stale when one fails
│       ├── topology_dashboard.go # the Replication Topology panel (TopologyDashboard): state, its tabs (topologyView), bounds, close and entry point
│       ├── topology_details.go # the details of the selected card or row, with their provenance, and the pane under the graph that shows them
│       ├── topology_diagnostics.go # Severity, evidence and DBA investigation for unresolved observations, operational warnings and collection errors
│       ├── topology_draw.go # the panel around its views: title, tabs, summary line, status and footer
│       ├── topology_filter.go # its filter: the InputField "/" opens over the footer row, and what a term matches
│       ├── topology_graph.go # what the graph shows (overview, physical, logical, focus): cards, links and physical groups, handed to topoview, which is asked again only when they change
│       ├── topology_graph_draw.go # draws the graph canvas: server cards, links, badges and their styles
│       ├── topology_input.go # the panel's keys and mouse
│       ├── topology_panes.go # its two views (grid, graph canvas) and the filter field as the stops of one containers.Panes, only the view on screen having bounds
│       ├── topology_registrations.go # the registered connections it may sample: the list to choose from, the explicit subset or all, and the choice kept across a reconnect
│       ├── topology_rows.go # its rows (servers, relationships, slots, workers, errors) and the grid that lists them
│       ├── topology_tree.go # a cycle-safe hierarchy of the discovered relationships, which the graph's filter walks so that a match keeps its upstream servers
│       ├── replication_props.go # read-only Publication Properties (General, Tables, Filter Rows, Published Tables) and Subscription Properties (General, Tables with sync state), W11
│       ├── restore_dialog.go # Restore Database... (a database, the Databases folder): gossms's dialog over the local pg_restore — archive file, target database, --create/--clean/--if-exists, single transaction, jobs, no-owner/no-privileges; the client found async, the rules that grey what pg_restore refuses
│       ├── restore_dialog_actions.go # the Restore dialog's Browse (a folder's toc.dat), History (the local backup history), Validate (the pg_restore command line), Analyze (pg_restore --list), Start (planRestore: the archive and the server's databases checked, an existing target typed-confirmed, a missing one created) and the run as a Background Task with a percentage over the archive's entries, and its progress view
│       ├── restore_dialog_draw.go # the Restore dialog's Draw and Backup Information view (header, entries by kind)
│       ├── restore_dialog_input.go # the Restore dialog's keys and mouse: FormDialog's, the inspect view's buttons
│       ├── role_membership.go # Role Properties' Member Of and Members pages: a toggle grid of Granted/Admin (+ Inherit/Set on 16+) per other role, one GRANT or REVOKE per change
│       ├── role_props.go    # Role Properties: General (attributes, connection limit, password and its expiry), the membership pages, Parameters, Comment
│       ├── routine_props.go # Function and Procedure Properties: General (owner; a procedure's SECURITY DEFINER), a function's Options (ALTER FUNCTION's attributes), Parameters (SET clauses), Definition (read-only), Privileges (EXECUTE), Comment; the overload found by argument types (routineKey)
│       ├── safego.go        # safego/safegoRepair/fanOut over tuikit's loop.Runner: a background panic becomes a log entry and a status message
│       ├── schema_props.go  # Schema Properties: General (owner), Privileges, Default Privileges (read-only), Comment; Properties... on the context menu (propertiesAction, app_explorer_data.go)
│       ├── scripting.go     # Object Explorer's Script <Noun> as ▸ verb ▸ New Query Editor Window / File... / Clipboard cascade: node type → internal/scripting family, generated off the UI goroutine
│       ├── sequence_props.go # Sequence Properties: General (owner, every ALTER SEQUENCE option, Restart with, bounds following AS), Privileges, Comment
│       ├── server_settings_props.go # Server Settings (the Settings folder's and each setting's Properties): Settings (pg_settings filtered, the selected one's details, ALTER SYSTEM SET/RESET then pg_reload_conf), Configuration Files (pg_file_settings, read-only)
│       ├── table_props.go   # Table Properties: General (owner, row-level security), Columns and Constraints (read-only grid + detail), Storage (size, tablespace, storage parameters; storageForm, shared), Privileges, Comment
│       ├── tasks.go # the Background Tasks registry over tuikit's loop.Tasks: wiring, the status bar's "N tasks running", each finish's wording
│       ├── tasks_dialog.go # Tools > Background Tasks: every task, running or finished, and Cancel Task
│       ├── text_encoding.go # decodeTextFile/encodeTextFile: a query file's bytes ↔ editor text by its BOM and line ends (gokit textenc)
│       ├── tablespace_props.go # Tablespace Properties: General (owner, location, size), Options (the four planner/I/O parameters), Privileges, Comment
│       ├── status_history_dialog.go # every status message this session, newest first (click the status line)
│       ├── styled_lines_row.go # styledLinesRow: an unfocusable propsheet.Row of fixed styled text lines, Filter Settings' header
│       ├── status_menu.go   # the footer's ten numbered buttons (Midnight Commander's function-key bar): the focused pane's actions, Alt+1..9/Alt+0, More
│       ├── top_queries_panel.go # Top Queries (P11.5, gossms's Query Store panel): pg_stat_statements through one database — the orders, state, regions (containers.ReportRegions: header naming the ranking, tool rows, chart, grids), the chart
│       ├── top_queries_panel_actions.go # its Show Plan (EXPLAIN of the normalised text, generic on 16+, as JSON), Open in Query Window, Reset Statement/All
│       ├── top_queries_history.go # its interval view: the readings kept while open, windows as differences of two, the per-statement history series (W13)
│       ├── top_queries_panel_choices.go # its Order, Window, Database, Top and Statements selectors as containers.ChoiceSelectors (gossms query_store_panel_choices.go)
│       ├── top_queries_panel_input.go # its F5, clipboard and routing into its regions; Tools > Top Queries and the context menus' entry (showTopQueriesFor)
│       ├── top_queries_panel_load.go # its read (StatStatements + Top), the summary line, the details pane's counters
│       ├── top_queries_panel_toolbar.go # its selector and action rows: labels, gates and reasons
│       ├── tree_node.go     # NodeType (the tree's node kinds), nodeData (the PostgreSQL payload of a node), nodeKey
│       ├── tree_node_icons.go # nodeIcon: a node's glyph per icon style, folder open/closed, dimmed
│       ├── tree_node_kinds.go # nodeKinds: one row per NodeType (folder/object/expandable, display name, glyphs)
│       ├── update_check.go  # Help > Check for Updates: the GitHub releases API, semver compare; a Store install makes no request
│       ├── update_dialog.go # UpdateDialog: installed vs. latest release, then the releases link or, for Homebrew/APT, the upgrade command
│       ├── view_props.go    # View Properties (General: owner, check option, security_barrier/invoker; Definition; Columns; Privileges; Comment) and Materialized View Properties (General, Definition, Columns, Storage, Privileges, Comment)
│       ├── viewer_panel.go  # newViewerPanel (gossms's): the containers.GridDetailView the Server Log viewer is built on, its grid wired to the app's copy and cell width
│       ├── what_if_compare.go # what a What-If Index or Suggest Indexes run adds to a PlanComparePanel: the cost change and a row per index above the properties, an index's CREATE INDEX [CONCURRENTLY] script
│       └── what_if_dialog.go # WhatIfDialog (a propsheet.FormDialog): the CREATE INDEX statements to plan with and the existing indexes to plan without
└── docs/                    # testing (lab), verification, ui-rules, db-rules, decisions, open-threads, upstream, cli; ico/, release/
```

`internal/tui` is a flat package: every file gets a row here when created
(`TestPackageMapListsEveryTUIFile`, `package_map_test.go`, enforces it).

`planview`, `topoview`, `sqlparse` and `dashboard` are leaves (tuikit, gokit +
stdlib only, never `tui`; `planview` also `internal/explain`); `gate` imports `internal/db`, `pgmo` and `tuikit/controls`, never
`tui`.

## Common tasks

Adding a dialog, a Properties page, an Object Explorer node type, a menu or
toolbar item: as goSSMS (`~/go/gossms/ARCHITECTURE.md` § Common tasks), with
pgmo in place of gosmo. Rewritten here when the first instance of each lands.

## The mouseDragging idiom, postAndWake, latest

As goSSMS (§ The mouseDragging idiom, § Async result delivery: postAndWake,
§ Latest-only loads: latest) and tuikit's `ARCHITECTURE.md` § Mouse gestures.

## Developing against local pgmo, tuikit and gokit checkouts

The `dev-with-local-pgmo` skill and `CLAUDE.md` own this. `go.mod`'s
`replace` directives for `../pgmo`, `../tuikit` and `../gokit` are **active**
in development; a clone without the siblings does not build. At release: tag and
push each library, bump its `require`, comment out its `replace`, build and
test clean, then tag pgms.

## Dependencies

Direct requires:

| Package | Purpose |
|---------|---------|
| [github.com/gdamore/tcell/v3](https://github.com/gdamore/tcell) | Terminal rendering, keyboard and mouse events |
| [github.com/radix29/pgmo](https://github.com/radix29/pgmo) | PostgreSQL management objects |
| [github.com/radix29/tuikit](https://github.com/radix29/tuikit) | Widgets, dialogs, layout, charts |
| [github.com/radix29/gokit](https://github.com/radix29/gokit) | Shared stdlib-only helpers extracted from goSSMS (D11): fileutil (OpenLog included), secret (pgms.key and password sealing), textenc, textutil, slicex, export, JSON/XML formatting |
| [github.com/radix29/gotuipic](https://github.com/radix29/gotuipic) | Picture viewer for `bytea` cells and image files |
| [github.com/jackc/pgx/v5](https://github.com/jackc/pgx) | The driver pgmo connects through; `internal/query` uses `pgconn` for notices, command tags and cancel |
| [github.com/clipperhouse/displaywidth](https://github.com/clipperhouse/displaywidth) | Terminal column width outside tcell (the CLI) |
| [github.com/Azure/azure-sdk-for-go/sdk/azidentity](https://github.com/Azure/azure-sdk-for-go) (with `azcore`) | Microsoft Entra Browser and Device Code sign-in |
| [github.com/jackc/pgservicefile](https://github.com/jackc/pgservicefile) | libpq service file lookups |
| [golang.org/x/image](https://pkg.go.dev/golang.org/x/image) | Picture formats beyond the standard library's |
| [golang.org/x/term](https://pkg.go.dev/golang.org/x/term) | Terminal detection and password prompts (the CLI) |
