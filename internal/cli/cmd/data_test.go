package cmd

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/query"
)

// probeSession answers Parse: a statement naming one in refuse is refused with its
// SQLSTATE, anything else accepted.
type probeSession struct {
	Session
	refuse map[string]string // expression → SQLSTATE
	parsed []string
}

func (s *probeSession) Parse(_ context.Context, script string, _ ...query.Option) *query.Result {
	s.parsed = append(s.parsed, script)
	expr := strings.TrimPrefix(strings.SplitN(script, "\n", 2)[0], "SELECT ")
	for part, code := range s.refuse {
		if strings.Contains(expr, part) {
			return &query.Result{Messages: []query.Message{{IsError: true, Err: &pgconn.PgError{Code: code, Message: "no"}}}}
		}
	}
	return &query.Result{}
}

func TestProbeAggregates(t *testing.T) {
	cols := []*pgmo.Column{{Name: "id"}, {Name: "Flag"}, {Name: "b"}, {Name: "p"}}
	sess := &probeSession{refuse: map[string]string{
		`min("Flag")`: undefinedFunction, `char_length("Flag")`: undefinedFunction, `octet_length("Flag")`: undefinedFunction,
		"char_length(id)": undefinedFunction, "octet_length(id)": undefinedFunction,
		"min(b)": undefinedFunction, "bool_and(b)": undefinedFunction, "char_length(b)": undefinedFunction,
		// A point[]: min(p) prepares, and fails on two values.
		"count(DISTINCT p)": undefinedFunction, "bool_and(p)": undefinedFunction,
		"char_length(p)": undefinedFunction, "octet_length(p)": undefinedFunction,
	}}
	got, err := probeAggregates(context.Background(), sess, cols, "app.t")
	if err != nil {
		t.Fatal(err)
	}
	want := []profileAgg{
		{distinct: true, min: "min", max: "max"},
		{distinct: true, min: "bool_and", max: "bool_or"},
		{distinct: true, length: "octet_length"},
		{},
	}
	for i, pc := range got {
		if pc.agg != want[i] {
			t.Errorf("%s: %+v, want %+v", pc.col.Name, pc.agg, want[i])
		}
	}
	// A fallback is asked only after a refusal: id's min/max holds, so no
	// bool_and(id).
	if slices.ContainsFunc(sess.parsed, func(s string) bool { return strings.HasPrefix(s, "SELECT bool_and(id)") }) {
		t.Errorf("bool_and(id) probed: %q", sess.parsed)
	}

	// Any other refusal fails the profile: the role may not read the table.
	sess = &probeSession{refuse: map[string]string{"count": "42501"}}
	_, err = probeAggregates(context.Background(), sess, cols[:1], "app.t")
	if e, ok := err.(*output.Error); !ok || e.Code != output.CodePermissionDenied || !strings.Contains(e.Hint, "SELECT on it") {
		t.Errorf("err %v", err)
	}
}

func TestProfileStatement(t *testing.T) {
	cols := []profiledColumn{
		{col: &pgmo.Column{Name: "Note"}, agg: profileAgg{distinct: true, min: "min", max: "max", length: "char_length"}},
		{col: &pgmo.Column{Name: "p"}},
	}
	got := profileStatement(cols, "app.t", fragments{where: "x > 1"})
	want := `SELECT count(*) AS rows,
    count(*) - count("Note") AS nulls_0,
    count(DISTINCT "Note") AS distinct_0,
    min("Note") AS min_0,
    max("Note") AS max_0,
    min(char_length("Note")) AS min_len_0,
    max(char_length("Note")) AS max_len_0,
    count(*) - count(p) AS nulls_1
FROM app.t
WHERE (x > 1
)`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if res, err := checkOneRead(got); err != nil {
		t.Errorf("the profile's own SELECT refused: %v %v", err, res.Fields)
	}
	tv := topValuesStatement(cols[0].col, 5, "app.t", fragments{})
	if want := "SELECT \"Note\" AS value, count(*) AS count\nFROM app.t\nGROUP BY \"Note\"\nORDER BY count(*) DESC, 1\nLIMIT 5"; tv != want {
		t.Errorf("top values\n%s", tv)
	}
	if res, err := checkOneRead(tv); err != nil {
		t.Errorf("the top values SELECT refused: %v %v", err, res.Fields)
	}
}

// A column named count is not the count: ORDER BY takes a bare name as an
// output column's first, so ties are ordered by position.
func TestTopValuesStatementColumnNamedCount(t *testing.T) {
	got := topValuesStatement(&pgmo.Column{Name: "count"}, 3, "app.t", fragments{})
	if want := "SELECT count AS value, count(*) AS count\nFROM app.t\nGROUP BY count\nORDER BY count(*) DESC, 1\nLIMIT 3"; got != want {
		t.Errorf("top values:\n%s\nwant\n%s", got, want)
	}
}

func TestProfileSet(t *testing.T) {
	cols := []profiledColumn{
		{col: &pgmo.Column{Name: "a", Type: "integer"}, agg: profileAgg{distinct: true, min: "min", max: "max"}},
		{col: &pgmo.Column{Name: "j", Type: "json"}},
	}
	rs := query.ResultSet{
		Columns: []string{"rows", "nulls_0", "distinct_0", "min_0", "max_0", "nulls_1"},
		Rows:    [][]string{{"8", "2", "3", "NULL", "9", "8"}},
	}
	rs.MarkNull(0, 3)
	set, err := profileSet(cols, []*query.Result{{Sets: []query.ResultSet{rs}}})
	if err != nil {
		t.Fatal(err)
	}
	text := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	var got []string
	for _, r := range set.Rows {
		cells := slicex.Map(r, text)
		got = append(got, strings.Join(cells, " "))
	}
	want := []string{
		"a integer 8 2 25.00 3 <nil> 9 <nil> <nil>",
		"j json 8 8 100.00 <nil> <nil> <nil> <nil> <nil>",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if p := nullPct(ptr("0"), ptr("0")); p != nil {
		t.Errorf("null_pct of no rows %q", *p)
	}
}

func TestMatchColumns(t *testing.T) {
	cols := []*pgmo.Column{{Name: "id"}, {Name: "Order Date"}, {Name: "ID"}}
	names, err := parseColumnList(`ID, "Order Date", "ID"`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := matchColumns(names, cols, "app.t")
	if err != nil || len(got) != 3 || got[0] != cols[0] || got[1] != cols[1] || got[2] != cols[2] {
		t.Fatalf("%v %v", got, err)
	}
	if s := selectList(got); s != `id, "Order Date", "ID"` {
		t.Errorf("select list %s", s)
	}
	if _, err := matchColumns([]string{"id", "id"}, cols, "app.t"); err == nil || !strings.Contains(err.Error(), "named twice") {
		t.Errorf("twice: %v", err)
	}
	_, err = matchColumns([]string{"order"}, cols, "app.t")
	if e, ok := err.(*output.Error); !ok || e.Code != output.CodeNotFound || !strings.Contains(e.Hint, `"Order Date"`) {
		t.Errorf("not found: %v", err)
	}
}
