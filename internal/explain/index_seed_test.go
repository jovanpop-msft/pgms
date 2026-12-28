package explain

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

func seedPlan(t *testing.T, node string) *Statement {
	t.Helper()
	p, err := Parse([]byte(`[{"Plan": ` + node + `}]`))
	if err != nil {
		t.Fatal(err)
	}
	return p.Statements[0]
}

func TestConditionColumns(t *testing.T) {
	for _, c := range []struct {
		filter string
		want   []string
	}{
		{"(k = 5)", []string{"k"}},
		{"((created > '2026-01-01'::date) AND ((status)::text = 'open'::text))", []string{"status", "created"}},
		{`(("Order Id" = 5) AND (NOT done) AND (note IS NOT NULL))`, []string{"Order Id", "done", "note"}},
		{"((a >= 1) AND (a <= 9) AND (b <> 2))", []string{"a", "b"}},
		{"(at >= '2026-01-01 00:00:00'::timestamp(3) without time zone)", []string{"at"}},
		{"(kind = ANY ('{a,b}'::character varying[]))", []string{"kind"}},
		{"((state = 'x'::app.state) OR (lower(name) ~~ 'a%'::text))", []string{"state", "name"}},
		{"((name COLLATE \"C\") > 'a'::text)", []string{"name"}},
		{"((customer_id = c.id) AND (o.region = $1))", []string{"customer_id", "region"}},
		{"(hashed SubPlan 1)", nil},
		{"(id = (InitPlan 1).col1)", []string{"id"}},
		{"(active = true)", []string{"active"}},
		{"((EXTRACT(year FROM placed) = '2024'::numeric) AND (EXTRACT(epoch FROM (since - at)) > '5'::numeric))", []string{"placed", "since", "at"}},
		{"(EXTRACT(year FROM year) = '2024'::numeric)", []string{"year"}},
		{`(JSON_EXISTS(j, '$."a"' PASSING k AS z) AND (s = 'x'::text))`, []string{"s", "j", "k"}},
		{"", nil},
	} {
		f, _ := json.Marshal(c.filter)
		st := seedPlan(t, fmt.Sprintf(`{"Node Type": "Seq Scan", "Relation Name": "orders", "Alias": "o", "Filter": %s}`, f))
		if got := st.Root.ConditionColumns(); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.filter, got, c.want)
		}
	}
}

// A scan with no condition of its own answers what the joins above compare
// of it; a Bitmap Index Scan answers for the heap scan above it.
func TestConditionColumnsOfOtherNodes(t *testing.T) {
	st := seedPlan(t, `{"Node Type": "Hash Join", "Hash Cond": "(o.customer_id = c.id)", "Join Filter": "(o.placed > c.since)", "Plans": [
		{"Node Type": "Seq Scan", "Parent Relationship": "Outer", "Relation Name": "orders", "Alias": "o"},
		{"Node Type": "Hash", "Parent Relationship": "Inner", "Plans": [
			{"Node Type": "Bitmap Heap Scan", "Parent Relationship": "Outer", "Relation Name": "customers", "Alias": "c",
			 "Recheck Cond": "(region = 3)", "Filter": "(since > 1)", "Plans": [
				{"Node Type": "Bitmap Index Scan", "Parent Relationship": "Outer", "Index Name": "i", "Index Cond": "(region = 3)"}]}]}]}`)
	nodes := st.Nodes()
	if n := nodes[0]; n.Scanned() != nil || n.ConditionColumns() != nil {
		t.Errorf("the join reads %v", n.Scanned())
	}
	if got := nodes[1].ConditionColumns(); !slices.Equal(got, []string{"customer_id", "placed"}) {
		t.Errorf("orders: %q", got)
	}
	if nodes[2].Scanned() != nil {
		t.Error("a Hash reads a table")
	}
	for _, n := range nodes[3:] {
		if n.Scanned() != nodes[3] || !slices.Equal(n.ConditionColumns(), []string{"region", "since"}) {
			t.Errorf("%s: %q", n.NodeType, n.ConditionColumns())
		}
	}
}
