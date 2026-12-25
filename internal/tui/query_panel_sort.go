package tui

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/gokit/textutil"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/controls"
)

// query_panel_sort.go binds the results grid's native sort requests
// (DataGrid.OnSortRequest) to typed comparison, off-goroutine scheduling and
// per-result order lifetime — gossms's query_panel_sort.go at 538d479 keyed
// by the column's type OID. DataGrid owns the header toggle (a second click
// on the same header reverses), the cell menu's Sort Ascending / Sort
// Descending and installing the permutation. The rows are reordered for
// display only: the set keeps the order the server returned it in, which
// Results To Text and a re-run still show.
//
// A column compares by its kind (query.KindOf): integers and floats by value
// (NaN above every number, as PostgreSQL orders it), numeric exactly by its
// digits (±Infinity and NaN at the ends), money by its amount, dates and
// timestamps by instant whatever offset each cell shows, intervals by length,
// inet, cidr, pg_lsn and tid (ctid) by value (query_panel_sort_values.go), NULL last in
// either direction (as the Details pane's blanks, not as ORDER BY's default),
// everything else as case-insensitive code-point order — not a collation's: é
// sorts after z.

// resultSort is one result set's order: the column, its direction, and perm,
// where perm[i] is the set's index of the i-th row shown.
type resultSort struct {
	col  int
	desc bool
	perm []int
}

// resultSorts is the sort of each set of one result, by tab index. Kept with
// the result it was made for, so a new run drops every sort without each of
// those paths having to.
type resultSorts struct {
	result *query.Result
	byTab  map[int]resultSort
}

// activeSort is the active tab's sort, ok false when it has none.
func (p *QueryPanel) activeSort() (resultSort, bool) {
	if p.sorts.result != p.result || p.result == nil {
		return resultSort{}, false
	}
	s, ok := p.sorts.byTab[p.tabs.ActiveIndex()]
	return s, ok
}

// showResultSet puts set, the active tab's, into the results grid in the
// order picked for it.
func (p *QueryPanel) showResultSet(set query.ResultSet) {
	s, ok := p.activeSort()
	if !ok {
		s.col = -1
	}
	// The set itself, not its Rows: it is the grid's NullSource, which the
	// grid's PermutedSource passes through, so reordered NULLs still draw
	// dimmed.
	p.results.SetSortedView(controls.GridData{Columns: set.Columns, Rows: set, Sortable: true},
		s.col, s.desc, s.perm)
	if p.sorting() {
		// A second header click while a large set sorts reverses the order
		// being produced, not the one shown.
		p.results.SetPendingSort(p.sortRunKey.col, p.sortRunKey.desc)
	}
	p.results.SetColumnAlignments(resultColumnAligns(set))
}

// sortSyncRows is the largest set sortResultSet orders on the UI goroutine.
// gossms measured a million rows at 1.1 s by an int column and 1.8 s by a
// text one; below this it is tens of milliseconds, and a "Sorting..." flash
// would cost more than it saves.
const sortSyncRows = 100_000

// sortRunKey is what a sort off the UI goroutine is producing: the order of
// one tab of one result.
type sortRunKey struct {
	result   *query.Result
	tab, col int
	desc     bool
}

// sorting reports whether a sort of the active tab is running off the UI
// goroutine right now.
func (p *QueryPanel) sorting() bool {
	k := p.sortRunKey
	return !p.sortRun.Idle() && k.result == p.result && k.tab == p.tabs.ActiveIndex()
}

// setResultSort orders the active set by col, remembered for its tab: in
// place when small, otherwise off the UI goroutine, applied when it lands if
// the result is still the one on screen. A newer sort supersedes one in
// flight. Only a grid tab in Results To Grid is sortable: the others have no
// header to click.
func (p *QueryPanel) setResultSort(col int, desc bool) {
	set, ok := p.activeResultSet()
	if !ok || p.resultsMode == ResultsModeText || col < 0 || col >= len(set.Columns) {
		return
	}
	key := sortRunKey{result: p.result, tab: p.tabs.ActiveIndex(), col: col, desc: desc}
	if len(set.Rows) <= sortSyncRows {
		p.sortRun.Abandon()
		perm, _ := sortResultSet(context.Background(), set, col, desc)
		p.applyResultSort(key, perm)
		return
	}
	// Rooted at Background: the rows are in memory, and a disconnect leaves
	// them worth sorting.
	ctx, token := p.sortRun.Begin(context.Background())
	p.sortRunKey = key
	repair := func() {
		if p.sortRun.Done(token) && p.result == key.result && p.tabs.ActiveIndex() == key.tab {
			p.results.SetPendingSort(-1, false)
		}
	}
	p.app.safegoRepair("sorting results", repair, func() {
		perm, err := sortResultSet(ctx, set, col, desc)
		p.app.postAndWake(func() {
			if !p.sortRun.Done(token) || p.result != key.result {
				return
			}
			if err != nil {
				if p.tabs.ActiveIndex() == key.tab {
					p.results.SetPendingSort(-1, false)
				}
				return
			}
			p.applyResultSort(key, perm)
		})
	})
}

// applyResultSort remembers perm as key's tab's order and, when that tab is
// the one on screen in Results To Grid, shows it, keeping the cursor on the
// row it was on (not on its old index, which now holds another row), the
// scroll and the dragged column widths.
func (p *QueryPanel) applyResultSort(key sortRunKey, perm []int) {
	shown := key.tab == p.tabs.ActiveIndex() && p.resultsMode != ResultsModeText
	if p.sorts.result != key.result {
		p.sorts = resultSorts{result: key.result, byTab: make(map[int]resultSort)}
	}
	p.sorts.byTab[key.tab] = resultSort{col: key.col, desc: key.desc, perm: perm}
	if !shown {
		return
	}
	p.results.ApplySort(key.col, key.desc, perm)
}

// resultSortKind is how a column's cells compare.
type resultSortKind uint8

const (
	sortAsText resultSortKind = iota
	// sortAsInt is any number a float64 or int64 holds, floats included.
	sortAsInt
	// sortAsDecimal compares the cell's digits exactly: numeric has up to
	// 131072 digits before the point, far past a float64's 15-17.
	sortAsDecimal
	// sortAsMoney is sortAsDecimal over a money cell's digits (moneyDigits).
	sortAsMoney
	// sortAsInstant compares a date or timestamp by the instant it names, not
	// by its wall time in the offset it shows.
	sortAsInstant
	sortAsInterval
	sortAsInet
	sortAsLSN
	sortAsTID
)

// oidMoney is money's type OID.
const oidMoney = 790

// resultSortKindOf is how a column of type oid compares.
func resultSortKindOf(oid uint32) resultSortKind {
	switch oid {
	case oidDate, oidTimestamp, oidTimestamptz:
		return sortAsInstant
	case oidInterval:
		return sortAsInterval
	case oidInet, oidCIDR:
		return sortAsInet
	case oidLSN:
		return sortAsLSN
	case oidTID:
		return sortAsTID
	case oidMoney:
		return sortAsMoney
	}
	switch query.KindOf(oid) {
	case query.KindNumber:
		// Integers parse as integers and floats as floats (newResultSortKey):
		// one kind, since both are KindNumber.
		return sortAsInt
	case query.KindDecimal:
		return sortAsDecimal
	}
	return sortAsText
}

// resultSortKey is one cell read for sorting, and row the set's index of its
// row. typed is set when the cell read as its column's kind; a cell that does
// not falls back to text, after every typed one. A decimal key is
// decimalSortKey's; an instant key holds Unix seconds in i and the
// nanoseconds in f, an interval's its days and microseconds, a WAL position's
// its two halves, a tid's its block and item; an address's is text (inetSortKey).
type resultSortKey struct {
	null  bool
	typed bool
	kind  resultSortKind
	row   int
	i     int64
	f     float64
	text  string
}

// sortResultSet returns the permutation that orders set by column col,
// stable so rows tied on it keep the server's order between them. ctx is
// checked while the keys are read and once the sort is done; the sort itself
// runs to the end.
//
// The keys are sorted themselves, each carrying its row, rather than a
// permutation indexing into them: gossms measured the indirect way at 2.3 s
// a million rows, the random reads into keys missing the cache.
func sortResultSet(ctx context.Context, set query.ResultSet, col int, desc bool) ([]int, error) {
	kind := sortAsText
	if col < len(set.ColumnOIDs) {
		kind = resultSortKindOf(set.ColumnOIDs[col])
	}
	keys := make([]resultSortKey, len(set.Rows))
	for i, r := range set.Rows {
		if i%textCancelEvery == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if col >= len(r) || set.IsNull(i, col) {
			keys[i] = resultSortKey{null: true, row: i}
			continue
		}
		keys[i] = newResultSortKey(r[col], kind)
		keys[i].row = i
	}
	// Unstable, the row breaking ties: stable at a fraction of
	// SortStableFunc's cost.
	slices.SortFunc(keys, func(a, b resultSortKey) int {
		if c := compareResultSortKeys(a, b, desc); c != 0 {
			return c
		}
		return cmp.Compare(a.row, b.row)
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return slicex.Map(keys, func(k resultSortKey) int { return k.row }), nil
}

func newResultSortKey(cell string, kind resultSortKind) resultSortKey {
	switch kind {
	case sortAsInt:
		if n, err := strconv.ParseInt(cell, 10, 64); err == nil {
			return resultSortKey{typed: true, kind: kind, i: n, f: float64(n)}
		}
		if n, err := strconv.ParseFloat(cell, 64); err == nil {
			if math.IsNaN(n) {
				n = math.Inf(1) // NaN above every number, as PostgreSQL orders it
				return resultSortKey{typed: true, kind: kind, f: n, i: math.MaxInt64}
			}
			return resultSortKey{typed: true, kind: kind, f: n}
		}
	case sortAsMoney:
		return newResultSortKey(moneyDigits(cell), sortAsDecimal)
	case sortAsDecimal:
		if rank, digits, ok := decimalSortKey(cell); ok {
			return resultSortKey{typed: true, kind: kind, i: rank, text: digits}
		}
	case sortAsInstant, sortAsInterval:
		switch cell {
		case "infinity":
			return resultSortKey{typed: true, kind: kind, i: math.MaxInt64}
		case "-infinity":
			return resultSortKey{typed: true, kind: kind, i: math.MinInt64}
		}
		if kind == sortAsInterval {
			if days, usec, ok := intervalSortKey(cell); ok {
				return resultSortKey{typed: true, kind: kind, i: days, f: float64(usec)}
			}
		} else if sec, nsec, ok := instantSortKey(cell); ok {
			return resultSortKey{typed: true, kind: kind, i: sec, f: float64(nsec)}
		}
	case sortAsInet:
		if key, ok := inetSortKey(cell); ok {
			return resultSortKey{typed: true, kind: kind, text: key}
		}
	case sortAsLSN:
		if hi, lo, ok := lsnSortKey(cell); ok {
			return resultSortKey{typed: true, kind: kind, i: hi, f: float64(lo)}
		}
	case sortAsTID:
		if block, item, ok := tidSortKey(cell); ok {
			return resultSortKey{typed: true, kind: kind, i: block, f: float64(item)}
		}
	}
	// ToLower returns an already-lower ASCII cell as is, without allocating.
	return resultSortKey{text: strings.ToLower(cell)}
}

// compareResultSortKeys orders a before b ascending, or the reverse for desc:
// numbers by value (integers exactly: a bigint past 2^53 is not exact as a
// float64), the rest by what their kind reads, then text. NULL sorts last either way, as
// the Details pane's blanks do, so reversing a column doesn't bring every
// NULL to the top.
func compareResultSortKeys(a, b resultSortKey, desc bool) int {
	if a.null || b.null {
		return cmp.Compare(boolRank(a.null), boolRank(b.null))
	}
	c := compareResultValues(a, b)
	if desc {
		return -c
	}
	return c
}

// compareResultValues orders two non-NULL keys ascending.
func compareResultValues(a, b resultSortKey) int {
	switch {
	case a.typed && b.typed:
		switch a.kind {
		case sortAsDecimal:
			if c := cmp.Compare(a.i, b.i); c != 0 || a.i == 0 || a.i == math.MaxInt64 || a.i == math.MinInt64 ||
				a.i == math.MaxInt64-1 {
				return c
			}
			// One sign, one integer length: the digits decide, the larger
			// magnitude the smaller value below zero.
			c := strings.Compare(a.text, b.text)
			if a.i < 0 {
				return -c
			}
			return c
		case sortAsInet:
			return strings.Compare(a.text, b.text)
		case sortAsInstant, sortAsInterval, sortAsLSN, sortAsTID:
			return cmp.Or(cmp.Compare(a.i, b.i), cmp.Compare(a.f, b.f))
		}
		// i is 0 for both outside an integer cell; MaxInt64 marks NaN, which
		// ties Infinity on f.
		if c := cmp.Compare(a.f, b.f); c != 0 {
			return c
		}
		return cmp.Compare(a.i, b.i)
	case a.typed != b.typed:
		return cmp.Compare(boolRank(!a.typed), boolRank(!b.typed))
	}
	return strings.Compare(a.text, b.text)
}

// decimalSortKey reads a numeric cell (-?digits(.digits)?, or NaN,
// Infinity, -Infinity) into a key that orders it exactly. rank is 0 for zero,
// otherwise the integer part's length past its leading zeros, plus one,
// negated below zero: so the sign and then the magnitude's size order two
// cells first; ±Infinity and NaN take the extreme ranks (NaN above Infinity,
// as PostgreSQL sorts it). digits is the cell's digits without its sign,
// leading zeros, trailing fraction zeros or a dot left bare: at one rank the
// dots line up and its bytes order the magnitudes (0.05 < 0.1 < 0.12). ok is
// false when cell is in neither form.
//
// Read once per cell rather than per compare: gossms measured splitting on
// every compare at 3.5 times a float column's sort.
func decimalSortKey(cell string) (rank int64, digits string, ok bool) {
	switch cell {
	case "NaN":
		return math.MaxInt64, "", true
	case "Infinity":
		return math.MaxInt64 - 1, "", true
	case "-Infinity":
		return math.MinInt64, "", true
	}
	neg := strings.HasPrefix(cell, "-")
	s := strings.TrimPrefix(cell, "-")
	intPart, frac, hasDot := strings.Cut(s, ".")
	if !textutil.AllDigits(intPart) || hasDot && !textutil.AllDigits(frac) {
		return 0, "", false
	}
	s = strings.TrimLeft(s, "0")
	if hasDot {
		s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	}
	if s == "" {
		return 0, "", true
	}
	rank = int64(len(strings.TrimLeft(intPart, "0"))) + 1
	if neg {
		rank = -rank
	}
	return rank, s, true
}

// moneyDigits is a money cell's amount in the currency's smallest unit: its
// digits, whatever symbol and separators lc_monetary writes, since every
// value of a column has as many after the point; negative with a minus sign or
// in parentheses.
func moneyDigits(cell string) string {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, cell)
	if strings.ContainsAny(cell, "-(") {
		return "-" + digits
	}
	return digits
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}
