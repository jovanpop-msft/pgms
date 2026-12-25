package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/controls/editor"
)

// expandInventory is testInventory with a table of every kind of column, one
// of generated columns only, and functions whose columns a call decides.
func expandInventory() *completionInventory {
	inv := testInventory()
	cat := *inv.catalog
	kinds := []pgmo.CatalogColumn{
		{Name: "i", Type: "integer", Identity: pgmo.IdentityAlways}, {Name: "d", Type: "integer", Identity: pgmo.IdentityByDefault},
		{Name: "Full Name", Type: "text"}, {Name: "s", Type: "integer", Generated: pgmo.GeneratedStored},
		{Name: "v", Type: "integer", Generated: pgmo.GeneratedVirtual}, {Name: "order", Type: "integer"}}
	cat.Relations = append(slices.Clone(cat.Relations),
		pgmo.CatalogRelation{Schema: "public", Name: "kinds", Kind: "partitioned table", Columns: kinds},
		pgmo.CatalogRelation{Schema: "public", Name: "filled", Kind: "table", Columns: kinds[:2]})
	fn := func(name, returns string, cols ...string) pgmo.CatalogRoutine {
		r := pgmo.CatalogRoutine{Schema: "public", Name: name, Kind: "function", Returns: returns, ReturnsSet: true}
		for _, c := range cols {
			r.Columns = append(r.Columns, pgmo.CatalogColumn{Name: c, Type: "integer"})
		}
		return r
	}
	cat.Routines = append(slices.Clone(cat.Routines), fn("series", "integer"), fn("series", "bigint"), fn("rec", "record"),
		fn("poly", "anyelement"), fn("two", "record", "a"), fn("two", "record", "b"))
	inv.apply(&cat)
	return inv
}

func TestCompletionExpandsStar(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"SELECT *| FROM orders", "id, customer, total"},
		{"SELECT *| FROM orders o", "id, customer, total"},
		{"SELECT *| FROM sales.leads", `id, "Source"`},
		{"SELECT 1, *|\nFROM app.items", "id, order_id, sku"},
		{"SELECT *| FROM orders o JOIN app.items ON true", "o.id, o.customer, o.total, items.id, items.order_id, items.sku"},
		{"SELECT *| FROM orders, \"Order Lines\"", `orders.id, orders.customer, orders.total, "Order Lines".line`},
		// The qualifier stays as typed.
		{"SELECT O.*| FROM orders o JOIN app.items i ON true", "id, O.customer, O.total"},
		{"SELECT app.items.*| FROM app.items", "id, app.items.order_id, app.items.sku"},
		{"SELECT public.orders.*| FROM orders", "id, public.orders.customer, public.orders.total"},
		{"SELECT app.orders.*| FROM orders", ""},
		{"SELECT * FROM orders o WHERE EXISTS (SELECT o.*| FROM app.items)", "id, o.customer, o.total"},
		// A USING list's columns come first, once.
		{"SELECT *| FROM orders o JOIN app.items i USING (id)", "id, o.customer, o.total, i.order_id, i.sku"},
		{"SELECT *| FROM orders o JOIN app.items i USING (id) JOIN sales.leads l ON true", ""}, // id is ambiguous
		{"SELECT *| FROM orders o JOIN app.items i USING (id) JOIN sales.leads l USING (id)", `id, o.customer, o.total, i.order_id, i.sku, l."Source"`},
		{"SELECT *| FROM orders o JOIN app.items i USING (sku)", ""},
		{"SELECT *| FROM orders NATURAL JOIN app.items", ""},
		{"SELECT *| FROM (orders o JOIN app.items i ON true) j", ""},
		// What the statement creates is not read, whether or not it exists.
		{"CREATE TABLE orders AS SELECT *| FROM app.items", "id, order_id, sku"},
		{"CREATE TEMP TABLE IF NOT EXISTS new (a, b, c) AS SELECT *| FROM app.items", "id, order_id, sku"},
		{"CREATE TABLE new AS WITH c AS (SELECT id FROM orders) SELECT *| FROM c", "id"},
		{"CREATE VIEW v AS WITH c AS (SELECT id FROM orders) SELECT *| FROM c", "id"},
		{"PREPARE p AS SELECT *| FROM app.items", "id, order_id, sku"},
		{"SELECT *| INTO TABLE orders FROM app.items", "id, order_id, sku"},
		{"SELECT *| INTO TEMP TABLE new FROM app.items", "id, order_id, sku"},
		{"SELECT *| INTO new FROM app.items", "id, order_id, sku"},
		// SEARCH and CYCLE add columns, to a star of the query with the WITH.
		{"@SEARCH DEPTH FIRST BY id SET ord SELECT *| FROM a", "id, ord"},
		{"@CYCLE id SET hit USING path SELECT *| FROM a", "id, hit, path"},
		{"@SEARCH BREADTH FIRST BY id SET ord CYCLE id SET hit TO 'y' DEFAULT 'n' USING path SELECT x.*| FROM a x", "id, x.ord, x.hit, x.path"},
		{"@CYCLE id SET hit USING path, b AS (SELECT * FROM a) SELECT *| FROM b", "id"},
		{"@CYCLE id SET hit USING path, b AS (SELECT *, hit FROM a) SELECT *| FROM b", "id, hit"},
		{"@CYCLE id SET hit USING path SELECT *| FROM (SELECT * FROM a) z", "id"},
		{"@CYCLE id SET hit USING path SELECT 1 WHERE EXISTS (SELECT *| FROM a)", "id"},
		{"@CYCLE id SET hit USING path SELECT *| FROM a UNION ALL SELECT * FROM a", "id"},
		{"@CYCLE id SET hit USING path SELECT * FROM a UNION ALL SELECT *| FROM a", "id"},
		{"@CYCLE id SET hit USING path INSERT INTO orders SELECT *| FROM a", "id"},
		{"WITH RECURSIVE a AS (SELECT id FROM orders UNION ALL SELECT *| FROM a) CYCLE id SET hit USING path SELECT 1", "id"},
		// CTEs, derived tables, functions.
		{"WITH c(a, b) AS (SELECT id, total * 2 FROM orders) SELECT *| FROM c", "a, b"},
		{"WITH c AS (SELECT id, total * 2 FROM orders) SELECT *| FROM c", ""},
		{"WITH c(a) AS (SELECT * FROM missing) SELECT *| FROM c", ""},
		{"WITH c AS (SELECT o.*, 1 AS one FROM orders o) SELECT c.*| FROM c", "id, c.customer, c.total, c.one"},
		{"SELECT *| FROM (SELECT * FROM orders JOIN app.items USING (id)) d", "id, customer, total, order_id, sku"},
		{"SELECT d.*| FROM (SELECT id, id FROM orders) d", ""},
		{"SELECT *| FROM (SELECT sum(id) OVER w FROM orders WINDOW w AS ()) d", ""},
		{"WITH RECURSIVE r AS (SELECT * FROM r) SELECT *| FROM r", ""},
		{"SELECT *| FROM order_totals()", "order_id, amount"},
		{"SELECT *| FROM series() WITH ORDINALITY AS n", "n, ordinality"},
		{"SELECT *| FROM series() WITH ORDINALITY AS n(v, at)", "v, at"},
		{"SELECT *| FROM rec() AS (x int, y text)", "x, y"},
		{"SELECT *| FROM rec()", ""},
		{"SELECT *| FROM poly()", ""},
		{"SELECT *| FROM two()", ""},
		{"SELECT *| FROM nofunction() AS t(a)", ""},
		{"SELECT *| FROM ROWS FROM (series(), series()) AS t(a, b)", ""},
		// Any relation unread, or none.
		{"SELECT *| FROM orders, missing", ""},
		{"SELECT orders.*| FROM orders, missing", "id, orders.customer, orders.total"},
		{"SELECT *| FROM orders, app.orders", ""},
		{"SELECT orders.*| FROM orders, app.orders", ""},
		{"SELECT (SELECT orders.*| FROM orders, app.orders) FROM orders", ""},
		{"SELECT x.*| FROM orders", ""},
		{"SELECT *|", ""},
		// RETURNING: the target, and what it is joined with.
		{"INSERT INTO app.items (id) SELECT id FROM orders RETURNING *|", "id, order_id, sku"},
		{"WITH orders AS (SELECT 1 AS x) UPDATE orders SET total = 1 RETURNING *|", "id, customer, total"},
		{"UPDATE orders o SET total = 1 FROM sales.leads l RETURNING *|", `o.id, o.customer, o.total, l.id, l."Source"`},
		{"MERGE INTO orders o USING sales.leads l ON o.id = l.id WHEN MATCHED THEN DELETE RETURNING *|", `l.id, l."Source", o.id, o.customer, o.total`},
	} {
		// A leading @ is a recursive CTE called a, up to its clauses.
		if rest, ok := strings.CutPrefix(c.text, "@"); ok {
			c.text = "WITH RECURSIVE a AS (SELECT id FROM orders UNION ALL SELECT id FROM a) " + rest
		}
		items, from := completeIn(t, expandInventory(), c.text)
		got := ""
		if len(items) > 0 {
			got = items[0].Text
			star := strings.IndexByte(c.text, '|') - 1
			if len(items) != 1 || items[0].Label != labelAllColumns || !items[0].Soft || from != star {
				t.Errorf("%s: %+v from %d", c.text, items, from)
			}
		}
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.text, got, c.want)
		}
	}
	for _, text := range []string{"SELECT count(*|) FROM orders", "SELECT count(orders.*|) FROM orders", "SELECT orders.*|::text FROM orders"} {
		if items, _ := complete(t, text); len(items) != 0 {
			t.Errorf("%s: %q", text, itemRows(items))
		}
	}
	// A multiplication still offers what it multiplies by.
	items, _ := complete(t, "SELECT total *| FROM orders")
	if _, ok := hasLabel(items, "total"); !ok || slices.ContainsFunc(items, func(it editor.CompletionItem) bool { return it.Label == labelAllColumns }) {
		t.Errorf("total * = %q", itemRows(items))
	}
}

func TestCompletionInsertAllColumns(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"INSERT INTO kinds (|", `"Full Name", "order"`},
		{"INSERT INTO kinds AS k ( |) VALUES (1)", `"Full Name", "order"`},
		{"WITH kinds AS (SELECT 1 AS x) INSERT INTO kinds (|)", `"Full Name", "order"`},
		{"INSERT INTO filled (|)", ""},
		{`INSERT INTO "Order Lines" (|)`, ""}, // a view
		{"INSERT INTO kinds (i, |)", ""},
		{"INSERT INTO kinds (| i)", ""},
		{"INSERT INTO kinds (a|)", ""},
		{`INSERT INTO kinds ("|")`, ""},
		{"INSERT INTO kinds VALUES (|)", ""},
		{"INSERT INTO missing (|)", ""},
		{"UPDATE kinds SET (|)", ""},
	} {
		items, _ := completeIn(t, expandInventory(), c.text)
		got := ""
		if len(items) > 0 && items[0].Label == labelAllColumns {
			got = items[0].Text
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q in %q", c.text, got, c.want, itemRows(items))
		}
	}
}

// Statements with no ';' between them are completed apart.
func TestCompletionStackedStatements(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"SELECT o.id\nFROM orders o\n\n\nSELECT *|\n    FROM app.items", "id, order_id, sku"},
		{"SELECT *|\nFROM orders o\n\nSELECT *\n    FROM app.items", "id, customer, total"},
		{"SELECT *| FROM orders\nUPDATE app.items SET id = 1", "id, customer, total"},
		{"DROP TABLE app.items\nSELECT *| FROM orders", "id, customer, total"},
	} {
		items, _ := complete(t, c.text)
		if len(items) != 1 || items[0].Text != c.want {
			t.Errorf("%q: %+v, want %q", c.text, items, c.want)
		}
	}
	items, _ := complete(t, "SELECT id FROM orders o\nSELECT | FROM app.items")
	if got := itemRows(items); !slices.Equal(got, []string{"id|integer, not null", "order_id|integer", "sku|text", "items|reference"}) {
		t.Errorf("columns = %q", got)
	}
	items, _ = complete(t, "SELECT id FROM orders o\nSELECT o.| FROM app.items")
	if len(items) != 0 {
		t.Errorf("the statement before's alias = %q", itemRows(items))
	}
}
