package tui

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/tuikittest"
)

// selectionTree is a loaded tree with no background loads: a server root,
// its Roles folder, Login Roles under it and three login roles, every level
// expanded. Loads are landed by hand (reload), as loadChildren's callback
// lands them.
type selectionTree struct {
	a                  *App
	sc                 *db.ServerConn
	root, roles, login *explorerNode
	alice, bob, carol  *explorerNode
	// selects is every node the tree reported selected (OnSelect and
	// OnReselect alike), in order.
	selects []*explorerNode
}

func testRole(sc *db.ServerConn, name string) *explorerNode {
	return &explorerNode{label: name, data: nodeData{Type: NodeLoginRole, Name: name, conn: sc}}
}

func testFolder(sc *db.ServerConn, t NodeType) *explorerNode {
	return &explorerNode{label: nodeTypeName(t), data: nodeData{Type: t, conn: sc}}
}

// addTestConn adds a root for a connection with no server behind it, as a
// connect does.
func addTestConn(a *App, host string) *db.ServerConn {
	sc := &db.ServerConn{Opts: config.Connection{Host: host}}
	a.connections = append(a.connections, sc)
	a.explorer.AddRoot(sc)
	return sc
}

func newSelectionTree(t *testing.T) *selectionTree {
	t.Helper()
	st := &selectionTree{a: newTestApp()}
	st.sc = addTestConn(st.a, "srv")
	oe := st.a.explorer
	st.root = oe.tree.Roots()[0]
	st.roles, st.login = testFolder(st.sc, NodeRoles), testFolder(st.sc, NodeLoginRoles)
	st.alice, st.bob, st.carol = testRole(st.sc, "alice"), testRole(st.sc, "bob"), testRole(st.sc, "carol")
	for _, n := range []*explorerNode{st.root, st.roles, st.login} {
		n.Expanded = true
	}
	oe.SetChildren(st.root, []*explorerNode{st.roles})
	oe.SetChildren(st.roles, []*explorerNode{st.login})
	oe.SetChildren(st.login, []*explorerNode{st.alice, st.bob, st.carol})
	// Loads are the test's to land: a real one would answer "not connected"
	// at once, there being no server behind sc.
	oe.tree.Load = func(*explorerNode) {}
	record := func(n *explorerNode) { st.selects = append(st.selects, n) }
	oe.tree.OnSelect = func(n *explorerNode) { record(n); oe.handleSelect(n) }
	oe.tree.OnReselect = func(from, n *explorerNode) { record(n); oe.handleReselect(from, n) }
	return st
}

// selectNode selects n as a click would, then forgets the report.
func (st *selectionTree) selectNode(t *testing.T, n *explorerNode) {
	t.Helper()
	st.a.explorer.tree.Select(n)
	if st.a.explorer.Selected() != n {
		t.Fatalf("setup: could not select %q", n.label)
	}
	st.selects = nil
}

// reload is a Refresh of n whose load brings back children.
func (st *selectionTree) reload(n *explorerNode, children ...*explorerNode) {
	st.a.explorer.Reload(n)
	st.a.explorer.SetChildren(n, children)
}

// A Refresh re-creates every child, so the selected node is replaced by a
// new one for the same role — which the selection must follow, and report.
func TestExplorerSelectionFollowsRecreatedNode(t *testing.T) {
	st := newSelectionTree(t)
	st.selectNode(t, st.bob)

	st.reload(st.login, testRole(st.sc, "aaron"), testRole(st.sc, "alice"),
		testRole(st.sc, "bob"), testRole(st.sc, "carol"))

	got := st.a.explorer.Selected()
	if got == nil || got == st.bob || got.data.Name != "bob" {
		t.Fatalf("Selected() after a refresh = %v, want the re-created bob", got)
	}
	if len(st.selects) != 1 || st.selects[0] != got {
		t.Errorf("selection reported %v, want exactly the re-created bob", st.selects)
	}
}

// Overloads share a schema and name; their argument types tell them apart.
// Matched by name alone, a Refresh moved the selection from the second
// overload to the first, and the next action went to the wrong function.
func TestExplorerSelectionTellsOverloadsApart(t *testing.T) {
	st := newSelectionTree(t)
	fn := func(args string) *explorerNode {
		return &explorerNode{label: "public.f(" + args + ")",
			data: nodeData{Type: NodeFunction, Schema: "public", Name: "f", Args: args, DBName: "app", conn: st.sc}}
	}
	second := fn("text")
	st.reload(st.login, fn("integer"), second)
	st.selectNode(t, second)

	st.reload(st.login, fn("integer"), fn("text"))

	got := st.a.explorer.Selected()
	if got == nil || got == second || got.data.Args != "text" {
		t.Fatalf("Selected() after a refresh = %+v, want the re-created f(text)", got)
	}
}

// A dropped object's selection goes to its folder, and the status bar
// follows it there while it still described the dropped node.
func TestExplorerSelectionMovesToParentWhenNodeRemoved(t *testing.T) {
	st := newSelectionTree(t)
	st.selectNode(t, st.bob)
	st.a.statusText = st.a.nodePath(st.bob)

	st.reload(st.login, testRole(st.sc, "alice"), testRole(st.sc, "carol"))

	if got := st.a.explorer.Selected(); got != st.login {
		t.Fatalf("Selected() after the selected role was dropped = %v, want Login Roles", got)
	}
	if want := st.a.nodePath(st.login); st.a.statusText != want {
		t.Errorf("status = %q, want %q", st.a.statusText, want)
	}
}

// A write's own message is not replaced by the reload that follows it.
func TestExplorerReselectionKeepsWriteStatus(t *testing.T) {
	st := newSelectionTree(t)
	st.selectNode(t, st.bob)
	st.a.statusText = `"bob" dropped`

	st.reload(st.login, testRole(st.sc, "alice"))

	if st.a.statusText != `"bob" dropped` {
		t.Errorf("status = %q, want the write's message kept", st.a.statusText)
	}
}

// A Refresh releases the replaced subtree: every Refresh of a large folder
// otherwise left its old nodes registered for the life of the connection.
func TestReloadReleasesReplacedSubtree(t *testing.T) {
	st := newSelectionTree(t)
	oe := st.a.explorer
	before := oe.tree.Len()

	st.reload(st.roles, testFolder(st.sc, NodeLoginRoles))

	if got, want := oe.tree.Len(), before-3; got != want {
		t.Errorf("registered nodes after a Refresh = %d, want %d (the three roles released)", got, want)
	}
	for _, n := range []*explorerNode{st.login, st.alice, st.bob, st.carol} {
		if !n.Retired() {
			t.Errorf("replaced node %q is not retired", n.label)
		}
	}
}

// A replaced node's own load is cancelled at once, and a result arriving
// anyway is refused rather than registered under a node no longer shown.
func TestReloadCancelsReplacedNodesLoad(t *testing.T) {
	st := newSelectionTree(t)
	oe := st.a.explorer
	ctx, seq := st.bob.load.BeginTimeout(context.Background(), time.Minute)

	oe.Reload(st.login)

	if ctx.Err() != context.Canceled {
		t.Errorf("replaced node's load context: err = %v, want Canceled", ctx.Err())
	}
	if st.bob.load.Done(seq) {
		t.Error("the replaced node's fetch reported itself current")
	}
	before := oe.tree.Len()
	oe.SetChildren(st.bob, []*explorerNode{testRole(st.sc, "orphan")})
	if got := oe.tree.Len(); got != before {
		t.Errorf("SetChildren on a replaced node registered %d nodes", got-before)
	}
}

// Disconnect removes the server's whole root; the selection moves to the
// root left, and File > Disconnect then names it.
func TestDisconnectRemovesTheRoot(t *testing.T) {
	st := newSelectionTree(t)
	other := addTestConn(st.a, "other")
	st.selectNode(t, st.bob)

	st.a.disconnect(st.sc)

	if len(st.a.explorer.tree.Roots()) != 1 || st.a.explorer.tree.Roots()[0].data.conn != other {
		t.Fatalf("roots after disconnect = %v, want only other's", st.a.explorer.tree.Roots())
	}
	if got := st.a.selectedServerConn(); got != other {
		t.Errorf("selectedServerConn() = %v, want other", got)
	}
	if st.sc.IsOpen() {
		t.Error("the disconnected connection is still open")
	}
}

// A node with no connection above it reads as "not connected" rather than
// panicking: loadChildren roots its read in the connection's lifetime.
func TestLoadChildrenWithoutAConnectionShowsNotConnected(t *testing.T) {
	a := newTestApp()
	addTestConn(a, "srv")
	node := a.explorer.Selected()
	node.data.conn = nil

	a.loadChildren(node)
	if len(node.Children) != 1 || node.Children[0].label != errNotConnected.Error() {
		t.Fatalf("children = %v, want the one %q error node", node.Children, errNotConnected)
	}
}

// Every node of an open connection leads with New Query; the server's menu
// offers Disconnect and New Database, every node Refresh
// (a filterable folder the Filter pair too, TestFilterMenuItems; a folder
// its New item, TestNewObjectMenuItems); the Refresh item reloads the node
// it was opened on.
func TestContextMenuItems(t *testing.T) {
	st := newSelectionTree(t)
	labels := func(n *explorerNode) []string {
		var out []string
		for _, it := range st.a.contextMenuItemsForNode(n) {
			if !it.Divider {
				out = append(out, it.Label)
			}
		}
		return out
	}
	if got, want := labels(st.root), []string{"New Query", "Disconnect", "New Database...", "Activity Monitor", "Top Queries", "Server Log", "Back Up Globals...", "View Backup History", "Refresh"}; !slices.Equal(got, want) {
		t.Errorf("server menu = %v, want %v", got, want)
	}
	if got, want := labels(st.roles), []string{"New Query", "New Role...", "Refresh"}; !slices.Equal(got, want) {
		t.Errorf("folder menu = %v, want %v", got, want)
	}
	if got := labels(st.login); len(got) != 5 || got[1] != "New Role..." || got[4] != "Refresh" {
		t.Errorf("filterable folder menu = %v, want New Role..., the Filter pair and Refresh", got)
	}
	for _, it := range st.a.contextMenuItemsForNode(st.login) {
		if it.Label == "Refresh" {
			it.Action()
		}
	}
	if st.login.Loaded {
		t.Error("the menu's Refresh did not reload the folder it was opened on")
	}
}

// A key that opens a node's context menu — Shift+F10, the Menu key,
// Ctrl+Space — leaves it on its first item, as the grids' Ctrl+Space does:
// one Down fewer than the items before Refresh reaches it.
func TestKeyboardContextMenuStartsOnTheFirstItem(t *testing.T) {
	for _, ev := range []*tcell.EventKey{
		tcell.NewEventKey(tcell.KeyF10, "", tcell.ModShift),
		tcell.NewEventKey(tcell.KeyMenu, "", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModCtrl),
	} {
		st := newSelectionTree(t)
		st.a.explorer.SetBounds(0, 0, 60, 20)
		st.selectNode(t, st.login)
		menu := st.a.contextMenu
		if !st.a.explorer.HandleKey(ev) || !menu.OverlayActive() {
			t.Fatalf("%s opened no context menu", ev.Name())
		}
		selectable := 0
		for _, it := range menu.Items() {
			if !it.Divider && (it.Enabled == nil || it.Enabled()) {
				selectable++
			}
		}
		if !st.login.Loaded {
			t.Fatal("fixture: the folder starts unloaded")
		}
		if last := menu.Items()[len(menu.Items())-1]; last.Label != refreshMenuLabel {
			t.Fatalf("last item %q, want Refresh", last.Label)
		}
		for range selectable - 1 {
			menu.HandleKey(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone))
		}
		menu.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
		if st.login.Loaded {
			t.Errorf("%s: %d Downs from the first item did not reach Refresh", ev.Name(), selectable-1)
		}
	}
}

// The status bar path names a server saved under a profile by the profile.
func TestNodePathUsesProfileName(t *testing.T) {
	st := newSelectionTree(t)
	st.a.cfg.Connections = []config.Connection{{Host: "srv", Profile: "prod"}}
	got := st.a.nodePath(st.bob)
	if want := "prod > Roles > Login Roles > bob"; got != want {
		t.Errorf("nodePath = %q, want %q", got, want)
	}
}

// A Refresh of the server, a databases folder or a database asks again what
// the role may do with each database, so a grant made since is seen; one of
// anything below keeps the cached answer.
func TestRefreshRereadsDatabasePrivileges(t *testing.T) {
	for _, c := range []struct {
		node   nodeData
		reread bool
	}{
		{nodeData{Type: NodeServer}, true},
		{nodeData{Type: NodeDatabases}, true},
		{nodeData{Type: NodeTemplateDatabases}, true},
		{nodeData{Type: NodeDatabase, DBName: "app", Name: "app"}, true},
		{nodeData{Type: NodeSchemas, DBName: "app"}, false},
	} {
		t.Run(nodeTypeName(c.node.Type), func(t *testing.T) {
			f := pgmotest.New(t)
			var granted atomic.Bool
			f.On("pg_control_system", pgmotest.Rows([]any{int64(77)}))
			f.On("pg_has_role", pgmotest.Fail(errors.New("not under test")))
			f.On("pg_catalog.has_database_privilege", func(pgmotest.Query) pgmotest.Result {
				return pgmotest.Result{
					Types: []uint32{pgtype.TextOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID},
					Rows:  [][]any{{"app", granted.Load(), true, true, true, false}},
				}
			})
			a := newTestApp()
			sc := &db.ServerConn{Server: f.Server()}
			a.explorer.AddRoot(sc)
			root := a.explorer.tree.Roots()[0]
			a.explorer.tree.Load = func(*explorerNode) {}
			root.Expanded = true
			n := root
			if c.node.Type != NodeServer {
				n = &explorerNode{label: "n", data: c.node}
			}
			// The selection whose answer the Refresh re-primes.
			sel := &explorerNode{label: "Schemas", data: nodeData{Type: NodeSchemas, DBName: "app", conn: sc}}
			children := []*explorerNode{sel}
			if n != root {
				children = append(children, n)
			}
			a.explorer.SetChildren(root, children)
			if p, known := sc.DatabasePrivileges(t.Context(), "app"); !known || p.Create {
				t.Fatalf("setup: %+v, known %v before the grant", p, known)
			}
			if n != root { // a server's reload replaces every node below it
				a.explorer.tree.Select(sel)
			}

			granted.Store(true)
			a.explorer.Reload(n)
			if n != root && c.reread {
				drainUntil(t, a, func() bool { p, known := sc.CachedDatabasePrivileges("app"); return known && p.Create },
					"the selection's privileges to be read again")
			}
			if p, _ := sc.DatabasePrivileges(t.Context(), "app"); p.Create != c.reread {
				t.Errorf("CREATE after the Refresh = %v, want %v", p.Create, c.reread)
			}
			settleDetails(a) // the server's own probe, before the fake closes
		})
	}
}

// Reloading a role folder, as a role's CREATE, RENAME and DROP here do, asks
// the server again what the connected role holds: a role it did not know is
// otherwise offered.
func TestReloadingRolesReprobesCapabilities(t *testing.T) {
	for typ, want := range map[NodeType]int32{NodeLoginRoles: 1, NodeRoles: 1, NodeTablespaces: 0} {
		f := pgmotest.New(t)
		var probes atomic.Int32
		f.On("pg_control_system", pgmotest.Rows([]any{int64(77)}))
		f.On("pg_has_role", func(pgmotest.Query) pgmotest.Result {
			probes.Add(1)
			return pgmotest.Fail(errors.New("not under test"))(pgmotest.Query{})
		})
		a := newTestApp()
		sc := &db.ServerConn{Server: f.Server()}
		a.explorer.AddRoot(sc)
		root := a.explorer.tree.Roots()[0]
		a.explorer.tree.Load = func(*explorerNode) {}
		n := &explorerNode{label: "n", data: nodeData{Type: typ}}
		a.explorer.SetChildren(root, []*explorerNode{n})
		a.explorer.Reload(n)
		settleDetails(a)
		for end := time.Now().Add(uiTimeout); probes.Load() < want && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		if got := probes.Load(); got != want {
			t.Errorf("%s: %d probes, want %d", nodeTypeName(typ), got, want)
		}
	}
}

// The database the selection is on or inside is bold, in its own colours: it
// follows the selection in the event loop's post-step, not in a frame, goes
// when the selection leaves every database, and moves to the node a Refresh
// re-creates (gossms da2c5ca).
func TestExplorerSelectedDatabaseIsBold(t *testing.T) {
	st := newSelectionTree(t)
	a := st.a
	newDB := func(name string) *explorerNode {
		return &explorerNode{label: name, data: nodeData{Type: NodeDatabase, Name: name, DBName: name, conn: st.sc}}
	}
	app, other, tables := newDB("app"), newDB("other"), testFolder(st.sc, NodeTables)
	app.Expanded, tables.Expanded = true, true
	// Selections are inert: there is no server to read Details from.
	a.explorer.tree.OnSelect = func(*explorerNode) {}
	a.explorer.tree.OnReselect = func(_, _ *explorerNode) {}
	a.explorer.SetChildren(st.root, []*explorerNode{app, other})
	a.explorer.SetChildren(app, []*explorerNode{tables})
	a.explorer.SetBounds(0, 0, 40, 12)
	a.explorer.Focus(false)
	s := tuikittest.NewScreen(40, 12)
	settle := func() { a.handleEvent(tcell.NewEventInterrupt(nil)) }
	check := func(when string, want ...string) {
		t.Helper()
		a.explorer.Draw(s)
		for _, name := range []string{"app", "other"} {
			x, y, ok := s.Find(name)
			if !ok {
				t.Fatalf("%s: %s is not drawn:\n%s", when, name, s.Snapshot())
			}
			if got := s.StyleAt(x, y); got != theme.StylePanel().Bold(slices.Contains(want, name)) {
				t.Errorf("%s: %s drawn %v, bold databases want %q", when, name, got, want)
			}
		}
	}

	st.selectNode(t, st.root)
	settle()
	check("server selected")
	st.selectNode(t, other)
	check("before the post-step")
	settle()
	check("database selected", "other")
	st.selectNode(t, tables)
	settle()
	check("folder inside selected", "app")

	// The "Loading..." row under an expanded, unloaded folder is inside too.
	st.selectNode(t, other)
	settle()
	_, y, ok := s.Find("Loading...")
	if !ok {
		t.Fatalf("no Loading... row:\n%s", s.Snapshot())
	}
	a.explorer.HandleMouse(tcell.NewEventMouse(15, y, tcell.Button1, tcell.ModNone))
	a.explorer.HandleMouse(tcell.NewEventMouse(15, y, tcell.ButtonNone, tcell.ModNone))
	if a.explorer.Selected() != nil {
		t.Fatal("setup: the Loading... row is not selected")
	}
	settle()
	check("Loading... row selected", "app")

	st.selectNode(t, other)
	settle()
	again := newDB("other")
	st.reload(st.root, newDB("app"), again)
	settle()
	if a.explorer.Selected() != again {
		t.Fatal("setup: the selection did not follow the re-created database")
	}
	check("database re-created", "other")

	st.selectNode(t, st.root)
	settle()
	check("selection left the databases")
	if a.explorer.selectedDB != nil {
		t.Error("a database is still held with the selection outside every one")
	}
}
