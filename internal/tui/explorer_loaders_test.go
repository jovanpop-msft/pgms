package tui

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/db"
)

// fakeLoader is a loaderCtx over a pgmotest fake: pgmo's own queries and
// scanning run against canned rows, so a change in a listing's shape fails
// here rather than on a server.
func fakeLoader(t *testing.T) (*pgmotest.Fake, loaderCtx) {
	t.Helper()
	f := pgmotest.New(t)
	return f, loaderCtx{ctx: context.Background(), sc: &db.ServerConn{Server: f.Server()}}
}

func rowsOf(types []uint32, rows ...[]any) pgmotest.Responder {
	return func(pgmotest.Query) pgmotest.Result { return pgmotest.Result{Types: types, Rows: rows} }
}

func labels(ns []*explorerNode) []string {
	return slicex.Map(ns, func(n *explorerNode) string { return n.label })
}

// The server's folders and a database's are fixed, and each carries the
// connection and the database every loader below it reads.
func TestStaticLoadersPropagateDBName(t *testing.T) {
	f, l := fakeLoader(t)
	onCron(f, false)
	server, err := loadServerChildren(l, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := labels(server), []string{"Databases", "Roles", "Tablespaces", "Settings", "Replication"}; !slices.Equal(got, want) {
		t.Errorf("server children = %v, want %v", got, want)
	}

	dbNode := l.node("app", NodeDatabase, "", "app", "app")
	children, err := loadDatabaseChildren(l, dbNode)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Tables", "Views", "Materialized Views", "Functions", "Procedures", "Sequences",
		"Schemas", "Foreign Tables", "Types", "Domains", "Aggregates", "Extensions", "Event Triggers",
		"Foreign Data Wrappers", "Publications", "Subscriptions"}
	if got := labels(children); !slices.Equal(got, want) {
		t.Errorf("database children = %v, want %v", got, want)
	}
	for _, c := range children {
		if c.data.DBName != "app" || c.data.conn != l.sc {
			t.Errorf("%s: DBName %q conn %p, want app and the loader's", c.label, c.data.DBName, c.data.conn)
		}
	}
}

// A database nobody may connect to answers its expand with why, rather than
// fourteen folders each failing to dial it.
func TestDisabledDatabaseSaysWhy(t *testing.T) {
	_, l := fakeLoader(t)
	n := l.node("template0", NodeDatabase, "", "template0", "template0")
	n.data.Disabled = true
	if _, err := loadDatabaseChildren(l, n); err == nil {
		t.Fatal("a database that allows no connections loaded its folders")
	}
}

var databaseTypes = []uint32{pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.BoolOID, pgtype.BoolOID, pgtype.Int4OID, pgtype.TextOID,
	pgtype.TextArrayOID, pgtype.BoolOID,
	pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.BoolArrayOID,
	pgtype.TextOID}

// databaseRow is pg_database's row for name in pgmo's SELECT order, its ACL
// never set (PUBLIC's CONNECT).
func databaseRow(name string, template, allowConn bool, connLimit int) []any {
	return []any{uint32(16390), name, "postgres", "UTF8", "c", "C.UTF-8", "C.UTF-8", "", "", "",
		template, allowConn, connLimit, "pg_default", nil, true,
		[]string{""}, []string{"postgres"}, []string{"CONNECT"}, []bool{false}, ""}
}

// The Databases folder lists the user databases after a Template Databases
// folder, which lists the templates; a database that allows no connections,
// or a failed DROP left invalid, is dimmed.
func TestDatabasesLoaderSplitsTemplates(t *testing.T) {
	f, l := fakeLoader(t)
	f.On("FROM pg_catalog.pg_database d", rowsOf(databaseTypes,
		databaseRow("app", false, true, -1),
		databaseRow("closed", false, false, -1),
		databaseRow("half_dropped", false, true, -2),
		databaseRow("template0", true, false, -1),
		databaseRow("template1", true, true, -1)))

	user, err := databasesLoader(false)(l, l.folder(NodeDatabases, ""))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := labels(user), []string{"Template Databases", "app", "closed", "half_dropped"}; !slices.Equal(got, want) {
		t.Fatalf("Databases = %v, want %v", got, want)
	}
	if user[0].data.Type != NodeTemplateDatabases {
		t.Errorf("first child is %s, want the Template Databases folder", nodeTypeName(user[0].data.Type))
	}
	for _, n := range user[1:] {
		if n.data.Type != NodeDatabase || n.data.DBName != n.label || n.data.Name != n.label {
			t.Errorf("%s: type %s DBName %q Name %q", n.label, nodeTypeName(n.data.Type), n.data.DBName, n.data.Name)
		}
		if want := n.label != "app"; n.data.Disabled != want {
			t.Errorf("%s: Disabled = %v, want %v", n.label, n.data.Disabled, want)
		}
	}

	templates, err := databasesLoader(true)(l, l.folder(NodeDatabases, ""))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := labels(templates), []string{"template0", "template1"}; !slices.Equal(got, want) {
		t.Errorf("Template Databases = %v, want %v", got, want)
	}
	// What the menus' writes are withheld and gated on (P8.7a).
	if d := templates[1].data; !d.Template || d.Owner != "postgres" {
		t.Errorf("template1: Template %v Owner %q", d.Template, d.Owner)
	}
	if d := user[1].data; d.Template || d.Owner != "postgres" {
		t.Errorf("app: Template %v Owner %q", d.Template, d.Owner)
	}
}

var tableTypes = []uint32{pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID, pgtype.TextOID,
	pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.TextOID, pgtype.TextArrayOID,
	pgtype.BoolOID, pgtype.BoolOID, pgtype.Int8OID, pgtype.BoolOID,
	pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.BoolArrayOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID}

// tableRow is pg_class's row for a table in pgmo's SELECT order.
func tableRow(schema, name, extension string, partition bool) []any {
	return []any{uint32(30001), schema, name, "own", false, extension,
		"r", "p", partition, "", "",
		nil, nil, "", nil,
		false, false, int64(0), true,
		nil, nil, nil, nil, "", "d", "", "", "heap", ""}
}

// The Tables folder is the System Tables folder, then schema.name for every
// table but a partition (its parent's, P8.2); an extension's table is marked
// with the extension. Every child is in the folder's database.
func TestTablesLoader(t *testing.T) {
	f, l := fakeLoader(t)
	f.On("FROM pg_catalog.pg_class c\nJOIN", rowsOf(tableTypes,
		tableRow("app", "orders", "", false),
		tableRow("app", "orders_2026", "", true),
		tableRow("public", "spatial_ref_sys", "postgis", false)))
	folder := l.folder(NodeTables, pgmotest.DefaultDatabase)

	got, err := tablesLoader(false)(l, folder)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"System Tables", "app.orders", "public.spatial_ref_sys [postgis]"}; !slices.Equal(labels(got), want) {
		t.Fatalf("Tables = %v, want %v", labels(got), want)
	}
	if got[0].data.Type != NodeSystemTables {
		t.Errorf("first child is %s, want System Tables", nodeTypeName(got[0].data.Type))
	}
	ext := got[2].data
	if ext.Type != NodeTable || ext.Schema != "public" || ext.Name != "spatial_ref_sys" || ext.Extension != "postgis" ||
		ext.DBName != pgmotest.DefaultDatabase || ext.Owner != "own" || ext.System {
		t.Errorf("extension table's data = %+v", ext)
	}

	// The System folder's own listing has no further System folder.
	sys, err := tablesLoader(true)(l, l.folder(NodeSystemTables, pgmotest.DefaultDatabase))
	if err != nil {
		t.Fatal(err)
	}
	if len(sys) != 2 || sys[0].data.Type != NodeTable {
		t.Errorf("System Tables = %v, want the two non-partition tables only", labels(sys))
	}

	// pgmo's IsSystem is the node's System: no Delete, Rename or Move (P8.7a).
	catalog := tableRow("pg_catalog", "pg_class", "", false)
	catalog[4] = true
	f2, l2 := fakeLoader(t)
	f2.On("FROM pg_catalog.pg_class c\nJOIN", rowsOf(tableTypes, catalog))
	sys, err = tablesLoader(true)(l2, l2.folder(NodeSystemTables, pgmotest.DefaultDatabase))
	if err != nil || len(sys) != 1 || !sys[0].data.System {
		t.Errorf("pg_class = %+v, %v; want marked System", sys, err)
	}
}

var roleTypes = []uint32{pgtype.OIDOID, pgtype.TextOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID,
	pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.Int4OID,
	pgtype.TimestamptzOID, pgtype.TextArrayOID,
	pgtype.TextArrayOID, pgtype.TextArrayOID,
	pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.BoolArrayOID, pgtype.BoolArrayOID, pgtype.BoolArrayOID,
	pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.BoolArrayOID, pgtype.BoolArrayOID, pgtype.BoolArrayOID,
	pgtype.TextOID}

// roleRow is pg_roles's row for a role in pgmo's SELECT order.
func roleRow(name string, login bool) []any {
	return []any{uint32(16400), name, false, true, false, false, login, false, false, -1,
		nil, nil, nil, nil,
		nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil,
		""}
}

// Login Roles lists the roles that can log in; Group Roles the rest, after
// the System Roles folder. Each leaf's type says which it is.
func TestRolesLoaderSplitsByLogin(t *testing.T) {
	f, l := fakeLoader(t)
	f.On("FROM pg_catalog.pg_roles r", rowsOf(roleTypes, roleRow("app", true), roleRow("readers", false)))

	login, err := rolesLoader(NodeLoginRoles)(l, l.folder(NodeLoginRoles, ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(login) != 1 || login[0].label != "app" || login[0].data.Type != NodeLoginRole {
		t.Errorf("Login Roles = %v, want [app] as a login role", labels(login))
	}
	group, err := rolesLoader(NodeGroupRoles)(l, l.folder(NodeGroupRoles, ""))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"System Roles", "readers"}; !slices.Equal(labels(group), want) || group[1].data.Type != NodeGroupRole {
		t.Errorf("Group Roles = %v, want %v", labels(group), want)
	}
	if group[1].data.System {
		t.Error("readers is marked System")
	}
	// System Roles' roles are predefined: no Delete, Rename (P8.7a).
	f2, l2 := fakeLoader(t)
	f2.On("FROM pg_catalog.pg_roles r", rowsOf(roleTypes, roleRow("pg_monitor", false)))
	sys, err := rolesLoader(NodeSystemRoles)(l2, l2.folder(NodeSystemRoles, ""))
	if err != nil || len(sys) != 1 || !sys[0].data.System {
		t.Errorf("System Roles = %+v, %v; want pg_monitor marked System", sys, err)
	}
}

// A routine's label carries its arguments and its key their types, so two
// overloads are two rows the selection can tell apart.
func TestRoutineNodeLabelsAndKeysOverloads(t *testing.T) {
	_, l := fakeLoader(t)
	r := &pgmo.RoutineIdentity{Schema: "public", Name: "digest", IdentityArguments: "bytea, text",
		ArgumentTypes: []pgmo.OID{17, 25}, ArgumentTypeNames: []string{"bytea", "text"}}
	n := l.routineNode(NodeFunction, "app", r, "pgcrypto")
	if want := "public.digest(bytea, text) [pgcrypto]"; n.label != want {
		t.Errorf("label = %q, want %q", n.label, want)
	}
	if n.data.Args != "bytea, text" || n.data.Name != "digest" || n.data.Schema != "public" {
		t.Errorf("data = %+v", n.data)
	}
	if !slices.Equal(n.data.ArgTypes, []pgmo.OID{17, 25}) {
		t.Errorf("ArgTypes = %v", n.data.ArgTypes)
	}
	// No arguments is an empty list, not nil: Script As names that overload
	// rather than asking for the name to be unique.
	none := l.routineNode(NodeFunction, "app", &pgmo.RoutineIdentity{Schema: "public", Name: "now"}, "")
	if none.data.ArgTypes == nil {
		t.Error("a routine without arguments has nil ArgTypes")
	}
}

// A permission refusal reads as the server's sentence; any other failure
// keeps its whole text.
func TestErrExplorerNodeShowsTheRefusal(t *testing.T) {
	f, l := fakeLoader(t)
	f.On("FROM pg_catalog.pg_class c\nJOIN", pgmotest.Fail(&pgconn.PgError{Code: "42501", Message: "permission denied for database app"}))
	_, err := tablesLoader(false)(l, l.folder(NodeTables, pgmotest.DefaultDatabase))
	if err == nil {
		t.Fatal("the refused read succeeded")
	}
	if got := errExplorerNode(err).label; got != "permission denied for database app" {
		t.Errorf("refusal label = %q", got)
	}
	if got := errExplorerNode(errNotConnected).label; got != "not connected" {
		t.Errorf("other error's label = %q", got)
	}
}

// A table's folders follow what it is: Partitions only on a partitioned one,
// none of a table's own on a view. Each folder carries its relation, which
// its loader reads by name.
func TestRelationFolders(t *testing.T) {
	_, l := fakeLoader(t)
	table := l.schemaNode(NodeTable, "app", "app", "orders", "")
	got, err := loadRelationChildren(l, table)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Columns", "Constraints", "Indexes", "Triggers", "Policies", "Rules", "Statistics", "Used by"}; !slices.Equal(labels(got), want) {
		t.Errorf("table folders = %v, want %v", labels(got), want)
	}
	for _, f := range got {
		if f.data.Schema != "app" || f.data.Name != "orders" || f.data.Relation != NodeTable || f.data.DBName != "app" {
			t.Errorf("%s folder data = %+v, want the table's", f.label, f.data)
		}
	}

	table.data.Partitioned = true
	got, _ = loadRelationChildren(l, table)
	if !slices.Contains(labels(got), "Partitions") {
		t.Errorf("partitioned table folders = %v, want Partitions among them", labels(got))
	}

	view := l.schemaNode(NodeView, "app", "app", "v", "")
	got, _ = loadRelationChildren(l, view)
	if want := []string{"Columns", "Triggers", "Rules", "Used by"}; !slices.Equal(labels(got), want) {
		t.Errorf("view folders = %v, want %v", labels(got), want)
	}
	for rel, folders := range relationFolders {
		if !hasChildren(rel) {
			t.Errorf("%s has folders but is not expandable", nodeTypeName(rel))
		}
		for _, f := range folders {
			if !isContainerNode(f) {
				t.Errorf("%s's %s is not a folder", nodeTypeName(rel), nodeTypeName(f))
			}
		}
	}
}

// The Partitions folder reads its table by name, then its partitions: each a
// table node of its own, labelled with its bound, a partitioned partition
// with Partitions of its own and a foreign one a foreign table.
func TestPartitionsLoader(t *testing.T) {
	f, l := fakeLoader(t)
	f.On("FROM pg_catalog.pg_class c\nJOIN", rowsOf(tableTypes, tableRow("app", "orders", "", false)))
	f.On("FROM pg_catalog.pg_inherits i", rowsOf(
		[]uint32{pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID,
			pgtype.BoolOID, pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.BoolArrayOID},
		[]any{uint32(30002), "app", "orders_2025", "p", "o2025", "FOR VALUES FROM (2025) TO (2026)", false,
			false, []string{"app"}, []string{"o2025"}, []string{"MAINTAIN"}, []bool{false}},
		[]any{uint32(30003), "app", "orders_old", "f", "", "DEFAULT", true, true, nil, nil, nil, nil}))
	folder := l.folder(NodePartitions, pgmotest.DefaultDatabase)
	folder.data.Schema, folder.data.Name, folder.data.Relation = "app", "orders", NodeTable

	got, err := loadPartitionsChildren(l, folder)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"app.orders_2025 (FOR VALUES FROM (2025) TO (2026))", "app.orders_old (DEFAULT) (Detach Pending)"}
	if !slices.Equal(labels(got), want) {
		t.Fatalf("Partitions = %v, want %v", labels(got), want)
	}
	if d := got[0].data; d.Type != NodeTable || !d.Partitioned || d.Schema != "app" || d.Name != "orders_2025" || d.Owner != "o2025" {
		t.Errorf("partitioned partition's data = %+v", d)
	}
	// Its own ACL too: MAINTAIN on the partition alone permits its
	// maintenance on 17 and later (W78).
	a := newTestApp()
	for _, tc := range []struct {
		v    pgmo.ServerVersion
		want bool
	}{{pgmo.PostgreSQL16, false}, {pgmo.PostgreSQL17, true}} {
		n := &explorerNode{data: got[0].data}
		n.Parent = &explorerNode{data: nodeData{Type: NodeDatabase, Owner: "other"}}
		n.data.Owner, n.data.conn = "other", probedConn(t, tc.v)
		for _, label := range []string{"Vacuum...", "Reindex..."} {
			if on, note := itemState(t, maintenanceSub(a, n), label); on != tc.want {
				t.Errorf("%v: %s on a partition granting MAINTAIN: enabled %v (%q), want %v", tc.v, label, on, note, tc.want)
			}
		}
	}
	// A partition keeps its own owner; one read as none takes its parent's.
	if d := got[1].data; d.Owner == "" || d.Owner == "o2025" {
		t.Errorf("foreign partition's owner = %q, want the parent's", d.Owner)
	}
	if d := got[1].data; d.Type != NodeForeignTable || d.Partitioned {
		t.Errorf("foreign partition's data = %+v", d)
	}
}

// A folder whose Relation is no relation says so rather than reading
// anything.
func TestPartsLoaderRefusesANonRelation(t *testing.T) {
	_, l := fakeLoader(t)
	folder := l.folder(NodeIndexes, pgmotest.DefaultDatabase)
	folder.data.Schema, folder.data.Name, folder.data.Relation = "app", "orders", NodeSetting
	if _, err := loadIndexesChildren(l, folder); err == nil {
		t.Error("a folder on a non-relation loaded")
	}
}

// A part is keyed by its relation too: two tables' columns of one name are
// two nodes, so a reload keeps the selection on the right one.
func TestPartNodesKeyedByRelation(t *testing.T) {
	_, l := fakeLoader(t)
	folderOf := func(table string) *explorerNode {
		f := l.folder(NodeColumns, "app")
		f.data.Schema, f.data.Name, f.data.Relation = "app", table, NodeTable
		return f
	}
	a := l.partNode(folderOf("a"), "id", NodeColumn, "app", "id")
	b := l.partNode(folderOf("b"), "id", NodeColumn, "app", "id")
	if a.data.Table != "a" || a.data.Relation != NodeTable {
		t.Errorf("part data = %+v, want the folder's relation", a.data)
	}
	if sameObject(a, b) {
		t.Error("two tables' id columns are the same node")
	}
}

func TestPartLabels(t *testing.T) {
	cases := []struct{ got, want string }{
		{columnLabel(&pgmo.Column{Name: "id", Type: "bigint", NotNull: true}), "id (bigint, not null)"},
		{columnLabel(&pgmo.Column{Name: "note", Type: "character varying(40)"}), "note (character varying(40), null)"},
		{constraintLabel(&pgmo.Constraint{Name: "orders_pkey", Kind: pgmo.ConstraintPrimaryKey, Validated: true, Enforced: true}), "orders_pkey (Primary Key)"},
		{constraintLabel(&pgmo.Constraint{Name: "c", Kind: pgmo.ConstraintCheck, Enforced: true}), "c (Check, Not Valid)"},
		{constraintLabel(&pgmo.Constraint{Name: "f", Kind: pgmo.ConstraintForeignKey, Validated: true}), "f (Foreign Key, Not Enforced)"},
		{indexLabel(&pgmo.Index{Name: "ix", Method: "btree", Unique: true, Valid: true}), "ix (btree, Unique)"},
		{indexLabel(&pgmo.Index{Name: "ix", Method: "gin"}), "ix (gin, Invalid)"},
		{disabledLabel("t", true), "t (Disabled)"},
		{disabledLabel("t", false), "t"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("label %q, want %q", c.got, c.want)
		}
	}
}

// A part takes its relation's owner and ACL, unless it has its own owner (a
// partition); a statistics object keeps its own and records the table's as
// RelationOwner, who may drop it too (P8.7a). The ACL is what the
// Maintenance gate reads for MAINTAIN (P10.4).
func TestOwnedPartCarriesTheRelationsOwner(t *testing.T) {
	acl := []pgmo.PrivilegeGrant{{Grantee: "m", Privilege: pgmo.PrivilegeMaintain}}
	col := ownedPart(&explorerNode{data: nodeData{Type: NodeIndex}}, "tab_owner", acl, false)
	if col.data.Owner != "tab_owner" || col.data.RelationOwner != "" || len(col.data.Grants) != 1 {
		t.Errorf("index: Owner %q RelationOwner %q Grants %v", col.data.Owner, col.data.RelationOwner, col.data.Grants)
	}
	part := ownedPart(&explorerNode{data: nodeData{Type: NodeTable, Owner: "own"}}, "tab_owner", acl, true)
	if part.data.Owner != "own" || !part.data.System || part.data.Grants != nil {
		t.Errorf("partition: Owner %q System %v Grants %v", part.data.Owner, part.data.System, part.data.Grants)
	}
	st := ownedPart(&explorerNode{data: nodeData{Type: NodeStatistic, Owner: "stat_owner"}}, "tab_owner", acl, false)
	if st.data.Owner != "stat_owner" || st.data.RelationOwner != "tab_owner" {
		t.Errorf("statistics: Owner %q RelationOwner %q", st.data.Owner, st.data.RelationOwner)
	}
	if ownedPart(nil, "x", nil, false) != nil {
		t.Error("nil part came back non-nil")
	}
}

// A foreign server's User Mappings folder carries the server's owner and ACL:
// what a mapping's drop is gated on.
func TestUserMappingsFolderCarriesTheServersRights(t *testing.T) {
	_, l := fakeLoader(t)
	acl := []pgmo.PrivilegeGrant{{Grantee: "app", Privilege: pgmo.PrivilegeUsage}}
	got, err := loadForeignServerChildren(l, &explorerNode{data: nodeData{Type: NodeForeignServer,
		Name: "srv", DBName: "app", Owner: "own", Grants: acl}})
	if err != nil || !slices.Equal(labels(got), []string{"User Mappings", "Used by"}) {
		t.Fatalf("children %v, %v", labels(got), err)
	}
	if d := got[0].data; d.Name != "srv" || d.Owner != "own" || !slices.Equal(d.Grants, acl) {
		t.Errorf("folder: Name %q Owner %q Grants %v", d.Name, d.Owner, d.Grants)
	}
}
