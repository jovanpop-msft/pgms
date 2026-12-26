package tui

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/propsheet"
)

// ---- a role's tabbed Details (gossms's detail_browser_roles_test.go) ----

// roleDetailsServer counts a role page fake's reads: the role's, and the
// per-database dependents'.
type roleDetailsServer struct {
	roleReads, dbReads atomic.Int32
	failSecondDatabase bool
}

// dependentTypes are pgmo's dependency read's columns: the object's own
// identity, then the edge and the far object's names.
var dependentTypes = []uint32{pgtype.TextOID, pgtype.TextOID, pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextOID, pgtype.BoolOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextArrayOID, pgtype.OIDArrayOID, pgtype.TextArrayOID}

// rolePrivilegeTypes are pgmo's RolePrivileges read's columns.
var rolePrivilegeTypes = []uint32{pgtype.TextOID, pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID}

// dependentRow is one pg_shdepend edge of the role app to catalog's object.
func dependentRow(catalog string, oid uint32, typ, identity, deptype string) []any {
	return []any{"app", catalog, oid, typ, identity, deptype, true, "", "", "", "",
		strings.Split(identity, "."), []uint32{}, []string{}}
}

// newRoleDetailsFake is a server where the login role app has the member
// alice, is a member of readers, owns the database appdb and its table
// public.t, holds privileges on public.u, its schema and pg_default, and
// is named in the databases appdb and locked (whose read fails when
// failSecondDatabase is set: no CONNECT).
func newRoleDetailsFake(t *testing.T) (*pgmotest.Fake, *roleDetailsServer) {
	f := pgmotest.New(t)
	srv := &roleDetailsServer{}
	role := roleRow("app", true)
	role[14], role[15], role[16], role[17], role[18] = []string{"readers"}, []string{"postgres"}, []bool{false}, []bool{true}, []bool{true}
	role[19], role[20], role[21], role[22], role[23] = []string{"alice"}, []string{"postgres"}, []bool{true}, []bool{true}, []bool{false}
	f.On("r.rolconnlimit", func(pgmotest.Query) pgmotest.Result {
		srv.roleReads.Add(1)
		return pgmotest.Result{Types: roleTypes, Rows: [][]any{role}}
	})
	f.On("s.dbid = 0", rowsOf(dependentTypes,
		dependentRow("pg_database", 16384, "database", "appdb", "o"),
		dependentRow("pg_tablespace", 1663, "tablespace", "pg_default", "a")))
	f.On("SELECT DISTINCT db.datname", rowsOf([]uint32{pgtype.TextOID}, []any{"appdb"}, []any{"locked"}))
	dependents := func(pgmotest.Query) pgmotest.Result {
		if srv.dbReads.Add(1) == 2 && srv.failSecondDatabase {
			return pgmotest.Result{Err: errors.New("permission denied for database locked")}
		}
		return pgmotest.Result{Types: dependentTypes, Rows: [][]any{
			dependentRow("pg_namespace", 2200, "schema", "public", "a"),
			dependentRow("pg_class", 16500, "table", "public.t", "o"),
			dependentRow("pg_class", 16501, "table", "public.u", "a"),
			{"app", "pg_class", uint32(16502), "table", "public.v", "r", true, "policy", "own_rows on public.v", "", "",
				[]string{"public", "v"}, []uint32{}, []string{}},
		}}
	}
	// What the ACLs record: SELECT on public.u granted to app, which app
	// passed on to bob; UPDATE of one column; CONNECT on appdb.
	privileges := rowsOf(rolePrivilegeTypes,
		[]any{"pg_class", uint32(16501), "table", "public.u", "", "app", "radu", "SELECT", true},
		[]any{"pg_class", uint32(16501), "table", "public.u", "", "bob", "app", "SELECT", false},
		[]any{"pg_class", uint32(16501), "table", "public.u", "b", "app", "radu", "UPDATE", false})
	f.On("pg_parameter_acl", rowsOf(rolePrivilegeTypes,
		[]any{"pg_database", uint32(16384), "database", "appdb", "", "app", "radu", "CONNECT", false}))
	f.Database("appdb").On("pg_attribute att", privileges)
	f.Database("locked").On("pg_attribute att", privileges)
	// Each database's read runs on its own pool, a Fake of its own.
	f.Database("appdb").On("WITH RECURSIVE", dependents)
	f.Database("locked").On("WITH RECURSIVE", dependents)
	return f, srv
}

// roleNode is the login role app's tree node on sc.
func roleNode(sc *dbconn.ServerConn) *explorerNode {
	return &explorerNode{label: "app", data: nodeData{Type: NodeLoginRole, Name: "app", conn: sc}}
}

// pageText is result's rows, one "|"-joined line each.
func pageText(r *detailResult) string {
	var b strings.Builder
	for _, row := range r.rows {
		b.WriteString(strings.Join(row, "|"))
		b.WriteString("\n")
	}
	return b.String()
}

// Each page reads what it says: General the role's attributes and counts,
// Members and Member of each grant with its options, Ownership the objects
// owned cluster-wide and per database, Privileges those whose ACL names the
// role — and neither takes the other's edges.
func TestRoleDetailsPages(t *testing.T) {
	f, _ := newRoleDetailsFake(t)
	sc := &dbconn.ServerConn{Server: f.Server()}
	page := func(typ NodeType) *detailResult {
		node := roleNode(sc)
		node.data.Type = typ
		r := roleDetailsResult(t.Context(), sc, node)
		if r.err != nil || r.uncacheable {
			t.Fatalf("%v: err %v, uncacheable %v", typ, r.err, r.uncacheable)
		}
		return r
	}
	for _, tc := range []struct {
		typ       NodeType
		cols      []string
		want, not []string
	}{
		{NodeLoginRole, propertyValueColumns,
			[]string{"Role type|Login role", "Can login|True", "Direct members|1", "Member of (direct)|1"}, nil},
		{NodeRoleMembers, roleMembershipColumns("Member"), []string{"alice|postgres|True|True|False"}, []string{"readers"}},
		{NodeRoleMemberOf, roleMembershipColumns("Role"), []string{"readers|postgres|False|True|True"}, []string{"alice"}},
		{NodeRoleOwnership, []string{"Database", "Type", "Object"},
			[]string{"(cluster)|database|appdb", "appdb|table|public.t", "locked|table|public.t"},
			[]string{"public.u", "public.v", "pg_default", "schema"}},
		{NodeRolePrivileges, rolePrivilegeColumns,
			[]string{"(cluster)|database|appdb||CONNECT|app|radu|False",
				"appdb|table|public.u||SELECT|app|radu|True", "appdb|table|public.u||SELECT|bob|app|False",
				"appdb|table|public.u|b|UPDATE|app|radu|False", "appdb|table|public.v||policy own_rows on public.v|app||",
				"locked|table|public.u||SELECT|app|radu|True"},
			[]string{"public.t", "pg_default"}},
	} {
		r := page(tc.typ)
		text := pageText(r)
		if !slices.Equal(r.cols, tc.cols) {
			t.Errorf("%v: columns %v, want %v", tc.typ, r.cols, tc.cols)
		}
		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Errorf("%v: no %q in\n%s", tc.typ, w, text)
			}
		}
		for _, n := range tc.not {
			if strings.Contains(text, n) {
				t.Errorf("%v: %q, another page's, in\n%s", tc.typ, n, text)
			}
		}
	}
}

// A database whose read fails is an Unavailable row naming it and why; the
// rest of the page stands, and is not cached (gossms's
// TestRoleDetailsPreservesPartialResults).
func TestRoleDetailsUnavailableDatabaseKeepsTheRest(t *testing.T) {
	f, srv := newRoleDetailsFake(t)
	srv.failSecondDatabase = true
	sc := &dbconn.ServerConn{Server: f.Server()}
	node := roleNode(sc)
	node.data.Type = NodeRoleOwnership
	r := roleDetailsResult(t.Context(), sc, node)
	text := pageText(r)
	if r.err != nil || !r.uncacheable || !strings.Contains(text, "appdb|table|public.t") ||
		!strings.Contains(text, "locked|Unavailable|") || !strings.Contains(text, "permission denied for database locked") {
		t.Fatalf("partial results lost, failure hidden or partial data cached (uncacheable %v):\n%s", r.uncacheable, text)
	}
}

// newRoleDetailsBrowser is a Details pane showing the role app's pages,
// its General page landed.
func newRoleDetailsBrowser(t *testing.T) (*App, *DetailBrowser, *roleDetailsServer, *explorerNode) {
	t.Helper()
	f, srv := newRoleDetailsFake(t)
	a, browser, sc := detailsApp(f)
	browser.SetBounds(0, 0, 110, 28)
	browser.SetActive(true)
	node := roleNode(sc)
	browser.ShowNodeDetails(a, node)
	drainUntil(t, a, func() bool {
		return browser.principalPane != nil && browser.principalPane.pages[0].ready
	}, "the role's General page")
	return a, browser, srv, node
}

// The pages replace the plain view and expose no row objects; Ctrl+PgDn
// and End select pages, each loading once; a Refresh reloads the page on
// screen and keeps it selected (gossms's
// TestRoleDetailsTabsNavigateAndRefresh).
func TestRoleDetailsTabsNavigateAndRefresh(t *testing.T) {
	a, browser, srv, _ := newRoleDetailsBrowser(t)
	p := browser.principalPane
	if browser.objectPane != nil || !slices.Equal(p.group.Labels, roleDetailTabs) {
		t.Fatalf("role tabs did not replace the plain view: labels %v", p.group.Labels)
	}
	if len(browser.selectedRowObjects()) != 0 || len(a.detailMenuItems(browser)) != 0 {
		t.Fatal("read-only role pages exposed actionable row objects")
	}
	browser.HandleKey(tcell.NewEventKey(tcell.KeyPgDn, "", tcell.ModCtrl))
	drainUntil(t, a, func() bool { return p.pages[1].ready }, "Members")
	if p.pages[1].currentNode.data.Type != NodeRoleMembers || !strings.Contains(p.group.Caption, "directly") {
		t.Fatalf("Ctrl+PgDn did not select Members and its description: %q", p.group.Caption)
	}
	reads := srv.roleReads.Load()
	browser.RefreshCurrent(a)
	drainUntil(t, a, func() bool { return p.pages[1].ready }, "the refreshed Members")
	if p.group.ActiveIndex() != 1 || p.group.Grid(1).Data().Rows.Len() != 1 || srv.roleReads.Load() != reads+1 {
		t.Fatalf("refresh lost the page or its rows, or did not reread (%d reads, had %d)", srv.roleReads.Load(), reads)
	}
	browser.HandleKey(tcell.NewEventKey(tcell.KeyEnd, "", 0))
	drainUntil(t, a, func() bool { return p.pages[4].ready }, "Ownership")
	if p.group.ActiveIndex() != 4 || p.group.Grid(4).Data().Rows.Len() != 3 {
		t.Fatalf("End did not land Ownership's rows: page %d", p.group.ActiveIndex())
	}
	// A page already read is not read again.
	reads = srv.roleReads.Load()
	p.group.SetActiveIndex(1)
	p.group.SetActiveIndex(4)
	drainUntil(t, a, func() bool { return p.pages[1].run.Idle() && p.pages[4].run.Idle() }, "the revisits")
	if srv.roleReads.Load() != reads {
		t.Errorf("revisiting read pages read %d more times", srv.roleReads.Load()-reads)
	}
}

// Leaving the role for another node drops the pane for the plain view;
// coming back serves every page read before from the cache, with the
// grids' sort kept.
func TestRoleDetailsCacheSurvivesLeaving(t *testing.T) {
	a, browser, srv, node := newRoleDetailsBrowser(t)
	p := browser.principalPane
	p.group.SetActiveIndex(4)
	drainUntil(t, a, func() bool { return p.pages[4].ready }, "Ownership")
	p.group.Grid(4).SortByColumn(2)
	p.group.Grid(4).SortByColumn(2) // descending

	folder := &explorerNode{label: "Login Roles", data: nodeData{Type: NodeLoginRoles, conn: node.data.conn}}
	browser.ShowNodeDetails(a, folder)
	if browser.principalPane != nil {
		t.Fatal("the pane stayed for a node that has none")
	}
	drainUntil(t, a, browser.run.Idle, "the folder's read")
	reads, dbReads := srv.roleReads.Load(), srv.dbReads.Load()
	browser.ShowNodeDetails(a, node)
	p = browser.principalPane
	p.group.SetActiveIndex(4)
	drainUntil(t, a, func() bool { return p.pages[0].run.Idle() && p.pages[4].run.Idle() }, "the return")
	if srv.roleReads.Load() != reads || srv.dbReads.Load() != dbReads || !p.pages[0].ready || !p.pages[4].ready {
		t.Errorf("coming back read again (%d role, %d database reads)", srv.roleReads.Load()-reads, srv.dbReads.Load()-dbReads)
	}
	if s := p.group.Grid(4).Sort(); s.Column != "Object" || !s.Descending {
		t.Errorf("Ownership's sort = %+v, want Object descending", s)
	}
}

// A page left mid-read is cancelled and says so; a partial page is shown
// but read again when revisited.
func TestRoleDetailsPartialPageIsReadAgain(t *testing.T) {
	a, browser, srv, _ := newRoleDetailsBrowser(t)
	srv.failSecondDatabase = true
	p := browser.principalPane
	p.group.SetActiveIndex(4)
	drainUntil(t, a, func() bool { return p.pages[4].run.Idle() && p.group.Grid(4).Data().Rows != nil }, "the partial Ownership")
	if p.pages[4].ready || !strings.Contains(p.group.Grid(4).Status(), "partial") {
		t.Fatalf("a partial page was taken as final: ready %v, status %q", p.pages[4].ready, p.group.Grid(4).Status())
	}
	if _, cached := browser.childCache[p.pages[4].currentNode]; cached {
		t.Error("the partial page was cached")
	}
	srv.failSecondDatabase = false
	p.group.SetActiveIndex(0)
	p.group.SetActiveIndex(4)
	drainUntil(t, a, func() bool { return p.pages[4].ready }, "the reread Ownership")
}

// General is a read-only form of the role's properties, not a grid: its rows
// take the clipboard, and Tab enters and leaves it as it does a grid
// (gossms 2f6a416).
func TestRoleGeneralIsAForm(t *testing.T) {
	_, browser, _, _ := newRoleDetailsBrowser(t)
	p := browser.principalPane
	form := p.pages[0].form
	if form == nil || p.group.Grid(0) != nil || p.group.ActiveContent() != controls.TabContent(form) || !form.ReadOnly() {
		t.Fatal("General is not the read-only form")
	}
	values := map[string]string{}
	for _, row := range form.Rows() {
		if r, ok := row.(*propsheet.StaticRow); ok {
			values[r.Label()] = r.Value()
		}
	}
	if values["Role name"] != "app" || values["Role type"] != "Login role" || values["Direct members"] != "1" {
		t.Errorf("General shows %v", values)
	}
	browser.FocusEntry(true)
	if !form.Focused() {
		t.Fatal("Shift+Tab entry did not land on the form")
	}
	if text, ok := core.ClipboardCopyText(browser.FocusedClipboardTarget()); !ok || text == "" {
		t.Errorf("the focused property copied %q, %v", text, ok)
	}
	p.setPageStatus(0, "Unavailable - load cancelled")
	if p.pages[0].note.Text() != "Unavailable - load cancelled" {
		t.Error("the page status did not reach the form")
	}
}

// Every page's description is two lines that fit the pane of an 100-column
// terminal, so none pushes the grid down or is cut (gossms 7f04fad).
func TestRoleDetailsDescriptionsAreTwoShortLines(t *testing.T) {
	for tab, label := range roleDetailTabs {
		lines := strings.Split(roleDetailsInfo(nil, tab), "\n")
		if len(lines) != 2 {
			t.Errorf("%s: %d lines, want 2", label, len(lines))
		}
		for _, line := range lines {
			if core.DisplayWidth(line) > 66 {
				t.Errorf("%s: %d columns: %q", label, core.DisplayWidth(line), line)
			}
		}
	}
}

// Refreshing a role while another node is shown drops every page it had
// read, not General alone: coming back reads them again.
func TestRefreshingAnUnshownRoleDropsItsPages(t *testing.T) {
	a, browser, _, node := newRoleDetailsBrowser(t)
	p := browser.principalPane
	p.group.SetActiveIndex(1)
	drainUntil(t, a, func() bool { return p.pages[1].ready }, "Members")
	members := p.pages[1].currentNode
	browser.ShowNodeDetails(a, nil)
	if browser.childCache[members] == nil {
		t.Fatal("fixture: Members was not cached")
	}
	browser.Invalidate(a, node)
	if browser.childCache[members] != nil || browser.childCache[node] != nil {
		t.Error("the role's Refresh left a page cached")
	}
}

// A Refresh keeps the cursor on its row on the pages whose first cell repeats
// (a role's many objects of one database, a member granted by two roles):
// with a row added above it and its changeable columns changed. The row was
// known by its first cell, so the cursor went to the first of them.
func TestRoleDetailsRefreshKeepsTheCursorOnItsRow(t *testing.T) {
	_, browser, _, _ := newRoleDetailsBrowser(t)
	p := browser.principalPane
	members := roleMembershipColumns("Member")
	for _, tc := range []struct {
		page          int
		cols          []string
		before, after [][]string
	}{
		{1, members,
			[][]string{{"alice", "postgres", "No", "Yes", "Yes"}, {"alice", "radu", "No", "Yes", "Yes"}},
			[][]string{{"aaron", "postgres", "No", "Yes", "Yes"}, {"alice", "postgres", "No", "Yes", "Yes"}, {"alice", "radu", "Yes", "No", "No"}}},
		{3, rolePrivilegeColumns,
			[][]string{
				{"appdb", "table", "public.u", "", "SELECT", "app", "radu", "Yes"},
				{"appdb", "table", "public.u", "", "SELECT", "app", "bob", "No"}},
			[][]string{
				{"appdb", "table", "public.a", "", "SELECT", "app", "bob", "No"},
				{"appdb", "table", "public.u", "", "SELECT", "app", "radu", "Yes"},
				{"appdb", "table", "public.u", "", "SELECT", "app", "bob", "Yes"}}},
		{4, []string{"Database", "Type", "Object"},
			[][]string{{"appdb", "table", "public.t"}, {"appdb", "table", "public.u"}},
			[][]string{{"appdb", "table", "public.a"}, {"appdb", "table", "public.t"}, {"appdb", "table", "public.u"}}},
	} {
		p.install(tc.page, &detailResult{cols: tc.cols, rows: tc.before})
		grid := p.group.Grid(tc.page)
		grid.SetSelectedCell(1, 1)
		p.install(tc.page, &detailResult{cols: tc.cols, rows: tc.after})
		if row, col := grid.SelectedCell(); row != 2 || col != 1 {
			t.Errorf("%s: cursor = (%d,%d), want (2,1)", roleDetailTabs[tc.page], row, col)
		}
	}
}

// Job History's rows are runs, many of one job: a Refresh keeps the cursor on
// the run, with newer ones above it and its own status moved on.
func TestJobHistoryRefreshKeepsTheCursorOnItsRun(t *testing.T) {
	a := newTestApp()
	node, _ := newConnectedNode("Job History")
	node.data.Type = NodeCronJobHistory
	run := func(id, status string) []string {
		return []string{"nightly", id, status, "", "", "app", "radu", "SELECT 1", ""}
	}
	db := NewDetailBrowser()
	db.SetBounds(0, 0, 100, 30)
	db.cache[node] = &detailResult{cols: cronRunColumns, rows: [][]string{run("3", "running"), run("2", "running"), run("1", "failed")}}
	db.ShowNodeDetails(a, node)
	db.grid.SetSelectedCell(1, 2)
	db.RefreshCurrent(a)
	db.applyResult(&detailResult{cols: cronRunColumns, rows: [][]string{run("4", "running"), run("3", "running"), run("2", "succeeded"), run("1", "failed")}})
	if row, col := db.grid.SelectedCell(); row != 2 || col != 2 {
		t.Errorf("cursor = (%d,%d), want (2,2)", row, col)
	}
}
