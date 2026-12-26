package tui

import (
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/topology"
	"github.com/radix29/pgms/internal/tui/topoview"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
)

// topology_graph_draw.go draws the graph: cards, links and their
// badges.

func (d *TopologyDashboard) drawTopologyGraph(s tcell.Screen) {
	r := d.graphCanvas
	core.FillRect(s, r, ' ', theme.StylePanel())
	if r.W <= 0 || r.H <= 0 {
		return
	}
	if d.graphLayout == nil {
		d.rebuildTopologyGraph()
	}
	if d.graphLayout == nil || len(d.graphLayout.tiles) == 0 {
		message := "No topology observations yet · F5 to refresh"
		if d.collecting {
			message = "Collecting topology observations…"
		} else if d.err != nil {
			message = "Topology collection failed: " + errorLine(d.err.Error())
		}
		core.DrawTextClipped(s, r.X+1, r.Y, r.W-2, theme.StylePanel(), message)
		return
	}
	vp := &d.graphViewport
	vp.View, vp.BarsInside = r, true
	vp.ContentW, vp.ContentH = d.graphLayout.canvasW, d.graphLayout.canvasH
	vp.Clamp()
	clipped := core.NewClipScreen(s)
	clipped.SetClip(r)
	pal := theme.Active()
	for _, edge := range d.graphLayout.edges {
		d.drawSemanticEdge(clipped, edge, pal, false)
	}
	for _, edge := range d.graphLayout.edges {
		d.drawSemanticEdge(clipped, edge, pal, true)
	}
	for _, tile := range d.graphLayout.tiles {
		d.drawTopologyTile(clipped, tile, pal)
	}
	track := tcell.StyleDefault.Background(pal.PanelBg).Foreground(pal.Border)
	vp.DrawScrollbars(s, track, theme.StyleScrollThumb())
}

func (d *TopologyDashboard) drawSemanticEdge(s tcell.Screen, e topologyGraphEdge, pal *theme.Palette, annotations bool) {
	style := topologyRelationshipStyle(e.item.row.relationship, pal)
	rel := e.item.row.relationship
	// Preserve link-kind colors while keeping inferred confidence in the badge.
	if rel.Kind == topology.Logical {
		style = style.Foreground(pal.ChartPurple)
	} else if strings.Contains(e.BadgeText, "SYNC") && !strings.Contains(e.BadgeText, "ASYNC") {
		style = style.Foreground(pal.Success)
	} else {
		style = style.Foreground(pal.ChartCyan)
	}
	if d.semanticView != topoview.Overview && d.semanticSelected != rel.FromID && d.semanticSelected != rel.ToID {
		style = style.Dim(true)
	}
	dx, dy := d.graphCanvas.X-d.graphViewport.X, d.graphCanvas.Y-d.graphViewport.Y
	put := func(p topoview.Point, ch rune) { core.PutRune(s, p.X+dx, p.Y+dy, ch, style) }
	if annotations {
		if n := len(e.Path); n >= 2 {
			a, b := e.Path[n-2], e.Path[n-1]
			arrow := '▼'
			if a.X < b.X {
				arrow = '▶'
			} else if a.X > b.X {
				arrow = '◀'
			} else if a.Y > b.Y {
				arrow = '▲'
			}
			put(b, arrow)
		}
		if e.BadgeText != "" {
			core.DrawText(s, e.Badge.X+dx, e.Badge.Y+dy, style, e.BadgeText)
		}
		return
	}
	for i := 1; i < len(e.Path); i++ {
		a, b := e.Path[i-1], e.Path[i]
		if a.Y == b.Y {
			if a.Y < d.graphViewport.Y || a.Y >= d.graphViewport.Y+d.graphCanvas.H {
				continue
			}
			for x := max(min(a.X, b.X), d.graphViewport.X); x <= min(max(a.X, b.X), d.graphViewport.X+d.graphCanvas.W-1); x++ {
				glyph := '─'
				if rel.Confidence == topology.Inferred && (x-a.X)%2 == 0 {
					glyph = '┄'
				}
				put(topoview.Point{X: x, Y: a.Y}, glyph)
			}
		} else {
			if a.X < d.graphViewport.X || a.X >= d.graphViewport.X+d.graphCanvas.W {
				continue
			}
			for y := max(min(a.Y, b.Y), d.graphViewport.Y); y <= min(max(a.Y, b.Y), d.graphViewport.Y+d.graphCanvas.H-1); y++ {
				glyph := '│'
				if rel.Confidence == topology.Inferred && (y-a.Y)%2 == 0 {
					glyph = '┆'
				}
				put(topoview.Point{X: a.X, Y: y}, glyph)
			}
		}
		if i > 1 {
			p := e.Path[i-2]
			left := p.X < a.X || b.X < a.X
			down := p.Y > a.Y || b.Y > a.Y
			ch := '┘'
			if left && down {
				ch = '┐'
			} else if !left && down {
				ch = '┌'
			} else if !left && !down {
				ch = '└'
			}
			put(a, ch)
		}
	}
}

func topologyGraphLinkBadge(r *topology.Relationship) string {
	if r == nil {
		return ""
	}
	var label string
	switch {
	case len(r.Candidates) > 0:
		label = "AMBIGUOUS"
	case r.Subscription != nil:
		label = "LOGICAL"
	case r.Kind == topology.Physical && r.Sender != nil && strings.EqualFold(r.Sender.SyncState, "sync"):
		label = "SYNC"
	case r.Kind == topology.Physical:
		label = "ASYNC"
	case r.Kind == topology.Logical:
		label = "LOGICAL"
	default:
		label = "UNKNOWN"
	}
	if r.Confidence == topology.Inferred {
		label = "~ " + label
	}
	if r.State == topology.LinkStale {
		label += " STALE"
	}
	return label
}

func topologyRelationshipStyle(r *topology.Relationship, pal *theme.Palette) tcell.Style {
	fg := pal.Text
	if r != nil {
		switch {
		case len(r.Candidates) > 0, r.State == topology.LinkUnresolved:
			fg = pal.Warning
		case r.State == topology.LinkStale:
			fg = pal.Warning
		case r.Kind == topology.Logical:
			fg = pal.ChartPurple
		case r.Kind == topology.Physical && r.Sender != nil && strings.EqualFold(r.Sender.SyncState, "sync"):
			fg = pal.Success
		case r.Kind == topology.Physical:
			fg = pal.ChartCyan
		default:
			fg = pal.Warning
		}
		if r.Confidence == topology.Inferred {
			fg = pal.Warning
		}
	}
	return tcell.StyleDefault.Background(pal.PanelBg).Foreground(fg).Bold(true)
}

func (d *TopologyDashboard) drawTopologyTile(s tcell.Screen, tile topologyGraphTile, pal *theme.Palette) {
	canvas := d.graphCanvas
	r := core.Rect{X: canvas.X + tile.rect.X - d.graphViewport.X, Y: canvas.Y + tile.rect.Y - d.graphViewport.Y, W: tile.rect.W, H: tile.rect.H}
	if r.X >= canvas.Right() || canvas.X >= r.Right() || r.Y >= canvas.Bottom() || canvas.Y >= r.Bottom() {
		return
	}
	border := tcell.StyleDefault.Background(pal.PanelBg).Foreground(pal.Border)
	text := tcell.StyleDefault.Background(pal.PanelBg).Foreground(pal.Text)
	box := core.SingleBox
	if tile.item.key == d.graphSelected {
		// The active frame's line on the canvas ground, not the window frame's.
		border = border.Foreground(theme.StyleActiveBorder().GetForeground())
		box = core.DoubleBox
	}
	core.DrawBoxWith(s, r, border, box)
	inner := r.Inner(1)
	core.DrawTextClipped(s, inner.X, inner.Y+1, inner.W, text.Bold(true), tile.item.label)
	y := inner.Y + 2
	for _, role := range tile.semanticRoles {
		style := badgeStyleForSemanticRole(role, pal)
		core.DrawTextClipped(s, inner.X, y, inner.W, style, role)
		y++
	}
	core.DrawTextClipped(s, inner.X, y, inner.W, topologyStateStyle(tile.item, pal), strings.ReplaceAll(strings.ToUpper(strings.Replace(topologyCardState(tile.item), "Monitor ", "MONITORING · ", 1)), "MONITORING · CONNECTED", "MONITORING · ON"))
	y++
	for _, note := range tile.semanticNotes {
		core.DrawTextClipped(s, inner.X, y, inner.W, text, note)
		y++
	}
}

// topologyCardState is a card's monitoring line; every card has a node.
func topologyCardState(item *topologyTreeItem) string {
	switch topologyMonitoringState(item.row.node) {
	case "disconnected":
		return "Monitor disconnected"
	case "partial collection":
		return "Monitor partial"
	case "unavailable (registration open)":
		return "Monitor unavailable"
	}
	if hasHiddenTopologyFamily(item.row.node) {
		return "Monitor restricted"
	}
	return "Monitor connected"
}

func topologyStateStyle(item *topologyTreeItem, pal *theme.Palette) tcell.Style {
	fg := pal.Error
	switch topologyCardState(item) {
	case "Monitor connected":
		fg = pal.Success
	case "Monitor restricted":
		fg = pal.Warning
	}
	return tcell.StyleDefault.Background(pal.PanelBg).Foreground(fg)
}

func badgeStyleForSemanticRole(role string, pal *theme.Palette) tcell.Style {
	fg := pal.Text
	switch {
	case strings.Contains(role, "LOGICAL"):
		fg = pal.ChartPurple
	case strings.Contains(role, "PRIMARY"):
		fg = pal.Success
	case strings.Contains(role, "STANDBY") || strings.Contains(role, "RELAY"):
		fg = pal.ChartCyan
	case strings.Contains(role, "UNKNOWN"):
		fg = pal.Warning
	}
	return tcell.StyleDefault.Background(pal.PanelBg).Foreground(fg)
}
