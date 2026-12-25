package explain

import (
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
)

// testdata/pg18_compare_a.json and _b.json are EXPLAIN (ANALYZE, BUFFERS,
// SETTINGS, FORMAT JSON) of one join on pg18 (2026-12-12), B with
// enable_hashjoin and enable_bitmapscan off: the orders side is a Bitmap
// Heap Scan over a Bitmap Index Scan in A, an Index Scan in B.

// lines renders a comparison compactly so tests assert the whole shape,
// including line ordering.
func lines(diffs []NodeDiff) []string {
	return slicex.Map(diffs, func(d NodeDiff) string {
		return strings.Repeat(" ", d.Depth) + d.Node().Label() + " [" + d.Kind.String() + "]"
	})
}

func wantLines(t *testing.T, got []NodeDiff, want ...string) {
	t.Helper()
	if have := lines(got); !slices.Equal(have, want) {
		t.Fatalf("comparison:\n%s\nwant:\n%s", strings.Join(have, "\n"), strings.Join(want, "\n"))
	}
}

// fixture builds one node of a hand-made tree.
func fixture(nodeType, rel string, rows float64, children ...*Node) *Node {
	n := &Node{PlanNode: &pgmo.PlanNode{NodeType: nodeType, RelationName: rel, Schema: "s",
		PlanRows: rows, TotalCost: rows}}
	for _, c := range children {
		c.Parent = n
		n.Children = append(n.Children, c)
	}
	return n
}

func TestCompareRealPlans(t *testing.T) {
	a := mustParseFile(t, "testdata/pg18_compare_a.json").Statements[0]
	b := mustParseFile(t, "testdata/pg18_compare_b.json").Statements[0]
	diffs := CompareStatements(a, b)
	wantLines(t, diffs,
		"HashAggregate [Changed]",
		" Nested Loop [Changed]",
		"  Index Scan using customers_pkey on customers c [Same]",
		"  Bitmap Heap Scan on orders o [Only in A]",
		"   Bitmap Index Scan on orders_customer [Only in A]",
		"  Index Scan using orders_customer on orders o [Only in B]",
	)
	// The join changed in cost (its inner side did) but returned the same rows.
	nl := strings.Join(diffs[1].Changes, "; ")
	if !strings.Contains(nl, "Est cost") || strings.Contains(nl, "Actual rows") {
		t.Errorf("Nested Loop changes: %s", nl)
	}

	// Each plan against itself: every node pairs and nothing moved.
	for _, d := range CompareStatements(a, a) {
		if d.Kind != ChangeSame || len(d.Changes) != 0 {
			t.Errorf("%s against itself: %s %v", d.Node().Label(), d.Kind, d.Changes)
		}
	}
}

func TestComparePropertiesRealPlans(t *testing.T) {
	a := mustParseFile(t, "testdata/pg18_compare_a.json").Statements[0]
	b := mustParseFile(t, "testdata/pg18_compare_b.json").Statements[0]
	props := map[string]PropDiff{}
	for _, p := range CompareProperties(a, b) {
		props[p.Name] = p
	}
	check := func(name, left, right string) {
		t.Helper()
		p := props[name]
		if p.Left != left || p.Right != right || p.Different != (left != right) {
			t.Errorf("%s = %q / %q (different %v), want %q / %q", name, p.Left, p.Right, p.Different, left, right)
		}
	}
	check("Top node", "HashAggregate", "HashAggregate")
	check("Nodes", "5", "4")
	check("Actual rows", "20", "20")
	check("Execution time", "8.558 ms", "6.859 ms")
	check("Temp buffers written", "0", "0")
	if s := props["Settings"]; !s.Different || !strings.Contains(s.Right, "enable_hashjoin = off") {
		t.Errorf("Settings: %+v", s)
	}
	// An estimated plan has no actual figures: dashes, not zeros.
	est := mustParseFile(t, "testdata/pg18_estimated.json").Statements[0]
	for _, p := range CompareProperties(est, est) {
		switch p.Name {
		case "Actual rows", "Execution time", "Shared buffers hit":
			if p.Left != "-" {
				t.Errorf("estimated plan's %s = %q, want -", p.Name, p.Left)
			}
		}
	}
}

// An added subtree shows where it was added: after the sibling it follows,
// not at the end.
func TestCompareKeepsAnAddedChildInPlace(t *testing.T) {
	a := &Statement{Root: fixture("Append", "", 3,
		fixture("Seq Scan", "p1", 1), fixture("Seq Scan", "p3", 1))}
	b := &Statement{Root: fixture("Append", "", 3,
		fixture("Seq Scan", "p1", 1), fixture("Seq Scan", "p2", 1), fixture("Seq Scan", "p3", 1))}
	wantLines(t, CompareStatements(a, b),
		"Append [Same]",
		" Seq Scan on s.p1 [Same]",
		" Seq Scan on s.p2 [Only in B]",
		" Seq Scan on s.p3 [Same]",
	)
}

// Estimates move within a tolerance; a real move is named.
func TestCompareEstimateTolerance(t *testing.T) {
	a := &Statement{Root: fixture("Seq Scan", "t", 1000)}
	b := &Statement{Root: fixture("Seq Scan", "t", 1005)}
	if d := CompareStatements(a, b); d[0].Kind != ChangeSame {
		t.Errorf("0.5%% move: %v", d[0].Changes)
	}
	b.Root.PlanRows = 4000
	d := CompareStatements(a, b)
	if d[0].Kind != ChangeDifferent || d[0].Changes[0] != "Est rows 1000 → 4000" {
		t.Errorf("4× move: %s %v", d[0].Kind, d[0].Changes)
	}
}

// A statement without a tree (a utility statement) leaves the other side
// one-sided; nil statements compare as nothing.
func TestCompareMissingSide(t *testing.T) {
	a := &Statement{Root: fixture("Result", "", 1)}
	wantLines(t, CompareStatements(a, &Statement{}), "Result [Only in A]")
	if CompareStatements(nil, a) != nil || CompareProperties(a, nil) != nil {
		t.Error("a nil statement compared as something")
	}
}
