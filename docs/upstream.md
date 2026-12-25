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
| gosmo | `github.com/radix29/gosmo` | `~/go/gosmo` | `836a0a1c44f451f10c43d486aee19ad4fb45a3af` | 2026-12-24 23:39:12 +01:00 | `v0.6.2-63-g836a0a1` |
| gossms | `github.com/radix29/gossms` | `~/go/gossms` | `d02c31720209326df79c11485124636be098bf81` | 2026-12-24 23:39:18 +01:00 | `v1.0.3-186-gd02c317` |
| tuikit | `github.com/radix29/tuikit` | `~/go/tuikit` | `357623df7ef7ca6bcbe46f04278d8c16838020e7` | 2026-12-24 21:15:20 +01:00 | `v0.3.0-60-g357623d` |
| gotuipic | `github.com/radix29/gotuipic` | `~/go/gotuipic` | `f552036a8246efc21015e3b1ff123491650bcf1a` | 2026-11-26 15:38:17 +01:00 | `v0.0.4-1-gf552036` (pgms and gossms require v0.0.4) |

Toolchain at baseline: Go 1.27 (siblings' `go` directive 1.27.4; local
`go1.27.3`), tcell v3.6.0, displaywidth v0.11.0.

### Checking upstream for changes to port

Run periodically, and before each pgmo/pgms release:

```bash
cd ~/go
git -C gosmo  fetch -q && git -C gosmo  log --oneline --no-merges 836a0a1c44f4..origin/main
git -C gossms fetch -q && git -C gossms log --oneline --no-merges d02c31720209..origin/main
git -C tuikit fetch -q && git -C tuikit log --oneline --no-merges 357623df7ef7..origin/main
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
| 2026-12-25 | gossms | `bb5e423..d02c317` (57) | `37fc0a5` (dashboard cursor), `b547ba1` (test deadlines), `271bb9b` and `7290c0c` (`slicex`, through gokit) | SQL Server replication, Extended Events, snapshots, instance names, the T-SQL alias and `TOP` formatting, renumbered log archives | Most of the range was already in pgms. Its availability group bugs: W99 (`open-threads.md`) |
| 2026-12-25 | gosmo | `e4651f1..836a0a1` (16) | `d61699e` (scan before returning the value) | SQL Server replication, hidden role members (any role reads `pg_auth_members`), its own duplicate helpers | `1fab197`, `db00be0` and `7940284` were already in pgmo |
| 2026-12-25 | tuikit | `7118a28..357623d` (9) | — | — | A dependency: in the build through `replace`; W48 tags it |
| 2026-12-25 | gotuipic | `f552036`, nothing new | — | — | |
