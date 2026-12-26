package sqlparse

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/sqltext"
)

// at parses text with the cursor at its '|' the way the completion provider
// does: the statement's span, its tokens up to the cursor (for Cursor) and
// whole (for ScopeAt).
func at(t *testing.T, text string) (Cursor, Scope) {
	t.Helper()
	i := strings.IndexByte(text, '|')
	if i < 0 {
		t.Fatalf("no cursor in %q", text)
	}
	buf := []rune(text[:i] + text[i+1:])
	upTo := len([]rune(text[:i]))
	start, end := sqltext.StatementSpan(buf, upTo)
	prefix := Tokenize(buf, start, upTo)
	c := CursorAt(buf, prefix, upTo)
	from := upTo
	if prefix.State == sqltext.ModeQuotedIdent {
		quoted, _ := sqltext.Next(buf, prefix.QuoteStart, len(buf), sqltext.State{})
		from = quoted.End
	}
	whole := append(append([]Token{}, prefix.Tokens...), Tokenize(buf, from, end).Tokens...)
	return c, ScopeAt(whole, upTo)
}

func refNames(refs []FromRef) []string {
	var out []string
	for _, r := range refs {
		s := r.Name
		if r.Schema != "" {
			s = r.Schema + "." + s
		}
		if r.Derived != nil {
			s = "(derived)"
		}
		if r.Call {
			s += "()"
		}
		if r.Alias != "" {
			s += " " + r.Alias
		}
		if len(r.ColumnAliases) > 0 {
			s += "(" + strings.Join(r.ColumnAliases, ",") + ")"
		}
		out = append(out, s)
	}
	return out
}

func TestCursorAt(t *testing.T) {
	for _, c := range []struct {
		text   string
		prefix string
		chain  []string
		member bool
		cast   bool
		quoted bool
	}{
		{text: "SELECT |", prefix: ""},
		{text: "SELECT Ord|", prefix: "Ord"},
		{text: "SELECT a.|", chain: []string{"a"}, member: true},
		{text: "SELECT A.b|", prefix: "b", chain: []string{"a"}, member: true},
		{text: `SELECT "A".b|`, prefix: "b", chain: []string{"A"}, member: true},
		{text: `SELECT s.t.c|`, prefix: "c", chain: []string{"s", "t"}, member: true},
		{text: `SELECT f(x).|`, member: true},
		{text: `SELECT x::te|`, prefix: "te", cast: true},
		{text: `SELECT * FROM "Ord|`, prefix: "Ord", quoted: true},
		{text: `SELECT * FROM public."Ord|`, prefix: "Ord", quoted: true, chain: []string{"public"}, member: true},
		{text: `SELECT * FROM or|`, prefix: "or"}, // a keyword on the way to orders
		{text: `SELECT 'a|`, prefix: ""},
	} {
		got, _ := at(t, c.text)
		if got.Prefix != c.prefix || !reflect.DeepEqual(got.Chain, c.chain) || got.MemberAccess != c.member ||
			got.AfterCast != c.cast || got.Quoted != c.quoted {
			t.Errorf("%s: got %+v", c.text, got)
		}
	}
}

func TestScopeRefs(t *testing.T) {
	for _, c := range []struct {
		text   string
		refs   []string
		clause Clause
	}{
		{"SELECT | FROM orders o JOIN app.items AS i ON i.id = o.id", []string{"orders o", "app.items i"}, ClauseColumn},
		{"SELECT * FROM orders o, |", []string{"orders o"}, ClauseTable},
		{"SELECT * FROM orders o WHERE |", []string{"orders o"}, ClauseColumn},
		{"SELECT * FROM ONLY orders * o WHERE |", []string{"orders o"}, ClauseColumn},
		{"SELECT * FROM a NATURAL LEFT JOIN b USING (|)", []string{"a", "b"}, ClauseColumn},
		{"SELECT * FROM a JOIN b USING (id) WHERE |", []string{"a", "b"}, ClauseColumn},
		{"SELECT * FROM generate_series(1, 3) WITH ORDINALITY AS g(n, ord) WHERE |", []string{"generate_series() g(n,ord)"}, ClauseColumn},
		{"SELECT * FROM a, LATERAL (SELECT 1) x WHERE |", []string{"a", "(derived) x"}, ClauseColumn},
		{"SELECT * FROM (a JOIN b ON true) WHERE |", []string{"a", "b"}, ClauseColumn},
		{"SELECT * FROM t TABLESAMPLE system (10) REPEATABLE (1) s WHERE |", []string{"t s"}, ClauseColumn},
		{"SELECT * FROM f() AS (a int, b text) WHERE |", []string{"f()(a,b)"}, ClauseColumn},
		{"SELECT * FROM t WHERE a IS DISTINCT FROM |", []string{"t"}, ClauseColumn},
		{"SELECT extract(year FROM |) FROM t", []string{"t"}, ClauseColumn},
		{"UPDATE ONLY app.t AS x SET |", []string{"app.t x"}, ClauseColumn},
		{"UPDATE t x SET a = 1 FROM u WHERE |", []string{"t x", "u"}, ClauseColumn},
		{"DELETE FROM t x USING u, |", []string{"t x", "u"}, ClauseTable},
		{"DELETE FROM t USING u WHERE |", []string{"t", "u"}, ClauseColumn},
		{"INSERT INTO t AS x (a) VALUES (1) RETURNING |", []string{"t x"}, ClauseColumn},
		{"INSERT INTO t OVERRIDING SYSTEM VALUE SELECT |", nil, ClauseColumn},
		{"INSERT INTO t SELECT a FROM s ON CONFLICT (|", []string{"t"}, ClauseColumn},
		{"INSERT INTO t SELECT a FROM s UNION SELECT b FROM u ON CONFLICT (a) DO UPDATE SET a = |", []string{"t", "t excluded"}, ClauseColumn},
		{"INSERT INTO t SELECT 1 ON CONFLICT (|", []string{"t"}, ClauseColumn},
		{"INSERT INTO t (SELECT | FROM s)", []string{"s"}, ClauseColumn},
		{"INSERT INTO t SELECT a FROM s JOIN u ON |", []string{"s", "u"}, ClauseColumn},
		{"INSERT INTO t SELECT 1 RETURNING |", []string{"t"}, ClauseColumn},
		{"INSERT INTO t VALUES (1) ON CONFLICT (a) WHERE |", []string{"t"}, ClauseColumn},
		{"INSERT INTO t VALUES (1) ON CONFLICT (a) DO UPDATE SET a = 1 WHERE |", []string{"t", "t excluded"}, ClauseColumn},
		{"INSERT INTO t VALUES (1) ON CONFLICT (a) DO UPDATE SET a = 1 RETURNING |", []string{"t"}, ClauseColumn},
		{"SELECT * FROM a, f(|) g, b", []string{"a"}, ClauseColumn},
		{"SELECT * FROM a JOIN f(g(1), |", []string{"a"}, ClauseColumn},
		{"SELECT * FROM a, ROWS FROM (f(1), g(|)) x", []string{"a"}, ClauseColumn},
		{"SELECT * FROM f(1) g, |", []string{"f() g"}, ClauseTable},
		{"UPDATE t SET a = 1 FROM s, f(|", []string{"s"}, ClauseColumn},
		{"CREATE TABLE t (a |", []string{"t()"}, ClauseUnknown},
		{"DELETE FROM t USING a JOIN b USING (id) WHERE |", []string{"t", "a", "b"}, ClauseColumn},
		{"INSERT INTO t (a) VALUES (1) ON CONFLICT (a) DO UPDATE SET a = |", []string{"t", "t excluded"}, ClauseColumn},
		{"MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN UPDATE SET |", []string{"t", "s"}, ClauseColumn},
		{"MERGE INTO t x USING |", []string{"t x"}, ClauseTable},
		{"SELECT * FROM t FOR UPDATE OF |", []string{"t"}, ClauseUnknown},
		{"TABLE |", nil, ClauseTable},
		{"SELECT 1;\nSELECT * FROM b WHERE |", []string{"b"}, ClauseColumn},
		{"SELECT a, | FROM t GROUP BY a", []string{"t"}, ClauseColumn},
		{"SELECT * FROM t ORDER BY |", []string{"t"}, ClauseColumn},
	} {
		_, s := at(t, c.text)
		if got := refNames(s.Refs); !reflect.DeepEqual(got, c.refs) || s.Clause != c.clause {
			t.Errorf("%s:\n refs %q clause %d, want %q clause %d", c.text, got, s.Clause, c.refs, c.clause)
		}
	}
}

func TestScopeNesting(t *testing.T) {
	text := `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE |),
	c AS MATERIALIZED (SELECT id, name AS nm, count(*), x::text, 1 one FROM t)
SELECT * FROM c`
	_, s := at(t, text)
	if got := refNames(s.Refs); !reflect.DeepEqual(got, []string{"r"}) {
		t.Errorf("recursive branch refs = %q", got)
	}
	if len(s.CTEs) != 2 || s.CTEs[0].Name != "r" || !reflect.DeepEqual(s.CTEs[0].Columns, []string{"n"}) || s.CTEs[1].Name != "c" {
		t.Fatalf("CTEs = %+v", s.CTEs)
	}
	names := slicex.Map(s.CTEs[1].Body.Select, func(it SelectItem) string { return it.OutputName() })
	if want := []string{"id", "nm", "count", "x", "one"}; !reflect.DeepEqual(names, want) {
		t.Errorf("c's output names = %q, want %q", names, want)
	}

	// A correlated subquery sees its parent's refs; a UNION branch does not.
	_, s = at(t, "SELECT * FROM a WHERE EXISTS (SELECT 1 FROM b WHERE b.x = |)")
	if got := refNames(s.Query.From); !reflect.DeepEqual(got, []string{"b"}) || len(s.Outer) != 1 ||
		!reflect.DeepEqual(refNames(s.Outer[0].Query.From), []string{"a"}) {
		t.Errorf("correlated: refs %q, outer %d", got, len(s.Outer))
	}
	_, s = at(t, "SELECT x FROM a UNION SELECT | FROM b")
	if got := refNames(s.Query.From); !reflect.DeepEqual(got, []string{"b"}) || len(s.Outer) != 0 {
		t.Errorf("union branch: refs %q, outer %d", got, len(s.Outer))
	}

	// A derived table's own scope, and its select list from outside.
	_, s = at(t, "SELECT d.| FROM (SELECT a, b AS bb FROM t) d")
	if r := s.Query.From; len(r) != 1 || r[0].Derived == nil || len(r[0].Derived.Select) != 2 || r[0].Derived.Select[1].OutputName() != "bb" {
		t.Errorf("derived: %+v", r)
	}
	_, s = at(t, "SELECT * FROM (SELECT | FROM t) d")
	if got := refNames(s.Query.From); !reflect.DeepEqual(got, []string{"t"}) {
		t.Errorf("inside derived: %q", got)
	}
	_, s = at(t, "SELECT * FROM (VALUES (1, 'a'), (2, 'b')) v(n, s) WHERE |")
	if r := s.Query.From; len(r) != 1 || r[0].Derived == nil || !r[0].Derived.Values || r[0].Derived.ValuesWidth != 2 ||
		!reflect.DeepEqual(r[0].ColumnAliases, []string{"n", "s"}) {
		t.Errorf("values: %+v", r)
	}
}

func TestInsertColumns(t *testing.T) {
	_, s := at(t, "INSERT INTO app.t (a, |) VALUES (1, 2)")
	if !s.TargetColumns || s.Query.Target != 0 || s.Clause != ClauseColumn {
		t.Errorf("in the column list: %+v", s)
	}
	_, s = at(t, "INSERT INTO app.t (a, b) VALUES (|)")
	if s.TargetColumns {
		t.Errorf("in VALUES: TargetColumns set")
	}
}

func TestTargetColumns(t *testing.T) {
	const upsert = "INSERT INTO t (a) VALUES (1) ON CONFLICT (a) DO UPDATE "
	for _, c := range []struct {
		text string
		want bool
	}{
		{"INSERT INTO t (|", true},
		{"INSERT INTO t (a, |", true},
		{"INSERT INTO t (a, select|", true},
		{"INSERT INTO t (select|", true},
		{"INSERT INTO t (a, b) |", false},
		{"INSERT INTO t (SELECT |", false},
		{"INSERT INTO t ((SELECT |", false},
		{upsert + "SET |", true},
		{upsert + "SET a = |", false},
		{upsert + "SET a = 1, b|", true},
		{upsert + "SET (a, |) = (1, 2)", true},
		{upsert + "SET (a, b) = (1, |", false},
		{upsert + "SET a = f(1, |", false},
		{upsert + "SET a = ARRAY[1, |", false},
		{upsert + "SET a = ARRAY[1, 2], |", true},
		{upsert + "SET a[|", false},
		{upsert + "SET a = 1 WHERE |", false},
		{upsert + "SET a = 1 IS DISTINCT FROM 2, |", true},
		{upsert + "SET a = 1 RETURNING a, |", false},
		{"UPDATE t SET | FROM u", true},
		{"UPDATE t SET a = 1 FROM u, |", false},
		{"MERGE INTO t USING s ON true WHEN MATCHED THEN UPDATE SET |", true},
		{"SET |", false},
	} {
		if _, s := at(t, c.text); s.TargetColumns != c.want {
			t.Errorf("%s: TargetColumns = %v", c.text, s.TargetColumns)
		}
	}
}

func TestJoinUsing(t *testing.T) {
	for _, c := range []struct {
		text        string
		left, right []string
	}{
		{"SELECT * FROM a JOIN b USING (|", []string{"a"}, []string{"b"}},
		{"SELECT * FROM x, a JOIN b USING (id, |) WHERE true", []string{"a"}, []string{"b"}},
		{"SELECT * FROM a JOIN b USING (id) JOIN c USING (|)", []string{"a", "b"}, []string{"c"}},
		{"SELECT * FROM a JOIN (b JOIN c USING (|)) USING (id)", []string{"b"}, []string{"c"}},
		{"SELECT * FROM a JOIN (b JOIN c USING (id)) USING (|)", []string{"a"}, []string{"b", "c"}},
		{"DELETE FROM t USING a JOIN b USING (|)", []string{"a"}, []string{"b"}},
	} {
		_, s := at(t, c.text)
		if s.Using == nil {
			t.Errorf("%s: no Using", c.text)
			continue
		}
		if l, r := refNames(s.Using.Left), refNames(s.Using.Right); !reflect.DeepEqual(l, c.left) || !reflect.DeepEqual(r, c.right) {
			t.Errorf("%s: %q and %q, want %q and %q", c.text, l, r, c.left, c.right)
		}
	}
	if _, s := at(t, "SELECT * FROM a JOIN b USING (id) WHERE |"); s.Using != nil {
		t.Errorf("past the list: Using set")
	}
}

// A join's ON relates its own two sides, found from the cursor right after it.
func TestJoinOn(t *testing.T) {
	for _, c := range []struct {
		text        string
		left, right []string
	}{
		{"SELECT * FROM a JOIN b ON |", []string{"a"}, []string{"b"}},
		{"SELECT * FROM a JOIN b ON (|", []string{"a"}, []string{"b"}},
		{"SELECT * FROM a JOIN b ON b|", []string{"a"}, []string{"b"}},
		{`SELECT * FROM a JOIN b ON "b|`, []string{"a"}, []string{"b"}},
		{"SELECT * FROM a JOIN b ON | JOIN c ON true WHERE x", []string{"a"}, []string{"b"}},
		{"SELECT * FROM x, a LEFT JOIN b ON true JOIN c ON |", []string{"a", "b"}, []string{"c"}},
		{"SELECT * FROM a JOIN b USING (id) JOIN c ON |", []string{"a", "b"}, []string{"c"}},
		{"SELECT * FROM a CROSS JOIN b NATURAL LEFT JOIN c JOIN d ON |", []string{"a", "b", "c"}, []string{"d"}},
		{"SELECT * FROM a JOIN b JOIN c ON |", []string{"b"}, []string{"c"}},
		{"SELECT * FROM a JOIN b JOIN c ON true ON |", []string{"a"}, []string{"b", "c"}},
		{"SELECT * FROM a JOIN (b JOIN c ON |) ON true", []string{"b"}, []string{"c"}},
		{"SELECT * FROM a JOIN (b JOIN c ON true) ON |", []string{"a"}, []string{"b", "c"}},
		{"SELECT * FROM a JOIN b JOIN (c JOIN d ON true) ON true ON |", []string{"a"}, []string{"b", "c", "d"}},
		{"SELECT * FROM a JOIN b ON a.x = ARRAY[1, 2], c JOIN d ON |", []string{"c"}, []string{"d"}},
		{"UPDATE t SET x = 1 FROM a JOIN b ON |", []string{"a"}, []string{"b"}},
	} {
		_, s := at(t, c.text)
		if s.On == nil {
			t.Errorf("%s: no On", c.text)
			continue
		}
		if l, r := refNames(s.On.Left), refNames(s.On.Right); !reflect.DeepEqual(l, c.left) || !reflect.DeepEqual(r, c.right) {
			t.Errorf("%s: %q and %q, want %q and %q", c.text, l, r, c.left, c.right)
		}
	}
	for _, text := range []string{
		"SELECT * FROM a JOIN b ON a.x = |",
		"SELECT * FROM a JOIN b ON true AND |",
		"SELECT * FROM a JOIN b ON f(|",
		"SELECT DISTINCT ON (|) x FROM a JOIN b ON true",
		"INSERT INTO t VALUES (1) ON |",
		"MERGE INTO t USING s ON |",
		"CREATE INDEX ON |",
		"SELECT * FROM a CROSS JOIN b ON |",
	} {
		if _, s := at(t, text); s.On != nil {
			t.Errorf("%s: On = %+v", text, s.On)
		}
	}
}

// A FROM item after a comma past a join's condition is read; a comma that is
// not the FROM clause's starts none.
func TestFromItemAfterJoin(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{"SELECT | FROM a JOIN b ON a.x = b.x, c d", []string{"a", "b", "c d"}},
		{"SELECT | FROM a JOIN b USING (x), c, f() g", []string{"a", "b", "c", "f() g"}},
		{"SELECT | FROM a JOIN b ON a.x = ARRAY[1, y], c", []string{"a", "b", "c"}},
		{"SELECT | FROM a JOIN b ON f(a.x, y)", []string{"a", "b"}},
		{"SELECT | FROM a JOIN b ON true ORDER BY x, y", []string{"a", "b"}},
	} {
		if _, s := at(t, c.text); !reflect.DeepEqual(refNames(s.Refs), c.want) {
			t.Errorf("%s: %q, want %q", c.text, refNames(s.Refs), c.want)
		}
	}
}

// A comma past a join's condition expects the next FROM item; one inside the
// condition, or in another clause, does not.
func TestClauseAfterJoinComma(t *testing.T) {
	const upsert = " ON CONFLICT (a) DO UPDATE SET a = 1, |"
	for _, c := range []struct {
		text string
		want Clause
	}{
		{"SELECT * FROM a JOIN b ON a.x = b.x, |", ClauseTable},
		{"SELECT * FROM a JOIN b ON a.x = b.x, c|", ClauseTable},
		{"SELECT * FROM a JOIN b USING (x), |", ClauseTable},
		{"SELECT * FROM a JOIN b USING (x) AS j, |", ClauseTable},
		{"SELECT * FROM a LEFT JOIN b ON a.x = b.x AND b.y IS NOT NULL, |", ClauseTable},
		{"SELECT * FROM a JOIN b ON a.x IS DISTINCT FROM b.x, |", ClauseTable},
		{"SELECT * FROM a JOIN b ON a.x = ARRAY[1, 2], |", ClauseTable},
		{"SELECT * FROM a JOIN b ON true, LATERAL |", ClauseTable},
		{"SELECT * FROM a JOIN b ON true, LATERAL (SELECT 1) x, |", ClauseTable},
		{"SELECT * FROM a JOIN b ON true, c JOIN d ON |", ClauseColumn},
		{"SELECT * FROM a JOIN b ON true, c JOIN d ON true, |", ClauseTable},
		{"SELECT * FROM a JOIN b JOIN c ON true ON true, |", ClauseTable},
		{"SELECT | FROM a JOIN b ON true, c", ClauseColumn},
		{"UPDATE t SET a = 1 FROM a JOIN b ON true, |", ClauseTable},
		{"DELETE FROM t USING a JOIN b ON true, |", ClauseTable},
		{"DELETE FROM t USING a JOIN b USING (x), |", ClauseTable},
		{"SELECT * FROM t WHERE x IN (SELECT 1 FROM a JOIN b ON true, |", ClauseTable},

		{"SELECT * FROM a JOIN b ON f(a.x, |", ClauseColumn},
		{"SELECT * FROM a JOIN b USING (x, |", ClauseColumn},
		{"SELECT * FROM a JOIN b ON a.x = ARRAY[1, |", ClauseColumn},
		{"SELECT * FROM a JOIN b ON true, f(1, |", ClauseColumn},
		{"SELECT DISTINCT ON (a) b, |", ClauseColumn},
		{"SELECT DISTINCT ON (a) b, | FROM a JOIN b ON true", ClauseColumn},
		{"SELECT * FROM a JOIN b ON true GROUP BY x, |", ClauseColumn},
		{"SELECT * FROM a JOIN b ON true ORDER BY x, |", ClauseColumn},
		{"SELECT * FROM a JOIN b ON true UNION SELECT x, |", ClauseColumn},
		{"INSERT INTO t VALUES (1)" + upsert, ClauseColumn},
		{"INSERT INTO t SELECT 1 FROM a JOIN b ON true" + upsert, ClauseColumn},
		{"DELETE FROM t USING a JOIN b ON true RETURNING x, |", ClauseColumn},
		{"MERGE INTO t USING a JOIN b ON true ON true WHEN MATCHED THEN UPDATE SET x = 1, |", ClauseColumn},
	} {
		if _, s := at(t, c.text); s.Clause != c.want {
			t.Errorf("%s: clause %d, want %d", c.text, s.Clause, c.want)
		}
	}
}

// A parenthesised join is read as the FROM clause around it is, its first item
// a query or not.
func TestParenthesisedJoin(t *testing.T) {
	for _, c := range []struct {
		text   string
		refs   []string
		clause Clause
	}{
		{"SELECT * FROM (a JOIN b ON |)", []string{"a", "b"}, ClauseColumn},
		{"SELECT * FROM (a JOIN b ON (a.x = |))", []string{"a", "b"}, ClauseColumn},
		{"SELECT * FROM (a JOIN |)", []string{"a"}, ClauseTable},
		{"SELECT * FROM (a JOIN b ON true) JOIN |", []string{"a", "b"}, ClauseTable},
		{"SELECT * FROM (a JOIN b ON true), |", []string{"a", "b"}, ClauseTable},
		{"SELECT * FROM c JOIN (a JOIN b ON true) ON |", []string{"c", "a", "b"}, ClauseColumn},
		{"SELECT * FROM ((a JOIN b ON true) JOIN c ON |)", []string{"a", "b", "c"}, ClauseColumn},
		{"SELECT * FROM ((SELECT 1) s JOIN b ON |)", []string{"(derived) s", "b"}, ClauseColumn},
		{"SELECT | FROM ((SELECT 1) AS s JOIN b ON true)", []string{"(derived) s", "b"}, ClauseColumn},
		{"SELECT | FROM (((SELECT 1)) s JOIN b ON true) JOIN c ON true", []string{"(derived) s", "b", "c"}, ClauseColumn},
		{"SELECT | FROM ((VALUES (1)) v CROSS JOIN b)", []string{"(derived) v", "b"}, ClauseColumn},
		{"SELECT | FROM ((SELECT 1)) x", []string{"(derived) x"}, ClauseColumn},
		{"SELECT | FROM ((SELECT 1) UNION (SELECT 2)) x", []string{"(derived) x"}, ClauseColumn},
		{"SELECT | FROM ((SELECT 1) ORDER BY 1) x", []string{"(derived) x"}, ClauseColumn},
	} {
		_, s := at(t, c.text)
		if got := refNames(s.Refs); !reflect.DeepEqual(got, c.refs) || s.Clause != c.clause {
			t.Errorf("%s: refs %q, clause %d; want %q, %d", c.text, got, s.Clause, c.refs, c.clause)
		}
	}
}

// Every expression takes columns, of the relations the server reads there: a
// VALUES row, a WINDOW's definition, a MERGE's WHEN clauses.
func TestExpressionPlaces(t *testing.T) {
	const merge = "MERGE INTO t USING s ON t.a = s.c "
	for _, c := range []struct {
		text   string
		refs   []string
		clause Clause
		target bool
	}{
		{"INSERT INTO t VALUES (|)", nil, ClauseColumn, false},
		{"INSERT INTO t VALUES (1, 2), (f(1, |))", nil, ClauseColumn, false},
		{"INSERT INTO t VALUES (1) |", nil, ClauseUnknown, false},
		{"SELECT count(*) OVER w FROM t WINDOW w AS (ORDER BY |)", []string{"t"}, ClauseColumn, false},
		{"SELECT 1 FROM t WINDOW w AS (ORDER BY a), w2 AS (PARTITION BY |", []string{"t"}, ClauseColumn, false},
		{"SELECT 1 FROM t WINDOW w AS (ORDER BY a) |", []string{"t"}, ClauseUnknown, false},
		{merge + "WHEN NOT MATCHED THEN INSERT (|) VALUES (1)", []string{"s"}, ClauseColumn, true},
		{merge + "WHEN NOT MATCHED THEN INSERT (a) VALUES (|)", []string{"s"}, ClauseColumn, false},
		{merge + "WHEN NOT MATCHED BY TARGET AND | THEN DO NOTHING", []string{"s"}, ClauseColumn, false},
		{merge + "WHEN NOT MATCHED BY SOURCE AND | THEN DELETE", []string{"t"}, ClauseColumn, false},
		{merge + "WHEN NOT MATCHED THEN DO NOTHING WHEN MATCHED AND | THEN DELETE", []string{"t", "s"}, ClauseColumn, false},
		{merge + "WHEN NOT MATCHED THEN DO NOTHING RETURNING |", []string{"t", "s"}, ClauseColumn, false},
	} {
		_, s := at(t, c.text)
		got := refNames(s.Refs)
		if len(got)+len(c.refs) > 0 && !reflect.DeepEqual(got, c.refs) || s.Clause != c.clause || s.TargetColumns != c.target {
			t.Errorf("%s: refs %q, clause %d, target %v; want %q, %d, %v", c.text, got, s.Clause, s.TargetColumns, c.refs, c.clause, c.target)
		}
	}
}

func TestOuterRefs(t *testing.T) {
	const upsert = "INSERT INTO t VALUES (1) ON CONFLICT (a) DO UPDATE SET a = "
	for _, c := range []struct {
		text string
		want []string
	}{
		{upsert + "(SELECT |)", []string{"t", "t excluded"}},
		{upsert + "1 RETURNING (SELECT |)", []string{"t"}},
		{"SELECT * FROM a, f((SELECT |)), b", []string{"a"}},
		{"SELECT * FROM a, LATERAL (SELECT |) s, b", []string{"a"}},
		{"MERGE INTO t USING s ON true WHEN NOT MATCHED THEN INSERT VALUES ((SELECT |))", []string{"s"}},
		{"SELECT * FROM (a JOIN b ON EXISTS (SELECT |))", []string{"a", "b"}},
		{"SELECT * FROM a, (b JOIN LATERAL (SELECT |) s ON true)", []string{"a", "b"}},
		{"SELECT * FROM a, LATERAL (SELECT 1 UNION ALL SELECT |) s", []string{"a"}},
		{"SELECT * FROM a, LATERAL (VALUES (|)) s", []string{"a"}},
		{"SELECT * FROM a, LATERAL (SELECT * FROM (SELECT |) i) s", []string{"a"}},
		{"SELECT * FROM a, LATERAL (WITH c AS (SELECT |) SELECT * FROM c) s", []string{"a"}},
		{"UPDATE t SET q = 1 FROM a, LATERAL (SELECT |) s", []string{"a"}},
		{"SELECT (SELECT z FROM (SELECT |) s) FROM a", []string{"a"}},
		{"SELECT (WITH c AS (SELECT |) SELECT z FROM c) FROM a", []string{"a"}},
	} {
		_, s := at(t, c.text)
		if len(s.Outer) != 1 || !reflect.DeepEqual(refNames(s.Outer[0].Refs), c.want) {
			t.Errorf("%s: outer %+v, want %q", c.text, s.Outer, c.want)
		}
	}
	for _, text := range []string{
		"INSERT INTO t SELECT |",
		"SELECT * FROM a, (SELECT |) s",
		"WITH c AS (SELECT |) SELECT * FROM c, a",
	} {
		if _, s := at(t, text); len(s.Outer) != 0 {
			t.Errorf("%s: outer %+v, want none", text, s.Outer)
		}
	}
}

func TestSelectItemNames(t *testing.T) {
	_, s := at(t, "SELECT |, t.*, s.t.*, a.b, x::double precision, CASE WHEN true THEN 1 END, a + b, a + b AS c FROM t")
	var got []string
	for _, it := range s.Query.Select {
		switch {
		case it.Star:
			got = append(got, "*"+strings.Join(it.StarQual, "."))
		default:
			got = append(got, it.Qualifier+":"+it.OutputName())
		}
	}
	want := []string{"*t", "*s.t", "a:b", ":x", ":case", ":", ":c"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("items = %q, want %q", got, want)
	}
}

func TestKeywordsFitCanonicalScratch(t *testing.T) {
	for _, k := range keywordList {
		if len(k) > maxKeywordLen || strings.ToUpper(k) != k {
			t.Errorf("keyword %q: longer than %d or not upper case", k, maxKeywordLen)
		}
	}
}

// FuzzScope runs the whole pipeline on arbitrary text: it must never panic.
func FuzzScope(f *testing.F) {
	for _, s := range []string{"SELECT * FROM a WHERE |", "WITH x AS (SELECT", "((((", "INSERT INTO t (", `"a"."`, "SELECT a::",
		"INSERT INTO t (id, ", "INSERT INTO t ((SELECT 1 UNION SELECT 2) ON CONFLICT (a) DO UPDATE SET (a, b) = (1, 2), c[1] = 2 RETURNING",
		"SELECT * FROM a, ROWS FROM (f(1), g(", "SELECT * FROM (a JOIN (b JOIN c USING (", "DELETE FROM t USING a, b JOIN c USING (id",
		"SELECT * FROM a JOIN b JOIN (c CROSS JOIN d ON ", "SELECT * FROM a JOIN b ON ((", "SELECT * FROM a JOIN b ON x[1], c JOIN d ON e",
		"CALL s.p(a => 1, ", "SELECT f(VARIADIC b := ARRAY[1, 2], ", "=>", "WITH a AS (SELECT f(), g(",
		"SELECT a.b.*", "SELECT DISTINCT ON (a) *", "SELECT ) *", "SELECT * FROM (a NATURAL JOIN b JOIN c USING (", "RETURNING x, *",
		"DO $$ DECLARE a int := 1; c CURSOR FOR SELECT 1; BEGIN <<l>> FOR i IN 1..2 LOOP a[i] := f(", "DO $$ BEGIN IF a THEN SELECT 1 INTO STRICT a, b.c FROM t; ELSE RAISE NOTICE 'x', 1 USING hint = ",
		"DECLARE a t%ROWTYPE; b ALIAS FOR $9; c CURSOR (d int) IS SELECT 1; e ALIAS FOR; BEGIN FOR x IN c(1) LOOP FOR y IN 1..2 LOOP GET DIAGNOSTICS a = ROW_COUNT, ",
		"CREATE FUNCTION f(IN a int DEFAULT (1), double precision, b OUT numeric(1,2)) RETURNS TABLE (c t, ", "FETCH NEXT FROM a INTO b, c.",
		"BEGIN CASE a WHEN CASE b WHEN 1 THEN 2 END THEN RETURN QUERY EXECUTE a; END CASE; EXCEPTION WHEN x THEN OPEN c FOR ",
		"DROP FUNCTION IF EXISTS s.f(int, ", "GRANT SELECT ON ALL TABLES IN SCHEMA ", "CREATE UNIQUE INDEX i ON ONLY t USING gin (a, lower(b)) INCLUDE (",
		"ALTER TABLE ONLY t ADD COLUMN a int DEFAULT (1) REFERENCES u (b), ALTER c SET DATA TYPE ", "CREATE TABLE t (a int, LIKE b, UNIQUE (a, ",
		"CREATE TABLE t (a int) PARTITION BY RANGE (", "CREATE TRIGGER g BEFORE INSERT ON t EXECUTE FUNCTION ", "VACUUM (FULL", "SELECT CAST(a AS s.",
		"SET LOCAL a.b = ", "SET TIME ZONE ", "ALTER ROLE ALL IN DATABASE d SET a TO ", "ALTER DATABASE", "ALTER SYSTEM RESET a."} {
		f.Add(s, 3)
	}
	f.Fuzz(func(t *testing.T, s string, at int) {
		buf := []rune(s)
		if len(buf) == 0 {
			return
		}
		upTo := min(max(at, 0), len(buf))
		start, end := sqltext.StatementSpan(buf, upTo)
		if from, to, _, ok := sqltext.BodyAt(buf, start, end, upTo); ok && (from > upTo || to < upTo || from < start || to > end) {
			t.Fatalf("body [%d,%d) of %q does not hold %d", from, to, s, upTo)
		}
		// The text as a body's.
		pl := PLStatementAt(buf, 0, len(buf), upTo)
		if pl.Start > upTo || pl.End < upTo {
			t.Fatalf("statement [%d,%d) of %q does not hold %d", pl.Start, pl.End, s, upTo)
		}
		if sc := Tokenize(buf, pl.Start, upTo); sc.State == sqltext.ModeNormal {
			whole := append(slices.Clone(sc.Tokens), Tokenize(buf, upTo, pl.End).Tokens...)
			r := pl.Read(buf, whole, CursorAt(buf, sc, upTo).ReplaceFrom)
			if !slices.IsSortedFunc(r.Tokens, func(a, b Token) int { return a.Start - b.Start }) {
				t.Fatalf("%q at %d: tokens out of order", s, upTo)
			}
			ScopeAt(r.Tokens, upTo)
			TakesValue(r.Tokens)
			ReadsVariables(r.Tokens)
		}
		pl.Variables(buf, PLRoutineAt(buf, 0, upTo))
		prefix := Tokenize(buf, start, upTo)
		CursorAt(buf, prefix, upTo)
		if prefix.State == sqltext.ModeNormal {
			whole := append(prefix.Tokens, Tokenize(buf, upTo, end).Tokens...)
			ScopeAt(whole, upTo)
			CallAt(prefix.Tokens, Tokenize(buf, upTo, end).Tokens)
			NamesProcedure(prefix.Tokens)
			NamesType(prefix.Tokens)
			DDLAt(prefix.Tokens)
			SettingAt(prefix.Tokens)
			NarrowToDMLStatement(whole, upTo)
			StarAt(prefix.Tokens, Tokenize(buf, upTo, end).Tokens, upTo)
		}
	})
}
