package tui

import (
	"slices"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/widgets"
)

// topology_filter.go is the panel's filter: the field "/" opens over the footer
// row, which filters as it is typed, and what a filter matches.

const (
	topologyFilterWidth    = 48
	topologyFilterMinWidth = 8
	topologyFilterHint     = "Enter apply · Esc cancel"
)

// topologyFilterPane is the filter field while it is open.
type topologyFilterPane struct {
	*widgets.InputField
	d *TopologyDashboard
}

func (p topologyFilterPane) Bounds() core.Rect {
	if !p.d.filterEditing {
		return core.Rect{}
	}
	return p.InputField.Bounds()
}

func (d *TopologyDashboard) openFilter() {
	d.filterBefore = d.filterText
	d.filter.SetValue(d.filterText)
	d.filterEditing = true
	d.placeFilter()
	d.panes.Select(topologyFilterZone)
	d.filter.Focus(true) // the key that opened it came to this panel
}

// closeFilter gives the keyboard back to the view on screen.
func (d *TopologyDashboard) closeFilter() {
	d.filterEditing = false
	d.panes.Sync()
}

// setFilter shows the rows and cards value matches.
func (d *TopologyDashboard) setFilter(value string) {
	d.filterText = value
	d.refreshTopologyRows()
}

func (d *TopologyDashboard) handleFilterKey(ev *tcell.EventKey) {
	switch ev.Key() {
	case tcell.KeyEscape:
		d.closeFilter()
		d.setFilter(d.filterBefore)
	case tcell.KeyEnter:
		d.closeFilter()
	default:
		d.filter.HandleKey(ev)
	}
}

// placeFilter puts the field on the footer row, leaving room for its hint
// where it can.
func (d *TopologyDashboard) placeFilter() {
	placeFooterFilter(d.filter, d.bounds)
}

func (d *TopologyDashboard) drawFilter(s tcell.Screen) {
	drawFooterFilter(s, d.filter, d.bounds, theme.StyleStatusBar())
}

// placeFooterFilter puts a filter field on area's last row, leaving room for
// its hint where it can (Topology, Activity Monitor's session tabs).
func placeFooterFilter(f *widgets.InputField, area core.Rect) {
	f.SetBounds(area.X+1, area.Bottom()-1)
	chrome := f.Bounds().W - f.Width()
	f.SetWidth(max(topologyFilterMinWidth, min(topologyFilterWidth, area.W-2-chrome-core.DisplayWidth(topologyFilterHint)-2)))
}

// drawFooterFilter draws a field placeFooterFilter placed, and its hint, on
// ground.
func drawFooterFilter(s tcell.Screen, f *widgets.InputField, area core.Rect, ground tcell.Style) {
	row := core.Rect{X: area.X, Y: area.Bottom() - 1, W: area.W, H: 1}
	clipped := core.NewClipScreen(s)
	clipped.SetClip(row)
	core.FillRect(clipped, row, ' ', ground)
	f.SetToolbarGround(ground)
	f.Draw(clipped)
	x := f.Bounds().Right() + 2
	core.DrawTextClipped(clipped, x, row.Y, max(0, row.Right()-1-x), ground, topologyFilterHint)
}

// topologyFilterFields are the fields a filter's term may name.
var topologyFilterFields = []string{"server", "role", "type", "status"}

// topologyRowMatchesFilter reports whether row matches every term of filter:
// field:value, or anything else, "host:port" included, which is a server's.
func topologyRowMatchesFilter(row topologyDisplayRow, filter string) bool {
	for _, term := range strings.Fields(strings.ToLower(strings.TrimSpace(filter))) {
		field, value, tagged := strings.Cut(term, ":")
		if !tagged || !slices.Contains(topologyFilterFields, field) {
			field, value = "server", term
		}
		match := false
		switch field {
		case "server":
			match = strings.Contains(strings.ToLower(row.label+" "+row.fromLabel+" "+row.toLabel), value)
			for _, candidate := range row.candidateLabels {
				match = match || strings.Contains(strings.ToLower(candidate), value)
			}
			if row.node != nil {
				match = match || strings.Contains(strings.ToLower(row.node.RouteText()+" "+row.node.ID), value)
			}
		case "role":
			match = strings.Contains(strings.ToLower(row.fromRole+" "+row.toRole), value)
		case "type":
			match = strings.Contains(strings.ToLower(row.kind), value)
			if row.relationship != nil {
				match = match || strings.Contains(strings.ToLower(string(row.relationship.Kind)), value)
			}
		case "status":
			match = strings.Contains(strings.ToLower(row.status), value)
		}
		if !match {
			return false
		}
	}
	return true
}
