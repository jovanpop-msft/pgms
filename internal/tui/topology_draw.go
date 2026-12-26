package tui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/topology"
	"github.com/radix29/pgms/internal/tui/topoview"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/layout"
	"github.com/radix29/tuikit/theme"
)

// topology_draw.go is the panel around its views: title, tabs, summary, status and footer.

func (d *TopologyDashboard) Draw(s tcell.Screen) { d.DrawContent(s); d.DrawOverlay(s) }

func (d *TopologyDashboard) DrawContent(s tcell.Screen) {
	if d.bounds.W <= 0 || d.bounds.H <= 0 {
		return
	}
	d.panes.Sync() // a view switched since the last event takes the focus
	core.FillRect(s, d.bounds, ' ', theme.StylePanel())
	var title, help string
	if d.modeSelect {
		title, help = "Choose registered connections", "Space toggle · A all connected sessions · Enter collect · Ctrl+W close dashboard"
	} else {
		title = "Replication Topology"
		if d.collecting {
			title += "  ·  collecting…"
		} else if d.stale {
			title += "  ·  STALE SAMPLE"
		} else if d.err != nil {
			title += "  ·  COLLECTION FAILED: " + errorLine(d.err.Error())
		}
		help = "Ctrl+W close · ↑↓ select · PgUp/Dn/Home/End · wheel/bar drag · M max · [ ] details · F5 · S subset · V view"
		if d.view == topologyGraphView {
			help = "O Overview · P Physical · L Logical · F Focus · H orientation · A auto · Tab select · D details · arrows scroll · F5 refresh · V ledger · Ctrl+W close"
		}
	}
	layout.DrawTitleBar(s, d.bounds, title, d.panes.Focused(), "")
	if d.modeSelect {
		core.DrawTextClipped(s, d.bounds.X+1, d.bounds.Y+1, max(0, d.bounds.W-2), theme.StyleStatusBar(), help)
		d.grid.Draw(s)
		return
	}
	tabs := d.topologyTabs()
	tabs.Draw(s)
	core.DrawTextClipped(s, d.bounds.X+1, d.bounds.Y+2, max(0, d.bounds.W-2), theme.StyleMenuDim(), d.topologySummary())
	if d.view == topologyGraphView {
		status := strings.ToUpper(string(d.semanticView))
		if d.graphLayout != nil {
			if d.graphLayout.simplified {
				status += " · SIMPLIFIED [V ledger]"
			}
			status += fmt.Sprintf(" · %d cards · %d links", len(d.graphLayout.tiles), len(d.graphLayout.edges))
			unrouted := 0
			for _, edge := range d.graphLayout.edges {
				if len(edge.Path) < 2 {
					unrouted++
				}
			}
			if unrouted > 0 {
				status += fmt.Sprintf(" · %d ledger-only [V]", unrouted)
			}
		}
		if d.semanticView == topoview.Physical {
			status += " · " + strings.ToUpper(string(d.semanticActual)) + " (" + strings.ToUpper(string(d.semanticOrientation)) + ")"
		}
		if tile := d.graphTileByKey(d.graphSelected); tile != nil {
			status += " · selected " + tile.item.row.label
		}
		status += fmt.Sprintf(" · offset %d,%d", d.graphViewport.X, d.graphViewport.Y)
		core.DrawTextClipped(s, d.bounds.X+1, d.bounds.Y+3, d.bounds.W-2, theme.StyleTitleActive(), status)
	}
	switch d.shownZone() {
	case topologyGridZone:
		d.grid.Draw(s)
	default:
		d.drawTopologyGraph(s)
	}
	if d.graphDetail.H > 0 {
		core.DrawBox(s, d.graphDetail, theme.StylePanel())
		d.drawTopologyDetails(s, d.graphDetail)
	}
	if d.filterEditing {
		d.drawFilter(s)
		return
	}
	core.DrawTextClipped(s, d.bounds.X+1, d.bounds.Bottom()-1, max(0, d.bounds.W-2), theme.StyleStatusBar(), help)
}

// DrawOverlay draws the grid's hover preview of a clipped value, and a popup
// were one open (layout.LayeredPanel).
func (d *TopologyDashboard) DrawOverlay(s tcell.Screen) { d.panes.DrawOverlay(s) }

func (d *TopologyDashboard) topologyTabs() *controls.TabBar {
	bar := &controls.TabBar{Labels: []string{"Topology", "Observations", "Diagnostics"}, Active: int(d.view), Inset: 1}
	bar.SetBounds(d.bounds.X, d.bounds.Y+1, d.bounds.W)
	bar.OnSelect = func(i int) { d.setView(topologyView(i)) }
	return bar
}

func (d *TopologyDashboard) topologySummary() string {
	if !d.hasSnapshot {
		if d.collecting {
			return fmt.Sprintf("%d registered · %d connected · %d selected · collecting…", len(d.registrations), d.connectedCount(), d.selectedCount())
		}
		if d.err != nil {
			return fmt.Sprintf("0 servers · 0 inferred links · 0 unresolved · 0 warnings [W] · %d errors [E]", d.topologyErrorCount())
		}
		return fmt.Sprintf("%d registered · %d connected · %d selected · no sample · F5 refresh · S choose sessions", len(d.registrations), d.connectedCount(), d.selectedCount())
	}
	return fmt.Sprintf("%d registered · %d connected · %d selected · %d observed · %d inferred links · %d unresolved · %d warnings [W] · %d errors [E]",
		len(d.registrations), d.connectedCount(), d.selectedCount(), d.observedNodeCount(), d.topologyInferenceCount(), d.topologyUnresolvedCount(), d.topologyWarningCount(), d.topologyErrorCount())
}

func (d *TopologyDashboard) observedNodeCount() int {
	n := 0
	for _, node := range d.snapshot.Nodes {
		if !node.RoleSampledAt.IsZero() {
			n++
		}
	}
	return n
}

func (d *TopologyDashboard) topologyInferenceCount() int {
	inferred := 0
	for _, r := range d.snapshot.Relationships {
		if r.Confidence == topology.Inferred {
			inferred++
		}
	}
	return inferred
}

func (d *TopologyDashboard) topologyUnresolvedCount() int {
	count := 0
	for _, r := range d.snapshot.Relationships {
		if r.State == topology.LinkUnresolved {
			count++
		}
	}
	return count
}

func (d *TopologyDashboard) topologyWarningCount() int { return d.diagnosticCount("Warning") }

func (d *TopologyDashboard) topologyErrorCount() int { return d.diagnosticCount("Error") }
