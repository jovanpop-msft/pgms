package tui

import (
	"fmt"
	"github.com/gdamore/tcell/v3"
	"reflect"
	"strings"
	"testing"

	"github.com/radix29/pgms/internal/topology"
	"github.com/radix29/pgms/internal/tui/topoview"
	"github.com/radix29/tuikit/core"
)

func auditGraph(n int, shape string) (topology.Snapshot, []string, []topologyLink) {
	var snapshot topology.Snapshot
	var ids []string
	var links []topologyLink
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("n%04d", i)
		ids = append(ids, id)
		snapshot.Nodes = append(snapshot.Nodes, topology.Node{ID: id, Label: id, Role: topology.RoleStandby, Open: true})
	}
	add := func(from, to int) {
		id := fmt.Sprintf("e%06d", len(links))
		r := topology.Relationship{ID: id, FromID: ids[from], ToID: ids[to], Kind: topology.Physical, State: topology.LinkCurrent, Confidence: topology.Inferred, Sender: &topology.SenderObservation{SyncState: "async"}}
		if shape == "cyclic" || shape == "dense" {
			r.Kind = topology.Logical
		}
		snapshot.Relationships = append(snapshot.Relationships, r)
		links = append(links, topologyLink{topoview.Link{From: r.FromID, To: r.ToID}, topologyDisplayRow{relationship: &r}})
		slot := id
		snapshot.Senders = append(snapshot.Senders, topology.SenderObservation{ObserverID: r.FromID, PID: len(links), SlotName: slot, SlotType: string(r.Kind)})
		if r.Kind == topology.Physical {
			snapshot.Receivers = append(snapshot.Receivers, topology.ReceiverObservation{ObserverID: r.ToID, PID: len(links), Status: "streaming", SlotName: slot})
		} else {
			snapshot.Subscriptions = append(snapshot.Subscriptions, topology.SubscriptionObservation{ObserverID: r.ToID, Name: slot, SlotName: slot, Enabled: true})
		}
	}
	for i := 1; i < n; i++ {
		switch shape {
		case "sparse":
			add((i-1)/2, i)
		case "disconnected":
			if i%10 != 0 {
				add(i-1, i)
			}
		case "cyclic":
			add(i-1, i)
		case "pathological":
			add(0, i)
		case "dense":
			for k := 1; k <= 8; k++ {
				add(i, (i+k)%n)
			}
		}
	}
	if shape == "cyclic" {
		add(n-1, 0)
	}
	return snapshot, ids, links
}

func scopedDashboard(n int, shape string) *TopologyDashboard {
	snapshot, _, _ := auditGraph(n, shape)
	view := topoview.Physical
	if shape == "dense" || shape == "cyclic" {
		view = topoview.Logical
	}
	return &TopologyDashboard{snapshot: snapshot, semanticView: view, semanticOrientation: "auto", graphCanvas: core.Rect{W: 159, H: 45}}
}

func TestScopedDenseRoutingPreservesEvidence(t *testing.T) {
	d := scopedDashboard(50, "dense")
	d.rebuildTopologyGraph()
	l := d.graphLayout
	if !l.simplified || len(l.edges) != len(d.snapshot.Relationships) {
		t.Fatal("expected simplified routing with every relationship retained")
	}
	rows := topologyDisplayRows(d.snapshot)
	ledger := map[string]topology.Relationship{}
	for _, row := range rows {
		if row.relationship != nil {
			ledger[row.relationship.ID] = *row.relationship
		}
	}
	seen := map[string]bool{}
	drawn := 0
	for _, edge := range l.edges {
		r := edge.item.row.relationship
		expected, ok := ledger[r.ID]
		if !ok || seen[r.ID] || expected.FromID != r.FromID || expected.ToID != r.ToID {
			t.Fatalf("lost or redirected edge %s", r.ID)
		}
		seen[r.ID] = true
		if len(edge.Path) > 1 {
			drawn++
		}
	}
	if len(seen) != len(ledger) || drawn == 0 {
		t.Fatal("missing relationship evidence or all drawing lost")
	}
	d.graphPlaced = nil
	d.rebuildTopologyGraph()
	for i, edge := range d.graphLayout.edges {
		if !reflect.DeepEqual(edge.Path, l.edges[i].Path) {
			t.Fatalf("non-deterministic route %d", i)
		}
	}
}

func TestScopedRoutingKeepsNormalAppearance(t *testing.T) {
	d := scopedDashboard(20, "sparse")
	d.rebuildTopologyGraph()
	if d.graphLayout.simplified {
		t.Fatal("normal physical tree should retain detailed routing")
	}
	for _, edge := range d.graphLayout.edges {
		if len(edge.Path) < 2 {
			t.Fatal("normal physical tree lost a route")
		}
	}
}

func TestScopedSimplifiedStatusAndLedger(t *testing.T) {
	a := newFrameApp(100, 28)
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.snapshot, _, _ = auditGraph(50, "dense")
	d.hasSnapshot, d.modeSelect = true, false
	d.semanticView = "logical"
	d.SetBounds(0, 0, 100, 28)
	d.refreshTopologyRows()
	d.Draw(screenOf(a))
	if status := screenOf(a).Row(3); !strings.Contains(status, "SIMPLIFIED [V ledger]") {
		t.Fatalf("missing fallback indication: %s", status)
	}
	// Exercise the indication for a relationship whose geometry cannot be drawn.
	d.graphLayout.edges[0].Path = nil
	d.Draw(screenOf(a))
	if status := screenOf(a).Row(3); !strings.Contains(status, "ledger-only") {
		t.Fatalf("missing ledger-only indication: %s", status)
	}
	if !d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "v", tcell.ModNone)) || d.view != 1 {
		t.Fatal("could not open observations from simplified graph")
	}
	count := 0
	for _, row := range d.rows {
		if row.relationship != nil {
			count++
		}
	}
	if count != len(d.snapshot.Relationships) {
		t.Fatalf("observations lost: %d", count)
	}
}
