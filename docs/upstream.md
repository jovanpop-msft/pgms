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
| gosmo | `github.com/radix29/gosmo` | `~/go/gosmo` | `4366e2c16826e312c266e553f4e3da56fb3346d1` | 2026-12-28 12:18:22 +01:00 | `v0.6.2-83-g4366e2c` |
| gossms | `github.com/radix29/gossms` | `~/go/gossms` | `f842eab49e7d70a04f11c72d9ee700b2235cfc9c` | 2026-12-28 12:54:27 +01:00 | `v1.0.3-274-gf842eab4` |
| tuikit | `github.com/radix29/tuikit` | `~/go/tuikit` | `fd6718635dfc74ca8484d908a106b2fd03a9f02a` | 2026-12-28 12:22:16 +01:00 | `v0.3.0-109-gfd67186` |
| gotuipic | `github.com/radix29/gotuipic` | `~/go/gotuipic` | `f552036a8246efc21015e3b1ff123491650bcf1a` | 2026-11-26 15:38:17 +01:00 | `v0.0.4-1-gf552036` (pgms and gossms require v0.0.4) |

Toolchain at baseline: Go 1.27 (siblings' `go` directive 1.27.4; local
`go1.27.3`), tcell v3.6.0, displaywidth v0.11.0.

### Checking upstream for changes to port

Run periodically, and before each pgmo/pgms release:

```bash
cd ~/go
git -C gosmo  fetch -q && git -C gosmo  log --oneline --no-merges 4366e2c16826..origin/main
git -C gossms fetch -q && git -C gossms log --oneline --no-merges f842eab49e7d..origin/main
git -C tuikit fetch -q && git -C tuikit log --oneline --no-merges fd6718635dfc..origin/main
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

None pending: T22–T25 are in tuikit v0.3.1.

Stdlib-only helpers belong in `gokit` (`decisions.md` D11), not tuikit.

## Upstream sync log

The review that set the baseline above, one row per repo, and any partial
review since (procedure:
[Checking upstream](#checking-upstream-for-changes-to-port)). Rows are dropped
when the next full review is logged. A partial review says which commits it took.

| Date | Repo | Reviewed range | Ported | n/a | Notes |
|---|---|---|---|---|---|
| 2026-12-28 | gossms | `730c96d..f842eab` (20) | `4243bada` (W121), `02b2c694`, `b5b52e6b`, `1bdbdaea` (W122), `764d120a` (W123), `a2f35da7` (W124), `889034e6`, `fc5ade04` (W125), `67f8949` (W126), `1c013d0b` (W127), `5380d964` (W128), `0b3f3c51` (W129), `82f0aac5`, `5a8c0425` (W130), `d6ec21d5`, `3afd2cfd` (the Connect dialog's [NEW]) | `f842eab4`, `b4545a40`, `86731020` (tests, readability, docs) | Already in pgms: `4f3d4ae3` (Find Object; its all-databases scope declined), `22645b05`, `04012443`. W129 differs: Data is `pg_dump`'s (`decisions.md` § Generate Scripts); Script Data as INSERT is not ported. Next to review: what follows `f842eab` |
| 2026-12-28 | gosmo | `0428b8c..4366e2c` (8) | `65c16ad`'s object selection (W129, pgmo's `Select` and `ListDatabaseObjects`) | `52b6e50`, `5bf9c9e`, `2367864`, `feed640` (SQL Server catalog reads), `7fc4242`, `2dcb384` | `567de6e`: pgmo addresses a trigger by schema, relation and name. `65c16ad`'s data scripter: `pg_dump` |
| 2026-12-28 | tuikit | `b5f0588..fd67186` (13) | `cc2ee1d`, `2300dac` (T25) | — | The fixes (`520c81a` to `9746618`, `50575ac`, `e3c2935`) are in tuikit v0.3.1 |
| 2026-12-28 | gotuipic | `f552036`, nothing new | — | — | |
