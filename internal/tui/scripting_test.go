package tui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/scripting"
)

// Object Explorer's Script <Noun> as cascade (P10.2, gossms scripting.go):
// which nodes offer it, the verbs, the three destinations and what each
// does with the text.

// scriptDests is every verb's destination row, in order.
var scriptDests = []string{"New Query Editor Window", "File...", "Clipboard"}

func TestScriptMenuItemsPerNodeType(t *testing.T) {
	ddl := []string{"CREATE To", "DROP To", "DROP And CREATE To"}
	ddlAlter := []string{"CREATE To", "ALTER To", "DROP To", "DROP And CREATE To"}
	rows := []string{"SELECT To", "INSERT To", "UPDATE To", "DELETE To"}
	want := map[NodeType]struct {
		item  string
		verbs []string
	}{
		NodeDatabase:           {"Script Database as", ddl},
		NodeSchema:             {"Script Schema as", ddl},
		NodeTable:              {"Script Table as", slices.Concat(ddl, rows, []string{"VACUUM To", "ANALYZE To", "REINDEX To"})},
		NodeView:               {"Script View as", slices.Concat(ddlAlter, rows)},
		NodeMaterializedView:   {"Script Materialized View as", slices.Concat(ddl, []string{"SELECT To", "REFRESH To", "VACUUM To", "ANALYZE To", "REINDEX To"})},
		NodeForeignTable:       {"Script Foreign Table as", slices.Concat(ddl, rows)},
		NodeFunction:           {"Script Function as", slices.Concat(ddlAlter, []string{"SELECT To"})},
		NodeProcedure:          {"Script Procedure as", slices.Concat(ddlAlter, []string{"EXECUTE To"})},
		NodeAggregate:          {"Script Aggregate as", ddlAlter},
		NodeSequence:           {"Script Sequence as", ddl},
		NodeDataType:           {"Script Type as", ddl},
		NodeDomain:             {"Script Domain as", ddl},
		NodeExtension:          {"Script Extension as", ddl},
		NodeEventTrigger:       {"Script Event Trigger as", ddl},
		NodeForeignDataWrapper: {"Script Foreign Data Wrapper as", ddl},
		NodeForeignServer:      {"Script Foreign Server as", ddl},
		NodeUserMapping:        {"Script User Mapping as", ddl},
		NodeLoginRole:          {"Script Role as", ddl},
		NodeGroupRole:          {"Script Role as", ddl},
		NodeTablespace:         {"Script Tablespace as", ddl},
		NodeConstraint:         {"Script Constraint as", ddl},
		NodeIndex:              {"Script Index as", slices.Concat(ddl, []string{"REINDEX To", "CLUSTER To"})},
		NodeTrigger:            {"Script Trigger as", ddlAlter},
		NodePolicy:             {"Script Policy as", ddl},
		NodeRule:               {"Script Rule as", ddlAlter},
		NodeStatistic:          {"Script Statistics as", ddl},
	}
	a := newTestApp()
	for nt := range nodeTypeCount {
		n := &explorerNode{label: "x", data: nodeData{Type: nt, Schema: "app", Name: "x", Table: "t", Relation: NodeTable}}
		items := a.scriptMenuItems(n)
		w, ok := want[nt]
		if !ok {
			if len(items) != 0 {
				t.Errorf("%s offers %v, want none", nodeTypeName(nt), menuLabels(items))
			}
			continue
		}
		// A database's cascade is followed by Generate Scripts...
		// (generate_scripts_dialog_test.go).
		wantLen := 1
		if nt == NodeDatabase {
			wantLen = 2
		}
		if len(items) != wantLen || items[0].Label != w.item {
			t.Errorf("%s offers %v, want %q", nodeTypeName(nt), menuLabels(items), w.item)
			continue
		}
		if got := menuLabels(items[0].Sub); !slices.Equal(got, w.verbs) {
			t.Errorf("%s verbs = %v, want %v", nodeTypeName(nt), got, w.verbs)
		}
		// Every verb is a cascade of its own, never a leaf that fires without
		// the user saying where the script should go.
		for _, v := range items[0].Sub {
			if v.Action != nil {
				t.Errorf("%s: verb %q fires an action directly", nodeTypeName(nt), v.Label)
			}
			if got := menuLabels(v.Sub); !slices.Equal(got, scriptDests) {
				t.Errorf("%s: verb %q destinations = %v", nodeTypeName(nt), v.Label, got)
			}
		}
	}
}

// A system object is offered its SELECT or CALL template alone, or nothing;
// a system database is offered whole.
func TestScriptMenuItemsOnSystemObjects(t *testing.T) {
	a := newTestApp()
	for _, tt := range []struct {
		typ   NodeType
		verbs []string
	}{
		{NodeView, []string{"SELECT To"}},
		{NodeTable, []string{"SELECT To"}},
		{NodeFunction, []string{"SELECT To"}},
		{NodeDataType, nil},
		{NodeSchema, nil},
		{NodeLoginRole, nil},
		{NodeDatabase, []string{"CREATE To", "DROP To", "DROP And CREATE To"}},
	} {
		n := &explorerNode{data: nodeData{Type: tt.typ, Schema: "pg_catalog", Name: "x", System: true}}
		items := a.scriptMenuItems(n)
		var got []string
		if len(items) >= 1 {
			got = menuLabels(items[0].Sub)
		}
		if !slices.Equal(got, tt.verbs) {
			t.Errorf("system %s offers %v, want %v", nodeTypeName(tt.typ), got, tt.verbs)
		}
	}
}

// What pgmo refuses to script is withheld with the reason: an inherited part, a
// constraint's index, the call of a trigger function.
func TestScriptWithheldWherePgmoRefuses(t *testing.T) {
	a := newTestApp()
	items := a.scriptMenuItems(&explorerNode{data: nodeData{Type: NodeTrigger, Name: "tg", NoScript: inheritedScript}})
	if on, note := itemState(t, items, "Script Trigger as"); on || note != inheritedScript || len(items[0].Sub) > 0 {
		t.Errorf("enabled %v, note %q, %d verbs; want it withheld with a note", on, note, len(items[0].Sub))
	}
	verbs := a.scriptMenuItems(&explorerNode{data: nodeData{Type: NodeFunction, Name: "f", NoCall: "no"}})[0].Sub
	if on, note := itemState(t, verbs, "SELECT To"); on || note != "no" {
		t.Errorf("SELECT To: enabled %v, note %q; want it withheld", on, note)
	}
	if on, _ := itemState(t, verbs, "CREATE To"); !on {
		t.Error("CREATE To is withheld too")
	}
}

// The Script cascade sits below New and above Rename/Delete, as gossms has
// it, Refresh last but for Properties.
func TestScriptCascadeSitsAboveRenameInTheNodeMenu(t *testing.T) {
	a := newTestApp()
	sc, _ := opFake(t)
	labels := menuLabels(a.contextMenuItemsForNode(opNode(sc, NodeTable, "app", "orders")))
	script := slices.Index(labels, "Script Table as")
	rename := slices.Index(labels, "Rename...")
	refresh := slices.Index(labels, refreshMenuLabel)
	if script < 0 || rename < 0 || refresh < 0 {
		t.Fatalf("menu %v is missing one of Script/Rename/Refresh", labels)
	}
	if !(script < rename && rename < refresh) {
		t.Errorf("order = Script %d, Rename %d, Refresh %d in %v", script, rename, refresh, labels)
	}
}

// Overloads whose argument types differ only past where the name is cut.
func TestScriptFileNameTellsLongOverloadsApart(t *testing.T) {
	args := strings.Repeat("timestamp without time zone, ", 5)
	name := func(last string) string {
		return scriptFileName(nodeData{Type: NodeFunction, Schema: "app", Name: "f", Args: args + last})
	}
	if a, b := name("integer"), name("text"); a == b || !strings.HasSuffix(a, ".sql") {
		t.Errorf("proposed %q and %q", a, b)
	}
}

func TestScriptFileNameQualifiesBySchema(t *testing.T) {
	for _, tt := range []struct {
		n    nodeData
		want string
	}{
		{nodeData{Type: NodeTable, Schema: "app", Name: "orders"}, "app.orders.sql"},
		{nodeData{Type: NodeLoginRole, Name: "app_login"}, "app_login.sql"},
		{nodeData{Type: NodeIndex, Schema: "app", Table: "orders", Name: "orders_pkey"}, "app.orders.orders_pkey.sql"},
		// A statistics object is in its own schema, not under its table.
		{nodeData{Type: NodeStatistic, Schema: "st", Table: "orders", Name: "s1"}, "st.s1.sql"},
		{nodeData{Type: NodeTable, Schema: "app", Name: "a/b"}, "app.a_b.sql"},
		{nodeData{Type: NodeTable, Schema: "d:o", Name: "q*?"}, "d_o.q__.sql"},
		{nodeData{Type: NodeDatabase, Name: "CON"}, "_CON.sql"},
		{nodeData{Type: NodeFunction, Schema: "app", Name: "f", Args: `integer, "T/y"[]`}, "app.f(integer, _T_y_[]).sql"},
		{nodeData{Type: NodeFunction, Schema: "app", Name: "f"}, "app.f.sql"},
	} {
		if got := scriptFileName(tt.n); got != tt.want {
			t.Errorf("scriptFileName(%+v) = %q, want %q", tt.n, got, tt.want)
		}
	}
}

// What the generators are handed: a part names its relation, a routine its
// argument type OIDs, a database itself, a cluster-wide object no database.
func TestScriptTargetOfANode(t *testing.T) {
	idx := scriptTarget(nodeData{Type: NodeIndex, DBName: "app", Schema: "s", Table: "t", Name: "i"})
	if idx.DBName != "app" || idx.Schema != "s" || idx.TableName != "t" || idx.Name != "i" {
		t.Errorf("index target = %+v", idx)
	}
	fn := scriptTarget(nodeData{Type: NodeFunction, DBName: "app", Schema: "s", Name: "f", ArgTypes: []pgmo.OID{23, 25}})
	if !slices.Equal(fn.Args, []pgmo.OID{23, 25}) {
		t.Errorf("function target args = %v", fn.Args)
	}
	if d := scriptTarget(nodeData{Type: NodeDatabase, DBName: "app", Name: "app"}); d.DBName != "app" {
		t.Errorf("database target = %+v", d)
	}
	for _, typ := range []NodeType{NodeLoginRole, NodeGroupRole, NodeTablespace} {
		if r := scriptTarget(nodeData{Type: typ, DBName: "app", Name: "r"}); r.DBName != "" || r.Name != "r" {
			t.Errorf("%s target = %+v", nodeTypeName(typ), r)
		}
	}
}

// scriptDest is the destination labelled label of verb v on n.
func scriptDest(t *testing.T, a *App, sc *db.ServerConn, n nodeData, v scriptVerb, label string) func() {
	t.Helper()
	for _, d := range a.scriptDestinations(sc, n, v) {
		if d.Label == label {
			return d.Action
		}
	}
	t.Fatalf("no %q destination", label)
	return nil
}

// Each destination receives the generated text: a query window on the
// object's database (a database's own on the connection's), a file, the
// clipboard. A failed generation reaches the status line and no destination.
func TestScriptDestinations(t *testing.T) {
	const text = "DROP TABLE app.orders;\n"
	gen := scriptVerb{"DROP To", func(context.Context, *db.ServerConn, nodeData) (string, error) { return text, nil }}
	n := nodeData{Type: NodeTable, DBName: pgmotest.DefaultDatabase, Schema: "app", Name: "orders"}

	t.Run("Clipboard", func(t *testing.T) {
		got := make(chan string, 1)
		old := clipboardWriter
		clipboardWriter = func(s string) bool { got <- s; return true }
		defer func() { clipboardWriter = old }()
		a := newTestApp()
		sc, _ := opFake(t)
		scriptDest(t, a, sc, n, gen, "Clipboard")()
		var s string
		drainUntil(t, a, func() bool {
			select {
			case s = <-got:
				return true
			default:
				return false
			}
		}, "the clipboard write")
		if s != text {
			t.Errorf("clipboard = %q, want %q", s, text)
		}
	})

	t.Run("File", func(t *testing.T) {
		a := newTestApp()
		sc, _ := opFake(t)
		scriptDest(t, a, sc, n, gen, "File...")()
		drainUntil(t, a, a.fileDialog().Visible, "the save prompt")
		path := filepath.Join(t.TempDir(), "drop.sql")
		a.fileDialog().OnChoose(path)
		if b, err := os.ReadFile(path); err != nil || string(b) != text {
			t.Errorf("file = %q, %v; want %q", b, err, text)
		}
	})

	t.Run("New Query Editor Window", func(t *testing.T) {
		a := newTestApp()
		sc, _ := opFake(t)
		scriptDest(t, a, sc, n, gen, "New Query Editor Window")()
		drainUntil(t, a, func() bool { return a.activeQueryPanel() != nil }, "the query window")
		if got := a.activeQueryPanel().editor.Text(); got != text {
			t.Errorf("window text = %q, want %q", got, text)
		}
	})

	t.Run("error", func(t *testing.T) {
		a := newTestApp()
		sc, _ := opFake(t)
		fail := scriptVerb{"DROP To", func(context.Context, *db.ServerConn, nodeData) (string, error) {
			return "", pgmo.ErrNotFound
		}}
		scriptDest(t, a, sc, n, fail, "File...")()
		drainUntil(t, a, func() bool { return strings.HasPrefix(a.statusText, "Script error:") }, "the error")
		if a.fileDialog().Visible() {
			t.Error("a failed script prompted for a file")
		}
	})
}

// A real generator through the fake: Script Schema as CREATE reads the
// schema in the node's database and writes no USE.
func TestScriptSchemaCreateThroughPgmo(t *testing.T) {
	sc, f := opFake(t)
	f.On("FROM pg_catalog.pg_namespace n", rowsOf(schemaTypes, schemaRow("app")))
	n := nodeData{Type: NodeSchema, DBName: pgmotest.DefaultDatabase, Name: "app"}
	text, err := scriptVerbFor(scripting.Schema, scripting.Create).gen(t.Context(), sc, n)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `CREATE SCHEMA app`) || strings.Contains(text, "USE ") || strings.Contains(text, `\connect`) {
		t.Errorf("script:\n%s", text)
	}
}
