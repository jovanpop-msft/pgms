package tui

import (
	"slices"
	"strings"
	"testing"
)

// A select list's names in ORDER BY, GROUP BY and DISTINCT ON. Which are legal where was
// run on pg15 and pg19.
func TestCompletionSelectAliases(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string // the rows of detail "alias", in order
	}{
		{"SELECT total * 2 AS dbl, id one FROM orders ORDER BY |", []string{"dbl", "one"}},
		{"SELECT total * 2 AS dbl, id one FROM orders ORDER BY d|", []string{"dbl"}},
		{"SELECT id AS one FROM orders ORDER BY total DESC, |", []string{"one"}},
		{"SELECT id AS one FROM orders ORDER BY left(customer, 2), (|", []string{"one"}},
		{"SELECT id AS one FROM orders GROUP BY |", []string{"one"}},
		{"SELECT id AS one FROM orders GROUP BY DISTINCT |", []string{"one"}},
		{"SELECT id AS one FROM orders GROUP BY (total, |)", []string{"one"}},
		{"SELECT id AS one FROM orders GROUP BY total, ROLLUP (customer, |)", []string{"one"}},
		{"SELECT id AS one FROM orders GROUP BY GROUPING SETS ((customer), (|))", []string{"one"}},
		{"SELECT * FROM (SELECT id AS one FROM orders ORDER BY |) q", []string{"one"}},
		{"(SELECT id AS one FROM orders) ORDER BY |", []string{"one"}},
		{"INSERT INTO orders SELECT id AS one FROM orders ORDER BY |", []string{"one"}},
		{"SELECT DISTINCT ON (|) id AS one, count(*) n FROM orders", []string{"n", "one"}},
		{"SELECT DISTINCT ON (customer, o|) id AS one FROM orders WHERE total > 0", []string{"one"}},
		{"SELECT DISTINCT ON ((|)) id AS one FROM orders", []string{"one"}},
		{"SELECT 1 UNION SELECT DISTINCT ON (|) id AS one FROM orders", []string{"one"}},

		{"SELECT DISTINCT ON ((customer, |)) id AS one FROM orders", nil},
		{"SELECT DISTINCT ON (id + |) id AS one FROM orders", nil},
		{"SELECT DISTINCT ON (left(|)) id AS one FROM orders", nil},
		{"SELECT DISTINCT | id AS one FROM orders", nil},
		{"SELECT DISTINCT ON | id AS one FROM orders", nil},

		// An expression, a window, an aggregate, a row and other clauses read columns alone.
		{"SELECT id AS one FROM orders ORDER BY total + |", nil},
		{"SELECT id AS one FROM orders ORDER BY left(|", nil},
		{"SELECT id AS one FROM orders ORDER BY (total, |)", nil},
		{"SELECT id AS one FROM orders ORDER BY ARRAY[total, |]", nil},
		{"SELECT id AS one, count(*) OVER (ORDER BY |) FROM orders", nil},
		{"SELECT id AS one, count(*) OVER (PARTITION BY |) FROM orders", nil},
		{"SELECT id AS one, count(id ORDER BY |) FROM orders", nil},
		{"SELECT id AS one FROM orders WINDOW w AS (ORDER BY |)", nil},
		{"SELECT id AS one FROM orders WHERE |", nil},
		{"SELECT id AS one FROM orders GROUP BY id HAVING |", nil},

		// GROUP BY takes no aggregate; one in a subquery is not this query's.
		{"SELECT customer c, count(*) n, left(count(*)::text, 1) f FROM orders GROUP BY |", []string{"c"}},
		{"SELECT customer c, count(*) n FROM orders GROUP BY customer ORDER BY |", []string{"c", "n"}},
		{"SELECT (SELECT count(*) FROM app.items) n FROM orders GROUP BY |", []string{"n"}},
		// A name a column has is offered once, as the column.
		{"SELECT left(customer, 2) AS customer FROM orders ORDER BY |", nil},
	} {
		items, _ := complete(t, c.text)
		var got []string
		for _, it := range items {
			if it.Detail == detailAlias {
				got = append(got, it.Label)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: aliases %q, want %q", c.text, got, c.want)
		}
		if _, ok := hasLabel(items, "total"); !ok && c.want != nil && !strings.Contains(c.text, "d|") && !strings.Contains(c.text, "o|") {
			t.Errorf("%s: the columns are gone: %q", c.text, itemRows(items))
		}
	}
	items, _ := complete(t, `SELECT id AS "My Id" FROM orders ORDER BY |`)
	if it, _ := hasLabel(items, "My Id"); it.Text != `"My Id"` {
		t.Errorf("My Id inserts %q", it.Text)
	}
}

// A set operation's ORDER BY takes its result's names, the first branch's.
func TestCompletionSetOperationOrderBy(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{"SELECT id AS one, customer FROM orders UNION SELECT order_id, sku AS s FROM app.items ORDER BY |", []string{"customer|text", "one|integer"}},
		{"SELECT id FROM orders UNION SELECT 1 EXCEPT SELECT order_id FROM app.items ORDER BY |", []string{"id|integer"}},
		{"SELECT * FROM orders UNION ALL SELECT 1, 'a', 2 ORDER BY id, t|", []string{"total|numeric", "customer|text"}},
		{"(SELECT id AS one FROM orders) UNION (SELECT order_id FROM app.items) ORDER BY |", []string{"one|integer"}},
		{"(SELECT id AS one FROM orders UNION SELECT 1) ORDER BY |", []string{"one|integer"}},
		{"WITH c AS (SELECT sku FROM app.items) SELECT * FROM c UNION SELECT customer FROM orders ORDER BY |", []string{"sku|text"}},
	} {
		items, _ := complete(t, c.text)
		if got := itemRows(items); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.text, got, c.want)
		}
	}
	// A branch's GROUP BY is its own.
	items, _ := complete(t, "SELECT id AS one FROM orders UNION SELECT order_id AS two FROM app.items GROUP BY |")
	if _, ok := hasLabel(items, "one"); ok {
		t.Errorf("the first branch's alias in the second's GROUP BY: %q", itemRows(items))
	}
	if _, ok := hasLabel(items, "two"); !ok {
		t.Errorf("no two in %q", itemRows(items))
	}
}
