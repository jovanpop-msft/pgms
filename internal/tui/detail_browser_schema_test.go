package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo/pgmotest"
)

// A schema's Details is gossms's composite: its record above Tables, Views,
// Procedures, Functions and Privileges tabs, each carrying the schema. The
// Tables tab lists its database's Tables folder narrowed to the schema on
// the server, sizes included, and keeps no other schema's row.
func TestSchemaDetailsComposite(t *testing.T) {
	f := pgmotest.New(t)
	f.On("FROM pg_catalog.pg_namespace n", rowsOf(schemaTypes, schemaRow("app")))
	f.On("pg_total_relation_size", rowsOf([]uint32{pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID, pgtype.Int8OID, pgtype.Int8OID, pgtype.Int8OID, pgtype.Int8OID, pgtype.Int8OID, pgtype.Int8OID, pgtype.Int8OID},
		[]any{uint32(1), "app", "orders", int64(8192), int64(16384), int64(24576), int64(3), int64(0), int64(0), int64(0)}))
	f.On(tablesListMatch, rowsOf(tableTypes, tableRow("app", "orders", "", false), tableRow("other", "stray", "", false)))
	a, db, sc := detailsApp(f)
	db.SetBounds(0, 0, 100, 30)
	node := &explorerNode{label: "app", data: nodeData{Type: NodeSchema, DBName: pgmotest.DefaultDatabase, Name: "app", conn: sc}}
	db.ShowNodeDetails(a, node)
	waitComposite(t, a, db)

	p := db.objectPane
	if p == nil || p.tabs == nil || p.definition != nil {
		t.Fatalf("pane %+v: want a schema composite", p)
	}
	if got, want := p.tabs.Labels, []string{"Tables", "Views", "Procedures", "Functions", "Privileges"}; !slices.Equal(got, want) {
		t.Errorf("tabs %q, want %q", got, want)
	}
	drainUntil(t, a, func() bool { return propertyValue(p, "Owner") != "" }, "the summary")
	for label, want := range map[string]string{"Name": "app", "OID": "20000", "Owner": "app", "Is System": "False", "Comment": "(none)"} {
		if got := propertyValue(p, label); got != want {
			t.Errorf("%s = %q, want %q", label, got, want)
		}
	}
	drainUntil(t, a, func() bool { _, ok := db.childCache[p.child.currentNode]; return ok }, "the Tables tab")
	c := p.child
	if c.currentNode.data.Type != NodeTables || c.currentNode.data.Schema != "app" || c.currentNode.Parent != node {
		t.Errorf("child shows %+v, want the schema's Tables", c.currentNode.data)
	}
	if len(c.rowObjs) != 1 || c.rowObjs[0].Name != "orders" {
		t.Errorf("Tables tab lists %+v, want app.orders alone", c.rowObjs)
	}
	// No folder in the tree to drill through: Enter is withheld, not dead.
	if c.drillMatch(0) != nil {
		t.Error("a schema tab's row offers a drill")
	}
	if got := column(c, "Total Size"); !slices.Equal(got, []string{"24.0 KB"}) {
		t.Errorf("Total Size = %q, want 24.0 KB", got)
	}
	for _, q := range f.Queries() {
		if (strings.Contains(q.Text, tablesListMatch) || strings.Contains(q.Text, "pg_total_relation_size")) && !slices.Contains(q.Args, any("app")) {
			t.Errorf("%q read with %v, want it narrowed to schema app", q.Text[:40], q.Args)
		}
	}
}

// A system schema's tabs are the System folders, where its objects are
// listed; Procedures has no System half.
func TestSchemaFolderDetailsSystem(t *testing.T) {
	for _, system := range []bool{false, true} {
		node := &explorerNode{data: nodeData{Type: NodeSchema, DBName: "db", Name: "s", System: system}}
		r := schemaFolderDetails(loaderCtx{}, node)
		want := []NodeType{NodeTables, NodeViews, NodeProcedures, NodeFunctions, NodeSchemaPrivileges}
		if system {
			want = []NodeType{NodeSystemTables, NodeSystemViews, NodeProcedures, NodeSystemFunctions, NodeSchemaPrivileges}
		}
		for i, o := range r.objs {
			if o.Type != want[i] || o.Schema != "s" || o.DBName != "db" {
				t.Errorf("system %v: tab %d = %+v, want %s in db's s", system, i, o, nodeTypeName(want[i]))
			}
		}
	}
}

// A change to a family's folder, any schema's, or to one of its objects in
// the tab's schema stales the tab; another family, database or schema does
// not.
func TestSchemaDetailDependsOn(t *testing.T) {
	schema := &explorerNode{data: nodeData{Type: NodeSchema, DBName: "db", Name: "app"}}
	tab := func(typ NodeType) *explorerNode {
		return &explorerNode{Parent: schema, data: nodeData{Type: typ, DBName: "db", Schema: "app"}}
	}

	for _, c := range []struct {
		tab    NodeType
		source nodeData
		want   bool
	}{
		{NodeTables, nodeData{Type: NodeTables, DBName: "db"}, true},
		{NodeSystemTables, nodeData{Type: NodeDatabase, DBName: "db", Name: "db"}, true},
		{NodeViews, nodeData{Type: NodeDatabase, DBName: "db", Name: "db"}, false},
		{NodeSystemTables, nodeData{Type: NodeTables, DBName: "db"}, true},
		{NodeTables, nodeData{Type: NodeTable, DBName: "db", Schema: "app", Name: "t"}, true},
		{NodeTables, nodeData{Type: NodeTable, DBName: "db", Schema: "web", Name: "t"}, false},
		{NodeTables, nodeData{Type: NodeIndexes, Relation: NodeTable, DBName: "db", Schema: "app"}, true},
		{NodeTables, nodeData{Type: NodeConstraints, Relation: NodeTable, DBName: "db", Schema: "app"}, true},
		{NodeTables, nodeData{Type: NodeColumns, Relation: NodeTable, DBName: "db", Schema: "app"}, true},
		{NodeTables, nodeData{Type: NodeIndexes, Relation: NodeMaterializedView, DBName: "db", Schema: "app"}, false},
		{NodeTables, nodeData{Type: NodeTables, DBName: "other"}, false},
		{NodeTables, nodeData{Type: NodeViews, DBName: "db"}, false},
		{NodeViews, nodeData{Type: NodeSchemaGroup, GroupOf: NodeViews, DBName: "db", Schema: "app"}, true},
		{NodeProcedures, nodeData{Type: NodeProcedure, DBName: "db", Schema: "app", Name: "p"}, true},
		{NodeFunctions, nodeData{Type: NodeSystemFunctions, DBName: "db"}, true},
		{NodeSchemaPrivileges, nodeData{Type: NodeSchema, DBName: "db", Name: "app"}, false},
		{NodeSchemaPrivileges, nodeData{Type: NodeGroupRoles}, true},
	} {
		if got := schemaDetailDependsOn(tab(c.tab), c.source); got != c.want {
			t.Errorf("%s tab on %+v = %v, want %v", nodeTypeName(c.tab), c.source, got, c.want)
		}
	}
	if schemaDetailDependsOn(&explorerNode{data: nodeData{Type: NodeTables, DBName: "db"}}, nodeData{Type: NodeTables, DBName: "db"}) {
		t.Error("the tree's own Tables folder is no schema tab")
	}
}

func TestSchemaPropertiesFromListingInvalidatesPrivileges(t *testing.T) {
	a := newTestApp()
	a.detailBrowser = a.newDetailBrowser()
	list := &explorerNode{data: nodeData{Type: NodeSchemas, DBName: "appdb"}}
	otherList := &explorerNode{data: nodeData{Type: NodeSchemas, DBName: "otherdb"}}
	acl := func(list *explorerNode) *explorerNode {
		schema := &explorerNode{Parent: list, data: nodeData{Type: NodeSchema, DBName: list.data.DBName, Name: "app"}}
		return &explorerNode{Parent: schema, data: nodeData{Type: NodeSchemaPrivileges, DBName: list.data.DBName, Schema: "app"}}
	}
	changed, other := acl(list), acl(otherList)
	cache := a.detailBrowser.childCache
	cache[changed], cache[other] = &detailResult{}, &detailResult{}

	(&PropDialog{app: a, detailNode: list}).staleDetails()
	if cache[changed] != nil {
		t.Error("saving Schema Properties from its list left the old ACL cached")
	}
	if cache[other] == nil {
		t.Error("saving Schema Properties evicted another database's ACL")
	}
}

func TestSchemaTabPropertiesRefreshTheObjectsOtherDetails(t *testing.T) {
	a := newTestApp()
	a.detailBrowser = a.newDetailBrowser()
	sc := addTestConn(a, "srv")
	folderData := nodeData{Type: NodeTables, DBName: "db", conn: sc}
	list := &explorerNode{data: folderData}
	schema := &explorerNode{data: nodeData{Type: NodeSchema, DBName: "db", Name: "app", conn: sc}}
	folderData.Schema = "app"
	tab := &explorerNode{Parent: schema, data: folderData}
	data := nodeData{Type: NodeTable, DBName: "db", Schema: "app", Name: "orders"}
	target := &explorerNode{Parent: tab, data: data}
	treeObject := &explorerNode{Parent: list, data: data}
	group := &explorerNode{Parent: list, data: nodeData{Type: NodeSchemaGroup, GroupOf: NodeTables, DBName: "db", Schema: "app"}}
	otherGroup := &explorerNode{Parent: list, data: nodeData{Type: NodeSchemaGroup, GroupOf: NodeTables, DBName: "db", Schema: "other"}}
	unrelated := &explorerNode{Parent: list, data: nodeData{Type: NodeTable, DBName: "db", Schema: "app", Name: "other"}}
	cache := a.detailBrowser.cache
	for _, n := range []*explorerNode{list, treeObject, group, otherGroup, unrelated} {
		cache[n] = &detailResult{}
	}
	(&PropDialog{app: a, detailNode: schema, detailTarget: target}).staleDetails()
	if cache[list] != nil || cache[treeObject] != nil || cache[group] != nil || cache[otherGroup] == nil || cache[unrelated] == nil {
		t.Fatal("saving from the schema tab must invalidate the edited table and its listings, but not another table or group")
	}
}
