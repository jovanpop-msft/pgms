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
| gossms | `github.com/radix29/gossms` | `~/go/gossms` | `10f233091eba7645a38f17ac22b5a583cc0d10ef` | 2026-12-26 00:01:29 +01:00 | `v1.0.3-224-g10f2330` |
| tuikit | `github.com/radix29/tuikit` | `~/go/tuikit` | `a02af6ea7c634698dc2024c0e648ae1ad7127297` | 2026-12-26 00:01:23 +01:00 | `v0.3.0-83-ga02af6e` |
| gotuipic | `github.com/radix29/gotuipic` | `~/go/gotuipic` | `f552036a8246efc21015e3b1ff123491650bcf1a` | 2026-11-26 15:38:17 +01:00 | `v0.0.4-1-gf552036` (pgms and gossms require v0.0.4) |

Toolchain at baseline: Go 1.27 (siblings' `go` directive 1.27.4; local
`go1.27.3`), tcell v3.6.0, displaywidth v0.11.0.

### Checking upstream for changes to port

Run periodically, and before each pgmo/pgms release:

```bash
cd ~/go
git -C gosmo  fetch -q && git -C gosmo  log --oneline --no-merges 76f425cba045..origin/main
git -C gossms fetch -q && git -C gossms log --oneline --no-merges 10f233091eba..origin/main
git -C tuikit fetch -q && git -C tuikit log --oneline --no-merges a02af6ea7c63..origin/main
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
| 2026-12-26 | gossms | `690f5eb..10f2330` (3 without merges) | `7de5e88` (File > Reopen as Windows-1252, a question before Save replaces undecodable bytes, the note in Messages when they are run, a double-click and Ctrl+F3 take a name whole, help texts) | `ca10865` (Programmability's place: pgms has no such folder), `7de5e88`'s `END` and `ELSE` cuts: PostgreSQL statements end at `;` | Already in pgms: completion opens on `_` |
| 2026-12-26 | tuikit | `5da38c1..a02af6e` (1) | — | — | A dependency: `SetWordRune`, the caret stays in view when a pane opens below, Delete line (Ctrl+L) keeps the column, Enter trims stranded blanks, Replace All of `^` or `$`, "(wrapped)". With it, gokit `807fb22` (Windows-1252) |
| 2026-12-25 | gosmo | `836a0a1..76f425c` (3) | — | distributed availability groups, the schema-bound dependents note | Already in pgmo: a newline after a trailing comment in caller SQL (`sqlText`), index scripting on a materialized view |
| 2026-12-25 | gosmo | `e4651f1..836a0a1` (16) | `d61699e` (scan before returning the value) | SQL Server replication, hidden role members (any role reads `pg_auth_members`), its own duplicate helpers | `1fab197`, `db00be0` and `7940284` were already in pgmo |
| 2026-12-25 | gotuipic | `f552036`, nothing new | — | — | |
