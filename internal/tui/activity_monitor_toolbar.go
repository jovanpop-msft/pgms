package tui

import (
	"slices"
	"time"

	"github.com/radix29/pgms/internal/tui/dashboard"
	"github.com/radix29/tuikit/containers"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/widgets"
)

// buildTools rebuilds the shared Refresh and the active tab's controls: on a
// dashboard the rate selector and Pause (Retry once the collector stopped),
// on a process tab its switches.
func (am *ActivityMonitor) buildTools() {
	am.tools.Cells = am.tools.Cells[:0]
	refresh := &am.refreshTools.Cells[0]
	refresh.Disabled, refresh.Reason = am.connecting, ""
	if pt := am.procTab(); pt != nil {
		am.buildProcTools(pt)
		return
	}
	f := am.feed()
	am.toolPrefix = "Refresh rate:"
	if !am.connecting && !f.collecting && am.feedConn == nil {
		refresh.Disabled = true
		refresh.Reason = "Not connected"
	}
	if err := am.rateChoice.AppendInline(&am.tools); err != nil {
		am.app.setStatus(err.Error())
	}
	if f.stopped() {
		// A stopped collector leaves nothing to pause; Retry is the one
		// control that can act. The distinct IDs keep an open More menu's
		// Pause from running Retry's slot, or the reverse (gossms 431b8cf).
		am.tools.Cells = append(am.tools.Cells, controls.ToolCell{ID: "retry", Label: "Retry", Action: am.restartCollector})
	} else {
		label := "Pause"
		if f.paused {
			label = "Continue"
		}
		am.tools.Cells = append(am.tools.Cells, controls.ToolCell{
			ID: "pause", Label: label, Action: func() { am.setPaused(!f.paused) },
		})
	}
	am.layoutTools()
	am.syncLoading()
}

// bindRateChoice binds the toolbar's rate cells to the active feed's accepted
// rate (gossms 20534d0): the cells act on a rate, not a position, and only
// while the tab and panel they were drawn for keep the feed (setTab and
// SetActive retire them; the next draw offers fresh ones).
func (am *ActivityMonitor) bindRateChoice() {
	am.rateChoice.SetConfig(containers.ChoiceConfig[time.Duration]{
		Values:  func() []time.Duration { return am.feed().rates },
		Current: func() (time.Duration, bool) { return am.feed().rate(), true },
		Label: func(rate time.Duration) string {
			f := am.feed()
			return f.rateLabels[slices.Index(f.rates, rate)]
		},
		Enabled: func(time.Duration) bool { return am.rateEnabled() },
		Choose:  func(rate time.Duration) { am.setRate(slices.Index(am.feed().rates, rate)) },
		Context: func() any { return am.feed() },
	})
}

// rateEnabled reports whether the active feed's rate may change: the toolbar's
// rate cells and the +/- keys share it.
func (am *ActivityMonitor) rateEnabled() bool { return !am.feed().stopped() }

// buildProcTools is a process tab's row: its switches, each re-reading, so
// they wait for an in-flight read as Refresh does.
func (am *ActivityMonitor) buildProcTools(pt *amProcTab) {
	refresh := &am.refreshTools.Cells[0]
	am.toolPrefix = ""
	refresh.Disabled = refresh.Disabled || pt.busy
	if !am.connecting && am.feedConn == nil {
		refresh.Disabled = true
		refresh.Reason = "Not connected"
	}
	for i := range pt.options {
		am.tools.Cells = append(am.tools.Cells, controls.ToolCell{
			ID: pt.optionID(i),
			// The check box alone shows the state; Selected is the rate
			// radio's look.
			Label:    pt.optionLabel(i),
			Disabled: pt.busy,
			Action:   func() { pt.toggleOption(i) },
		})
	}
	am.layoutTools()
	am.syncLoading()
}

// layoutTools assigns control rects, collapsing what doesn't fit into "More
// ▾", and places the title bar's refresh button.
func (am *ActivityMonitor) layoutTools() {
	bar := am.tabBar()
	bar.LayoutTools()
	am.refreshRect = bar.Header.ActionRect()
	am.refreshTools.Cells[0].Rect = am.refreshRect
}

// refresh is the title bar's ⟳, R and F5: a tick now, or a stopped collector
// restarted.
func (am *ActivityMonitor) refresh() {
	if pt := am.procTab(); pt != nil {
		pt.refresh()
	} else if f := am.feed(); f.collecting && f.runner != nil {
		f.runner.Trigger()
	} else {
		am.restartCollector()
	}
}

// initialLoading reports a collector running with no sample yet, which the
// title animates.
func (am *ActivityMonitor) initialLoading() bool {
	if pt := am.procTab(); pt != nil {
		return pt.busy && pt.sampleAt.IsZero()
	}
	f := am.feed()
	return f.collecting && f.sampleAt.IsZero() && f.status == ""
}

// syncLoading runs a redraw clock while the first load shows; data and
// failures already wake the UI.
func (am *ActivityMonitor) syncLoading() {
	loading := am.active && am.initialLoading()
	if loading == (am.loadingDone != nil) {
		return
	}
	if am.loadingDone != nil {
		close(am.loadingDone)
		am.loadingDone = nil
		return
	}
	am.loadingDone, am.loadingAt = make(chan struct{}), time.Now()
	am.app.animateUntil("loading activity monitor", widgets.SpinnerDots3.Interval(), am.loadingDone)
}

// collectionStatus is the shown feed's message, "Stale" ahead of a failure that
// leaves an earlier sample on the screen.
func (am *ActivityMonitor) collectionStatus() string {
	f := am.feed()
	if f.status == "" || f.sampleAt.IsZero() {
		return f.status
	}
	return "Stale: " + f.status
}

// header is both dashboards' identification strip, from the connection and
// collector state.
func (am *ActivityMonitor) header() dashboard.Header {
	f := am.feed()
	h := connectionHeader(am.app, am.conn)
	h.SampleTime, h.SampleAt, h.Status, h.Paused = f.sampleTime, f.sampleAt, f.status, f.paused
	if pt := am.procTab(); pt != nil {
		h.SampleTime, h.SampleAt, h.Status, h.Paused = "", pt.sampleAt, "", false
	}
	return h
}
