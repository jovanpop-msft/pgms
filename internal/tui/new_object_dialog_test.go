package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
)

// The New dialogs' shell (P8.7b), driven through New Schema against
// pgmotest: what reaches the server on OK, Apply and Script Changes, and what
// a failure part-way leaves.

// labelled is a form row with a label: what formRow finds rows by.
type labelled interface{ Label() string }

// formRow is f's first row of type T labelled label.
func formRow[T labelled](t *testing.T, f *propsheet.Form, label string) T {
	t.Helper()
	for _, r := range f.Rows() {
		if row, ok := r.(T); ok && row.Label() == label {
			return row
		}
	}
	var zero T
	t.Fatalf("no %T row %q", zero, label)
	return zero
}

// folderNode is a database folder of type typ on sc, in the fake's default
// database.
func folderNode(sc *dbconn.ServerConn, typ NodeType) *explorerNode {
	return &explorerNode{label: "folder", data: nodeData{Type: typ, DBName: pgmotest.DefaultDatabase, conn: sc}}
}

// loaded waits until d's prefetch has built every page and the first is
// shown.
func loaded[P any](t *testing.T, a *App, d *newObjectDialog[P]) {
	t.Helper()
	// The sheet asks for a page as it is selected; Show alone, undrawn, asks
	// for none.
	d.SelectPage(0)
	drainUntil(t, a, func() bool {
		if d.PageState(0) == propsheet.PageError {
			t.Fatalf("prefetch failed: %v", d.PageForm(0))
		}
		return d.PageState(0) == propsheet.PageReady
	}, "the prefetch")
}

// openNewSchema opens New Schema on a fake whose database has schema
// "taken", loaded.
func openNewSchema(t *testing.T) (*App, *NewSchemaDialog, *pgmotest.Fake) {
	t.Helper()
	a := newTestApp()
	sc, f := opFake(t)
	f.On("FROM pg_catalog.pg_roles r", pgmotest.Rows())
	f.On("FROM pg_catalog.pg_namespace", func(pgmotest.Query) pgmotest.Result {
		return pgmotest.Result{Types: schemaTypes, Rows: [][]any{schemaRow("taken")}}
	})
	d := a.newSchemaDialog()
	d.show(sc, folderNode(sc, NodeSchemas))
	loaded(t, a, &d.newObjectDialog)
	return a, d, f
}

// createRuns waits for the pipeline started by an OK, Apply or Script to
// finish.
func createRuns(t *testing.T, a *App, d interface{ Applying() bool }) {
	t.Helper()
	drainUntil(t, a, func() bool { return !d.Applying() }, "the create pipeline")
}

// OK sends the CREATE, then each later page's statements, and closes; the
// typed name is folded as the server folds it.
func TestNewSchemaOKCreatesThenRunsTheLaterPages(t *testing.T) {
	a, d, f := openNewSchema(t)
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit(`"Sales"`)
	formRow[*propsheet.SelectRow](t, d.forms[0], "Owner").Edit(0)
	formRow[*propsheet.EditorRow](t, d.forms[2], "Comment").Edit("the sales schema")
	d.OnOK()
	createRuns(t, a, d)
	want := []string{`CREATE SCHEMA "Sales"`, `COMMENT ON SCHEMA "Sales" IS 'the sales schema'`}
	if got := writes(f); !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
	if d.Visible() {
		t.Error("OK left the dialog open")
	}
	if !strings.Contains(a.statusText, `Schema "Sales" created`) {
		t.Errorf("status %q", a.statusText)
	}
}

// Apply creates and stays open; a second Apply sends nothing and says why;
// OK then closes without sending.
func TestNewObjectApplyCreatesOnce(t *testing.T) {
	a, d, f := openNewSchema(t)
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit("sales")
	d.OnApply()
	createRuns(t, a, d)
	if !d.Visible() || !d.created {
		t.Fatalf("after Apply: visible %v, created %v", d.Visible(), d.created)
	}
	d.OnApply()
	if got := writes(f); len(got) != 1 {
		t.Errorf("a second Apply sent %q", got)
	}
	if !strings.Contains(d.Message(), "already been created") {
		t.Errorf("message %q", d.Message())
	}
	d.OnOK()
	if d.Visible() || len(writes(f)) != 1 {
		t.Errorf("OK after Apply: visible %v, sent %q", d.Visible(), writes(f))
	}
	// Opened again, it starts empty and creates anew.
	d.show(d.sc, folderNode(d.sc, NodeSchemas))
	loaded(t, a, &d.newObjectDialog)
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit("other")
	d.OnApply()
	createRuns(t, a, d)
	if got := writes(f); len(got) != 2 || got[1] != "CREATE SCHEMA other" {
		t.Errorf("reopened: sent %q", got)
	}
}

// Script Changes sends no write, shows the statements, and leaves the dialog
// uncreated.
func TestNewObjectScriptSendsNothing(t *testing.T) {
	a, d, f := openNewSchema(t)
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit("sales")
	d.OnScript()
	createRuns(t, a, d)
	if got := writes(f); len(got) != 0 {
		t.Errorf("Script Changes sent %q", got)
	}
	if d.created {
		t.Error("Script Changes counted as a create")
	}
	if qp := a.activeQueryPanel(); qp == nil || !strings.Contains(qp.editor.Text(), "CREATE SCHEMA sales") {
		t.Error("the script did not open in a query window")
	}
}

// The preflight refuses on the first page, before anything is sent: no name,
// a taken one, one over 63 bytes.
func TestNewObjectPreflightRefuses(t *testing.T) {
	for _, c := range []struct{ typed, want string }{
		{"", "schema name is required"},
		{"Taken", `a schema named taken already exists in database ` + pgmotest.DefaultDatabase},
		{strings.Repeat("x", 64), "schema name is 64 bytes; PostgreSQL keeps 63"},
	} {
		a, d, f := openNewSchema(t)
		formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit(c.typed)
		d.SelectPage(2)
		d.OnOK()
		if a.progressDialog().Running() || d.Applying() {
			t.Errorf("%q started a run", c.typed)
		}
		if got := writes(f); len(got) != 0 {
			t.Errorf("%q sent %q", c.typed, got)
		}
		if d.Message() != c.want || d.CurrentPage() != 0 {
			t.Errorf("%q: message %q on page %d, want %q on 0", c.typed, d.Message(), d.CurrentPage(), c.want)
		}
	}
}

// A refused CREATE leaves the dialog uncreated, so a corrected retry sends
// it again; a later page's failure counts the object as created and names
// the page.
func TestNewObjectFailures(t *testing.T) {
	a, d, f := openNewSchema(t)
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit("sales")
	f.OnExec("CREATE SCHEMA", pgmotest.Fail(errors.New("permission denied for database postgres")))
	d.OnOK()
	createRuns(t, a, d)
	if d.created || !d.Visible() || !strings.Contains(d.Message(), "permission denied") {
		t.Errorf("refused CREATE: created %v, visible %v, message %q", d.created, d.Visible(), d.Message())
	}

	a, d, f = openNewSchema(t)
	formRow[*propsheet.TextRow](t, d.forms[0], "Name").Edit("sales")
	formRow[*propsheet.EditorRow](t, d.forms[2], "Comment").Edit("x")
	f.OnExec("COMMENT ON", pgmotest.Fail(errors.New("refused")))
	d.OnOK()
	createRuns(t, a, d)
	if !d.created || !d.Visible() {
		t.Errorf("failed comment: created %v, visible %v", d.created, d.Visible())
	}
	if m := d.Message(); !strings.HasPrefix(m, "Schema sales was created, but its Comment page failed") {
		t.Errorf("message %q", m)
	}
}

// A New dialog's Privileges page starts PUBLIC at its kind's defaults
// (CONNECT and TEMPORARY on a database), so unticking one is a REVOKE once the
// object exists; untouched, it sends nothing. A kind PUBLIC holds nothing of
// starts empty.
func TestNewPrivilegesStartAtPublicsDefaults(t *testing.T) {
	var sent []pgmo.PrivilegeChange
	f, apply := newPrivilegesForm(nil, pgmo.SecurableDatabase, func(_ context.Context, c pgmo.PrivilegeChange) error {
		sent = append(sent, c)
		return nil
	})
	grids := f.Grids()
	grantees, privs := grids[0], grids[1]
	if got := grantees.Row(0); got[0] != "PUBLIC" || got[2] != "CONNECT, TEMPORARY" {
		t.Fatalf("PUBLIC row %q", got)
	}
	if err := apply(t.Context()); err != nil || len(sent) != 0 {
		t.Fatalf("untouched page sent %+v (%v)", sent, err)
	}
	// TEMPORARY: Grant → Grant With Grant → (none).
	privs.OnActivateCell(2, 1)
	privs.OnActivateCell(2, 1)
	if err := apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0].Action != pgmo.ActionRevoke || !slices.Equal(sent[0].Privileges, []pgmo.Privilege{pgmo.PrivilegeTemporary}) ||
		len(sent[0].Grantees) != 1 || sent[0].Grantees[0] != "" {
		t.Errorf("sent %+v, want REVOKE TEMPORARY FROM PUBLIC", sent)
	}
	f, _ = newPrivilegesForm(nil, pgmo.SecurableSchema, nil)
	if got := f.Grids()[0].Row(0); got[2] != "" {
		t.Errorf("schema: PUBLIC starts at %q", got[2])
	}
}

// checkNewName's refusals, and a name it lets through.
func TestCheckNewName(t *testing.T) {
	taken := nameSet{"orders": true}
	for _, c := range []struct{ name, want string }{
		{"", "table name is required"},
		{"orders", "a table named orders already exists in schema app"},
		{"Orders", ""},
		{strings.Repeat("é", 32), "table name is 64 bytes; PostgreSQL keeps 63"},
		{strings.Repeat("é", 31) + "x", ""},
		{"a\x00b", "a name cannot hold a NUL character"},
	} {
		err := checkNewName("table", c.name, taken.has, "in schema app")
		if got := errString(err); got != c.want {
			t.Errorf("%q: %q, want %q", c.name, got, c.want)
		}
	}
	if err := checkNewName("role", "x", nil, ""); err != nil {
		t.Errorf("no exists func: %v", err)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// A name typed in a list page's Add field and never added is refused, on a New
// dialog's list and on a Parameters page: OK used to drop it and report success.
func TestTypedNameNotAddedIsRefused(t *testing.T) {
	d := newTable(t, unprobed(t), "t")
	addItem(t, d.forms[1], "New column", "a")
	text(t, d.forms[1], "Data type", "int")
	formRow[*propsheet.TextRow](t, d.forms[1], "New column").Edit("b")
	if err := d.forms[1].Validate(); err == nil || !strings.Contains(err.Error(), "the column b is typed but not added") {
		t.Errorf("a typed column: %v", err)
	}
	pressButton(t, d.forms[1], "Add")
	if err := d.forms[1].Validate(); err != nil {
		t.Errorf("the column added: %v", err)
	}

	f, _ := parametersForm(paramsSpec{})
	name := formRow[*propsheet.TextRow](t, f, "New parameter")
	name.Edit("work_mem")
	if err := f.Validate(); err == nil || !strings.Contains(err.Error(), "the parameter work_mem is typed but not added") {
		t.Errorf("a typed parameter: %v", err)
	}
	for _, v := range []string{"  ", ""} {
		name.Edit(v)
		if err := f.Validate(); err != nil {
			t.Errorf("name %q: %v", v, err)
		}
	}
}
