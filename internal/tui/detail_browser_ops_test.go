package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
)

// The Details pane's Delete (P8.7a), driven as a user drives it: rows
// selected in the grid, the item taken off the cell menu, the confirmation
// answered, the statements read back. What these pin is that the batch acts
// on the selected rows and nothing else.

// paneTables is three tables in two schemas, owned by the connected role.
func paneTables() []nodeData {
	db := pgmotest.DefaultDatabase
	return []nodeData{
		{Type: NodeTable, DBName: db, Schema: "app", Name: "Alpha", Owner: "app"},
		{Type: NodeTable, DBName: db, Schema: "sales", Name: "beta", Owner: "app"},
		{Type: NodeTable, DBName: db, Schema: "sales", Name: "gamma", Owner: "app"},
	}
}

// newOpsPane is the Details pane showing objs as a folder's rows on sc.
func newOpsPane(a *App, sc *dbconn.ServerConn, objs []nodeData) *DetailBrowser {
	pane := a.newDetailBrowser()
	pane.SetBounds(0, 0, 80, 20)
	pane.currentNode = &explorerNode{label: "Tables", data: nodeData{Type: NodeTables, DBName: pgmotest.DefaultDatabase, conn: sc}}
	rows := slicex.Map(objs, func(n nodeData) []string { return []string{objectDataName(n)} })
	pane.showRows([]string{"Name"}, rows, objs)
	return pane
}

// selectPaneRows puts the cursor on first and extends the selection down to
// last with Shift+Down, as the keyboard does.
func selectPaneRows(pane *DetailBrowser, first, last int) {
	pane.grid.HandleKey(tcell.NewEventKey(tcell.KeyHome, "", tcell.ModNone))
	for range first {
		pane.grid.HandleKey(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone))
	}
	for range last - first {
		pane.grid.HandleKey(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModShift))
	}
}

// paneDelete is the pane's one menu contribution.
func paneDelete(t *testing.T, a *App, pane *DetailBrowser) (label string, enabled bool, note string, run func()) {
	t.Helper()
	items := a.detailMenuItems(pane)
	if len(items) != 1 {
		t.Fatalf("the pane contributed %v, want the one Delete", menuLabels(items))
	}
	it := items[0]
	return it.Label, it.Enabled == nil || it.Enabled(), it.Note, it.Action
}

// Two of three rows selected, both dropped with the box ticked, the third
// untouched; one confirmation names both.
func TestTheDetailPaneDeletesEverySelectedRow(t *testing.T) {
	a := newTestApp()
	sc, f := opFake(t)
	pane := newOpsPane(a, sc, paneTables())
	selectPaneRows(pane, 1, 2)
	label, on, _, run := paneDelete(t, a, pane)
	if label != "Delete 2 Tables..." || !on {
		t.Fatalf("item %q enabled %v", label, on)
	}
	run()
	if msg := a.confirmDialog().Message(); !strings.Contains(msg, "sales.beta, sales.gamma") || !strings.Contains(msg, "Each object: All of its data") {
		t.Errorf("confirmation %q", msg)
	}
	answerDelete(t, a, true)
	waitWrites(t, a, f, 2)
	if got, want := writes(f), []string{"DROP TABLE sales.beta CASCADE", "DROP TABLE sales.gamma CASCADE"}; !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
	if a.statusText != "Deleted 2 objects" {
		t.Errorf("status %q", a.statusText)
	}
}

// A CASCADE that already took a later selected object does not stop the batch
// there: the rest are still dropped. Without CASCADE, or for the first object,
// one that does not exist is a failure.
func TestADeleteGoesOnPastWhatItsCascadeTook(t *testing.T) {
	gone := func(code string) pgmotest.Responder {
		return pgmotest.Fail(&pgconn.PgError{Code: code, Message: "does not exist"})
	}
	for _, c := range []struct {
		name, missing, code string
		tick                bool
		status              string
		sent                int
	}{
		{"cascade", "sales.beta", "42P01", true, "Deleted 3 objects", 3},
		{"cascade, a column's code", "sales.beta", "42703", true, "Deleted 3 objects", 3},
		{"cascade, refused", "sales.beta", "42501", true, "Deleted 1 of 3 — sales.beta failed", 2},
		{"cascade, the first", `app."Alpha"`, "42P01", true, `Deleted 0 of 3 — app."Alpha" failed`, 1},
		{"no cascade", "sales.beta", "42P01", false, "Deleted 1 of 3 — sales.beta failed", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newTestApp()
			sc, f := opFake(t)
			f.OnExec("DROP TABLE "+c.missing, gone(c.code))
			pane := newOpsPane(a, sc, paneTables())
			selectPaneRows(pane, 0, 2)
			_, _, _, run := paneDelete(t, a, pane)
			run()
			answerDelete(t, a, c.tick)
			waitWrites(t, a, f, c.sent)
			if got := writes(f); len(got) != c.sent {
				t.Errorf("sent %q, want %d statements", got, c.sent)
			}
			if !strings.HasPrefix(a.statusText, c.status) {
				t.Errorf("status %q, want %q", a.statusText, c.status)
			}
		})
	}
}

// A role is deleted on its own: a selection holding one is withheld, naming
// the row to keep; one role alone is offered.
func TestTheDetailPaneWithholdsABatchOfRoles(t *testing.T) {
	a := newTestApp()
	sc, _ := opFake(t)
	roles := []nodeData{{Type: NodeLoginRole, Name: "alice"}, {Type: NodeLoginRole, Name: "bob"}}
	pane := newOpsPane(a, sc, roles)
	selectPaneRows(pane, 0, 1)
	label, on, note, _ := paneDelete(t, a, pane)
	if on || label != "Delete 2 Roles..." || note != "Role alice has to be deleted on its own — select just that row" {
		t.Errorf("batch of roles: %q enabled %v note %q", label, on, note)
	}
	selectPaneRows(pane, 1, 1)
	if label, on, _, _ := paneDelete(t, a, pane); !on || label != "Delete..." {
		t.Errorf("one role: %q enabled %v", label, on)
	}
	// The path itself refuses the batch too.
	a.confirmDeleteObjects(sc, roles, func() {})
	if a.confirmDialog().Visible() || !strings.Contains(a.statusText, "on its own") {
		t.Errorf("a batch of roles reached the confirmation (status %q)", a.statusText)
	}
}

// One row the role may not drop withholds the batch, the note naming it.
func TestTheDetailPaneWithholdsWhenOneRowIsRefused(t *testing.T) {
	a := newTestApp()
	sc := probedConn(t, pgmo.PostgreSQL18)
	objs := paneTables()
	objs[2].Owner, objs[2].SchemaOwner = "other", "other"
	pane := newOpsPane(a, sc, objs)
	selectPaneRows(pane, 0, 2)
	_, on, note, _ := paneDelete(t, a, pane)
	if on || note != "sales.gamma: needs ownership" {
		t.Errorf("enabled %v note %q", on, note)
	}
	objs[2].Owner, objs[2].System = "app", true
	pane = newOpsPane(a, sc, objs)
	selectPaneRows(pane, 0, 2)
	if _, on, note, _ := paneDelete(t, a, pane); on || note != "sales.gamma: a system object" {
		t.Errorf("system row: enabled %v note %q", on, note)
	}
}

// Rows that are not objects (a record's Property/Value rows, a folder's
// generic children), or a mapping installed for another node, offer nothing.
func TestTheDetailPaneOffersNothingWithoutObjects(t *testing.T) {
	a := newTestApp()
	sc, _ := opFake(t)
	pane := newOpsPane(a, sc, paneTables())
	// Another folder on the same connection: its rows are not these.
	pane.currentNode = &explorerNode{label: "Views", data: nodeData{Type: NodeViews, DBName: pgmotest.DefaultDatabase, conn: sc}}
	if items := a.detailMenuItems(pane); len(items) != 0 {
		t.Errorf("another node's rows offered %v", menuLabels(items))
	}
	pane = newOpsPane(a, sc, []nodeData{{Type: NodeSetting, Name: "work_mem"}})
	if items := a.detailMenuItems(pane); len(items) != 0 {
		t.Errorf("a setting row offered %v", menuLabels(items))
	}
}

// The label names what is selected: one, a count of one kind, a mixed count.
func TestTheDeleteLabelNamesWhatIsSelected(t *testing.T) {
	tbl, idx := nodeData{Type: NodeTable}, nodeData{Type: NodeIndex}
	for _, c := range []struct {
		objs []nodeData
		want string
	}{
		{[]nodeData{tbl}, "Delete..."},
		{[]nodeData{tbl, tbl}, "Delete 2 Tables..."},
		{[]nodeData{idx, idx, idx}, "Delete 3 Indexes..."},
		{[]nodeData{tbl, idx}, "Delete 2 Objects..."},
	} {
		if got := deleteItemLabel(c.objs); got != c.want {
			t.Errorf("%v: %q, want %q", c.objs, got, c.want)
		}
	}
}

// Every noun in the table pluralises correctly.
func TestEveryObjectOpNounPluralises(t *testing.T) {
	want := map[string]string{
		"Database": "Databases", "Role": "Roles", "Tablespace": "Tablespaces", "Schema": "Schemas",
		"Table": "Tables", "View": "Views", "Materialized View": "Materialized Views",
		"Foreign Table": "Foreign Tables", "Function": "Functions", "Procedure": "Procedures",
		"Aggregate": "Aggregates", "Sequence": "Sequences", "Type": "Types", "Domain": "Domains",
		"Statistics Object": "Statistics Objects", "Extension": "Extensions", "Event Trigger": "Event Triggers",
		"Foreign Data Wrapper": "Foreign Data Wrappers",
		"Foreign Server":       "Foreign Servers", "User Mapping": "User Mappings", "Column": "Columns", "Constraint": "Constraints",
		"Index": "Indexes", "Trigger": "Triggers", "Policy": "Policies", "Rule": "Rules",
	}
	for _, op := range objectOps {
		w, ok := want[op.noun]
		if !ok {
			t.Errorf("noun %q has no expected plural here", op.noun)
			continue
		}
		if got := pluralNoun(op.noun); got != w {
			t.Errorf("pluralNoun(%q) = %q, want %q", op.noun, got, w)
		}
	}
}
