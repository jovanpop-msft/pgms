package tui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/gokit/textutil"
	"github.com/radix29/pgms/internal/explain"
	"github.com/radix29/tuikit/containers"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/layout"
)

// plan_compare_panel.go is gossms's PlanComparePanel, SSMS's Compare
// Showplan over two EXPLAIN plans of one query. Two grids rather than two
// plan graphs side by side: a node tile is 28 columns wide (planview's
// graphTileW), a terminal that fits two has no room left for either plan's
// properties, and the question a comparison answers ("what changed") is a
// list, not a picture.
//
// The pairing itself is explain.CompareStatements; nothing here decides what
// counts as a difference.

// planCompareColumns are the node grid's columns. A and B are labelled by the
// panel's title bar rather than in every header: the sources' names are long
// enough to push the numbers off an 80-column pane.
var planCompareColumns = []string{"Node", "Change", "Est cost A", "Est cost B",
	"Est rows A", "Est rows B", "Actual rows A", "Actual rows B", "Differences"}

// planComparePropColumns are the statement-property grid's.
var planComparePropColumns = []string{"Property", "Plan A", "Plan B", ""}

// PlanComparePanel shows one comparison: the statement properties above, the
// paired operator trees below. Everything is computed when built; there is no
// connection and nothing to reload.
type PlanComparePanel struct {
	app    *App
	rect   core.Rect
	title  string
	active bool

	// planA and planB are the two plans; stmtA and stmtB index the statement of
	// each that is compared, which the toolbar's two pickers change.
	planA, planB *explain.Plan
	stmtA, stmtB int

	// sideNames name where A and B came from (a panel, a .json plan file), for
	// the title of a plan openOperator opens.
	sideNames [2]string

	// pickers are the toolbar's two statement selectors, A then B (pcPickA,
	// pcPickB). The row exists only when either plan has a statement to choose
	// (toolRect.H == 1): two selectors with nothing to select would be a row of
	// nothing.
	pickers  controls.ToolRow
	toolRect core.Rect

	diffs []explain.NodeDiff

	props *controls.DataGrid
	ops   *controls.DataGrid
	split *layout.Splitter

	// regions composes the title, the pickers and the two grids either side of
	// split; its stops are the properties (false) and the nodes (true).
	regions *containers.ReportRegions[bool]
}

// The toolbar's picker cells, in layout order.
const (
	pcPickA = iota
	pcPickB
)

// NewPlanComparePanel builds the comparison of two parsed plans. Each side
// starts on its first statement with a plan (firstStatement), and the toolbar's
// pickers move either side independently. Statement N is not paired with
// statement N: two batches differing by one statement would compare unrelated
// queries all the way down, so which statement faces which is the user's call.
func NewPlanComparePanel(app *App, title string, a, b *explain.Plan) *PlanComparePanel {
	p := new(PlanComparePanel{
		app:   app,
		title: title,
		planA: a,
		planB: b,
		stmtA: firstStatement(a),
		stmtB: firstStatement(b),
		props: newTQGrid(app),
		ops:   newTQGrid(app),
		split: layout.NewStackSplitter("─── Nodes ─── " + layout.ResizeHint),
	})
	p.pickers = controls.ToolRow{NoOverflow: true, Cells: []controls.ToolCell{
		{Action: func() { p.showStatementMenu(pcPickA) }},
		{Action: func() { p.showStatementMenu(pcPickB) }},
	}}
	p.pickers.Disabled = p.pickerDisabled
	p.pickers.ReasonOnly = true
	p.pickers.Reason = func(i int) string {
		return fmt.Sprintf("Plan %s has only the one statement", []string{"A", "B"}[i])
	}
	p.pickers.Status = p.app.setStatus
	p.ops.OnMenuItems = p.operatorMenuItems
	p.split.SetRatio(0.4)
	p.compare()
	p.initRegions()
	return p
}

// compare (re)builds both grids from the chosen statement pair. resetGrid, not
// SetData: a new pair is a new row set, but a column the user dragged wider to
// read the Differences cell should stay wide.
func (p *PlanComparePanel) compare() {
	sa, sb := statementAt(p.planA, p.stmtA), statementAt(p.planB, p.stmtB)
	p.diffs = explain.CompareStatements(sa, sb)
	resetGrid(p.props, planComparePropColumns, planComparePropRows(explain.CompareProperties(sa, sb)), 0)
	resetGrid(p.ops, planCompareColumns, planCompareRows(p.diffs), 0)
	p.props.SetStatus(planCompareSummary(p.diffs))
	p.refreshPickerLabels()
}

// firstStatement is the index of the statement a plan is first compared by: the
// first carrying a node tree. Every statement of an EXPLAIN document has one;
// the check keeps a hand-made document from comparing as an empty plan.
func firstStatement(p *explain.Plan) int {
	if p == nil {
		return 0
	}
	for i, st := range p.Statements {
		if st.Root != nil {
			return i
		}
	}
	return 0
}

// statementAt is statement i of p, or nil.
func statementAt(p *explain.Plan, i int) *explain.Statement {
	if p == nil || i < 0 || i >= len(p.Statements) {
		return nil
	}
	return p.Statements[i]
}

// side returns the plan and the chosen statement index behind picker i.
func (p *PlanComparePanel) side(i int) (*explain.Plan, *int) {
	if i == pcPickA {
		return p.planA, &p.stmtA
	}
	return p.planB, &p.stmtB
}

// hasPicker reports whether either plan has a second statement to choose.
func (p *PlanComparePanel) hasPicker() bool {
	return statementCount(p.planA) > 1 || statementCount(p.planB) > 1
}

func statementCount(p *explain.Plan) int {
	if p == nil {
		return 0
	}
	return len(p.Statements)
}

// refreshPickerLabels names each side's statement on its cell: number, count and
// the start of its text, so the pair can be read off the toolbar without opening
// either menu.
//
// Each label is cut to half the row. A toolbar cell that does not fit is not
// drawn at all (ToolRow.NoOverflow), so a long statement on A would take B's
// picker off the row, and the mouse route to B with it.
func (p *PlanComparePanel) refreshPickerLabels() {
	limit := (p.toolRect.W-6)/2 - core.DisplayWidth(" ▾")
	for i, name := range []string{"A", "B"} {
		plan, idx := p.side(i)
		label := fmt.Sprintf("%s: statement %d/%d", name, *idx+1, statementCount(plan))
		if st := statementAt(plan, *idx); st != nil {
			label += " " + core.Truncate(textutil.Collapse(st.Title()), 30)
		}
		if p.toolRect.H == 1 {
			label = core.Truncate(label, max(limit, 1))
		}
		p.pickers.Cells[i].Label = label + " ▾"
	}
	p.layoutPickers()
}

// statementMenuItems lists plan's statements for a picker, marking the one in
// force. A statement with no node tree is listed but withheld with the reason
// as its note: choosing it would compare nothing.
func statementMenuItems(plan *explain.Plan, current int, choose func(int)) []controls.MenuItem {
	if plan == nil {
		return nil
	}
	items := make([]controls.MenuItem, 0, len(plan.Statements))
	for i, st := range plan.Statements {
		text := fmt.Sprintf("%d. %s", i+1, core.Truncate(textutil.Collapse(st.Title()), 60))
		if i == current {
			text = controls.ChoiceMark + text
		}
		hasPlan := st.Root != nil
		items = append(items, controls.MenuItem{
			Label:   text,
			Enabled: func() bool { return hasPlan },
			Note:    "no plan",
			Action:  func() { choose(i) },
		})
	}
	return items
}

// pickerDisabled reports whether picker i is inert: its side has one statement,
// so its menu would offer only the statement already compared.
func (p *PlanComparePanel) pickerDisabled(i int) bool {
	plan, _ := p.side(i)
	return statementCount(plan) < 2
}

// showStatementMenu pops picker i's statement list under its cell.
func (p *PlanComparePanel) showStatementMenu(i int) {
	plan, idx := p.side(i)
	p.pickers.ShowMenu(p.app.contextMenu, i, p.rect, statementMenuItems(plan, *idx, func(s int) { p.chooseStatement(i, s) }))
}

// chooseStatement compares statement s on side i.
func (p *PlanComparePanel) chooseStatement(i, s int) {
	_, idx := p.side(i)
	if *idx == s {
		return
	}
	*idx = s
	p.compare()
}

// stepStatement moves side i to its next (delta 1) or previous (-1) statement
// with a plan, wrapping: the keyboard route to the pickers, '[' ']' for A and
// '{' '}' for B, as planview's '[' ']' step its own statement bar. It reports
// whether the side moved; a side with nothing else to step to declines the key.
func (p *PlanComparePanel) stepStatement(i, delta int) bool {
	plan, idx := p.side(i)
	n := statementCount(plan)
	for k := 1; k < n; k++ {
		s := ((*idx+delta*k)%n + n) % n
		if plan.Statements[s].Root != nil {
			p.chooseStatement(i, s)
			return true
		}
	}
	return false
}

// operatorSide is the side an Enter on the selected node row opens: the side
// of the column the cell cursor is on (" B" columns are B, every other column
// A), or the other side when that one has no such node.
func (p *PlanComparePanel) operatorSide() (side int, n *explain.Node) {
	row, col := p.ops.SelectedCell()
	if row < 0 || row >= len(p.diffs) {
		return pcPickA, nil
	}
	nodes := [2]*explain.Node{p.diffs[row].Left, p.diffs[row].Right}
	side = pcPickA
	if col >= 0 && col < len(planCompareColumns) && strings.HasSuffix(planCompareColumns[col], " B") {
		side = pcPickB
	}
	if nodes[side] == nil {
		side = 1 - side
	}
	return side, nodes[side]
}

// openOperator opens side's plan in its own PlanPanel with node n selected:
// SSMS's way from a compared operator back to the plan it belongs to.
func (p *PlanComparePanel) openOperator(side int, n *explain.Node) {
	if n == nil {
		return
	}
	plan, idx := p.side(side)
	name := []string{"A", "B"}[side]
	title := fmt.Sprintf("Plan %s — %s", name, p.title)
	if p.sideNames[side] != "" {
		title = fmt.Sprintf("Plan %s: %s", name, p.sideNames[side])
	}
	pp := NewPlanPanel(p.app, title, plan)
	pp.planView.SelectNode(*idx, n.ID)
	p.app.panels.SetActiveIndex(p.app.panels.AddPanel(pp))
	p.app.focusPanels()
}

// operatorMenuItems adds the mouse route to openOperator to the node grid's
// cell menu: one entry per side, withheld where that side has no such node.
func (p *PlanComparePanel) operatorMenuItems() []controls.MenuItem {
	row, _ := p.ops.SelectedCell()
	if row < 0 || row >= len(p.diffs) {
		return nil
	}
	d := p.diffs[row]
	item := func(side int, n *explain.Node) controls.MenuItem {
		return controls.MenuItem{
			Label:   fmt.Sprintf("Open Plan %s at Node", []string{"A", "B"}[side]),
			Action:  func() { p.openOperator(side, n) },
			Enabled: func() bool { return n != nil },
			Note:    "not in this plan",
		}
	}
	return []controls.MenuItem{item(pcPickA, d.Left), item(pcPickB, d.Right)}
}

// planCompareSummary counts what the comparison found, so a screen of "Same" is
// not mistaken for one plan shown twice.
func planCompareSummary(diffs []explain.NodeDiff) string {
	var changed, only int
	for _, d := range diffs {
		switch d.Kind {
		case explain.ChangeDifferent:
			changed++
		case explain.ChangeOnlyLeft, explain.ChangeOnlyRight:
			only++
		}
	}
	if changed == 0 && only == 0 {
		return fmt.Sprintf("%d nodes, no differences", len(diffs))
	}
	return fmt.Sprintf("%d nodes — %d changed, %d in one plan only", len(diffs), changed, only)
}

// planComparePropRows renders the statement-property comparison, marking the
// rows that moved: the grid draws no colour, so the marker column is what a user
// scans down.
func planComparePropRows(props []explain.PropDiff) [][]string {
	rows := make([][]string, 0, len(props))
	for _, p := range props {
		marker := ""
		if p.Different {
			marker = "◆"
		}
		rows = append(rows, []string{p.Name, p.Left, p.Right, marker})
	}
	return rows
}

// planCompareRows renders the paired nodes. The node column is indented
// by tree depth, which keeps two adjacent lines readable as parent and child
// once the pairing has reordered them.
func planCompareRows(diffs []explain.NodeDiff) [][]string {
	return slicex.Map(diffs, func(d explain.NodeDiff) []string {
		return []string{
			strings.Repeat("  ", d.Depth) + nodeLabel(d.Node()),
			d.Kind.String(),
			nodeCost(d.Left), nodeCost(d.Right),
			nodeEstRows(d.Left), nodeEstRows(d.Right),
			nodeActualRows(d.Left), nodeActualRows(d.Right),
			strings.Join(d.Changes, "; "),
		}
	})
}

// nodeLabel names a node as the plan tree and EXPLAIN's text do
// (explain.Node.Label: the operation, the index, what it reads).
func nodeLabel(n *explain.Node) string {
	if n == nil {
		return ""
	}
	return n.Label()
}

// nodeCost, nodeEstRows and nodeActualRows render one side of a comparison
// row as EXPLAIN writes the figures, or a dash where that side has no node
// (or, for actual rows, was not analyzed); an empty cell would read as a
// zero cost rather than an absent node.
func nodeCost(n *explain.Node) string {
	if n == nil {
		return "-"
	}
	return fmt.Sprintf("%.2f", n.TotalCost)
}

func nodeEstRows(n *explain.Node) string {
	if n == nil {
		return "-"
	}
	return fmt.Sprintf("%.0f", n.PlanRows)
}

func nodeActualRows(n *explain.Node) string {
	if n == nil || !n.Analyzed {
		return "-"
	}
	return explain.FormatCount(n.ActualRowsTotal())
}

// Title returns the panel's tab title (Panel interface).
func (p *PlanComparePanel) Title() string { return p.title }

// SetActive marks this panel focused (Activatable interface).
func (p *PlanComparePanel) SetActive(v bool) {
	p.active = v
	p.regions.Focus(v)
}

// initRegions composes the panel (gossms's PlanComparePanel.initRegions). The
// picker row exists only when a plan has a statement to choose, and yields to
// the grids on a panel with no line to spare.
func (p *PlanComparePanel) initRegions() {
	props, ops := &containers.ReportNode{Child: p.props}, &containers.ReportNode{Child: p.ops}
	pickerRows := 0
	if p.hasPicker() {
		pickerRows = 1
	}
	p.regions = containers.NewReportRegions(&containers.ReportNode{Rows: 1,
		First: &containers.ReportNode{Paint: func(s tcell.Screen, r core.Rect) {
			layout.DrawTitleBar(s, r, p.title, p.active, "")
		}},
		Second: &containers.ReportNode{Rows: pickerRows, ShowAbove: 1,
			First: &containers.ReportNode{Tools: &p.pickers, Menu: p.app.contextMenu,
				Place: func(r core.Rect) { p.toolRect = r }},
			Second: &containers.ReportNode{Splitter: p.split, First: props, Second: ops}},
	}, containers.ReportStop[bool]{Node: props}, containers.ReportStop[bool]{ID: true, Node: ops})
	p.regions.FocusOnWheel = true
	p.regions.BeforeKey = p.handleCompareKey
	p.regions.Wrap = p.app.explorerHidden
}

// CancelMouseDrag implements core.DragCanceller.
func (p *PlanComparePanel) CancelMouseDrag() { p.regions.CancelMouseDrag() }

// FocusEntry implements core.FocusEntrant: Tab from Object Explorer enters
// the first grid, Shift+Tab the last (gossms 2b5ebf9).
func (p *PlanComparePanel) FocusEntry(reverse bool) { p.regions.FocusEntry(reverse) }

// SetBounds positions the title bar, the pickers and the two grids either side
// of the splitter.
func (p *PlanComparePanel) SetBounds(x, y, w, h int) {
	p.regions.SetBounds(x, y, w, h)
	p.rect = p.regions.Bounds()
	p.refreshPickerLabels() // the labels fit the row, so a new width relabels
}

// layoutPickers places the picker cells on every relabel (which every bounds
// change makes): a click before the next draw is hit-tested against these rects.
func (p *PlanComparePanel) layoutPickers() {
	p.pickers.Layout(p.toolRect, "")
}

// Draw renders the title bar, the pickers and both grids.
func (p *PlanComparePanel) Draw(s tcell.Screen) {
	p.DrawContent(s)
	p.DrawOverlay(s)
}

// DrawContent is Draw without the overlays (layout.LayeredPanel).
func (p *PlanComparePanel) DrawContent(s tcell.Screen) { p.regions.DrawContent(s) }

// DrawOverlay draws the grids' popups, last, over both grids: a cell's
// context menu or value popup is drawn outside the grid's own rect, and
// without this a right-click's menu is invisible while still eating every
// key until Escape.
func (p *PlanComparePanel) DrawOverlay(s tcell.Screen) { p.regions.DrawOverlay(s) }

// HandleKey offers an open popup the key, then the statement keys and Enter
// (handleCompareKey), the splitter's bindings, the focused grid and Tab. Tab
// leaves the panel on the second press: App moves focus out only when the
// panel declines.
func (p *PlanComparePanel) HandleKey(ev *tcell.EventKey) bool { return p.regions.HandleKey(ev) }

// handleCompareKey is the panel's own keys, ahead of the grids'.
func (p *PlanComparePanel) handleCompareKey(ev *tcell.EventKey) bool {
	if ev.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 {
		switch core.EvRune(ev) {
		case '[':
			return p.stepStatement(pcPickA, -1)
		case ']':
			return p.stepStatement(pcPickA, 1)
		case '{':
			return p.stepStatement(pcPickB, -1)
		case '}':
			return p.stepStatement(pcPickB, 1)
		}
	}
	if ev.Key() == tcell.KeyEnter && p.regions.Selected() {
		if side, n := p.operatorSide(); n != nil {
			p.openOperator(side, n)
			return true
		}
	}
	return false
}

// OverlayActive implements layout.OverlayPanel.
func (p *PlanComparePanel) OverlayActive() bool { return p.regions.OverlayActive() }

// HandleMouse routes by region: the press claims the gesture, and the release
// reaches every grid and the splitter wherever the pointer ended up.
func (p *PlanComparePanel) HandleMouse(ev *tcell.EventMouse) bool { return p.regions.HandleMouse(ev) }

// FocusedClipboardTarget implements core.ClipboardHost: the grid with the
// keyboard.
func (p *PlanComparePanel) FocusedClipboardTarget() core.ClipboardTarget {
	return p.regions.FocusedClipboardTarget()
}
