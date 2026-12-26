package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/radix29/pgms/internal/topology"
)

type topologyTreeItem struct {
	key      string
	label    string
	row      topologyDisplayRow
	children []*topologyTreeItem
}

// buildTopologyTree nests the servers and observations by relationship. The
// graph's filter walks it: a match keeps the servers upstream of it.
func buildTopologyTree(snapshot topology.Snapshot, known map[string]string, filter string) []*topologyTreeItem {
	nodes := make(map[string]*topology.Node, len(snapshot.Nodes))
	labels := make(map[string]string, len(known)+len(snapshot.Nodes))
	roles := make(map[string]string, len(snapshot.Nodes))
	for id, label := range known {
		labels[id] = label
	}
	for i := range snapshot.Nodes {
		n := &snapshot.Nodes[i]
		nodes[n.ID] = n
		if labels[n.ID] == "" && n.Label != "" {
			labels[n.ID] = n.Label
		}
		if labels[n.ID] == "" {
			labels[n.ID] = n.ID
		}
		roles[n.ID] = string(n.Role)
	}
	nodeRows := make(map[string]topologyDisplayRow, len(snapshot.Nodes))
	for _, row := range topologyDisplayRows(snapshot, known) {
		if row.node != nil {
			nodeRows[row.node.ID] = row
		}
	}
	label := func(id string) string {
		if value := labels[id]; value != "" {
			return value
		}
		return topologyPeerLabel(id)
	}
	rowForNode := func(n *topology.Node) topologyDisplayRow {
		if row, ok := nodeRows[n.ID]; ok {
			return row
		}
		return topologyDisplayRow{kind: "server", label: label(n.ID), node: n, fromRole: string(n.Role)}
	}
	makeRelationshipRow := func(r *topology.Relationship) topologyDisplayRow {
		from, to := label(r.FromID), label(r.ToID)
		fromID, toID := r.FromID, r.ToID
		if r.Subscription != nil {
			// A subscription is observed on the subscriber. Its publisher is
			// unknown unless a separate sender observation resolves it; display
			// the expected data direction without claiming the subscriber sends.
			from = "Publisher unknown"
			toID = r.Subscription.ObserverID
			if toID == "" {
				toID = r.FromID
			}
			to = label(toID)
			fromID = ""
		}
		confidence := string(r.Confidence)
		if r.Confidence == topology.Confirmed {
			confidence = "observed · peer identity unknown"
		}
		return topologyDisplayRow{kind: string(r.Kind), label: from + " → " + to,
			status: confidence + " · " + string(r.State), relationship: r,
			fromLabel: from, toLabel: to, fromRole: roles[fromID], toRole: roles[toID], candidateLabels: topologyCandidateLabels(r.Candidates, labels)}
	}
	items := make(map[string]*topologyTreeItem, len(nodes))
	order := make([]string, 0, len(snapshot.Nodes))
	var rootsExtra, rootExtras []*topologyTreeItem
	for i := range snapshot.Nodes {
		n := &snapshot.Nodes[i]
		item := &topologyTreeItem{key: "server:" + n.ID, label: label(n.ID), row: rowForNode(n)}
		items[n.ID] = item
		order = append(order, n.ID)
	}

	type treeEdge struct {
		from, to string
		link     *topology.Relationship
	}
	var edges []treeEdge
	for i := range snapshot.Relationships {
		r := &snapshot.Relationships[i]
		if r.Subscription != nil {
			subscriberID := r.Subscription.ObserverID
			if subscriberID == "" {
				subscriberID = r.FromID
			}
			if subscriber := items[subscriberID]; subscriber != nil {
				subscriber.children = append(subscriber.children, &topologyTreeItem{key: "peer:" + r.ID, label: "Subscription · publisher unresolved", row: makeRelationshipRow(r)})
			}
			continue
		}
		if r.State == topology.LinkStale {
			// Historical relationships remain visible as dated observations, but
			// must never contribute to the active hierarchy or its edge direction.
			ownerID := r.FromID
			if r.Receiver != nil {
				ownerID = r.ToID
			}
			if owner := items[ownerID]; owner != nil {
				row := makeRelationshipRow(r)
				row.detailLines = topologyRelationshipDetailLines(row)
				row.detailLines = append([]string{"Historical relationship · stale"}, row.detailLines...)
				owner.children = append(owner.children, &topologyTreeItem{key: "stale:" + r.ID,
					label: "Historical · " + row.label + " · STALE", row: row})
			} else {
				row := makeRelationshipRow(r)
				row.detailLines = append([]string{"Historical relationship · stale"}, topologyRelationshipDetailLines(row)...)
				rootExtras = append(rootExtras, &topologyTreeItem{key: "stale:" + r.ID,
					label: "Historical · " + row.label + " · STALE", row: row})
			}
			continue
		}
		if len(r.Candidates) > 0 {
			owner := r.FromID
			if items[owner] == nil {
				owner = r.ToID
			}
			ambiguous := &topologyTreeItem{key: "ambiguous:" + r.ID,
				label: fmt.Sprintf("Ambiguous %s peer · %d candidates · %s", r.Kind, len(r.Candidates), confidenceMarker(r.Confidence)),
				row:   makeRelationshipRow(r)}
			if items[owner] != nil {
				items[owner].children = append(items[owner].children, ambiguous)
			} else {
				order = append(order, "")
				rootsExtra = append(rootsExtra, ambiguous)
			}
			for _, candidate := range r.Candidates {
				candidateLabel := label(candidate)
				ambiguous.children = append(ambiguous.children, &topologyTreeItem{
					key:   "candidate:" + r.ID + ":" + candidate,
					label: "Candidate only · " + candidateLabel,
					row: topologyDisplayRow{kind: string(r.Kind), label: candidateLabel,
						status: "candidate only · relationship unresolved", relationship: r,
						fromLabel: label(r.FromID), toLabel: label(r.ToID), fromRole: roles[r.FromID], toRole: roles[r.ToID], candidateLabels: topologyCandidateLabels(r.Candidates, labels)},
				})
			}
			continue
		}
		from, to := items[r.FromID], items[r.ToID]
		if from != nil && to != nil && r.State == topology.LinkCurrent {
			edges = append(edges, treeEdge{from: r.FromID, to: r.ToID, link: r})
			continue
		}
		owner, title := from, "Unknown peer"
		if r.Subscription != nil {
			owner, title = from, "Sub intent · publisher unknown"
		} else if r.Receiver != nil {
			owner, title = to, "Unknown upstream"
		}
		if owner == nil {
			rootExtras = append(rootExtras, &topologyTreeItem{key: "peer:" + r.ID,
				label: relationshipTreeLabel(title, r), row: makeRelationshipRow(r)})
			continue
		}
		owner.children = append(owner.children, &topologyTreeItem{key: "peer:" + r.ID,
			label: relationshipTreeLabel(title, r), row: makeRelationshipRow(r)})
	}

	sort.SliceStable(edges, func(i, j int) bool {
		if edges[i].from != edges[j].from {
			return edges[i].from < edges[j].from
		}
		return relationSortKey(edges[i].link) < relationSortKey(edges[j].link)
	})
	children := make(map[string][]treeEdge, len(nodes))
	indegree := make(map[string]int, len(nodes))
	for _, edge := range edges {
		children[edge.from] = append(children[edge.from], edge)
		indegree[edge.to]++
	}

	var roots []*topologyTreeItem
	visited := make(map[string]bool, len(nodes))
	var expand func(string, *topologyTreeItem)
	expand = func(id string, parent *topologyTreeItem) {
		item := items[id]
		if item == nil {
			return
		}
		if parent != nil {
			parent.children = append(parent.children, item)
		}
		visited[id] = true
		for _, edge := range children[id] {
			child := items[edge.to]
			if visited[edge.to] {
				item.children = append(item.children, &topologyTreeItem{
					key:   "link:" + edge.link.ID,
					label: "Link to existing node · " + relationshipSummary(edge.link),
					row:   makeRelationshipRow(edge.link),
				})
				continue
			}
			linkRow := makeRelationshipRow(edge.link)
			linkRow.node = child.row.node
			linkRow.logicalRole = child.row.logicalRole
			linkRow.replicationStatus = child.row.replicationStatus
			linkRow.label = label(edge.to)
			child.row = linkRow
			child.label = relationshipTreeLabel(label(edge.to), edge.link)
			expand(edge.to, item)
		}
	}
	// A current primary with physical senders is the best supported root even
	// when logical feedback links give it an incoming edge. This preserves
	// logical cycles as link leaves while keeping physical arrows downstream.
	physicalOutgoing := make(map[string]bool, len(nodes))
	for _, edge := range edges {
		if edge.link.Kind == topology.Physical {
			physicalOutgoing[edge.from] = true
		}
	}
	for _, id := range order {
		if id == "" || !physicalOutgoing[id] || nodes[id].Role != topology.RolePrimary || visited[id] {
			continue
		}
		expand(id, nil)
		roots = append(roots, items[id])
	}
	for _, id := range order {
		if id != "" && indegree[id] == 0 && !visited[id] {
			expand(id, nil)
			roots = append(roots, items[id])
		}
	}
	// A component with no zero-indegree node is cyclic. Seed it from registration
	// order; back edges become explicit link leaves and can never recurse forever.
	for _, id := range order {
		if id != "" && !visited[id] {
			expand(id, nil)
			roots = append(roots, items[id])
		}
	}
	for _, failure := range snapshot.Errors {
		if owner := items[failure.ConnectionID]; owner != nil {
			owner.children = append(owner.children, &topologyTreeItem{
				key:   "error:" + failure.ConnectionID,
				label: "Collection error · " + string(failure.State),
				row:   topologyDisplayRow{kind: "Collection error", label: label(failure.ConnectionID), status: string(failure.State) + " · " + errorLine(failure.Message), connectionError: &failure},
			})
		}
	}
	roots = append(roots, rootsExtra...)
	roots = append(roots, rootExtras...)
	for _, root := range roots {
		sortTopologyTreeChildren(root)
	}
	if strings.TrimSpace(filter) != "" {
		filtered := roots[:0]
		for _, root := range roots {
			if filterTopologyTree(root, filter) {
				filtered = append(filtered, root)
			}
		}
		roots = filtered
	}
	return roots
}

func sortTopologyTreeChildren(item *topologyTreeItem) {
	category := func(child *topologyTreeItem) int {
		switch {
		case strings.HasPrefix(child.key, "error:"):
			return 4
		case strings.HasPrefix(child.key, "ambiguous:"):
			return 2
		case strings.HasPrefix(child.key, "peer:"):
			return 3
		case strings.HasPrefix(child.key, "link:"):
			return 1
		default:
			return 0
		}
	}
	sort.SliceStable(item.children, func(i, j int) bool {
		a, b := item.children[i], item.children[j]
		ca, cb := category(a), category(b)
		if ca != cb {
			return ca < cb
		}
		if a.row.relationship != nil && b.row.relationship != nil {
			ka, kb := relationSortKey(a.row.relationship), relationSortKey(b.row.relationship)
			if ka != kb {
				return ka < kb
			}
		}
		return a.label < b.label
	})
	for _, child := range item.children {
		sortTopologyTreeChildren(child)
	}
}

func confidenceMarker(confidence topology.Confidence) string {
	if confidence == topology.Inferred {
		return "INFERRED"
	}
	if confidence == topology.Stale {
		return "STALE"
	}
	return "OBSERVED"
}

func relationshipSummary(r *topology.Relationship) string {
	mode := string(r.Kind)
	if r.Sender != nil && r.Sender.SyncState != "" {
		mode += " " + r.Sender.SyncState
	}
	return mode + " · " + confidenceMarker(r.Confidence) + " · " + string(r.State)
}

func relationshipTreeLabel(target string, r *topology.Relationship) string {
	if r.Subscription != nil {
		label := "Sub intent · publisher unknown · OBSERVED"
		if r.State == topology.LinkStale {
			label += " · STALE"
		}
		return label
	}
	return target + " · " + relationshipSummary(r)
}

func relationSortKey(r *topology.Relationship) string {
	priority := "2"
	if r.Kind == topology.Physical && r.Sender != nil && r.Sender.SyncState == "sync" {
		priority = "0"
	} else if r.Kind == topology.Physical {
		priority = "1"
	}
	return priority + "\x00" + r.ID
}

func filterTopologyTree(item *topologyTreeItem, filter string) bool {
	if topologyRowMatchesFilter(item.row, filter) {
		return true
	}
	matchedChild := false
	kept := item.children[:0]
	for _, child := range item.children {
		if filterTopologyTree(child, filter) {
			kept = append(kept, child)
			matchedChild = true
		}
	}
	item.children = kept
	return matchedChild
}
