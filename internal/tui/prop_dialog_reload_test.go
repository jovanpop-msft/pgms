package tui

import (
	"errors"
	"slices"
	"testing"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
)

// A Properties dialog whose writes can change how the tree lists an object —
// its label, its dimming, its folder — reloads the folders listing it after an
// Apply, or the tree goes on naming the old one, and every menu action on the
// node with it (gossms's prop_dialog_reload_test.go, 2274b0c). The same folder
// type elsewhere is left alone. A dialog that reloads nothing says why its
// writes cannot; every dialog is one or the other. One that writes an owner or
// grants, which the node's menus are gated on, reloads on those alone (W77).
func TestPropertiesApplyReloadsTheFolderListingTheObject(t *testing.T) {
	const dbName, other = pgmotest.DefaultDatabase, "otherdb"
	in := func(db string, types ...NodeType) []nodeData {
		return slicex.Map(types, func(typ NodeType) nodeData { return nodeData{Type: typ, DBName: db} })
	}
	cases := []struct {
		pages string // the dialog's …PropPages constructor
		open  func(a *App, sc *dbconn.ServerConn)
		want  []nodeData // folders that must reload
		other []nodeData // folders that must not
		none  string     // why nothing reloads
		// object is the sheet's object, for a dialog that reloads the one folder
		// listing it, after a changed owner or grant alone (showReloadingRights).
		object nodeData
	}{
		{pages: "cronJobPropPages", open: func(a *App, sc *dbconn.ServerConn) { a.showCronJobPropertiesFor(sc, dbName, 1, "job") },
			want: in(dbName, NodeCronJobs), other: in(other, NodeCronJobs)},
		{pages: "databasePropPages", open: func(a *App, sc *dbconn.ServerConn) { a.showDatabasePropertiesFor(sc, dbName) },
			want: in("", NodeDatabases, NodeTemplateDatabases), other: in("", NodeLoginRoles)},
		{pages: "extensionPropPages", open: func(a *App, sc *dbconn.ServerConn) { a.showExtensionPropertiesFor(sc, dbName, "hstore") },
			want: in(dbName, NodeExtensions, NodeFunctions, NodeDataTypes, NodeTables, NodeSchemas), other: append(in(other, NodeFunctions), in(dbName, NodePublications)...)},
		{pages: "rolePropPages", open: func(a *App, sc *dbconn.ServerConn) { a.showRolePropertiesFor(sc, "bob") },
			want: in("", NodeLoginRoles, NodeGroupRoles, NodeSystemRoles), other: in("", NodeDatabases)},
		{pages: "settingsPropPages", open: func(a *App, sc *dbconn.ServerConn) { a.showSettingsPropertiesFor(sc, "work_mem") },
			want: in("", NodeSettings), other: in("", NodeDatabases)},

		{pages: "indexPropPages", open: func(a *App, sc *dbconn.ServerConn) {
			a.showIndexPropertiesFor(indexRelation{sc: sc, dbName: dbName, schema: "app", rel: "t"}, "ix")
		}, none: "Apply writes the tablespace, options and comment; the label is name, method, unique and valid, and the Reindex button that can change valid reloads by itself"},
		{pages: "functionPropPages", open: func(a *App, sc *dbconn.ServerConn) {
			a.showFunctionPropertiesFor(routineKey{sc: sc, dbName: dbName, schema: "app", name: "f", args: "integer"})
		}, want: in(dbName, NodeFunctions, NodeSystemFunctions), other: append(in(other, NodeFunctions), in(dbName, NodeProcedures)...),
			object: nodeData{Type: NodeFunction, DBName: dbName, Schema: "app", Name: "f", Args: "integer"}},
		{pages: "procedurePropPages", open: func(a *App, sc *dbconn.ServerConn) {
			a.showProcedurePropertiesFor(routineKey{sc: sc, dbName: dbName, schema: "app", name: "p", args: "text"})
		}, want: in(dbName, NodeProcedures), other: append(in(other, NodeProcedures), in(dbName, NodeFunctions)...),
			object: nodeData{Type: NodeProcedure, DBName: dbName, Schema: "app", Name: "p", Args: "text"}},
		{pages: "schemaPropPages", open: func(a *App, sc *dbconn.ServerConn) {
			a.showSchemaPropertiesFor(sc, dbName, "app")
		}, want: in(dbName, NodeSchemas, NodeSystemSchemas), other: append(in(other, NodeSchemas), in(dbName, NodeTables)...),
			object: nodeData{Type: NodeSchema, DBName: dbName, Name: "app"}},
		{pages: "sequencePropPages", open: func(a *App, sc *dbconn.ServerConn) {
			a.showSequencePropertiesFor(sc, dbName, "app", "s")
		}, want: in(dbName, NodeSequences), other: append(in(other, NodeSequences), in(dbName, NodeTables)...),
			object: nodeData{Type: NodeSequence, DBName: dbName, Schema: "app", Name: "s"}},
		{pages: "tablePropPages", open: func(a *App, sc *dbconn.ServerConn) {
			a.showTablePropertiesFor(sc, dbName, "app", "t")
		}, want: in(dbName, NodeTables, NodeSystemTables, NodePartitions, NodeSequences), other: append(in(other, NodeTables, NodeSequences), in(dbName, NodeViews)...),
			object: nodeData{Type: NodeTable, DBName: dbName, Schema: "app", Name: "t"}},
		{pages: "tablespacePropPages", open: func(a *App, sc *dbconn.ServerConn) {
			a.showTablespacePropertiesFor(sc, "fast")
		}, want: in("", NodeTablespaces), other: in("", NodeDatabases),
			object: nodeData{Type: NodeTablespace, Name: "fast"}},
		{pages: "viewPropPages", open: func(a *App, sc *dbconn.ServerConn) {
			a.showViewPropertiesFor(sc, dbName, "app", "v")
		}, want: in(dbName, NodeViews, NodeSystemViews), other: append(in(other, NodeViews), in(dbName, NodeTables)...),
			object: nodeData{Type: NodeView, DBName: dbName, Schema: "app", Name: "v"}},
		{pages: "matviewPropPages", open: func(a *App, sc *dbconn.ServerConn) {
			a.showMatviewPropertiesFor(sc, dbName, "app", "m")
		}, want: in(dbName, NodeMaterializedViews), other: append(in(other, NodeMaterializedViews), in(dbName, NodeViews)...),
			object: nodeData{Type: NodeMaterializedView, DBName: dbName, Schema: "app", Name: "m"}},
		{pages: "publicationPropPages", open: func(a *App, sc *dbconn.ServerConn) { a.showPublicationPropertiesFor(sc, dbName, "pub") },
			none: "read-only"},
		{pages: "subscriptionPropPages", open: func(a *App, sc *dbconn.ServerConn) { a.showSubscriptionPropertiesFor(sc, dbName, "sub") },
			none: "read-only"},
	}
	var covered []string
	for _, tc := range cases {
		covered = append(covered, tc.pages)
		t.Run(tc.pages, func(t *testing.T) {
			if (tc.none == "") != (len(tc.want) > 0) {
				t.Fatal("a case names the folders to reload, or why there are none")
			}
			f := pgmotest.New(t)
			a := newTestApp()
			sc := addTestConn(a, "srv")
			sc.Server = f.Server()
			f.OnFunc(func(pgmotest.Query) bool { return true }, pgmotest.Fail(errors.New("not scripted: the page load")))
			oe := a.explorer
			oe.tree.Load = func(*explorerNode) {}
			// Each folder holds one object, under a parent of its own, so the
			// search has to descend to find it.
			leafOf := map[*explorerNode]nodeData{}
			var parents []*explorerNode
			for _, d := range slices.Concat(tc.want, tc.other) {
				parents = append(parents, testFolder(sc, NodeReplication))
				d.conn = sc
				folder := &explorerNode{label: "folder", data: d}
				leaf := &explorerNode{label: "object", data: nodeData{Type: NodeError, conn: sc}}
				if tc.object.Name != "" {
					leaf.data = tc.object
					leaf.data.conn = sc
				}
				oe.SetChildren(parents[len(parents)-1], []*explorerNode{folder})
				oe.SetChildren(folder, []*explorerNode{leaf})
				leafOf[leaf] = d
			}
			oe.SetChildren(oe.tree.Roots()[0], parents)

			tc.open(a, sc)
			d := a.propDialog()
			// The first page's load runs on a goroutine: its reads all fail, and
			// the case waits for it so none is in flight when the fake closes.
			drainUntil(t, a, func() bool { return len(d.pageRuns) == 0 }, "the first page's load")
			if !d.Visible() {
				t.Fatal("the dialog did not open")
			}
			if tc.none != "" {
				if d.onSaved != nil {
					t.Error("reloads folders after a write: name them here")
				}
				return
			}
			if d.onSaved == nil {
				t.Fatal("reloads nothing after a write")
			}
			if tc.object.Name != "" {
				d.onSaved()
				for leaf, data := range leafOf {
					if leaf.Retired() {
						t.Errorf("folder %s reloaded after a write of neither owner nor grants", nodeTypeName(data.Type))
					}
				}
				d.rightsWritten = true
			}
			d.onSaved()
			for leaf, data := range leafOf {
				want := slices.ContainsFunc(tc.want, func(w nodeData) bool { return w.Type == data.Type && w.DBName == data.DBName })
				if leaf.Retired() != want {
					t.Errorf("folder %s of %q reloaded = %v, want %v", nodeTypeName(data.Type), data.DBName, leaf.Retired(), want)
				}
			}
		})
	}
	slices.Sort(covered)
	if want := propPageConstructors(t); !slices.Equal(covered, want) {
		t.Errorf("Properties dialogs:\n  covered     %v\n  constructed %v", covered, want)
	}
}
