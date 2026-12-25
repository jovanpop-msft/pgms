package tui

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/topology"
	"github.com/radix29/pgms/internal/tui/topoview"
	"github.com/radix29/tuikit/core"
)

// topology_graph.go decides what the graph shows: the cards and links of the
// view chosen. topoview places and routes them.

type topologyGraphTile struct {
	item                         *topologyTreeItem
	rect                         core.Rect
	semanticRoles, semanticNotes []string
}

type topologyGraphEdge struct {
	topoview.Edge
	item *topologyTreeItem
}

type topologyGraphLayout struct {
	simplified bool
	tiles      []topologyGraphTile
	edges      []topologyGraphEdge
	byKey      map[string]int
	canvasW    int
	canvasH    int
}

// topologyLink is a link between two cards and the relationship it shows.
type topologyLink struct {
	topoview.Link
	row topologyDisplayRow
}

// topologyCards is what a view has to show, by node ID, or by group in the
// Overview.
type topologyCards struct {
	ids          []string // in card order
	items        map[string]*topologyTreeItem
	roles, notes map[string][]string
	links        []topologyLink
}

// newTopologyCards is every server the filter keeps, by label, and the current
// links between them. relay has the servers with a standby.
func newTopologyCards(snapshot topology.Snapshot, labels map[string]string, filter string) (c topologyCards, relay map[string]bool) {
	c = topologyCards{items: map[string]*topologyTreeItem{}, roles: map[string][]string{}, notes: map[string][]string{}}
	relay = map[string]bool{}
	rows := topologyDisplayRows(snapshot, labels)
	for _, row := range rows {
		if row.node != nil {
			c.items[row.node.ID] = &topologyTreeItem{key: topologyDisplayRowKey(row), label: row.label, row: row}
			c.ids = append(c.ids, row.node.ID)
		}
	}
	c.sortByLabel(c.ids)
	for _, row := range rows {
		r := row.relationship
		if r == nil || r.State != topology.LinkCurrent || c.items[r.FromID] == nil || c.items[r.ToID] == nil {
			continue
		}
		link := topoview.Link{From: r.FromID, To: r.ToID, Physical: r.Kind == topology.Physical, Badge: topologyGraphLinkBadge(r)}
		c.links = append(c.links, topologyLink{link, row})
		if link.Physical {
			relay[r.FromID] = true
		}
	}
	sort.Slice(c.links, func(i, j int) bool { return c.links[i].row.relationship.ID < c.links[j].row.relationship.ID })
	for id, item := range c.items {
		c.roles[id] = semanticRoles(item.row, relay[id])
	}
	if filter != "" {
		included := map[string]bool{}
		var visit func([]*topologyTreeItem)
		visit = func(roots []*topologyTreeItem) {
			for _, root := range roots {
				if root.row.node != nil {
					included[root.row.node.ID] = true
				}
				visit(root.children)
			}
		}
		visit(buildTopologyTree(snapshot, labels, filter))
		c.keep(included)
		maps.DeleteFunc(c.items, func(id string, _ *topologyTreeItem) bool { return !included[id] })
	}
	return c, relay
}

func (c *topologyCards) sortByLabel(ids []string) {
	sort.Slice(ids, func(i, j int) bool { return c.before(ids[i], ids[j]) })
}

func (c *topologyCards) before(a, b string) bool {
	if la, lb := c.items[a].label, c.items[b].label; la != lb {
		return la < lb
	}
	return a < b
}

// keep drops the cards not in included, and their links.
func (c *topologyCards) keep(included map[string]bool) {
	c.ids = slices.DeleteFunc(c.ids, func(id string) bool { return !included[id] })
	c.links = slices.DeleteFunc(c.links, func(l topologyLink) bool { return !included[l.From] || !included[l.To] })
}

func (c *topologyCards) viewLinks() []topoview.Link {
	return slicex.Map(c.links, func(link topologyLink) topoview.Link { return link.Link })
}

// groups is the Overview's cards: one for each physical group, and the logical
// links between the groups. selected is the group with that server in it.
func (c *topologyCards) groups(server string) (grouped topologyCards, selected string) {
	grouped = topologyCards{items: map[string]*topologyTreeItem{}, roles: map[string][]string{}, notes: map[string][]string{}}
	groupOf := map[string]string{}
	groups := topoview.Groups(c.ids, c.viewLinks())
	for _, group := range groups {
		c.sortByLabel(group)
	}
	sort.Slice(groups, func(i, j int) bool { return c.before(groups[i][0], groups[j][0]) })
	for i, group := range groups {
		id := fmt.Sprintf("P%02d", i+1)
		names := []string{}
		rep, selectedRep := group[0], ""
		for _, member := range group {
			groupOf[member] = id
			names = append(names, c.items[member].label)
			if c.items[member].row.node.Role == topology.RolePrimary {
				rep = member
			}
			if member == server {
				selectedRep = member
			}
		}
		representative := c.items[rep].label
		if selectedRep != "" {
			rep = selectedRep
		}
		row := c.items[rep].row
		row.detailLines = append([]string{"Physical group: " + strings.Join(names, ", ")}, topologyDetailLines(row)...)
		grouped.ids = append(grouped.ids, id)
		grouped.items[id] = &topologyTreeItem{key: "group:" + id, label: id + " physical group", row: row}
		grouped.roles[id] = []string{"PHYSICAL GROUP"}
		if len(group) == 1 {
			grouped.notes[id] = []string{"1 server", representative}
		} else {
			grouped.notes[id] = []string{fmt.Sprintf("%d servers", len(group)), fmt.Sprintf("%s +%d", representative, len(group)-1)}
		}
	}
	for _, link := range c.links {
		if link.row.relationship.Kind == topology.Logical {
			link.From, link.To = groupOf[link.From], groupOf[link.To]
			grouped.links = append(grouped.links, link)
		}
	}
	return grouped, groupOf[server]
}

// size is the one size every card has.
func (c *topologyCards) size() (w, h int) {
	w, h = 30, 7
	for _, id := range c.ids {
		w = max(w, core.DisplayWidth(c.items[id].label)+2)
		for _, line := range c.notes[id] {
			w = max(w, core.DisplayWidth(line)+2)
		}
		h = max(h, 5+len(c.roles[id])+len(c.notes[id]))
	}
	return min(44, w), h
}

// showsRelationship reports whether the view on screen is about r.
func (d *TopologyDashboard) showsRelationship(r *topology.Relationship) bool {
	switch d.semanticView {
	case topoview.Physical:
		return r.Kind == topology.Physical
	case topoview.Logical:
		return r.Kind == topology.Logical
	case topoview.Focus:
		return r.FromID == d.semanticSelected || r.ToID == d.semanticSelected
	}
	return true
}

// rebuildTopologyGraph lays out the view chosen: overview, physical, logical
// or focus. The placement and routes of the last one are used again when it
// comes out the same.
func (d *TopologyDashboard) rebuildTopologyGraph() {
	cards, relay := newTopologyCards(d.snapshot, d.knownLabels, d.filterText)
	if cards.items[d.semanticSelected] == nil && len(cards.ids) > 0 {
		d.semanticSelected = cards.ids[0]
		for _, id := range cards.ids {
			if relay[id] && cards.items[id].row.node.Role == topology.RolePrimary {
				d.semanticSelected = id
				break
			}
		}
	}
	d.semanticServers = slices.Clone(cards.ids)
	if d.semanticView == topoview.Overview {
		var group string
		cards, group = cards.groups(d.semanticSelected)
		d.graphSelected = "group:" + group
	} else {
		cards.links = slices.DeleteFunc(cards.links, func(l topologyLink) bool { return !d.showsRelationship(l.row.relationship) })
		if d.semanticView != topoview.Physical {
			linked := map[string]bool{}
			if d.semanticView == topoview.Focus {
				linked[d.semanticSelected] = true
			}
			for _, link := range cards.links {
				linked[link.From], linked[link.To] = true, true
			}
			cards.keep(linked)
			if d.semanticView == topoview.Logical {
				if len(cards.ids) > 0 && !linked[d.semanticSelected] {
					d.semanticSelected = cards.ids[0]
				}
				d.semanticServers = slices.Clone(cards.ids)
			}
		}
		if item := cards.items[d.semanticSelected]; item != nil {
			d.graphSelected = item.key
		}
	}
	w, h := cards.size()
	request := topoview.Request{View: d.semanticView, Orientation: d.semanticOrientation, Selected: d.semanticSelected,
		Cards: cards.ids, Links: cards.viewLinks(), CardW: w, CardH: h,
		CanvasW: max(1, d.graphCanvas.W-1), CanvasH: max(1, d.graphCanvas.H-1)}
	if d.graphPlaced == nil || !d.graphRequest.Equal(request) {
		d.graphPlaced = topoview.Build(request)
	}
	d.graphRequest = request
	placed := d.graphPlaced
	if d.semanticView == topoview.Physical {
		d.semanticActual = placed.Orientation
	}
	layout := &topologyGraphLayout{simplified: placed.Simplified, byKey: map[string]int{}, canvasW: placed.W, canvasH: placed.H}
	for i, card := range placed.Cards {
		item := cards.items[card.ID]
		layout.byKey[item.key] = i
		layout.tiles = append(layout.tiles, topologyGraphTile{item: item, rect: card.Rect, semanticRoles: cards.roles[card.ID], semanticNotes: cards.notes[card.ID]})
	}
	for i, edge := range placed.Edges {
		layout.edges = append(layout.edges, topologyGraphEdge{edge, &topologyTreeItem{row: cards.links[i].row}})
	}
	d.graphLayout = layout
	d.graphViewport.View = d.graphCanvas
	d.graphViewport.BarsInside = true
	d.graphViewport.ContentW, d.graphViewport.ContentH = layout.canvasW, layout.canvasH
	d.graphViewport.Clamp()
}

func (d *TopologyDashboard) graphTileByKey(key string) *topologyGraphTile {
	if d.graphLayout == nil {
		return nil
	}
	i, ok := d.graphLayout.byKey[key]
	if !ok || i < 0 || i >= len(d.graphLayout.tiles) {
		return nil
	}
	return &d.graphLayout.tiles[i]
}

func semanticRoles(row topologyDisplayRow, relay bool) []string {
	roles := []string{}
	switch row.node.Role {
	case topology.RolePrimary:
		if relay {
			roles = append(roles, "PHYSICAL PRIMARY")
		}
	case topology.RoleStandby:
		roles = append(roles, "PHYSICAL STANDBY")
	default:
		roles = append(roles, "PHYSICAL UNKNOWN")
	}
	if relay && row.node.Role == topology.RoleStandby {
		roles = append(roles, "PHYSICAL RELAY")
	}
	if strings.Contains(row.logicalRole, "publisher") {
		roles = append(roles, "LOGICAL PUBLISHER")
	}
	if strings.Contains(row.logicalRole, "subscriber") {
		roles = append(roles, "LOGICAL SUBSCRIBER")
	}
	if len(roles) == 0 {
		roles = append(roles, "SERVER")
	}
	return roles
}
