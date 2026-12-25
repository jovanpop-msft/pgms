package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// Activity Monitor's tabs as one TabGroup (gossms e87fac0): the tests below
// are gossms's, on pgMS's tabs.

// procMonitor is a bound, focused monitor showing grid tab tab; its read
// finds no connection and says so, so nothing goes to a server.
func procMonitor(t *testing.T, tab amTab) *ActivityMonitor {
	t.Helper()
	am := newTestActivityMonitor(100, 30)
	t.Cleanup(am.Close)
	am.SetActive(true)
	am.setTab(tab)
	if am.procTab() == nil || am.procTab().grid == nil {
		t.Fatalf("fixture: tab %v has no grid", tab)
	}
	return am
}

// Every tab is a page of one group, which lays it out and focuses its
// content; a grid page keeps its grid (and its column widths) across a
// switch, and a hidden grid loses the focus.
func TestActivityMonitorHostsPersistentPageControls(t *testing.T) {
	am := newTestActivityMonitor(110, 30)
	defer am.Close()
	am.SetActive(true)
	group := am.tabBar()
	if group.ActiveContent() == nil {
		t.Fatal("Activity Monitor draws chrome without a hosted content control")
	}
	first, initialTab := group.ActiveContent(), am.tab
	for _, tab := range am.visibleTabs() {
		am.setTab(tab)
		if got := am.tabBar(); got != group || got.ActiveContent() == nil ||
			got.ActiveIndex() != slices.Index(am.visibleTabs(), tab) {
			t.Fatal("a tab switch replaced the group or left the selection outside it")
		}
		if group.ActiveContent().Bounds() != group.Rects().Content {
			t.Fatal("the active page was not laid out by the group")
		}
		if pt := am.procTab(); pt != nil {
			if any(group.ActiveContent()) != any(pt) || !pt.grid.Focused() {
				t.Fatal("the grid tab or its content focus was not hosted")
			}
			pt.grid.SetData([]string{"pid"}, [][]string{{"retained process"}})
			pt.grid.SetColumnWidth(0, 27)
		}
	}
	am.setTab(initialTab)
	if group.ActiveContent() != first {
		t.Fatal("returning replaced the original canvas page")
	}
	for _, pt := range am.procTabs() {
		if pt.grid != nil && (pt.grid.Focused() || pt.grid.ColumnWidthOverrides()[0] != 27) {
			t.Fatal("tab switching lost a grid's widths or kept a hidden grid focused")
		}
	}
}

// A press on the strip selects the tab and leaves the focus in its content:
// there is no separate strip stop, and Tab still cycles whole pages.
func TestActivityMonitorStripPressKeepsWholePageNavigation(t *testing.T) {
	am := newTestActivityMonitor(110, 30)
	defer am.Close()
	am.SetActive(true)
	am.setTab(amTabLocks)
	group := am.tabBar()
	for _, tab := range []amTab{amTabLocks, amTabProgress} {
		bar := group.BarView()
		index := slices.Index(am.tabs, tab)
		x, y := bar.Segments()[index][0].X+1, bar.Bounds().Y
		am.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, 0))
		if am.tab != tab || !group.ContentFocused() || !am.procTab().grid.Focused() {
			t.Fatal("a strip press introduced an extra focus stop in Activity Monitor")
		}
		am.HandleMouse(tcell.NewEventMouse(-1, -1, tcell.ButtonNone, 0))
	}
	amKey(am, tcell.KeyTab)
	if am.tab != amTabHistory || !group.ContentFocused() {
		t.Fatal("Tab after a strip press did not cycle whole pages")
	}
}

// A press held on a grid is cancelled when its rows are replaced, its tab
// hidden or the panel resized: the rest of the gesture selects nothing in
// the new content, and the next fresh click works.
func TestActivityMonitorRetiresCapturedGridOnSwitchAndRefresh(t *testing.T) {
	for _, change := range []string{"switch", "refresh", "resize"} {
		t.Run(change, func(t *testing.T) {
			am := procMonitor(t, amTabProcesses)
			pt := am.procs
			rows := make([][]string, 40)
			for i := range rows {
				rows[i] = []string{fmt.Sprint(i)}
			}
			pt.grid.SetData([]string{"pid"}, rows)
			r := pt.grid.Bounds()
			am.HandleMouse(tcell.NewEventMouse(r.X+5, r.Y+2, tcell.Button1, 0))
			switch change {
			case "switch":
				am.setTab(amTabBlocking)
				pt = am.blk
				pt.grid.SetData([]string{"pid"}, rows)
			case "refresh":
				pt.grid.SetData([]string{"pid"}, rows)
			case "resize":
				am.SetBounds(1, 1, 95, 25)
			}
			before := pt.grid.SelectedRow()
			r = pt.grid.Bounds()
			am.HandleMouse(tcell.NewEventMouse(r.X+5, r.Y+7, tcell.Button1, 0))
			am.HandleMouse(tcell.NewEventMouse(r.X+5, r.Y+7, tcell.WheelDown, 0))
			if pt.grid.SelectedRow() != before {
				t.Fatal("a cancelled gesture selected rows in the replacement content")
			}
			am.HandleMouse(tcell.NewEventMouse(-1, -1, tcell.ButtonNone, 0))
			amClick(am, r.X+5, r.Y+4)
			if pt.grid.SelectedRow() == before {
				t.Fatal("the next fresh click was lost after the gesture's cancellation")
			}
		})
	}
}

// A scrollbar drag held on History does not carry over to Sample's canvas,
// and returning to History finds its page and scroll as they were.
func TestActivityMonitorRetiresCapturedCanvasOnSwitch(t *testing.T) {
	am := newTestActivityMonitor(100, 25)
	defer am.Close()
	old := am.tabBar().ActiveContent()
	am.HandleMouse(tcell.NewEventMouse(am.viewport().View.Right(), am.viewport().View.Bottom()-2, tcell.Button1, 0))
	before := am.canvases[amTabHistory].Viewport().Y
	if before == 0 {
		t.Fatal("fixture did not start a canvas scrollbar drag")
	}
	am.setTab(amTabSample)
	am.HandleMouse(tcell.NewEventMouse(am.viewport().View.Right(), am.viewport().View.Bottom()-2, tcell.Button1, 0))
	if am.canvases[amTabHistory].Viewport().Y != before || am.canvases[amTabSample].Viewport().Y != 0 {
		t.Fatal("the held scrollbar gesture transferred to another canvas")
	}
	am.HandleMouse(tcell.NewEventMouse(-1, -1, tcell.ButtonNone, 0))
	am.setTab(amTabHistory)
	if am.tabBar().ActiveContent() != old || am.canvases[amTabHistory].Viewport().Y != before {
		t.Fatal("returning did not keep the original canvas and its viewport")
	}
	amClick(am, am.viewport().View.Right(), am.viewport().View.Y)
	if am.canvases[amTabHistory].Viewport().Y >= before {
		t.Fatal("the cancellation left the original canvas's scrollbar latched")
	}
}

// Through the App: Tab walks every page, each drawn in the panel; a grid's
// popup draws over the workspace, holds Tab, and once dismissed page
// navigation and focus resume.
func TestActivityMonitorAppHostsMixedPagesAndOverlays(t *testing.T) {
	a := newFrameApp(150, 36)
	screen := screenOf(a)
	a.cfg.MaxCellLength = config.DefaultMaxCellLength
	sc := &db.ServerConn{Opts: config.Connection{Host: "pgdemo01"}}
	am := NewActivityMonitor(a, sc)
	t.Cleanup(am.Close)
	amWithSamples(am, 20)
	a.panels.SetActiveIndex(a.panels.AddPanel(am))
	a.focusPanels()
	a.layoutAll()
	group := am.group
	for index, tab := range am.visibleTabs() {
		if index > 0 {
			a.handleKey(key(tcell.KeyTab))
		}
		want := "SERVER ACTIVITY"
		if pt := am.procTab(); pt != nil {
			want = "hosted " + amTabLabels[tab] + " row"
			pt.grid.SetData([]string{"pid"}, [][]string{{want}})
		}
		a.draw()
		if am.tab != tab || group != am.group || !strings.Contains(screen.Snapshot(), want) ||
			!strings.Contains(screen.Snapshot(), amTabLabels[tab]) {
			t.Fatalf("App did not render the hosted %s page:\n%s", amTabLabels[tab], screen.Snapshot())
		}
	}
	if am.tab != amTabProgress {
		t.Fatalf("fixture: the last tab is %v, want Progress", am.tab)
	}
	grid := am.prog.grid
	grid.ShowText("Hosted monitor value", "Activity Monitor App popup")
	a.draw()
	if !a.panels.OverlayActive() || !strings.Contains(screen.Snapshot(), "Activity Monitor App popup") {
		t.Fatal("the hosted grid's popup did not draw")
	}
	a.handleKey(key(tcell.KeyTab))
	if am.tab != amTabProgress {
		t.Fatal("App tab navigation escaped the hosted grid's popup")
	}
	a.handleKey(key(tcell.KeyEscape))
	a.handleKey(key(tcell.KeyTab))
	if am.OverlayActive() || am.tab != amTabHistory || grid.Focused() {
		t.Fatal("dismissing the popup did not restore page navigation and focus")
	}
}

// Ctrl+C copies the focused grid tab's cells, or its viewer's selection; a
// dashboard, a hidden page's retained viewer and an unfocused panel offer
// nothing to copy.
func TestActivityMonitorAppClipboardFollowsHostedPage(t *testing.T) {
	for _, tab := range []amTab{amTabProcesses, amTabBlocking, amTabLocks, amTabProgress} {
		t.Run(amTabLabels[tab], func(t *testing.T) {
			a := newFrameApp(150, 36)
			sc := &db.ServerConn{Opts: config.Connection{Host: "pgdemo01"}}
			am := NewActivityMonitor(a, sc)
			t.Cleanup(am.Close)
			a.panels.SetActiveIndex(a.panels.AddPanel(am))
			a.focusPanels()
			a.layoutAll()
			if a.activeClipboardTarget() != nil {
				t.Fatal("a dashboard page exposed a clipboard target")
			}
			am.setTab(tab)
			grid := am.procTab().grid
			grid.SetData([]string{"pid"}, [][]string{{"hosted cell"}})
			if !grid.Focused() || a.activeClipboardTarget() != grid {
				t.Fatal("the focused hosted grid is not the App's clipboard target")
			}
			copied := make(chan string, 1)
			a.clip().NativeWrite = func(text string) bool {
				copied <- text
				return true
			}
			copyText := func(want string) {
				t.Helper()
				a.handleKey(key(tcell.KeyCtrlC))
				select {
				case got := <-copied:
					if got != want {
						t.Fatalf("Ctrl+C copied %q, want %q", got, want)
					}
				case <-time.After(uiTimeout):
					t.Fatal("Ctrl+C did not reach the clipboard")
				}
			}
			copyText("hosted cell")
			grid.ShowText("Hosted value", "hosted viewer text")
			grid.SelectAll()
			copyText("hosted viewer text")
			am.setTab(amTabHistory)
			if !grid.OverlayActive() || am.OverlayActive() || a.activeClipboardTarget() != nil {
				t.Fatal("a hidden page's retained viewer claimed the clipboard")
			}
			am.setTab(tab)
			grid.DismissOverlay()
			am.SetActive(false)
			if a.activeClipboardTarget() != nil {
				t.Fatal("an unfocused monitor exposed a clipboard target")
			}
		})
	}
}

// A value clipped in its column previews whole under the pointer: on
// Processes the query alone, on Blocking, Locks and Progress any column.
// Switching tabs drops the preview (the group's hiding the page re-bounds
// and unfocuses its grid, which clears it).
func TestActivityMonitorGridTabTooltips(t *testing.T) {
	const w, h = 320, 30
	am := newTestActivityMonitor(w, h)
	defer am.Close()
	am.app.cfg.MaxCellLength = config.DefaultMaxCellLength
	am.SetActive(true)

	// long is a value clipped in its column ending in marker: one word, and
	// under the preview's 400-character cap, so wrapping cannot split it nor
	// the cap cut it.
	long := func(marker string) string { return strings.Repeat("some_value, ", 10) + marker }
	// show puts one row on tab's grid, each named column holding its long
	// value, the others "x".
	show := func(tab amTab, cols []string, values map[string]string) {
		t.Helper()
		am.setTab(tab)
		pt := am.procTab()
		pt.grid = pt.newGrid()
		pt.SetBounds(pt.rect.X, pt.rect.Y, pt.rect.W, pt.rect.H)
		pt.grid.Focus(true)
		row := make([]string, len(cols))
		for i, c := range cols {
			row[i] = "x"
			if v, ok := values[c]; ok {
				row[i] = v
			}
		}
		pt.grid.SetData(cols, [][]string{row})
	}
	// hover moves the pointer onto the first row's cell in column name and
	// reports whether a preview holding want draws.
	hover := func(name, want string) bool {
		t.Helper()
		rows := amRender(am, w, h)
		hy := am.procTab().grid.Bounds().Y
		x := strings.Index(rows[hy], "| "+name)
		if x < 0 {
			t.Fatalf("no %q header in %q", name, rows[hy])
		}
		x = len([]rune(rows[hy][:x])) + 3
		am.HandleMouse(tcell.NewEventMouse(x, hy+2, tcell.ButtonNone, 0))
		return amRowsContain(amRender(am, w, h), want)
	}
	procCols := append([]string{colPID}, procColumns...)
	values := map[string]string{colQuery: long("querymarker"), colApplication: long("appmarker")}

	show(amTabProcesses, procCols, values)
	if !hover(colQuery, "querymarker") {
		t.Fatal("Processes: hovering the clipped query showed no preview of it")
	}
	am.setTab(amTabHistory)
	am.setTab(amTabProcesses)
	if amRowsContain(amRender(am, w, h), "querymarker") {
		t.Error("the preview came back with its tab")
	}
	if hover(colApplication, "appmarker") {
		t.Error("Processes: a column other than the query previewed")
	}

	show(amTabBlocking, append([]string{colBlockTree}, procColumns...), values)
	if !hover(colQuery, "querymarker") || !hover(colApplication, "appmarker") {
		t.Error("Blocking: a clipped query or application name showed no preview")
	}
	show(amTabLocks, lockColumns, map[string]string{colRelation: long("lockmarker")})
	if !hover(colRelation, "lockmarker") {
		t.Error("Locks: a clipped relation showed no preview")
	}
	show(amTabProgress, progressColumns, map[string]string{colRelation: long("progmarker")})
	if !hover(colRelation, "progmarker") {
		t.Error("Progress: a clipped relation showed no preview")
	}
}
