package tui

import (
	"slices"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/tui/dashboard"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/widgets"
)

// Draw renders the shared heading, controls and active tab.
func (am *ActivityMonitor) Draw(s tcell.Screen) {
	am.DrawContent(s)
	am.DrawOverlay(s)
}

// DrawContent is Draw without the overlays (layout.LayeredPanel): the
// group's header, strip, tool row and the showing page.
func (am *ActivityMonitor) DrawContent(s tcell.Screen) {
	if am.tab.canvasTab() {
		// Before the group lays the row out: the refreshed cells have no rect.
		if err := am.rateChoice.RefreshInline(); err != nil {
			am.app.setStatus(err.Error())
		}
	}
	am.tabBar().DrawContent(s)
}

// DrawOverlay draws a grid tab's popups (layout.LayeredPanel).
func (am *ActivityMonitor) DrawOverlay(s tcell.Screen) {
	am.group.DrawOverlay(s)
}

// tabBar binds the offered pages, the current header data and the collector
// actions to the panel's one TabGroup (gossms e87fac0), building it on first
// use; drawing and input share it, so clicks land where they look. Its
// indices are positions in visibleTabs, not amTab values.
func (am *ActivityMonitor) tabBar() *controls.TabGroup {
	tabs := am.visibleTabs()
	if am.group == nil {
		am.group = controls.NewTabGroupWithPages(nil, func(i int) { am.setTab(am.tabs[i]) })
		am.group.OnFocus = func() { am.group.FocusContent(true) }
	}
	if !slices.Equal(am.tabs, tabs) {
		pages := make([]controls.TabPage, len(tabs))
		for i, tab := range tabs {
			var content controls.TabContent
			if pt := am.procTabFor(tab); pt != nil {
				content = pt
			} else {
				content = am.canvasFor(tab)
			}
			pages[i] = controls.TabPage{Label: amTabLabels[tab], Content: content}
		}
		am.tabs = tabs
		am.group.SetPages(pages)
	}
	b := am.group
	b.SetActiveIndex(slices.Index(tabs, am.tab))
	b.Navigation = controls.TabNavigation{Cycling: true, ConsumeBoundary: true}
	// The title row, then a blank strip row in the section colour above the
	// tabs, kept whatever the height.
	b.Layout = controls.TabGroupLayout{HeaderRows: 2, KeepHeader: true}
	b.ActiveSummary = false
	// The dashboard section bars' colours, so the dividing strips read as
	// one system.
	b.BarStyle = theme.StyleChartSectionText()
	b.Tools, b.ToolsPrefix, b.Menu = &am.tools, am.toolPrefix, am.app.contextMenu
	// Collector messages beside the controls, whole or not at all; a failure has
	// the strip row too (gossms), whatever its length: charts that stopped must
	// not look live. A grid tab's status is its grid's status bar. The heading
	// carries the refresh time.
	b.ToolsText, b.ReserveToolsText, b.HeaderNote = "", false, nil
	if am.tab.canvasTab() {
		text := am.feed().status
		b.ToolsText = text
		if text == noSamplesStatus {
			text = ""
		}
		am.collectorNote.State = widgets.StateFrame{Text: text, Severity: widgets.StateError}
		b.HeaderNote = &am.collectorNote
	}
	h := am.header()
	refresh := h.SampleTime != "" || !h.SampleAt.IsZero()
	if am.initialLoading() {
		h.SampleTime = "Refreshing" + widgets.SpinnerDots3.Frame(time.Since(am.loadingAt))
	}
	b.Header = dashboard.MonitorHeader(h)
	b.Header.Title, b.Header.Active = true, am.active
	if refresh {
		b.Header.ActionLabel = refreshButtonLabel
		b.Header.ActionDisabled = am.refreshTools.Cells[0].Disabled
		b.Header.OnAction = func() { am.refreshTools.RunCell(0) }
	}
	b.SetBounds(am.rect.X, am.rect.Y, am.rect.W, am.rect.H)
	b.Focus(am.active)
	// Tab cycles whole pages; there is no separate strip focus stop.
	b.FocusContent(true)
	return b
}
