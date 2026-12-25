package cmd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
)

// cells is a row as text, NULL as <nil>.
func cells(row []*string) string {
	var out []string
	for _, c := range row {
		if c == nil {
			out = append(out, "<nil>")
		} else {
			out = append(out, *c)
		}
	}
	return strings.Join(out, "|")
}

func TestStatisticsSets(t *testing.T) {
	cols := []*pgmo.ColumnStatistics{
		// Analyzed alone and with the children: one column, two rows.
		{Number: 1, Column: "id", StatisticsTarget: -1, Visible: true, Analyzed: true, DistinctValues: -1, AvgWidth: 4,
			HistogramBounds: 101, Correlation: 1, HasCorrelation: true},
		{Number: 1, Column: "id", StatisticsTarget: -1, Visible: true, Analyzed: true, Inherited: true,
			NullFraction: 0.15, DistinctValues: -0.15, AvgWidth: 4},
		{Number: 2, Column: "secret", StatisticsTarget: 50},
		{Number: 3, Column: "fresh", StatisticsTarget: -1, Visible: true},
	}
	objects := []*pgmo.StatisticsObject{{OID: 7, Schema: "app", Name: "s", Columns: []string{"id", "Fresh"},
		Expressions: []string{"(id + 1)"}, Kinds: []pgmo.StatisticsKind{pgmo.StatisticsNDistinct, pgmo.StatisticsMCV},
		StatisticsTarget: 10}}
	ext := []*pgmo.ExtendedStatistics{
		{OID: 7, Schema: "app", Name: "s", Visible: true, Built: true, NDistinct: `{"1, 3": 4}`, CommonValues: 3},
		{OID: 8, Schema: "app", Name: "hidden"},
		{OID: 9, Schema: "app", Name: "unbuilt", Visible: true},
	}
	sets, warnings := statisticsSets("app.t", cols, objects, ext)
	var got []string
	for _, set := range sets {
		for _, r := range set.Rows {
			got = append(got, set.Name+": "+cells(r))
		}
	}
	want := []string{
		"columns: 1|id|false|0|4|-1|1|0|101|-1",
		// float4 precision: -0.15, not -0.15000000596046448.
		"columns: 1|id|true|0.15|4|-0.15|<nil>|0|0|-1",
		"columns: 2|secret|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>|50",
		"columns: 3|fresh|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>|<nil>|-1",
		`statistics: app|s|ndistinct, mcv|id, "Fresh", (id + 1)|10|true|false|{"1, 3": 4}|<nil>|3`,
		"statistics: app|hidden|||-1|false|<nil>|<nil>|<nil>|<nil>",
		"statistics: app|unbuilt|||-1|false|<nil>|<nil>|<nil>|<nil>",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Three columns, not four rows; each cause counted apart.
	for i, w := range []string{"1 of 3 columns", "1 statistics object(s) show no statistics",
		"1 column(s) and 1 statistics object(s) have no statistics: never analyzed (ANALYZE app.t"} {
		if len(warnings) != 3 || !strings.Contains(warnings[i], w) {
			t.Errorf("warnings %q: want [%d] to hold %q", warnings, i, w)
		}
	}
	if _, warnings := statisticsSets("app.t", cols[:2], nil, ext[:1]); len(warnings) != 0 {
		t.Errorf("all read: warnings %q, want none", warnings)
	}
}

func TestWalkDependencies(t *testing.T) {
	addr := func(oid pgmo.OID) pgmo.ObjectAddress { return pgmo.ObjectAddress{Catalog: "pg_class", OID: oid} }
	dep := func(oid pgmo.OID, id string) pgmo.Dependency {
		return pgmo.Dependency{Catalog: "pg_class", OID: oid, Type: "view", Identity: id, Kind: pgmo.DependencyNormal}
	}
	role := pgmo.Dependency{Catalog: "pg_authid", OID: 10, Type: "role", Identity: "owner", Kind: pgmo.DependencyOwner, Shared: true}
	// t → a, b, owner; a → b, t (a cycle back); b → c (twice: two columns).
	graph := map[pgmo.ObjectAddress][]pgmo.Dependency{
		addr(1): {dep(2, "a"), dep(3, "b"), role},
		addr(2): {dep(3, "b"), dep(1, "t")},
		addr(3): {dep(4, "c"), dep(4, "c")},
		addr(4): {dep(5, "d")},
	}
	var reads []string
	read := func(_ context.Context, a pgmo.ObjectAddress) ([]pgmo.Dependency, error) {
		if a.IsShared() {
			return nil, fmt.Errorf("read of shared %v", a)
		}
		reads = append(reads, fmt.Sprint(a.OID))
		return graph[a], nil
	}
	root := &pgmo.SearchResult{Catalog: "pg_class", OID: 1, Identity: "t"}
	edges, err := walkDependencies(context.Background(), root, 3, dirUses, read, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := slicex.Map(edges, func(e depEdge) string { return fmt.Sprintf("%d %s→%s", e.level, e.via, e.dep.Identity) })
	// Level 2 lists a's edges back to b and t but follows neither again,
	// and c once for its two edges; the role is listed, never read; depth
	// 3 stops before d's edges.
	want := []string{"1 t→a", "1 t→b", "1 t→owner", "2 a→b", "2 a→t", "2 b→c", "2 b→c", "3 c→d"}
	if !slices.Equal(got, want) || !slices.Equal(reads, []string{"1", "2", "3", "4"}) {
		t.Errorf("edges %q reads %q; want %q reads [1 2 3 4]", got, reads, want)
	}
}
