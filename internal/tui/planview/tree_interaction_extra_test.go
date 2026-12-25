package planview

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/explain"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/tuikittest"
)

func treeRowIDs(v *PlanView) []int {
	return slicex.Map(v.treeSt.rows, func(r treeRow) int { return r.node.ID })
}

func rectText(s *tuikittest.Screen, r core.Rect) string {
	var sb strings.Builder
	for y := r.Y; y < r.Bottom(); y++ {
		for x := r.X; x < r.Right(); x++ {
			sb.WriteRune(s.RuneAt(x, y))
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

func findTextInRect(s *tuikittest.Screen, r core.Rect, text string) (int, int, bool) {
	for y := r.Y; y < r.Bottom(); y++ {
		var line strings.Builder
		for x := r.X; x < r.Right(); {
			value, _, width := s.Get(x, y)
			line.WriteString(value)
			x += max(1, width)
		}
		if before, _, found := strings.Cut(line.String(), text); found {
			return r.X + core.DisplayWidth(before), y, true
		}
	}
	return 0, 0, false
}

func firstExpandableNonRoot(t *testing.T, v *PlanView) int {
	t.Helper()
	for i, r := range v.treeSt.rows {
		if i > 0 && len(r.node.Children) > 0 {
			return i
		}
	}
	t.Fatal("fixture has no expandable non-root operator")
	return -1
}

func TestTreeCollapseExpandKeepsSelectionIndexAndRestoresSubtree(t *testing.T) {
	v := newTreeTabView(t)
	idx := firstExpandableNonRoot(t, v)
	id := v.treeSt.rows[idx].node.ID
	v.selectNode(id)
	before := treeRowIDs(v)

	v.HandleKey(namedKey(tcell.KeyLeft))
	if len(v.treeSt.rows) >= len(before) {
		t.Fatalf("Left did not hide descendants: rows %d -> %d", len(before), len(v.treeSt.rows))
	}
	if v.selectedID != id || v.selectedRowIndex() != idx {
		t.Fatalf("collapse moved selection: id %d idx %d, want id %d idx %d", v.selectedID, v.selectedRowIndex(), id, idx)
	}
	v.HandleKey(namedKey(tcell.KeyRight))
	after := treeRowIDs(v)
	if len(after) != len(before) {
		t.Fatalf("expand restored %d rows, want %d", len(after), len(before))
	}
	for i := range after {
		if after[i] != before[i] {
			t.Fatalf("row %d = node %d after re-expand, want %d", i, after[i], before[i])
		}
	}
	if v.selectedID != id || v.selectedRowIndex() != idx {
		t.Fatalf("expand moved selection: id %d idx %d, want id %d idx %d", v.selectedID, v.selectedRowIndex(), id, idx)
	}
}

func TestTreeEndScrollsLastRowIntoViewAndDrawsItSelected(t *testing.T) {
	saved := *theme.Active()
	defer theme.SetPalette(saved)
	theme.SetPalette(theme.Default)
	v := newTreeTabView(t)
	v.SetBounds(0, 0, 120, 8)
	if len(v.treeSt.rows) <= v.operators.surfaceRect.H {
		t.Fatalf("fixture needs scrolling: %d rows, pane height %d", len(v.treeSt.rows), v.operators.surfaceRect.H)
	}
	v.HandleKey(namedKey(tcell.KeyEnd))
	last := len(v.treeSt.rows) - 1
	if v.selectedRowIndex() != last {
		t.Fatalf("End selected row %d, want %d", v.selectedRowIndex(), last)
	}
	_, visibleH := v.treeView().Visible()
	if want := len(v.treeSt.rows) - visibleH; v.treeSt.vp.Y != want {
		t.Fatalf("scroll = %d, want %d (last row on the pane's bottom line)", v.treeSt.vp.Y, want)
	}
	s := tuikittest.NewScreen(120, 8)
	v.Draw(s)
	y := v.operators.surfaceRect.Y + visibleH - 1
	if !strings.Contains(rectText(s, core.Rect{X: v.operators.surfaceRect.X, Y: y, W: v.operators.surfaceRect.W, H: 1}), v.treeSt.rows[last].node.DisplayOp()) {
		t.Fatalf("last operator is not drawn on the bottom tree line\n%s", s.Snapshot())
	}
	if st := s.StyleAt(v.operators.surfaceRect.X, y); st.GetBackground() != tcell.NewRGBColor(0, 122, 204) {
		t.Fatalf("bottom row is not drawn selected: %v", st)
	}
}

func TestTreeMouseAndKeyboardSelectionDriveSamePanes(t *testing.T) {
	v := newTreeTabView(t)
	s := tuikittest.NewScreen(120, 40)

	target := 2
	if len(v.treeSt.rows) <= target {
		t.Fatalf("fixture has %d rows", len(v.treeSt.rows))
	}
	v.Draw(s)
	rootDetails := rectText(s, v.operators.detailsContentRect)

	v.HandleMouse(tcell.NewEventMouse(v.operators.surfaceRect.X+1, v.operators.surfaceRect.Y+target, tcell.Button1, tcell.ModNone))
	v.HandleMouse(tcell.NewEventMouse(v.operators.surfaceRect.X+1, v.operators.surfaceRect.Y+target, tcell.ButtonNone, tcell.ModNone))
	if v.selectedRowIndex() != target {
		t.Fatalf("mouse selected row %d, want %d", v.selectedRowIndex(), target)
	}
	v.Draw(s)
	mouseDetails := rectText(s, v.operators.detailsContentRect)

	v.HandleKey(namedKey(tcell.KeyHome))
	v.HandleKey(namedKey(tcell.KeyDown))
	v.HandleKey(namedKey(tcell.KeyDown))
	if v.selectedRowIndex() != target {
		t.Fatalf("keyboard selected row %d, want %d", v.selectedRowIndex(), target)
	}
	v.Draw(s)
	if got := rectText(s, v.operators.detailsContentRect); got != mouseDetails {
		t.Errorf("details differ between mouse and keyboard selection\nmouse:\n%s\nkey:\n%s", mouseDetails, got)
	}
	if mouseDetails == rootDetails {
		t.Error("details/properties did not change from the root's after selecting another operator")
	}
}

func TestTreeNarrowRedrawKeepsSelectedAndWarningRowStyles(t *testing.T) {
	saved := *theme.Active()
	defer theme.SetPalette(saved)
	theme.SetPalette(theme.Default)
	v := newTreeTabView(t)
	warn := v.treeSt.rows[1].node
	warn.Warnings = []string{"w"}
	s := tuikittest.NewScreen(120, 40)
	for _, w := range []int{120, 50, 24} {
		v.SetBounds(0, 0, w, 40)
		v.Draw(s)
		r := v.operators.surfaceRect
		if st := s.StyleAt(r.X, r.Y); st.GetBackground() != tcell.NewRGBColor(0, 122, 204) {
			t.Fatalf("width %d: selected root lost its style: %v", w, st)
		}
		if st := s.StyleAt(r.X, r.Y+1); st.GetForeground() != theme.Active().Warning {
			t.Fatalf("width %d: warning row lost its foreground: %v", w, st)
		}
	}
}

func newHorizontalTreeView(t *testing.T) *PlanView {
	t.Helper()
	v := newTreeTabView(t)
	root := v.currentStatement().Root
	root.NodeType = "WideOperator_" + strings.Repeat("abcdef", 24) + "_TAIL"
	v.rebuildTreeRows()
	return v
}

func TestTreeHorizontalKeysAndWheelPreserveSelection(t *testing.T) {
	v := newHorizontalTreeView(t)
	r := v.operators.surfaceRect
	s := tuikittest.NewScreen(120, 40)
	v.Draw(s)
	before := rectText(s, core.Rect{X: r.X, Y: r.Y, W: r.W, H: 1})
	details := rectText(s, v.operators.detailsRect)
	selected := v.selectedID
	for _, ev := range []*tcell.EventKey{
		tcell.NewEventKey(tcell.KeyRight, "", tcell.ModShift),
		tcell.NewEventKey(tcell.KeyLeft, "", tcell.ModShift),
	} {
		if !v.HandleKey(ev) {
			t.Fatal("horizontal key was not handled")
		}
		v.Draw(s)
		after := rectText(s, core.Rect{X: r.X, Y: r.Y, W: r.W, H: 1})
		if ev.Key() == tcell.KeyRight && after == before {
			t.Fatal("Shift+Right did not scroll the clipped operator")
		}
		if ev.Key() == tcell.KeyLeft && after != before {
			t.Fatal("Shift+Left did not restore the operator's start")
		}
		if v.selectedID != selected || rectText(s, v.operators.detailsRect) != details {
			t.Fatal("horizontal scrolling changed the selection or Details")
		}
	}
	for _, ev := range []*tcell.EventMouse{
		tcell.NewEventMouse(r.X+1, r.Y, tcell.WheelRight, tcell.ModNone),
		tcell.NewEventMouse(r.X+1, r.Y, tcell.WheelDown, tcell.ModShift),
	} {
		v.HandleKey(tcell.NewEventKey(tcell.KeyLeft, "", tcell.ModShift))
		if !v.HandleMouse(ev) {
			t.Fatal("horizontal wheel was not handled")
		}
		v.Draw(s)
		if rectText(s, core.Rect{X: r.X, Y: r.Y, W: r.W, H: 1}) == before {
			t.Fatal("horizontal wheel did not scroll the operator")
		}
		if v.selectedID != selected {
			t.Fatal("horizontal wheel changed selection")
		}
	}
}

func TestTreeHorizontalBarOwnsDragAndRevealsTail(t *testing.T) {
	v := newHorizontalTreeView(t)
	v.SetBounds(0, 0, 120, 7)
	r := v.operators.surfaceRect
	selected := v.selectedID
	vertical := v.treeSt.vp.Y
	if v.treeView().MaxY() == 0 {
		t.Fatal("fixture needs both scrollbars")
	}
	v.HandleMouse(tcell.NewEventMouse(r.X+r.W/2, r.Bottom()-1, tcell.Button1, tcell.ModNone))
	if z, held := v.operators.drag.Owner(); !held || z != pzTreeBar {
		t.Fatal("horizontal bar did not claim the drag")
	}
	v.HandleMouse(tcell.NewEventMouse(r.Right()+30, r.Y, tcell.Button1, tcell.ModNone))
	s := tuikittest.NewScreen(120, 40)
	v.Draw(s)
	if !strings.Contains(rectText(s, core.Rect{X: r.X, Y: r.Y, W: r.W, H: 1}), "_TAIL") {
		t.Fatalf("horizontal drag did not reveal the operator's end\n%s", s.Snapshot())
	}
	if v.selectedID != selected || v.treeSt.vp.Y != vertical {
		t.Fatal("horizontal bar drag changed the selection or vertical offset")
	}
	v.HandleMouse(tcell.NewEventMouse(r.Right()+30, r.Y, tcell.ButtonNone, tcell.ModNone))
	if _, held := v.operators.drag.Owner(); held {
		t.Fatal("horizontal scrollbar gesture did not end outside the pane")
	}
	v.HandleMouse(tcell.NewEventMouse(r.X+1, r.Y+1, tcell.Button1, tcell.ModNone))
	v.HandleMouse(tcell.NewEventMouse(r.X+1, r.Y+1, tcell.ButtonNone, tcell.ModNone))
	if v.selectedID != v.treeSt.rows[1].node.ID {
		t.Fatal("row click after horizontal scrolling selected the wrong operator")
	}
}

func TestTreeHorizontalScrollSurvivesRelayoutAndResetsForNewPlan(t *testing.T) {
	v := newHorizontalTreeView(t)
	s := tuikittest.NewScreen(120, 40)
	v.HandleKey(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModShift))
	v.Draw(s)
	r := v.operators.surfaceRect
	scrolled := rectText(s, core.Rect{X: r.X, Y: r.Y, W: r.W, H: 1})
	v.SetBounds(0, 0, 120, 40)
	v.Draw(s)
	if got := rectText(s, core.Rect{X: r.X, Y: r.Y, W: r.W, H: 1}); got != scrolled {
		t.Fatal("unchanged bounds reset manual horizontal scrolling")
	}
	v.SetPlan(loadTestPlan(t))
	v.setActiveTab(TabTree)
	v.Draw(s)
	root := v.currentStatement().Root.DisplayOp()
	if !strings.Contains(rectText(s, core.Rect{X: r.X, Y: r.Y, W: r.W, H: 1}), root) {
		t.Fatal("a new plan inherited the previous horizontal offset")
	}
}

func TestTreeHorizontalScrollClampsOnCollapseAndResize(t *testing.T) {
	v := newHorizontalTreeView(t)
	root := v.currentStatement().Root
	root.Children[0].NodeType = root.NodeType
	root.NodeType = "Root"
	v.rebuildTreeRows()
	vp := v.treeView()
	vp.ScrollTo(vp.MaxX(), vp.MaxY())
	if vp.X == 0 {
		t.Fatal("fixture did not overflow horizontally")
	}
	if !v.collapseSelected() {
		t.Fatal("root did not collapse")
	}
	w, h := vp.Visible()
	if vp.X != 0 || vp.Y != 0 || w != v.operators.surfaceRect.W || h != v.operators.surfaceRect.H {
		t.Fatal("collapse left stale offsets or scrollbars")
	}
	v.expandSelected()
	vp.ScrollTo(vp.MaxX(), 0)
	v.SetBounds(0, 0, 800, 40)
	if vp.X != 0 || v.selectedID != root.ID {
		t.Fatal("growing the pane did not clamp the horizontal offset without changing selection")
	}
}

func TestTreeHorizontalScrollHandlesWideGraphemeAtLeftEdge(t *testing.T) {
	v := newTreeTabView(t)
	v.treeSt.rows = []treeRow{{node: pnode(9001, "A界e\u0301_"+strings.Repeat("x", 100), 0)}}
	r := core.Rect{X: 3, Y: 2, W: 18, H: 3}
	v.operators.surfaceRect = r
	v.treeView().ScrollTo(6, 0)
	s := tuikittest.NewScreen(30, 8)
	core.FillRect(s, core.Rect{W: 30, H: 8}, 'Z', theme.StylePanel())
	v.drawTreePane(s)
	if got, _, _ := s.Get(r.X, r.Y); got != " " {
		t.Fatalf("partially scrolled wide character left a fragment: %q", got)
	}
	if got, _, _ := s.Get(r.X+1, r.Y); got != "e\u0301" {
		t.Fatalf("combining grapheme after the wide character = %q", got)
	}
	if s.RuneAt(r.X-1, r.Y) != 'Z' || s.RuneAt(r.Right(), r.Y) != 'Z' || s.RuneAt(r.X, r.Bottom()) != 'Z' {
		t.Fatal("scrolled text or scrollbars escaped the tree pane")
	}
}

func TestTreeSelectionRevealsDeepOperatorHorizontally(t *testing.T) {
	v := newTreeTabView(t)
	leaf := pnode(9001, "DeepOperator", 0)
	n := leaf
	for id := 9002; id < 9030; id++ {
		n = pnode(id, "Parent", 0, n)
	}
	v.currentStatement().Root.Children = []*explain.Node{n}
	v.rebuildTreeRows()
	v.selectNode(leaf.ID)
	s := tuikittest.NewScreen(120, 40)
	v.Draw(s)
	if v.treeSt.vp.X == 0 || !strings.Contains(rectText(s, v.operators.surfaceRect), leaf.NodeType) {
		t.Fatalf("selecting a deep operator did not reveal its title\n%s", s.Snapshot())
	}
	v.HandleKey(namedKey(tcell.KeyHome))
	if v.selectedID != v.currentStatement().Root.ID || v.treeSt.vp.X > 4 {
		t.Fatal("Home did not reveal root title following its expander slot")
	}
}

func TestTreeScrollbarReleaseAfterTabSwitch(t *testing.T) {
	v := newHorizontalTreeView(t)
	r := v.operators.surfaceRect
	v.HandleMouse(tcell.NewEventMouse(r.X+1, r.Bottom()-1, tcell.Button1, tcell.ModNone))
	if !v.treeSt.vp.Dragging() {
		t.Fatal("fixture did not start a scrollbar drag")
	}
	v.setActiveTab(TabPlan)
	v.HandleMouse(tcell.NewEventMouse(r.X, r.Y, tcell.ButtonNone, tcell.ModNone))
	if v.treeSt.vp.Dragging() {
		t.Fatal("switching tabs stranded the tree scrollbar's drag latch")
	}
}

func TestTreeExpandingWideSubtreeKeepsBottomSelectionVisible(t *testing.T) {
	for name, key := range map[string]tcell.Key{"Right": tcell.KeyRight} {
		t.Run(name, func(t *testing.T) {
			v := newTreeTabView(t)
			root := v.currentStatement().Root
			root.NodeType = "Root"
			root.Children = nil
			for id := 100; id < 117; id++ {
				root.Children = append(root.Children, pnode(id, "Short", 0))
			}
			n := root.Children[8]
			n.NodeType = "Expandable"
			n.Children = []*explain.Node{pnode(200, strings.Repeat("Wide", 30), 0)}
			v.treeSt.collapsed[n.ID] = true
			v.rebuildTreeRows()
			v.SetBounds(0, 0, 120, 8)
			v.selectNode(n.ID)
			vp := v.treeView()
			_, beforeH := vp.Visible()
			if vp.MaxX() != 0 || v.selectedRowIndex() != vp.Y+beforeH-1 {
				t.Fatal("fixture must start with the collapsed selection on the last row")
			}
			v.HandleKey(namedKey(key))
			_, h := vp.Visible()
			idx := v.selectedRowIndex()
			if vp.MaxX() == 0 || idx < vp.Y || idx >= vp.Y+h {
				t.Fatal("new horizontal scrollbar covered the expanded selection")
			}
			s := tuikittest.NewScreen(120, 8)
			v.Draw(s)
			y := v.operators.surfaceRect.Y + idx - vp.Y
			if !strings.Contains(rectText(s, core.Rect{X: v.operators.surfaceRect.X, Y: y, W: v.operators.surfaceRect.W, H: 1}), n.NodeType) {
				t.Fatal("expanded selection was not drawn")
			}
			x := v.operators.surfaceRect.X + 4 - v.treeSt.vp.X
			v.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
			v.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
			if !v.treeSt.collapsed[n.ID] {
				t.Fatal("clicking the selected row grabbed the scrollbar instead of collapsing it")
			}
		})
	}
}

func TestTreeSplitterKeepsBottomSelectionAboveNewScrollbar(t *testing.T) {
	v := newTreeTabView(t)
	v.SetBounds(0, 0, 240, 10)
	vp := v.treeView()
	_, h := vp.Visible()
	if vp.MaxX() != 0 || len(v.treeSt.rows) <= h {
		t.Fatal("fixture needs vertical overflow without horizontal overflow")
	}
	id := v.treeSt.rows[h-1].node.ID
	v.selectNode(id)
	r := v.operators.surfaceRect
	v.HandleMouse(tcell.NewEventMouse(r.Right(), r.Y+1, tcell.Button1, tcell.ModNone))
	v.HandleMouse(tcell.NewEventMouse(r.X+30, r.Y+1, tcell.Button1, tcell.ModNone))
	v.HandleMouse(tcell.NewEventMouse(r.X+30, r.Y+1, tcell.ButtonNone, tcell.ModNone))
	_, h = vp.Visible()
	idx := v.selectedRowIndex()
	if vp.MaxX() == 0 || idx < vp.Y || idx >= vp.Y+h || v.selectedID != id {
		t.Fatal("splitter-created scrollbar hid or changed the selection")
	}
}

func TestTreeSingleRowKeepsOperatorAndScrollsWithoutBars(t *testing.T) {
	v := newHorizontalTreeView(t)
	r := core.Rect{X: 3, Y: 2, W: 40, H: 1}
	v.operators.surfaceRect = r
	s := tuikittest.NewScreen(50, 6)
	core.FillRect(s, core.Rect{W: 50, H: 6}, 'Z', theme.StylePanel())
	v.drawTreePane(s)
	if !strings.Contains(rectText(s, r), "WideOperator") {
		t.Fatal("scrollbar consumed the only operator row")
	}
	v.HandleKey(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModShift))
	v.drawTreePane(s)
	if v.treeSt.vp.X == 0 || s.RuneAt(r.X, r.Bottom()) != 'Z' {
		t.Fatal("single-row panning failed or painted outside the pane")
	}
	id := v.treeSt.rows[1].node.ID
	v.treeView().ScrollTo(0, 1)
	v.handleTreeTabMouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.Button1, tcell.ModNone))
	if v.selectedID != id {
		t.Fatal("single-row click grabbed a scrollbar instead of selecting the visible operator")
	}
}

func TestTreeEmptyPaneCannotCaptureHeaderClick(t *testing.T) {
	v := newHorizontalTreeView(t)
	v.operators.surfaceRect = core.Rect{X: 3, Y: 3, W: 40}
	v.treeView()
	before := v.treeSt.vp.X
	ev := tcell.NewEventMouse(5, 2, tcell.Button1, tcell.ModNone)
	if v.handleTreeTabMouse(ev) || v.treeSt.vp.Dragging() || v.treeSt.vp.X != before {
		t.Fatal("an invisible scrollbar captured the metrics-header click")
	}
}

func TestTreeBottomSectionLeavesRoomForAnOperatorAndBar(t *testing.T) {
	v := newHorizontalTreeView(t)
	v.operators.SetBounds(0, 0, 82, 6)
	s := tuikittest.NewScreen(82, 6)
	v.drawTreePane(s)
	if !strings.Contains(rectText(s, v.operators.surfaceRect), "WideOperator") || v.operators.details.Bounds().H == 0 {
		t.Fatal("right Properties left no operator above horizontal bar")
	}
}

func TestTreeNarrowScrollDoesNotSkipText(t *testing.T) {
	for _, input := range []string{"key", "wheel", "shift-wheel"} {
		t.Run(input, func(t *testing.T) {
			v := newTreeTabView(t)
			v.currentStatement().Root = pnode(v.selectedID, "Index Scan", 0)
			v.rebuildTreeRows()
			v.operators.surfaceRect = core.Rect{W: 3, H: 1}
			v.treeView()
			v.treeSt.vp.X = 0
			switch input {
			case "key":
				v.HandleKey(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModShift))
			case "wheel":
				v.handleTreeTabMouse(tcell.NewEventMouse(1, 0, tcell.WheelRight, tcell.ModNone))
			default:
				v.handleTreeTabMouse(tcell.NewEventMouse(1, 0, tcell.WheelDown, tcell.ModShift))
			}
			s := tuikittest.NewScreen(3, 1)
			v.drawTreePane(s)
			if v.treeSt.vp.X != min(core.WheelCells, v.treeView().MaxX()) {
				t.Fatal("narrow panning did not use standard WheelCells step")
			}
		})
	}
}

func TestTreeHiddenSummaryCannotKeepOrAcquireFocus(t *testing.T) {
	for _, height := range []int{6, 7} {
		v := newHorizontalTreeView(t)
		focusSummary(t, v)
		v.SetBounds(0, 0, 120, height)
		v.setActiveTab(TabTree)
		if v.summarySt.grid.Focused() || focusOf(v) != "surface" {
			t.Fatalf("height %d: inactive Summary kept focus", height)
		}
		v.HandleKey(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModShift))
		if v.treeSt.vp.X == 0 {
			t.Fatal("hidden Summary swallowed horizontal Tree navigation")
		}
	}
}

func TestTreeSplitterRevealsDeepTitleWithoutResettingManualPan(t *testing.T) {
	for _, manual := range []bool{false, true} {
		v := newHorizontalTreeView(t)
		if !manual {
			v.selectNode(7)
		} else {
			v.treeView().ScrollTo(v.treeSt.vp.MaxX(), 0)
		}
		before := v.treeSt.vp.X
		r := v.operators.surfaceRect
		v.HandleMouse(tcell.NewEventMouse(r.Right(), r.Y+1, tcell.Button1, tcell.ModNone))
		v.HandleMouse(tcell.NewEventMouse(20, r.Y+1, tcell.Button1, tcell.ModNone))
		v.HandleMouse(tcell.NewEventMouse(20, r.Y+1, tcell.ButtonNone, tcell.ModNone))
		if manual {
			if v.treeSt.vp.X != before {
				t.Fatal("splitter resize undid deliberate horizontal panning")
			}
		} else {
			s := tuikittest.NewScreen(120, 40)
			v.drawTreePane(s)
			firstWord := strings.Fields(v.selectedNode().DisplayOp())[0]
			y := v.operators.surfaceRect.Y + v.selectedRowIndex() - v.treeSt.vp.Y
			if !strings.Contains(rectText(s, core.Rect{X: v.operators.surfaceRect.X, Y: y, W: v.operators.surfaceRect.W, H: 1}), firstWord) {
				t.Fatal("narrowed Tree pane shows only indentation for the selected operator")
			}
		}
	}
}

func TestTreeSplitterReleaseSurvivesTabSwitch(t *testing.T) {
	v := newHorizontalTreeView(t)
	r := v.operators.surfaceRect
	v.HandleMouse(tcell.NewEventMouse(r.Right(), r.Y+1, tcell.Button1, tcell.ModNone))
	v.setActiveTab(TabPlan)
	v.HandleMouse(tcell.NewEventMouse(-1, -1, tcell.ButtonNone, tcell.ModNone))
	v.setActiveTab(TabTree)
	v.HandleMouse(tcell.NewEventMouse(r.X+10, r.Bottom()-1, tcell.Button1, tcell.ModNone))
	if owner, held := v.operators.drag.Owner(); !held || owner != pzTreeBar {
		t.Fatal("inactive splitter's stale drag stole the next scrollbar press")
	}
}

func TestTreeBarUsesActualBottomEdgeWhenSectionDoesNotFit(t *testing.T) {
	for _, shown := range []bool{false, true} {
		v := newHorizontalTreeView(t)
		v.propertiesShown = shown
		v.SetBounds(0, 0, 40, 6)
		if v.operators.surfaceRect != v.tabs.Rects().Content {
			t.Fatal("narrow surface must receive all content width")
		}

		s := tuikittest.NewScreen(40, 6)
		v.Draw(s)
		r := v.operators.surfaceRect
		if got := s.RuneAt(r.Right()-2, r.Bottom()-1); got != '░' {
			t.Fatalf("tree track over frame = %q, want shaded track", got)
		}
	}
}

func TestTreeTwoColumnPaneCanPanToTitle(t *testing.T) {
	v := New()
	if err := v.SetPlanJSON([]byte(twoStatementPlanJSON)); err != nil {
		t.Fatal(err)
	}
	v.SetBounds(0, 0, 20, 5)
	v.setActiveTab(TabTree)
	v.operators.surfaceRect = core.Rect{W: 2, H: 1}
	v.treeView()
	v.treeSt.vp.X = 0
	r := v.operators.surfaceRect
	s := tuikittest.NewScreen(20, 5)
	v.drawTreePane(s)
	var seen strings.Builder
	for range 10 {
		v.HandleKey(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModShift))
		v.drawTreePane(s)
		seen.WriteString(rectText(s, core.Rect{X: r.X, Y: r.Y, W: r.W, H: 1}))
	}
	if v.treeSt.vp.X == 0 || !strings.Contains(seen.String(), "es") {
		t.Fatalf("two-column native keyboard pan did not reveal Nested Loops title: %q", seen.String())
	}
}

func TestTreeUnchangedViewportDoesNotReformatEveryRow(t *testing.T) {
	v := newTreeTabView(t)
	root := v.currentStatement().Root
	root.Children = nil
	for id := 100; id < 1124; id++ {
		n := pnode(id, "Index Scan", 0)
		n.IndexName, n.RelationName, n.Alias = "appointments_patient_idx", "appointments", "a"
		root.Children = append(root.Children, n)
	}
	v.rebuildTreeRows()
	v.SetBounds(0, 0, 300, 30)
	allocations := testing.AllocsPerRun(5, func() { v.treeView() })
	t.Logf("unchanged %d-row viewport: %.0f allocations", len(v.treeSt.rows), allocations)
	if allocations >= float64(len(v.treeSt.rows)) {
		t.Fatalf("unchanged viewport reconstructs all %d rows: %.0f allocations", len(v.treeSt.rows), allocations)
	}
	// The measurement cannot become stale when an existing row changes in place.
	row := &v.treeSt.rows[len(v.treeSt.rows)-1]
	row.node.NodeType = strings.Repeat("Long", 100)
	row.depth = 25
	vp := v.treeView()
	if vp.ContentW != core.DisplayWidth(v.treeRowText(*row)) {
		t.Fatal("in-place operator/depth changes left a stale measured width")
	}
}

func TestTreeZeroHeightCollapseKeepsScrollWhenReopened(t *testing.T) {
	v := newTreeTabView(t)
	v.setActiveTab(TabTree)
	v.SetBounds(0, 0, 100, 12)
	v.selectNode(v.treeSt.rows[6].node.ID)
	v.treeView().ScrollTo(0, 0)
	_, h := v.treeView().Visible()
	if idx := v.selectedRowIndex(); h == 0 || idx >= h || len(v.treeSt.rows) <= h {
		t.Fatal("fixture needs a visible selection in a scrollable tree")
	}
	v.SetBounds(0, 0, 100, 2)
	if _, h := v.treeView().Visible(); h != 0 {
		t.Fatal("fixture did not collapse the Tree pane")
	}
	v.SetBounds(0, 0, 100, 12)
	if vp := v.treeView(); vp.Y != 0 {
		t.Fatalf("collapsing and reopening moved the Tree from row 0 to %d", vp.Y)
	}
}

func TestTreeZeroWidthShrinkKeepsSelectedRowVisible(t *testing.T) {
	v := newTreeTabView(t)
	v.setActiveTab(TabTree)
	v.SetBounds(0, 0, 100, 12)
	v.selectNode(v.treeSt.rows[6].node.ID)
	v.treeView().ScrollTo(0, 0)
	focusSide(v, sideDetails)
	_, oldH := v.treeView().Visible()
	if idx := v.selectedRowIndex(); idx >= oldH || len(v.treeSt.rows) <= oldH {
		t.Fatal("fixture needs a visible selection in a scrollable tree")
	}
	v.SetBounds(0, 0, 40, 9)
	if w, h := v.treeView().Visible(); w != 0 || h <= 0 || h >= oldH {
		t.Fatalf("fixture did not close the Tree pane while shrinking it: %dx%d", w, h)
	}
	v.SetBounds(0, 0, 100, 9)
	vp := v.treeView()
	w, h := vp.Visible()
	if idx := v.selectedRowIndex(); w <= 0 || idx < vp.Y || idx >= vp.Y+h {
		t.Fatalf("selected row %d left the reopened Tree window %d..%d", idx, vp.Y, vp.Y+h)
	}
}

func TestTreeZeroWidthSelectionRemainsVisibleWhenReopened(t *testing.T) {
	v := newTreeTabView(t)
	st := v.currentStatement()
	root := pnode(0, "Sort", 0)
	for id := 1; id < 6; id++ {
		root.Children = append(root.Children, pnode(id, "Scan", 0))
	}
	st.Root = root
	v.SetPlan(v.Plan())
	v.setActiveTab(TabTree)
	v.SetBounds(0, 0, 40, 10)
	focusSide(v, sideDetails)
	if v.operators.surfaceRect.W != 0 {
		t.Fatal("fixture did not close the Tree pane")
	}
	v.selectNode(5)
	focusSide(v, sideSurface)
	vp := v.treeView()
	_, h := vp.Visible()
	idx := v.selectedRowIndex()
	if v.operators.surfaceRect.W <= 0 || idx != 5 || idx < vp.Y || idx >= vp.Y+h {
		t.Fatal("reopening the zero-width Tree pane hid the keyboard selection")
	}
}
