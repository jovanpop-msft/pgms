package tui

import (
	"testing"

	"github.com/radix29/gokit/slicex"
)

// A double-click in Object Explorer Details navigates into the row's object,
// as SSMS's does: the tree selects the child the row stands for. The pane's
// labels are its own (a table's row is "app.orders" where the tree adds an
// extension's name), so the row object's key is what finds the child, the
// label only where a view has no row objects.

// drillTree is a connected server with one Tables folder holding objs as its
// children, shown in a Details pane listing the same objects under labels the
// tree doesn't use. loaded false leaves the folder's children unloaded, as
// before its first expand.
func drillTree(t *testing.T, objs []nodeData, loaded bool) (*App, *DetailBrowser, *explorerNode) {
	t.Helper()
	a := newTestApp()
	sc := addTestConn(a, "srv")
	root := a.explorer.tree.Roots()[0]
	folder := &explorerNode{label: "Tables", data: nodeData{Type: NodeTables, conn: sc}}
	a.explorer.SetChildren(root, []*explorerNode{folder})
	root.Expanded = true
	if loaded {
		a.explorer.SetChildren(folder, drillChildren(objs))
	}
	pane := a.newDetailBrowser()
	pane.SetBounds(0, 0, 80, 20)
	pane.currentNode = folder
	rows := slicex.Map(objs, func(o nodeData) []string { return []string{"pane label " + o.Name} })
	pane.showRows([]string{"Name"}, rows, objs)
	return a, pane, folder
}

func drillChildren(objs []nodeData) []*explorerNode {
	return slicex.Map(objs, func(o nodeData) *explorerNode {
		return &explorerNode{label: o.Schema + "." + o.Name, data: o}
	})
}

func drillObjs() []nodeData {
	return []nodeData{
		{Type: NodeTable, Schema: "public", Name: "Alpha"},
		{Type: NodeTable, Schema: "sales", Name: "Beta"},
		{Type: NodeTable, Schema: "sales", Name: "Gamma"},
	}
}

// doubleClickRow is the grid's double-click on row, after its first press
// selected the row.
func doubleClickRow(pane *DetailBrowser, row int) {
	pane.grid.SetSelectedCell(row, 0)
	pane.grid.OnRowDoubleClick(row)
}

func TestDetailsDoubleClickSelectsTheRowsChild(t *testing.T) {
	a, pane, folder := drillTree(t, drillObjs(), true)
	doubleClickRow(pane, 1)
	got := a.explorer.Selected()
	if got == nil || got.data.Name != "Beta" {
		t.Fatalf("selected %v, want the Beta table", got)
	}
	if !folder.Expanded {
		t.Error("the folder stayed collapsed over the selected child")
	}
	if pane.grid.OverlayActive() {
		t.Error("a row that navigated also opened Show Value")
	}
}

func TestDetailsDoubleClickWaitsForTheFoldersLoad(t *testing.T) {
	a, pane, folder := drillTree(t, drillObjs(), false)
	// Expanded with nothing loaded: its load is in flight, so the drill must
	// wait for it, not start another (which a test App can't run).
	folder.Expanded = true
	doubleClickRow(pane, 2)
	if a.explorer.drill == nil {
		t.Fatal("no drill pending on an unloaded folder")
	}
	a.explorer.SetChildren(folder, drillChildren(drillObjs()))
	if got := a.explorer.Selected(); got == nil || got.data.Name != "Gamma" {
		t.Fatalf("selected %v once the load landed, want the Gamma table", got)
	}
	if a.explorer.drill != nil {
		t.Error("the drill outlived its load")
	}
}

func TestASelectionBeforeTheLoadCancelsTheDrill(t *testing.T) {
	a, pane, folder := drillTree(t, drillObjs(), false)
	folder.Expanded = true
	doubleClickRow(pane, 2)
	root := a.explorer.tree.Roots()[0]
	a.explorer.view.SelectID(root.ID()) // the user moved on
	a.explorer.SetChildren(folder, drillChildren(drillObjs()))
	if got := a.explorer.Selected(); got != root {
		t.Errorf("selected %v, want the server the user picked", got)
	}
}

func TestDetailsDoubleClickOpensTheChildsSchemaGroup(t *testing.T) {
	a, pane, folder := drillTree(t, drillObjs(), false)
	a.groupBySchema = true
	a.explorer.SetChildren(folder, drillChildren(drillObjs()))
	doubleClickRow(pane, 1)
	got := a.explorer.Selected()
	if got == nil || got.data.Name != "Beta" {
		t.Fatalf("selected %v, want the Beta table", got)
	}
	if g := got.Parent; g.data.Type != NodeSchemaGroup || !g.Expanded {
		t.Errorf("the table's parent is %v (expanded %v), want its expanded schema group", g.label, g.Expanded)
	}
}

func TestADetailsRowStandingForNoChildShowsItsValue(t *testing.T) {
	a, pane, _ := drillTree(t, drillObjs(), true)
	pane.showRows([]string{"Property", "Value"}, [][]string{{"Name", "Tables"}}, nil)
	before := a.explorer.Selected()
	doubleClickRow(pane, 0)
	if a.explorer.Selected() != before {
		t.Error("a Property/Value row moved the tree selection")
	}
	if !pane.grid.OverlayActive() {
		t.Error("a Property/Value row's double-click did not show its value")
	}
}

// The server's and a database's views are Property/Value records whose
// leading rows are the node's folders: those navigate, the properties under
// them don't.
func TestARecordsFolderRowNavigatesAndItsPropertiesDont(t *testing.T) {
	a := newTestApp()
	sc := addTestConn(a, "srv")
	root := a.explorer.tree.Roots()[0]
	a.explorer.tree.Load = func(*explorerNode) {}
	databases, roles := testFolder(sc, NodeDatabases), testFolder(sc, NodeRoles)
	a.explorer.SetChildren(root, []*explorerNode{databases, roles})
	pane := a.newDetailBrowser()
	pane.SetBounds(0, 0, 80, 20)
	pane.currentNode = root
	pane.showRows(propertyValueColumns, [][]string{
		{"Databases", detailFolderValue},
		{"Roles", detailFolderValue},
		{"Roles", "a property that happens to share a folder's name"},
	}, nil)

	doubleClickRow(pane, 1)
	if got := a.explorer.Selected(); got != roles {
		t.Fatalf("selected %v, want the Roles folder", got)
	}
	a.explorer.view.SelectID(root.ID())
	doubleClickRow(pane, 2)
	if got := a.explorer.Selected(); got != root {
		t.Errorf("a property row navigated to %v", got)
	}
}

// A record lists the node's folders as the tree's loader builds them; a
// database nobody may connect to has none (its expand is a note).
func TestChildFolderRowsListsFoldersNotNotes(t *testing.T) {
	f, l := fakeLoader(t)
	onCron(f, false)
	server := childFolderRows(t.Context(), l.sc, &explorerNode{data: nodeData{Type: NodeServer}})
	if len(server) == 0 || server[0][0] != "Databases" || server[0][1] != detailFolderValue {
		t.Errorf("server folders = %v, want Databases first, as folder rows", server)
	}
	closed := &explorerNode{data: nodeData{Type: NodeDatabase, DBName: "d", Disabled: true}}
	if rows := childFolderRows(t.Context(), nil, closed); len(rows) != 0 {
		t.Errorf("a database allowing no connections listed %v, want no folders", rows)
	}
}
