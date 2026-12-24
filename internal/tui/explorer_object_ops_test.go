package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
)

// The Delete, Rename and Move to Schema menus and flows (P8.7a), driven
// against pgmotest: the confirmation answered as a user answers it, and what
// reaches the server read back.

// opFake is an open connection over a fake; objects live in its default
// database.
func opFake(t *testing.T) (*dbconn.ServerConn, *pgmotest.Fake) {
	t.Helper()
	f := pgmotest.New(t)
	return &dbconn.ServerConn{Server: f.Server()}, f
}

// opNode is a node of type typ on sc under a folder, as a loader lists it.
func opNode(sc *dbconn.ServerConn, typ NodeType, schema, name string) *explorerNode {
	folder := &explorerNode{label: "folder", data: nodeData{Type: NodeTables, DBName: pgmotest.DefaultDatabase, conn: sc}}
	n := &explorerNode{label: name, data: nodeData{Type: typ, Schema: schema, Name: name, DBName: pgmotest.DefaultDatabase, Owner: "app", conn: sc}}
	n.Parent = folder
	folder.Children = []*explorerNode{n}
	return n
}

// writes is every statement the fake was sent that is not a read.
func writes(f *pgmotest.Fake) []string {
	var out []string
	for _, q := range f.Queries() {
		if t := strings.TrimSpace(q.Text); !strings.HasPrefix(t, "SELECT") && !strings.HasPrefix(t, "WITH") {
			out = append(out, t)
		}
	}
	return out
}

// answerConfirm answers the open confirmation, ticking its checkbox first
// when tick is set: Backtab from Yes reaches the box, last in the cycle, and
// Tab lands back on Yes.
func answerConfirm(t *testing.T, a *App, tick bool) {
	t.Helper()
	d := a.confirmDialog()
	if !d.Visible() {
		t.Fatal("no confirmation is open")
	}
	if tick {
		d.HandleKey(tcell.NewEventKey(tcell.KeyBacktab, "", tcell.ModNone))
		d.HandleKey(tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone))
		d.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
}

// answerDelete answers Yes to a delete question. Those open on No, so Yes is
// one Left away; on a question opening on Yes that Left lands elsewhere and
// the caller's assertion fails, which pins the default at every use.
func answerDelete(t *testing.T, a *App, tick bool) {
	t.Helper()
	a.confirmDialog().HandleKey(tcell.NewEventKey(tcell.KeyLeft, "", tcell.ModNone))
	answerConfirm(t, a, tick)
}

// Enter pressed straight through a delete question deletes nothing: for one
// object, for a selection and for a pg_cron job, which asks separately
// (gossms daef7e8).
func TestEnterOnAnOpeningDeleteQuestionDeletesNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		ask  func(a *App, sc *dbconn.ServerConn)
	}{
		{"one", func(a *App, sc *dbconn.ServerConn) {
			a.deleteObject(opNode(sc, NodeTable, "app", "t"))
		}},
		{"several", func(a *App, sc *dbconn.ServerConn) {
			a.confirmDeleteObjects(sc, paneTables()[:2], func() {})
		}},
		{"cron job", func(a *App, sc *dbconn.ServerConn) {
			a.deleteCronJob(sc, opNode(sc, NodeCronJob, "", "1"))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newTestApp()
			sc, f := opFake(t)
			c.ask(a, sc)
			sent := len(f.Queries())
			answerConfirm(t, a, false) // Enter on the opening focus
			if a.confirmDialog().Visible() || a.progressDialog().Visible() || len(f.Queries()) != sent {
				t.Errorf("Enter started the delete: %v", f.Queries()[sent:])
			}
		})
	}
}

// typeInto sends text to a dialog's focused field, rune by rune.
func typeInto(d interface{ HandleKey(*tcell.EventKey) bool }, text string) {
	for _, r := range text {
		d.HandleKey(tcell.NewEventKey(tcell.KeyRune, string(r), tcell.ModNone))
	}
}

// waitWrites drains until n writes reached the fake and the progress dialog
// closed.
func waitWrites(t *testing.T, a *App, f *pgmotest.Fake, n int) {
	t.Helper()
	drainUntil(t, a, func() bool { return len(writes(f)) >= n && !a.progressDialog().Visible() }, "the write")
}

// schemaTypes and schemaRow are a schema listing's columns and one user
// schema with no ACL, as pgmo's scanSchema reads them.
var schemaTypes = []uint32{pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID, pgtype.TextOID,
	pgtype.BoolOID,
	pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.BoolArrayOID,
	pgtype.TextArrayOID, pgtype.TextArrayOID,
	pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.BoolArrayOID,
	pgtype.TextOID}

func schemaRow(name string) []any {
	return []any{uint32(20000), name, "app", false, "", true,
		[]string{}, []string{}, []string{}, []bool{},
		[]string{}, []string{},
		[]string{}, []string{}, []string{}, []bool{},
		""}
}

// Every node type offers the actions its family has, in gossms's order, and
// nothing else does.
func TestObjectOpsMenuItemsPerNodeType(t *testing.T) {
	a := newTestApp()
	sc := addTestConn(a, "srv")
	all := []string{"Rename...", "Move to Schema...", "Delete..."}
	pair := []string{"Rename...", "Delete..."}
	want := map[NodeType][]string{
		NodeDatabase: pair, NodeLoginRole: pair, NodeGroupRole: pair, NodeTablespace: pair,
		NodeSchema: pair, NodeTable: all, NodeView: all, NodeMaterializedView: all, NodeForeignTable: all,
		NodeFunction: all, NodeProcedure: all, NodeAggregate: all, NodeSequence: all, NodeDataType: all,
		NodeDomain: all, NodeStatistic: all, NodeExtension: {"Delete..."}, NodeEventTrigger: pair,
		NodeForeignDataWrapper: pair, NodeForeignServer: pair, NodeUserMapping: {"Delete..."}, NodeColumn: pair, NodeConstraint: pair, NodeIndex: pair,
		NodeTrigger: pair, NodePolicy: pair, NodeRule: pair,
	}
	for nt := range nodeTypeCount {
		n := &explorerNode{label: "x", data: nodeData{Type: nt, Schema: "app", Name: "x", Relation: NodeTable, conn: sc}}
		if got := menuLabels(a.objectOpsMenuItems(n)); !slices.Equal(got, want[nt]) {
			t.Errorf("%s offers %v, want %v", nodeTypeName(nt), got, want[nt])
		}
	}
	// A view's column renames (ALTER TABLE takes any relation for it) but
	// cannot be dropped.
	for _, rel := range []NodeType{NodeView, NodeMaterializedView} {
		n := &explorerNode{data: nodeData{Type: NodeColumn, Name: "c", Relation: rel, conn: sc}}
		if got := menuLabels(a.objectOpsMenuItems(n)); !slices.Equal(got, []string{"Rename..."}) {
			t.Errorf("a %s's column offers %v, want Rename alone", nodeTypeName(rel), got)
		}
	}
}

// The group sits above Refresh, below Properties' neighbours, as gossms puts
// it: before the filter pair on a folder, below the Script cascade on an
// object.
func TestObjectOpsMenuPosition(t *testing.T) {
	a := newTestApp()
	sc := addTestConn(a, "srv")
	n := &explorerNode{label: "t", data: nodeData{Type: NodeTable, Schema: "app", Name: "t", conn: sc}}
	want := []string{"New Query", "-", "Select Top 1000 Rows", "-", "Maintenance", "-", "Script Table as", "-", "Rename...", "Move to Schema...", "Delete...", "-", "Refresh", "Properties..."}
	if got := menuLabels(a.contextMenuItemsForNode(n)); !slices.Equal(got, want) {
		t.Errorf("table menu = %v, want %v", got, want)
	}
}

// disabledNote is the menu's item labelled label: whether it is enabled, and
// its note.
func itemState(t *testing.T, items []controls.MenuItem, label string) (enabled bool, note string) {
	t.Helper()
	for _, it := range items {
		if it.Label == label {
			return it.Enabled == nil || it.Enabled(), it.Note
		}
	}
	t.Fatalf("no %q in %v", label, menuLabels(items))
	return false, ""
}

// What the object is withholds an action whatever the role holds, with a
// note saying why: a system object, an extension's member, a template
// database, the database pgMS is on, the connected role.
func TestObjectOpsWithheldByState(t *testing.T) {
	a := newTestApp()
	sc := probedConn(t, pgmo.PostgreSQL18)
	for _, c := range []struct {
		name string
		d    nodeData
		note string
	}{
		{"system table", nodeData{Type: NodeTable, Schema: "pg_catalog", Name: "pg_class", System: true}, "a system object"},
		{"predefined role", nodeData{Type: NodeGroupRole, Name: "pg_monitor", System: true}, "a predefined role"},
		{"extension member", nodeData{Type: NodeFunction, Schema: "public", Name: "f", Extension: "hstore"}, "a member of extension hstore"},
		{"template database", nodeData{Type: NodeDatabase, Name: "template1", DBName: "template1", Template: true}, "a template — clear Is Template in its Properties first"},
		{"connected database", nodeData{Type: NodeDatabase, Name: sc.Server.CurrentDatabase(), DBName: sc.Server.CurrentDatabase()}, "pgMS is connected to it"},
		{"connected role", nodeData{Type: NodeLoginRole, Name: "app"}, "the connected role"},
		{"inherited column", nodeData{Type: NodeColumn, Name: "a", NoDelete: inheritedPart}, inheritedPart},
		{"attached index", nodeData{Type: NodeIndex, Name: "i", NoDelete: indexDropRefusal(&pgmo.Index{Parent: pgmo.ObjectName{Name: "pi"}, Constraint: "c"})}, "part of index pi"},
		{"key's index", nodeData{Type: NodeIndex, Name: "i", NoDelete: indexDropRefusal(&pgmo.Index{Constraint: "c"})}, "belongs to constraint c"},
	} {
		c.d.Owner, c.d.conn = "app", sc
		items := a.objectOpsMenuItems(&explorerNode{data: c.d})
		on, note := itemState(t, items, "Delete...")
		if on || note != c.note {
			t.Errorf("%s: Delete enabled %v, note %q; want withheld, %q", c.name, on, note, c.note)
		}
		if c.d.Type == NodeDatabase && c.d.Template {
			if _, note := itemState(t, items, "Rename..."); note != "a template database" {
				t.Errorf("template database Rename note %q", note)
			}
		}
		// The flow re-checks: the menu is only the first guard.
		if objectAllowed(sc, c.d, actionDelete) {
			t.Errorf("%s: objectAllowed lets the delete through", c.name)
		}
	}
}

// The gate decides the rest, per action: ownership for most, a statistics
// object's table's owner for its drop alone, CREATEDB for a database's
// rename, ADMIN OPTION for a role's on 16+.
func TestObjectOpsGated(t *testing.T) {
	a := newTestApp()
	sc := probedConn(t, pgmo.PostgreSQL18)
	check := func(name string, d nodeData, label string, want bool, wantNote string) {
		t.Helper()
		d.conn = sc
		on, note := itemState(t, a.objectOpsMenuItems(&explorerNode{data: d}), label)
		if on != want || !want && note != wantNote {
			t.Errorf("%s %s: enabled %v note %q, want %v %q", name, label, on, note, want, wantNote)
		}
	}
	table := nodeData{Type: NodeTable, Schema: "app", Name: "t", SchemaOwner: "other"}
	for owner, want := range map[string]bool{"app": true, "grp": true, "other": false} {
		d := table
		d.Owner = owner
		for _, l := range []string{"Rename...", "Move to Schema...", "Delete..."} {
			check("table of "+owner, d, l, want, "needs ownership")
		}
	}
	// A schema's owner drops what is in it, and no more.
	inOwn := nodeData{Type: NodeFunction, Schema: "app", Name: "f", Owner: "other", SchemaOwner: "app"}
	check("function in an owned schema", inOwn, "Delete...", true, "")
	check("function in an owned schema", inOwn, "Rename...", false, "needs ownership")
	inOwn.Type, inOwn.Table, inOwn.Relation = NodeTrigger, "t", NodeTable
	check("trigger in an owned schema", inOwn, "Delete...", false, "needs ownership")
	// Every statement names its object, so needs USAGE on the schema as well, the
	// schema's owner included. An extension names no schema.
	for typ, op := range objectOps {
		if !namedInSchema(typ) {
			continue
		}
		d := nodeData{Type: typ, Schema: "app", Name: "x", Table: "t", Relation: NodeTable, Owner: "app", SchemaOwner: "app"}
		for _, usage := range []bool{false, true} {
			d.SchemaGrants = []pgmo.PrivilegeGrant{}
			if usage {
				d.SchemaGrants = []pgmo.PrivilegeGrant{{Privilege: pgmo.PrivilegeUsage}}
			}
			check(op.noun, d, "Delete...", usage, "needs USAGE on the schema")
			if op.rename != nil && (!usage || !renameNeedsCreate(typ)) {
				check(op.noun, d, "Rename...", usage, "needs USAGE on the schema")
			}
			if op.move != nil {
				check(op.noun, d, "Move to Schema...", usage, "needs USAGE on the schema")
			}
		}
	}
	// Renaming a relation, routine or statistics object needs CREATE there too.
	for typ, want := range map[NodeType]bool{NodeTable: false, NodeIndex: false, NodeFunction: false, NodeStatistic: false,
		NodeDataType: true, NodeDomain: true, NodeColumn: true} {
		d := nodeData{Type: typ, Schema: "app", Name: "x", Table: "t", Relation: NodeTable, Owner: "app",
			SchemaGrants: []pgmo.PrivilegeGrant{{Privilege: pgmo.PrivilegeUsage}}}
		check("USAGE alone, "+objectOps[typ].noun, d, "Rename...", want, "needs CREATE on the schema")
		d.SchemaGrants = append(d.SchemaGrants, pgmo.PrivilegeGrant{Privilege: pgmo.PrivilegeCreate})
		check("USAGE and CREATE, "+objectOps[typ].noun, d, "Rename...", true, "")
	}
	check("extension", nodeData{Type: NodeExtension, Schema: "app", Name: "x", Owner: "app", SchemaGrants: []pgmo.PrivilegeGrant{}},
		"Delete...", true, "")
	stat := nodeData{Type: NodeStatistic, Schema: "app", Name: "st", Table: "t", Relation: NodeTable, Owner: "other", RelationOwner: "app"}
	check("statistics on an owned table", stat, "Delete...", true, "")
	check("statistics on an owned table", stat, "Rename...", false, "needs ownership")
	usage := func(role string) []pgmo.PrivilegeGrant {
		return []pgmo.PrivilegeGrant{{Grantee: role, Privilege: pgmo.PrivilegeUsage}}
	}
	mapping := nodeData{Type: NodeUserMapping, Name: "app", Table: "srv", Owner: "other"}
	check("own mapping, no USAGE", mapping, "Delete...", false, "needs ownership")
	mapping.Grants = usage("")
	check("own mapping, USAGE", mapping, "Delete...", true, "")
	mapping.Name = "grp"
	check("a held role's mapping, USAGE", mapping, "Delete...", false, "needs ownership")
	mapping.Name = ""
	check("PUBLIC's mapping, USAGE", mapping, "Delete...", false, "needs ownership")
	mapping.Owner, mapping.Grants = "grp", nil
	check("PUBLIC's mapping, owned server", mapping, "Delete...", true, "")
	// probedConn holds CREATEROLE, not CREATEDB.
	db := nodeData{Type: NodeDatabase, Name: "app2", DBName: "app2", Owner: "app"}
	check("owned database", db, "Delete...", true, "")
	check("owned database", db, "Rename...", false, "needs the CREATEDB attribute")
	check("managed role", nodeData{Type: NodeGroupRole, Name: "managed"}, "Delete...", true, "")
	check("unmanaged role", nodeData{Type: NodeGroupRole, Name: "other"}, "Rename...", false, "needs CREATEROLE with ADMIN OPTION on other")
}

// A listing reads its schemas only where a menu turns on them, once: for an
// object of an owner whose privileges the role does not hold (Delete), and for
// its own objects and their parts (every statement needs USAGE), unless the role
// may use every schema and the rename needs no CREATE. Not for system objects,
// another's relation's parts, or what is in no schema.
func TestReadSchemas(t *testing.T) {
	for _, everySchema := range []bool{false, true} {
		f := pgmotest.New(t)
		f.Version = pgmo.PostgreSQL18
		f.On("pg_control_system", pgmotest.Rows([]any{int64(77)}))
		held := []string{}
		if everySchema {
			held = append(held, "pg_read_all_data")
		}
		f.On("pg_has_role", pgmotest.Rows([]any{"app", false, true, false, false, false, []string{"pg_read_all_data"}, held,
			[]string{"app", "other"}, []bool{true, false}, []bool{false, false}, []bool{false, false}}))
		reads := 0
		list := rowsOf(schemaTypes, schemaRow("sales"))
		f.On("FROM pg_catalog.pg_namespace n", func(q pgmotest.Query) pgmotest.Result { reads++; return list(q) })
		sc := &dbconn.ServerConn{Server: f.Server()}
		sc.ProbeCapabilities(t.Context())
		l := loaderCtx{ctx: t.Context(), sc: sc}
		node := func(typ NodeType, owner string, system bool) *explorerNode {
			return &explorerNode{data: nodeData{Type: typ, Schema: "sales", Name: "x", Owner: owner, System: system}}
		}
		quiet := []*explorerNode{node(NodeExtension, "app", false), node(NodeTable, "other", true), node(NodeTrigger, "other", false)}
		l.readSchemas(pgmotest.DefaultDatabase, quiet)
		if reads != 0 {
			t.Errorf("%d schema reads where no menu turns on one", reads)
		}
		for _, typ := range []NodeType{NodeTable, NodeFunction, NodeTrigger} {
			reads = 0
			own := node(typ, "app", false)
			l.readSchemas(pgmotest.DefaultDatabase, append(quiet, own))
			// The schema's ACL grants nothing: read, so not nil.
			if want := !everySchema || renameNeedsCreate(typ); (reads == 1) != want || (own.data.SchemaGrants != nil) != want {
				t.Errorf("every schema %v: %d reads for an own %s, SchemaGrants %#v", everySchema, reads, nodeTypeName(typ), own.data.SchemaGrants)
			}
		}
		reads = 0
		n := node(NodeTable, "other", false)
		l.readSchemas(pgmotest.DefaultDatabase, append(quiet, n, node(NodeView, "other", false)))
		if reads != 1 || n.data.SchemaOwner == "" {
			t.Errorf("%d schema reads, SchemaOwner %q; want one, and the owner", reads, n.data.SchemaOwner)
		}
	}
}

// The CASCADE checkbox is opt-in: unticked the DROP goes as is, ticked with
// CASCADE — and the next showing starts unticked again.
func TestDeleteCascadeFollowsTheCheckbox(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	a.deleteObject(opNode(sc, NodeTable, "app", "Orders"))
	answerDelete(t, a, true)
	waitWrites(t, a, f, 1)
	a.deleteObject(opNode(sc, NodeTable, "app", "archive"))
	answerDelete(t, a, false)
	waitWrites(t, a, f, 2)
	want := []string{`DROP TABLE app."Orders" CASCADE`, `DROP TABLE app.archive`}
	if got := writes(f); !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
	if !strings.Contains(a.statusText, "Table app.archive deleted") {
		t.Errorf("status %q", a.statusText)
	}
}

// No answers No: nothing is sent.
func TestDeleteDeclinedSendsNothing(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	a.deleteObject(opNode(sc, NodeView, "app", "v"))
	a.confirmDialog().HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", tcell.ModNone))
	drainUntil(t, a, func() bool { return !a.confirmDialog().Visible() }, "the dialog to close")
	if got := writes(f); len(got) != 0 {
		t.Errorf("sent %q after No", got)
	}
}

// Each family's drop, rename and move send their own statement, a part named
// on its relation (nodeData.Table), a routine by the types read.
func TestObjectOpsStatements(t *testing.T) {
	sc, f := opFake(t)
	part := func(typ NodeType, name, table string, rel NodeType) nodeData {
		return nodeData{Type: typ, Schema: "app", Name: name, Table: table, Relation: rel, DBName: pgmotest.DefaultDatabase}
	}
	obj := func(typ NodeType, schema, name string) nodeData {
		return nodeData{Type: typ, Schema: schema, Name: name, DBName: pgmotest.DefaultDatabase}
	}
	for _, c := range []struct {
		d                  nodeData
		drop, rename, move string
	}{
		{obj(NodeSchema, "", "S"), `DROP SCHEMA "S" CASCADE`, `ALTER SCHEMA "S" RENAME TO "N n"`, ""},
		{obj(NodeView, "app", "v"), `DROP VIEW app.v CASCADE`, `ALTER VIEW app.v RENAME TO "N n"`, `ALTER VIEW app.v SET SCHEMA "N n"`},
		{obj(NodeMaterializedView, "app", "m"), `DROP MATERIALIZED VIEW app.m CASCADE`, `ALTER MATERIALIZED VIEW app.m RENAME TO "N n"`, `ALTER MATERIALIZED VIEW app.m SET SCHEMA "N n"`},
		{obj(NodeForeignTable, "app", "ft"), `DROP FOREIGN TABLE app.ft CASCADE`, `ALTER FOREIGN TABLE app.ft RENAME TO "N n"`, `ALTER FOREIGN TABLE app.ft SET SCHEMA "N n"`},
		{obj(NodeSequence, "app", "s"), `DROP SEQUENCE app.s CASCADE`, `ALTER SEQUENCE app.s RENAME TO "N n"`, `ALTER SEQUENCE app.s SET SCHEMA "N n"`},
		{obj(NodeDataType, "app", "ty"), `DROP TYPE app.ty CASCADE`, `ALTER TYPE app.ty RENAME TO "N n"`, `ALTER TYPE app.ty SET SCHEMA "N n"`},
		{obj(NodeDomain, "app", "d"), `DROP DOMAIN app.d CASCADE`, `ALTER DOMAIN app.d RENAME TO "N n"`, `ALTER DOMAIN app.d SET SCHEMA "N n"`},
		{obj(NodeStatistic, "app", "st"), `DROP STATISTICS app.st CASCADE`, `ALTER STATISTICS app.st RENAME TO "N n"`, `ALTER STATISTICS app.st SET SCHEMA "N n"`},
		{obj(NodeExtension, "", "hstore"), `DROP EXTENSION hstore CASCADE`, "", ""},
		{obj(NodeEventTrigger, "", "et"), `DROP EVENT TRIGGER et CASCADE`, `ALTER EVENT TRIGGER et RENAME TO "N n"`, ""},
		{obj(NodeForeignDataWrapper, "", "w"), `DROP FOREIGN DATA WRAPPER w CASCADE`, `ALTER FOREIGN DATA WRAPPER w RENAME TO "N n"`, ""},
		{obj(NodeForeignServer, "", "S v"), `DROP SERVER "S v" CASCADE`, `ALTER SERVER "S v" RENAME TO "N n"`, ""},
		{nodeData{Type: NodeUserMapping, DBName: "app", Name: "User", Table: "sv"}, `DROP USER MAPPING FOR "User" SERVER sv`, "", ""},
		{nodeData{Type: NodeUserMapping, DBName: "app", Table: "sv"}, `DROP USER MAPPING FOR PUBLIC SERVER sv`, "", ""},
		{part(NodeColumn, "c", "T", NodeTable), `ALTER TABLE app."T" DROP COLUMN c CASCADE`, `ALTER TABLE app."T" RENAME COLUMN c TO "N n"`, ""},
		{part(NodeConstraint, "k", "t", NodeForeignTable), `ALTER TABLE app.t DROP CONSTRAINT k CASCADE`, `ALTER TABLE app.t RENAME CONSTRAINT k TO "N n"`, ""},
		{part(NodeIndex, "i", "t", NodeTable), `DROP INDEX app.i CASCADE`, `ALTER INDEX app.i RENAME TO "N n"`, ""},
		{part(NodeIndex, "i", "m", NodeMaterializedView), `DROP INDEX app.i CASCADE`, `ALTER INDEX app.i RENAME TO "N n"`, ""},
		{part(NodeTrigger, "tr", "t", NodeTable), `DROP TRIGGER tr ON app.t CASCADE`, `ALTER TRIGGER tr ON app.t RENAME TO "N n"`, ""},
		{part(NodePolicy, "p", "t", NodeTable), `DROP POLICY p ON app.t`, `ALTER POLICY p ON app.t RENAME TO "N n"`, ""},
		{part(NodeRule, "r", "v", NodeView), `DROP RULE r ON app.v CASCADE`, `ALTER RULE r ON app.v RENAME TO "N n"`, ""},
		{nodeData{Type: NodeTablespace, Name: "ts"}, `DROP TABLESPACE ts`, `ALTER TABLESPACE ts RENAME TO "N n"`, ""},
		{nodeData{Type: NodeGroupRole, Name: "r"}, `DROP ROLE r`, `ALTER ROLE r RENAME TO "N n"`, ""},
		{nodeData{Type: NodeDatabase, Name: "d", DBName: "d"}, `DROP DATABASE d WITH (FORCE)`, `ALTER DATABASE d RENAME TO "N n"`, ""},
	} {
		op := objectOpFor(c.d)
		run := func(what string, call func() error, want string) {
			t.Helper()
			before := len(writes(f.Database(c.d.DBName))) + len(writes(f))
			if err := call(); err != nil {
				t.Errorf("%s %s: %v", nodeTypeName(c.d.Type), what, err)
				return
			}
			all := append(writes(f), writes(f.Database(c.d.DBName))...)
			if len(all) <= before || !slices.Contains(all, want) {
				t.Errorf("%s %s sent %q, want %q", nodeTypeName(c.d.Type), what, all, want)
			}
		}
		run("drop", func() error { return op.drop(t.Context(), sc, c.d, true) }, c.drop)
		if c.rename != "" {
			run("rename", func() error { return op.rename(t.Context(), sc, c.d, "N n") }, c.rename)
		}
		if c.move != "" {
			run("move", func() error { return op.move(t.Context(), sc, c.d, "N n") }, c.move)
		}
	}
}

// A routine is dropped by the overload the node names, its types as read:
// the listing answers two, the drop names the second's.
func TestRoutineDropNamesItsOverload(t *testing.T) {
	sc, f := opFake(t)
	f.On("FROM pg_catalog.pg_proc p", pgmotest.Rows())
	op := objectOpFor(nodeData{Type: NodeFunction})
	err := op.drop(t.Context(), sc, nodeData{Type: NodeFunction, Schema: "app", Name: "f", Args: "text", DBName: pgmotest.DefaultDatabase}, false)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("a routine the listing does not hold: %v, want not found", err)
	}
	if got := writes(f); len(got) != 0 {
		t.Errorf("sent %q for a routine not found", got)
	}
}

// Script runs nothing and shows the statements the Yes would have run, the
// checkbox included.
func TestScriptingADeleteRunsNothing(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	a.deleteObject(opNode(sc, NodeSequence, "app", "s"))
	d := a.confirmDialog()
	// Left to Yes, tick the box (Backtab, Space), then the third button, Script.
	d.HandleKey(tcell.NewEventKey(tcell.KeyLeft, "", tcell.ModNone))
	d.HandleKey(tcell.NewEventKey(tcell.KeyBacktab, "", tcell.ModNone))
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone))
	d.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	d.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	d.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	drainUntil(t, a, func() bool { return a.activeQueryPanel() != nil }, "the query window")
	if got := writes(f); len(got) != 0 {
		t.Errorf("Script sent %q", got)
	}
	if text := a.activeQueryPanel().editor.Text(); !strings.Contains(text, "DROP SEQUENCE app.s CASCADE") {
		t.Errorf("script = %q", text)
	}
}

// A database asks for its name to be typed; until it is, Delete cannot be
// answered.
func TestDeleteDatabaseIsTyped(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	n := opNode(sc, NodeDatabase, "", "shop")
	n.data.DBName = "shop"
	a.deleteObject(n)
	d := a.confirmTypedDialog()
	if !d.Visible() || a.confirmDialog().Visible() {
		t.Fatal("a database's delete is not the typed confirmation")
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if !d.Visible() {
		t.Fatal("Enter answered with no name typed")
	}
	typeInto(d, "shop")
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	waitWrites(t, a, f, 1)
	if got := writes(f); !slices.Equal(got, []string{"DROP DATABASE shop"}) {
		t.Errorf("sent %q", got)
	}
}

// Force is opt-in beside the typed name, for Script as for Confirm, and the
// next showing starts unticked.
func TestDeleteDatabaseForceFollowsTheCheckbox(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	n := opNode(sc, NodeDatabase, "", "shop")
	n.data.DBName = "shop"
	d := a.confirmTypedDialog()
	press := func(k tcell.Key) { d.HandleKey(tcell.NewEventKey(k, "", tcell.ModNone)) }
	tick := func() {
		press(tcell.KeyTab)
		d.HandleKey(tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone))
	}

	a.deleteObject(n)
	tick()
	press(tcell.KeyBacktab)
	press(tcell.KeyBacktab) // Script, the last button
	press(tcell.KeyEnter)
	drainUntil(t, a, func() bool { return a.activeQueryPanel() != nil }, "the query window")
	if text := a.activeQueryPanel().editor.Text(); !strings.Contains(text, "DROP DATABASE shop WITH (FORCE)") {
		t.Errorf("script = %q", text)
	}
	if got := writes(f); len(got) != 0 {
		t.Fatalf("Script sent %q", got)
	}

	a.deleteObject(n)
	typeInto(d, "shop")
	press(tcell.KeyEnter)
	waitWrites(t, a, f, 1)
	a.deleteObject(n)
	typeInto(d, "shop")
	tick()
	press(tcell.KeyTab) // Confirm
	press(tcell.KeyEnter)
	waitWrites(t, a, f, 2)
	if got, want := writes(f), []string{"DROP DATABASE shop", "DROP DATABASE shop WITH (FORCE)"}; !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
}

// The typed name folds as the server folds it: bare is lowered, quoted kept;
// the prompt starts at the old name in that form, so OK alone is no change.
func TestRenameFoldsTheTypedName(t *testing.T) {
	for _, c := range []struct{ typed, want string }{
		{"", ""},
		{"NewName", `ALTER TABLE app."Orders" RENAME TO newname`},
		{`"NewName"`, `ALTER TABLE app."Orders" RENAME TO "NewName"`},
	} {
		a := newTestApp()
		sc, f := opFake(t)
		a.renameObject(opNode(sc, NodeTable, "app", "Orders"))
		p := a.promptDialog()
		if p.Value() != `"Orders"` {
			t.Fatalf("prompt starts at %q, want the quoted old name", p.Value())
		}
		typeInto(p, c.typed)
		p.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
		if c.want == "" {
			drainUntil(t, a, func() bool { return !p.Visible() }, "the prompt to close")
			if a.progressDialog().Running() {
				t.Error("an unchanged name started a rename")
			}
			if got := writes(f); len(got) != 0 {
				t.Errorf("unchanged name sent %q", got)
			}
			continue
		}
		waitWrites(t, a, f, 1)
		if got := writes(f); !slices.Equal(got, []string{c.want}) {
			t.Errorf("typed %q sent %q, want %q", c.typed, got, c.want)
		}
		if a.explorer.follow == nil {
			t.Error("the rename left no follow for the selection")
		}
	}
	// "" folds to nothing: refused on the prompt.
	a := newTestApp()
	sc, _ := opFake(t)
	a.renameObject(opNode(sc, NodeTable, "app", "t"))
	p := a.promptDialog()
	typeInto(p, `""`)
	p.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if !p.Visible() {
		t.Error(`"" was accepted`)
	}
}

// A rename that costs more than the name asks first; No writes nothing.
func TestRenameWarningDeclinedWritesNothing(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	n := opNode(sc, NodeLoginRole, "", "alice")
	n.data.DBName = ""
	a.renameObject(n)
	p := a.promptDialog()
	typeInto(p, "bob")
	p.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if !strings.Contains(a.confirmDialog().Message(), "MD5") {
		t.Fatalf("no MD5 warning: %q", a.confirmDialog().Message())
	}
	a.confirmDialog().HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", tcell.ModNone))
	drainUntil(t, a, func() bool { return !a.confirmDialog().Visible() }, "the warning to close")
	if got := writes(f); len(got) != 0 {
		t.Errorf("declined rename sent %q", got)
	}
}

// Move to Schema lists the database's other user schemas and moves the
// object to the one picked, after asking.
func TestMoveToSchemaMovesTheObject(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	f.On("FROM pg_catalog.pg_namespace n", rowsOf(schemaTypes, schemaRow("app"), schemaRow("Other")))
	a.moveObjectToSchema(opNode(sc, NodeView, "app", "v"))
	drainUntil(t, a, func() bool { return a.contextMenu.OverlayActive() }, "the schema list")
	items := a.contextMenu.Items()
	if got := menuLabels(items); !slices.Equal(got, []string{"Other"}) {
		t.Fatalf("schemas offered %v, want Other alone (not the view's own)", got)
	}
	a.contextMenu.Hide()
	items[0].Action()
	answerConfirm(t, a, false)
	waitWrites(t, a, f, 1)
	if got := writes(f); !slices.Equal(got, []string{`ALTER VIEW app.v SET SCHEMA "Other"`}) {
		t.Errorf("sent %q", got)
	}
}

// After a rename the selection follows the object to its new name when its
// folder's reload lands, rather than falling to the folder.
func TestRenameFollowsTheSelection(t *testing.T) {
	st := newSelectionTree(t)
	st.selectNode(t, st.bob)
	oe := st.a.explorer
	oe.Follow(st.bob, renamedKey(st.bob.data, "robert"))
	oe.Reload(st.login)
	oe.SetChildren(st.login, []*explorerNode{testRole(st.sc, "alice"), testRole(st.sc, "carol"), testRole(st.sc, "robert")})
	if got := oe.Selected(); got == nil || got.data.Name != "robert" {
		t.Fatalf("after the reload the selection is on %+v, want robert", got)
	}
	if oe.follow != nil {
		t.Error("the hint outlived its reload")
	}
	// A selection the user makes drops a pending hint.
	oe.Follow(st.alice, renamedKey(st.alice.data, "alicia"))
	oe.tree.Select(st.root)
	if oe.follow != nil {
		t.Error("a user selection kept the hint")
	}
}

// The actions refuse what the menu would have withheld: a system object's
// delete never reaches the server.
func TestObjectOpsRefuseWhatTheMenuWithholds(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	n := opNode(sc, NodeTable, "pg_catalog", "pg_class")
	n.data.System = true
	a.deleteObject(n)
	a.renameObject(n)
	a.moveObjectToSchema(n)
	if a.confirmDialog().Visible() || a.promptDialog().Visible() {
		t.Error("an action asked about a system object")
	}
	drainUntil(t, a, func() bool { return true }, "pending work")
	for _, q := range f.Queries() {
		if !strings.Contains(q.Text, "server_version_num") { // the connect's own read
			t.Errorf("an action on a system object sent %q", q.Text)
		}
	}
}

// A rebuild between the Reload and its load landing moves the selection off
// the retired node to the folder; the follow waits there and still lands on
// the renamed object.
func TestRenameFollowsFromWhereARebuildParkedIt(t *testing.T) {
	st := newSelectionTree(t)
	st.selectNode(t, st.bob)
	oe := st.a.explorer
	oe.Follow(st.bob, renamedKey(st.bob.data, "robert"))
	oe.Reload(st.login)
	oe.rebuild()
	if got := oe.Selected(); got == st.bob {
		t.Fatal("setup: the rebuild left the selection on the retired node")
	}
	oe.SetChildren(st.login, []*explorerNode{testRole(st.sc, "alice"), testRole(st.sc, "robert")})
	if got := oe.Selected(); got == nil || got.data.Name != "robert" {
		t.Fatalf("selection on %+v, want robert", got)
	}
}

// The folder's load ends the hint even when the object is not in it (renamed
// again elsewhere): a later reload must not jump the selection.
func TestFollowEndsWithItsFolderLoad(t *testing.T) {
	st := newSelectionTree(t)
	st.selectNode(t, st.bob)
	oe := st.a.explorer
	oe.Follow(st.bob, renamedKey(st.bob.data, "robert"))
	st.reload(st.login, testRole(st.sc, "alice"))
	if oe.follow != nil {
		t.Error("the hint outlived the load of its folder")
	}
}

// The dialogs name an object as SQL writes it: a part after its relation, a
// routine with its arguments, a quoted name quoted.
func TestObjectDataNameIsSQLsOwn(t *testing.T) {
	for _, c := range []struct {
		d    nodeData
		want string
	}{
		{nodeData{Type: NodeColumn, Schema: "app", Table: "Order", Name: "Total"}, `app."Order"."Total"`},
		{nodeData{Type: NodeTrigger, Schema: "app", Table: "t", Name: "tr"}, `app.t.tr`},
		{nodeData{Type: NodeFunction, Schema: "app", Name: "f", Args: "integer, text"}, `app.f(integer, text)`},
		{nodeData{Type: NodeTable, Schema: "app", Name: "Orders"}, `app."Orders"`},
		{nodeData{Type: NodeGroupRole, Name: "Readers"}, `"Readers"`},
	} {
		if got := objectDataName(c.d); got != c.want {
			t.Errorf("%s: %q, want %q", nodeTypeName(c.d.Type), got, c.want)
		}
	}
}
