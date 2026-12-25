package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/propsheet"
)

// addItem adds name to the list page f as a person does: typed into the Add
// field labelled field, then Add pressed. The new item is selected, so the
// detail rows edit it next.
func addItem(t *testing.T, f *propsheet.Form, field, name string) {
	t.Helper()
	formRow[*propsheet.TextRow](t, f, field).Edit(name)
	pressButton(t, f, "Add")
}

// pressButton presses the button labelled label on f.
func pressButton(t *testing.T, f *propsheet.Form, label string) {
	t.Helper()
	for _, r := range f.Rows() {
		if b, ok := r.(*propsheet.ButtonsRow); ok {
			for _, btn := range b.Buttons() {
				if btn.Label() == label {
					btn.OnClick()
					return
				}
			}
		}
	}
	t.Fatalf("no %s button", label)
}

// schemasFor are schemas named names, each granting CREATE to PUBLIC.
func schemasFor(names ...string) []*pgmo.Schema {
	return slicex.Map(names, func(n string) *pgmo.Schema {
		return &pgmo.Schema{Name: n, Owner: "owner_role",
			Privileges: []pgmo.PrivilegeGrant{{Grantee: "", Privilege: pgmo.PrivilegeCreate}}}
	})
}

// text, check and pick edit f's row labelled label.
func text(t *testing.T, f *propsheet.Form, label, v string) {
	t.Helper()
	formRow[*propsheet.TextRow](t, f, label).Edit(v)
}

func check(t *testing.T, f *propsheet.Form, label string) {
	t.Helper()
	formRow[*propsheet.CheckRow](t, f, label).Edit(true)
}

func pick(t *testing.T, f *propsheet.Form, label string, i int) {
	t.Helper()
	formRow[*propsheet.SelectRow](t, f, label).Edit(i)
}

// wantScript fails the test unless d's script is want exactly.
func wantScript[P any](t *testing.T, d *newObjectDialog[P], want string) {
	t.Helper()
	if got := mustScript(t, d); got != want {
		t.Errorf("script\n%s\nwant\n%s", got, want)
	}
}

// wantRefused fails the test unless d's preflight refuses with a message
// holding want.
func wantRefused[P any](t *testing.T, d *newObjectDialog[P], want string) {
	t.Helper()
	if s, err := scriptNew(t, d); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("refusal %v (script %q), want one saying %q", err, s, want)
	}
}

// wantRefusedOn is wantRefused that also wants the refusal shown on page.
func wantRefusedOn[P any](t *testing.T, d *newObjectDialog[P], page int, want string) {
	t.Helper()
	_, err := scriptNew(t, d)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("refusal %v, want one saying %q", err, want)
		return
	}
	got := 0
	if pe, ok := errors.AsType[*pageError](err); ok {
		got = pe.page
	}
	if got != page {
		t.Errorf("refusal %q on page %d, want %d", err, got, page)
	}
}

// inSchema is an inSchemaPrefetch over public and app (CREATE to PUBLIC),
// with used taken.
func inSchema(used ...pgmo.UsedName) inSchemaPrefetch {
	return inSchemaPrefetch{schemas: schemasFor("public", "app"), used: usedNamesOf(used),
		roles: []*pgmo.Role{{Name: "owner_role"}, {Name: "reader"}}}
}

// newTable is New Table built on sc over public and app, opened from app's
// schema group, its name typed.
func newTable(t *testing.T, sc *dbconn.ServerConn, name string, used ...pgmo.UsedName) *NewTableDialog {
	t.Helper()
	d := newTestApp().newTableDialog()
	d.dbName, d.schema = pgmotest.DefaultDatabase, "app"
	buildNew(&d.newObjectDialog, sc, &ntablePrefetch{inSchemaPrefetch: inSchema(used...), tablespaces: []string{"pg_default", "fast"}})
	text(t, d.forms[0], "Name", name)
	return d
}

// New Table: every column and constraint kind in one CREATE TABLE, the
// Primary key ticks a PRIMARY KEY over the ticked columns in column order
// (after a Move Up), the storage options in WITH, then the grants and the
// comment on the typed name.
func TestNewTableStatement(t *testing.T) {
	d := newTable(t, unprobed(t), "Orders")
	g, cols, cons, st := d.forms[0], d.forms[1], d.forms[2], d.forms[3]
	check(t, g, "Unlogged")
	text(t, g, "Partition by", " RANGE (at) ")
	addItem(t, cols, "New column", "at")
	text(t, cols, "Data type", "date")
	check(t, cols, "Primary key")
	addItem(t, cols, "New column", "ID")
	text(t, cols, "Data type", "integer")
	check(t, cols, "Primary key")
	pick(t, cols, "Identity", 2)
	pressButton(t, cols, "Move Up")
	addItem(t, cols, "New column", `"Note"`)
	text(t, cols, "Data type", "text")
	check(t, cols, "Not null")
	text(t, cols, "Default", "'x'")
	addItem(t, cols, "New column", "total")
	text(t, cols, "Data type", "numeric(18,2)")
	text(t, cols, "Generated as (stored)", "1.5")
	addItem(t, cons, "New constraint", "u")
	pick(t, cons, "Kind", 1)
	text(t, cons, "Columns", `at, "Note"`)
	text(t, cons, "Include", "total")
	check(t, cons, "Nulls not distinct")
	addItem(t, cons, "New constraint", "c")
	pick(t, cons, "Kind", 2)
	text(t, cons, "Check", " total > 0 ")
	check(t, cons, "No inherit")
	addItem(t, cons, "New constraint", "fk")
	pick(t, cons, "Kind", 3)
	text(t, cons, "Columns", "id")
	text(t, cons, "References", `app."Other"`)
	text(t, cons, "Referenced columns", "oid")
	pick(t, cons, "On update", 1)
	pick(t, cons, "On delete", 2)
	check(t, cons, "Initially deferred")
	addItem(t, cons, "New constraint", "x")
	pick(t, cons, "Kind", 4)
	text(t, cons, "Exclude", "USING gist (at WITH =)")
	pick(t, st, "Tablespace", 2)
	addItem(t, st, "New parameter", "fillfactor")
	text(t, st, "Value", "70")
	formRow[*propsheet.EditorRow](t, d.forms[5], "Comment").Edit("orders")
	wantScript(t, &d.newObjectDialog, `CREATE UNLOGGED TABLE app.orders (id integer GENERATED BY DEFAULT AS IDENTITY, at date, "Note" text DEFAULT 'x' NOT NULL, `+
		`total numeric(18,2) GENERATED ALWAYS AS (1.5) STORED, PRIMARY KEY (id, at), CONSTRAINT u UNIQUE NULLS NOT DISTINCT (at, "Note") INCLUDE (total), `+
		`CONSTRAINT c CHECK (total > 0) NO INHERIT, CONSTRAINT fk FOREIGN KEY (id) REFERENCES app."Other" (oid) ON DELETE CASCADE ON UPDATE RESTRICT DEFERRABLE INITIALLY DEFERRED, `+
		`CONSTRAINT x EXCLUDE USING gist (at WITH =)) PARTITION BY RANGE (at) WITH (fillfactor = '70') TABLESPACE fast;

COMMENT ON TABLE app.orders IS 'orders';
`)
}

// New Table refuses before sending what the server would refuse: a name a
// relation or a type has (a relation's row type takes its name), a column
// with no type or two of default/identity/generated, two primary keys, a
// constraint missing what its kind needs, and a schema the role may not
// create in.
func TestNewTableRefusals(t *testing.T) {
	for _, taken := range []pgmo.UsedName{{Schema: "app", Name: "t"}, {Schema: "app", Name: "t", Type: true}} {
		wantRefused(t, &newTable(t, unprobed(t), "T", taken).newObjectDialog, "a table named t already exists in schema app")
	}
	// Taken in another schema is no clash.
	mustScript(t, &newTable(t, unprobed(t), "t", pgmo.UsedName{Schema: "public", Name: "t"}).newObjectDialog)

	d := newTable(t, unprobed(t), "t")
	addItem(t, d.forms[1], "New column", "a")
	wantRefusedOn(t, &d.newObjectDialog, 1, "column a has no data type")
	text(t, d.forms[1], "Data type", "int")
	text(t, d.forms[1], "Default", "1")
	pick(t, d.forms[1], "Identity", 1)
	wantRefusedOn(t, &d.newObjectDialog, 1, "exclude each other")
	pick(t, d.forms[1], "Identity", 0)
	check(t, d.forms[1], "Primary key")
	addItem(t, d.forms[2], "New constraint", "pk")
	text(t, d.forms[2], "Columns", "a")
	wantRefusedOn(t, &d.newObjectDialog, 2, "already make a primary key")
	pick(t, d.forms[2], "Kind", 3)
	text(t, d.forms[2], "Columns", "a")
	wantRefusedOn(t, &d.newObjectDialog, 2, "needs its columns and the table it references")
	text(t, d.forms[2], "References", "a.b.c")
	wantRefusedOn(t, &d.newObjectDialog, 2, "more than a schema and an object")
	text(t, d.forms[2], "References", "r")
	text(t, d.forms[2], "Columns", `a, "b`)
	wantRefusedOn(t, &d.newObjectDialog, 2, "unterminated")

	// app grants CREATE to nobody "app" holds.
	d = newTable(t, probedConn(t, 160000), "t")
	d.prefetch = nil
	buildNew(&d.newObjectDialog, probedConn(t, 160000), &ntablePrefetch{inSchemaPrefetch: inSchemaPrefetch{
		schemas: []*pgmo.Schema{{Name: "app", Owner: "other", Privileges: []pgmo.PrivilegeGrant{{Grantee: "other", Privilege: pgmo.PrivilegeCreate}}}}}})
	text(t, d.forms[0], "Name", "t")
	wantRefused(t, &d.newObjectDialog, "creating in schema app requires CREATE on the schema")
}

// The Constraints page locks the rows the selected constraint's kind does
// not take; nothing selected locks them all.
func TestNewTableConstraintRowsFollowKind(t *testing.T) {
	d := newTable(t, unprobed(t), "t")
	f := d.forms[2]
	if !formRow[*propsheet.TextRow](t, f, "Columns").ReadOnly() {
		t.Error("Columns editable with no constraint")
	}
	addItem(t, f, "New constraint", "c")
	for label, ro := range map[string]bool{"Columns": false, "Check": true, "References": true, "Exclude": true} {
		if got := formRow[*propsheet.TextRow](t, f, label).ReadOnly(); got != ro {
			t.Errorf("PRIMARY KEY: %s read-only %v", label, got)
		}
	}
	pick(t, f, "Kind", 2)
	for label, ro := range map[string]bool{"Columns": true, "Check": false, "References": true} {
		if got := formRow[*propsheet.TextRow](t, f, label).ReadOnly(); got != ro {
			t.Errorf("CHECK: %s read-only %v", label, got)
		}
	}
}

// newView is New View or New Materialized View built over public and app,
// its name typed.
func newViewOf[P any](t *testing.T, d *dbFolderDialog[P], pf *P, name string) {
	t.Helper()
	d.dbName, d.schema = pgmotest.DefaultDatabase, ""
	buildNew(&d.newObjectDialog, unprobed(t), pf)
	text(t, d.forms[0], "Name", name)
}

// New View: column names, the check option, the security options left out
// unless ticked, the query without its trailing semicolon; the query is
// required.
func TestNewViewStatement(t *testing.T) {
	d := newTestApp().newViewDialog()
	newViewOf(t, &d.dbFolderDialog, &nviewPrefetch{inSchemaPrefetch: inSchema()}, "v")
	wantRefusedOn(t, &d.newObjectDialog, 1, "the query is empty")
	formRow[*propsheet.EditorRow](t, d.forms[1], "Query").Edit("SELECT 1, 2;\n ")
	wantScript(t, &d.newObjectDialog, "CREATE VIEW public.v AS SELECT 1, 2;\n")
	text(t, d.forms[0], "Column names", `a, "B"`)
	pick(t, d.forms[0], "Check option", 1)
	check(t, d.forms[0], "Security barrier")
	wantScript(t, &d.newObjectDialog, `CREATE VIEW public.v (a, "B") WITH (security_barrier = true) AS SELECT 1, 2 WITH LOCAL CHECK OPTION;`+"\n")
}

// New Materialized View: WITH NO DATA, the tablespace and storage options.
func TestNewMatviewStatement(t *testing.T) {
	d := newTestApp().newMatviewDialog()
	newViewOf(t, &d.dbFolderDialog, &nviewPrefetch{inSchemaPrefetch: inSchema(pgmo.UsedName{Schema: "public", Name: "m", Type: true}), tablespaces: []string{"fast"}}, "m")
	formRow[*propsheet.EditorRow](t, d.forms[1], "Query").Edit("TABLE t")
	wantRefused(t, &d.newObjectDialog, "a materialized view named m already exists")
	text(t, d.forms[0], "Name", "m2")
	check(t, d.forms[0], "With no data")
	pick(t, d.forms[2], "Tablespace", 1)
	addItem(t, d.forms[2], "New parameter", "fillfactor")
	text(t, d.forms[2], "Value", "90")
	wantScript(t, &d.newObjectDialog, "CREATE MATERIALIZED VIEW public.m2 WITH (fillfactor = '90') TABLESPACE fast AS TABLE t WITH NO DATA;\n")
}

// routinePrefetch is a New Function/Procedure prefetch: plpgsql with
// PUBLIC's USAGE, sql, and c untrusted, held by its owner alone.
func routinePrefetch() *nroutinePrefetch {
	return &nroutinePrefetch{inSchemaPrefetch: inSchema(), languages: []*pgmo.Language{
		{Name: "c", Owner: "postgres", Privileges: []pgmo.PrivilegeGrant{{Grantee: "postgres", Privilege: pgmo.PrivilegeUsage}}},
		{Name: "plpgsql", Owner: "postgres", Trusted: true, Privileges: []pgmo.PrivilegeGrant{{Grantee: "", Privilege: pgmo.PrivilegeUsage}}},
		{Name: "sql", Owner: "postgres", Trusted: true, Privileges: []pgmo.PrivilegeGrant{{Grantee: "", Privilege: pgmo.PrivilegeUsage}}},
	}}
}

// New Function: the arguments in order with modes and defaults, the result,
// every option, the SET clauses and the body in one CREATE FUNCTION; then
// PUBLIC's EXECUTE revoked and the comment, both on the signature of the
// input types.
func TestNewFunctionStatement(t *testing.T) {
	d := newTestApp().newFunctionDialog()
	d.dbName = pgmotest.DefaultDatabase
	buildNew(&d.newObjectDialog, unprobed(t), routinePrefetch())
	g, args, body, opts, params := d.forms[0], d.forms[1], d.forms[2], d.forms[3], d.forms[4]
	if got := formRow[*propsheet.SelectRow](t, g, "Language").Value(); got != "plpgsql" {
		t.Errorf("language starts at %q", got)
	}
	text(t, g, "Name", "Add")
	addItem(t, args, "New argument", "b")
	text(t, args, "Data type", "integer")
	text(t, args, "Default", "0")
	addItem(t, args, "New argument", "a")
	text(t, args, "Data type", "app.mood")
	pressButton(t, args, "Move Up")
	addItem(t, args, "New argument", "r")
	pick(t, args, "Mode", 1)
	text(t, args, "Data type", "text")
	formRow[*propsheet.EditorRow](t, body, "Body").Edit("BEGIN r := a; END;")
	pick(t, opts, "Volatility", 3)
	pick(t, opts, "Parallel", 3)
	check(t, opts, "Strict")
	check(t, opts, "Security definer")
	text(t, opts, "Cost", "5")
	addItem(t, params, "New parameter", "search_path")
	text(t, params, "Value", `app, "$user"`)
	priv := d.forms[5].Grids()[1]
	priv.OnActivateCell(0, 1)
	priv.OnActivateCell(0, 1)
	formRow[*propsheet.EditorRow](t, d.forms[6], "Comment").Edit("adds")
	wantScript(t, &d.newObjectDialog, `CREATE FUNCTION public.add(a app.mood, b integer DEFAULT 0, OUT r text) LANGUAGE plpgsql IMMUTABLE STRICT SECURITY DEFINER PARALLEL SAFE COST 5 SET search_path = 'app', '$user' AS $$BEGIN r := a; END;$$;

REVOKE EXECUTE ON FUNCTION public.add(app.mood, integer) FROM PUBLIC;

COMMENT ON FUNCTION public.add(app.mood, integer) IS 'adds';
`)
}

// New Function refuses a missing result, TABLE arguments beside a result
// type, a default on an OUT argument, ROWS on a function returning no set,
// an empty body; and, for "app", an untrusted language.
func TestNewFunctionRefusals(t *testing.T) {
	d := newTestApp().newFunctionDialog()
	d.dbName = pgmotest.DefaultDatabase
	buildNew(&d.newObjectDialog, probedConn(t, 160000), routinePrefetch())
	g, args := d.forms[0], d.forms[1]
	text(t, g, "Name", "f")
	wantRefused(t, &d.newObjectDialog, "the body is empty")
	formRow[*propsheet.EditorRow](t, d.forms[2], "Body").Edit("SELECT 1")
	wantRefused(t, &d.newObjectDialog, "type the result type in Returns")
	text(t, g, "Returns", "integer")
	text(t, d.forms[3], "Rows", "10")
	wantRefused(t, &d.newObjectDialog, "a rows estimate is a set-returning function's")
	text(t, d.forms[3], "Rows", "")
	addItem(t, args, "New argument", "c")
	pick(t, args, "Mode", 4)
	text(t, args, "Data type", "int")
	wantRefused(t, &d.newObjectDialog, "TABLE arguments make the result")
	pick(t, args, "Mode", 1)
	text(t, args, "Default", "1")
	wantRefused(t, &d.newObjectDialog, "takes no default")
	text(t, args, "Default", "")
	mustScript(t, &d.newObjectDialog)
	pick(t, g, "Language", 0)
	wantRefused(t, &d.newObjectDialog, "language c is untrusted")
}

// A refusal over another page's field shows that page with the message:
// Rows on Options, an argument on Arguments, the body on Definition; the
// identity fields' on General.
func TestNewRefusalShowsItsPage(t *testing.T) {
	d := newTestApp().newFunctionDialog()
	d.dbName = pgmotest.DefaultDatabase
	pf := routinePrefetch()
	buildNew(&d.newObjectDialog, probedConn(t, 160000), pf)
	d.prefetch = pf
	d.SetPages(d.pages)
	g, args := d.forms[0], d.forms[1]
	text(t, g, "Name", "f")
	text(t, g, "Returns", "integer")
	body := formRow[*propsheet.EditorRow](t, d.forms[2], "Body")
	body.Edit("SELECT 1")
	addItem(t, args, "New argument", "a")
	text(t, args, "Data type", "int")
	steps := []struct {
		edit func()
		page int
		want string
	}{
		{func() { text(t, d.forms[3], "Rows", "10") }, 3, "a rows estimate is a set-returning function's"},
		{func() { text(t, d.forms[3], "Rows", ""); text(t, args, "Data type", "") }, 1, "argument a has no data type"},
		{func() { text(t, args, "Data type", "int"); body.Edit(" ") }, 2, "the body is empty"},
		{func() { body.Edit("SELECT 1"); text(t, g, "Name", "") }, 0, "function name is required"},
	}
	for _, s := range steps {
		s.edit()
		d.SelectPage(4)
		d.OnOK()
		if d.CurrentPage() != s.page || !strings.Contains(d.Message(), s.want) {
			t.Errorf("message %q on page %d, want %q on %d", d.Message(), d.CurrentPage(), s.want, s.page)
		}
	}
}

// The trigger function picker lists the user's functions before the
// system's, so it starts at one; other return types and functions with
// arguments are left out.
func TestTriggerFunctionsUserFirst(t *testing.T) {
	fn := func(schema, name, returns string, system bool, args ...pgmo.OID) *pgmo.Function {
		f := &pgmo.Function{ReturnType: returns}
		f.Schema, f.Name, f.ArgumentTypes, f.IsSystem = schema, name, args, system
		return f
	}
	got := triggerFunctions([]*pgmo.Function{
		fn("pg_catalog", "RI_FKey_check_ins", "trigger", true),
		fn("app", "stamp", "trigger", false),
		fn("app", "takes", "trigger", false, 23),
		fn("app", "ddl", "event_trigger", false),
		fn("pg_catalog", "suppress_redundant_updates_trigger", "trigger", true),
		fn("public", "audit", "trigger", false),
	}, "trigger")
	want := []pgmo.ObjectName{{Schema: "app", Name: "stamp"}, {Schema: "public", Name: "audit"},
		{Schema: "pg_catalog", Name: "RI_FKey_check_ins"}, {Schema: "pg_catalog", Name: "suppress_redundant_updates_trigger"}}
	if !slices.Equal(got, want) {
		t.Errorf("functions %v, want %v", got, want)
	}
}

// New Procedure: arguments, SECURITY DEFINER, a SET clause, the body; the
// grants and comment on the input types' signature.
func TestNewProcedureStatement(t *testing.T) {
	d := newTestApp().newProcedureDialog()
	d.dbName, d.schema = pgmotest.DefaultDatabase, "app"
	buildNew(&d.newObjectDialog, unprobed(t), routinePrefetch())
	text(t, d.forms[0], "Name", "p")
	pick(t, d.forms[0], "Language", 2)
	check(t, d.forms[0], "Security definer")
	addItem(t, d.forms[1], "New argument", "n")
	pick(t, d.forms[1], "Mode", 2)
	text(t, d.forms[1], "Data type", "bigint")
	addItem(t, d.forms[1], "New argument", "o")
	pick(t, d.forms[1], "Mode", 1)
	text(t, d.forms[1], "Data type", "text")
	formRow[*propsheet.EditorRow](t, d.forms[2], "Body").Edit("SELECT 1")
	addItem(t, d.forms[3], "New parameter", "work_mem")
	text(t, d.forms[3], "Value", "64MB")
	formRow[*propsheet.EditorRow](t, d.forms[5], "Comment").Edit("p")
	wantScript(t, &d.newObjectDialog, `CREATE PROCEDURE app.p(INOUT n bigint, OUT o text) LANGUAGE sql SECURITY DEFINER SET work_mem = '64MB' AS $$SELECT 1$$;

COMMENT ON PROCEDURE app.p(INOUT bigint, OUT text) IS 'p';
`)
}

// newTypeOf is New Type of kind built over public and app, its name typed.
func newTypeOf(t *testing.T, kind ntypeKind, name string, used ...pgmo.UsedName) *NewTypeDialog {
	t.Helper()
	d := newTestApp().newTypeDialog()
	d.dbName, d.kind, d.pages = pgmotest.DefaultDatabase, kind, kind.pages()
	buildNew(&d.newObjectDialog, unprobed(t), &ntypePrefetch{inSchema(used...)})
	text(t, d.forms[0], "Name", name)
	return d
}

// New Type: an enum's labels as typed, in the order left by Move Up/Down,
// one refused twice; a composite's attributes with a collation; a range's
// options; and the type namespace alone is checked — an index may share the
// name.
func TestNewTypeStatements(t *testing.T) {
	d := newTypeOf(t, ntypeEnum, "Mood", pgmo.UsedName{Schema: "public", Name: "mood"})
	if !slices.Equal(d.pages, []string{"General", "Labels", "Privileges", "Comment"}) {
		t.Errorf("enum pages %v", d.pages)
	}
	for _, l := range []string{"sad", "Happy Days", "ok"} {
		addItem(t, d.forms[1], "New label", l)
	}
	addItem(t, d.forms[1], "New label", "ok")
	pressButton(t, d.forms[1], "Move Up")
	pressButton(t, d.forms[1], "Move Up")
	wantScript(t, &d.newObjectDialog, "CREATE TYPE public.mood AS ENUM ('ok', 'sad', 'Happy Days');\n")

	d = newTypeOf(t, ntypeEnum, "mood", pgmo.UsedName{Schema: "public", Name: "mood", Type: true})
	wantRefused(t, &d.newObjectDialog, "a type named mood already exists")

	d = newTypeOf(t, ntypeComposite, "pair")
	addItem(t, d.forms[1], "New attribute", "k")
	text(t, d.forms[1], "Data type", "text")
	text(t, d.forms[1], "Collation", `"C"`)
	addItem(t, d.forms[1], "New attribute", "v")
	wantRefusedOn(t, &d.newObjectDialog, 1, "attribute v has no data type")
	text(t, d.forms[1], "Data type", "int")
	wantScript(t, &d.newObjectDialog, `CREATE TYPE public.pair AS (k text COLLATE "C", v int);`+"\n")

	d = newTypeOf(t, ntypeRange, "span")
	if !slices.Equal(d.pages, []string{"General", "Privileges", "Comment"}) {
		t.Errorf("range pages %v", d.pages)
	}
	wantRefusedOn(t, &d.newObjectDialog, 0, "needs its subtype")
	text(t, d.forms[0], "Subtype", "float8")
	text(t, d.forms[0], "Subtype difference function", "float8mi")
	text(t, d.forms[0], "Multirange type name", "app.spans")
	wantScript(t, &d.newObjectDialog, "CREATE TYPE public.span AS RANGE (SUBTYPE = float8, SUBTYPE_DIFF = float8mi, MULTIRANGE_TYPE_NAME = app.spans);\n")
}

// Move Up and Move Down (propsheet.BindGridMove, gossms 46da152) keep the
// moved item selected with its own detail rows, and show what was typed even
// when there is nowhere to move it.
func TestItemListMoveKeepsTheItemAndShowsItsEdits(t *testing.T) {
	l, f := columnsPage()
	for _, c := range []string{"a", "b"} {
		addItem(t, f, "New column", c)
	}
	grid := l.list.Grid()
	text(t, f, "Data type", "int")
	pressButton(t, f, "Move Down")
	if got := grid.Row(1); grid.SelectedRow() != 1 || got[0] != "b" || got[1] != "int" {
		t.Errorf("at the end: row %d selected, row 1 %q; want b's typed int", grid.SelectedRow(), got)
	}
	pressButton(t, f, "Move Up")
	if grid.SelectedRow() != 0 || l.list.Current() != l.items[0] || l.items[0].name != "b" || grid.Row(0)[0] != "b" {
		t.Errorf("moved up: row %d selected, current %+v, row 0 %q", grid.SelectedRow(), l.list.Current(), grid.Row(0))
	}
	text(t, f, "Data type", "text")
	pressButton(t, f, "Move Up")
	if got := grid.Row(0)[1]; got != "text" || l.items[0].dataType != "text" || l.items[1].dataType != "" {
		t.Errorf("at the top: row 0 shows %q, items %+v %+v", got, l.items[0], l.items[1])
	}
}

// The selected item's grid row follows its detail rows as they are edited,
// whichever kind of row it is, with the selection left where it is; and a
// constraint's Kind still locks the rows the kind does not have.
func TestItemListGridFollowsTheDetailRows(t *testing.T) {
	wantRow := func(g *controls.DataGrid, row int, want ...string) {
		t.Helper()
		if got := g.Row(row); g.SelectedRow() != row || !slices.Equal(got, want) {
			t.Errorf("row %d selected, row %d shows %q; want %q", g.SelectedRow(), row, got, want)
		}
	}

	cols, f := columnsPage()
	addItem(t, f, "New column", "a")
	addItem(t, f, "New column", "b")
	text(t, f, "Data type", "int")
	wantRow(cols.list.Grid(), 1, "b", "int", "", "", "")
	check(t, f, "Primary key")
	wantRow(cols.list.Grid(), 1, "b", "int", "yes", "yes", "")
	pick(t, f, "Identity", 1)
	wantRow(cols.list.Grid(), 1, "b", "int", "yes", "yes", identityItems[1])
	if got := cols.list.Grid().Row(0); !slices.Equal(got, []string{"a", "", "", "", ""}) {
		t.Errorf("the other column's row shows %q", got)
	}
	f.Revert()
	if row := cols.list.Grid().SelectedRow(); row != -1 || len(cols.items) != 0 {
		t.Errorf("after Revert: row %d selected, %d items; want none", row, len(cols.items))
	}

	cons, f := constraintsPage()
	addItem(t, f, "New constraint", "c")
	kind := slices.Index(constraintKinds, pgmo.ConstraintCheck)
	pick(t, f, "Kind", kind)
	text(t, f, "Columns", "x") // locked: a check has no columns
	text(t, f, "Check", "x > 0")
	wantRow(cons.list.Grid(), 0, "c", constraintKindItems[kind], "x > 0")
	if cons.items[0].columns != "" {
		t.Errorf("a check constraint took columns %q", cons.items[0].columns)
	}

	keys, f := indexKeysPage([]string{"a"})
	addItem(t, f, "Column or (expression)", "a")
	check(t, f, "Descending")
	pick(t, f, "Nulls", 2)
	text(t, f, "Operator class", "text_ops")
	wantRow(keys.list.Grid(), 0, "a", "DESC", "LAST", "text_ops")
}

// New Domain: base type, collation, default, NOT NULL and named checks in
// one CREATE DOMAIN; the base type and each check's expression required.
func TestNewDomainStatement(t *testing.T) {
	d := newTestApp().newDomainDialog()
	d.dbName = pgmotest.DefaultDatabase
	buildNew(&d.newObjectDialog, unprobed(t), &ntypePrefetch{inSchema()})
	g := d.forms[0]
	text(t, g, "Name", "code")
	wantRefusedOn(t, &d.newObjectDialog, 0, "needs its base type")
	text(t, g, "Base type", "text")
	text(t, g, "Collation", `"C"`)
	text(t, g, "Default", "'AA'")
	check(t, g, "Not null")
	addItem(t, d.forms[1], "New constraint", "two")
	wantRefusedOn(t, &d.newObjectDialog, 1, "constraint two has no check expression")
	text(t, d.forms[1], "Check", "length(VALUE) = 2")
	wantScript(t, &d.newObjectDialog, `CREATE DOMAIN public.code AS text COLLATE "C" DEFAULT 'AA' NOT NULL CONSTRAINT two CHECK (length(VALUE) = 2);`+"\n")
}

// relDialog sets a relation-folder dialog's relation: app.t, a table, owned
// by owner.
func relDialog[P any](d *relFolderDialog[P], typ NodeType) {
	d.dbName, d.schema, d.table, d.relationType, d.owner = pgmotest.DefaultDatabase, "app", "t", typ, "owner_role"
}

// newIndex is New Index on app.t, a table with columns a, b and "C".
func newIndex(t *testing.T, sc *dbconn.ServerConn, typ NodeType, used ...pgmo.UsedName) *NewIndexDialog {
	t.Helper()
	d := newTestApp().newIndexDialog()
	relDialog(&d.relFolderDialog, typ)
	buildNew(&d.newObjectDialog, sc, &nidxPrefetch{inSchemaPrefetch: inSchema(used...),
		rel: relationRead{columns: []string{"a", "b", "C"}}, tablespaces: []string{"fast"}})
	return d
}

// New Index: keys by name or (expression) with their order, nulls, operator
// class and collation; the options; the server's name when left blank, but
// then no comment.
func TestNewIndexStatement(t *testing.T) {
	d := newIndex(t, unprobed(t), NodeTable)
	g, keys := d.forms[0], d.forms[1]
	wantRefusedOn(t, &d.newObjectDialog, 1, "an index needs a key")
	// No column x: refused at Add, nothing added.
	addItem(t, keys, "Column or (expression)", "x")
	wantRefusedOn(t, &d.newObjectDialog, 1, "an index needs a key")
	addItem(t, keys, "Column or (expression)", "A")
	check(t, keys, "Descending")
	pick(t, keys, "Nulls", 2)
	addItem(t, keys, "Column or (expression)", " (lower(b)) ")
	text(t, keys, "Operator class", "a.b.c")
	wantRefusedOn(t, &d.newObjectDialog, 1, "more than a schema and an object")
	text(t, keys, "Operator class", "text_pattern_ops")
	text(t, keys, "Collation", `"C"`)
	check(t, g, "Unique")
	check(t, g, "Nulls not distinct")
	text(t, g, "Include", `"C"`)
	text(t, g, "Where", " a > 0 ")
	wantScript(t, &d.newObjectDialog, `CREATE UNIQUE INDEX ON app.t (a DESC NULLS LAST, (lower(b)) COLLATE "C" text_pattern_ops) INCLUDE ("C") NULLS NOT DISTINCT WHERE a > 0;`+"\n")
	formRow[*propsheet.EditorRow](t, d.forms[3], "Comment").Edit("x")
	wantRefused(t, &d.newObjectDialog, "name the index to give it a comment")
	text(t, g, "Name", "t_a")
	pick(t, g, "Method", 1)
	check(t, g, "Concurrently")
	pick(t, d.forms[2], "Tablespace", 1)
	wantScript(t, &d.newObjectDialog, `CREATE UNIQUE INDEX CONCURRENTLY t_a ON app.t USING hash (a DESC NULLS LAST, (lower(b)) COLLATE "C" text_pattern_ops) INCLUDE ("C") NULLS NOT DISTINCT TABLESPACE fast WHERE a > 0;

COMMENT ON INDEX app.t_a IS 'x';
`)

	d = newIndex(t, unprobed(t), NodeMaterializedView, pgmo.UsedName{Schema: "app", Name: "i"})
	text(t, d.forms[0], "Name", "i")
	addItem(t, d.forms[1], "Column or (expression)", "a")
	wantRefused(t, &d.newObjectDialog, "an index named i already exists in schema app")
	// A type of the name is no clash: an index has no row type.
	d = newIndex(t, unprobed(t), NodeMaterializedView, pgmo.UsedName{Schema: "app", Name: "i", Type: true})
	text(t, d.forms[0], "Name", "i")
	addItem(t, d.forms[1], "Column or (expression)", "a")
	wantScript(t, &d.newObjectDialog, "CREATE INDEX i ON app.t (a);\n")
}

// newTrigger is New Trigger on app.t (a table owned by owner_role, columns
// a and b) on sc, with trigger functions app.audit and public.stamp and a
// trigger tr already there; the relation's ACL is grants.
func newTrigger(t *testing.T, sc *dbconn.ServerConn, typ NodeType, grants ...pgmo.PrivilegeGrant) *NewTriggerDialog {
	t.Helper()
	d := newTestApp().newTriggerDialog()
	relDialog(&d.relFolderDialog, typ)
	buildNew(&d.newObjectDialog, sc, &ntrigPrefetch{
		rel:       relationRead{owner: "owner_role", grants: grants, columns: []string{"a", "b"}, triggers: nameSet{"tr": true}},
		functions: []pgmo.ObjectName{{Schema: "app", Name: "audit"}, {Schema: "public", Name: "stamp"}}})
	return d
}

// New Trigger: the events joined by OR, UPDATE OF, the level, WHEN, the
// function picked with its arguments, a constraint trigger deferred, the
// transition tables; a view's starts INSTEAD OF.
func TestNewTriggerStatement(t *testing.T) {
	d := newTrigger(t, unprobed(t), NodeTable)
	g := d.forms[0]
	text(t, g, "Name", "TR")
	wantRefused(t, &d.newObjectDialog, "a trigger named tr already exists on app.t")
	text(t, g, "Name", "audit_t")
	wantRefused(t, &d.newObjectDialog, "tick at least one event")
	check(t, g, "Insert")
	text(t, g, "Update of columns", "b")
	wantRefused(t, &d.newObjectDialog, "tick the Update event")
	check(t, g, "Update")
	pick(t, g, "Timing", 1)
	text(t, g, "When", " NEW.a > 0 ")
	pick(t, g, "Function", 1)
	text(t, g, "Arguments", "x, it's")
	check(t, g, "Initially deferred")
	wantRefused(t, &d.newObjectDialog, "only a constraint trigger can be deferred")
	check(t, g, "Constraint trigger")
	formRow[*propsheet.EditorRow](t, d.forms[1], "Comment").Edit("c")
	wantScript(t, &d.newObjectDialog, `CREATE CONSTRAINT TRIGGER audit_t AFTER INSERT OR UPDATE OF b ON app.t DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.a > 0) EXECUTE FUNCTION public.stamp('x', 'it''s');

COMMENT ON TRIGGER audit_t ON app.t IS 'c';
`)

	d = newTrigger(t, unprobed(t), NodeView)
	text(t, d.forms[0], "Name", "v_tr")
	check(t, d.forms[0], "Delete")
	text(t, d.forms[0], "New table as", "")
	wantScript(t, &d.newObjectDialog, "CREATE TRIGGER v_tr INSTEAD OF DELETE ON app.t FOR EACH ROW EXECUTE FUNCTION app.audit();\n")
}

// New Trigger needs TRIGGER on the relation, from its ACL: "app" holds it
// through grp, not through other; with no trigger function there is nothing
// to pick.
func TestNewTriggerRefusals(t *testing.T) {
	for _, tc := range []struct {
		grantee string
		ok      bool
	}{{"grp", true}, {"", true}, {"other", false}} {
		d := newTrigger(t, probedConn(t, 160000), NodeTable, pgmo.PrivilegeGrant{Grantee: tc.grantee, Privilege: pgmo.PrivilegeTrigger})
		text(t, d.forms[0], "Name", "x")
		check(t, d.forms[0], "Insert")
		_, err := scriptNew(t, &d.newObjectDialog)
		if (err == nil) != tc.ok || err != nil && !strings.Contains(err.Error(), "requires TRIGGER on the table") {
			t.Errorf("TRIGGER to %q: %v", tc.grantee, err)
		}
	}
	d := newTestApp().newTriggerDialog()
	relDialog(&d.relFolderDialog, NodeTable)
	buildNew(&d.newObjectDialog, unprobed(t), &ntrigPrefetch{})
	text(t, d.forms[0], "Name", "x")
	check(t, d.forms[0], "Insert")
	wantRefused(t, &d.newObjectDialog, "no function returning trigger")
}

// New Policy: restrictive, the command, the roles (PUBLIC among them), USING
// and WITH CHECK, refused where the command takes neither; an unknown role
// refused.
func TestNewPolicyStatement(t *testing.T) {
	d := newTestApp().newPolicyDialog()
	relDialog(&d.relFolderDialog, NodeTable)
	buildNew(&d.newObjectDialog, unprobed(t), &npolPrefetch{rel: relationRead{policies: nameSet{"p": true}},
		roles: []*pgmo.Role{{Name: "reader"}, {Name: "Odd"}}})
	g := d.forms[0]
	text(t, g, "Name", "p")
	wantRefused(t, &d.newObjectDialog, "a policy named p already exists on app.t")
	text(t, g, "Name", "own_rows")
	wantRefused(t, &d.newObjectDialog, "type a Using or a With check")
	pick(t, g, "Command", 2)
	text(t, g, "Using", "true")
	wantRefused(t, &d.newObjectDialog, "an INSERT policy takes no Using")
	pick(t, g, "Command", 1)
	text(t, g, "With check", "true")
	wantRefused(t, &d.newObjectDialog, "a SELECT policy takes no With check")
	text(t, g, "With check", "")
	text(t, g, "Roles", "nobody")
	wantRefused(t, &d.newObjectDialog, "there is no role nobody")
	text(t, g, "Roles", `reader, "Odd", public`)
	formRow[*propsheet.RadioRow](t, g, "Type").Edit(1)
	wantScript(t, &d.newObjectDialog, `CREATE POLICY own_rows ON app.t AS RESTRICTIVE FOR SELECT TO reader, "Odd", PUBLIC USING (true);`+"\n")
}

// New Event Trigger: the event (login from 17 only), the tags upper-cased,
// the function; a name taken refused.
func TestNewEventTriggerStatement(t *testing.T) {
	for _, v := range []pgmo.ServerVersion{160000, 170000} {
		d := newTestApp().newEventTriggerDialog()
		d.dbName = pgmotest.DefaultDatabase
		f := pgmotest.New(t)
		f.Version = v
		buildNew(&d.newObjectDialog, &dbconn.ServerConn{Server: f.Server()}, &netrigPrefetch{existing: nameSet{"et": true},
			functions: []pgmo.ObjectName{{Schema: "app", Name: "on_ddl"}}})
		ev := formRow[*propsheet.SelectRow](t, d.forms[0], "Event")
		if got := slices.Contains(ev.Items(), "login"); got != (v >= 170000) {
			t.Errorf("%d: login offered %v", v, got)
		}
		text(t, d.forms[0], "Name", "et")
		wantRefused(t, &d.newObjectDialog, "an event trigger named et already exists")
		text(t, d.forms[0], "Name", "log_ddl")
		pick(t, d.forms[0], "Event", 1)
		text(t, d.forms[0], "When tag in", "create table, , DROP FUNCTION")
		wantScript(t, &d.newObjectDialog, "CREATE EVENT TRIGGER log_ddl ON ddl_command_end WHEN TAG IN ('CREATE TABLE', 'DROP FUNCTION') EXECUTE FUNCTION app.on_ddl();\n")
	}
}

// A relation's Indexes and Policies are gated on its ownership, which the
// folder carries; Triggers is not (TRIGGER is read from the ACL in the
// dialog).
func TestNewOnRelationMenuGated(t *testing.T) {
	a := newTestApp()
	sc := probedConn(t, 160000)
	for _, tc := range []struct {
		typ   NodeType
		owner string
		note  string
	}{
		{NodeIndexes, "grp", ""},
		{NodeIndexes, "other", "needs ownership"},
		{NodePolicies, "other", "needs ownership"},
		{NodeTriggers, "other", ""},
	} {
		n := folderNode(sc, tc.typ)
		n.data.Relation, n.data.Schema, n.data.Name, n.data.Owner = NodeTable, "app", "t", tc.owner
		items := a.newObjectMenuItems(n)
		enabled, note := itemState(t, items, items[0].Label)
		if enabled != (tc.note == "") || !enabled && note != tc.note {
			t.Errorf("%s owned by %s: enabled %v, note %q; want %q", nodeTypeName(tc.typ), tc.owner, enabled, note, tc.note)
		}
	}
}

// A concurrent build that failed says an invalid index may be left, and
// re-reads the folder; a refused statement, or an ordinary build, does not.
func TestNewIndexFailedConcurrentBuild(t *testing.T) {
	for _, c := range []struct {
		name, code   string
		concurrently bool
		left         bool
	}{
		{"duplicate key", "23505", true, true},
		{"expression fails", "22012", true, true},
		{"not concurrent", "23505", false, false},
		{"no such column", "42703", true, false},
		{"bad parameter", "22023", true, false},
		{"unsupported", "0A000", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newIndex(t, unprobed(t), NodeTable)
			addItem(t, d.forms[1], "Column or (expression)", "a")
			if c.concurrently {
				check(t, d.forms[0], "Concurrently")
			}
			if _, err := scriptNew(t, &d.newObjectDialog); err != nil { // fills the request, as OK's preflight
				t.Fatal(err)
			}
			refreshed := 0
			d.refresh = func(*dbconn.ServerConn) { refreshed++ }
			d.createFailed(t.Context(), fmt.Errorf("create index: %w", &pgconn.PgError{Code: c.code, Message: "refused"}), applyProgress{})
			if msg := d.Message(); strings.Contains(msg, "invalid index may be left") != c.left || !strings.Contains(msg, "refused") {
				t.Errorf("message %q", msg)
			}
			if (refreshed == 1) != c.left {
				t.Errorf("the folder was re-read %d times", refreshed)
			}
		})
	}
}
