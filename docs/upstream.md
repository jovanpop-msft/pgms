# Upstream

What pgmo and pgms take from their sibling repos: the commits they are modelled
on, how to check for changes to port, and changes made to tuikit.

## Upstream baseline

pgmo and pgms are modelled on these commits. Module paths and locations were
read from the siblings' `go.mod` files: gossms requires
`github.com/radix29/gosmo` and `github.com/radix29/tuikit` with active
`replace … => ../gosmo` and `replace … => ../tuikit`; there is no `go.work`
anywhere under `~/go`. **"gotuikit" is `github.com/radix29/tuikit` at
`~/go/tuikit`** — there is no repo named `gotuikit`.

| Repo | Module | Path | Baseline commit | Commit date | Nearest tag |
|---|---|---|---|---|---|
| gosmo | `github.com/radix29/gosmo` | `~/go/gosmo` | `76f425cba04506b88115d1c268fae02fdebb5539` | 2026-12-25 11:13:30 +01:00 | `v0.6.2-67-g76f425c` |
| gossms | `github.com/radix29/gossms` | `~/go/gossms` | `690f5eb08abbd813a8f71bb4c035f84fd0e2cd5e` | 2026-12-25 23:26:05 +01:00 | `v1.0.3-220-g690f5eb` |
| tuikit | `github.com/radix29/tuikit` | `~/go/tuikit` | `5da38c171cd0a79649b1388c5f0ae361d5bd126a` | 2026-12-25 23:25:59 +01:00 | `v0.3.0-81-g5da38c1` |
| gotuipic | `github.com/radix29/gotuipic` | `~/go/gotuipic` | `f552036a8246efc21015e3b1ff123491650bcf1a` | 2026-11-26 15:38:17 +01:00 | `v0.0.4-1-gf552036` (pgms and gossms require v0.0.4) |

Toolchain at baseline: Go 1.27 (siblings' `go` directive 1.27.4; local
`go1.27.3`), tcell v3.6.0, displaywidth v0.11.0.

### Checking upstream for changes to port

Run periodically, and before each pgmo/pgms release:

```bash
cd ~/go
git -C gosmo  fetch -q && git -C gosmo  log --oneline --no-merges 76f425cba045..origin/main
git -C gossms fetch -q && git -C gossms log --oneline --no-merges 690f5eb08abb..origin/main
git -C tuikit fetch -q && git -C tuikit log --oneline --no-merges 5da38c171cd0..origin/main
git -C gotuipic fetch -q && git -C gotuipic log --oneline --no-merges f552036a8246..origin/main
# detail for one commit, excluding tests and SQL Server-only files:
git -C gosmo show --stat <sha>
```

1. For each commit, decide: **port** (a fix or feature whose idea applies to
   PostgreSQL — a UI bug, a convention, a test technique), **n/a** (SQL
   Server-only), or **already** (pgmo/pgms has it).
2. Port with a commit message citing the upstream sha (`port gossms ffa8e8b: …`).
3. tuikit and gotuipic are *dependencies*, not references: a new tag there is a
   `go.mod` bump (P15), not a port — but read their commits for behaviour
   changes pgms must follow.
4. Record the review in [Upstream sync log](#upstream-sync-log), then move the
   baseline row (here **and** in `~/go/pgmo/CLAUDE.md`) to the reviewed commit.

## tuikit changes

tuikit (`github.com/radix29/tuikit`, `~/go/tuikit`) is shared, and gosmo does
not import it. A change is **announced to the author before it is made** (what,
why, breaking or not, impact on gossms), then logged here until a tag holds it.

| ID | Change | Why | Breaking? | Impact on gossms |
|---|---|---|---|---|

Changes through T21 are on tuikit `main`; the tag they wait for is W48
(`open-threads.md` § Open work).

Stdlib-only helpers belong in `gokit` (`decisions.md` D11), not tuikit.

## Upstream sync log

The review that set the baseline above, one row per repo, and any partial
review since (procedure:
[Checking upstream](#checking-upstream-for-changes-to-port)). Rows are dropped
when the next full review is logged. A partial review says which commits it took.

| Date | Repo | Reviewed range | Ported | n/a | Notes |
|---|---|---|---|---|---|
| 2026-12-25 | gossms | `e7d8b25..690f5eb` (`fix/editor` merged), and `2769643` | `74eda3f` (`Ln, Col` in the status bar, Copy and Cut of the whole line), `3336600` (Edit's Undo, Redo, Cut and Paste grey while they would do nothing), `2769643` (Activity Monitor tab titles name the server when several are open), help texts | `3336600`'s `ELSE` after an IF body: PostgreSQL statements end at `;` | `224b5ec` was already in pgms. With the partial review below, completes `baf22b3..690f5eb` |
| 2026-12-25 | tuikit | `403ac9e..5da38c1` (5), which with the partial review below completes `1519720..5da38c1` | — | — | A dependency: page scrolling, line copy, `\n` and `\t` in a regex replacement, Undo restores the selection, more invisible characters, Replace's scope |
| 2026-12-25 | gossms | Partial, the editor: `baf22b3..e7d8b25` on `fix/editor`, and its uncommitted changes (`SelectionText`, the marked characters' help text) | `018ef73` (changed-on-disk question, no save over a file open in another panel, recovered file extension), `628d80c` (Undo stops at a save), `28594a0` (Edit > Undo in fields), `991a612` (invisible characters marked), `84edca9` (Go to Line), `e7d8b25` (Ctrl+Insert, Shift+Delete, Shift+Insert), help texts, running a column selection keeps a column copy | — | `2769643`: the row above |
| 2026-12-25 | tuikit | Partial, the editor: `1519720..403ac9e` on `fix/editor`, and its uncommitted changes | — | — | A dependency: undo by word, undo in fields, indent stops, Home, regex replace, `SelectionText` |
| 2026-12-25 | gossms | `d02c317..baf22b3` (17 without merges) | `a946ef1` (SQL editing rules only in SQL panels), `355a860` (no smart indent after a comment or literal), `a6325e3` (lone CR in Messages) | distributed and deleted availability groups, Service Broker and T-SQL `SET` splitting, `TOP` formatting, index-owned statistics, Agent jobs | Already in pgms: detail-row sync, negative numbers as values, `ORDER BY 1`, merge-join misestimates, rights re-read after Apply, dashboard cursor |
| 2026-12-25 | tuikit | `357623d..1519720` (3) | — | — | A dependency: tabs kept on Enter, wrapped-row caret, now imports gokit `slicex` (W48) |
| 2026-12-25 | gossms | `bb5e423..d02c317` (57) | `37fc0a5` (dashboard cursor), `b547ba1` (test deadlines), `271bb9b` and `7290c0c` (`slicex`, through gokit) | SQL Server replication, Extended Events, snapshots, instance names, the T-SQL alias and `TOP` formatting, renumbered log archives | Most of the range was already in pgms. Its availability group bugs: W99 (`open-threads.md`) |
| 2026-12-25 | gosmo | `836a0a1..76f425c` (3) | — | distributed availability groups, the schema-bound dependents note | Already in pgmo: a newline after a trailing comment in caller SQL (`sqlText`), index scripting on a materialized view |
| 2026-12-25 | gosmo | `e4651f1..836a0a1` (16) | `d61699e` (scan before returning the value) | SQL Server replication, hidden role members (any role reads `pg_auth_members`), its own duplicate helpers | `1fab197`, `db00be0` and `7940284` were already in pgmo |
| 2026-12-25 | tuikit | `7118a28..357623d` (9) | — | — | A dependency: in the build through `replace`; W48 tags it |
| 2026-12-25 | gotuipic | `f552036`, nothing new | — | — | |
