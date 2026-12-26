package tui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls/editor"
)

func TestEntraCompletionIdentityNeverFallsBackToProfileCoordinates(t *testing.T) {
	opts := config.Connection{Host: "fixture.postgres.database.azure.com", User: "fixture-user"}
	ordinary := &db.ServerConn{Opts: opts}
	if got := completionKey(ordinary, "postgres"); got != opts.IdentityKey()+"\x00postgres" {
		t.Fatal("ordinary completion key changed")
	}
	opts.AuthMethod = config.AuthEntraMFA
	first, next := &db.ServerConn{Opts: opts}, &db.ServerConn{Opts: opts}
	if completionKey(first, "postgres") == completionKey(ordinary, "postgres") ||
		completionKey(first, "postgres") == completionKey(next, "postgres") {
		t.Fatal("missing Entra owner shared another identity's inventory")
	}
	a := newTestApp()
	inv := a.completionInventoryFor(first, "postgres", time.Time{}, nil)
	if inv.err == nil || len(a.completion) != 0 {
		t.Fatal("inactive Entra completion started a catalog read")
	}
}

func TestEntraPurgeUsesWorkspaceKeyAndAbandonsPendingLoads(t *testing.T) {
	a := newTestApp()
	root := &db.ServerConn{Opts: config.Connection{AuthMethod: config.AuthEntraMFA}}
	lastReader, ordinary := &db.ServerConn{}, &db.ServerConn{Opts: config.Connection{Host: "ordinary"}}
	inv := &completionInventory{sc: lastReader, loading: true}
	ctx, seq := inv.load.Begin(context.Background())
	key, otherKey := completionKey(root, "postgres"), completionKey(ordinary, "postgres")
	other := &completionInventory{sc: ordinary}
	a.completion = map[string]*completionInventory{key: inv, otherKey: other}
	a.purgeCompletion(root)
	if ctx.Err() == nil || inv.load.Done(seq) || a.completion[key] != nil || a.completion[otherKey] != other {
		t.Fatal("workspace purge depended on its last reader or accepted a late load")
	}
	a.reloadCompletion(root, "postgres")
	if len(a.completion) != 1 {
		t.Fatal("inactive root restarted a completion load")
	}
	data := nodeData{Type: NodeTable, DBName: "postgres"}
	rootFilter, otherFilter := newFilterKey(root, data), newFilterKey(ordinary, data)
	a.savedFilters = map[filterKey]*nodeFilter{rootFilter: nameFilter("root"), otherFilter: nameFilter("ordinary")}
	a.forgetEntraFilters(root)
	if len(a.savedFilters) != 1 || a.savedFilters[otherFilter] == nil {
		t.Fatal("workspace cleanup retained its filters or removed ordinary filters")
	}
	a.rememberFilter(root, data, nameFilter("late"))
	if len(a.savedFilters) != 1 {
		t.Fatal("late callback restored an inactive workspace filter")
	}
}

// testCatalog is a small database: public and app on the path in that
// order, a shadowed name, a schema off the path, a mixed-case name, a
// set-returning function with OUT columns, a scalar function, a domain.
func testInventory() *completionInventory {
	inv := &completionInventory{}
	cols := func(spec ...string) []pgmo.CatalogColumn {
		var out []pgmo.CatalogColumn
		for _, s := range spec {
			name, typ, _ := strings.Cut(s, " ")
			out = append(out, pgmo.CatalogColumn{Name: name, Type: typ, NotNull: name == "id"})
		}
		return out
	}
	inv.apply(&pgmo.Catalog{
		SearchPath: []string{"pg_catalog", "public", "app"},
		Schemas:    []string{"app", "information_schema", "pg_catalog", "public", "sales"},
		Relations: []pgmo.CatalogRelation{
			{Schema: "app", Name: "orders", Kind: "table", Columns: cols("id integer", "app_only text")},
			{Schema: "app", Name: "items", Kind: "table", Columns: cols("id integer", "order_id integer", "sku text")},
			{Schema: "public", Name: "orders", Kind: "table", Columns: cols("id integer", "customer text", "total numeric")},
			{Schema: "public", Name: "Order Lines", Kind: "view", Columns: cols("line integer")},
			{Schema: "sales", Name: "leads", Kind: "table", Columns: cols("id integer", "Source text")},
			{Schema: "pg_catalog", Name: "pg_class", Kind: "table", Columns: cols("oid oid", "relname name")},
			{Schema: "information_schema", Name: "tables", Kind: "view", Columns: cols("table_name name")},
		},
		Sequences: []pgmo.ObjectName{{Schema: "public", Name: "orders_id_seq"}},
		Routines: []pgmo.CatalogRoutine{
			{Schema: "pg_catalog", Name: "count", Kind: "aggregate", Returns: "bigint"},
			{Schema: "pg_catalog", Name: "now", Kind: "function", Returns: "timestamp with time zone"},
			{Schema: "pg_catalog", Name: "current_user", Kind: "function", Returns: "name"},
			{Schema: "pg_catalog", Name: "left", Kind: "function", Returns: "text"},
			{Schema: "pg_catalog", Name: "array_agg_transfn", Kind: "function", Returns: "internal"},
			{Schema: "public", Name: "order_totals", Kind: "function", Returns: "record", ReturnsSet: true,
				Columns: []pgmo.CatalogColumn{{Name: "order_id", Type: "integer"}, {Name: "amount", Type: "numeric"}}},
			{Schema: "public", Name: "do_it", Kind: "procedure"},
		},
		Types: []pgmo.CatalogType{{Schema: "pg_catalog", Name: "int4"}, {Schema: "public", Name: "money_amount", Domain: true}},
	})
	return inv
}

// complete runs the provider's lexical and candidate phases on text with
// the cursor at '|' (lines split at '\n'), returning each row as
// "label|detail" and the replaced span's start column.
func complete(t *testing.T, text string) ([]editor.CompletionItem, int) {
	t.Helper()
	return completeIn(t, testInventory(), text)
}

// completeIn is complete against inv.
func completeIn(t *testing.T, inv *completionInventory, text string) ([]editor.CompletionItem, int) {
	t.Helper()
	i := strings.IndexByte(text, '|')
	before := text[:i]
	row := strings.Count(before, "\n")
	col := len([]rune(before[strings.LastIndexByte(before, '\n')+1:]))
	var lines [][]rune
	for l := range strings.SplitSeq(before+text[i+1:], "\n") {
		lines = append(lines, []rune(l))
	}
	c := &sqlCompletion{app: newTestApp()}
	req := editor.CompletionRequest{Lines: lines, Row: row, Col: col}
	pos, ok := c.positionAt(req)
	if !ok {
		return nil, -1
	}
	items := finishItems(c.candidates(pos, inv), pos)
	return items, pos.cur.ReplaceFrom - len([]rune(before[:strings.LastIndexByte(before, '\n')+1]))
}

func itemRows(items []editor.CompletionItem) []string {
	return slicex.Map(items, func(it editor.CompletionItem) string { return it.Label + "|" + it.Detail })
}

func hasLabel(items []editor.CompletionItem, label string) (editor.CompletionItem, bool) {
	i := slices.IndexFunc(items, func(it editor.CompletionItem) bool { return it.Label == label })
	if i < 0 {
		return editor.CompletionItem{}, false
	}
	return items[i], true
}

// A bare name resolves through the search_path: public.orders hides
// app.orders, which is offered schema-qualified; a schema off the path is
// reached only qualified; information_schema only after its name.
func TestCompletionRelationsFollowSearchPath(t *testing.T) {
	items, from := complete(t, "SELECT * FROM or|")
	if from != 14 {
		t.Errorf("replace from %d, want 14", from)
	}
	got := itemRows(items)
	for _, want := range []string{"orders|table", "app.orders|table", "Order Lines|view"} {
		if !slices.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
	if it, _ := hasLabel(items, "app.orders"); it.Text != "app.orders" {
		t.Errorf("app.orders inserts %q", it.Text)
	}
	if it, _ := hasLabel(items, "Order Lines"); it.Text != `"Order Lines"` {
		t.Errorf("Order Lines inserts %q", it.Text)
	}
	if slices.Index(got, "orders|table") > slices.Index(got, "app.orders|table") {
		t.Errorf("%q: the qualified app.orders sorts ahead of the visible orders", got)
	}
	items, _ = complete(t, "SELECT * FROM |")
	if _, ok := hasLabel(items, "sales.leads"); !ok {
		t.Errorf("sales.leads not offered qualified: %q", itemRows(items))
	}
	if _, ok := hasLabel(items, "tables"); ok {
		t.Errorf("information_schema.tables offered bare")
	}
	items, _ = complete(t, "SELECT * FROM information_schema.|")
	if got := itemRows(items); !slices.Equal(got, []string{"tables|view"}) {
		t.Errorf("information_schema. = %q", got)
	}
}

func TestCompletionColumns(t *testing.T) {
	// Every reference's columns, each detail naming its reference.
	items, _ := complete(t, "SELECT | FROM orders o JOIN app.items i ON i.order_id = o.id")
	got := itemRows(items)
	for _, want := range []string{"customer|o: text", "sku|i: text", "id|o: integer, not null", "o|reference", "i|reference"} {
		if !slices.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
	if slices.Contains(got, "app_only|o: text") {
		t.Errorf("orders resolved to app.orders, not public.orders")
	}
	// After an alias's dot, only its columns.
	items, _ = complete(t, "SELECT i.| FROM orders o JOIN app.items i ON true")
	if got := itemRows(items); !slices.Equal(got, []string{"id|integer, not null", "order_id|integer", "sku|text"}) {
		t.Errorf("i. = %q", got)
	}
	// schema.table. names a FROM item by its relation.
	items, _ = complete(t, "SELECT app.items.s| FROM app.items")
	if got := itemRows(items); !slices.Equal(got, []string{"sku|text"}) {
		t.Errorf("app.items.s = %q", got)
	}
	// A CTE hides a table; its column list renames the body's.
	items, _ = complete(t, "WITH orders(a, b) AS (SELECT id, customer FROM public.orders) SELECT | FROM orders")
	if got := itemRows(items); !slices.Contains(got, "a|integer") || !slices.Contains(got, "b|text") || slices.Contains(got, "total|numeric") {
		t.Errorf("CTE columns = %q", got)
	}
	// A derived table's select list, star expanded.
	items, _ = complete(t, "SELECT d.| FROM (SELECT o.*, 1 AS one FROM orders o) d")
	if got := itemRows(items); !slices.Equal(got, []string{"customer|text", "id|integer, not null", "one|column", "total|numeric"}) {
		t.Errorf("derived d. = %q", got)
	}
	// A set-returning function's OUT columns, renamed by an alias list.
	items, _ = complete(t, "SELECT t.| FROM order_totals() AS t(oid)")
	if got := itemRows(items); !slices.Equal(got, []string{"amount|numeric", "oid|integer"}) {
		t.Errorf("function t. = %q", got)
	}
	// A correlated subquery reaches its parent's alias.
	items, _ = complete(t, "SELECT * FROM orders o WHERE EXISTS (SELECT 1 FROM app.items i WHERE i.order_id = o.|)")
	if got := itemRows(items); !slices.Contains(got, "customer|text") {
		t.Errorf("correlated o. = %q", got)
	}
	// So does a LATERAL query to the items before it, and a derived table in
	// a correlated subquery to the query around that; the alias is offered too.
	for _, q := range []string{
		"SELECT * FROM orders outr, LATERAL (SELECT % FROM app.items i) s",
		"SELECT (SELECT z FROM (SELECT % AS z) s) FROM orders outr",
		"SELECT * FROM orders outr WHERE EXISTS (SELECT 1 FROM app.items i WHERE %)",
	} {
		items, _ = complete(t, strings.Replace(q, "%", "outr.|", 1))
		if got := itemRows(items); !slices.Contains(got, "customer|text") {
			t.Errorf("%s: outr. = %q", q, got)
		}
		items, _ = complete(t, strings.Replace(q, "%", "ou|", 1))
		if _, ok := hasLabel(items, "outr"); !ok {
			t.Errorf("%s: ou = %q", q, itemRows(items))
		}
	}
	items, _ = complete(t, "SELECT * FROM orders outr, (SELECT ou|) s")
	if _, ok := hasLabel(items, "outr"); ok {
		t.Error("a derived table without LATERAL was offered its sibling")
	}
	// An expression anywhere: a VALUES row's functions and DEFAULT, a window's
	// columns, what a MERGE inserts from its source.
	for _, c := range []struct{ text, want string }{
		{"INSERT INTO app.items VALUES (no|)", "now"},
		{"INSERT INTO app.items VALUES (1, def|)", "DEFAULT"},
		{"SELECT count(*) OVER w FROM orders WINDOW w AS (ORDER BY cu|)", "customer"},
		{"MERGE INTO app.items i USING orders o ON true WHEN NOT MATCHED THEN INSERT (id) VALUES (cu|)", "customer"},
		{"MERGE INTO app.items i USING orders o ON true WHEN NOT MATCHED THEN INSERT (|", "all columns"},
	} {
		items, _ = complete(t, c.text)
		if _, ok := hasLabel(items, c.want); !ok {
			t.Errorf("%s: %q, want %s", c.text, itemRows(items), c.want)
		}
	}
	items, _ = complete(t, "MERGE INTO app.items i USING orders o ON true WHEN NOT MATCHED THEN INSERT (id) VALUES (sk|)")
	if _, ok := hasLabel(items, "sku"); ok {
		t.Error("a MERGE's INSERT was offered its target's column as a value")
	}
	// An INSERT's column list: the target's columns only, all of them first.
	items, _ = complete(t, "INSERT INTO app.items (|) SELECT * FROM orders")
	if got := itemRows(items); !slices.Equal(got, []string{"all columns|3 columns", "id|integer, not null", "order_id|integer", "sku|text"}) {
		t.Errorf("insert columns = %q", got)
	}
	// A mixed-case column inserts quoted.
	items, _ = complete(t, "SELECT so| FROM sales.leads")
	if it, ok := hasLabel(items, "Source"); !ok || it.Text != `"Source"` {
		t.Errorf("Source = %+v", it)
	}
}

// A relation of the statement is offered only where the server reads it.
func TestCompletionColumnsByPosition(t *testing.T) {
	itemCols := []string{"id|integer, not null", "order_id|integer", "sku|text"}
	const upsert = "INSERT INTO app.items (id) VALUES (1) ON CONFLICT (id) DO UPDATE "
	for _, c := range []struct {
		text string
		want []string
	}{
		{"INSERT INTO app.items (id, |", itemCols},
		{"INSERT INTO app.items (id) SELECT | FROM sales.leads", []string{"id|integer, not null", "Source|text", "leads|reference"}},
		{"INSERT INTO app.items (id) SELECT items.| FROM sales.leads", nil},
		{"INSERT INTO app.items (id) VALUES (1) ON CONFLICT (|", append(itemCols[:3:3], "items|reference")},
		{upsert + "SET |", itemCols},
		{upsert + "SET sku = excluded.s|", []string{"sku|text"}},
		{upsert + "SET sku = 'a' RETURNING excluded.|", nil},
		{"SELECT * FROM order_totals(|", nil},
		{"SELECT * FROM app.items, order_totals(|", append(itemCols[:3:3], "items|reference")},
		{"SELECT * FROM orders o JOIN app.items i USING (|", []string{"id|integer, not null"}},
		{"SELECT * FROM orders o JOIN app.items i USING (sk|", nil},
		{"SELECT * FROM (SELECT 1 AS id) x JOIN orders o ON true JOIN app.items i USING (|", []string{"id|column"}},
	} {
		items, _ := complete(t, c.text)
		if got := itemRows(items); !slices.Equal(got, c.want) {
			t.Errorf("%s:\n got %q\nwant %q", c.text, got, c.want)
		}
	}
	// An argument is an expression: functions, no relations.
	items, _ := complete(t, "SELECT * FROM order_totals(no|")
	if got := itemRows(items); !slices.Contains(got, "now|timestamp with time zone") {
		t.Errorf("argument = %q", got)
	}
	// RETURNING * is the target's row alone.
	items, _ = complete(t, "WITH w AS ("+upsert+"SET sku = 'a' RETURNING *) SELECT w.| FROM w")
	if got := itemRows(items); !slices.Equal(got, itemCols) {
		t.Errorf("upsert's RETURNING * = %q", got)
	}
}

func TestCompletionRoutinesAndTypes(t *testing.T) {
	items, _ := complete(t, "SELECT co| FROM orders")
	it, ok := hasLabel(items, "count")
	if !ok || it.Text != "count()" || it.CursorOffset != -1 {
		t.Errorf("count = %+v in %q", it, itemRows(items))
	}
	items, _ = complete(t, "SELECT no|() FROM orders")
	if it, _ := hasLabel(items, "now"); it.Text != "now" {
		t.Errorf("before '(': now inserts %q", it.Text)
	}
	// Keyword-named built-ins are written bare; the value functions take no
	// parentheses; machinery returning internal is not offered.
	items, _ = complete(t, "SELECT cur| FROM orders")
	if it, ok := hasLabel(items, "current_user"); !ok || it.Text != "current_user" || it.CursorOffset != 0 {
		t.Errorf("current_user = %+v", it)
	}
	items, _ = complete(t, "SELECT lef| FROM orders")
	if it, ok := hasLabel(items, "left"); !ok || it.Text != "left()" {
		t.Errorf("left = %+v", it)
	}
	items, _ = complete(t, "SELECT array_agg_t| FROM orders")
	if _, ok := hasLabel(items, "array_agg_transfn"); ok {
		t.Errorf("a function returning internal offered")
	}
	items, _ = complete(t, "SELECT d| FROM orders")
	if _, ok := hasLabel(items, "do_it"); ok {
		t.Errorf("a procedure offered in an expression")
	}
	items, _ = complete(t, "SELECT * FROM ord|")
	if it, ok := hasLabel(items, "order_totals"); !ok || it.Text != "order_totals()" {
		t.Errorf("FROM ord: a set-returning function = %+v in %q", it, itemRows(items))
	}
	items, _ = complete(t, "SELECT * FROM no|")
	if _, ok := hasLabel(items, "now"); ok {
		t.Errorf("FROM no: a scalar function offered as a source")
	}
	items, _ = complete(t, "SELECT x::mon|")
	if got := itemRows(items); !slices.Equal(got, []string{"money_amount|domain"}) {
		t.Errorf("::mon = %q", got)
	}
	items, _ = complete(t, "SELECT x::int|")
	if got := itemRows(items); !slices.Contains(got, "int4|type") || !slices.Contains(got, "integer|type") || !slices.Contains(got, "interval|type") {
		t.Errorf("::int = %q", got)
	}
}

func TestCompletionKeywords(t *testing.T) {
	items, _ := complete(t, "sel|")
	if got := itemRows(items); !slices.Equal(got, []string{"SELECT|keyword"}) || !items[0].AppendSpace {
		t.Errorf("statement start = %q", got)
	}
	items, _ = complete(t, "SELECT * FROM orders o |")
	if got := itemRows(items); !slices.Contains(got, "WHERE|keyword") || !slices.Contains(got, "LEFT JOIN|keyword") {
		t.Errorf("after a reference = %q", got)
	}
	items, _ = complete(t, "SELECT * FROM orders o wh|")
	if got := itemRows(items); !slices.Equal(got, []string{"WHERE|keyword"}) || items[0].Soft {
		t.Errorf("after a reference, typed: %q (soft %v)", got, items[0].Soft)
	}
	// Enter commits a started keyword at an alias position; with nothing
	// typed it is a line break (gossms d6a56a3).
	items, _ = complete(t, "SELECT * FROM orders wh|")
	if got := itemRows(items); !slices.Contains(got, "WHERE|keyword") {
		t.Errorf("alias position, typed: %q", got)
	} else if it, _ := hasLabel(items, "WHERE"); it.Soft {
		t.Errorf("alias position: WHERE is Soft")
	}
	items, _ = complete(t, "SELECT * FROM orders o |")
	if it, ok := hasLabel(items, "WHERE"); !ok || !it.Soft {
		t.Errorf("nothing typed: WHERE = %+v", it)
	}
	items, _ = complete(t, "DROP TABLE orders |")
	if len(items) != 0 {
		t.Errorf("after a DDL target: %q", itemRows(items))
	}
	items, _ = complete(t, "SELECT * FROM orders WHERE customer is|")
	if got := itemRows(items); !slices.Contains(got, "IS NULL|keyword") {
		t.Errorf("expression keywords = %q", got)
	}
	// PostgreSQL folds keywords in ASCII only: "ı" (dotless i) and "ſ" (long
	// s) start identifiers, though strings.ToUpper makes them I and S.
	for _, text := range []string{"ſel|", "SELECT * FROM orders WHERE customer ı|"} {
		items, _ = complete(t, text)
		for _, row := range itemRows(items) {
			if strings.HasSuffix(row, "|keyword") {
				t.Errorf("%s offers %s", text, row)
			}
		}
	}
}

func TestCompletionNothingHere(t *testing.T) {
	for _, text := range []string{
		"SELECT 'or|' FROM orders",
		"SELECT * FROM orders -- or|",
		"SELECT * FROM ord|ers",
		"SELECT $$ or| $$",
	} {
		if items, _ := complete(t, text); len(items) != 0 {
			t.Errorf("%s: %q", text, itemRows(items))
		}
	}
}

// Inside an unterminated quote the span starts at the '"' and, when the
// quote closes further on, covers through it.
func TestCompletionQuotedName(t *testing.T) {
	items, from := complete(t, `SELECT * FROM "Ord|`)
	if from != 14 {
		t.Errorf("replace from %d, want 14", from)
	}
	if it, ok := hasLabel(items, "Order Lines"); !ok || it.Text != `"Order Lines"` {
		t.Errorf("Order Lines = %+v in %q", it, itemRows(items))
	}
	items, _ = complete(t, `SELECT * FROM "Ord|er Lines" x`)
	if it, ok := hasLabel(items, "Order Lines"); !ok || it.ReplaceAfter != 9 || it.Soft {
		t.Errorf("closed quote: %+v", it)
	}
}

// A name typed in full is Soft: Enter breaks the line rather than commit a
// no-op.
func TestCompletionExactMatchIsSoft(t *testing.T) {
	items, _ := complete(t, "SELECT * FROM orders o WHERE o.customer|")
	if it, ok := hasLabel(items, "customer"); !ok || !it.Soft {
		t.Errorf("customer = %+v", it)
	}
	// Off the path, a bare name typed in full is still Soft though the
	// candidate inserts it qualified (gossms fa9d965).
	items, _ = complete(t, "SELECT * FROM leads|")
	if it, ok := hasLabel(items, "sales.leads"); !ok || it.Text != "sales.leads" || !it.Soft {
		t.Errorf("leads = %+v", it)
	}
	items, _ = complete(t, "SELECT * FROM lead|")
	if it, ok := hasLabel(items, "sales.leads"); !ok || it.Soft {
		t.Errorf("lead = %+v", it)
	}
}

// The search_path from the catalog is current_schemas: pg_catalog first
// here, so pg_class is offered bare, as the server resolves it.
func TestCompletionSystemRelationsOnThePath(t *testing.T) {
	items, _ := complete(t, "SELECT * FROM pg_cl|")
	if got := itemRows(items); !slices.Equal(got, []string{"pg_class|table"}) {
		t.Errorf("pg_cl = %q", got)
	}
}

// Typing a built-in's name keeps it first, so Tab inserts its call: a user
// function of the same name is hidden by pg_catalog's, one starting with it
// sorts after (gossms 16f8cec, whose schema-qualified functions could not).
func TestCompletionBuiltinStaysAheadOfUserFunctions(t *testing.T) {
	inv := &completionInventory{}
	inv.apply(&pgmo.Catalog{
		SearchPath: []string{"pg_catalog", "public"},
		Schemas:    []string{"pg_catalog", "public"},
		Routines: []pgmo.CatalogRoutine{
			{Schema: "public", Name: "SUM_all", Kind: "function", Returns: "integer"},
			{Schema: "public", Name: "sum", Kind: "function", Returns: "text"},
			{Schema: "public", Name: "checksum", Kind: "function", Returns: "text"},
			{Schema: "pg_catalog", Name: "sum", Kind: "aggregate", Returns: "bigint"},
		},
	})
	c := &sqlCompletion{app: newTestApp()}
	for _, tc := range []struct{ typed, rest, want string }{{"sum", "", "sum()"}, {"SU", "", "sum()"}, {"su", "(x)", "sum"}} {
		pos, ok := c.positionAt(editor.CompletionRequest{Lines: [][]rune{[]rune("SELECT " + tc.typed + tc.rest)}, Col: len("SELECT " + tc.typed)})
		if !ok {
			t.Fatalf("%q: nothing completes", tc.typed)
		}
		items := c.candidates(pos, inv)
		if got := itemRows(items); !slices.Equal(got, []string{"sum|aggregate", "SUM_all|integer", "checksum|text"}) || items[0].Text != tc.want {
			t.Errorf("%q: %q, first inserts %q; want sum first, inserting %q", tc.typed, got, items[0].Text, tc.want)
		}
	}
}

// completionEditor is an editor holding text, the cursor at '|', completing
// from testInventory.
func completionEditor(t *testing.T, text string) *editor.Editor {
	t.Helper()
	before, after, _ := strings.Cut(text, "|")
	a, _ := newStatusTestApp(t, 180, 40)
	qp := NewQueryPanel(a, "Query")
	c := &sqlCompletion{app: a}
	qp.editor.SetCompletionProvider(func(req editor.CompletionRequest) ([]editor.CompletionItem, int) {
		pos, ok := c.positionAt(req)
		if !ok {
			return nil, req.Col
		}
		return finishItems(c.candidates(pos, testInventory()), pos), pos.cur.ReplaceFrom - strings.LastIndexByte(before, '\n') - 1
	})
	qp.editor.SetText(before + after)
	row, col := strings.Count(before, "\n"), len(before)-strings.LastIndexByte(before, '\n')-1
	qp.editor.SelectRange(row, col, row, col)
	qp.editor.ClearSelection()
	return qp.editor
}

// A typed '"' is kept: the committed name is quoted even when it needs no
// quotes. Without one, only a name that needs quotes gets them (gossms 61ed123).
func TestCompletionKeepsTypedQuote(t *testing.T) {
	for _, tt := range []struct{ sql, want string }{
		{`SELECT * FROM "orders|`, `SELECT * FROM "orders"|`},
		{`SELECT * FROM "orders|"`, `SELECT * FROM "orders"|`},
		{`SELECT * FROM "orders|"`, `SELECT * FROM "orders"|`},
		{`SELECT * FROM "lea|`, `SELECT * FROM "sales"."leads"|`},
		{`SELECT * FROM "lea|"`, `SELECT * FROM "sales"."leads"|`},
		{`SELECT * FROM sales."lea|`, `SELECT * FROM sales."leads"|`},
		{`SELECT * FROM sales."leads|" l`, `SELECT * FROM sales."leads"| l`},
		{`SELECT * FROM "sales".lea|`, `SELECT * FROM "sales".leads|`},
		{`SELECT * FROM "sal|`, `SELECT * FROM "sales"|`},
		{`SELECT "cust|" FROM orders`, `SELECT "customer"| FROM orders`},
		{`SELECT o."cust|" FROM orders o`, `SELECT o."customer"| FROM orders o`},
		{`SELECT "cou|`, `SELECT "count"(|)`},
		{`SELECT "cou|"(*) FROM orders`, `SELECT "count"|(*) FROM orders`},
		// Quoted, a value function takes parentheses and a grammar type is none.
		{`SELECT "current_u|`, `SELECT "current_user"(|)`},
		{`SELECT x::"int|`, `SELECT x::"int4"|`},
		// No keyword inside quotes.
		{`"sel|`, `"sel|`},
		{`SELECT * FROM orders "wh|`, `SELECT * FROM orders "wh|`},
		// The next '"' opens another name: it does not close this one.
		{`SELECT "cust| FROM "orders"`, `SELECT "customer"| FROM "orders"`},
		{"SELECT * FROM \"orders|\nWHERE \"id\" = 1", "SELECT * FROM \"orders\"|\nWHERE \"id\" = 1"},
		{"SELECT * FROM \"orders|\nJOIN x ON \" y\" = 1", "SELECT * FROM \"orders\"|\nJOIN x ON \" y\" = 1"},
		{`SELECT * FROM orders|`, `SELECT * FROM orders|`},
		{`SELECT * FROM lea|`, `SELECT * FROM sales.leads|`},
		{`SELECT * FROM lin|`, `SELECT * FROM "Order Lines"|`},
	} {
		t.Run(tt.sql, func(t *testing.T) {
			ed := completionEditor(t, tt.sql)
			ed.HandleKey(tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModCtrl))
			if ed.OverlayActive() { // a single match commits at once
				ed.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
			}
			before, after, _ := strings.Cut(tt.want, "|")
			wantRow, wantCol := strings.Count(before, "\n"), len(before)-strings.LastIndexByte(before, '\n')-1
			if row, col := ed.CursorPos(); ed.Text() != before+after || row != wantRow || col != wantCol {
				t.Fatalf("completion = %q at %d:%d, want %q", ed.Text(), row, col, tt.want)
			}
		})
	}
}

// Typed key by key (no Ctrl+Space), Enter before an existing '"' commits
// rather than splitting the name with a newline.
func TestCompletionEnterInsideClosedQuoteCommits(t *testing.T) {
	ed := completionEditor(t, `SELECT * FROM sales."|"`)
	for _, r := range "leads" {
		ed.HandleKey(tcell.NewEventKey(tcell.KeyRune, string(r), tcell.ModNone))
	}
	ed.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if got, want := ed.Text(), `SELECT * FROM sales."leads"`; got != want {
		t.Fatalf("Text() = %q, want %q", got, want)
	}
}

// "integer" names no type (checked on pg15 and pg18): the grammar's spellings
// are offered bare only, the catalog's names in quotes too.
func TestCompletionQuotedTypeIsACatalogName(t *testing.T) {
	items, _ := complete(t, `SELECT x::"int|`)
	if got := itemRows(items); !slices.Equal(got, []string{"int4|type"}) || items[0].Text != `"int4"` {
		t.Errorf(`::"int = %+v`, items)
	}
}
