package tui

import (
	"fmt"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/charts"
	"github.com/radix29/tuikit/containers"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
)

// detail_browser_charts.go is the chart strip under a database's record in
// Object Explorer Details (P8.4c2), gossms's detail_browser_charts.go at
// 765e0891e2a3 with PostgreSQL's two bars: SPACE BY KIND
// (pgmo.Database.SpaceByKind) and ROWS (pgmo.Database.TupleCounts) in place
// of SQL Server's data-file and log-file usage.

// detailChart is one composition bar shown under the detail grid: a title
// and the series it stacks. A node type whose loader produces none — every
// one but NodeDatabase today — leaves the grid the whole panel.
type detailChart struct {
	Title  string
	Series []charts.Series

	// Format renders one segment's value for the tooltip. The bar's legend
	// has room for the names only, so the figures exist nowhere else on
	// screen. nil formats with charts.FormatValue.
	Format func(float64) string

	// TotalFormat renders the bar's total, drawn after it. nil formats with
	// charts.FormatValue, which carries no unit.
	TotalFormat func(float64) string
}

// Chart-strip geometry. The strip is a section bar like a dashboard's, then
// one row of panels: a heading, the bar itself, and two rows of legend,
// which is what a four-segment legend needs at the width half a detail
// panel gives it.
const (
	detailChartSectionH = charts.SectionBarHeight
	detailChartTitleH   = charts.PanelTitleHeight
	detailChartBarH     = 2
	detailChartLegendH  = 2
	detailChartBodyH    = detailChartTitleH + detailChartBarH + detailChartLegendH
	detailChartsH       = detailChartSectionH + detailChartBodyH

	// detailChartMinGridH is how many rows the grid keeps for itself — a
	// header and a few rows. Below that the strip is dropped entirely: the
	// properties are what the panel is for, and a chart that squeezes them
	// to one row costs more than it shows.
	detailChartMinGridH = 6

	// detailChartMinPanelW is the narrowest a single chart panel is worth
	// drawing at: tuikit's own panel minimum. The strip is dropped below it.
	detailChartMinPanelW = containers.ChartPanelMinWidth
)

// detailChartSection is the strip's section bar title.
const detailChartSection = "DATABASE USAGE"

// chartsRect is the bottom strip of the panel the charts occupy, or the zero
// Rect when there are none or the panel is too small to give them room
// without crowding the grid out. layout() is the only caller: the grid's
// bounds and this rect are two halves of one split and must not be able to
// disagree.
func (db *DetailBrowser) chartsRect() core.Rect {
	if len(db.charts) == 0 {
		return core.Rect{}
	}
	body := db.bodyRect()
	if body.H < detailChartsH+detailChartMinGridH || body.W < detailChartMinPanelW {
		return core.Rect{}
	}
	return core.Rect{X: body.X, Y: body.Bottom() - detailChartsH, W: body.W, H: detailChartsH}
}

// layout splits the panel between the title bar, the grid and the chart
// strip. Called by SetBounds and by setCharts, since whether there is a
// strip at all is what decides the grid's height.
func (db *DetailBrowser) layout() {
	// The pin is anchored to the spot clicked, and both callers move the
	// charts out from under it: a resize, and setCharts replacing the
	// numbers it reports.
	db.tooltip = nil
	body := db.bodyRect()
	if db.principalPane != nil {
		db.grid.SetBounds(body.X, body.Y, 0, 0)
		db.syncPrincipalPane()
		return
	}
	if db.objectPane != nil {
		db.objectPane.layout(body)
		return
	}
	strip := db.chartsRect()
	if !strip.IsZero() {
		body.H -= strip.H
	}
	// The frame's bottom is the next row down unless the chart strip, which
	// opens with a text section bar, is.
	db.grid.SetFrameBottom(strip.IsZero())
	db.grid.SetBounds(body.X, body.Y, body.W, body.H)
}

// bodyRect is the panel under its title bar, or the whole of an embedded
// one, which has none; never negative.
func (db *DetailBrowser) bodyRect() core.Rect { return db.frame.Body() }

// pinChartTooltip is the readout for a click at (mx, my), or nil when the
// click missed every chart panel. The whole panel answers, not just the bar:
// the segments of a composition bar are as small as one column each, and a
// click that lands on the wrong side of a boundary would open nothing at
// all.
//
// The pin is a static snapshot: nothing moves under it — the strip is drawn at
// a fixed place from data that only a refetch replaces — so its rows are read
// once, at the click, and it is never refreshed; anything that could stale
// them (setCharts) or move them (layout) drops it instead.
func (db *DetailBrowser) pinChartTooltip(mx, my int) *charts.Pin {
	r := db.chartsRect()
	if r.IsZero() {
		return nil
	}
	// Only the one section's own Panels index the charts; a side panel, were
	// one added, answers -1.
	section, i, ok := db.chartSections().PanelAt(r, mx, my)
	if !ok || section != 0 || i < 0 || i >= len(db.charts) {
		return nil
	}
	c := db.charts[i]
	return &charts.Pin{Chart: c.Title, Caption: c.Title, Rows: c.tooltipRows(), Snapshot: true, Col: mx, Row: my}
}

// tooltipRows is one row per segment, in the order the bar stacks them, each
// carrying the segment's own value and its share of the bar — the share is
// what the bar shows and the value is what it cannot.
//
// Segments the bar drops are dropped here too: StackedBar plots only
// positive values, and a row for one it never drew names a colour that is
// not in the picture.
func (c detailChart) tooltipRows() []charts.ReadoutRow {
	format := c.Format
	if format == nil {
		format = charts.FormatValue
	}
	total := 0.0
	for _, ser := range c.Series {
		if v := ser.At(0); v > 0 {
			total += v
		}
	}
	// DrawReadout right-aligns each Value whole, so the percentages line up
	// on their own but the sizes in front of them end wherever the
	// percentage starts. Both columns are padded to their widest instead.
	rows := make([]charts.ReadoutRow, 0, len(c.Series))
	shares := make([]string, 0, len(c.Series))
	sizeW, shareW := 0, 0
	for _, ser := range c.Series {
		v := ser.At(0)
		if v <= 0 {
			continue
		}
		size, share := format(v), ""
		if total > 0 {
			share = fmt.Sprintf("%.1f%%", v/total*100)
		}
		sizeW = max(sizeW, core.DisplayWidth(size))
		shareW = max(shareW, core.DisplayWidth(share))
		rows = append(rows, charts.ReadoutRow{Label: ser.Label, Value: size, Color: ser.Color})
		shares = append(shares, share)
	}
	for i := range rows {
		value := core.PadLeft(rows[i].Value, sizeW)
		if shareW > 0 {
			value += "  " + core.PadLeft(shares[i], shareW)
		}
		rows[i].Value = value
	}
	return rows
}

// drawChartTooltip renders the pinned readout over the strip. The whole
// panel is the placement view, not the strip: the box is taller than the
// rows the strip has and belongs over the grid above it. A panel narrower
// than the box shortens its caption and labels, never its values: a pin that
// drew nothing would leave the click looking ignored and the next one spent
// dismissing a box nobody saw.
func (db *DetailBrowser) drawChartTooltip(s tcell.Screen) {
	if db.tooltip == nil {
		return
	}
	// The pin is in screen cells: an identity viewport over the panel.
	r := db.frame.Bounds()
	db.tooltip.DrawFitted(s, nil, &core.Viewport{View: r, X: r.X, Y: r.Y})
}

// drawCharts renders the chart strip.
func (db *DetailBrowser) drawCharts(s tcell.Screen) {
	r := db.chartsRect()
	if r.IsZero() {
		return
	}
	// The panel ground first: the gutter and the bars' margins are never
	// drawn, and would otherwise show the screen's ground. The section bar
	// paints over its own row.
	core.FillRect(s, r, ' ', theme.StylePanel())
	db.chartSections().Draw(s, r)
}

// chartSections is the strip as tuikit lays it out: drawCharts draws it and
// pinChartTooltip asks it which panel a press landed on, so the click target
// is always the panel drawn there. Two panels share the width side by side; a
// strip too narrow for both keeps only the first, the space — the half a
// database's record is normally read for.
func (db *DetailBrowser) chartSections() containers.ChartSections {
	panels := slicex.Map(db.charts, func(c detailChart) charts.Panel {
		return charts.Panel{Title: c.Title, Plot: charts.StackedBar{
			Series:     c.Series,
			Rows:       detailChartBarH,
			LegendRows: detailChartLegendH,
			ShowTotal:  true,
			Format:     c.TotalFormat,
		}.DrawHit}
	})
	return containers.ChartSections{Sections: []containers.ChartSection{{
		Title: detailChartSection, BodyRows: detailChartBodyH, Panels: panels,
	}}}
}

// mib is a byte count in MiB, the unit the space bar plots: charts.FormatValue's
// K/M/G are decimal, so bytes would read "24.8M" beside a tooltip's "23.7 MB".
const mib = 1 << 20

// formatMiB renders a MiB figure as core.FormatBytes renders its bytes, for
// the space bar's tooltip.
func formatMiB(v float64) string { return core.FormatBytes(int64(v*mib + 0.5)) }

// formatSizeShort renders a MiB figure as a whole number in the largest unit
// that still leaves it two digits or more: "786 MB", "9,800 MB", "45 GB",
// "12 TB" (gossms's formatSizeShort, 77e00e6). It is the space bar's total,
// whose width is taken from the bar. Never a fraction: "0.786 GB" reads as a
// smaller number than it is.
func formatSizeShort(v float64) string {
	switch {
	case v >= 10*1024*1024:
		return core.FormatThousands(int64(v/(1024*1024)+0.5)) + " TB"
	case v >= 10*1024:
		return core.FormatThousands(int64(v/1024+0.5)) + " GB"
	}
	return core.FormatThousands(int64(v+0.5)) + " MB"
}

// formatCount renders a row count with its thousands grouped.
func formatCount(v float64) string { return core.FormatThousands(int64(v + 0.5)) }

// databaseCharts are a database record's two bars: its size split by what
// holds it, and its tables' live rows against the dead ones VACUUM has yet
// to reclaim. A bar whose read failed is left out (nil sp or rows); the
// strip shows what answered.
func databaseCharts(sp *pgmo.DatabaseSpace, rows *pgmo.TupleCounts) []detailChart {
	cyan, green, _, blue, red, purple, neutral := chartColors()
	var cs []detailChart
	if sp != nil {
		in := func(b int64) []float64 { return []float64{float64(b) / mib} }
		cs = append(cs, detailChart{Title: "SPACE BY KIND", Format: formatMiB, TotalFormat: formatSizeShort, Series: []charts.Series{
			{Label: "Tables", Short: "Tbl", Color: blue, Values: in(sp.Tables)},
			{Label: "Indexes", Short: "Idx", Color: purple, Values: in(sp.Indexes)},
			{Label: "TOAST", Short: "Tst", Color: cyan, Values: in(sp.TOAST)},
			{Label: "Other", Short: "Oth", Color: neutral, Values: in(sp.Other())},
		}})
	}
	if rows != nil {
		cs = append(cs, detailChart{Title: "ROWS", Format: formatCount, Series: []charts.Series{
			{Label: "Live", Color: green, Values: []float64{float64(rows.Live)}},
			{Label: "Dead", Color: red, Values: []float64{float64(rows.Dead)}},
		}})
	}
	return cs
}
