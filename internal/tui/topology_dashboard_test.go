package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/topology"
	"github.com/radix29/pgms/internal/tui/topoview"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
)

func TestTopologyMenuRequiresRegisteredConnections(t *testing.T) {
	a := newFrameApp(80, 24)
	find := func() controls.MenuItem {
		t.Helper()
		for _, menu := range a.buildMenus() {
			if menu.Label != "Tools" {
				continue
			}
			for _, item := range menu.Items {
				if item.Label == "Replication Topology..." {
					return item
				}
			}
		}
		t.Fatal("Tools menu is missing Replication Topology...")
		return controls.MenuItem{}
	}
	item := find()
	if item.Enabled == nil || item.Enabled() {
		t.Fatal("topology action should be disabled with no registered connections")
	}
	a.connections = []*db.ServerConn{{Opts: config.Connection{Host: "registered-db"}}}
	item = find()
	if item.Enabled == nil || !item.Enabled() {
		t.Fatal("topology action should be enabled when a registered connection exists")
	}
}

func TestTopologyRowsStayFlatAcrossCyclesAndDisconnectedNodes(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	snapshot := topology.Snapshot{
		Nodes: []topology.Node{
			{ID: "primary", Label: "Primary", Open: true, Role: topology.RolePrimary},
			{ID: "standby", Label: "Long Standby Name", Open: true, Role: topology.RoleStandby},
			{ID: "offline", Label: "Offline Node", Open: false, Role: topology.RoleUnknown},
		},
		Relationships: []topology.Relationship{
			{ID: "a", FromID: "primary", ToID: "standby", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent, FirstSeen: at},
			{ID: "b", FromID: "standby", ToID: "primary", Kind: topology.Physical, Confidence: topology.Confirmed, State: topology.LinkUnresolved},
			{ID: "c", FromID: "offline", ToID: "unknown:peer", Kind: topology.UnknownLink, Confidence: topology.Unknown, State: topology.LinkStale},
		},
	}
	rows := topologyDisplayRows(snapshot)
	if len(rows) != 6 {
		t.Fatalf("display rows=%d, want 3 registered nodes plus 3 flat links", len(rows))
	}
	if rows[2].kind != "Node" || rows[2].label != "Offline Node" || !strings.Contains(rows[2].status, "monitoring disconnected") {
		t.Fatalf("disconnected registration row=%+v", rows[2])
	}
	if rows[3].label != "Primary → Long Standby Name" || !strings.Contains(rows[3].status, "inferred_match") {
		t.Fatalf("inferred physical row=%+v", rows[3])
	}
	if rows[4].label != "Long Standby Name → Primary" || !strings.Contains(rows[4].status, "peer identity unknown") {
		t.Fatalf("observed unknown-peer row=%+v", rows[4])
	}
	if rows[5].label != "Offline Node → unknown peer" || !strings.Contains(rows[5].status, "stale") {
		t.Fatalf("stale disconnected component row=%+v", rows[5])
	}
}

func TestTopologyStaleRelationshipsKeepKnownRegisteredLabels(t *testing.T) {
	snapshot := topology.Snapshot{
		Nodes:         []topology.Node{{ID: "registered:primary", Label: "Primary", Open: true, Role: topology.RolePrimary}},
		Relationships: []topology.Relationship{{FromID: "registered:old-async", ToID: "registered:primary", Kind: topology.Physical, Confidence: topology.Stale, State: topology.LinkStale}},
	}
	rows := topologyDisplayRows(snapshot, map[string]string{"registered:old-async": "Async standby"})
	if len(rows) != 2 || rows[1].label != "Async standby → Primary" {
		t.Fatalf("stale relationship lost registered labels: %+v", rows)
	}
}

func TestTopologyDashboardFiltersByServerRoleTypeAndStatus(t *testing.T) {
	snapshot := topology.Snapshot{
		Nodes:         []topology.Node{{ID: "registered:async", Label: "Long Async Server", Open: true, Role: topology.RoleStandby}},
		Relationships: []topology.Relationship{{ID: "edge", FromID: "registered:async", ToID: "unknown:peer", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent}},
	}
	rows := topologyDisplayRows(snapshot)
	for filter, want := range map[string]int{"server:async role:standby": 2, "server:Long role:standby": 2, "type:physical status:current": 1, "type:physical server:unknown": 1, "role:standby type:physical": 1} {
		matched := 0
		for _, row := range rows {
			if topologyRowMatchesFilter(row, filter) {
				matched++
			}
		}
		if matched != want {
			t.Errorf("filter %q matched %d rows, want %d", filter, matched, want)
		}
	}
	if topologyRowMatchesFilter(rows[0], "role:primary") || topologyRowMatchesFilter(rows[1], "type:logical") {
		t.Fatal("filter matched a row outside its role or relationship type")
	}
}

func TestTopologyDashboardFilterKeyboardWorkflow(t *testing.T) {
	a := newFrameApp(80, 24)
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.snapshot = topology.Snapshot{Nodes: []topology.Node{
		{ID: "primary", Label: "primary", Role: topology.RolePrimary, Open: true},
		{ID: "async", Label: "async-standby", Role: topology.RoleStandby, Open: true},
	}}
	d.hasSnapshot, d.modeSelect = true, false
	d.refreshTopologyRows()
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "/", tcell.ModNone))
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "role:standby server:async", tcell.ModNone))
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if len(d.rows) != 1 || d.rows[0].label != "async-standby" || d.filterEditing {
		t.Fatalf("filter editor produced rows=%+v editing=%v", d.rows, d.filterEditing)
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", tcell.ModNone))
	if len(d.rows) != 2 || d.filterText != "" {
		t.Fatalf("Escape did not clear the applied filter: rows=%d filter=%q", len(d.rows), d.filterText)
	}
}

func TestTopologyDashboardSwitchesBetweenTopologyAndObservations(t *testing.T) {
	a := newFrameApp(180, 28)
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.snapshot = topology.Snapshot{Nodes: []topology.Node{
		{ID: "primary", Label: "Primary", Role: topology.RolePrimary, Open: true},
		{ID: "standby", Label: "Standby", Role: topology.RoleStandby, Open: true},
	}, Relationships: []topology.Relationship{{ID: "edge", FromID: "primary", ToID: "standby", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent}}}
	d.hasSnapshot, d.modeSelect = true, false
	d.refreshTopologyRows()
	if d.view != 0 {
		t.Fatalf("default view=%d, want graphical topology (0)", d.view)
	}
	if got := d.topologyTabs().Labels; !slices.Equal(got, []string{"Topology", "Observations", "Diagnostics"}) {
		t.Fatalf("visible tabs=%v", got)
	}
	d.SetBounds(0, 0, 180, 28)
	d.Draw(screenOf(a))
	header := screenText(screenOf(a), 28)
	if strings.Contains(header, "Tree") || strings.Contains(header, "Q close") || !strings.Contains(header, "Ctrl+W close") {
		t.Fatalf("tab/footer text does not match the two-view close contract:\n%s", header)
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "v", tcell.ModNone))
	if d.view != 1 || d.selectedDetail().node == nil {
		t.Fatal("V did not switch from topology to selectable observations")
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "v", tcell.ModNone))
	if d.view != 2 {
		t.Fatal("V did not switch to diagnostics")
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "v", tcell.ModNone))
	if d.view != 0 || d.graphLayout == nil || d.graphSelected == "" {
		t.Fatal("V did not return to the default graphical topology")
	}
}

func TestTopologyCountsInferencesSeparatelyFromWarnings(t *testing.T) {
	d := &TopologyDashboard{snapshot: topology.Snapshot{Relationships: []topology.Relationship{
		{ID: "inferred", Confidence: topology.Inferred, State: topology.LinkCurrent},
		{ID: "unresolved", Confidence: topology.Confirmed, State: topology.LinkUnresolved},
		{ID: "stale", Confidence: topology.Stale, State: topology.LinkStale},
	}}}
	if got := d.topologyInferenceCount(); got != 1 {
		t.Fatalf("inferred count=%d, want 1", got)
	}
	if got := d.topologyWarningCount(); got != 0 {
		t.Fatalf("warning count=%d, want 0; uncertainty alone is not a warning", got)
	}
}

func TestTopologyRegistrationsKeepSameHostDifferentPortsDistinct(t *testing.T) {
	app := newFrameApp(100, 28)
	ports := []int{46153, 51791, 60359}
	for i, port := range ports {
		app.connections = append(app.connections, &db.ServerConn{Opts: config.Connection{
			Host: "127.0.0.1", Port: port, Database: "postgres", User: "postgres", Profile: fmt.Sprintf("ha%d", i+1),
		}})
	}
	d := NewTopologyDashboard(app)
	defer d.Close()
	if len(d.registrations) != len(ports) {
		t.Fatalf("registrations=%d, want %d", len(d.registrations), len(ports))
	}
	ids, routes := map[string]bool{}, map[string]bool{}
	for i, registration := range d.registrations {
		if ids[registration.id] {
			t.Errorf("duplicate registration identity %q", registration.id)
		}
		ids[registration.id] = true
		if want := fmt.Sprintf("127.0.0.1:%d", ports[i]); registration.route != want {
			t.Errorf("registration %q route=%q, want %q", registration.label, registration.route, want)
		}
		if routes[registration.route] {
			t.Errorf("different ports collapsed to route %q", registration.route)
		}
		routes[registration.route] = true
	}
}

// A registration's route is the endpoint a standby reports for it, whatever
// the saved fields leave blank.
func TestTopologyRouteMatchesReportedUpstream(t *testing.T) {
	for _, tc := range []struct {
		name       string
		c          config.Connection
		route      string
		senderHost string
		senderPort int
		match      bool
	}{
		{"blank port", config.Connection{Host: "db1"}, "db1:5432", "db1", 5432, true},
		{"explicit port", config.Connection{Host: "db1", Port: 5433}, "db1:5433", "db1", 5433, true},
		{"other port", config.Connection{Host: "db1"}, "db1:5432", "db1", 5433, false},
		{"IPv6", config.Connection{Host: "::1", Port: 5433}, "[::1]:5433", "::1", 5433, true},
		{"IPv6, blank port", config.Connection{Host: "::1"}, "[::1]:5432", "::1", 5432, true},
		{"socket directory", config.Connection{Host: "/var/run/postgresql"}, "/var/run/postgresql:5432", "/var/run/postgresql", 5432, true},
		{"unresolved service", config.Connection{Service: "db1"}, "service db1", "db1", 5432, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := topologyRoute(&db.ServerConn{Opts: tc.c})
			if route != tc.route {
				t.Errorf("route %q, want %q", route, tc.route)
			}
			s := topology.Snapshot{
				Nodes: []topology.Node{{ID: "primary", Route: route}, {ID: "standby", Route: "db2:5432"}},
				Receivers: []topology.ReceiverObservation{{ObserverID: "standby", PID: 1, Status: "streaming",
					SenderHost: tc.senderHost, SenderPort: tc.senderPort}},
			}
			s.DeriveRelationships()
			if len(s.Relationships) != 1 {
				t.Fatalf("%d relationships, want 1", len(s.Relationships))
			}
			if got := s.Relationships[0].FromID == "primary"; got != tc.match {
				t.Errorf("upstream %q; matched %v, want %v", s.Relationships[0].FromID, got, tc.match)
			}
		})
	}
}

func TestTopologyDiagnosticsReportDuplicateEndpointAndUnresolvedCoverage(t *testing.T) {
	snapshot := topology.Snapshot{
		Nodes: []topology.Node{
			{ID: "first", Label: "First profile", Route: "127.0.0.1:5432"},
			{ID: "second", Label: "Second profile", Route: "127.0.0.1:5432"},
		},
		Relationships: []topology.Relationship{{ID: "missing-peer", FromID: "first", ToID: "unknown:peer", Kind: topology.Physical,
			Confidence: topology.Confirmed, State: topology.LinkUnresolved, Evidence: []string{"receiver reports upstream without a unique registered match"}}},
	}
	rows := topologyDiagnostics(snapshot, nil)
	if len(rows) != 2 {
		t.Fatalf("diagnostics=%+v, want endpoint collision and unresolved relationship", rows)
	}
	if rows[0].severity != "Info" || !strings.Contains(rows[0].explanation, "share one endpoint") {
		t.Fatalf("duplicate endpoint diagnostic=%+v", rows[0])
	}
	if rows[1].severity != "Info" || !strings.Contains(rows[1].explanation, "unresolved") {
		t.Fatalf("missing peer coverage diagnostic=%+v", rows[1])
	}
	separatePorts := topology.Snapshot{Nodes: []topology.Node{
		{ID: "one", Label: "Instance one", Route: "127.0.0.1:46153"},
		{ID: "two", Label: "Instance two", Route: "127.0.0.1:51791"},
	}}
	if got := topologyDiagnostics(separatePorts, nil); len(got) != 0 {
		t.Fatalf("same-host instances on different ports were reported as duplicate: %+v", got)
	}
}

func TestUnresolvedSubscriptionGraphPointsFromUnknownPublisherToSubscriber(t *testing.T) {
	snapshot := topology.Snapshot{
		Nodes: []topology.Node{{ID: "sub", Label: "Subscriber", Open: true, Role: topology.RolePrimary}},
		Relationships: []topology.Relationship{{
			ID: "sub:orders", FromID: "sub", ToID: "unknown:subscription:sub:orders",
			Kind: topology.Logical, Confidence: topology.Confirmed, State: topology.LinkUnresolved,
			Subscription: &topology.SubscriptionObservation{ObserverID: "sub", Name: "orders_sub", Enabled: true},
		}},
	}
	rows := topologyDisplayRows(snapshot)
	if got, want := rows[1].label, "Publisher unknown → Subscriber"; got != want {
		t.Fatalf("subscription label=%q, want %q", got, want)
	}
	if strings.Contains(rows[1].label, "Subscriber →") {
		t.Fatalf("subscription implies reverse replication direction: %q", rows[1].label)
	}
	roots := buildTopologyTree(snapshot, nil, "")
	if len(roots) != 1 || roots[0].label != "Subscriber" || len(roots[0].children) != 1 || roots[0].children[0].row.node != nil {
		t.Fatalf("unresolved publisher projection=%+v; want unknown publisher → subscriber", roots)
	}
	linkRow := roots[0].row
	if linkRow.node.Role != topology.RolePrimary || linkRow.logicalRole != "subscriber" {
		t.Fatalf("subscriber roles not kept distinct: physical=%s logical=%q", linkRow.node.Role, linkRow.logicalRole)
	}
	if got := semanticRoles(linkRow, false); !slices.Equal(got, []string{"LOGICAL SUBSCRIBER"}) {
		t.Fatalf("subscriber card roles=%q", got)
	}
	detail := strings.Join(topologyDetailLines(rows[1]), "\n")
	for _, want := range []string{"Direction · Publisher unknown → Subscriber", "Logical roles · publisher unknown · subscriber observed", "Subscription · orders_sub · enabled"} {
		if !strings.Contains(detail, want) {
			t.Errorf("subscription detail %q lacks %q", detail, want)
		}
	}
}

func TestTopologyQIsNotA_CloseBindingAndCtrlWClosesPanel(t *testing.T) {
	a := newFrameApp(100, 28)
	a.connections = []*db.ServerConn{{Opts: config.Connection{Host: "registered"}}}
	d := NewTopologyDashboard(a)
	idx := a.panels.AddPanel(d)
	a.panels.SetActiveIndex(idx)
	a.focusPanels()
	a.handleKey(tcell.NewEventKey(tcell.KeyRune, "q", tcell.ModNone))
	if a.panels.ActivePanel() != d {
		t.Fatal("plain Q unexpectedly closed the dashboard")
	}
	a.handleKey(tcell.NewEventKey(tcell.KeyCtrlW, "", tcell.ModNone))
	if a.panels.ActivePanel() == d {
		t.Fatal("standard Ctrl+W did not close the dashboard")
	}
}

func TestTopologyRelationshipDetailShowsEvidenceAndAmbiguousCandidates(t *testing.T) {
	relationship := &topology.Relationship{
		FromID: "publisher", ToID: "unknown:publisher:sender:9", Kind: topology.Logical,
		Confidence: topology.Confirmed, State: topology.LinkUnresolved,
		Candidates: []string{"subscriber-a", "subscriber-b"},
		Evidence:   []string{"server reported sender session", "slot name matches two registered subscriptions"},
		FirstSeen:  time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
	}
	lines := topologyDetailLines(topologyDisplayRow{relationship: relationship, fromLabel: "Publisher", toLabel: "Unknown peer reported by publisher", candidateLabels: []string{"Playground Sub1", "Playground Sub2"}})
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"Direction · Publisher → Unknown peer reported by publisher", "Evidence · confirmed_observation", "Replication · logical · unresolved", "Candidates · Playground Sub1, Playground Sub2", "Evidence · server reported sender session", "Evidence · slot name matches two registered subscriptions"} {
		if !strings.Contains(joined, want) {
			t.Errorf("relationship detail %q lacks %q", joined, want)
		}
	}
	if strings.Contains(joined, "Confirmed peer") {
		t.Fatalf("server observation was presented as confirmed peer identity: %s", joined)
	}
}

func TestTopologyConnectionErrorsAreNavigableRows(t *testing.T) {
	snapshot := topology.Snapshot{
		Nodes:  []topology.Node{{ID: "registered-id", Label: "restricted standby", Open: false}},
		Errors: []topology.ConnectionError{{ConnectionID: "registered-id", State: topology.ResultClosed, Message: "registered connection is closed"}},
	}
	rows := topologyDisplayRows(snapshot)
	if len(rows) != 2 || rows[1].kind != "Collection error" || rows[1].label != "restricted standby" {
		t.Fatalf("connection error rows=%+v", rows)
	}
	detail := strings.Join(topologyDetailLines(rows[1]), "\n")
	if !strings.Contains(detail, "Monitoring · connection_closed") || !strings.Contains(detail, "Error · registered connection is closed") {
		t.Fatalf("collection error detail=%q", detail)
	}
}

func TestTopologyDashboardShowsRoleChangesAndRestrictedVisibility(t *testing.T) {
	n := &topology.Node{
		ID: "registered:async", Label: "async-standby", Open: true, Role: topology.RolePrimary,
		Results: map[topology.Family]topology.FamilyResult{
			topology.FamilySenders:  {State: topology.ResultHidden},
			topology.FamilyReceiver: {State: topology.ResultHidden},
		},
	}
	rows := topologyDisplayRows(topology.Snapshot{Nodes: []topology.Node{*n}})
	if len(rows) != 1 || rows[0].status != "monitoring connected · monitoring details restricted" {
		t.Fatalf("promoted restricted node row=%+v", rows)
	}
	detail := strings.Join(topologyDetailLines(rows[0]), "\n")
	if !strings.Contains(detail, "Roles · physical primary · logical none observed") || !strings.Contains(detail, "Monitoring · connected") || !strings.Contains(detail, "Access · some monitoring details restricted") {
		t.Fatalf("role/restriction detail=%q", detail)
	}
}

func TestTopologyDashboardRequiresExplicitRegisteredSubset(t *testing.T) {
	a := newFrameApp(80, 24)
	a.connections = []*db.ServerConn{
		{Opts: config.Connection{Host: "primary"}},
		{Opts: config.Connection{Host: "standby"}},
	}
	d := NewTopologyDashboard(a)
	defer d.Close()
	if !d.modeSelect || d.hasSnapshot || d.collecting {
		t.Fatalf("dashboard started collection without explicit input: modeSelect=%v snapshot=%v collecting=%v", d.modeSelect, d.hasSnapshot, d.collecting)
	}
	if got := d.selectedConnections(); len(got) != 0 {
		t.Fatalf("initial selected subset=%d, want 0", len(got))
	}
	d.grid.SetSelectedRow(1)
	d.toggleSelectedRow()
	got := d.selectedConnections()
	if len(got) != 1 || got[0].Label != "standby" || got[0].Open || got[0].Reader != nil {
		t.Fatalf("selected subset=%+v registration=%+v server=%v open=%v; want only the registered, disconnected standby and no dialable reader", got, d.registrations[1], d.registrations[1].conn.Server, d.registrations[1].conn.IsOpen())
	}
}

func TestTopologyRefreshDiscoversAdditionAndPreservesSubsetAcrossRemovalAndReconnect(t *testing.T) {
	selected := &db.ServerConn{Opts: config.Connection{Host: "primary", Port: 5432, Name: "primary"}}
	other := &db.ServerConn{Opts: config.Connection{Host: "standby", Port: 5432, Name: "standby"}}
	a := newFrameApp(80, 24)
	a.connections = []*db.ServerConn{selected, other}
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.grid.SetSelectedRow(0)
	d.toggleSelectedRow()
	d.modeSelect = false
	newEdge := &db.ServerConn{Opts: config.Connection{Host: "edge2", Port: 5432, Name: "edge2"}}
	a.connections = []*db.ServerConn{selected, other, newEdge}
	d.refreshRegistrations(nil)
	if len(d.registrations) != 3 || d.newRegistrations != 1 {
		t.Fatalf("inventory refresh has %d registrations and %d additions, want 3 and 1", len(d.registrations), d.newRegistrations)
	}
	if !d.registrations[0].selected || d.registrations[1].selected || d.registrations[2].selected {
		t.Fatalf("explicit subset changed after addition: %+v", []bool{d.registrations[0].selected, d.registrations[1].selected, d.registrations[2].selected})
	}
	// A removed registration disappears from collection; its selection key is
	// retained so a replacement ServerConn for the same saved profile rejoins.
	a.connections = []*db.ServerConn{other, newEdge}
	d.refreshRegistrations(nil)
	if len(d.registrations) != 2 {
		t.Fatalf("removed registration remained in live inventory: %d", len(d.registrations))
	}
	d.snapshot = topology.Snapshot{Nodes: []topology.Node{{ID: "old-primary", Label: "primary"}}, Relationships: []topology.Relationship{{ID: "old-link", FromID: "old-primary", ToID: "old-peer", Kind: topology.Physical, State: topology.LinkCurrent}}}
	d.hasSnapshot = true
	d.beginCollection()
	if !d.stale || d.snapshot.Relationships[0].State != topology.LinkStale {
		t.Fatal("removing the last selected registration left the previous sample current")
	}
	reconnected := &db.ServerConn{Opts: selected.Opts}
	a.connections = []*db.ServerConn{reconnected, other, newEdge}
	d.refreshRegistrations(nil)
	if !d.registrations[0].selected || d.registrations[2].selected {
		t.Fatalf("reconnection did not restore only the prior selection: %+v", d.registrations)
	}
}

func TestTopologyAllConnectionsModeIncludesNewConnectedRegistrations(t *testing.T) {
	makeConn := func(name string) *db.ServerConn {
		return &db.ServerConn{Opts: config.Connection{Host: name, Port: 5432, Name: name}, Server: &pgmo.Server{}}
	}
	a := newFrameApp(80, 24)
	a.connections = []*db.ServerConn{makeConn("primary"), makeConn("standby")}
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "a", tcell.ModNone))
	if !d.monitorAll || d.selectedCount() != 2 {
		t.Fatalf("all-connections selection=%+v, mode=%v", d.registrations, d.monitorAll)
	}
	a.connections = append(a.connections, makeConn("edge2"))
	d.refreshRegistrations(nil)
	if len(d.selectedConnections()) != 3 || d.newRegistrations != 1 {
		t.Fatalf("new connected registration was not included: selected=%d additions=%d", len(d.selectedConnections()), d.newRegistrations)
	}
	for _, conn := range d.selectedConnections() {
		if strings.Contains(conn.ID, "discovered") {
			t.Fatalf("collector was given an unregistered endpoint: %+v", conn)
		}
	}
}

func TestTopologyViewportMouseKeyboardAndResize(t *testing.T) {
	a := newFrameApp(100, 32)
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.modeSelect = false
	d.bounds = core.Rect{X: 0, Y: 0, W: 24, H: 16}
	d.panes.SetBounds(0, 0, 24, 16)
	d.graphCanvas = core.Rect{X: 0, Y: 4, W: 20, H: 9}
	d.graphViewport = core.Viewport{View: d.graphCanvas, ContentW: 60, ContentH: 80, BarsInside: true}
	d.graphLayout = &topologyGraphLayout{tiles: []topologyGraphTile{{item: &topologyTreeItem{key: "server:selected", row: topologyDisplayRow{node: &topology.Node{ID: "selected"}}}, rect: core.Rect{X: 0, Y: 0, W: 20, H: 5}}}, byKey: map[string]int{"server:selected": 0}}
	d.graphSelected = "server:selected"
	if !d.HandleMouse(tcell.NewEventMouse(19, 8, tcell.Button1, tcell.ModNone)) {
		t.Fatal("click on vertical scrollbar track was not handled")
	}
	startY := d.graphViewport.Y
	if startY <= 0 || !d.graphViewport.Dragging() {
		t.Fatalf("scrollbar track click did not move and latch: offset=%d dragging=%v", startY, d.graphViewport.Dragging())
	}
	if !d.HandleMouse(tcell.NewEventMouse(19, 11, tcell.Button1, tcell.ModNone)) || d.graphViewport.Y <= startY {
		t.Fatalf("vertical scrollbar drag did not advance: start=%d now=%d", startY, d.graphViewport.Y)
	}
	d.HandleMouse(tcell.NewEventMouse(19, 11, tcell.ButtonNone, tcell.ModNone))
	if d.graphViewport.Dragging() {
		t.Fatal("scrollbar release left the drag latched")
	}
	beforeWheel := d.graphViewport.Y
	d.HandleMouse(tcell.NewEventMouse(8, 6, tcell.WheelDown, tcell.ModNone))
	if d.graphViewport.Y <= beforeWheel {
		t.Fatal("mouse wheel did not scroll the topology canvas")
	}
	afterWheel := d.graphViewport.Y
	beforeHorizontal := d.graphViewport.X
	d.HandleMouse(tcell.NewEventMouse(8, 6, tcell.WheelRight, tcell.ModNone))
	if d.graphViewport.X <= beforeHorizontal {
		t.Fatal("horizontal mouse wheel did not scroll the topology canvas")
	}
	if !d.handleGraphKey(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModCtrl)) || d.graphViewport.X <= beforeHorizontal+core.WheelCells {
		t.Fatal("Ctrl+Right did not scroll the graph horizontally")
	}
	afterHorizontal := d.graphViewport.X
	d.HandleMouse(tcell.NewEventMouse(8, 15, tcell.WheelDown, tcell.ModNone))
	if d.graphViewport.Y != afterWheel || d.graphViewport.X != afterHorizontal {
		t.Fatal("scrolling Selected Details moved the topology viewport")
	}
	if !d.graphViewport.ScrollTo(20, 30) {
		t.Fatal("test setup failed to reach viewport bounds")
	}
	if !d.graphViewport.ScrollTo(0, 0) || d.graphViewport.X != 0 || d.graphViewport.Y != 0 {
		t.Fatal("viewport failed to return to the top-left boundary")
	}
}

func TestTopologyViewportKeyboardPagesAndTerminalResize(t *testing.T) {
	a := newFrameApp(120, 40)
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.modeSelect = false
	nodes := make([]topology.Node, 16)
	links := make([]topology.Relationship, 15)
	for i := range nodes {
		nodes[i] = topology.Node{ID: fmt.Sprintf("node-%02d", i), Label: fmt.Sprintf("node-%02d", i), Open: true, Role: topology.RoleStandby}
		if i > 0 {
			links[i-1] = topology.Relationship{ID: fmt.Sprintf("edge-%02d", i), FromID: nodes[i-1].ID, ToID: nodes[i].ID, Kind: topology.Physical, State: topology.LinkCurrent, Confidence: topology.Confirmed}
		}
	}
	d.snapshot = topology.Snapshot{Nodes: nodes, Relationships: links}
	d.hasSnapshot = true
	d.semanticView, d.semanticOrientation = "physical", "vertical"
	d.refreshTopologyRows()
	d.SetBounds(0, 0, 80, 16)
	if d.graphViewport.MaxY() == 0 {
		t.Fatal("fixture: nothing to scroll")
	}
	d.graphViewport.ScrollTo(d.graphViewport.MaxX(), d.graphViewport.MaxY())
	for _, key := range []tcell.Key{tcell.KeyPgDn, tcell.KeyEnd} {
		if !d.handleGraphKey(tcell.NewEventKey(key, "", tcell.ModNone)) {
			t.Fatalf("key %v was not handled", key)
		}
	}
	if d.graphViewport.Y != d.graphViewport.MaxY() {
		t.Fatalf("End offset=%d, want maximum %d", d.graphViewport.Y, d.graphViewport.MaxY())
	}
	d.handleGraphKey(tcell.NewEventKey(tcell.KeyHome, "", tcell.ModNone))
	if d.graphViewport.X != 0 || d.graphViewport.Y != 0 {
		t.Fatalf("Home offset=(%d,%d), want origin", d.graphViewport.X, d.graphViewport.Y)
	}
	d.SetBounds(0, 0, 36, 10)
	if d.graphViewport.X > d.graphViewport.MaxX() || d.graphViewport.Y > d.graphViewport.MaxY() {
		t.Fatalf("terminal resize left viewport out of bounds: (%d,%d) max=(%d,%d)", d.graphViewport.X, d.graphViewport.Y, d.graphViewport.MaxX(), d.graphViewport.MaxY())
	}
}

func TestTopologyRegistrationLabelPrefersObjectExplorerProfileName(t *testing.T) {
	sc := &db.ServerConn{Opts: config.Connection{Host: "127.0.0.1", Port: 5432, User: "postgres", Database: "playground"}}
	if got := topologyRegistrationLabel(sc, "playground-primary"); got != "playground-primary" {
		t.Fatalf("registered label = %q, want Object Explorer name", got)
	}
	if got := topologyRegistrationLabel(sc, ""); strings.Contains(got, "playground-primary") {
		t.Fatalf("fallback label unexpectedly fabricated profile name: %q", got)
	}
}

func TestTopologyNodeDetailsGroupRegistrationRolesAndMonitoring(t *testing.T) {
	row := topologyDisplayRow{
		label: "playground-primary", userName: "postgres",
		logicalRole: "none observed", replicationStatus: "no relationship observed",
		node: &topology.Node{Route: "127.0.0.1:56632", Version: "18.7", Role: topology.RoleUnknown, Open: true},
	}
	lines := topologyDetailLines(row)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"Registration · playground-primary · 127.0.0.1:56632 · postgres", "Roles · physical unknown · logical none observed", "Monitoring · connected", "Server · PostgreSQL 18.7"} {
		if !strings.Contains(joined, want) {
			t.Errorf("details %q lack %q", joined, want)
		}
	}
}

func TestTopologyDashboardRepeatedOpenCloseKeepsCallerConnection(t *testing.T) {
	a := newFrameApp(80, 24)
	sc := &db.ServerConn{Opts: config.Connection{Host: "registered"}}
	a.connections = []*db.ServerConn{sc}
	for range 10 {
		a.showTopologyDashboard()
		d, ok := a.panels.ActivePanel().(*TopologyDashboard)
		if !ok {
			t.Fatal("opening topology did not activate its panel")
		}
		a.handleKey(tcell.NewEventKey(tcell.KeyCtrlW, "", tcell.ModNone))
		if a.panels.ActivePanel() == d {
			t.Fatal("Ctrl+W left a repeated topology panel open")
		}
		if !sc.IsOpen() {
			t.Fatal("closing topology changed caller-owned connection state")
		}
	}
}

// A terminal far narrower than a card still draws the graph, and Tab selects.
func TestTopologyDashboardRendersNarrowTerminalAndSelects(t *testing.T) {
	a := newFrameApp(20, 12)
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.snapshot = topology.Snapshot{Nodes: []topology.Node{
		{ID: "long", Label: "A very long registered database name", Role: topology.RolePrimary, Open: true},
		{ID: "offline", Label: "offline", Role: topology.RoleUnknown, Open: false},
	}}
	d.hasSnapshot = true
	d.modeSelect = false
	d.refreshTopologyRows()
	d.SetBounds(0, 0, 20, 12)
	d.Draw(screenOf(a))
	if d.shownZone() != topologyGraphZone || !strings.Contains(screenOf(a).Snapshot(), "┌") && !strings.Contains(screenOf(a).Snapshot(), "╔") {
		t.Fatalf("no card on a narrow terminal:\n%s", screenOf(a).Snapshot())
	}
	if got := d.selectedDetail().node; got == nil || got.ID != "long" {
		t.Fatalf("initial selection=%+v, want long", got)
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if got := d.selectedDetail().node; got == nil || got.ID != "offline" {
		t.Fatalf("selection after Tab=%+v, want offline", got)
	}
	d.Draw(screenOf(a))
}

func TestTopologyDashboardPreservesSelectedRelationshipAcrossRefreshReordering(t *testing.T) {
	a := newFrameApp(80, 24)
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.snapshot = topology.Snapshot{
		Nodes:         []topology.Node{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}},
		Relationships: []topology.Relationship{{ID: "a/b", FromID: "a", ToID: "b", Kind: topology.Physical}},
	}
	d.hasSnapshot, d.modeSelect = true, false
	d.setView(1)
	d.refreshTopologyRows()
	d.grid.SetSelectedRow(2)
	d.snapshot.Nodes = append([]topology.Node{{ID: "new", Label: "New node"}}, d.snapshot.Nodes...)
	d.refreshTopologyRows()
	if got := d.selectedDetail().relationship; got == nil || got.ID != "a/b" {
		t.Fatalf("refresh changed selected relationship: row=%d detail=%+v", d.grid.SelectedRow(), got)
	}
}

func TestTopologyTreeBuildsNestedPhysicalLogicalAndCycleSafeHierarchy(t *testing.T) {
	snapshot := topology.Snapshot{
		Nodes: []topology.Node{
			{ID: "primary", Label: "configured primary", Role: topology.RolePrimary, Open: true},
			{ID: "async", Label: "async", Role: topology.RoleStandby, Open: true},
			{ID: "cascade", Label: "cascade", Role: topology.RoleStandby, Open: true},
			{ID: "sub", Label: "subscriber", Role: topology.RolePrimary, Open: true},
			{ID: "island", Label: "isolated", Role: topology.RoleUnknown, Open: false},
		},
		Relationships: []topology.Relationship{
			{ID: "p-a", FromID: "primary", ToID: "async", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent, Sender: &topology.SenderObservation{SyncState: "sync"}},
			{ID: "a-c", FromID: "async", ToID: "cascade", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent, Sender: &topology.SenderObservation{SyncState: "async"}},
			{ID: "p-s", FromID: "primary", ToID: "sub", Kind: topology.Logical, Confidence: topology.Inferred, State: topology.LinkCurrent},
			{ID: "c-a", FromID: "cascade", ToID: "async", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent},
			{ID: "p-u", FromID: "primary", ToID: "unknown:sender", Kind: topology.Physical, Confidence: topology.Confirmed, State: topology.LinkUnresolved},
			{ID: "p-amb", FromID: "primary", ToID: "unknown:ambiguous", Kind: topology.Logical, Confidence: topology.Confirmed, State: topology.LinkUnresolved, Candidates: []string{"sub", "island"}},
		},
	}
	roots := buildTopologyTree(snapshot, map[string]string{"primary": "Playground Primary"}, "")
	if len(roots) != 2 || roots[0].label != "Playground Primary" || roots[1].label != "isolated" {
		t.Fatalf("roots=%+v; want registered-name primary plus disconnected component", roots)
	}
	primary := roots[0]
	if len(primary.children) != 4 {
		t.Fatalf("primary children=%d, want physical standby, logical subscriber, unknown peer and ambiguous peer", len(primary.children))
	}
	if !strings.Contains(primary.children[0].label, "physical sync · INFERRED") || primary.children[0].label[:5] != "async" {
		t.Fatalf("sync standby branch=%q", primary.children[0].label)
	}
	async := primary.children[0]
	if len(async.children) != 1 || !strings.Contains(async.children[0].label, "cascade · physical async · INFERRED") {
		t.Fatalf("cascade was not nested below async: %+v", async.children)
	}
	if len(async.children[0].children) != 1 || !strings.Contains(async.children[0].children[0].label, "Link to existing node") {
		t.Fatalf("cycle back-edge was not represented as a link leaf: %+v", async.children[0].children)
	}
	if !strings.Contains(primary.children[1].label, "logical · INFERRED") || !strings.Contains(primary.children[3].label, "Unknown peer · physical · OBSERVED") {
		t.Fatalf("logical or unknown-peer branch missing: %+v", primary.children)
	}
	if !strings.Contains(primary.children[2].label, "Ambiguous logical peer") || len(primary.children[2].children) != 2 || !strings.Contains(primary.children[2].children[0].label, "Candidate only") {
		t.Fatalf("ambiguous relationship was not kept separate: %+v", primary.children[2])
	}
}

func TestTopologyTreeIgnoresStaleReverseEdgesAndKeepsCurrentPrimaryRoot(t *testing.T) {
	snapshot := topology.Snapshot{Nodes: []topology.Node{
		{ID: "ha1", Label: "ha1", Role: topology.RoleStandby},
		{ID: "ha2", Label: "ha2", Role: topology.RolePrimary},
		{ID: "ha3", Label: "ha3", Role: topology.RoleStandby},
	}, Relationships: []topology.Relationship{
		{ID: "ha2-ha1", FromID: "ha2", ToID: "ha1", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent},
		{ID: "ha2-ha3", FromID: "ha2", ToID: "ha3", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent},
		{ID: "old-ha3-ha2", FromID: "ha3", ToID: "ha2", Kind: topology.Physical, Confidence: topology.Stale, State: topology.LinkStale,
			StaleAt: time.Date(2026, 12, 19, 12, 0, 0, 0, time.Local),
			Sender:  &topology.SenderObservation{ObserverID: "ha3"}},
	}}
	roots := buildTopologyTree(snapshot, nil, "")
	if len(roots) != 1 || roots[0].row.node.ID != "ha2" {
		t.Fatalf("tree root=%v, want current primary ha2", topologyTreeRootIDs(roots))
	}
	d := topologyGraphFixture(snapshot.Nodes, snapshot.Relationships)
	if len(d.graphLayout.edges) != 2 {
		t.Fatalf("graph edges=%d, want only two current sender edges: %+v", len(d.graphLayout.edges), d.graphLayout.edges)
	}
	seen := map[string]bool{}
	for _, edge := range d.graphLayout.edges {
		if edge.item.row.relationship == nil {
			t.Fatalf("edge has no relationship metadata: %+v", edge)
		}
		rel := edge.item.row.relationship
		seen[rel.ID] = true
		if rel.FromID != "ha2" || rel.ToID == "ha2" || rel.State != topology.LinkCurrent {
			t.Fatalf("graph edge points against the observed sender direction: %+v", rel)
		}
	}
	if !seen["ha2-ha1"] || !seen["ha2-ha3"] || seen["old-ha3-ha2"] {
		t.Fatalf("current/stale graph edge set=%v", seen)
	}
	var staleItem *topologyTreeItem
	var find func([]*topologyTreeItem)
	find = func(items []*topologyTreeItem) {
		for _, item := range items {
			if item.key == "stale:old-ha3-ha2" {
				staleItem = item
			}
			find(item.children)
		}
	}
	find(roots)
	if staleItem == nil || !strings.Contains(staleItem.label, "STALE") || !strings.Contains(strings.Join(staleItem.row.detailLines, "\n"), "Stale since") {
		t.Fatalf("historical relationship is not separately dated and marked stale: %+v", staleItem)
	}
}

func topologyTreeRootIDs(roots []*topologyTreeItem) []string {
	ids := make([]string, 0, len(roots))
	for _, root := range roots {
		if root.row.node != nil {
			ids = append(ids, root.row.node.ID)
		}
	}
	return ids
}

func TestTopologyGraphPreservesBidirectionalLogicalEdges(t *testing.T) {
	snapshot := topology.Snapshot{Nodes: []topology.Node{{ID: "east", Label: "east", Role: topology.RolePrimary}, {ID: "west", Label: "west", Role: topology.RolePrimary}}, Relationships: []topology.Relationship{
		{ID: "east-west", FromID: "east", ToID: "west", Kind: topology.Logical, Confidence: topology.Inferred, State: topology.LinkCurrent},
		{ID: "west-east", FromID: "west", ToID: "east", Kind: topology.Logical, Confidence: topology.Inferred, State: topology.LinkCurrent},
	}}
	d := topologyGraphFixture(snapshot.Nodes, snapshot.Relationships)
	d.semanticView = "logical"
	d.graphCanvas = core.Rect{W: 160, H: 40}
	d.rebuildTopologyGraph()
	if len(d.graphLayout.tiles) != 2 || len(d.graphLayout.edges) != 2 {
		t.Fatalf("bidirectional graph has %d tiles and %d directed edges, want 2 each", len(d.graphLayout.tiles), len(d.graphLayout.edges))
	}
	ends := map[topoview.Point]rune{}
	for _, edge := range d.graphLayout.edges {
		if len(edge.Path) < 2 {
			t.Fatalf("%s has no route", edge.item.row.relationship.ID)
		}
		ends[edge.Path[len(edge.Path)-1]] = 0
	}
	if len(ends) != 2 {
		t.Fatalf("reciprocal edges end on one cell: %v", ends)
	}
	screen := screenOf(newFrameApp(160, 40))
	d.drawTopologyGraph(screen)
	for p := range ends {
		x, y := d.graphViewport.ToScreen(p.X, p.Y)
		if ch := screen.RuneAt(x, y); !strings.ContainsRune("▶◀▲▼", ch) {
			t.Errorf("no arrowhead at %v: %q", p, ch)
		}
	}
}

func TestTopologyGraphRecalculatesAcrossRepeatedPrimaryTransitions(t *testing.T) {
	previous := topology.Snapshot{}
	for i := 0; i < 8; i++ {
		primary, standby := "ha1", "ha2"
		if i%2 == 1 {
			primary, standby = standby, primary
		}
		at := time.Date(2026, 12, 19, 13, i, 0, 0, time.UTC)
		current := topology.Snapshot{CompletedAt: at, Nodes: []topology.Node{
			{ID: "ha1", Label: "ha1", Role: topology.RoleStandby},
			{ID: "ha2", Label: "ha2", Role: topology.RoleStandby},
		}, Relationships: []topology.Relationship{{ID: "edge-" + primary, FromID: primary, ToID: standby,
			Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent,
			Sender: &topology.SenderObservation{ObserverID: primary}}}}
		for j := range current.Nodes {
			if current.Nodes[j].ID == primary {
				current.Nodes[j].Role = topology.RolePrimary
			}
		}
		if i > 0 {
			current = topology.MarkUnobservedAsStale(previous, current)
		}
		roots := buildTopologyTree(current, nil, "")
		if len(roots) == 0 || roots[0].row.node == nil || roots[0].row.node.ID != primary {
			t.Fatalf("transition %d root=%v, want current primary %s", i, topologyTreeRootIDs(roots), primary)
		}
		d := topologyGraphFixture(current.Nodes, current.Relationships)
		if len(d.graphLayout.edges) != 1 || d.graphLayout.edges[0].item.row.relationship.FromID != primary {
			t.Fatalf("transition %d graph edges=%+v, want only %s → %s", i, d.graphLayout.edges, primary, standby)
		}
		stale := 0
		for _, relationship := range current.Relationships {
			if relationship.State == topology.LinkStale {
				stale++
			}
		}
		if stale > 1 {
			t.Fatalf("transition %d accumulated duplicate history: %d stale rows", i, stale)
		}
		previous = current
	}
}

func TestTopologyGraphDrawsReverseArrowTowardRelationshipTarget(t *testing.T) {
	a := newFrameApp(80, 24)
	d := &TopologyDashboard{semanticView: "overview", graphCanvas: core.Rect{W: 80, H: 10}}
	edge := topologyGraphEdge{
		Edge: topoview.Edge{Path: []topoview.Point{{X: 50, Y: 2}, {X: 25, Y: 2}}},
		item: &topologyTreeItem{row: topologyDisplayRow{relationship: &topology.Relationship{Kind: topology.Logical, Confidence: topology.Inferred, State: topology.LinkCurrent}}},
	}
	d.drawSemanticEdge(screenOf(a), edge, theme.Active(), false)
	d.drawSemanticEdge(screenOf(a), edge, theme.Active(), true)
	row := screenOf(a).Row(2)
	if !strings.Contains(row, "◀") || strings.Contains(row, "▶") {
		t.Fatalf("reverse relationship arrow=%q, want left-pointing target arrow", row)
	}
}

func TestTopologyTreeFilterKeepsAncestorsAndRegisteredLabels(t *testing.T) {
	snapshot := topology.Snapshot{
		Nodes: []topology.Node{{ID: "p", Label: "primary", Role: topology.RolePrimary}, {ID: "a", Label: "async", Role: topology.RoleStandby}, {ID: "c", Label: "cascade", Role: topology.RoleStandby}},
		Relationships: []topology.Relationship{
			{ID: "p-a", FromID: "p", ToID: "a", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent},
			{ID: "a-c", FromID: "a", ToID: "c", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent},
		},
	}
	roots := buildTopologyTree(snapshot, map[string]string{"p": "Object Explorer Primary"}, "server:cascade")
	if len(roots) != 1 || len(roots[0].children) != 1 || len(roots[0].children[0].children) != 1 {
		t.Fatalf("filter lost an ancestor: %+v", roots)
	}
	if roots[0].label != "Object Explorer Primary" {
		t.Fatalf("registered Object Explorer name not used: %q", roots[0].label)
	}
}

func TestTopologyDashboardDetailFields(t *testing.T) {
	a := newFrameApp(120, 32)
	d := NewTopologyDashboard(a)
	defer d.Close()
	at := time.Now()
	d.snapshot = topology.Snapshot{
		Nodes:         []topology.Node{{ID: "p", Label: "Primary", Role: topology.RolePrimary, Open: true}, {ID: "s", Label: "Standby", Role: topology.RoleStandby, Open: true}},
		Relationships: []topology.Relationship{{ID: "edge", FromID: "p", ToID: "s", Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent, FirstSeen: at, Evidence: []string{"matched unique physical slot"}}},
	}
	d.hasSnapshot, d.modeSelect = true, false
	d.refreshTopologyRows()
	d.SetBounds(0, 0, 120, 32)
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "p", tcell.ModNone))
	d.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	d.Draw(screenOf(a))
	lines := d.semanticDetails(topologyDetailLines(d.selectedDetail()))
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "Registration · Standby") || !strings.Contains(joined, "Direction · Primary → Standby") || !strings.Contains(joined, "Evidence · inferred_match") {
		t.Fatalf("selected server/edge details=%q", joined)
	}
	if strings.Contains(joined, "Kind: physical · Confidence:") {
		t.Fatalf("detail fields were joined onto one line: %q", joined)
	}
}

func TestTopologyDashboardMarksRetainedSnapshotStaleAfterFailedRefresh(t *testing.T) {
	previous := topology.Snapshot{
		Nodes:         []topology.Node{{ID: "primary", Label: "Primary", Role: topology.RolePrimary}},
		Relationships: []topology.Relationship{{ID: "primary/physical/1/2", FromID: "primary", ToID: "unknown:primary:sender:1:2", Kind: topology.Physical, Confidence: topology.Confirmed, State: topology.LinkUnresolved, Evidence: []string{"server observation"}}},
	}
	got := markTopologySnapshotStale(previous, fmt.Errorf("refresh canceled"))
	if got.Relationships[0].State != topology.LinkStale || got.Relationships[0].Confidence != topology.Stale {
		t.Fatalf("failed refresh retained current-looking relationship: %+v", got.Relationships[0])
	}
	if !strings.Contains(strings.Join(got.Relationships[0].Evidence, " "), "refresh failed") {
		t.Fatalf("stale evidence does not explain failed refresh: %+v", got.Relationships[0].Evidence)
	}
	if previous.Relationships[0].State != topology.LinkUnresolved || len(previous.Relationships[0].Evidence) != 1 {
		t.Fatalf("marking stale mutated the last successful snapshot: %+v", previous.Relationships[0])
	}
}

type topologyBlockingReader struct {
	started  chan struct{}
	canceled chan struct{}
}

func (r *topologyBlockingReader) Info(ctx context.Context) (*pgmo.ServerInfo, error) {
	close(r.started)
	<-ctx.Done()
	close(r.canceled)
	return nil, ctx.Err()
}
func (*topologyBlockingReader) RecoveryStatus(context.Context) (*pgmo.RecoveryStatus, error) {
	return nil, nil
}
func (*topologyBlockingReader) WALSenders(context.Context) ([]*pgmo.WALSender, error) {
	return nil, nil
}
func (*topologyBlockingReader) ReplicationSlots(context.Context) ([]*pgmo.ReplicationSlot, error) {
	return nil, nil
}
func (*topologyBlockingReader) WALReceiver(context.Context) (*pgmo.WALReceiver, error) {
	return nil, nil
}
func (*topologyBlockingReader) Subscriptions(context.Context, pgmo.ObjectFilter) ([]*pgmo.Subscription, error) {
	return nil, nil
}
func (*topologyBlockingReader) SubscriptionWorkers(context.Context) ([]*pgmo.SubscriptionWorker, error) {
	return nil, nil
}

func TestTopologyDashboardCloseCancelsPassWithoutClosingConnection(t *testing.T) {
	a := newFrameApp(80, 24)
	sc := &db.ServerConn{Opts: config.Connection{Host: "registered"}}
	a.connections = []*db.ServerConn{sc}
	d := NewTopologyDashboard(a)
	idx := a.panels.AddPanel(d)
	a.panels.SetActiveIndex(idx)
	a.focusPanels()
	reader := &topologyBlockingReader{started: make(chan struct{}), canceled: make(chan struct{})}
	d.registrations[0].selected = true
	d.registrations[0].reader = reader
	d.beginCollection()
	select {
	case <-reader.started:
	case <-time.After(uiTimeout):
		t.Fatal("collection did not reach the blocking registered reader")
	}
	d.beginCollection()
	a.handleKey(tcell.NewEventKey(tcell.KeyCtrlW, "", tcell.ModNone))
	select {
	case <-reader.canceled:
	case <-time.After(uiTimeout):
		t.Fatal("dashboard closure did not cancel the active collection")
	}
	if !sc.IsOpen() {
		t.Fatal("dashboard closure closed its caller-owned ServerConn")
	}
	if a.panels.ActivePanel() == d {
		t.Fatal("Ctrl+W did not close the topology dashboard panel")
	}
}

func TestTopologyDashboardRendersSyntheticInventories(t *testing.T) {
	for _, count := range []int{50, 250, 500} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			a := newFrameApp(120, 40)
			d := NewTopologyDashboard(a)
			nodes := make([]topology.Node, count)
			links := make([]topology.Relationship, count-1)
			for i := range nodes {
				nodes[i] = topology.Node{ID: fmt.Sprintf("registered:%03d", i), Label: fmt.Sprintf("synthetic-server-%03d", i), Open: true, Role: topology.RoleStandby}
				if i > 0 {
					links[i-1] = topology.Relationship{ID: fmt.Sprintf("link:%03d", i), FromID: nodes[i-1].ID, ToID: nodes[i].ID, Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent}
				}
			}
			d.snapshot = topology.Snapshot{Nodes: nodes, Relationships: links, CompletedAt: time.Now()}
			d.hasSnapshot, d.modeSelect = true, false
			d.refreshTopologyRows()
			d.SetBounds(0, 0, 120, 40)
			started := time.Now()
			d.Draw(screenOf(a))
			t.Logf("rendered %d registered nodes and %d links in %s", len(nodes), len(links), time.Since(started))
			if len(d.rows) != count*2-1 {
				t.Fatalf("visible row model has %d entries, want %d", len(d.rows), count*2-1)
			}
			d.Close()
		})
	}
}

func BenchmarkTopologyDashboardRender(b *testing.B) {
	for _, count := range []int{50, 250, 500} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			a := newFrameApp(120, 40)
			d := NewTopologyDashboard(a)
			nodes := make([]topology.Node, count)
			links := make([]topology.Relationship, count-1)
			for i := range nodes {
				nodes[i] = topology.Node{ID: fmt.Sprintf("registered:%03d", i), Label: fmt.Sprintf("synthetic-server-%03d", i), Open: true, Role: topology.RoleStandby}
				if i > 0 {
					links[i-1] = topology.Relationship{ID: fmt.Sprintf("link:%03d", i), FromID: nodes[i-1].ID, ToID: nodes[i].ID, Kind: topology.Physical, Confidence: topology.Inferred, State: topology.LinkCurrent}
				}
			}
			d.snapshot = topology.Snapshot{Nodes: nodes, Relationships: links, CompletedAt: time.Now()}
			d.hasSnapshot, d.modeSelect = true, false
			d.SetBounds(0, 0, 120, 40)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				d.refreshTopologyRows()
				d.Draw(screenOf(a))
			}
			d.Close()
		})
	}
}

// Enable explicitly with C5C_PLAYGROUND=1 from the supported six-node
// playground. It captures the dashboard rendering from the live collector.
func TestTopologyDashboardLivePlaygroundCapture(t *testing.T) {
	if os.Getenv("C5C_PLAYGROUND") != "1" {
		t.Skip("set C5C_PLAYGROUND=1 to run against the six-node playground")
	}
	registrations := []struct {
		label string
		port  int
	}{
		{"Playground Primary", 56632}, {"Playground Sync", 57633}, {"Playground Async", 56634},
		{"Playground Cascade", 57635}, {"Playground Sub1", 56636}, {"Playground Sub2", 56637},
	}
	a := newFrameApp(120, 40)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	for _, registration := range registrations {
		opts := config.Connection{Name: registration.label, Host: "127.0.0.1", Port: registration.port, Database: "playground", User: "postgres"}
		sc, err := db.Connect(ctx, opts, db.RoleExplorer)
		if err != nil {
			for _, connected := range a.connections {
				connected.Close()
			}
			t.Fatalf("connect registered playground node %s:%d: %v", registration.label, registration.port, err)
		}
		a.connections = append(a.connections, sc)
	}
	t.Cleanup(func() {
		for _, sc := range a.connections {
			if sc != nil {
				sc.Close()
			}
		}
	})
	d := NewTopologyDashboard(a)
	idx := a.panels.AddPanel(d)
	a.panels.SetActiveIndex(idx)
	for i := range d.registrations {
		d.registrations[i].selected = true
	}
	started := time.Now()
	d.beginCollection()
	waitAndDrain(t, a)
	latency := time.Since(started)
	if d.err != nil {
		t.Fatalf("collect live registered topology through dashboard refresh: %v", d.err)
	}
	snapshot := d.snapshot
	d.SetBounds(0, 0, 120, 40)
	d.Draw(screenOf(a))
	for _, mode := range []topoview.View{"physical", "logical", "focus", "overview"} {
		d.semanticView = mode
		d.rebuildTopologyGraph()
		d.Draw(screenOf(a))
		if len(d.graphLayout.tiles) == 0 {
			t.Fatalf("live %s view has no cards", mode)
		}
	}
	for _, sc := range a.connections {
		if !sc.IsOpen() {
			t.Fatalf("dashboard collection closed caller-owned connection %s", sc.Label())
		}
	}
	if len(snapshot.Nodes) != len(registrations) {
		t.Fatalf("observed %d registered nodes, want %d", len(snapshot.Nodes), len(registrations))
	}
	roles := make(map[string]topology.Role, len(snapshot.Nodes))
	for _, node := range snapshot.Nodes {
		roles[node.Label] = node.Role
	}
	for label, want := range map[string]topology.Role{
		"Playground Primary": topology.RolePrimary, "Playground Sync": topology.RoleStandby,
		"Playground Async": topology.RoleStandby, "Playground Cascade": topology.RoleStandby,
		"Playground Sub1": topology.RolePrimary, "Playground Sub2": topology.RolePrimary,
	} {
		if roles[label] != want {
			t.Errorf("node %s role=%s, want %s", label, roles[label], want)
		}
	}
	sendersByNode := map[string]int{}
	for _, sender := range snapshot.Senders {
		sendersByNode[sender.ObserverID]++
	}
	for _, node := range snapshot.Nodes {
		if node.ID != snapshot.Nodes[0].ID && node.Label != "Playground Async" && sendersByNode[node.ID] != 0 {
			t.Errorf("non-sender node %s reported %d sender rows", node.Label, sendersByNode[node.ID])
		}
	}
	if sendersByNode[snapshot.Nodes[0].ID] != 4 || len(snapshot.Receivers) != 3 || len(snapshot.Subscriptions) != 2 || len(snapshot.Workers) != 2 {
		t.Errorf("live PostgreSQL counts: senders=%d receivers=%d subscriptions=%d workers=%d; want 4 primary senders, 3 receivers, 2 subscriptions and workers",
			sendersByNode[snapshot.Nodes[0].ID], len(snapshot.Receivers), len(snapshot.Subscriptions), len(snapshot.Workers))
	}
	kinds := map[topology.LinkKind]bool{}
	physical, logical := 0, 0
	for _, edge := range snapshot.Relationships {
		kinds[edge.Kind] = true
		if edge.Kind == topology.Physical {
			physical++
		}
		if edge.Kind == topology.Logical {
			logical++
		}
	}
	if !kinds[topology.Physical] || !kinds[topology.Logical] {
		t.Fatalf("live topology kinds=%v, want physical and logical", kinds)
	}
	if physical != 3 || logical != 4 {
		t.Errorf("live relationship counts: physical=%d logical=%d, want 3 physical links and 4 logical observations", physical, logical)
	}
	captureDir := filepath.Join("..", "..", "docs", "c5c", "captures")
	if err := os.MkdirAll(captureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jsonData, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(captureDir, "live-topology.json"), append(jsonData, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(captureDir, "live-dashboard.txt"), []byte(screenOf(a).Snapshot()), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, node := range snapshot.Nodes {
		if node.Label == "Playground Cascade" {
			d.semanticView, d.semanticSelected = "physical", node.ID
			d.rebuildTopologyGraph()
			break
		}
	}
	d.Draw(screenOf(a))
	if err := os.WriteFile(filepath.Join(captureDir, "live-dashboard-edge.txt"), []byte(screenOf(a).Snapshot()), 0o644); err != nil {
		t.Fatal(err)
	}
	primaryOnly, err := d.collector.Refresh(ctx, d.selectedConnections()[:1])
	if err != nil {
		t.Fatal(err)
	}
	d.snapshot = topology.MarkUnobservedAsStale(snapshot, primaryOnly)
	d.refreshTopologyRows()
	d.Draw(screenOf(a))
	if len(d.snapshot.Nodes) != 1 {
		t.Fatalf("partial selected pass has %d nodes, want 1", len(d.snapshot.Nodes))
	}
	if err := os.WriteFile(filepath.Join(captureDir, "partial-primary.txt"), []byte(screenOf(a).Snapshot()), 0o644); err != nil {
		t.Fatal(err)
	}

	loadScenario := func(name string, mergePrior bool) topology.Snapshot {
		t.Helper()
		path := filepath.Join("testdata", "topology", name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read saved live scenario %s: %v", name, err)
		}
		var envelope struct {
			Snapshot topology.Snapshot `json:"snapshot"`
		}
		if err := json.Unmarshal(data, &envelope); err != nil {
			t.Fatal(err)
		}
		scenario := envelope.Snapshot
		if mergePrior {
			scenario = topology.MarkUnobservedAsStale(snapshot, scenario)
		}
		return scenario
	}
	for _, scenario := range []struct {
		name  string
		merge bool
	}{
		{"disconnected-async.json", true},
		{"promoted-async.json", false},
		{"reconnected-async.json", false},
		{"restricted-topology.json", false},
	} {
		d.snapshot = loadScenario(scenario.name, scenario.merge)
		d.refreshTopologyRows()
		d.Draw(screenOf(a))
		captureName := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(scenario.name), ".json"), ".txt") + ".txt"
		if err := os.WriteFile(filepath.Join(captureDir, captureName), []byte(screenOf(a).Snapshot()), 0o644); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(scenario.name, "promoted") {
			found := false
			for _, node := range d.snapshot.Nodes {
				if node.Label == "async" && node.Role == topology.RolePrimary {
					found = true
				}
			}
			if !found {
				t.Fatal("promotion scenario did not show async as primary")
			}
		}
	}
	t.Logf("registered=%d, collector family calls=%d, elapsed=%s, relationships=%d, errors=%d",
		len(registrations), len(registrations)*7, latency, len(snapshot.Relationships), len(snapshot.Errors))
	if d.collecting {
		t.Fatal("synchronous test collection should have completed")
	}
	d.Close()
	for _, sc := range a.connections {
		if !sc.IsOpen() {
			t.Fatalf("dashboard Close closed caller-owned connection %s", sc.Label())
		}
	}
}

// C5D captures one live operational state through the dashboard's F5/refresh
// lifecycle. The caller controls disposable-playground state with run.sh and
// supplies a unique C5D_SCENARIO for each capture.
func TestTopologyDashboardC5DLiveScenarioCapture(t *testing.T) {
	if os.Getenv("C5D_PLAYGROUND") != "1" {
		t.Skip("set C5D_PLAYGROUND=1 to capture a live disposable-playground scenario")
	}
	scenario := os.Getenv("C5D_SCENARIO")
	if scenario == "" || strings.ContainsAny(scenario, "/\\") {
		t.Fatal("C5D_SCENARIO must be a non-empty filename-safe scenario name")
	}
	registrations := []struct {
		label string
		port  int
	}{
		{"primary", 56632}, {"sync-standby", 57633}, {"async-standby", 56634},
		{"cascade-standby", 57635}, {"logical-sub1", 56636}, {"logical-sub2", 56637},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	a := newFrameApp(120, 40)
	for _, registration := range registrations {
		opts := config.Connection{Name: registration.label, Host: "127.0.0.1", Port: registration.port, Database: "playground", User: "postgres"}
		if user := os.Getenv("C5D_USER"); user != "" {
			opts.User = user
			opts.Password = os.Getenv("C5D_PASSWORD")
		}
		sc, err := db.Connect(ctx, opts, db.RoleExplorer)
		if err != nil {
			t.Logf("registered %s as unavailable: %v", registration.label, err)
			sc = &db.ServerConn{Opts: opts}
		}
		a.connections = append(a.connections, sc)
	}
	t.Cleanup(func() {
		for _, sc := range a.connections {
			if sc != nil {
				sc.Close()
			}
		}
	})
	d := NewTopologyDashboard(a)
	idx := a.panels.AddPanel(d)
	a.panels.SetActiveIndex(idx)
	for i := range d.registrations {
		d.registrations[i].selected = true
	}
	d.modeSelect = false
	started := time.Now()
	d.beginCollection()
	if scenario == "connection-removed-during-collection" {
		removed := d.registrations[2].conn
		time.Sleep(time.Millisecond)
		removed.Close()
		for i, sc := range a.connections {
			if sc == removed {
				a.connections = append(a.connections[:i], a.connections[i+1:]...)
				break
			}
		}
	}
	waitAndDrain(t, a)
	if d.err != nil {
		t.Fatalf("dashboard refresh for %s: %v", scenario, d.err)
	}
	d.SetBounds(0, 0, 120, 40)
	d.Draw(screenOf(a))
	t.Logf("%s dashboard refresh: %s for %d nodes, %d relationships, %d family errors", scenario, time.Since(started), len(d.snapshot.Nodes), len(d.snapshot.Relationships), len(d.snapshot.Errors))
	captureDir := filepath.Join("..", "..", "docs", "c5d", "captures")
	if err := os.MkdirAll(captureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(d.snapshot, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(captureDir, scenario+".json"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(captureDir, scenario+".txt"), []byte(screenOf(a).Snapshot()), 0o644); err != nil {
		t.Fatal(err)
	}
	d.Close()
}

func TestTopologyMonitoringUnavailableAndStaleRoles(t *testing.T) {
	snapshot := topology.Snapshot{
		Nodes:         []topology.Node{{ID: "publisher", Open: true, Results: map[topology.Family]topology.FamilyResult{topology.FamilyInfo: {State: topology.ResultFailed}}}},
		Relationships: []topology.Relationship{{FromID: "publisher", ToID: "subscriber", Kind: topology.Logical, State: topology.LinkStale, Confidence: topology.Stale, Sender: &topology.SenderObservation{}}},
	}
	rows := topologyDisplayRows(snapshot)
	if !strings.Contains(rows[0].status, "unavailable (registration open)") || rows[0].logicalRole != "none observed" {
		t.Fatalf("monitoring failure or historical role misrepresented: %+v", rows[0])
	}
	if !strings.Contains(strings.Join(topologyDetailLines(rows[0]), "\n"), "Monitoring · unavailable") {
		t.Fatalf("monitoring detail disagrees with row: %+v", rows[0])
	}
	snapshot.Nodes[0].Results[topology.FamilyRole] = topology.FamilyResult{State: topology.ResultObserved}
	if got := topologyDisplayRows(snapshot)[0].status; !strings.Contains(got, "partial collection") {
		t.Fatalf("partial monitoring state %q", got)
	}
}
func TestTopologyPrunesLabelsAfterHistoryExpires(t *testing.T) {
	d := &TopologyDashboard{
		knownLabels:   map[string]string{"expired": "Expired", "historical": "Historical", "candidate": "Candidate"},
		registrations: []topologyRegistration{{id: "current", label: "Current"}},
		snapshot:      topology.Snapshot{Relationships: []topology.Relationship{{FromID: "historical", ToID: "current", Candidates: []string{"candidate"}}}},
	}
	d.pruneTopologyLabels()
	if len(d.knownLabels) != 3 || d.knownLabels["historical"] != "Historical" || d.knownLabels["candidate"] != "Candidate" || d.knownLabels["current"] != "Current" {
		t.Fatalf("retained labels: %+v", d.knownLabels)
	}
}

func TestTopologyRegistrationIdentitySurvivesReorderButNotReplacement(t *testing.T) {
	a := newFrameApp(120, 40)
	opts := config.Connection{Host: "host", Port: 5432, Name: "duplicate"}
	first, second := &db.ServerConn{Opts: opts}, &db.ServerConn{Opts: opts}
	a.connections = []*db.ServerConn{first, second}
	d := NewTopologyDashboard(a)
	defer d.Close()
	firstID, secondID := d.registrations[0].id, d.registrations[1].id
	d.registrations[0].selected = true
	a.connections = []*db.ServerConn{second, first}
	d.refreshRegistrations(nil)
	if d.registrations[0].id != secondID || d.registrations[1].id != firstID || d.registrations[0].selected || !d.registrations[1].selected {
		t.Fatalf("reordering changed registration identity or selection: %+v", d.registrations)
	}
	replacement := &db.ServerConn{Opts: opts}
	a.connections = []*db.ServerConn{second, replacement}
	d.refreshRegistrations(nil)
	if d.registrations[1].id == firstID || d.registrations[1].id == secondID || !d.registrations[1].selected {
		t.Fatalf("replacement reused a historical ID or lost selection: %+v", d.registrations[1])
	}
}

func TestTopologyLedgerSelectionDistinguishesParallelRelationships(t *testing.T) {
	a := newFrameApp(100, 30)
	d := NewTopologyDashboard(a)
	defer d.Close()
	d.snapshot = topology.Snapshot{
		Nodes: []topology.Node{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}},
		Relationships: []topology.Relationship{
			{ID: "slot1", FromID: "a", ToID: "b", Kind: topology.Logical},
			{ID: "slot2", FromID: "a", ToID: "b", Kind: topology.Logical},
		},
	}
	d.hasSnapshot, d.modeSelect = true, false
	d.setView(1)
	d.refreshTopologyRows()
	d.grid.SetSelectedRow(3)
	d.snapshot.Relationships = []topology.Relationship{d.snapshot.Relationships[1], d.snapshot.Relationships[0]}
	d.refreshTopologyRows()
	if got := d.selectedDetail().relationship; got == nil || got.ID != "slot2" {
		t.Fatalf("parallel relationship selection lost: %+v", got)
	}
}
