package tui

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/query"
)

// sortTestQueryPanel shows two result sets: the first typed, with a NULL in each
// column, the second a one-column set. click presses and releases on a column's
// header cell through the panel's own mouse routing, drawing first as the app
// does between two clicks: the grid sizes the columns that locate the header
// cells in Draw.
func sortTestQueryPanel(t *testing.T) (qp *QueryPanel, click func(col int)) {
	t.Helper()
	a := newTestApp()
	a.cfg.MaxCellLength = config.DefaultMaxCellLength
	qp = NewQueryPanel(a, "Query 1")
	qp.SetBounds(0, 0, 100, 30)
	scr, err := tcell.NewTerminfoScreenFromTty(vt.NewMockTerm(vt.MockOptSize{X: 100, Y: 30}))
	if err != nil {
		t.Fatal(err)
	}
	if err := scr.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(scr.Fini)
	set := query.ResultSet{
		Columns:    []string{"name", "n", "amount"},
		ColumnOIDs: []uint32{25, 20, 1700},
		Rows: [][]string{
			{"beta", "9", "10.50"},
			{"NULL", "100", "2.00"},
			{"Alpha", "NULL", "-3.25"},
			{"gamma", "9007199254740993", "NULL"},
			{"delta", "9007199254740992", "0.10"},
		},
	}
	set.MarkNull(1, 0)
	set.MarkNull(2, 1)
	set.MarkNull(3, 2)
	other := query.ResultSet{Columns: []string{"x"}, ColumnOIDs: []uint32{23},
		Rows: [][]string{{"2"}, {"1"}}}
	qp.setResult(&query.Result{Sets: []query.ResultSet{set, other}}, false)
	return qp, func(col int) {
		qp.Draw(scr)
		b := qp.results.Bounds()
		// Past the row-number gutter: the widest row number plus a pad each side.
		x := b.X + 1 + len(strconv.Itoa(len(qp.result.Sets[qp.tabs.ActiveIndex()].Rows))) + 2
		for i := range col {
			x += qp.results.ColumnWidth(i)
		}
		qp.HandleMouse(tcell.NewEventMouse(x, b.Y, tcell.Button1, tcell.ModNone))
		qp.HandleMouse(tcell.NewEventMouse(x, b.Y, tcell.ButtonNone, tcell.ModNone))
	}
}

func resultsColumn(qp *QueryPanel, col int) []string {
	var out []string
	for i := range len(qp.result.Sets[qp.tabs.ActiveIndex()].Rows) {
		out = append(out, qp.results.Row(i)[col])
	}
	return out
}

// A header click sorts by the column's declared type: integers exactly (two
// bigints a float64 cannot tell apart), decimals by value, text
// case-insensitively, NULL last both ways as in the Details pane. A second click
// reverses it, and the NULL marks move with their rows.
func TestResultsHeaderClickSortsByDeclaredType(t *testing.T) {
	qp, click := sortTestQueryPanel(t)

	click(1)
	if got, want := resultsColumn(qp, 1), []string{"9", "100", "9007199254740992", "9007199254740993", "NULL"}; !slices.Equal(got, want) {
		t.Fatalf("bigint ascending = %v, want %v", got, want)
	}
	if !qp.results.IsNull(4, 1) || qp.results.IsNull(0, 1) {
		t.Error("the NULL mark did not move with its row")
	}
	if col, desc := qp.results.SortIndicator(); col != 1 || desc {
		t.Errorf("indicator = (%d, %v), want (1, false)", col, desc)
	}
	click(1)
	if got, want := resultsColumn(qp, 1), []string{"9007199254740993", "9007199254740992", "100", "9", "NULL"}; !slices.Equal(got, want) {
		t.Fatalf("bigint descending = %v, want %v", got, want)
	}

	click(2)
	if got, want := resultsColumn(qp, 2), []string{"-3.25", "0.10", "2.00", "10.50", "NULL"}; !slices.Equal(got, want) {
		t.Errorf("decimal ascending = %v, want %v", got, want)
	}
	click(0)
	if got, want := resultsColumn(qp, 0), []string{"Alpha", "beta", "delta", "gamma", "NULL"}; !slices.Equal(got, want) {
		t.Errorf("nvarchar ascending = %v, want %v", got, want)
	}
	if got := qp.result.Sets[0].Rows[0][0]; got != "beta" {
		t.Errorf("the result set itself was reordered: row 0 is %q", got)
	}
}

// The cursor stays on the row it was on, not on its old index.
func TestResultsSortKeepsTheCursorOnItsRow(t *testing.T) {
	qp, click := sortTestQueryPanel(t)
	qp.results.SetSelectedCell(4, 2) // delta
	click(0)
	r, c := qp.results.SelectedCell()
	if got := qp.results.Row(r)[0]; got != "delta" || c != 2 {
		t.Errorf("cursor on %q col %d after sorting, want delta col 2", got, c)
	}
}

// Each tab keeps its own sort across a tab switch, and a new run drops them all.
func TestResultsSortIsPerTabAndPerRun(t *testing.T) {
	qp, click := sortTestQueryPanel(t)
	click(0)

	qp.tabs.SetActiveIndex(1)
	if got := resultsColumn(qp, 0); !slices.Equal(got, []string{"2", "1"}) {
		t.Errorf("second set = %v, want the server's order", got)
	}
	if col, _ := qp.results.SortIndicator(); col != -1 {
		t.Errorf("second set shows a sort indicator on column %d", col)
	}
	qp.tabs.SetActiveIndex(0)
	if got := resultsColumn(qp, 0); got[0] != "Alpha" {
		t.Errorf("first set back = %v, want it still sorted", got)
	}
	if col, _ := qp.results.SortIndicator(); col != 0 {
		t.Errorf("first set back: indicator on column %d, want 0", col)
	}

	qp.setResult(&query.Result{Sets: []query.ResultSet{{Columns: []string{"name"},
		Rows: [][]string{{"b"}, {"a"}}}}}, false)
	if got := resultsColumn(qp, 0); !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("a new run = %v, want the server's order", got)
	}
}

// The cell menu's Sort items sort the cursor's column, the current order's
// withheld.
func TestResultsSortMenuItems(t *testing.T) {
	qp, _ := sortTestQueryPanel(t)
	qp.results.SetSelectedCell(0, 2)
	items := qp.results.SortMenuItems()
	if len(items) != 2 {
		t.Fatalf("menu items = %d, want 2", len(items))
	}
	items[1].Action() // Sort Descending
	if got := resultsColumn(qp, 2); got[0] != "10.50" || got[4] != "NULL" {
		t.Errorf("amount descending = %v", got)
	}
	if items[1].Enabled() || !items[0].Enabled() {
		t.Error("Sort Descending still enabled on the column sorted descending")
	}
}

// A set too large to sort on the UI goroutine says so on the status line and is
// shown sorted once the run lands. A second click while it runs — after a tab
// switch reinstalled the view — reverses the order being produced, superseding
// the first run (gossms 538d479).
func TestResultsSortsALargeSetOffTheUIGoroutine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp()
		qp := NewQueryPanel(a, "Query 1")
		defer qp.Close()
		qp.SetBounds(0, 0, 80, 24)
		set := query.ResultSet{Columns: []string{"n"}, ColumnOIDs: []uint32{23}}
		for r := range sortSyncRows + 1 {
			set.Rows = append(set.Rows, []string{strconv.Itoa((r * 7919) % (sortSyncRows + 1))})
		}
		qp.setResult(&query.Result{Sets: []query.ResultSet{set}}, false)

		qp.results.SortByColumn(0)
		if !qp.sorting() || !strings.Contains(qp.resultsStatusText(), "Sorting...") {
			t.Fatalf("status while sorting = %q, want it to say so", qp.resultsStatusText())
		}
		qp.tabs.SetActiveIndex(qp.messagesTabIndex())
		qp.tabs.SetActiveIndex(0)
		qp.results.SortByColumn(0) // reverses the restored order in flight
		synctest.Wait()
		a.drainPending()
		if !qp.sortRun.Idle() {
			t.Fatal("the latest completed sort retained its busy latch")
		}

		if got := qp.results.Row(0)[0]; got != strconv.Itoa(sortSyncRows) {
			t.Errorf("first row = %s, want the largest value (descending)", got)
		}
		if col, desc := qp.results.SortIndicator(); col != 0 || !desc {
			t.Errorf("indicator = (%d, %v), want (0, true)", col, desc)
		}
		if strings.Contains(qp.resultsStatusText(), "Sorting") {
			t.Errorf("status after the sort landed = %q, still sorting", qp.resultsStatusText())
		}

		// A new run drops a successful completion already queued for the old result.
		qp.results.SortByColumn(0)
		synctest.Wait()
		qp.clearResults()
		if qp.sorts.result != nil || len(qp.sorts.byTab) != 0 || qp.sortRunKey.result != nil {
			t.Fatal("clearing results retained the previous sorted result")
		}
		small := &query.Result{Sets: []query.ResultSet{{Columns: []string{"n"}, Rows: [][]string{{"2"}, {"1"}}}}}
		qp.setResult(small, false)
		a.drainPending()
		if got := qp.results.Row(0)[0]; got != "2" {
			t.Errorf("the new run shows %q first, want the server's order", got)
		}
		if qp.sorts.result != nil {
			t.Fatal("an obsolete completion restored the retired result's sort cache")
		}
	})
}

// gossms 538d479: two columns of one name (or none) are told apart by
// occurrence, the sort keeps each row's source identity and NULL marks, and a
// tab switch restores the order on the right column.
func TestResultsNativeSortHandlesRepeatedHeadersAndSourceIdentity(t *testing.T) {
	for _, header := range []string{"n", ""} {
		t.Run("header="+header, func(t *testing.T) {
			qp, _ := sortTestQueryPanel(t)
			set := query.ResultSet{
				Columns: []string{header, header}, ColumnOIDs: []uint32{23, 23},
				Rows: [][]string{{"2", "30"}, {"10", "1"}, {"3", "2"}},
			}
			set.MarkNull(0, 0)
			other := qp.result.Sets[1]
			qp.setResult(&query.Result{Sets: []query.ResultSet{set, other}}, false)
			qp.results.SortByColumn(1)
			if got := resultsColumn(qp, 1); !slices.Equal(got, []string{"1", "2", "30"}) {
				t.Fatalf("native custom ascending sort = %v", got)
			}
			if qp.results.SourceRow(2) != 0 || !qp.results.IsNull(2, 0) {
				t.Fatal("custom sorting lost raw row identity or NULL decoration")
			}
			qp.results.SortByColumn(1)
			if got := resultsColumn(qp, 1); !slices.Equal(got, []string{"30", "2", "1"}) {
				t.Fatalf("second repeated header descending = %v", got)
			}
			qp.tabs.SetActiveIndex(1)
			qp.tabs.SetActiveIndex(0)
			if col, desc := qp.results.SortIndicator(); col != 1 || !desc ||
				qp.results.Row(0)[1] != "30" {
				t.Fatal("restoring a result tab lost its prepared order or repeated-header identity")
			}
			qp.results.SortByColumn(0)
			if got := resultsColumn(qp, 0); !slices.Equal(got, []string{"3", "10", "2"}) {
				t.Fatalf("switching repeated headers did not sort numerically with NULL last: %v", got)
			}
			if col, desc := qp.results.SortIndicator(); col != 0 || desc {
				t.Fatal("switching repeated headers reversed the wrong column")
			}
		})
	}
}

// gossms 538d479: an inactive tab's completed sort leaves the tab on screen
// alone and shows when its tab does; Results To Text keeps the server's order
// and the hidden grid takes no sort meanwhile.
func TestResultsNativeSortCompletionKeepsOtherTabsAndTextUnchanged(t *testing.T) {
	qp, _ := sortTestQueryPanel(t)
	key := sortRunKey{result: qp.result, tab: 0, col: 1}
	qp.tabs.SetActiveIndex(1)
	qp.applyResultSort(key, []int{0, 1, 4, 3, 2})
	if got := resultsColumn(qp, 0); !slices.Equal(got, []string{"2", "1"}) {
		t.Fatal("an inactive result's sort changed the active tab")
	}
	qp.tabs.SetActiveIndex(0)
	if got := resultsColumn(qp, 1); !slices.Equal(got, []string{"9", "100", "9007199254740992", "9007199254740993", "NULL"}) {
		t.Fatalf("an inactive result's completed sort was not restored: %v", got)
	}
	qp.SetResultsMode(ResultsModeText)
	text := qp.resultsText.Text()
	if gamma, delta := strings.Index(text, "gamma"), strings.Index(text, "delta"); gamma < 0 || delta <= gamma {
		t.Fatalf("Results To Text lost rows or adopted the grid's display permutation:\n%s", text)
	}
	before := qp.results.Sort()
	qp.results.SortByColumn(0)
	if qp.results.Sort() != before || qp.resultsText.Text() != text {
		t.Fatal("the hidden grid accepted a sort while Results To Text was active")
	}
	qp.SetResultsMode(ResultsModeGrid)
	if qp.results.Row(2)[0] != "delta" {
		t.Fatal("switching from text lost the cached grid order")
	}
}

// sortedColumn sorts a one-column set of type oid ascending and returns the
// cells in the order shown.
func sortedColumn(t *testing.T, oid uint32, cells ...string) []string {
	t.Helper()
	set := query.ResultSet{Columns: []string{"c"}, ColumnOIDs: []uint32{oid}}
	for _, c := range cells {
		set.Rows = append(set.Rows, []string{c})
	}
	perm, err := sortResultSet(t.Context(), set, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	return slicex.Map(perm, func(r int) string { return cells[r] })
}

// numeric cells compare by their digits, exactly: values a float64 rounds to
// one still order, equal values written differently (-0, trailing fraction
// zeros) tie, keeping the server's order, and ±Infinity and NaN take the ends
// (NaN last, as PostgreSQL sorts it).
func TestResultsSortComparesNumericExactly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cells []string
		want  []string
	}{
		{"38 digits",
			[]string{"99999999999999999999999999999999999999", "99999999999999999999999999999999999998", "-99999999999999999999999999999999999999", "-99999999999999999999999999999999999998"},
			[]string{"-99999999999999999999999999999999999999", "-99999999999999999999999999999999999998", "99999999999999999999999999999999999998", "99999999999999999999999999999999999999"}},
		{"scale 3",
			[]string{"10.000", "-0.500", "9.999", "0.050", "-12.000", "0.100", "0.000", "-0.000", "0.120"},
			[]string{"-12.000", "-0.500", "0.000", "-0.000", "0.050", "0.100", "0.120", "9.999", "10.000"}},
		{"special values",
			[]string{"NaN", "1", "Infinity", "-Infinity", "-1e5", "0"},
			[]string{"-Infinity", "0", "1", "Infinity", "NaN", "-1e5"}},
	} {
		if got := sortedColumn(t, 1700, tc.cells...); !slices.Equal(got, tc.want) {
			t.Errorf("%s ascending = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// float8 cells compare by value, NaN above Infinity as PostgreSQL has it.
func TestResultsSortComparesFloats(t *testing.T) {
	got := sortedColumn(t, 701, "NaN", "1.5", "Infinity", "-Infinity", "-2", "1e-300")
	want := []string{"-Infinity", "-2", "1e-300", "1.5", "Infinity", "NaN"}
	if !slices.Equal(got, want) {
		t.Errorf("float8 ascending = %v, want %v", got, want)
	}
}

// timestamptz cells compare by instant, not by the wall time each shows: a
// zone's DST change (+01 to +02) does not reorder them, and every offset
// form and fraction parses.
func TestResultsSortComparesTimestamptzByInstant(t *testing.T) {
	got := sortedColumn(t, oidTimestamptz,
		"2026-10-25 02:30:00+01",
		"2026-10-25 02:45:00+02",
		"2026-10-25 01:00:00.5+00",
		"2026-10-24 20:00:00-05:30",
		"1890-01-01 00:00:00+00:19:32")
	want := []string{
		"1890-01-01 00:00:00+00:19:32",
		"2026-10-25 02:45:00+02",
		"2026-10-25 01:00:00.5+00",
		"2026-10-25 02:30:00+01",
		"2026-10-24 20:00:00-05:30",
	}
	if !slices.Equal(got, want) {
		t.Errorf("timestamptz ascending =\n%v\nwant\n%v", got, want)
	}
}

// money sorts by its amount, whatever lc_monetary's form.
func TestResultsSortComparesMoney(t *testing.T) {
	for _, cells := range [][]string{
		{"-$1,234.50", "-$2.00", "$0.00", "$0.05", "$9.10", "$10.00", "$1,234.50"},
		{"-1.234,50 €", "-2,00 €", "0,00 €", "9,10 €", "10,00 €", "1.234,50 €"},
		{"($10)", "($9)", "$0", "$9", "$10"},
	} {
		for i := 1; i < len(cells); i++ {
			a, b := newResultSortKey(cells[i-1], sortAsMoney), newResultSortKey(cells[i], sortAsMoney)
			if compareResultSortKeys(a, b, false) >= 0 {
				t.Errorf("%s does not sort before %s", cells[i-1], cells[i])
			}
		}
	}
	if k := resultSortKindOf(oidMoney); k != sortAsMoney {
		t.Errorf("money's kind is %v", k)
	}
}

// The cells whose text order is not their value's come out in the server's
// ORDER BY, copied from pg15 and pg18.
func TestResultsSortMatchesTheServersOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		oid  uint32
		want []string
	}{
		{"timestamptz", oidTimestamptz, []string{"-infinity", "0044-03-15 00:00:00+00 BC", "0043-03-15 00:00:00+00 BC",
			"2024-01-01 00:00:00+00", "2024-01-01 00:00:00.5+00", "10000-01-01 00:00:00+00", "infinity"}},
		{"timestamp", oidTimestamp, []string{"-infinity", "0044-03-15 00:00:00 BC", "0043-03-15 00:00:00 BC",
			"2024-02-29 23:59:59.999999", "10000-01-01 00:00:00", "infinity"}},
		{"date", oidDate, []string{"-infinity", "0044-03-15 BC", "0043-03-15 BC", "2024-01-01", "10000-01-01", "5874897-12-31", "infinity"}},
		{"interval", oidInterval, []string{"-infinity", "-1 days +02:03:04", "-00:00:01", "00:00:00.5", "2 days", "100:00:00",
			"10 days", "1 mon", "29 days 25:00:00", "1 year 2 mons -3 days", "178000000 years", "infinity"}},
		{"inet", oidInet, []string{"10.0.0.5/8", "10.0.0.0/24", "10.0.0.2", "10.0.0.10", "10.1.0.0/16", "192.168.1.1", "::1", "fe80::1/64"}},
		{"pg_lsn", oidLSN, []string{"0/9", "0/10", "9/0", "16/B374D848", "FFFFFFFF/0"}},
		{"tid", oidTID, []string{"(0,2)", "(0,10)", "(2,1)", "(10,1)", "(4294967295,65535)"}},
	} {
		cells := slices.Clone(tc.want)
		slices.Reverse(cells)
		if got := sortedColumn(t, tc.oid, cells...); !slices.Equal(got, tc.want) {
			t.Errorf("%s ascending =\n%v\nwant\n%v", tc.name, got, tc.want)
		}
		for _, cell := range tc.want {
			if k := newResultSortKey(cell, resultSortKindOf(tc.oid)); !k.typed {
				t.Errorf("%s: %q was not read", tc.name, cell)
			}
		}
	}
}

// Cells of another DateStyle or IntervalStyle, or none of the kind's forms, are
// not read as a wrong value: they sort as text.
func TestResultsSortReadsOnlyTheFormsItKnows(t *testing.T) {
	for _, tc := range []struct {
		oid   uint32
		cells []string
	}{
		{oidDate, []string{"", "01/02/2024", "02.01.2024", "2024-13-01", "2024-01-01 BC BC"}},
		{oidTimestamptz, []string{"Mon Jan 01 00:00:00 2024 UTC", "2024-01-01 25:00:00+00", "2024-01-01 "}},
		{oidInterval, []string{"", "P1Y2M", "@ 1 year 2 mons", "1-2 +3", "1:2", "00:00:00.1234567", "x days"}},
		{oidInet, []string{"", "10.0.0", "10.0.0.1/33"}},
		{oidTID, []string{"", "0,1", "(0,1", "(0)", "(4294967296,1)", "(0,65536)"}},
		{oidLSN, []string{"", "16", "16/G", "1FFFFFFFF/0"}},
	} {
		for _, cell := range tc.cells {
			if k := newResultSortKey(cell, resultSortKindOf(tc.oid)); k.typed {
				t.Errorf("type %d: %q read as %+v", tc.oid, cell, k)
			}
		}
	}
}
