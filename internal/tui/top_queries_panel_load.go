package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
)

// top_queries_panel_load.go is the ranking's read, the summary line it
// leaves behind, and the details pane the cursor fills (gossms's
// query_store_panel_load.go, its plan pane a property list here). The panel
// is in top_queries_panel.go.

// tqQueryColumn is the ranking grid's statement column, the one Show Value
// opens whole.
const tqQueryColumn = "Query"

// tqColumns are the ranking grid's columns.
var tqColumns = []string{"Query ID", "Database", "Role", "Calls", "Total ms", "Mean ms",
	"Rows", "Shared Hit", "Shared Read", "Temp Blocks", "Top Level", tqQueryColumn}

// tqRows renders the ranking under tqColumns.
func tqRows(rows []*pgmo.StatementStats) [][]string {
	return slicex.Map(rows, func(st *pgmo.StatementStats) []string {
		return []string{
			tqQueryID(st),
			tqName(st.Database),
			tqName(st.Role),
			tqCount(st.Calls),
			tqMs(st.TotalExecTime + st.TotalPlanTime),
			tqMs(st.MeanExecTime),
			tqCount(st.Rows),
			tqCount(st.SharedBlocksHit),
			tqCount(st.SharedBlocksRead),
			tqCount(st.TempBlocksRead + st.TempBlocksWritten),
			boolStr(st.TopLevel),
			tqQueryCell(st),
		}
	})
}

// Load reads the ranking in the background and applies it on the UI
// goroutine.
func (p *TopQueriesPanel) Load() { p.load(false) }

// Refresh re-reads it (F5, the toolbar), keeping the cursor where it was:
// after a reset the user is looking at the row just acted on.
func (p *TopQueriesPanel) Refresh() { p.load(true) }

// load reads the extension's setup and the ranking. keepView carries the
// cursor and scroll across the reload; an order or scope change does not,
// since the rows then mean something else.
func (p *TopQueriesPanel) load(keepView bool) {
	if !isConnected(p.conn) {
		p.info, p.rows = nil, nil
		p.grid.SetData(tqColumns, nil)
		p.showDetails()
		p.setStatus(notConnectedMessage)
		return
	}
	ctx, seq := p.read.BeginTimeout(p.conn.Server.Context(), tqReadTimeout)
	p.busy = true
	p.setStatus("Reading pg_stat_statements...")
	sc, dbName := p.conn, p.dbName
	opts := pgmo.TopStatementsOptions{
		OrderBy:      p.order().order,
		Limit:        tqTopCounts[p.topIdx],
		TopLevelOnly: p.topLevel,
	}
	allDBs, win := p.allDBs, p.windowIdx > 0
	// safegoRepair: busy is cleared in the callback, which a panic never
	// reaches, and both toolbars are gated on it.
	p.app.safegoRepair("reading pg_stat_statements", func() { p.readPanicked(seq) }, func() {
		info, err := sc.Server.DatabaseRef(dbName).StatStatements(ctx)
		var rows []*pgmo.StatementStats
		if err == nil {
			err = info.Available()
		}
		if err == nil && win {
			// A window differences two readings of every statement of the
			// cluster, whatever the selectors say: they filter afterwards,
			// so the history stays valid across them.
			rows, err = info.Top(ctx, pgmo.TopStatementsOptions{})
		} else if err == nil {
			if !allDBs {
				opts.DatabaseOID = info.DatabaseOID
			}
			rows, err = info.Top(ctx, opts)
		}
		p.app.postAndWake(func() {
			if !p.read.Done(seq) {
				return
			}
			p.busy = false
			p.info = info
			if err != nil {
				p.rows = nil
				p.grid.SetError(displayError(err))
				p.showDetails()
				if info != nil && !info.Installed {
					p.setStatus(fmt.Sprintf("pg_stat_statements is not installed in %s — open Top Queries from a database "+
						"where it is (its counters are the cluster's), or CREATE EXTENSION pg_stat_statements here", dbName))
				}
				return
			}
			if win {
				rows = p.applyWindow(rows, time.Now())
			} else {
				p.windowed, p.winNote = false, ""
			}
			p.applyRows(rows, keepView)
			p.startSampler()
		})
	})
}

// readPanicked releases the busy latch after a panic on the read goroutine;
// guarded by seq like the normal completion.
func (p *TopQueriesPanel) readPanicked(seq int) {
	if !p.read.Done(seq) {
		return
	}
	p.busy = false
	p.setStatus("Reading pg_stat_statements stopped unexpectedly — see the log for details")
}

// applyRows puts a finished ranking on screen and fills the details pane for
// the row the cursor lands on. redrawGrid keeps the cursor, scroll and
// dragged widths; SetData resets them, right when the rows mean something
// else.
func (p *TopQueriesPanel) applyRows(rows []*pgmo.StatementStats, keepView bool) {
	p.rows = rows
	if keepView {
		redrawGrid(p.grid, tqColumns, tqRows(rows))
	} else {
		p.grid.SetData(tqColumns, tqRows(rows))
	}
	p.setStatus(p.summary())
	p.showDetails()
}

// summary is the status line under the ranking: what it is, whose, and
// since when the counters count.
func (p *TopQueriesPanel) summary() string {
	what := fmt.Sprintf("%d statements of %s by %s", len(p.rows), p.tqScope(), lowerFirst(p.order().label))
	if len(p.rows) == 0 {
		what = fmt.Sprintf("No statements of %s", p.tqScope())
	}
	if p.topLevel {
		what += ", top level only"
	}
	if p.windowed {
		what += " " + p.winNote
	}
	if p.info != nil && !p.windowed {
		if !p.info.StatsReset.IsZero() {
			what += " · counted since " + p.info.StatsReset.Local().Format(time.DateTime)
		}
		if p.info.Track != "" {
			what += " · track = " + p.info.Track
		}
		if p.info.ComputeQueryID == "off" {
			what += " · compute_query_id is off: nothing new is counted"
		}
	}
	return what
}

// selected is the statement the ranking grid's cursor is on, nil when there
// is none.
func (p *TopQueriesPanel) selected() *pgmo.StatementStats {
	row := p.grid.SelectedRow()
	if row < 0 || row >= len(p.rows) {
		return nil
	}
	return p.rows[row]
}

// showDetails fills the details pane with the selected statement's every
// counter. From memory, no read: Top returned them all. resetGrid, not
// SetData: the columns are the same each time, so a dragged width stays.
func (p *TopQueriesPanel) showDetails() {
	p.refreshSeries()
	st := p.selected()
	if st == nil {
		resetGrid(p.details, propertyValueColumns, nil, 0)
		p.details.SetStatus("No statement selected")
		return
	}
	if p.windowed {
		resetGrid(p.details, propertyValueColumns, tqWindowDetailRows(st), 0)
		p.details.SetStatus("Query " + tqQueryID(st) + " — its counters in the window")
		return
	}
	resetGrid(p.details, propertyValueColumns, tqDetailRows(st), 0)
	p.details.SetStatus("Query " + tqQueryID(st) + " — every counter since " + tqSince(st))
}

// tqName is a role's or database's name, or "(dropped)": the entry keeps
// the OID of one dropped since.
func tqName(s string) string {
	if s == "" {
		return "(dropped)"
	}
	return s
}

// tqSince is when st's counters started, as far as the extension says.
func tqSince(st *pgmo.StatementStats) string {
	if st.StatsSince.IsZero() {
		return "the last reset"
	}
	return st.StatsSince.Local().Format(time.DateTime)
}

// tqDetailRows are st's counters as property rows, grouped as the
// extension's documentation groups its columns; every label fits
// tqDetailLabelWidth, where the grid clips them. A version that lacks a
// column shows it as zero (pgmo.StatementStats).
func tqDetailRows(st *pgmo.StatementStats) [][]string {
	ms, n := tqMs, tqCount
	rows := [][]string{
		{"Query ID", tqQueryID(st)},
		{"Database", tqName(st.Database)},
		{"Role", tqName(st.Role)},
		{"Top level", boolStr(st.TopLevel)},
		{"Calls", n(st.Calls)},
		{"Rows", n(st.Rows)},
		{"Total execution ms", ms(st.TotalExecTime)},
		{"Exec mean / min / max ms", strings.Join([]string{ms(st.MeanExecTime), ms(st.MinExecTime), ms(st.MaxExecTime)}, " / ")},
		{"Stddev execution ms", ms(st.StddevExecTime)},
		{"Plans", n(st.Plans)},
		{"Total planning ms", ms(st.TotalPlanTime)},
		{"Plan mean / min / max ms", strings.Join([]string{ms(st.MeanPlanTime), ms(st.MinPlanTime), ms(st.MaxPlanTime)}, " / ")},
		{"Shared blocks hit / read", n(st.SharedBlocksHit) + " / " + n(st.SharedBlocksRead)},
		{"Shared dirtied / written", n(st.SharedBlocksDirtied) + " / " + n(st.SharedBlocksWritten)},
		{"Local blocks hit / read", n(st.LocalBlocksHit) + " / " + n(st.LocalBlocksRead)},
		{"Local dirtied / written", n(st.LocalBlocksDirtied) + " / " + n(st.LocalBlocksWritten)},
		{"Temp read / written", n(st.TempBlocksRead) + " / " + n(st.TempBlocksWritten)},
		{"Shared read / write ms", ms(st.SharedBlockReadTime) + " / " + ms(st.SharedBlockWriteTime)},
		{"Local read / write ms", ms(st.LocalBlockReadTime) + " / " + ms(st.LocalBlockWriteTime)},
		{"Temp read / write ms", ms(st.TempBlockReadTime) + " / " + ms(st.TempBlockWriteTime)},
		{"WAL records / full pages", n(st.WALRecords) + " / " + n(st.WALFullPageImages)},
		{"WAL bytes", n(st.WALBytes)},
		{"WAL buffers full", n(st.WALBuffersFull)},
		{"JIT functions", n(st.JITFunctions)},
		{"JIT generation ms", ms(st.JITGenerationTime)},
		{"JIT inlining / ms", n(st.JITInliningCount) + " / " + ms(st.JITInliningTime)},
		{"JIT optimization / ms", n(st.JITOptimizationCount) + " / " + ms(st.JITOptimizationTime)},
		{"JIT emission / ms", n(st.JITEmissionCount) + " / " + ms(st.JITEmissionTime)},
		{"JIT deform / ms", n(st.JITDeformCount) + " / " + ms(st.JITDeformTime)},
		{"Parallel planned / run", n(st.ParallelWorkersToLaunch) + " / " + n(st.ParallelWorkersLaunched)},
		{"Counting since", tqSince(st)},
	}
	if !st.MinMaxStatsSince.IsZero() {
		rows = append(rows, []string{"Min / max since", st.MinMaxStatsSince.Local().Format(time.DateTime)})
	}
	return rows
}

// tqDetailLabelWidth is the widest a details label may be before the grid
// clips it (TestTopQueriesDetailLabelsFit).
const tqDetailLabelWidth = 24

// setStatus writes the panel's one-line state into the ranking grid's
// status bar, beside the rows it describes.
func (p *TopQueriesPanel) setStatus(s string) { p.grid.SetStatus(s) }

// tqWindowDetailRows are st's counters over a window: the ones a window can
// difference. Minimum, maximum and deviation, the JIT, parallel and I/O
// times are not, and are left out rather than shown as the whole history's.
func tqWindowDetailRows(st *pgmo.StatementStats) [][]string {
	ms, n := tqMs, tqCount
	return [][]string{
		{"Query ID", tqQueryID(st)},
		{"Database", tqName(st.Database)},
		{"Role", tqName(st.Role)},
		{"Top level", boolStr(st.TopLevel)},
		{"Calls", n(st.Calls)},
		{"Rows", n(st.Rows)},
		{"Total execution ms", ms(st.TotalExecTime)},
		{"Mean execution ms", ms(st.MeanExecTime)},
		{"Plans", n(st.Plans)},
		{"Total planning ms", ms(st.TotalPlanTime)},
		{"Shared blocks hit / read", n(st.SharedBlocksHit) + " / " + n(st.SharedBlocksRead)},
		{"Shared dirtied / written", n(st.SharedBlocksDirtied) + " / " + n(st.SharedBlocksWritten)},
		{"Temp blocks", n(st.TempBlocksRead)},
		{"WAL records", n(st.WALRecords)},
		{"WAL bytes", n(st.WALBytes)},
	}
}

// applyWindow turns a read of every statement into the ranking of the
// window the toolbar named: the reading is kept, differenced against the
// latest one old enough, filtered by the Database and Statements selectors
// and ranked. It fills winNote with what the rows cover — the window asked
// for, or how much of it the panel has watched. UI goroutine.
func (p *TopQueriesPanel) applyWindow(all []*pgmo.StatementStats, at time.Time) []*pgmo.StatementStats {
	back := tqWindows[p.windowIdx].back
	cur, hidden := tqSnapOf(at, p.info.StatsReset, all)
	p.hist.add(cur)
	p.windowed = true
	base, covered := p.hist.baseline(cur, back)
	if base == nil {
		p.winNote = "· nothing to difference yet: pgMS has taken one reading, the next comes within a minute"
		return nil
	}
	var rows []*pgmo.StatementStats
	for _, st := range all {
		k, ok := tqKeyOf(st)
		if !ok || (!p.allDBs && st.DatabaseOID != p.info.DatabaseOID) || (p.topLevel && !st.TopLevel) {
			continue
		}
		if d, _ := tqInterval(cur, base, k); d.calls > 0 {
			rows = append(rows, d.stats(st))
		}
	}
	rows = tqRank(rows, p.order(), tqTopCounts[p.topIdx])
	span := cur.at.Sub(base.at).Round(time.Second)
	p.winNote = "over the last " + tqWindows[p.windowIdx].label
	if !covered {
		p.winNote = fmt.Sprintf("over %s, all pgMS has watched (the %s window needs more time open)",
			span, tqWindows[p.windowIdx].label)
	}
	if hidden > 0 {
		p.winNote += fmt.Sprintf(" · %d of other roles' statements not followed", hidden)
	}
	return rows
}

// startSampler begins the background readings once the first read has
// landed: one a minute, of every statement, kept in the history whatever
// the toolbar shows, so a window has something to look back on. It stops
// with the panel.
func (p *TopQueriesPanel) startSampler() {
	if p.stopSampler != nil || !isConnected(p.conn) {
		return
	}
	ctx, cancel := context.WithCancel(p.conn.Server.Context())
	p.stopSampler = cancel
	sc, dbName := p.conn, p.dbName
	p.app.safego("sampling pg_stat_statements", func() {
		t := time.NewTicker(tqSampleEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			rctx, rcancel := context.WithTimeout(ctx, tqReadTimeout)
			info, err := sc.Server.DatabaseRef(dbName).StatStatements(rctx)
			var all []*pgmo.StatementStats
			if err == nil {
				err = info.Available()
			}
			if err == nil {
				all, err = info.Top(rctx, pgmo.TopStatementsOptions{OmitText: true})
			}
			rcancel()
			if err != nil {
				continue // the next tick tries again; the panel's own reads report
			}
			at := time.Now()
			p.app.postAndWake(func() {
				if ctx.Err() != nil {
					return
				}
				cur, _ := tqSnapOf(at, info.StatsReset, all)
				p.hist.add(cur)
				p.refreshSeries()
			})
		}
	})
}
