package tui

import (
	"context"
	"fmt"

	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/core"
)

// detail_browser_backfill.go is Object Explorer Details' slow columns
// (P8.4c2): the sizes a folder's listing does not read, shown as "…" with
// the rest of the row and filled as they land — gossms's
// detail_browser_backfill.go and its progressive Databases and Tables
// loaders at 765e0891e2a3. A database's size is one round trip per
// database (pgmo.Database.Size, fanned out as gossms's are); a table's,
// materialized view's, schema's or index's comes from one read for the whole
// folder (pgmo.Database.TableSizes, MaterializedViewSizes, SchemaSizes,
// Table.IndexSizes).

// detailFill is a list view's slow columns: the last width cells of each
// object row, "…" until its read lands, then the figures, or "N/A" for a
// row whose read failed. Exactly one of row and whole is set. Both run on a
// background goroutine and must not touch UI state.
type detailFill struct {
	// what names the work in a panic report.
	what string
	// of is the type of the rows it fills; any other row (a System
	// sub-folder's label row) is left blank.
	of    NodeType
	width int
	// row reads one object's cells: a round trip per row.
	row func(ctx context.Context, o nodeData) ([]string, error)
	// whole reads every row's cells in one round trip, and returns what
	// each object's are; nil cells for an object it did not read.
	whole func(ctx context.Context) (func(o nodeData) []string, error)
}

// sizeColumns are the size columns each folder type's list adds after its
// detailColumns, and the fill reading them; none for any other folder.
func sizeColumns(l loaderCtx, folder *explorerNode) ([]string, *detailFill) {
	switch t := folder.data.Type; t {
	case NodeDatabases, NodeTemplateDatabases:
		return []string{"Size"}, &detailFill{what: "loading database sizes", of: NodeDatabase, width: 1,
			row: func(ctx context.Context, o nodeData) ([]string, error) {
				n, err := l.sc.Server.DatabaseRef(o.DBName).Size(ctx)
				return []string{core.FormatBytes(n)}, err
			}}
	case NodeTables, NodeSystemTables:
		system := t == NodeSystemTables
		dbName, f := folder.data.DBName, folder.data.Filter.objectFilter(pgmo.ObjectFilter{System: &system})
		return tableSizeColumns, relationSizesFill("loading table sizes", NodeTable,
			func(ctx context.Context) ([]*pgmo.TableSizeRow, error) {
				return l.sc.Server.DatabaseRef(dbName).TableSizes(ctx, f)
			})
	case NodeMaterializedViews:
		dbName, f := folder.data.DBName, folder.data.Filter.objectFilter(pgmo.ObjectFilter{})
		return tableSizeColumns, relationSizesFill("loading materialized view sizes", NodeMaterializedView,
			func(ctx context.Context) ([]*pgmo.TableSizeRow, error) {
				return l.sc.Server.DatabaseRef(dbName).MaterializedViewSizes(ctx, f)
			})
	case NodeSchemas, NodeSystemSchemas:
		system := t == NodeSystemSchemas
		dbName, f := folder.data.DBName, folder.data.Filter.objectFilter(pgmo.ObjectFilter{System: &system})
		return []string{"Size"}, &detailFill{what: "loading schema sizes", of: NodeSchema, width: 1,
			whole: func(ctx context.Context) (func(o nodeData) []string, error) {
				sizes, err := l.sc.Server.DatabaseRef(dbName).SchemaSizes(ctx, f)
				if err != nil {
					return nil, err
				}
				by := make(map[string]int64, len(sizes))
				for _, s := range sizes {
					by[s.Name] = s.Size
				}
				return sizeCellsOf(by), nil
			}}
	case NodeIndexes:
		return []string{"Size"}, &detailFill{what: "loading index sizes", of: NodeIndex, width: 1,
			whole: func(ctx context.Context) (func(o nodeData) []string, error) {
				l := l
				l.ctx = ctx
				rel, err := relationOf(l, folder)
				if err != nil {
					return nil, err
				}
				r, ok := rel.(interface {
					IndexSizes(context.Context) ([]*pgmo.IndexSize, error)
				})
				if !ok {
					return nil, fmt.Errorf("a %s has no indexes", nodeTypeName(folder.data.Relation))
				}
				sizes, err := r.IndexSizes(ctx)
				if err != nil {
					return nil, err
				}
				by := make(map[string]int64, len(sizes))
				for _, s := range sizes {
					by[s.Name] = s.Size
				}
				return sizeCellsOf(by), nil
			}}
	}
	return nil, nil
}

// relationSizesFill is a Tables or Materialized Views folder's fill: read's
// one round trip for the whole folder, each row's pgmo.TableSize keyed by
// schema and name — a partitioned table's its partition tree's.
func relationSizesFill(what string, of NodeType, read func(ctx context.Context) ([]*pgmo.TableSizeRow, error)) *detailFill {
	return &detailFill{what: what, of: of, width: len(tableSizeColumns),
		whole: func(ctx context.Context) (func(o nodeData) []string, error) {
			sizes, err := read(ctx)
			if err != nil {
				return nil, err
			}
			type key struct{ schema, name string }
			by := make(map[key]pgmo.TableSize, len(sizes))
			for _, s := range sizes {
				size := s.TableSize
				if size == (pgmo.TableSize{}) {
					size = s.Tree // a partitioned table: its partitions'
				}
				by[key{s.Schema, s.Name}] = size
			}
			return func(o nodeData) []string {
				s, ok := by[key{o.Schema, o.Name}]
				if !ok {
					return nil // created since the listing: its row stays N/A
				}
				return []string{core.FormatBytes(s.Data), core.FormatBytes(s.Indexes), core.FormatBytes(s.Total)}
			}, nil
		}}
}

// sizeCellsOf is a Size column's cells: each row's size in by, by name; nil,
// so N/A, for an object created since the listing.
func sizeCellsOf(by map[string]int64) func(o nodeData) []string {
	return func(o nodeData) []string {
		n, ok := by[o.Name]
		if !ok {
			return nil
		}
		return []string{core.FormatBytes(n)}
	}
}

// tableSizeColumns are pgmo.TableSize's three figures: the table's own
// storage with its TOAST table, its indexes, and both.
var tableSizeColumns = []string{"Data Size", "Index Size", "Total Size"}

// fillCells is the cells a row of type t starts with in a view filled by f:
// "…" on the rows it fills, blank on the rest.
func (f *detailFill) fillCells(t NodeType) []string {
	cells := make([]string, f.width)
	if t == f.of {
		for i := range cells {
			cells[i] = "…"
		}
	}
	return cells
}

// runFill fills r's rows' slow cells and returns once every write is queued
// on the UI goroutine. Each write lands in r.rows itself, which the grid is
// showing (postPartial) and the cache will hold (cacheOnly): every write is
// posted, so it happens on the UI goroutine the grid draws on.
//
// The read's timeout derives from fetchCtx, the fetch's own: a superseded
// fetch stops reading.
//
// A read that failed for a transient reason (a deadline, a lost connection)
// leaves r uncacheable: its N/A is shown, and the next visit reads again
// rather than showing it until a Refresh (gossms c59fbb7). A lasting one (a
// database that takes no connections) is the answer, and cached.
func (db *DetailBrowser) runFill(app *App, fetchCtx context.Context, seq int, r *detailResult, f *detailFill) {
	if len(r.objs) != len(r.rows) {
		return
	}
	first := len(r.cols) - f.width
	set := func(i int, cells []string) {
		row := r.rows[i]
		for k := range f.width {
			row[first+k] = "N/A"
			if k < len(cells) {
				row[first+k] = cells[k]
			}
		}
	}
	var mine []int // the rows f fills
	for i, o := range r.objs {
		if o.Type == f.of {
			mine = append(mine, i)
		}
	}
	if f.row != nil {
		// Each slot is its own row's worker's; read once backfillRows has
		// waited for them all.
		errs := make([]error, len(mine))
		db.backfillRows(app, fetchCtx, seq, len(mine), f.what,
			func(ctx context.Context, j int) func() {
				i := mine[j]
				cells, err := f.row(ctx, r.objs[i])
				errs[j] = err
				if err != nil {
					cells = nil
				}
				return func() { set(i, cells) }
			},
			func(j int) { set(mine[j], nil) })
		r.uncacheable = summaryRetryable(errs...)
		return
	}
	if fetchCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(fetchCtx, childFetchTimeout)
	defer cancel()
	cellsOf, err := f.whole(ctx)
	r.uncacheable = summaryRetryable(err)
	app.postAndWake(func() {
		for _, i := range mine {
			var cells []string
			if err == nil {
				cells = cellsOf(r.objs[i])
			}
			set(i, cells)
		}
		if db.run.Current(seq) {
			db.grid.RefreshColumnWidths()
		}
	})
}

// backfillRows runs fetch for each of n rows on App.fanOut's bounded pool and
// returns once every row has queued its cell writes on the UI goroutine: one
// slow row does not hold up the rest.
//
// fetch runs on a background goroutine with its own per-row context and must
// not touch DetailBrowser or other UI state. It returns the closure that
// writes that row's cells; backfillRows posts it, so every write to the
// caller's rows lands on the UI goroutine.
//
// markFailed fills a row's cells with placeholders. backfillRows queues it
// only for a panic (fanOut's onPanic, which runs before fanOut returns, so
// the caller's cache sees the placeholder rather than "…").
//
// The queued write is unconditional even when seq has moved on: the rows
// belong to this fetch alone, and whether cacheOnly caches them is decided
// by pending, not seq. Skipping a stale write would cache a row still showing
// "…" for good, since reselecting is then a cache hit that never refetches.
// Only the redraw is conditional.
//
// Returning means the closures are *queued*, not run; a caller that caches
// the rows afterwards relies on App.postAndWake's queue being FIFO, so a
// cacheOnly posted after this returns drains last.
//
// Each row's timeout derives from fetchCtx. Once it is cancelled the rows not
// yet started are skipped: nothing this fetch still produces is shown or
// cached (see detailRuns.stop).
func (db *DetailBrowser) backfillRows(
	app *App,
	fetchCtx context.Context,
	seq, n int,
	what string,
	fetch func(ctx context.Context, i int) func(),
	markFailed func(i int),
) {
	app.fanOut(n, what, func(i int) {
		if fetchCtx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(fetchCtx, childFetchTimeout)
		defer cancel()

		apply := fetch(ctx, i)
		app.postAndWake(func() {
			apply()
			if db.run.Current(seq) {
				db.grid.RefreshColumnWidths()
			}
		})
	}, func(i int) {
		app.postAndWake(func() { markFailed(i) })
	})
}
