package tui

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/activity"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/charts"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
)

// newTestActivityMonitor builds a bound panel over a never-opened connection; a
// bare ServerConn is enough for every control.
func newTestActivityMonitor(w, h int) *ActivityMonitor {
	sc := &db.ServerConn{Opts: config.Connection{Host: "pgdemo01"}}
	am := NewActivityMonitor(newTestApp(), sc)
	am.SetBounds(0, 0, w, h)
	return am
}

// hostedActivityMonitor is newTestActivityMonitor added to its App's
// panels: applySample and the feed callbacks ignore an unhosted panel.
func hostedActivityMonitor(t *testing.T, w, h int) *ActivityMonitor {
	t.Helper()
	am := newTestActivityMonitor(w, h)
	am.app.panels.AddPanel(am)
	am.SetBounds(0, 0, w, h)
	return am
}

func amRender(am *ActivityMonitor, w, h int) []string {
	c := core.NewBuffer(w, h)
	am.Draw(c)
	return c.Rows()
}

func amRowsContain(rows []string, want string) bool {
	for _, r := range rows {
		if strings.Contains(r, want) {
			return true
		}
	}
	return false
}

func amKey(am *ActivityMonitor, k tcell.Key) bool {
	return am.HandleKey(tcell.NewEventKey(k, "", tcell.ModNone))
}

func amRune(am *ActivityMonitor, r rune) bool {
	return am.HandleKey(tcell.NewEventKey(tcell.KeyRune, string(r), tcell.ModNone))
}

// amClick sends a press and release at one spot; a press without release keeps
// the group's gesture held.
func amClick(am *ActivityMonitor, x, y int) bool {
	claimed := am.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
	am.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
	return claimed
}

// amBase is the fixtures' first sample time.
var amBase = time.Date(2026, 12, 10, 15, 32, 0, 0, time.UTC)

func TestEntraMonitoringRequiresAnActiveOwner(t *testing.T) {
	a := newTestApp()
	sc := &db.ServerConn{Opts: config.Connection{AuthMethod: config.AuthEntraMFA}}
	am := NewActivityMonitor(a, sc)
	a.panels.AddPanel(am)
	a.connectForActivityMonitor(am, sc)
	if am.connecting || am.feedConn != nil || am.act.status != entraRecoveryMessage {
		t.Fatal("missing workspace owner opened a monitoring connection")
	}
}

func TestEntraMonitoringDetachPreservesSamplesAndRejectsLateResults(t *testing.T) {
	am := hostedActivityMonitor(t, 100, 30)
	am.applySample(amSample(0))
	before := am.history
	am.conn.Opts.AuthMethod = config.AuthEntraMFA
	am.connecting = true
	am.feedConn = &db.ServerConn{Opts: am.conn.Opts}
	am.owned = []*db.ServerConn{am.feedConn}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	am.act.cancel = cancel
	am.procs.busy = true
	am.detachEntra()
	am.applySample(amSample(1))
	am.procs.applyResult(procResult{}, errors.New("late result"), amBase.Add(time.Minute))
	am.procs.panicRepair()
	am.procs.refresh()
	if ctx.Err() == nil || am.connecting || am.feedConn != nil || len(am.owned) != 0 || am.act.restart != nil {
		t.Fatal("monitoring detach retained a connection or restart")
	}
	if !reflect.DeepEqual(am.history, before) || am.procs.busy || am.procs.status != entraRecoveryMessage || am.act.status != entraRecoveryMessage {
		t.Fatal("a late monitoring callback replaced retained data or recovery guidance")
	}
}

// amSample is a sample at amBase plus i ticks of two seconds, with some
// activity in every section.
func amSample(i int) activity.Sample {
	s := activity.Sample{
		At:       amBase.Add(time.Duration(i) * 2 * time.Second),
		Interval: 2 * time.Second,
		Sessions: activity.SessionStats{Active: 2, Idle: float64(10 + i), IdleInTransaction: 1, Blocked: 1},
		IOTiming: true,
	}
	s.Waits[activity.WaitCPU] = 1
	s.Waits[activity.WaitLock] = 1
	s.Databases.CommitsSec = float64(100 + i)
	s.Databases.CacheHitPct = 99
	s.IO.ReadMBSec = 1.5
	s.WAL.MBSec = 0.5
	return s
}

// amWithSamples fills the store so charts and tooltips have samples.
func amWithSamples(am *ActivityMonitor, n int) {
	for i := range n {
		am.store.Append(amSample(i))
	}
	am.act.setSampleTime(amSample(n - 1).At)
	am.rebuild()
}

func TestActivityMonitorDrawsTabsAndDashboard(t *testing.T) {
	am := newTestActivityMonitor(100, 30)
	rows := amRender(am, 100, 30)

	for _, want := range []string{"History", "Sample"} {
		if !strings.Contains(rows[am.tabRect.Y], want) {
			t.Errorf("tab row = %q, missing the %s tab", rows[am.tabRect.Y], want)
		}
	}
	if !amRowsContain(rows, "SERVER ACTIVITY") {
		t.Error("the History tab drew no dashboard")
	}
	if !strings.Contains(rows[0], "pgdemo01") {
		t.Errorf("title = %q, want it to name the server", rows[0])
	}
}

func TestActivityMonitorPauseAndRate(t *testing.T) {
	am := newTestActivityMonitor(100, 30)

	if !amRune(am, 'p') {
		t.Fatal("Pause was not handled on the History tab")
	}
	rows := amRender(am, 100, 30)
	if !strings.Contains(rows[am.toolRect.Y], "Continue") {
		t.Errorf("toolbar = %q, want the button to read Continue while paused", rows[am.toolRect.Y])
	}
	if !strings.Contains(rows[0], "PAUSED") {
		t.Errorf("title = %q, want a paused collector marked", rows[0])
	}

	// Pause is shared by History and Sample.
	am.setTab(amTabSample)
	if !strings.Contains(amRender(am, 100, 30)[0], "PAUSED") {
		t.Error("the Sample tab doesn't show the collector as paused")
	}

	if !amRune(am, '-') {
		t.Fatal("the rate selector didn't accept a slower interval")
	}
	if got := am.act.rate().Seconds(); got != 3 {
		t.Errorf("rate = %vs, want 3s after one step slower", got)
	}
	if !strings.Contains(amRender(am, 100, 30)[am.toolRect.Y], "3 s") || !am.tools.Cells[1].Selected {
		t.Error("the refresh control doesn't report the selected rate")
	}
	if amRune(am, '+') && am.act.rate().Seconds() != 2 {
		t.Error("+ did not go back to the faster rate")
	}
	if amRune(am, '+') {
		t.Error("+ at the fastest rate claimed the key")
	}
}

func TestActivityMonitorScrollingReportsWhatItDid(t *testing.T) {
	am := newTestActivityMonitor(100, 30)

	if amKey(am, tcell.KeyUp) {
		t.Error("scrolling up at the top claimed the key")
	}
	if !amKey(am, tcell.KeyDown) {
		t.Error("scrolling down inside a canvas taller than the viewport did nothing")
	}
	if !amKey(am, tcell.KeyRight) {
		t.Error("scrolling right inside a canvas wider than the viewport did nothing")
	}
	x := am.canvases[amTabHistory].Viewport().X
	if !amKey(am, tcell.KeyEnd) {
		t.Error("End didn't move the viewport to the bottom")
	}
	if vp := am.canvases[amTabHistory].Viewport(); vp.X != x || vp.Y != am.viewport().MaxY() {
		t.Errorf("End went to %d,%d, want the bottom row with the column kept (%d,%d)",
			vp.X, vp.Y, x, am.viewport().MaxY())
	}
	if amKey(am, tcell.KeyDown) || amKey(am, tcell.KeyPgDn) {
		t.Error("scrolling past the bottom claimed the key")
	}
	if !amKey(am, tcell.KeyHome) {
		t.Error("Home didn't return the viewport to the top-left")
	}
}

func TestActivityMonitorScrollIsPerTab(t *testing.T) {
	am := newTestActivityMonitor(100, 30)
	amKey(am, tcell.KeyPgDn)
	historyY := am.canvases[amTabHistory].Viewport().Y
	if historyY == 0 {
		t.Fatal("PgDn on the History tab didn't scroll")
	}

	am.setTab(amTabSample)
	if am.canvases[amTabSample].Viewport().Y != 0 {
		t.Error("switching tabs carried the History scroll position over")
	}
	am.setTab(amTabHistory)
	if am.canvases[amTabHistory].Viewport().Y != historyY {
		t.Error("returning to History lost its scroll position")
	}
}

// Scrolling moves the viewport, not the layout.
func TestActivityMonitorScrollMovesTheViewport(t *testing.T) {
	am := newTestActivityMonitor(100, 30)
	before := amRender(am, 100, 30)
	am.viewport().ScrollTo(0, 20)
	after := amRender(am, 100, 30)

	if before[5] == after[5] {
		t.Error("scrolling down left the same content on screen")
	}
	if before[am.tabRect.Y] != after[am.tabRect.Y] {
		t.Error("the tab row scrolled with the dashboard")
	}
}

func TestActivityMonitorTabClickAndKeyboardSwitching(t *testing.T) {
	am := newTestActivityMonitor(100, 30)

	if !amKey(am, tcell.KeyTab) || am.tab != amTabSample {
		t.Fatalf("Tab left the panel on tab %d, want Sample", am.tab)
	}
	if !am.HandleKey(tcell.NewEventKey(tcell.KeyBacktab, "", tcell.ModNone)) || am.tab != amTabHistory {
		t.Fatalf("Shift+Tab left the panel on tab %d, want History", am.tab)
	}
	if !am.HandleKey(tcell.NewEventKey(tcell.KeyBacktab, "", tcell.ModNone)) || am.tab != amTabProgress {
		t.Fatalf("Shift+Tab on the first tab left the panel on tab %d, want Progress (wrapped)", am.tab)
	}
	if !amKey(am, tcell.KeyTab) || am.tab != amTabHistory {
		t.Fatalf("Tab on the last tab left the panel on tab %d, want History (wrapped)", am.tab)
	}
	// Ctrl+Tab is the App's.
	if am.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModCtrl)) {
		t.Error("the panel took Ctrl+Tab")
	}

	segs := am.tabBar().Segments()
	amClick(am, segs[0][0].X+1, am.tabRect.Y)
	if am.tab != amTabHistory {
		t.Errorf("clicking the first tab selected tab %d, want History", am.tab)
	}
}

// tcell resends Button1 on motion while held: a twitching click must not re-run
// its control.
func TestActivityMonitorHeldClickFiresOnce(t *testing.T) {
	am := newTestActivityMonitor(100, 30)
	pause := am.tools.Cells[len(am.tools.Cells)-1].Rect
	press := tcell.NewEventMouse(pause.X+1, pause.Y, tcell.Button1, tcell.ModNone)
	am.HandleMouse(press)
	am.HandleMouse(press)
	am.HandleMouse(tcell.NewEventMouse(pause.X+1, pause.Y, tcell.ButtonNone, tcell.ModNone))
	if !am.act.paused {
		t.Error("a held click on Pause toggled it twice")
	}
}

func TestActivityMonitorCloseReleasesOwnedConnections(t *testing.T) {
	am := newTestActivityMonitor(100, 30)
	owned := &db.ServerConn{Opts: config.Connection{Host: "pgdemo01"}}
	am.adopt(owned)
	amWithSamples(am, 3)

	am.Close()
	if owned.IsOpen() {
		t.Error("closing the panel left an owned connection open")
	}
	if len(am.owned) != 0 || am.store.Len() != 0 {
		t.Error("Close kept its connections or samples")
	}
}

// Opening Activity Monitor twice for one server raises the existing panel.
func TestShowActivityMonitorReusesThePanel(t *testing.T) {
	a := newTestApp()
	sc := &db.ServerConn{Opts: config.Connection{Host: "pgdemo01"}}
	a.connections = append(a.connections, sc)

	a.showActivityMonitorFor(sc)
	first := a.panels.Count()
	a.showActivityMonitorFor(sc)

	if a.panels.Count() != first {
		t.Errorf("panel count went from %d to %d, want the existing panel reused", first, a.panels.Count())
	}
	if _, ok := a.panels.ActivePanel().(*ActivityMonitor); !ok {
		t.Error("the Activity Monitor is not the active panel")
	}
}

// A closed connection opens nothing: there is nothing to watch.
func TestShowActivityMonitorRefusesAClosedConnection(t *testing.T) {
	a := newTestApp()
	sc := &db.ServerConn{Opts: config.Connection{Host: "pgdemo01"}}
	sc.Close()
	n := a.panels.Count()
	a.showActivityMonitorFor(sc)
	if a.panels.Count() != n {
		t.Error("a closed connection opened an Activity Monitor")
	}
}

// A panel too small for its chrome still draws what fits.
func TestActivityMonitorTinyBounds(t *testing.T) {
	am := newTestActivityMonitor(20, 3)
	rows := amRender(am, 20, 3)
	if !strings.Contains(rows[am.tabRect.Y], "History") {
		t.Errorf("tab row = %q, want it to survive a 20×3 panel", rows[am.tabRect.Y])
	}
}

// A chart click pins that chart's readout at the clicked column; the next click
// dismisses it.
func TestActivityMonitorChartClickPinsATooltip(t *testing.T) {
	am := newTestActivityMonitor(150, 40)
	amWithSamples(am, 30)
	amRender(am, 150, 40) // the hit map comes from a draw

	hit := am.canvas().PlotHits()[0]
	x := am.viewport().View.X + hit.Plot.Right() - 1 - am.canvases[am.tab].Viewport().X
	y := am.viewport().View.Y + hit.Plot.Y - am.canvases[am.tab].Viewport().Y
	if !amClick(am, x, y) {
		t.Fatal("a click on the plot area wasn't claimed")
	}
	if am.tooltip == nil {
		t.Fatal("clicking a chart pinned no tooltip")
	}
	if am.tooltip.Time != "15:32:58" {
		t.Errorf("the tooltip names %q, want the newest sample's time", am.tooltip.Time)
	}
	if len(am.tooltip.Rows) != len(hit.Series) {
		t.Errorf("tooltip has %d rows, want one per series (%d)", len(am.tooltip.Rows), len(hit.Series))
	}
	if !amRowsContain(amRender(am, 150, 40), am.tooltip.Rows[0].Label) {
		t.Errorf("the pinned tooltip wasn't drawn: %q", am.tooltip.Rows[0].Label)
	}

	amClick(am, x, y)
	if am.tooltip != nil {
		t.Error("the next click didn't dismiss the tooltip")
	}
}

// A scroll dismisses the tooltip.
func TestActivityMonitorScrollDismissesTheTooltip(t *testing.T) {
	am := newTestActivityMonitor(150, 40)
	amWithSamples(am, 30)
	amRender(am, 150, 40)

	hit := am.canvas().PlotHits()[0]
	amClick(am, am.viewport().View.X+hit.Plot.Right()-1-am.canvases[am.tab].Viewport().X, am.viewport().View.Y+hit.Plot.Y)
	if am.tooltip == nil {
		t.Fatal("no tooltip to test with")
	}
	if !amKey(am, tcell.KeyDown) {
		t.Fatal("the dashboard didn't scroll")
	}
	if am.tooltip != nil {
		t.Error("the tooltip survived a scroll; it now points at another column")
	}
}

// A new sample pushes buckets left; the pin must keep its numbers and move with
// its column.
func TestActivityMonitorTooltipTracksItsSampleAcrossASample(t *testing.T) {
	am := hostedActivityMonitor(t, 150, 40)
	amWithSamples(am, 30)
	amRender(am, 150, 40)

	hit := am.canvas().PlotHits()[0]
	x := am.viewport().View.X + hit.Plot.Right() - 1 - am.canvases[am.tab].Viewport().X
	amClick(am, x, am.viewport().View.Y+hit.Plot.Y)
	if am.tooltip == nil {
		t.Fatal("no tooltip to test with")
	}
	pinnedTime, col := am.tooltip.Time, am.tooltip.Col

	am.applySample(amSample(30))
	amRender(am, 150, 40) // re-resolved here, not on the sample

	if am.tooltip == nil {
		t.Fatal("the tooltip was dropped by a new sample; its own sample is still on the chart")
	}
	if got := am.tooltip.Time; got != pinnedTime {
		t.Errorf("the tooltip now names %q, want the sample it was pinned to (%q)", got, pinnedTime)
	}
	if got := am.tooltip.Col; got != col-1 {
		t.Errorf("the pinned column is %d, want %d — one left, with the sample it names", got, col-1)
	}
}

// Sample's bars carry their values: a click there pins nothing.
func TestActivityMonitorSampleClickPinsNothing(t *testing.T) {
	am := newTestActivityMonitor(150, 40)
	amWithSamples(am, 3)
	am.setTab(amTabSample)
	amRender(am, 150, 40)
	amClick(am, am.viewport().View.X+10, am.viewport().View.Y+5)
	if am.tooltip != nil {
		t.Error("a click on the Sample tab pinned a tooltip")
	}
}

func TestActivityMonitorCollectorStoppedClearsCollecting(t *testing.T) {
	am := hostedActivityMonitor(t, 100, 30)
	c := activity.NewCollector(nil, nil, nil)
	am.act.runner, am.act.started, am.act.collecting, am.act.status = c, true, true, ""

	am.feedStopped(&am.act, c)

	if am.act.collecting {
		t.Fatal("the panel still reports collecting after Run returned")
	}
	if am.act.status != collectionStoppedStatus {
		t.Errorf("status = %q, want %q for a Run that returned without reporting why", am.act.status, collectionStoppedStatus)
	}
	if row := amRender(am, 100, 30)[am.toolRect.Y]; !strings.Contains(row, collectionStoppedStatus) {
		t.Errorf("tool row = %q, want the collector message %q", row, collectionStoppedStatus)
	}
}

// A reported error is the better message; the silent exit mustn't overwrite it.
func TestActivityMonitorCollectorStoppedKeepsAReportedError(t *testing.T) {
	am := hostedActivityMonitor(t, 100, 30)
	c := activity.NewCollector(nil, nil, nil)
	am.act.runner, am.act.started, am.act.collecting = c, true, true
	am.feedError(&am.act, errors.New("read pg_stat_io: connection reset\nDETAIL: more"))

	am.feedStopped(&am.act, c)

	if am.act.status != "read pg_stat_io: connection reset" {
		t.Errorf("status = %q, want the error's first line", am.act.status)
	}
}

// A failure has a row of its own whatever its length: dropped where it did not
// fit beside the controls, it left frozen charts looking live (gossms's
// TestActivityMonitorCollectorErrorHasFixedNote).
func TestActivityMonitorCollectorErrorHasFixedNote(t *testing.T) {
	for _, width := range []int{32, 80, 200} {
		for _, tab := range []amTab{amTabHistory, amTabSample} {
			am := hostedActivityMonitor(t, width, 24)
			am.setTab(tab)
			before := amRender(am, width, 24)
			if strings.TrimSpace(before[am.rect.Y+1]) != "" {
				t.Fatalf("a note before any failure: %q", before[am.rect.Y+1])
			}
			am.feedError(am.feed(), errors.New("db1:5432 (10.0.0.1): "+strings.Repeat("collector details ", 30)))
			rows := amRender(am, width, 24)
			if !strings.Contains(rows[am.rect.Y+1], "db1:5432 (10.0.0.1)") {
				t.Errorf("%s, %d columns: no failure in %q", amTabLabels[tab], width, rows[am.rect.Y+1])
			}
			controls := func(rows []string) string {
				row, _, _ := strings.Cut(rows[am.toolRect.Y], noSamplesStatus)
				return strings.TrimSpace(row)
			}
			if controls(rows) != controls(before) {
				t.Errorf("%s, %d columns: the failure moved the controls: %q", amTabLabels[tab], width, rows[am.toolRect.Y])
			}
			am.setTab(amTabProcesses)
			if row := amRender(am, width, 24)[am.rect.Y+1]; strings.Contains(row, "db1") {
				t.Errorf("the dashboards' failure is on a grid tab: %q", row)
			}
			am.setTab(tab)
			am.feed().status = ""
			if row := amRender(am, width, 24)[am.rect.Y+1]; strings.TrimSpace(row) != "" {
				t.Errorf("recovery kept the old failure: %q", row)
			}
		}
	}
}

// After Retry, the old goroutine's stopped-callback must not mark the new
// collector stopped.
func TestActivityMonitorStaleStoppedCallbackIgnored(t *testing.T) {
	am := hostedActivityMonitor(t, 100, 30)
	old := activity.NewCollector(nil, nil, nil)
	am.act.runner, am.act.started, am.act.collecting = activity.NewCollector(nil, nil, nil), true, true

	am.feedStopped(&am.act, old)

	if !am.act.collecting {
		t.Error("the previous collector's stopped-callback stopped the current one")
	}
}

// A stopped collector's Pause does nothing, so the toolbar offers Retry.
func TestActivityMonitorOffersRetryWhenStopped(t *testing.T) {
	am := hostedActivityMonitor(t, 100, 30)
	c := activity.NewCollector(nil, nil, nil)
	am.act.runner, am.act.started, am.act.collecting = c, true, true
	am.buildTools()
	if amToolLabelled(am, "Retry") != nil {
		t.Fatal("a running collector offered Retry")
	}

	am.feedStopped(&am.act, c)

	retry := amToolLabelled(am, "Retry")
	if retry == nil {
		t.Fatal("a stopped collector offered no Retry")
	}
	if amToolLabelled(am, "Pause") != nil {
		t.Error("a stopped collector still offers Pause, whose sends it drops")
	}
	// feedConn is nil here, so restart is a no-op; this pins that the control
	// is live.
	retry.Action()
}

func amToolLabelled(am *ActivityMonitor, label string) *controls.ToolCell {
	for i := range am.tools.Cells {
		if am.tools.Cells[i].Label == label {
			return &am.tools.Cells[i]
		}
	}
	return nil
}

// A returning Run must reach the panel: a cancelled context returns it, and
// postAndWake's queue carries the news.
func TestActivityMonitorLearnsARunReturned(t *testing.T) {
	am := hostedActivityMonitor(t, 100, 30)
	c := activity.NewCollector(nil, nil, nil)
	am.act.runner, am.act.started, am.act.collecting = c, true, true

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	am.runFeed(&am.act, c, ctx, time.Second)
	am.app.drainPending()

	if am.act.collecting {
		t.Fatal("the panel still reports collecting after the collector's Run returned")
	}
	if am.act.status == "" {
		t.Error("nothing was reported about why collection stopped")
	}
}

// Every control is drawn or in the More menu at every width; none has a key
// binding but the rates and Pause, so a zero-rect control would be
// unreachable by mouse.
func TestNoActivityMonitorToolbarControlIsUnreachableAtAnyWidth(t *testing.T) {
	sawOverflow := false
	for _, tab := range amAllTabs {
		for w := 20; w <= 120; w++ {
			am := newTestActivityMonitor(w, 30)
			am.setTab(tab)

			inMenu := map[int]bool{}
			for _, i := range am.tools.Hidden {
				inMenu[i] = true
			}
			for i, tb := range am.tools.Cells {
				if tb.Rect.IsZero() != inMenu[i] {
					t.Fatalf("tab %d width %d: control %d (%q) is neither drawn nor in the More menu",
						tab, w, i, tb.Label)
				}
			}
			if len(am.tools.Hidden) == 0 {
				continue
			}
			sawOverflow = true
			if am.tools.More.Rect.IsZero() && w > 12 {
				t.Fatalf("tab %d width %d: the row hides %d controls with no More cell to reach them",
					tab, w, len(am.tools.Hidden))
			}
			if !am.tools.More.Rect.IsZero() && am.tools.More.Rect.Right() > am.rect.Right() {
				t.Fatalf("tab %d width %d: the More cell runs past the pane", tab, w)
			}
		}
	}
	if !sawOverflow {
		t.Fatal("nothing overflowed at any width, so this proves nothing")
	}
}

// The History view's figures come from the samples: the PostgreSQL 15 split
// (no extends), track_io_timing off, hidden sessions, checkpoint counts.
func TestActivityMonitorHistoryViewFromSamples(t *testing.T) {
	am := newTestActivityMonitor(150, 40)
	for i := range 3 {
		s := amSample(i)
		s.Checkpoints.TimedSec = 0.5 // one in each 2-second interval
		am.store.Append(s)
	}
	am.rebuild()
	v := am.history
	if len(v.IOThroughput) != 3 || v.IOTimingOff {
		t.Errorf("16+ with timing on: %d throughput series, timing off %v; want 3 and false", len(v.IOThroughput), v.IOTimingOff)
	}
	if got := kpiValue(v.CheckpointKPIs, "Checkpoints in 4 sec"); got != "3 timed, 0 requested" {
		t.Errorf("checkpoint KPI = %q (%v)", got, v.CheckpointKPIs)
	}
	if kpiValue(v.ActivityKPIs, "Hidden") != "" {
		t.Error("Hidden offered with none hidden")
	}
	if got := kpiValue(v.WaitsKPIs, "CPU % of Active"); got != "50" {
		t.Errorf("CPU %% of active = %q, want 50 (one of two)", got)
	}

	s := amSample(3)
	s.IOFromBlocks, s.IOTiming, s.Sessions.Hidden = true, false, 2
	am.store.Append(s)
	am.rebuild()
	v = am.history
	if len(v.IOThroughput) != 2 || v.IOTimingOff {
		t.Errorf("15 with timing off: %d throughput series, timing off %v; want 2 and true", len(v.IOThroughput), v.IOTimingOff)
	}
	if kpiValue(v.ActivityKPIs, "Hidden") != "2" || kpiValue(v.IOKPIs, "Source") != "pg_stat_database" {
		t.Errorf("KPIs = %v / %v", v.ActivityKPIs, v.IOKPIs)
	}
	if am.sample.IOTimingOff || am.sample.Hidden != "2" || len(am.sample.IOThroughput.Bars) != 2 {
		t.Errorf("the Sample view disagrees with History: %+v", am.sample)
	}
}

func kpiValue(kpis []charts.KPI, label string) string {
	for _, k := range kpis {
		if k.Label == label {
			return k.Value
		}
	}
	return ""
}

// The wait series and bars are one per category, in the category's order,
// each with a short label for the Sample's columns.
func TestActivityMonitorWaitSeriesCoverEveryCategory(t *testing.T) {
	am := newTestActivityMonitor(150, 40)
	amWithSamples(am, 2)
	if len(am.history.Waits) != len(activity.WaitCategoryNames) || len(waitColors()) != len(activity.WaitCategoryNames) {
		t.Fatalf("%d wait series, %d colours, want %d", len(am.history.Waits), len(waitColors()), len(activity.WaitCategoryNames))
	}
	bars := am.sample.Waits.Bars
	if bars[activity.WaitLock].Value != 1 || bars[activity.WaitCPU].Value != 1 || bars[activity.WaitIO].Value != 0 {
		t.Errorf("wait bars = %+v", bars)
	}
	for i, b := range bars {
		if b.Short == "" || core.DisplayWidth(b.Short) > 5 {
			t.Errorf("category %d's short label %q does not fit a column", i, b.Short)
		}
	}
}

// On an idle server every database reads 0 blocks; the panel must name the
// same ones on every refresh, whatever order the sample arrived in.
func TestDatabaseReadBarsAreStableOnTies(t *testing.T) {
	dbs := []activity.DatabaseActivity{{Database: "zeta"}, {Database: "alpha"}, {Database: "mid"},
		{Database: "beta"}, {Database: "omega"}, {Database: "busy", BlocksReadSec: 5}, {Database: "gamma"}}
	var first []string
	for range 5 {
		shuffled := slices.Clone(dbs)
		slices.Reverse(shuffled)
		s := activity.Sample{Detail: &activity.SampleDetail{PerDatabase: shuffled}}
		names := slicex.Map(databaseReadBars(s), func(b charts.Bar) string { return b.Label })
		if first == nil {
			first = names
		} else if !slices.Equal(names, first) {
			t.Fatalf("databases = %v, then %v", first, names)
		}
		dbs = shuffled
	}
	if want := []string{"busy", "alpha", "beta", "gamma", "mid"}; !slices.Equal(first, want) {
		t.Errorf("databases = %v, want %v", first, want)
	}
}
