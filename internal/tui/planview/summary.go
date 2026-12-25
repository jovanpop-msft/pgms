package planview

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/explain"
	"github.com/radix29/tuikit/controls"
)

// summaryState is the Summary tab: a native DataGrid over the statement's
// nodes, sorted by its header (summarySource.order).
type summaryState struct {
	grid     *controls.DataGrid
	source   *summarySource
	revision uint64
}

type summaryColumn uint8

const (
	summaryCost summaryColumn = iota
	summaryEstimate
	summaryNode
	summaryObject
	summaryWarnings
	summaryActualRows
	summaryOwnTime
	summaryRowEstimate
)

var summaryHeaders = [...]string{
	"Cost %", "Estimated rows / loop", "Node", "Object", "Warnings",
	"Actual rows (total)", "Own time", "Row estimate",
}

type summaryRowKey struct {
	generation uint64
	statement  int
	nodeID     int
}

// summarySource borrows the installed, immutable plan: one statement's nodes
// in preorder, and the columns the plan has figures for (the actual ones
// only on an analyzed plan, the time only on a timed one).
type summarySource struct {
	generation uint64
	statement  int
	nodes      []*explain.Node
	total      float64
	columns    []summaryColumn
}

func (s *summarySource) Len() int { return len(s.nodes) }

func (s *summarySource) Row(i int) []string {
	row := make([]string, len(s.columns))
	for col, field := range s.columns {
		value := s.value(i, field)
		switch {
		case value.missing:
			row[col] = "—"
		case value.textual || value.display != "":
			row[col] = value.text + value.display
		case field == summaryCost:
			row[col] = strconv.FormatFloat(value.floating, 'f', 1, 64)
		case field == summaryEstimate:
			row[col] = explain.FormatCount(int64(math.Round(value.floating)))
		default:
			row[col] = explain.FormatCount(value.integer)
		}
	}
	return row
}

func (s *summarySource) data() controls.GridData {
	headers := slicex.Map(s.columns, func(field summaryColumn) string { return summaryHeaders[field] })
	return controls.GridData{
		Columns: headers, Rows: s, Sortable: true,
		RowKey: func(i int) any {
			return summaryRowKey{s.generation, s.statement, s.nodes[i].ID}
		},
	}
}

// summaryValue is one cell, typed for sorting: floating or integer orders a
// numeric column, text a textual one; display, when set, is what a numeric
// cell shows (a duration, a row estimate's "49× under").
type summaryValue struct {
	floating float64
	integer  int64
	text     string
	display  string
	textual  bool
	missing  bool
}

// floatIs sorts on the float columns.
func (f summaryColumn) floatIs() bool {
	return f == summaryCost || f == summaryEstimate || f == summaryRowEstimate
}

func (s *summarySource) value(i int, field summaryColumn) summaryValue {
	n := s.nodes[i]
	switch field {
	case summaryCost:
		value := n.Cost(s.total) * 100
		return summaryValue{floating: value, missing: math.IsNaN(value) || math.IsInf(value, 0)}
	case summaryEstimate:
		return summaryValue{floating: n.PlanRows, missing: math.IsNaN(n.PlanRows) || math.IsInf(n.PlanRows, 0)}
	case summaryNode:
		return summaryValue{text: n.DisplayOp(), textual: true}
	case summaryObject:
		text := nodeObject(n)
		return summaryValue{text: text, textual: true, missing: text == ""}
	case summaryWarnings:
		if len(n.Warnings) > 0 {
			return summaryValue{text: n.Warnings[0], textual: true}
		}
	case summaryActualRows:
		if n.Analyzed {
			return summaryValue{integer: n.ActualRowsTotal()}
		}
	case summaryOwnTime:
		if n.Timed() && n.Executed() {
			return summaryValue{integer: int64(n.ExclusiveTime), display: explain.FormatDuration(n.ExclusiveTime)}
		}
	case summaryRowEstimate:
		// Sorted by how far off, either way: the worst estimates first.
		if r, ok := n.EstimateRatio(); ok {
			return summaryValue{floating: n.EstimateFactor(), display: estimateText(r)}
		}
	}
	return summaryValue{missing: true}
}

// order compares typed values without a float64 conversion, and always
// starts from preorder so ties cannot inherit a previous column's ordering.
func (s *summarySource) order(column int, descending bool) []int {
	if column < 0 || column >= len(s.columns) {
		return nil
	}
	field := s.columns[column]
	order := make([]int, len(s.nodes))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int {
		a, b := s.value(i, field), s.value(j, field)
		if a.missing || b.missing {
			if a.missing == b.missing {
				return 0
			}
			if a.missing {
				return 1
			}
			return -1
		}
		if a.textual {
			return controls.CompareTextCells(controls.NewTextCellKey(a.text),
				controls.NewTextCellKey(b.text), descending)
		}
		result := cmp.Compare(a.integer, b.integer)
		if field.floatIs() {
			result = cmp.Compare(a.floating, b.floating)
		}
		if descending {
			return -result
		}
		return result
	})
	return order
}

func (v *PlanView) initSummary() {
	grid := controls.NewDataGrid()
	v.summarySt.grid = grid
	grid.SetFrameEdges(true, true)
	grid.SetFrameBottom(v.frameBottom)
	grid.SetCellCursor(true)
	grid.OnSourceChanging = func() {
		v.releaseSummaryMouse()
		grid.DismissOverlay()
	}
	grid.OnSortRequest = func(column int, descending bool) {
		if source := v.summarySt.source; source != nil {
			grid.ApplySort(column, descending, source.order(column, descending))
		}
	}
	grid.OnMenuItems = func() []controls.MenuItem {
		source, node := v.summarySt.source, v.selectedSummaryNode()
		if node == nil {
			return nil
		}
		generation, statement, id, revision := source.generation, source.statement, node.ID, v.summarySt.revision
		show := func(tab Tab) func() {
			return func() {
				if v.summarySt.revision == revision && v.summaryVisible() &&
					generation == v.generation && statement == v.stmtIdx {
					v.showSummaryOperator(tab, id)
				}
			}
		}
		return []controls.MenuItem{
			{Label: "Show in Plan", Shortcut: "Enter", Action: show(TabPlan)},
			{Label: "Show in Tree", Action: show(TabTree)},
		}
	}
}

func (v *PlanView) rebuildSummaryRows() { v.refreshSummary(false) }

func (v *PlanView) refreshSummary(preserve bool) {
	v.summarySt.revision++
	source := &summarySource{
		generation: v.generation, statement: v.stmtIdx,
		columns: []summaryColumn{summaryCost, summaryEstimate, summaryNode, summaryObject, summaryWarnings},
	}
	if st := v.currentStatement(); st != nil {
		source.nodes, source.total = st.Nodes(), st.TotalCost()
	}
	if st := v.currentStatement(); st != nil && st.Root != nil && st.Root.Analyzed {
		source.columns = append(source.columns, summaryActualRows)
		if slices.ContainsFunc(source.nodes, (*explain.Node).Timed) {
			source.columns = append(source.columns, summaryOwnTime)
		}
		source.columns = append(source.columns, summaryRowEstimate)
	}
	grid, old := v.summarySt.grid, v.summarySt.source
	if preserve && old != nil && old.generation == source.generation &&
		old.statement == source.statement {
		order := grid.Sort()
		data := source.data()
		column := slices.Index(data.Columns, order.Column)
		if column < 0 {
			column, order.Descending = 0, true
		}
		v.summarySt.source = source
		grid.SetSortedViewPreservingView(data, column, order.Descending, source.order(column, order.Descending))
		return
	}
	v.summarySt.source = source
	grid.SetSortedView(source.data(), 0, true, source.order(0, true))
}

func (v *PlanView) selectedSummaryNode() *explain.Node {
	source := v.summarySt.source
	if source == nil || source.generation != v.generation || source.statement != v.stmtIdx {
		return nil
	}
	row := v.summarySt.grid.SourceRow(v.summarySt.grid.SelectedRow())
	if row < 0 || row >= len(source.nodes) {
		return nil
	}
	return source.nodes[row]
}

func (v *PlanView) showSummaryNode(tab Tab) {
	if node := v.selectedSummaryNode(); node != nil {
		v.showSummaryOperator(tab, node.ID)
	}
}

func (v *PlanView) showSummaryOperator(tab Tab, id int) {
	if tab != TabPlan && tab != TabTree {
		return
	}
	v.setActiveTab(tab)
	v.selectNode(id)
	if tab == TabPlan {
		v.ensureTileVisible(id)
	}
}

func (v *PlanView) summaryCaption() string {
	source := v.summarySt.source
	if source == nil {
		return "Node Summary"
	}
	return fmt.Sprintf("Statement %d · %d nodes", source.statement+1, source.Len())
}

func (v *PlanView) summaryVisible() bool {
	return v.plan != nil && v.activeTab() == TabSummary && v.tabs.Rects().Content.W > 0 && v.tabs.Rects().Content.H > 0
}

// Copy is offered only when the host really has a clipboard callback.
func (v *PlanView) syncSummaryCopyHook() {
	v.summarySt.grid.OnCopyRequest = v.OnCopyRequest
}
