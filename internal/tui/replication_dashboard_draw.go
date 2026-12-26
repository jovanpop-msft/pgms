package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/tui/dashboard"
	"github.com/radix29/tuikit/containers"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
)

// replication_dashboard_draw.go is the Replication Dashboard's layout,
// drawing and input (gossms's ag_dashboard_draw.go and the input half of
// ag_dashboard.go): the shared monitor header, a summary and a note line,
// three titled grids, a key hint row.

// rdHeaderRows is the monitor header (connection, refresh time), the
// summary line and the note line.
const rdHeaderRows = 3

// rdGridChrome is a DataGrid's non-data lines (header, separator, status
// bar); rdMinGrid the least a shown grid gets, one data row.
const (
	rdGridChrome = 3
	rdMinGrid    = rdGridChrome + 1
)

// initRegions composes the panel (gossms's AGDashboard.initRegions): the
// header, the sections stacked at the heights SetBounds gave them, the hint
// row. A section too short for a row of data is hidden (TitleMinRows), so it is
// no focus stop.
func (d *ReplicationDashboard) initRegions() {
	stops := make([]containers.ReportStop[int], rdSectionCount)
	for i, sec := range d.sections {
		sec.node = &containers.ReportNode{Child: sec.grid, TitleMinRows: rdMinGrid + 1,
			Title: func() string { return sec.title }}
		stops[i] = containers.ReportStop[int]{ID: i, Node: sec.node}
	}
	// The last section takes what is left; each one above it, its height and
	// its bar.
	sections := d.sections[rdSectionCount-1].node
	for i := rdSectionCount - 2; i >= 0; i-- {
		sections = &containers.ReportNode{First: d.sections[i].node, Second: sections,
			Measure: func(int) int {
				if d.heights[i] == 0 {
					return 0
				}
				return d.heights[i] + 1
			}}
	}
	d.regions = containers.NewReportRegions(&containers.ReportNode{Rows: rdHeaderRows,
		First: &containers.ReportNode{Paint: func(s tcell.Screen, _ core.Rect) { d.drawHeader(s) }},
		Second: &containers.ReportNode{Rows: 1, FromEnd: true,
			First: sections, Second: &containers.ReportNode{Paint: d.drawHint}},
	}, stops...)
	d.regions.FocusOnWheel = true
	d.regions.ForwardHeldWheel = true
	d.regions.BeforeKey = d.handleDashboardKey
	d.regions.Wrap = d.app.explorerHidden
}

// SetBounds splits header, the three sections and the hint. Each section
// is sized to its rows when all fit (few, as gossms's replica grid); when
// not, a section wanting less than an even share gets its want and the
// others share the rest. Too short for every section, the later ones get
// none.
func (d *ReplicationDashboard) SetBounds(x, y, w, h int) {
	wants := make([]int, rdSectionCount)
	for i, sec := range d.sections {
		wants[i] = max(len(sec.rows)+rdGridChrome, rdMinGrid)
	}
	d.heights = rdSplit(h-rdHeaderRows-1, wants) // less the hint row
	d.regions.SetBounds(x, y, w, h)
	d.rect = d.regions.Bounds()
}

// rdSplit divides avail lines (each shown section also spending one on its
// bar) among sections wanting wants lines of grid, as SetBounds says.
func rdSplit(avail int, wants []int) []int {
	n := len(wants)
	heights := make([]int, n)
	// How many sections fit at all, each at its least.
	shown := min(n, max(0, avail/(1+rdMinGrid)))
	if shown == 0 {
		return heights
	}
	room := avail - shown // less the bars
	total := 0
	for _, w := range wants[:shown] {
		total += w
	}
	if total <= room {
		copy(heights, wants[:shown])
		heights[shown-1] += room - total
		return heights
	}
	// Water-filling: a section wanting no more than an even share of what
	// is left gets its want; the rest share evenly, the last taking the
	// remainder.
	pending := make([]int, shown)
	for i := range pending {
		pending[i] = i
	}
	for fixed := true; fixed; {
		fixed = false
		share := room / len(pending)
		for k, i := range pending {
			if wants[i] <= share {
				heights[i], room = wants[i], room-wants[i]
				pending = slices.Delete(pending, k, k+1)
				fixed = true
				break
			}
		}
	}
	share := room / len(pending)
	for _, i := range pending {
		heights[i] = share
	}
	heights[pending[len(pending)-1]] += room - share*len(pending)
	return heights
}

func (d *ReplicationDashboard) Draw(s tcell.Screen) {
	d.DrawContent(s)
	d.DrawOverlay(s)
}

func (d *ReplicationDashboard) DrawContent(s tcell.Screen) {
	core.FillRect(s, d.rect, ' ', theme.StylePanel())
	d.regions.DrawContent(s)
}

// DrawOverlay draws the popups after every grid, so a "Show Value" popup isn't
// painted over by the next section bar.
func (d *ReplicationDashboard) DrawOverlay(s tcell.Screen) { d.regions.DrawOverlay(s) }

// drawHeader is the Activity Monitor's connection header (gossms 597bb9f
// shares it with Replication Monitor), then the summary and the note.
func (d *ReplicationDashboard) drawHeader(s tcell.Screen) {
	h := connectionHeader(d.app, d.conn)
	h.SampleAt, h.Paused = d.snap.at, d.paused.Load()
	dashboard.DrawMonitorHeader(s, core.Rect{X: d.rect.X, Y: d.rect.Y, W: d.rect.W, H: 1}, h)

	pal := theme.Active()
	base := theme.StylePanel()
	w := d.rect.W - 2
	if w <= 0 {
		return
	}
	left, top := d.rect.X+1, d.rect.Y+1
	summary := "Reading..."
	if d.snap.ok() {
		summary = rdRoleSummary(d.snap)
	}
	// The summary stops short of the rate at its right end rather than
	// running under it.
	state := d.refreshState()
	sw := w
	if state != "" {
		sw = max(0, w-core.DisplayWidth(state)-3)
	}
	core.DrawTextClipped(s, left, top, sw, base.Bold(true), summary)
	core.DrawTextRight(s, left, top, w, base.Foreground(pal.TextDim), state)
	style := base.Foreground(pal.TextDim)
	if d.err != nil {
		style = base.Foreground(pal.Error)
	}
	core.DrawTextClipped(s, left, top+1, w, style, d.note())
}

// refreshState is the summary line's right end: the reading's age, once
// stale enough to matter (the header has its time, the hint the rate).
func (d *ReplicationDashboard) refreshState() string {
	if d.paused.Load() || !d.snap.ok() {
		return ""
	}
	if age := time.Since(d.snap.at); age > 2*d.rate() {
		return fmt.Sprintf("(%ds old)", int(age.Seconds()))
	}
	return ""
}

// note is the header's third line: the last refresh error, else what the
// server withheld, else what Enter does.
func (d *ReplicationDashboard) note() string {
	switch {
	case d.err != nil && d.snap.ok():
		return "Last refresh failed, showing the previous reading: " + errorLine(displayError(d.err).Error())
	case d.err != nil:
		return errorLine(displayError(d.err).Error())
	case !d.snap.ok():
		return ""
	case rdDetailsHidden(d.snap):
		return "The server shows WAL sender and receiver details only to roles with pg_read_all_stats."
	case d.snap.receiver == nil && len(d.snap.senders) == 0 && len(d.snap.slots) == 0 && len(d.snap.subs) == 0:
		return "Nothing replicates from or to this server: no WAL sender, slot or subscription."
	}
	return "Enter on a sender or a subscription goes to its slot; on a slot, to the sender using it."
}

func (d *ReplicationDashboard) drawHint(s tcell.Screen, r core.Rect) {
	if r.H <= 0 || r.W <= 2 {
		return
	}
	resume := "P Pause"
	if d.paused.Load() {
		resume = "P Resume"
	}
	hint := strings.Join([]string{"F5 Refresh", resume, "+/- Rate: " + rdRateLabels[d.rateIdx.Load()], "Enter Go to slot/sender", "Tab Switch grid", "Ctrl+C Copy"}, "   ")
	style := theme.StyleMenuBar()
	bar := controls.HeaderBar{Left: hint, Style: style, LeftStyle: style.Foreground(theme.Active().TextDim)}
	bar.SetBounds(r.X, r.Y, r.W, r.H)
	bar.Draw(s)
}

// -- input ---------------------------------------------------------------------

func rdGridHasDataSpace(r core.Rect) bool { return r.W > 0 && r.H > rdGridChrome }

// FocusEntry implements core.FocusEntrant: it lands focus on the first shown
// section (Tab from Object Explorer), or the last when reverse (Shift+Tab).
func (d *ReplicationDashboard) FocusEntry(reverse bool) { d.regions.FocusEntry(reverse) }

// CancelMouseDrag implements core.DragCanceller.
func (d *ReplicationDashboard) CancelMouseDrag() { d.regions.CancelMouseDrag() }

// OverlayActive implements layout.OverlayPanel.
func (d *ReplicationDashboard) OverlayActive() bool { return d.regions.OverlayActive() }

// overlayRouted hands an event's outcome back, installing a deferred
// reading once its overlay and grid gesture have finished.
func (d *ReplicationDashboard) overlayRouted(handled bool) bool {
	if d.deferred != nil && !d.regions.InteractionBusy() {
		r := d.deferred
		d.apply(r.snap, r.err)
	}
	return handled
}

// HandleKey offers an open popup the key, then the panel's own keys
// (handleDashboardKey), then the focused grid and Tab, returning the answer so
// app accelerators aren't swallowed.
func (d *ReplicationDashboard) HandleKey(ev *tcell.EventKey) bool {
	return d.overlayRouted(d.regions.HandleKey(ev))
}

// handleDashboardKey is the panel's own keys, ahead of the grids'.
func (d *ReplicationDashboard) handleDashboardKey(ev *tcell.EventKey) bool {
	switch ev.Key() {
	case tcell.KeyF5:
		d.forceRefresh()
		return true
	case tcell.KeyEnter:
		return d.drill()
	case tcell.KeyRune:
		if ev.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) != 0 {
			return false
		}
		switch core.EvRune(ev) {
		case 'p', 'P':
			d.paused.Store(!d.paused.Load())
			return true
		case '+', '=':
			// Faster: a shorter interval, earlier in the list.
			return d.setRate(int(d.rateIdx.Load()) - 1)
		case '-', '_':
			return d.setRate(int(d.rateIdx.Load()) + 1)
		}
	}
	return false
}

// HandleMouse routes a press to the grid under it and moves focus with it,
// so wheel and keys act on the same grid; the rest of the gesture follows
// the press (ReportRegions).
func (d *ReplicationDashboard) HandleMouse(ev *tcell.EventMouse) bool {
	handled := d.regions.HandleMouse(ev)
	if ev.Buttons() == tcell.ButtonNone {
		handled = false
	}
	return d.overlayRouted(handled)
}

// FocusedClipboardTarget implements core.ClipboardHost: the grid with the
// keyboard, nil when none has room.
func (d *ReplicationDashboard) FocusedClipboardTarget() core.ClipboardTarget {
	return d.regions.FocusedClipboardTarget()
}

// -- drill-down ----------------------------------------------------------------

// drill is Enter: from a sender or a subscription to its slot, from a slot
// to the sender (its active PID) using it. False when the panel is too short
// to show the focused row (gossms 8a9690e) or the row has nothing to go to, so
// the grid gets the key; a target that is not listed says why on the status bar.
func (d *ReplicationDashboard) drill() bool {
	sec := d.sections[d.regions.Selected()]
	if !rdGridHasDataSpace(sec.node.Bounds()) || !d.snap.ok() {
		return false
	}
	row := sec.grid.SelectedRow()
	if row < 0 {
		return false
	}
	switch d.regions.Selected() {
	case rdSenders:
		if row >= len(d.snap.senders) || d.snap.senders[row].SlotName == "" {
			return false
		}
		return d.goToSlot(d.snap.senders[row].SlotName, "")
	case rdSubscriptions:
		if row >= len(d.snap.subs) {
			return false
		}
		sub := d.snap.subs[row].sub
		if sub == nil || sub.SlotName == "" {
			return false
		}
		return d.goToSlot(sub.SlotName, "on its publisher")
	case rdSlots:
		if row >= len(d.snap.slots) || d.snap.slots[row].ActivePID == 0 {
			return false
		}
		pid := d.snap.slots[row].ActivePID
		for i, w := range d.snap.senders {
			if w.PID == pid {
				d.goTo(rdSenders, i)
				return true
			}
		}
		// A temporary slot's creating session, not a WAL sender.
		d.app.setStatus(fmt.Sprintf("Slot %s is used by process %d, which is not a WAL sender", d.snap.slots[row].Name, pid))
		return true
	}
	return false
}

// goToSlot focuses the slots grid on name; absent, the status bar says so,
// where elsewhere names where it might be instead.
func (d *ReplicationDashboard) goToSlot(name, elsewhere string) bool {
	for i, s := range d.snap.slots {
		if s.Name == name {
			d.goTo(rdSlots, i)
			return true
		}
	}
	msg := "Slot " + name + " is not on this server"
	if elsewhere != "" {
		msg += " — it is " + elsewhere
	}
	d.app.setStatus(msg)
	return true
}

// goTo focuses section sec on row, when the section has room to show it.
func (d *ReplicationDashboard) goTo(sec, row int) {
	if !rdGridHasDataSpace(d.sections[sec].node.Bounds()) {
		d.app.setStatus("Enlarge the panel to show " + strings.ToLower(d.sections[sec].title))
		return
	}
	d.regions.Select(sec)
	d.sections[sec].grid.SetSelectedRow(row)
}
