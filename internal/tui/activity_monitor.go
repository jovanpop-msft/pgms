package tui

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/activity"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/dashboard"
	"github.com/radix29/tuikit/charts"
	"github.com/radix29/tuikit/containers"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/layout"
	"github.com/radix29/tuikit/widgets"
)

// amTab identifies an Activity Monitor tab: gossms's History, Sample,
// Sessions (here Processes) and Block (Blocking), then pgMS's Locks and
// Progress. Top Queries joins with P11.5.
type amTab int

const (
	amTabHistory amTab = iota
	amTabSample
	amTabProcesses
	amTabBlocking
	amTabLocks
	amTabProgress
	amTabCount
)

// amTabLabels are the tab-bar labels, indexed by amTab.
var amTabLabels = [amTabCount]string{"History", "Sample", "Processes", "Blocking", "Locks", "Progress"}

// amAllTabs is every tab in bar order. Per-tab arrays stay indexed by amTab and
// sized amTabCount; only the bar is a slice.
var amAllTabs = []amTab{amTabHistory, amTabSample, amTabProcesses, amTabBlocking, amTabLocks, amTabProgress}

// canvasTab reports whether t draws a scrolling canvas rather than a grid;
// gates scrolling input and the toolbar's rate/Pause arm.
func (t amTab) canvasTab() bool { return t == amTabHistory || t == amTabSample }

// amRates are the refresh intervals the rate selector offers.
var amRates = []time.Duration{
	2 * time.Second,
	3 * time.Second,
	5 * time.Second,
	10 * time.Second,
}

// amRateLabels label the amRates entries.
var amRateLabels = []string{"2 s", "3 s", "5 s", "10 s"}

// defaultRateIdx is a new panel's interval.
const defaultRateIdx = 0

// collectionStoppedStatus is the header text when Run returned without a reason
// (cancelled context). Reported exits go through feedError.
const collectionStoppedStatus = "Collection stopped."

// noSamplesStatus is what a feed reports before its first tick lands.
const noSamplesStatus = "No samples collected yet."

// ActivityMonitor is a multi-tab view of one server's live activity, hosted by
// layout.PanelManager. History and Sample render internal/tui/dashboard into a
// fixed-size off-screen canvas scrolled by a viewport.
//
// One collector feeds both (Sample draws History's newest sample), so one
// rate and Pause govern both.
type ActivityMonitor struct {
	app  *App
	conn *db.ServerConn // the server being watched; owned by App, not by this panel

	rect   core.Rect
	active bool

	tab amTab
	// tabs are the offered tabs group's pages stand for, in order; group is
	// the tab strip, tool row, header and page host (gossms e87fac0). Its
	// indices are positions in tabs, not amTab values.
	tabs  []amTab
	group *controls.TabGroup
	// collectorNote is the dashboards' failure, in the strip row above the tabs.
	collectorNote widgets.StateRegion

	// canvases are the dashboard tabs' pages, each owning its render cache,
	// plot hits and scroll position (canvasFor binds them); a grid tab's stays
	// zero.
	canvases [amTabCount]charts.ChartCanvas[amCanvasKey]

	// act is the dashboards' feed.
	act amFeed

	// store holds collected samples; the collector fills it. History plots the
	// store, Sample draws its newest entry.
	store activity.Store

	history dashboard.HistoryView
	sample  dashboard.SampleView

	// procs and blk are grids over one pg_stat_activity read each, locks
	// over pg_locks and prog over pg_stat_progress_*, on the panel's
	// connection once it exists; only prog refreshes by itself (Auto
	// Refresh).
	procs *amProcTab
	blk   *amProcTab
	locks *amProcTab
	prog  *amProcTab

	// feedConn is the collector's connection (also in owned), kept so a
	// stopped collector can restart without reopening the panel.
	feedConn   *db.ServerConn
	connecting bool

	// waitDescs are the wait events' descriptions for the grid tabs' hints
	// (activity_monitor_waits.go), read once from waitDescsOf: with the
	// first tab read on a server, nil on one before 17.
	waitDescs   waitDescs
	waitDescsOf *pgmo.Server

	// owned are connections this panel opened and must close on teardown.
	owned []*db.ServerConn

	// The group's tab and tool rows.
	tabRect  core.Rect
	toolRect core.Rect

	// tools is the panel's toolbar row (not App's icon strip). Rate controls
	// disable only once their collector has started and stopped
	// (amFeed.stopped): Pause is a preference carried into
	// startActivityCollector, so a connecting panel keeps them live. Its More
	// cell holds controls the row is too narrow for.
	tools        controls.ToolRow
	rateChoice   containers.ChoiceSelector[time.Duration]
	toolPrefix   string
	refreshTools controls.ToolRow
	refreshRect  core.Rect
	loadingDone  chan struct{}
	loadingAt    time.Time

	// viewGen counts view-model rebuilds and marks the canvas stale: store Len
	// stops changing once pruning starts, but contents keep moving.
	viewGen uint64

	// tooltip is the readout pinned by the last click, nil if none. Survives
	// redraws, so a paused dashboard keeps it; refreshTooltip moves it onto its
	// sample's column each draw.
	tooltip *charts.Pin
}

// amFeed is one dashboard's collector state: rates, Pause, running, last
// report.
type amFeed struct {
	rates      []time.Duration
	rateLabels []string

	rateIdx int
	paused  bool

	// started is true once a collector exists. The toolbar gate is started &&
	// !collecting: paused carries into the start, so a connecting panel keeps
	// controls live.
	started bool

	// collecting is true while the collector goroutine runs.
	collecting bool

	// status is the collector's last non-fatal message, shown in the dashboard
	// header.
	status string

	// sampleTime is the on-screen sample's clock time, empty until the first.
	sampleTime string
	sampleAt   time.Time

	// runner is the feed's collector, nil until started; startFeed replaces
	// it on every start.
	runner amRunner

	// restart starts a new collector on the panel's connection (the Retry
	// control).
	restart func()
	cancel  context.CancelFunc
	done    <-chan struct{}
}

// rate is this feed's tick interval.
func (f *amFeed) rate() time.Duration { return f.rates[f.rateIdx] }

func (f *amFeed) setSampleTime(at time.Time) {
	f.sampleAt = at
	f.sampleTime = ""
	if !at.IsZero() {
		f.sampleTime = at.Format("15:04:05")
	}
}

// setRate selects an interval by index and reports whether it changed.
// Out-of-range is a no-op, not a wrap.
func (f *amFeed) setRate(i int) bool {
	if i < 0 || i >= len(f.rates) || i == f.rateIdx {
		return false
	}
	f.rateIdx = i
	if f.runner != nil {
		f.runner.SetRate(f.rate())
	}
	return true
}

// setPaused pauses or resumes this feed's collector.
func (f *amFeed) setPaused(v bool) {
	f.paused = v
	if f.runner != nil {
		f.runner.SetPaused(v)
	}
}

// stopped reports a collector that started and has returned; Pause then does
// nothing.
func (f *amFeed) stopped() bool { return f.started && !f.collecting }

// amRunner is what a feed runs: an activity.Collector.
type amRunner interface {
	Run(ctx context.Context, rate time.Duration)
	SetRate(time.Duration)
	SetPaused(bool)
	Trigger()
	Stop()
}

// amCanvasKey is everything of the panel's a rendered canvas depends on; any
// change forces a redraw. ChartCanvas adds the size and the palette.
type amCanvasKey struct {
	tab      amTab
	gen      uint64
	header   dashboard.Header
	interval time.Duration
}

// NewActivityMonitor creates the panel for one server connection.
func NewActivityMonitor(app *App, sc *db.ServerConn) *ActivityMonitor {
	am := new(ActivityMonitor{
		app:  app,
		conn: sc,
		act: amFeed{
			rates:      amRates,
			rateLabels: amRateLabels,
			rateIdx:    defaultRateIdx,
			status:     noSamplesStatus,
		},
	})
	am.collectorNote.Style = widgets.PanelStateStyle
	am.act.restart = am.startActivityCollector
	am.procs = am.newProcTab(procProcesses)
	am.blk = am.newProcTab(procBlocking)
	am.locks = am.newProcTab(procLocks)
	am.prog = am.newProcTab(procProgress)
	// The gate is the cells' own Disabled and Reason, which buildTools latches.
	am.tools.Status = app.setStatus
	am.refreshTools = controls.ToolRow{
		NoOverflow: true,
		Status:     app.setStatus,
		Cells:      []controls.ToolCell{{ID: amRefreshID, Label: "Refresh", Action: am.refresh}},
	}
	am.bindRateChoice()
	am.buildTools()
	return am
}

// Title implements Panel. With several Activity Monitors open it is shortened
// and names its server, so their tabs can be told apart.
func (am *ActivityMonitor) Title() string {
	first := am.app.panels.FindIndex(isActivityMonitor)
	if first < 0 || am.app.panels.FindIndex(func(p layout.Panel) bool {
		return isActivityMonitor(p) && p != am.app.panels.PanelAt(first)
	}) < 0 {
		return "Activity Monitor"
	}
	return "ActMon — " + shortServerName(am.app.profileOf(am.conn.Opts), am.conn, listNameMax)
}

// ListPreview implements layout.ListPreviewer: the server in full, which the
// title may cut.
func (am *ActivityMonitor) ListPreview() string {
	return "Activity Monitor - " + cmp.Or(am.app.profileOf(am.conn.Opts), am.conn.Address())
}

func isActivityMonitor(p layout.Panel) bool {
	_, ok := p.(*ActivityMonitor)
	return ok
}

// SetActive implements Activatable.
func (am *ActivityMonitor) SetActive(v bool) {
	if am.active && !v {
		am.rateChoice.Invalidate()
	}
	am.active = v
	if am.group != nil {
		am.group.Focus(v)
	}
	am.syncLoading()
}

// Close releases the collector goroutine, the panel's connection and samples.
func (am *ActivityMonitor) Close() {
	am.SetActive(false)
	am.rateChoice.SetConfig(containers.ChoiceConfig[time.Duration]{})
	if am.group != nil {
		am.group.SetPages(nil)
		am.tabs = nil
	}
	f := &am.act
	if f.cancel != nil {
		f.cancel()
	}
	if f.runner != nil {
		f.runner.Stop()
		f.runner = nil
	}
	f.collecting = false
	for _, sc := range am.owned {
		if sc.IsEntra() {
			am.app.safego("closing an Entra monitoring connection", sc.Close)
		} else {
			sc.Close()
		}
	}
	am.owned = nil
	am.feedConn = nil
	am.waitDescs, am.waitDescsOf = nil, nil
	for _, pt := range am.procTabs() {
		pt.grid = nil
		pt.rows = procRows{}
		pt.sampleAt = time.Time{}
	}
	am.store.Reset()
	am.history = dashboard.HistoryView{}
	am.sample = dashboard.SampleView{}
	am.invalidateView()
	// The views are empty now, so drop it outright.
	am.tooltip = nil
	for i := range am.canvases {
		am.canvases[i].Invalidate()
		am.canvases[i].CancelMouseDrag()
	}
}

func (am *ActivityMonitor) detachEntra() {
	f := &am.act
	if f.cancel != nil {
		f.cancel()
		f.cancel = nil
	}
	if f.runner != nil {
		f.runner.Stop()
		f.runner = nil
	}
	f.collecting, f.restart, f.status = false, nil, entraRecoveryMessage
	am.connecting, am.feedConn = false, nil
	for _, sc := range am.owned {
		am.app.safego("closing a detached monitoring connection", sc.Close)
	}
	am.owned = nil
	for _, pt := range am.procTabs() {
		pt.busy = false
		pt.setStatus(entraRecoveryMessage)
	}
	am.buildTools()
	am.syncLoading()
}

// startCollector takes ownership of the connection and starts the feed.
// Called once from the connect callback; Retry restarts it on the same
// connection.
func (am *ActivityMonitor) startCollector(conn *db.ServerConn) {
	am.adopt(conn)
	am.feedConn = conn
	am.startActivityCollector()
	am.procTabsReady()
}

// startActivityCollector starts the History/Sample collector.
func (am *ActivityMonitor) startActivityCollector() {
	conn := am.feedConn
	if conn == nil || conn.Server == nil {
		return
	}
	startFeed(am, &am.act, conn.Server.Context(), "collecting server activity",
		func(onSample func(activity.Sample), onError func(error)) amRunner {
			return activity.NewCollector(conn.Server, onSample, onError)
		}, am.applySample)
}

// startFeed starts a new runner for f: build makes it, given callbacks that
// carry each sample to apply and each error to feedError on the UI goroutine.
// f's rate and Pause carry into it, and it runs on its own goroutine until ctx
// ends or it stops.
func startFeed[S any](am *ActivityMonitor, f *amFeed, ctx context.Context, what string,
	build func(onSample func(S), onError func(error)) amRunner, apply func(S)) {
	if f.cancel != nil {
		f.cancel()
	}
	if f.runner != nil {
		f.runner.Stop()
	}
	previous := f.done
	done := make(chan struct{})
	f.done = done
	ctx, cancel := context.WithCancel(ctx)
	f.cancel = cancel
	var r amRunner
	r = build(
		func(s S) {
			am.app.postAndWake(func() {
				if f.runner == r && am.app.panelHosted(am) {
					apply(s)
					am.layoutTools()
					am.syncLoading()
				}
			})
		},
		func(err error) {
			am.app.postAndWake(func() {
				if f.runner == r {
					am.feedError(f, err)
				}
			})
		})
	f.runner = r
	f.started, f.collecting, f.status = true, true, ""
	if f.paused {
		r.SetPaused(true)
	}

	am.buildTools() // the rate/Pause controls are gated on the feed's state

	rate := f.rate()
	// safegoRepair, not safego: f.collecting is cleared only by runFeed's
	// second half, which a panic skips; feedStopped is guarded on the runner.
	am.app.safegoRepair(what,
		func() { am.feedStopped(f, r) },
		func() {
			defer close(done)
			defer cancel()
			if previous != nil {
				// Even a superseded waiter must preserve predecessor ordering.
				<-previous
			}
			am.runFeed(f, r, ctx, rate)
		})
}

// runFeed runs r, then tells the panel it stopped. A cancelled context
// returns silently, and without this the toolbar would claim to collect with
// a dead Pause.
func (am *ActivityMonitor) runFeed(f *amFeed, r amRunner, ctx context.Context, rate time.Duration) {
	if ctx.Err() == nil {
		r.Run(ctx, rate)
	}
	am.app.postAndWake(func() { am.feedStopped(f, r) })
}

// feedStopped records that r's Run returned. Checks r is still f's runner,
// since Retry starts a new one.
func (am *ActivityMonitor) feedStopped(f *amFeed, r amRunner) {
	if !am.app.panelHosted(am) || f.runner != r {
		return
	}
	f.collecting = false
	if f.status == "" {
		f.status = collectionStoppedStatus
	}
	am.buildTools()
}

// feedError shows a failure in the header, keeping collected data: a failed
// tick on a busy server is ordinary, and the history explains it. No error
// stops the collector (every statistics view is readable by any role), which
// retries with backoff.
func (am *ActivityMonitor) feedError(f *amFeed, err error) {
	if !am.app.panelHosted(am) {
		return
	}
	if f.status == "" || f.status == noSamplesStatus {
		// The first of a row of failures: its row may cut it short.
		am.app.logStatus("Activity Monitor [%s]: %v", am.conn.Label(), err)
	}
	f.status = errorLine(err.Error())
	am.syncLoading()
}

// restartCollector restarts the stopped collector. The connection is still
// open, so a cancelled run doesn't cost the panel.
func (am *ActivityMonitor) restartCollector() {
	f := am.feed()
	if f.collecting || f.restart == nil {
		return
	}
	f.status = ""
	f.restart()
}

// applySample stores a tick and rebuilds both dashboards. UI goroutine, via
// postAndWake.
func (am *ActivityMonitor) applySample(s activity.Sample) {
	if !am.app.panelHosted(am) || am.conn.IsEntra() && !am.conn.EntraActive() {
		return
	}
	am.store.Append(s)
	am.act.setSampleTime(s.At)
	am.act.status = ""
	am.rebuild()
	am.autoRefresh()
}

// rebuild refreshes both dashboards' view models.
func (am *ActivityMonitor) rebuild() {
	am.history = am.buildHistoryView()
	am.sample = am.buildSampleView()
	am.invalidateView()
}

// invalidateView marks the canvas stale so the next draw re-renders.
//
// A pinned tooltip is left alone: refreshTooltip moves it on the next draw once
// the hit map is rebuilt. Clearing it here would dismiss a pin on every tick.
func (am *ActivityMonitor) invalidateView() {
	am.viewGen++
}

// adopt records a connection this panel opened, for Close to release.
func (am *ActivityMonitor) adopt(sc *db.ServerConn) {
	am.owned = append(am.owned, sc)
}

// SetBounds lays out the shared heading, tab/tool rows and active content.
func (am *ActivityMonitor) SetBounds(x, y, w, h int) {
	am.rect = core.Rect{X: x, Y: y, W: w, H: h}
	r := am.tabBar().Rects()
	am.tabRect, am.toolRect = r.Tabs, r.Tools
	am.buildTools()
}

// canvasSizeFor is tab's canvas: its fixed height, and its width or the
// viewport's, whichever is wider — a wider viewport widens the time series
// rather than leaving a margin. A grid tab has none, so its scroll keys
// return false.
func (am *ActivityMonitor) canvasSizeFor(tab amTab, view core.Rect) (int, int) {
	switch tab {
	case amTabHistory:
		return max(dashboard.HistoryCanvasW, view.W), dashboard.HistoryCanvasH - historyHeaderCut
	case amTabSample:
		return max(dashboard.SampleCanvasW, view.W), dashboard.SampleCanvasH - sampleHeaderCut
	}
	return 0, 0
}

// viewport is the active tab's retained scroll model.
func (am *ActivityMonitor) viewport() *core.Viewport { return am.canvas().Viewport() }

// visibleTabs is this connection's tab bar, in order. Per-tab arrays stay
// indexed by amTab.
func (am *ActivityMonitor) visibleTabs() []amTab { return amAllTabs }

// setTab switches tabs and rebuilds the toolbar. An unoffered tab is refused.
func (am *ActivityMonitor) setTab(t amTab) {
	if t == am.tab || !slices.Contains(am.visibleTabs(), t) {
		return
	}
	am.tab = t
	am.rateChoice.Invalidate()
	am.tooltip = nil
	// The new page takes the content area; the tools follow the tab.
	am.SetBounds(am.rect.X, am.rect.Y, am.rect.W, am.rect.H)
	if pt := am.procTab(); pt != nil {
		pt.activate()
	}
}

// feed selects the active dashboard's collector: the one feed, until a tab
// with its own joins.
func (am *ActivityMonitor) feed() *amFeed { return &am.act }

// setRate selects the active feed's interval by index and reports whether it
// changed.
func (am *ActivityMonitor) setRate(i int) bool {
	if !am.feed().setRate(i) {
		return false
	}
	am.buildTools()
	return true
}

// setPaused pauses or resumes the active tab's feed.
func (am *ActivityMonitor) setPaused(v bool) {
	am.feed().setPaused(v)
	am.buildTools()
}

// showActivityMonitor runs Tools > Activity Monitor and the toolbar's 📈 button
// on whichever server the selected Object Explorer node belongs to, falling
// back to the first connection.
func (a *App) showActivityMonitor() {
	if sc := a.connOrFirst(); sc != nil {
		a.showActivityMonitorFor(sc)
	}
}

// activityMonitorEnabled gates Tools > Activity Monitor and the toolbar
// button: a connection to watch. No permission gate — every statistics view
// is readable by any role (docs/decisions.md § Activity collection).
func (a *App) activityMonitorEnabled() bool { return isConnected(a.activeServerConn()) }

// showActivityMonitorFor opens Activity Monitor for a known connection — the
// shared entry point for the Tools menu/toolbar and the Object Explorer server
// node's context menu. Reopening raises the existing panel for that connection
// rather than starting duplicate collectors.
func (a *App) showActivityMonitorFor(sc *db.ServerConn) {
	if !a.requireConn(sc) {
		return
	}
	idx := a.panels.FindIndex(func(p layout.Panel) bool {
		am, ok := p.(*ActivityMonitor)
		return ok && am.conn == sc
	})
	if idx < 0 {
		am := NewActivityMonitor(a, sc)
		idx = a.panels.AddPanel(am)
		// After AddPanel: the connect callback checks panelHosted, which is
		// only true once the panel is in a.panels.
		a.connectForActivityMonitor(am, sc)
	}
	a.panels.SetActiveIndex(idx)
	a.focusPanels()
}
