package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
)

// Each New dialog (P8.7b) built from a crafted prefetch on a fake — probed as
// the non-superuser "app" (probedConn: CREATEROLE, holding grp's privileges,
// ADMIN OPTION on managed) or not probed at all — and its applies run under
// pgmo.WithScript: what the CREATE says, and what the dialog refuses first.

// buildNew builds d's pages from pf on sc, as the prefetch's landing does.
func buildNew[P any](d *newObjectDialog[P], sc *dbconn.ServerConn, pf *P) {
	d.sc = sc
	d.forms = make([]*propsheet.Form, len(d.pages))
	d.applyFns = make([]propApply, len(d.pages))
	d.build(pf)
}

// scriptNew is what OK would send: the forms committed, the preflight passed,
// every page's apply run under pgmo.WithScript. A preflight refusal is the
// error.
func scriptNew[P any](t *testing.T, d *newObjectDialog[P]) (string, error) {
	t.Helper()
	for _, f := range d.forms {
		f.Commit()
	}
	if err := d.preflight(); err != nil {
		return "", err
	}
	ctx, script := pgmo.WithScript(t.Context())
	for _, fn := range d.applyFns {
		if fn != nil {
			if err := fn(ctx); err != nil {
				t.Fatalf("apply: %v", err)
			}
		}
	}
	return script.String(), nil
}

// mustScript is scriptNew that fails the test on a refusal.
func mustScript[P any](t *testing.T, d *newObjectDialog[P]) string {
	t.Helper()
	s, err := scriptNew(t, d)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	return s
}

// unprobed is an open connection on a fake, never probed: the gate offers
// everything.
func unprobed(t *testing.T) *dbconn.ServerConn {
	t.Helper()
	sc, _ := opFake(t)
	return sc
}

// Each folder offers its New item; a schema group its folder's; nothing
// else does.
func TestNewObjectMenuItems(t *testing.T) {
	a := newTestApp()
	sc := unprobed(t)
	for typ, want := range map[NodeType]string{
		NodeServer: "New Database...", NodeDatabases: "New Database...", NodeSchemas: "New Schema...",
		NodeSequences: "New Sequence...", NodeRoles: "New Role...", NodeLoginRoles: "New Role...",
		NodeGroupRoles: "New Role...", NodeTablespaces: "New Tablespace...", NodeExtensions: "New Extension...",
		NodeTables: "New Table...", NodeViews: "New View...", NodeMaterializedViews: "New Materialized View...",
		NodeFunctions: "New Function...", NodeProcedures: "New Procedure...", NodeDataTypes: "New Type",
		NodeDomains: "New Domain...", NodeIndexes: "New Index...", NodeTriggers: "New Trigger...",
		NodePolicies: "New Policy...", NodeEventTriggers: "New Event Trigger...",
		NodeTemplateDatabases: "", NodeSystemRoles: "", NodeSchema: "", NodeSequence: "", NodeSystemTables: "",
		NodeSystemFunctions: "", NodeAggregates: "", NodeForeignTables: "", NodeColumns: "", NodeConstraints: "",
		NodeRules: "", NodeStatistics: "", NodePartitions: "",
	} {
		items := a.newObjectMenuItems(folderNode(sc, typ))
		if got := menuLabels(items); want == "" && len(got) != 0 || want != "" && !slices.Equal(got, []string{want}) {
			t.Errorf("%s: %v, want %q", nodeTypeName(typ), got, want)
		}
	}
	group := folderNode(sc, NodeSchemaGroup)
	group.data.GroupOf, group.data.Schema = NodeSequences, "app"
	if got := menuLabels(a.newObjectMenuItems(group)); !slices.Equal(got, []string{"New Sequence..."}) {
		t.Errorf("a Sequences schema group: %v", got)
	}
	group.data.GroupOf = NodeSystemTables
	if got := a.newObjectMenuItems(group); len(got) != 0 {
		t.Errorf("a System Tables schema group: %v", menuLabels(got))
	}
	// New Type is a cascade, one item per kind.
	typ := a.newObjectMenuItems(folderNode(sc, NodeDataTypes))
	if got := menuLabels(typ[0].Sub); !slices.Equal(got, []string{"Enum Type...", "Composite Type...", "Range Type..."}) {
		t.Errorf("New Type ▸ %v", got)
	}
	// A system relation's folders offer nothing: nothing is created in a
	// system schema.
	sys := folderNode(sc, NodeIndexes)
	sys.data.Relation, sys.data.System = NodeTable, true
	if got := a.newObjectMenuItems(sys); len(got) != 0 {
		t.Errorf("a system table's Indexes: %v", menuLabels(got))
	}
	// New leads a folder's menu after New Query, above the Filter pair and
	// Refresh.
	if got := menuLabels(a.contextMenuItemsForNode(folderNode(sc, NodeSequences))); len(got) < 4 || got[2] != "New Sequence..." || got[3] != "-" {
		t.Errorf("Sequences menu %v", got)
	}
}

// The gate on each New item, for "app" (CREATEROLE, no CREATEDB, not a
// superuser): withheld with the note naming what is missing, and refused
// again when run anyway.
func TestNewObjectMenuGated(t *testing.T) {
	a := newTestApp()
	sc := probedConn(t, 160000)
	for typ, note := range map[NodeType]string{
		NodeDatabases:     "needs the CREATEDB attribute",
		NodeTablespaces:   "needs SUPERUSER",
		NodeRoles:         "",
		NodeSequences:     "",
		NodeTables:        "",
		NodeTriggers:      "",
		NodeEventTriggers: "needs SUPERUSER",
	} {
		items := a.newObjectMenuItems(folderNode(sc, typ))
		enabled, got := itemState(t, items, items[0].Label)
		if enabled != (note == "") || note != "" && got != note {
			t.Errorf("%s: enabled %v, note %q; want note %q", nodeTypeName(typ), enabled, got, note)
		}
	}
	a.showNewObject(folderNode(sc, NodeTablespaces), newObjectEntries[NodeTablespaces])
	if a.newTablespaceDialog().Visible() || !strings.Contains(a.statusText, "Requires SUPERUSER") {
		t.Errorf("a withheld New ran: visible %v, status %q", a.newTablespaceDialog().Visible(), a.statusText)
	}
}

// New Schema: the owner picked is AUTHORIZATION; the connected role leaves
// it off.
func TestNewSchemaStatement(t *testing.T) {
	a := newTestApp()
	d := a.newSchemaDialog()
	d.dbName = pgmotest.DefaultDatabase
	buildNew(&d.newObjectDialog, unprobed(t), &nschemaPrefetch{roles: []*pgmo.Role{{Name: "owner_role"}, {OID: 3373, Name: "pg_monitor"}}})
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit("Sales")
	owner := formRow[*propsheet.SelectRow](t, d.forms[0], "Owner")
	if got := owner.Items(); !slices.Equal(got, []string{connectedRoleItem, "owner_role"}) {
		t.Errorf("owners %q: a predefined role owns nothing", got)
	}
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, "CREATE SCHEMA sales;") {
		t.Errorf("script %q", got)
	}
	owner.Edit(1)
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, "CREATE SCHEMA sales AUTHORIZATION owner_role;") {
		t.Errorf("script %q", got)
	}
}

// nseqDialog is New Sequence built on sc over schemas app (CREATE granted to
// PUBLIC) and locked (owned by other, CREATE its own), with app.taken
// existing; start is the schema group it was opened from.
func nseqDialog(t *testing.T, sc *dbconn.ServerConn, start string) *NewSequenceDialog {
	t.Helper()
	d := newTestApp().newSequenceDialog()
	d.dbName, d.schema = pgmotest.DefaultDatabase, start
	buildNew(&d.newObjectDialog, sc, &nseqPrefetch{
		schemas: []*pgmo.Schema{
			{Name: "app", Owner: "other", Privileges: []pgmo.PrivilegeGrant{{Grantee: "", Privilege: pgmo.PrivilegeCreate}}},
			{Name: "locked", Owner: "other", Privileges: []pgmo.PrivilegeGrant{{Grantee: "other", Privilege: pgmo.PrivilegeCreate}}},
			{Name: "public", Owner: "other"},
		},
		existing: nameSet{"app.taken": true},
	})
	return d
}

// New Sequence: the schema picker starts at the group's schema, else public;
// the statement names only what differs from CREATE SEQUENCE's defaults; a
// taken name, a schema without CREATE and impossible bounds are refused.
func TestNewSequence(t *testing.T) {
	sc := probedConn(t, 160000)
	if got := formRow[*propsheet.SelectRow](t, nseqDialog(t, sc, "").forms[0], "Schema").Value(); got != "public" {
		t.Errorf("no group: starts at %q", got)
	}
	d := nseqDialog(t, sc, "app")
	page := d.forms[0]
	if got := formRow[*propsheet.SelectRow](t, page, "Schema").Value(); got != "app" {
		t.Errorf("app's group: starts at %q", got)
	}
	set := func(label, v string) { formRow[*propsheet.TextRow](t, page, label).Edit(v) }
	set("Name", "Orders")
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, "CREATE SEQUENCE app.orders;") {
		t.Errorf("defaults: %q", got)
	}
	set("Increment by", "-2")
	set("Start value", "-10")
	set("Minimum value", "-100")
	formRow[*propsheet.SelectRow](t, page, "Data type").Edit(slices.Index(sequenceTypes, "integer"))
	formRow[*propsheet.TextRow](t, page, "Cache").Edit("20")
	formRow[*propsheet.CheckRow](t, page, "Cycle").Edit(true)
	formRow[*propsheet.CheckRow](t, page, "Unlogged").Edit(true)
	want := "CREATE UNLOGGED SEQUENCE app.orders AS integer INCREMENT BY -2 MINVALUE -100 START WITH -10 CACHE 20 CYCLE;"
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, want) {
		t.Errorf("options:\n%s\nwant\n%s", got, want)
	}

	for _, c := range []struct {
		label, v, want string
	}{
		{"Start value", "5", "the start value (5) must lie between the minimum (-100) and the maximum (-1)"},
		{"Maximum value", "-200", "the minimum value (-100) must be less than the maximum (-200)"},
		{"Maximum value", "-100", "the minimum value (-100) must be less than the maximum (-100)"},
		{"Minimum value", "-3000000000", "minimum value must be a whole number from -2147483648 to 2147483647 (integer)"},
		{"Increment by", "0", "increment by cannot be zero"},
		{"Name", "taken", `a sequence named taken already exists in schema app`},
	} {
		d := nseqDialog(t, sc, "app")
		page := d.forms[0]
		formRow[*propsheet.TextRow](t, page, "Name").Edit("orders")
		formRow[*propsheet.TextRow](t, page, "Increment by").Edit("-1")
		formRow[*propsheet.TextRow](t, page, "Minimum value").Edit("-100")
		formRow[*propsheet.SelectRow](t, page, "Data type").Edit(slices.Index(sequenceTypes, "integer"))
		formRow[*propsheet.TextRow](t, page, c.label).Edit(c.v)
		if _, err := scriptNew(t, &d.newObjectDialog); errString(err) != c.want {
			t.Errorf("%s %s: %v, want %q", c.label, c.v, err, c.want)
		}
	}

	d = nseqDialog(t, sc, "locked")
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit("orders")
	if _, err := scriptNew(t, &d.newObjectDialog); errString(err) != "creating in schema locked requires CREATE on the schema or SUPERUSER." {
		t.Errorf("locked: %v", err)
	}
	// Unprobed: offered, the server's to refuse.
	d = nseqDialog(t, unprobed(t), "locked")
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit("orders")
	if _, err := scriptNew(t, &d.newObjectDialog); err != nil {
		t.Errorf("unprobed: %v", err)
	}
}

// nroleRoles are New Role's other roles: grp (whose privileges "app" holds,
// without ADMIN), managed (ADMIN OPTION), pg_database_owner (nobody joins
// it), pg_monitor (predefined: never a member).
var nroleRoles = []*pgmo.Role{
	{OID: 20001, Name: "grp"}, {OID: 20002, Name: "managed"},
	{OID: 6171, Name: "pg_database_owner"}, {OID: 3373, Name: "pg_monitor"},
}

func nroleDialog(t *testing.T, sc *dbconn.ServerConn, login bool) *NewRoleDialog {
	t.Helper()
	d := newTestApp().newRoleDialog()
	d.login = login
	buildNew(&d.newObjectDialog, sc, &nrolePrefetch{roles: nroleRoles, existing: nameSet{"grp": true}})
	return d
}

// gridRoles is a toggle grid's first column.
func gridRoles(g *propsheet.ToggleGridRow) []string {
	return slicex.Map(g.Text(), func(row []string) string { return row[0] })
}

// New Role: one CREATE ROLE with the attributes changed from CREATE ROLE's
// defaults, the password as the placeholder, IN ROLE, ROLE and ADMIN; Login
// Roles starts it able to log in.
func TestNewRoleStatement(t *testing.T) {
	d := nroleDialog(t, probedConn(t, 160000), true)
	general := d.forms[0]
	formRow[*propsheet.TextRow](t, general, "Name").Edit("New_Role")
	formRow[*propsheet.TextRow](t, general, "Password").Edit("s3cret")
	formRow[*propsheet.TextRow](t, general, "Confirm password").Edit("s3cret")
	formRow[*propsheet.CheckRow](t, general, "Inherit").Edit(false)
	formRow[*propsheet.TextRow](t, general, "Connection limit").Edit("3")

	memberOf := d.forms[1].Rows()[1].(*propsheet.ToggleGridRow)
	members := d.forms[2].Rows()[1].(*propsheet.ToggleGridRow)
	if got := gridRoles(memberOf); !slices.Equal(got, []string{"grp", "managed", "pg_monitor"}) {
		t.Errorf("Member Of offers %q", got)
	}
	if got := gridRoles(members); !slices.Equal(got, []string{"grp", "managed"}) {
		t.Errorf("Members offers %q", got)
	}
	memberOf.Toggle(1, 0)         // managed
	members.Toggle(0, nroleAdmin) // grp, with ADMIN: ticks Granted too
	members.Toggle(1, nroleGranted)
	if v := members.Values()[0]; !v[nroleGranted] {
		t.Error("Admin left Granted unticked")
	}
	want := "CREATE ROLE new_role WITH NOINHERIT LOGIN CONNECTION LIMIT 3 PASSWORD " + pgmo.PasswordPlaceholder +
		" IN ROLE managed ROLE managed ADMIN grp;"
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, want) {
		t.Errorf("script\n%s\nwant\n%s", got, want)
	}
	// Unticking Granted takes Admin with it.
	members.Toggle(0, nroleGranted)
	if v := members.Values()[0]; v[nroleAdmin] {
		t.Error("revoking left Admin ticked")
	}

	d = nroleDialog(t, unprobed(t), false)
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit("plain")
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, "CREATE ROLE plain;") {
		t.Errorf("defaults: %q", got)
	}
}

// New Role refuses a taken or reserved name, a mismatched password, and on
// 16 joining a role without ADMIN OPTION on it (15: CREATEROLE suffices).
// An attribute the gate refuses is read-only.
func TestNewRoleRefuses(t *testing.T) {
	for _, c := range []struct {
		name, pw, confirm string
		join              int
		version           pgmo.ServerVersion
		want              string
	}{
		{"grp", "", "", -1, 160000, "a role named grp already exists"},
		{"pg_x", "", "", -1, 160000, "a role name starting pg_ is reserved"},
		{"r", "a", "b", -1, 160000, "the password and its confirmation differ"},
		{"r", "", "", 0, 160000, "joining grp needs ADMIN OPTION on each (a superuser role: SUPERUSER)"},
		{"r", "", "", 0, 150000, ""},
	} {
		d := nroleDialog(t, probedConn(t, c.version), false)
		formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit(c.name)
		formRow[*propsheet.TextRow](t, d.forms[0], "Password").Edit(c.pw)
		formRow[*propsheet.TextRow](t, d.forms[0], "Confirm password").Edit(c.confirm)
		if c.join >= 0 {
			// Facts probed since the dialog opened: OK refuses what the lock would.
			g := d.forms[1].Rows()[1].(*propsheet.ToggleGridRow)
			g.SetRowReadOnly(c.join, false)
			g.Toggle(c.join, 0)
		}
		if _, err := scriptNew(t, &d.newObjectDialog); errString(err) != c.want {
			t.Errorf("%+v: %v", c, err)
		}
	}
	for v, createDB := range map[pgmo.ServerVersion]bool{150000: true, 160000: false} {
		d := nroleDialog(t, probedConn(t, v), false)
		if ro := formRow[*propsheet.CheckRow](t, d.forms[0], "Create databases").ReadOnly(); ro == createDB {
			t.Errorf("%d: Create databases read-only %v", v, ro)
		}
		if !formRow[*propsheet.CheckRow](t, d.forms[0], "Superuser").ReadOnly() {
			t.Errorf("%d: Superuser editable", v)
		}
		if formRow[*propsheet.CheckRow](t, d.forms[0], "Can log in").ReadOnly() {
			t.Errorf("%d: Can log in read-only", v)
		}
	}
}

// Member Of locks the roles the connected role may not grant, and says so; the
// rest stay live. 15's CREATEROLE grants them all, and an unprobed connection
// leaves it to the server.
func TestNewRoleLocksUngrantableRows(t *testing.T) {
	for _, c := range []struct {
		name string
		sc   *dbconn.ServerConn
		want []bool // grp, managed, pg_monitor (not in the probe: offered)
	}{
		{"16", probedConn(t, 160000), []bool{true, false, false}},
		{"15", probedConn(t, 150000), []bool{false, false, false}},
		{"unprobed", unprobed(t), []bool{false, false, false}},
	} {
		d := nroleDialog(t, c.sc, false)
		g := d.forms[1].Rows()[1].(*propsheet.ToggleGridRow)
		for i, want := range c.want {
			g.Toggle(i, 0)
			if g.RowReadOnly(i) != want || g.Values()[i][0] == want {
				t.Errorf("%s: row %q locked %v, toggled %v; want locked %v", c.name, g.Text()[i][0], g.RowReadOnly(i), g.Values()[i][0], want)
			}
		}
		if got := formHasNote(d.forms[1], "a role you may not grant"); got != slices.Contains(c.want, true) {
			t.Errorf("%s: lock note shown %v", c.name, got)
		}
	}
}

// The template list: template1 (the default), the other templates, the rest;
// the providers by version.
func TestDatabaseTemplatesAndProviders(t *testing.T) {
	dbs := []*pgmo.Database{{Name: "app"}, {Name: "template0", IsTemplate: true}, {Name: "template1", IsTemplate: true}, {Name: "tmpl", IsTemplate: true}}
	if got := databaseTemplates(dbs); !slices.Equal(got, []string{"template1", "template0", "tmpl", "app"}) {
		t.Errorf("templates %q", got)
	}
	if got := databaseProviders(160000); slices.Contains(got, "builtin") {
		t.Errorf("16 offers %q", got)
	}
	if got := databaseProviders(170000); !slices.Contains(got, "builtin") {
		t.Errorf("17 offers %q", got)
	}
}

// New Database: every field left at the template's is left out; the rest are
// CREATE DATABASE's options, then the grants and the comment on it.
func TestNewDatabaseStatement(t *testing.T) {
	d := newTestApp().newDatabaseDialog()
	pf := &ndbPrefetch{existing: nameSet{"taken": true}, templates: []string{"template1", "template0"},
		tablespaces: []string{templateDefaultItem, "pg_default", "fast"}, roles: []*pgmo.Role{{Name: "owner_role"}}}
	buildNew(&d.newObjectDialog, unprobed(t), pf)
	general, options := d.forms[0], d.forms[1]
	formRow[*propsheet.TextRow](t, general, "Name").Edit("Sales")
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, "CREATE DATABASE sales;") {
		t.Errorf("defaults: %q", got)
	}
	formRow[*propsheet.SelectRow](t, general, "Owner").Edit(1)
	formRow[*propsheet.SelectRow](t, general, "Template").Edit(1)
	formRow[*propsheet.SelectRow](t, general, "Default tablespace").Edit(2)
	formRow[*propsheet.SelectRow](t, general, "Strategy").Edit(2)
	formRow[*propsheet.TextRow](t, general, "Encoding").Edit("LATIN1")
	formRow[*propsheet.SelectRow](t, general, "Locale provider").Edit(1)
	formRow[*propsheet.TextRow](t, general, "Locale").Edit("C")
	formRow[*propsheet.CheckRow](t, options, "Allow connections").Edit(false)
	formRow[*propsheet.CheckRow](t, options, "Is template").Edit(true)
	formRow[*propsheet.TextRow](t, options, "Connection limit").Edit("5")
	formRow[*propsheet.EditorRow](t, d.forms[3], "Comment").Edit("sales data")
	want := "CREATE DATABASE sales WITH OWNER = owner_role TEMPLATE = template0 ENCODING = 'LATIN1' STRATEGY = FILE_COPY " +
		"LOCALE_PROVIDER = libc LOCALE = 'C' TABLESPACE = fast ALLOW_CONNECTIONS = false CONNECTION LIMIT = 5 IS_TEMPLATE = true;"
	got := mustScript(t, &d.newObjectDialog)
	if !strings.HasPrefix(got, want) || !strings.Contains(got, "COMMENT ON DATABASE sales IS 'sales data';") {
		t.Errorf("script\n%s\nwant\n%s", got, want)
	}
	formRow[*propsheet.TextRow](t, general, "Name").Edit("taken")
	if _, err := scriptNew(t, &d.newObjectDialog); errString(err) != "a database named taken already exists" {
		t.Errorf("taken: %v", err)
	}
}

// New Tablespace: a location is required and a pg_ name refused; the owner
// and the options set are CREATE TABLESPACE's.
func TestNewTablespace(t *testing.T) {
	d := newTestApp().newTablespaceDialog()
	buildNew(&d.newObjectDialog, unprobed(t), &ntsPrefetch{existing: nameSet{}, roles: []*pgmo.Role{{Name: "owner_role"}}})
	general := d.forms[0]
	name := formRow[*propsheet.TextRow](t, general, "Name")
	name.Edit("fast")
	if _, err := scriptNew(t, &d.newObjectDialog); errString(err) != "location is required: the directory the tablespace's files go in" {
		t.Errorf("no location: %v", err)
	}
	formRow[*propsheet.TextRow](t, general, "Location").Edit(" /srv/pg/fast ")
	formRow[*propsheet.SelectRow](t, general, "Owner").Edit(1)
	formRow[*propsheet.TextRow](t, d.forms[1], "Random page cost").Edit("1.1")
	want := "CREATE TABLESPACE fast OWNER owner_role LOCATION '/srv/pg/fast' WITH (random_page_cost = '1.1');"
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, want) {
		t.Errorf("script\n%s\nwant\n%s", got, want)
	}
	name.Edit("pg_fast")
	if _, err := scriptNew(t, &d.newObjectDialog); errString(err) != "a tablespace name starting pg_ is reserved" {
		t.Errorf("pg_ name: %v", err)
	}
}

// nextAvailable are New Extension's extensions: trusted (any version),
// untrusted, one whose control file fixes its schema, and one whose default
// version is not among those the server lists.
func nextAvailable() []*pgmo.AvailableExtension {
	return []*pgmo.AvailableExtension{
		{Name: "trusted_ext", DefaultVersion: "1.1", Comment: "trusted", Versions: []pgmo.AvailableExtensionVersion{
			{Version: "1.0", Superuser: true, Trusted: true, Relocatable: true},
			{Version: "1.1", Superuser: true, Trusted: true, Relocatable: true, Requires: []string{"base"}},
		}},
		{Name: "untrusted_ext", DefaultVersion: "2.0", Versions: []pgmo.AvailableExtensionVersion{{Version: "2.0", Superuser: true}}},
		{Name: "fixed_ext", DefaultVersion: "1.0", Versions: []pgmo.AvailableExtensionVersion{{Version: "1.0", Schema: "pg_catalog"}}},
		{Name: "unlisted_ext", DefaultVersion: "3.0", Comment: "gone"},
	}
}

func nextDialog(t *testing.T, sc *dbconn.ServerConn) *NewExtensionDialog {
	t.Helper()
	d := newTestApp().newExtensionDialog()
	d.dbName = pgmotest.DefaultDatabase
	buildNew(&d.newObjectDialog, sc, &nextPrefetch{available: nextAvailable(), schemas: []*pgmo.Schema{{Name: "app"}, {Name: "public"}}})
	return d
}

// New Extension: the version and schema picked, CASCADE; the control file's
// facts follow the pick; an untrusted extension is refused to a
// non-superuser; a fixed schema is not offered.
func TestNewExtension(t *testing.T) {
	d := nextDialog(t, probedConn(t, 160000))
	page := d.forms[0]
	ext := formRow[*propsheet.SelectRow](t, page, "Extension")
	version := formRow[*propsheet.SelectRow](t, page, "Version")
	schema := formRow[*propsheet.SelectRow](t, page, "Schema")
	if got := version.Items(); !slices.Equal(got, []string{"(default: 1.1)", "1.0", "1.1"}) {
		t.Errorf("versions %q", got)
	}
	if got := formRow[*propsheet.StaticRow](t, page, "Requires").Value(); got != "base" {
		t.Errorf("default version requires %q", got)
	}
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, "CREATE EXTENSION trusted_ext;") {
		t.Errorf("defaults: %q", got)
	}
	version.Edit(1)
	schema.Edit(1)
	formRow[*propsheet.CheckRow](t, page, "Install what it requires (CASCADE)").Edit(true)
	if got := formRow[*propsheet.StaticRow](t, page, "Requires").Value(); got != "(none)" {
		t.Errorf("1.0 requires %q", got)
	}
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, "CREATE EXTENSION trusted_ext SCHEMA app VERSION '1.0' CASCADE;") {
		t.Errorf("picked: %q", got)
	}

	ext.Edit(1)
	if got := version.Items(); !slices.Equal(got, []string{"(default: 2.0)", "2.0"}) {
		t.Errorf("untrusted versions %q", got)
	}
	if got := formRow[*propsheet.StaticRow](t, page, "Installed by").Value(); got != "a superuser" {
		t.Errorf("untrusted: installed by %q", got)
	}
	if _, err := scriptNew(t, &d.newObjectDialog); errString(err) != "extension untrusted_ext is not trusted: installing it needs SUPERUSER" {
		t.Errorf("untrusted: %v", err)
	}

	ext.Edit(2)
	if schema.Enabled() {
		t.Error("a fixed schema left the picker enabled")
	}
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, "CREATE EXTENSION fixed_ext CASCADE;") {
		t.Errorf("fixed: %q", got)
	}

	// A default version the server lists no files for: nothing the last pick
	// said of its own stays, nor its lock on the schema.
	ext.Edit(0)
	ext.Edit(2)
	ext.Edit(3)
	for label, want := range map[string]string{"Description": "gone", "Installed by": "(unknown)", "Requires": "", "Relocatable": ""} {
		if got := formRow[*propsheet.StaticRow](t, page, label).Value(); got != want {
			t.Errorf("unlisted version: %s %q, want %q", label, got, want)
		}
	}
	if !schema.Enabled() {
		t.Error("unlisted version: the schema picker stayed locked by the last pick")
	}

	// Unprobed, the untrusted one is offered.
	d = nextDialog(t, unprobed(t))
	formRow[*propsheet.SelectRow](t, d.forms[0], "Extension").Edit(1)
	if _, err := scriptNew(t, &d.newObjectDialog); err != nil {
		t.Errorf("unprobed untrusted: %v", err)
	}
	// Nothing left to install: the page says so and OK refuses.
	d = newTestApp().newExtensionDialog()
	buildNew(&d.newObjectDialog, unprobed(t), &nextPrefetch{})
	if _, err := scriptNew(t, &d.newObjectDialog); errString(err) != "there is no extension left to install" {
		t.Errorf("none left: %v", err)
	}
}

// Browsing the open Extension list past other extensions and back keeps the
// version and schema chosen, as unsaved edits: each arrow key is a pick, and
// each used to reset them.
func TestNewExtensionBrowsingKeepsTheChoices(t *testing.T) {
	d := nextDialog(t, probedConn(t, 160000))
	page := d.forms[0]
	ext := formRow[*propsheet.SelectRow](t, page, "Extension")
	version := formRow[*propsheet.SelectRow](t, page, "Version")
	schema := formRow[*propsheet.SelectRow](t, page, "Schema")
	version.Edit(1)
	schema.Edit(1)
	ext.Focus(true)
	press := func(keys ...tcell.Key) {
		t.Helper()
		for _, k := range keys {
			ext.HandleKey(tcell.NewEventKey(k, "", 0))
		}
	}
	press(tcell.KeyEnter, tcell.KeyDown, tcell.KeyDown)
	if !ext.OverlayActive() || ext.Value() != "fixed_ext" || schema.Enabled() || schema.Value() != extensionDefaultItem {
		t.Fatalf("on %q (open %v): schema %q, enabled %v", ext.Value(), ext.OverlayActive(), schema.Value(), schema.Enabled())
	}
	press(tcell.KeyUp, tcell.KeyUp, tcell.KeyEnter)
	if ext.OverlayActive() || ext.Value() != "trusted_ext" || version.Value() != "1.0" || schema.Value() != "app" {
		t.Errorf("back on %q: version %q, schema %q; want 1.0 and app", ext.Value(), version.Value(), schema.Value())
	}
	if !version.Dirty() || !schema.Dirty() {
		t.Errorf("restored choices not dirty: version %v, schema %v", version.Dirty(), schema.Dirty())
	}
	if got := mustScript(t, &d.newObjectDialog); !strings.HasPrefix(got, "CREATE EXTENSION trusted_ext SCHEMA app VERSION '1.0';") {
		t.Errorf("script %q", got)
	}
}

// Only what the database has not installed is offered.
func TestNotInstalled(t *testing.T) {
	all := []*pgmo.AvailableExtension{{Name: "a"}, {Name: "b", InstalledVersion: "1.0"}, {Name: "c"}}
	got := slicex.Map(notInstalled(all), func(e *pgmo.AvailableExtension) string { return e.Name })
	if !slices.Equal(got, []string{"a", "c"}) {
		t.Errorf("offered %q", got)
	}
}

// Opened from a schema group, the dialog creates in its folder's database,
// reloads that folder and starts at the group's schema; opened from the
// folder, at none.
func TestDbFolderDialogFromASchemaGroup(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	// A showing's prefetch reads schemas, sequences and roles; the test waits
	// for it so no read is in flight when the fake closes.
	f.On("FROM pg_catalog.pg_roles r", pgmotest.Rows())
	f.On("FROM pg_catalog.pg_class c", pgmotest.Rows())
	f.On("FROM pg_catalog.pg_namespace n", rowsOf(schemaTypes, schemaRow("app")))
	group := folderNode(sc, NodeSchemaGroup)
	group.data.GroupOf, group.data.Schema = NodeSequences, "app"
	d := a.newSequenceDialog()
	d.show(sc, group)
	loaded(t, a, &d.newObjectDialog)
	if d.folder != NodeSequences || d.schema != "app" || d.dbName != pgmotest.DefaultDatabase {
		t.Errorf("from a group: folder %s, schema %q, database %q", nodeTypeName(d.folder), d.schema, d.dbName)
	}
	d.show(sc, folderNode(sc, NodeSequences))
	loaded(t, a, &d.newObjectDialog)
	if d.folder != NodeSequences || d.schema != "" {
		t.Errorf("from the folder: folder %s, schema %q", nodeTypeName(d.folder), d.schema)
	}
}
