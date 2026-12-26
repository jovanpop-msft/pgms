package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/charts"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/tuikittest"
)

// stripCharts is a database record's two-panel strip, without needing a
// server to produce it: 10 MiB of tables, 6 of indexes, 3 of TOAST and 1 of
// the rest; 900 live rows and 100 dead.
func stripCharts() []detailChart {
	return databaseCharts(
		&pgmo.DatabaseSpace{Total: 20 * mib, Tables: 10 * mib, Indexes: 6 * mib, TOAST: 3 * mib},
		&pgmo.TupleCounts{Live: 900, Dead: 100})
}

// The strip and the grid are one split: whatever rows the charts take, the
// grid must give up, and neither may reach into the other. A grid drawn over
// the strip is invisible in a unit test and obvious on screen.
func TestDetailChartStripAndGridDoNotOverlap(t *testing.T) {
	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	db.setCharts(stripCharts())

	strip := db.chartsRect()
	if strip.IsZero() {
		t.Fatal("no chart strip in a 100x30 panel, want one")
	}
	if strip.Bottom() != 30 {
		t.Errorf("strip bottom = %d, want the panel's own bottom (30)", strip.Bottom())
	}
	if strip.H != detailChartsH {
		t.Errorf("strip height = %d, want %d", strip.H, detailChartsH)
	}
	grid := db.grid.Bounds()
	if grid.Bottom() != strip.Y {
		t.Errorf("grid bottom = %d, strip top = %d — want them to meet exactly", grid.Bottom(), strip.Y)
	}
	if grid.Y != 1 {
		t.Errorf("grid top = %d, want row 1, under the title bar", grid.Y)
	}
}

// Without charts the grid keeps the whole body, and dropping the charts must
// give the rows back — a node selected after a database is the common path.
func TestDetailChartStripReleasesItsRows(t *testing.T) {
	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	full := db.grid.Bounds()

	db.setCharts(stripCharts())
	if db.grid.Bounds().H >= full.H {
		t.Fatalf("grid height with charts = %d, want less than %d", db.grid.Bounds().H, full.H)
	}

	db.setCharts(nil)
	if got := db.grid.Bounds(); got != full {
		t.Errorf("grid bounds after dropping the charts = %+v, want %+v", got, full)
	}
	if !db.chartsRect().IsZero() {
		t.Error("chartsRect is non-zero with no charts")
	}
}

// A panel too short for both, or too narrow for one readable bar, drops the
// strip rather than crowding the properties out.
func TestDetailChartStripDroppedWhenItWouldCrowdTheGrid(t *testing.T) {
	cases := []struct {
		name string
		w, h int
	}{
		{"too short", 100, detailChartsH + detailChartMinGridH}, // one row short of the body it needs
		{"too narrow", detailChartMinPanelW - 1, 30},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := NewDetailBrowser()
			db.SetBounds(0, 0, c.w, c.h)
			db.setCharts(stripCharts())
			if !db.chartsRect().IsZero() {
				t.Errorf("chartsRect = %+v in a %dx%d panel, want none", db.chartsRect(), c.w, c.h)
			}
			if got := db.grid.Bounds().H; got != c.h-1 {
				t.Errorf("grid height = %d, want the whole body (%d)", got, c.h-1)
			}
		})
	}
}

// A press anywhere on a panel — its title, bar or legend — pins that panel,
// as tuikit lays the strip out: both panels when they fit, else the space
// across the whole width. The section heading and the gutter between the
// panels pin nothing. No Draw first: the data can arrive before it.
func TestDetailChartClickTargetsAreTheWholePanels(t *testing.T) {
	const space, rows = "SPACE BY KIND", "ROWS"
	for _, w := range []int{2*detailChartMinPanelW + 2, 2*detailChartMinPanelW + 1, 2 * detailChartMinPanelW, detailChartMinPanelW} {
		t.Run(fmt.Sprint(w), func(t *testing.T) {
			db := NewDetailBrowser()
			db.SetBounds(3, 2, 100, 30)
			db.setCharts(stripCharts())
			db.SetBounds(3, 2, w+100-db.chartsRect().W, 30)
			r := db.chartsRect()
			if r.W != w {
				t.Fatalf("setup: strip width %d, want %d", r.W, w)
			}
			pin := func(x, y int) string {
				if p := db.pinChartTooltip(x, y); p != nil {
					return p.Caption
				}
				return ""
			}
			title, legend := r.Y+detailChartSectionH, r.Bottom()-1
			type press struct {
				x, y int
				name string
			}
			want := []press{{r.X, r.Y, ""}, {r.X - 1, title, ""}, {r.X, title, space}, {r.X, legend, space}}
			if w > 2*detailChartMinPanelW {
				// Equal halves, the second taking an odd column.
				gutter := r.X + (r.W-1)/2
				want = append(want, press{gutter - 1, legend, space}, press{gutter, title + 1, ""},
					press{gutter + 1, title, rows}, press{r.Right() - 1, legend, rows})
			} else {
				want = append(want, press{r.Right() - 1, title, space})
			}
			for _, c := range want {
				if got := pin(c.x, c.y); got != c.name {
					t.Errorf("press (%d,%d) pinned %q, want %q", c.x, c.y, got, c.name)
				}
			}
		})
	}
}

// The space bar's segments are the four kinds, in order, and the rows bar's
// two — pinned by name so a reordered or relabelled segment can't pass as
// the one it replaced. A read that failed leaves its bar out, the other
// keeping its place.
func TestDatabaseChartSegments(t *testing.T) {
	cs := stripCharts()
	if len(cs) != 2 {
		t.Fatalf("charts = %d, want 2", len(cs))
	}
	want := [][]string{
		{"Tables", "Indexes", "TOAST", "Other"},
		{"Live", "Dead"},
	}
	for i, w := range want {
		if len(cs[i].Series) != len(w) {
			t.Errorf("chart %q has %d segments, want %d", cs[i].Title, len(cs[i].Series), len(w))
			continue
		}
		for j, label := range w {
			if cs[i].Series[j].Label != label {
				t.Errorf("chart %q segment %d = %q, want %q", cs[i].Title, j, cs[i].Series[j].Label, label)
			}
		}
	}
	// MiB, the unit the bar's total is drawn in; Other is Total less the rest.
	for i, w := range []float64{10, 6, 3, 1} {
		if got := cs[0].Series[i].Values[0]; got != w {
			t.Errorf("space segment %d = %v MiB, want %v", i, got, w)
		}
	}
	if got := cs[1].Series[1].Values[0]; got != 100 {
		t.Errorf("dead rows = %v, want 100", got)
	}
	if only := databaseCharts(nil, &pgmo.TupleCounts{Live: 1}); len(only) != 1 || only[0].Title != "ROWS" {
		t.Errorf("space unread: charts = %+v, want ROWS alone", only)
	}
	if only := databaseCharts(&pgmo.DatabaseSpace{Total: 1}, nil); len(only) != 1 || only[0].Title != "SPACE BY KIND" {
		t.Errorf("rows unread: charts = %+v, want SPACE BY KIND alone", only)
	}
	if none := databaseCharts(nil, nil); len(none) != 0 {
		t.Errorf("neither read: charts = %+v, want none", none)
	}
}

// clickAt sends one whole press-release gesture at (x, y), the way a real
// click arrives — a press alone leaves the mouseDragging latch armed and the
// next press does nothing.
func clickAt(db *DetailBrowser, x, y int) bool {
	handled := db.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
	db.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
	return handled
}

// chartPoint is a point inside the first chart panel of the strip.
func chartPoint(db *DetailBrowser) (int, int) {
	r := db.chartsRect()
	return r.X + 2, r.Y + detailChartSectionH + 1
}

// A click on a bar pins the readout the legend has no room for: every
// segment named, valued and shared.
func TestDetailChartClickPinsTheSegmentValues(t *testing.T) {
	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	db.setCharts(stripCharts())

	x, y := chartPoint(db)
	if !clickAt(db, x, y) {
		t.Fatal("a click on the chart strip was not handled")
	}
	tip := db.tooltip
	if tip == nil {
		t.Fatal("no tooltip pinned by a click on the space bar")
	}
	if tip.Caption != "SPACE BY KIND" {
		t.Errorf("tooltip title = %q, want the panel clicked", tip.Caption)
	}
	if len(tip.Rows) != 4 {
		t.Fatalf("tooltip rows = %d, want one per segment (4)", len(tip.Rows))
	}
	// Tables are 10 of 20 MiB — the size the bar cannot show and the share
	// it can, so the box and the bar can be read against each other.
	first := tip.Rows[0]
	if first.Label != "Tables" {
		t.Errorf("first row = %q, want Tables", first.Label)
	}
	if want := "10.0 MB  50.0%"; first.Value != want {
		t.Errorf("Tables value = %q, want %q", first.Value, want)
	}
	last := tip.Rows[3]
	if last.Color != db.charts[0].Series[3].Color {
		t.Error("row colour differs from the segment's, so box and bar can't be matched by eye")
	}
}

// The second panel answers for itself — a strip that pinned the first
// chart's numbers wherever it was clicked would look right until read.
func TestDetailChartClickPinsThePanelClicked(t *testing.T) {
	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	db.setCharts(stripCharts())

	r := db.chartsRect()
	clickAt(db, r.Right()-3, r.Y+detailChartSectionH+1)
	if db.tooltip == nil {
		t.Fatal("no tooltip pinned by a click on the rows bar")
	}
	if db.tooltip.Caption != "ROWS" {
		t.Errorf("tooltip title = %q, want the rows panel", db.tooltip.Caption)
	}
	if want := "100  10.0%"; db.tooltip.Rows[1].Value != want {
		t.Errorf("Dead value = %q, want %q", db.tooltip.Rows[1].Value, want)
	}
}

// One click never both closes a box and opens another, and Escape closes
// one without reaching the grid.
func TestDetailChartTooltipDismissal(t *testing.T) {
	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	db.setCharts(stripCharts())
	x, y := chartPoint(db)

	clickAt(db, x, y)
	clickAt(db, x, y)
	if db.tooltip != nil {
		t.Error("a second click on the strip left a box showing, want it dismissed")
	}

	clickAt(db, x, y)
	if !clickAt(db, db.frame.Bounds().X+2, db.frame.Bounds().Y+3) {
		t.Error("a click on the grid with a box showing was not claimed to dismiss it")
	}
	if db.tooltip != nil {
		t.Error("a click away from the strip left the box showing")
	}

	clickAt(db, x, y)
	if !db.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", tcell.ModNone)) {
		t.Error("Escape with a box showing was not claimed")
	}
	if db.tooltip != nil {
		t.Error("Escape left the box showing")
	}
	// With no box, Escape is not the panel's to take.
	if db.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", tcell.ModNone)) {
		t.Error("Escape with no box was claimed, want it left to the panel's container")
	}
}

// A pin reports numbers that are on screen: anything that replaces them, or
// moves them, drops it.
func TestDetailChartTooltipDroppedWhenItsChartsGo(t *testing.T) {
	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	db.setCharts(stripCharts())
	x, y := chartPoint(db)

	clickAt(db, x, y)
	db.setCharts(nil)
	if db.tooltip != nil {
		t.Error("the box outlived the charts it reports")
	}

	db.setCharts(stripCharts())
	clickAt(db, x, y)
	db.SetBounds(0, 0, 80, 30)
	if db.tooltip != nil {
		t.Error("the box outlived a resize that moved the strip under it")
	}
}

// A segment the bar never drew must not appear in the box naming a colour
// that is nowhere in the picture — a database with no TOAST, say.
func TestDetailChartTooltipSkipsEmptySegments(t *testing.T) {
	c := detailChart{Title: "SPACE", Format: formatMiB, Series: []charts.Series{
		{Label: "TOAST", Values: []float64{0}},
		{Label: "Tables", Values: []float64{8}},
	}}
	rows := c.tooltipRows()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want only the segment with a value", len(rows))
	}
	if rows[0].Label != "Tables" || rows[0].Value != "8.0 MB  100.0%" {
		t.Errorf("row = %q %q, want Tables at the whole bar", rows[0].Label, rows[0].Value)
	}
}

// gossms T3: the strip took events before the grid's overlay, so with the cell menu
// open over the chart rows a click there pinned a readout instead of reaching
// the menu. The open overlay gets first refusal.
func TestDetailChartStripYieldsToAnOpenCellMenu(t *testing.T) {
	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	db.grid.SetData([]string{"Name"}, [][]string{{"a"}, {"b"}})
	db.setCharts(stripCharts())
	r := db.grid.Bounds()
	db.HandleMouse(tcell.NewEventMouse(r.X+2, r.Y+2, tcell.Button2, tcell.ModNone))
	db.HandleMouse(tcell.NewEventMouse(r.X+2, r.Y+2, tcell.ButtonNone, tcell.ModNone))
	if !db.grid.OverlayActive() {
		t.Fatal("setup: the right-click opened no cell menu")
	}
	x, y := chartPoint(db)
	clickAt(db, x, y)
	if db.tooltip != nil {
		t.Fatal("a click with the cell menu open pinned a chart readout")
	}
	if db.grid.OverlayActive() {
		t.Error("the click outside the menu did not reach it (still open)")
	}
}

// gossms T3: a grid drag released over the strip never reached the grid, leaving it
// latched; and a held grid press drifting onto the strip pinned a readout.
// The gesture belongs to the grid until the release, wherever it lands.
func TestDetailGridDragEndingOverTheStripReleasesTheGrid(t *testing.T) {
	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	rows := make([][]string, 5)
	for i := range rows {
		rows[i] = []string{fmt.Sprint(i), "x"}
	}
	db.grid.SetData([]string{"N", "V"}, rows)
	db.setCharts(stripCharts())
	r := db.grid.Bounds()
	x, y := chartPoint(db)

	db.HandleMouse(tcell.NewEventMouse(r.X+2, r.Y+2, tcell.Button1, tcell.ModNone))
	db.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone)) // held, over the strip
	if db.tooltip != nil {
		t.Fatal("a held grid press drifting onto the strip pinned a readout")
	}
	db.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))

	// A fresh click on data row 2 selects it: the grid's gesture was let go. (The
	// drag onto the strip below the grid extended the selection toward it, so the
	// row is checked absolutely, not relative to where the drag left it.)
	clickAt(db, r.X+2, r.Y+4)
	if got := db.grid.SelectedRow(); got != 2 {
		t.Fatalf("SelectedRow() = %d after a fresh click on data row 2, want 2 (grid still latched?)", got)
	}
	// And a fresh click on the strip still pins.
	clickAt(db, x, y)
	if db.tooltip == nil {
		t.Error("a fresh click on the strip pinned nothing")
	}
}

// Every cell of the strip must be painted: the gutter between panels, the
// rounding remainder and the bars' margins showed whatever was beneath (the
// screen's ground, a shade off the panel's) as strips. 100 wide leaves a
// remainder column on the right.
func TestDetailChartStripPaintsEveryCell(t *testing.T) {
	s, err := tcell.NewTerminfoScreenFromTty(vt.NewMockTerm(vt.MockOptSize{X: 100, Y: 30}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Fini)

	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	db.setCharts(stripCharts())
	strip := db.chartsRect()
	sentinel := tcell.NewRGBColor(255, 0, 255)
	core.FillRect(s, strip, ' ', tcell.StyleDefault.Background(sentinel))
	db.drawCharts(s)

	for y := strip.Y; y < strip.Bottom(); y++ {
		for x := strip.X; x < strip.Right(); x++ {
			if _, st, _ := s.Get(x, y); st.GetBackground() == sentinel {
				t.Fatalf("cell (%d,%d) of the chart strip was left unpainted", x, y)
			}
		}
	}
}

// A node selected after a database must not show under its strip: the
// charts go with the node, while the next one loads and when it is not
// connected.
func TestDetailChartsGoWithTheirNode(t *testing.T) {
	a := newTestApp()
	a.detailBrowser = a.newDetailBrowser()
	db := a.detailBrowser
	db.SetBounds(0, 0, 100, 30)
	database, _ := newConnectedNode("app")
	db.cache[database] = &detailResult{cols: propertyValueColumns, rows: [][]string{{"Name", "app"}}, charts: stripCharts()}
	db.ShowNodeDetails(a, database)
	if db.chartsRect().IsZero() {
		t.Fatal("setup: the cached record showed no strip")
	}

	f := pgmotest.New(t)
	gate := make(chan struct{})
	defer close(gate)
	f.On(tablesListMatch, pgmotest.Hold(gate, rowsOf(tableTypes)))
	f.On("pg_total_relation_size", pgmotest.Fail(errors.New("no sizes in this test"))) // read beside the listing
	tables := &explorerNode{label: "Tables", data: nodeData{Type: NodeTables, DBName: pgmotest.DefaultDatabase,
		conn: &dbconn.ServerConn{Server: f.Server()}}}
	db.ShowNodeDetails(a, tables)
	if !db.chartsRect().IsZero() || len(db.charts) != 0 {
		t.Error("the database's strip stayed up while Tables loads")
	}
	if got := db.grid.Bounds().H; got != 29 {
		t.Errorf("grid height = %d while Tables loads, want the whole body (29)", got)
	}
}

// gossms 77e00e6: DrawReadout right-aligns each value whole, so "786 MB
// 92.5%" over "8.0 MB  0.9%" lined up the percentages and left the sizes
// ragged. Both columns are padded: every size ends in the same column.
func TestDetailChartTooltipAlignsSizes(t *testing.T) {
	c := detailChart{Title: "SPACE", Format: formatCount, Series: []charts.Series{
		{Label: "Tables", Values: []float64{12345}},
		{Label: "Indexes", Values: []float64{8}},
		{Label: "TOAST", Values: []float64{786}},
	}}
	rows := c.tooltipRows()
	want := []string{"12,345  94.0%", "     8   0.1%", "   786   6.0%"}
	for i, row := range rows {
		if row.Value != want[i] {
			t.Errorf("row %d value = %q, want %q", i, row.Value, want[i])
		}
	}
}

// gossms 77e00e6: the space bar's total carried no unit (charts.FormatValue's
// bare "786", or "1.2K" for 1,200 MB); it is a whole number with one now.
func TestFormatSizeShort(t *testing.T) {
	cases := []struct {
		mib  float64
		want string
	}{
		{0, "0 MB"},
		{786.4, "786 MB"},
		{9800, "9,800 MB"},
		{10*1024 - 1, "10,239 MB"},
		{10 * 1024, "10 GB"},
		{45.4 * 1024, "45 GB"},
		{10*1024*1024 - 1024, "10,239 GB"},
		{12 * 1024 * 1024, "12 TB"},
	}
	for _, c := range cases {
		if got := formatSizeShort(c.mib); got != c.want {
			t.Errorf("formatSizeShort(%v) = %q, want %q", c.mib, got, c.want)
		}
	}
}

// A click pins a readout that is actually drawn: the chart's title as its
// caption and every segment's size and share, placed against the click inside
// the panel. A panel narrower than the box still draws it, labels shortened and
// values whole, inside the panel.
func TestDetailChartPinnedReadoutIsDrawn(t *testing.T) {
	db := NewDetailBrowser()
	db.SetBounds(4, 2, 100, 30)
	db.setCharts(stripCharts())
	x, y := chartPoint(db)
	clickAt(db, x, y)
	if db.tooltip == nil {
		t.Fatal("no readout pinned")
	}
	s := tuikittest.NewScreen(110, 34)
	db.drawBodyOverlay(s)
	screen := strings.Join(s.Rows(), "\n")
	for _, want := range []string{"SPACE BY KIND", "Tables", "10.0 MB  50.0%"} {
		if !strings.Contains(screen, want) {
			t.Errorf("drawn readout is missing %q", want)
		}
	}
	w, h := charts.ReadoutSize(db.tooltip.Caption, db.tooltip.Rows)
	box := charts.PlaceReadout(w, h, x, y, db.frame.Bounds(), -1)
	for row, line := range s.Rows() {
		for col, r := range []rune(line) {
			if r != ' ' && !box.Contains(col, row) {
				t.Fatalf("readout drew %q at %d,%d, outside its place by the click %+v", r, col, row, box)
			}
		}
	}

	small := NewDetailBrowser()
	small.SetBounds(0, 0, w-1, 30)
	small.tooltip = db.tooltip
	s = tuikittest.NewScreen(w+10, 34)
	small.drawChartTooltip(s)
	screen = strings.Join(s.Rows(), "\n")
	if !strings.Contains(screen, "10.0 MB  50.0%") || strings.Contains(screen, "Indexes") {
		t.Errorf("a %d-wide panel drew no fitted %dx%d readout (value whole, label shortened):\n%s", w-1, w, h, screen)
	}
	for _, line := range s.Rows() {
		if core.DisplayWidth(strings.TrimRight(line, " ")) > w-1 {
			t.Fatalf("fitted readout drew past the %d-wide panel: %q", w-1, line)
		}
	}
}
