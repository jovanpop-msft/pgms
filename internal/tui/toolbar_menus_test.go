package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/activity"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/tuikittest"
)

// Toolbar popups (gossms 431b8cf, P05): what an open More menu does when the
// row changes under it, and which toolbar gates the keys follow; and a click on
// a cell whose target changed after the frame that drew it.

func openMenuLabels(a *App) []string {
	return slicex.Map(a.contextMenu.Items(), func(it controls.MenuItem) string { return it.Label })
}

// openMenuItem is the open context menu's item whose label contains label.
func openMenuItem(t *testing.T, a *App, label string) controls.MenuItem {
	t.Helper()
	for _, it := range a.contextMenu.Items() {
		if strings.Contains(it.Label, label) {
			return it
		}
	}
	t.Fatalf("the open menu has no %q item; it holds %q", label, openMenuLabels(a))
	return controls.MenuItem{}
}

// More is open with Pause folded into it; the collector stops and Retry takes
// Pause's slot. The open menu's Pause must be refused rather than pause a feed
// that no longer collects — and the reverse for Retry.
func TestStoppedFeedDisablesOpenMorePause(t *testing.T) {
	am := hostedActivityMonitor(t, 100, 30)
	a := am.app
	am.setTab(amTabHistory)
	f := &am.act
	c := activity.NewCollector(nil, nil, nil)
	f.runner, f.started, f.collecting, f.paused = c, true, true, false

	folded := false
	for w := 20; w <= 100 && !folded; w++ {
		am.SetBounds(0, 0, w, 30)
		am.buildTools()
		pause := amToolLabelled(am, "Pause")
		folded = pause != nil && pause.Rect.IsZero() && !am.tools.More.Rect.IsZero()
	}
	if !folded {
		t.Fatal("no width folds Pause into a visible More")
	}
	am.tools.OverflowMenu(a.contextMenu, am.toolRect)
	if !a.contextMenu.OverlayActive() {
		t.Fatal("More opened no menu")
	}
	if it := openMenuItem(t, a, "Pause"); it.Enabled != nil && !it.Enabled() {
		t.Fatal("Pause is withheld while the collector runs")
	}

	am.feedStopped(f, c)
	if !a.contextMenu.OverlayActive() {
		t.Fatal("the collector stopping closed the open menu, so this proves nothing")
	}
	if amToolLabelled(am, "Retry") == nil || amToolLabelled(am, "Pause") != nil {
		t.Fatal("the stopped collector's toolbar does not offer Retry in Pause's place")
	}
	it := openMenuItem(t, a, "Pause")
	if it.Enabled == nil || it.Enabled() {
		t.Error("the open menu still offers Pause for a stopped collector")
	}
	it.Action()
	if f.paused {
		t.Error("the open menu's Pause paused a stopped collector")
	}

	// The reverse: Retry is folded at the same width, and the collector runs
	// again before the open menu's Retry is used.
	am.tools.OverflowMenu(a.contextMenu, am.toolRect)
	retry := openMenuItem(t, a, "Retry")
	f.collecting, f.status = true, ""
	am.buildTools()
	if amToolLabelled(am, "Pause") == nil {
		t.Fatal("the running collector's toolbar does not offer Pause in Retry's place")
	}
	retry.Action()
	if retry.Enabled == nil || retry.Enabled() || f.paused {
		t.Errorf("the open menu's Retry is offered or paused the feed (paused %v)", f.paused)
	}
}

// A stopped collector's toolbar offers only Retry, so p, + and - do nothing;
// a running one's pause and slow it.
func TestActivityKeysFollowTheToolbar(t *testing.T) {
	am := hostedActivityMonitor(t, 120, 30)
	am.setTab(amTabHistory)
	f := &am.act
	c := activity.NewCollector(nil, nil, nil)
	f.runner, f.started, f.collecting, f.paused, f.rateIdx = c, true, true, false, 1
	if len(f.rates) < 3 {
		t.Fatal("the feed has no faster and slower rate, so this proves nothing")
	}
	am.buildTools()

	am.feedStopped(f, c)
	if amToolLabelled(am, "Retry") == nil {
		t.Fatal("the stopped collector's toolbar does not offer Retry")
	}
	am.handleRune('p')
	am.handleRune('+')
	am.handleRune('-')
	if f.paused || f.rateIdx != 1 {
		t.Errorf("stopped: p, + and - left paused %v, rate %d; want neither changed", f.paused, f.rateIdx)
	}

	f.collecting, f.status = true, ""
	am.buildTools()
	am.handleRune('p')
	am.handleRune('-')
	if !f.paused || f.rateIdx != 2 {
		t.Errorf("running: p and - left paused %v, rate %d; want paused at rate 2", f.paused, f.rateIdx)
	}
}

// More opens while a read is out, so Rotate is grey for that alone and names
// no right. The read ends with More still open: Rotate stays grey, now because
// the role may not rotate, and the same open menu says so when drawn again
// (the keyed cell, ToolCell.ID "rotate").
func TestOpenMoreUpdatesRotateRefusal(t *testing.T) {
	l := newFakeLog()
	l.add("log/a.log", logLine(0, 1, "LOG", "x"), true)
	lv := hostedLogViewer(t, l)
	a := lv.app
	if !lv.toolDisabled(logToolRotate) {
		t.Fatal("the fixture role may rotate, so this proves nothing")
	}
	folded := false
	for w := 30; w <= 160 && !folded; w++ {
		lv.SetBounds(0, 0, w, 40)
		lv.refreshToolLabels()
		lv.LayoutTools()
		folded = lv.Tools.Cells[logToolRotate].Rect.IsZero() && !lv.Tools.More.Rect.IsZero()
	}
	if !folded {
		t.Fatal("no width folds Rotate into a visible More")
	}
	rotateRow := func() string {
		s := tuikittest.NewScreen(200, 40)
		a.contextMenu.DrawOverlay(s)
		if y := s.RowOf("Rotate"); y >= 0 {
			return s.Row(y)
		}
		t.Fatalf("the open More menu draws no Rotate row; it holds %q", openMenuLabels(a))
		return ""
	}

	lv.busy = true
	lv.Tools.OverflowMenu(a.contextMenu, lv.Bounds())
	if row := rotateRow(); strings.Contains(row, "pg_rotate_logfile") {
		t.Fatalf("while busy Rotate reads %q, want no right named", row)
	}

	lv.busy = false
	if it := openMenuItem(t, a, "Rotate"); it.Enabled == nil || it.Enabled() {
		t.Fatal("Rotate is offered to a role that may not rotate")
	}
	if row := rotateRow(); !strings.Contains(row, "pg_rotate_logfile") {
		t.Errorf("after the read the same More menu draws Rotate as %q, want the refusal", row)
	}
}

// F5 runs Activity Monitor's Refresh on every tab, through the cell's gate,
// and is claimed even when refused so it never reaches the app (gossms
// fee4941).
func TestActivityMonitorF5RunsTheRefreshCell(t *testing.T) {
	am := hostedActivityMonitor(t, 120, 30)
	for _, tab := range amAllTabs {
		t.Run(amTabLabels[tab], func(t *testing.T) {
			ran := 0
			am.setTab(tab)
			cell := &am.refreshTools.Cells[0]
			run := cell.Action
			defer func() { cell.Action = run }()
			cell.Action = func() { ran++ }
			cell.Disabled = false
			if !amKey(am, tcell.KeyF5) || ran != 1 {
				t.Fatalf("F5 ran Refresh %d times, want 1", ran)
			}
			if !amRune(am, 'r') || ran != 2 {
				t.Fatalf("R after F5: Refresh ran %d times, want 2", ran)
			}
			cell.Disabled = true
			if !amKey(am, tcell.KeyF5) || ran != 2 {
				t.Errorf("F5 on a greyed Refresh ran it (%d) or was not claimed", ran)
			}
		})
	}
}

// An open cell menu owns F5; the refresh under it would close it.
func TestActivityMonitorF5LeavesAnOpenGridMenuAlone(t *testing.T) {
	am := hostedActivityMonitor(t, 100, 30)
	am.setTab(amTabProcesses)
	pt := am.procTab()
	pt.applyResult(procResult{sessions: ptrs(amSessions())}, nil, amT0)
	amRender(am, 100, 30)
	am.group.FocusContent(true)
	pt.grid.HandleKey(tcell.NewEventKey(tcell.KeyF10, "", tcell.ModShift))
	if !am.OverlayActive() {
		t.Fatal("Shift+F10 opened no cell menu, so this proves nothing")
	}
	ran := 0
	am.refreshTools.Cells[0].Action, am.refreshTools.Cells[0].Disabled = func() { ran++ }, false
	amKey(am, tcell.KeyF5)
	if ran != 0 {
		t.Error("F5 refreshed under an open cell menu")
	}
}

// A process tab's switch letters run their toolbar cell, so a cell the
// toolbar withholds withholds its key.
func TestActivityMonitorKeysAreWithheldWithTheirCells(t *testing.T) {
	am := hostedActivityMonitor(t, 120, 30)
	for _, tab := range amAllTabs {
		am.setTab(tab)
		pt := am.procTab()
		if pt == nil {
			continue
		}
		am.buildTools()
		for i, o := range pt.options {
			cell := amToolLabelled(am, pt.optionLabel(i))
			if cell == nil {
				t.Fatalf("no cell for %q", o.Label)
			}
			was := pt.on[i]
			cell.Disabled = true
			if !amRune(am, o.Key) || pt.on[i] != was {
				t.Errorf("%q switched past its greyed cell (%v), or was not claimed", o.Key, pt.on[i])
			}
			cell.Disabled = false
			if !amRune(am, o.Key) || pt.on[i] == was {
				t.Errorf("%q did not switch through its live cell", o.Key)
			}
		}
	}
}

// clickCell clicks panel at r's second column.
func clickCell(panel interface{ HandleMouse(*tcell.EventMouse) bool }, r core.Rect) {
	panel.HandleMouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.Button1, 0))
	panel.HandleMouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.ButtonNone, 0))
}

// The log format changes under a painted File cell and under an open More
// menu. Neither may act on the new format's files (gossms 5faaeb9, W7).
func TestLogViewerStaleFileCellIsInertAfterAFormatSwitch(t *testing.T) {
	l := newFakeLog()
	l.add("log/a.log", logLine(0, 1, "LOG", "x"), true)
	lv := hostedLogViewer(t, l)
	ran := 0
	lv.Tools.Cells[logToolFile].Action = func() { ran++ }
	lv.format = pgmo.LogStderr
	lv.Draw(tuikittest.NewScreen(160, 40))
	r := lv.Tools.Cells[logToolFile].Rect
	if r.IsZero() {
		t.Fatal("File is not on the row, so this proves nothing")
	}
	lv.format = pgmo.LogCSV
	if clickCell(lv, r); ran != 0 {
		t.Error("the click on the File cell painted for stderr acted on csvlog")
	}
	lv.format = pgmo.LogStderr
	if clickCell(lv, r); ran != 1 {
		t.Fatalf("a click on the current File cell ran %d times, want 1", ran)
	}

	folded := false
	for w := 160; w >= 10 && !folded; w-- {
		lv.SetBounds(0, 0, w, 40)
		lv.refreshToolLabels()
		lv.LayoutTools()
		folded = lv.Tools.Cells[logToolFile].Rect.IsZero() && !lv.Tools.More.Rect.IsZero()
	}
	if !folded {
		t.Fatal("no width folds File into a visible More")
	}
	lv.Tools.OverflowMenu(lv.app.contextMenu, lv.Bounds())
	item := openMenuItem(t, lv.app, "File:")
	lv.format = pgmo.LogCSV
	if item.Action(); ran != 1 || item.Enabled() {
		t.Errorf("the open File item ran (%d) or is offered for csvlog", ran)
	}
}

// A finished read moves the cursor to another statement under a painted action
// cell and under an open More item. Neither may act on the statement the user
// did not see (gossms 5faaeb9, W7).
func TestTopQueriesStaleActionDoesNotRunOnAnotherStatement(t *testing.T) {
	for name, i := range map[string]int{
		"Show Plan": tqActShowPlan, "Open in Query Window": tqActOpen,
		"Reset Statement": tqActReset, "Plot History": tqActPlot,
	} {
		t.Run(name, func(t *testing.T) {
			// One text run by two roles: the query id alone does not tell them
			// apart.
			f, _ := tqFake(t, 160004, true,
				tqTopRow("alice", "app", 42, "SELECT 1", 3, 30),
				tqTopRow("bob", "app", 42, "SELECT 1", 1, 20))
			p := hostedTopQueries(t, f)
			p.rows[1].RoleOID++
			p.grid.SetSelectedRow(0)
			ran := 0
			p.acts.Cells[i].Action = func() { ran++ }
			// What a finished read does to the row under the cursor.
			swap := func() { p.rows[0], p.rows[1] = p.rows[1], p.rows[0] }

			p.Draw(tuikittest.NewScreen(160, 40))
			r := p.acts.Cells[i].Rect
			if r.IsZero() {
				t.Fatal("the cell is not on the row, so this proves nothing")
			}
			swap()
			if clickCell(p, r); ran != 0 {
				t.Error("the click on the painted cell acted on another statement")
			}
			swap()
			if clickCell(p, r); ran != 1 {
				t.Fatalf("a click on the current cell ran %d times, want 1", ran)
			}

			folded := false
			for w := 160; w >= 10 && !folded; w-- {
				p.SetBounds(0, 0, w, 40)
				p.Draw(tuikittest.NewScreen(160, 40))
				folded = p.acts.Cells[i].Rect.IsZero() && !p.acts.More.Rect.IsZero()
			}
			if !folded {
				t.Fatal("no width folds the cell into a visible More")
			}
			p.acts.OverflowMenu(p.app.contextMenu, p.rect)
			item := openMenuItem(t, p.app, name)
			swap()
			if item.Action(); ran != 1 || item.Enabled() {
				t.Errorf("the open item ran (%d) on another statement or is still offered", ran)
			}
			swap()
			if item.Action(); ran != 2 {
				t.Errorf("the open item did not run on its own statement (%d)", ran)
			}
		})
	}
}

// Each action's name follows its target: the role, database and query id, the
// nested run for the history alone, and the chart's mode for Plot.
func TestTopQueriesActionIDsNameTheirTarget(t *testing.T) {
	f, _ := tqFake(t, 160004, true)
	p := hostedTopQueries(t, f)
	p.grid.SetSelectedRow(0)
	st := p.rows[0]
	named := []int{tqActShowPlan, tqActOpen, tqActReset, tqActPlot}
	changed := func(what string, change func(), want ...int) {
		t.Helper()
		before := map[int]string{}
		for _, i := range named {
			before[i] = p.acts.Cells[i].LiveID()
		}
		change()
		for _, i := range named {
			id := p.acts.Cells[i].LiveID()
			if got := id != before[i]; got != slices.Contains(want, i) {
				t.Errorf("%s: cell %d ID %q -> %q", what, i, before[i], id)
			}
		}
	}
	changed("counters", func() { st.Calls++ })
	changed("another role", func() { st.RoleOID++ }, named...)
	changed("another database", func() { st.DatabaseOID++ }, named...)
	changed("another query", func() { st.QueryID++ }, named...)
	changed("nested", func() { st.TopLevel = !st.TopLevel }, tqActPlot)
	changed("series mode", func() { p.seriesMode = true }, tqActPlot)
	changed("no statement", func() { p.rows = nil }, tqActShowPlan, tqActOpen, tqActReset)
}
