package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/tuikittest"
)

// The footer's button row (status_menu.go): ten numbered slots, Help first
// and Quit tenth, the focused pane's actions between, each an existing
// command behind its existing gate.

// statusLabels is the current row's actions by full label, Help to Quit.
func statusLabels(a *App) []string {
	return slicex.Map(a.statusActions(), func(action statusAction) string { return action.Label })
}

// drawStatusRow draws the button row alone, w columns wide, as App.draw
// does at the bottom of the screen, and returns what it drew.
func drawStatusRow(a *App, w int) string {
	s := tuikittest.NewScreen(w, 1)
	a.statusMenuRect = core.Rect{W: w, H: 1}
	a.drawStatusMenu(s)
	return s.Row(0)
}

// altDigit is Alt+r, as a terminal sends it.
func altDigit(r rune) *tcell.EventKey {
	return tcell.NewEventKey(tcell.KeyRune, string(r), tcell.ModAlt)
}

// statusSlot is the 0-based slot of key's action on the current row, -1
// when it is not on it.
func statusSlot(a *App, key string) int {
	actions := a.statusActions()
	i := slices.IndexFunc(actions, func(action statusAction) bool { return action.key == key })
	if i < 0 {
		return -1
	}
	return slices.Index(statusSlots(actions), i)
}

// statusDetails is a selection tree whose Login Roles folder is shown in a
// Details panel listing its three roles, the panels focused. The pane is not
// a.detailBrowser, so a selection doesn't start reads a test App can't run;
// the screen, menu bar and toolbar are there for layoutAll (hiding and
// showing Object Explorer).
func statusDetails(t *testing.T) (*selectionTree, *DetailBrowser) {
	t.Helper()
	st := newSelectionTree(t)
	a := st.a
	a.setScreen(frameScreen{tuikittest.NewScreen(120, 30)})
	a.menuBar, a.toolbar = controls.NewMenuBar(), controls.NewToolbar()
	a.explorerSplit = newVerticalSplitter()
	pane := a.newDetailBrowser()
	pane.SetBounds(0, 0, 80, 20)
	a.panels.AddPanel(pane)
	st.selectNode(t, st.login)
	pane.currentNode = st.login
	objs := []nodeData{st.alice.data, st.bob.data, st.carol.data}
	pane.showRows([]string{"Name"}, [][]string{{"alice"}, {"bob"}, {"carol"}}, objs)
	a.focusPanels()
	// Visible: the panel manager, never laid out here, left the pane 0×0,
	// and a key on a grid showing no row is refused (gridShowsNoRows).
	pane.SetBounds(0, 0, 80, 20)
	return st, pane
}

// The row is ten equal slots: Help 1, Quit 10, blanks between that do
// nothing; Alt+0 is the tenth.
func TestStatusFooterHasTenSlotsWithQuitTenthOnAltZero(t *testing.T) {
	a := newFrameApp(120, 30)
	a.draw()
	row := a.statusMenu
	if !row.Uniformed() || len(row.Cells) != statusSlotCount {
		t.Fatalf("footer is not ten uniform slots: %q", screenOf(a).Row(a.statusMenuRect.Y))
	}
	if row.Cells[0].Label != "Help" || row.Cells[9].Label != "Quit" || row.Cells[8].Label != "" {
		t.Fatalf("slots = %v", statusLabels(a))
	}
	a.handleEvent(altDigit('9'))
	if a.modals.Top() != nil || a.contextMenu.OverlayActive() || a.wake.Closed() {
		t.Fatal("blank slot 9 acted")
	}
	a.handleEvent(altDigit('1'))
	if a.modals.Top() != Dialog(a.helpDialog()) {
		t.Fatalf("Alt+1: top dialog = %T, want Help", a.modals.Top())
	}
	a.handleEvent(key(tcell.KeyEscape))
	if quit, _ := a.handleEvent(altDigit('0')); quit || !a.wake.Closed() {
		// Quit's callback quits (requestQuit); the key itself is not a quit.
		t.Fatalf("Alt+0: quit = %v, closed = %v; want Quit pressed", quit, a.wake.Closed())
	}
}

// Too narrow for ten slots, the row packs its actions, blank slots dropped
// but Quit still numbered 10; narrower still, the suffix goes behind More.
func TestStatusPackedFooterKeepsQuitTenthThenOverflows(t *testing.T) {
	st, _ := statusDetails(t)
	a := st.a
	row := drawStatusRow(a, 50)
	if a.statusMenu.Uniformed() || len(a.statusMenu.Hidden) != 0 || !strings.Contains(row, "5Props ") || !strings.Contains(row, "10Quit") {
		t.Fatalf("50 columns should pack everything, Quit still 10: %q", row)
	}
	row = drawStatusRow(a, 30)
	if len(a.statusMenu.Hidden) == 0 || !strings.Contains(row, "More") || !strings.Contains(row, "1Help") {
		t.Fatalf("30 columns should keep Help and overflow the rest behind More: %q", row)
	}
}

// Labels are CamelCase without spaces or dots, and each shrinks to four
// columns before the footer resorts to More.
func TestStatusLabelsHaveNoSpacesAndShrinkToFourColumns(t *testing.T) {
	st, _ := statusDetails(t)
	a := st.a
	check := func(context string) {
		t.Helper()
		for _, action := range a.statusActions() {
			for _, label := range append([]string{action.Label}, action.shorts...) {
				if strings.ContainsAny(label, " .") {
					t.Errorf("%s: footer label %q has a space or dot", context, label)
				}
			}
			labels := append([]string{action.Label}, action.shorts...)
			if w := core.DisplayWidth(labels[len(labels)-1]); w > 4 {
				t.Errorf("%s: %q shrinks only to %d columns", context, action.Label, w)
			}
		}
	}
	check("details")
	a.focusExplorer()
	st.selectNode(t, st.alice)
	check("explorer")
	a.hideExplorer()
	check("explorer hidden")
}

// Object Explorer's common actions keep their slots whatever is selected;
// Properties follows them only on a node that has a sheet, and
// ObjectExplorerDetails only while Details is not the panel shown.
func TestStatusExplorerActionsFollowTheSelection(t *testing.T) {
	st := newSelectionTree(t)
	a := st.a
	st.selectNode(t, st.alice)
	want := []string{"Help", "Connect", "NewQuery", "Disconnect", "Refresh", "Monitor", "Properties", "ObjectExplorerDetails", "Quit"}
	if got := statusLabels(a); !slices.Equal(got, want) {
		t.Fatalf("on a role: %v, want %v", got, want)
	}
	st.selectNode(t, st.login)
	want = slices.Delete(slices.Clone(want), 6, 7)
	if got := statusLabels(a); !slices.Equal(got, want) {
		t.Fatalf("on a folder without a sheet: %v, want %v", got, want)
	}
	a.panels.AddPanel(a.newDetailBrowser())
	if got := statusLabels(a); slices.Contains(got, "ObjectExplorerDetails") {
		t.Fatalf("with Details shown: %v offers it again", got)
	}
}

// A row drawn for one selection acts for that selection only: once the
// tree has moved on, its buttons (and an open More menu's items) do nothing.
func TestStatusActionRefusedOnceTheContextChanges(t *testing.T) {
	st := newSelectionTree(t)
	a := st.a
	st.selectNode(t, st.alice)
	context := a.currentStatusContext()
	if _, ok := a.currentStatusAction(context, "properties"); !ok {
		t.Fatal("setup: alice's Properties is not offered")
	}
	st.selectNode(t, st.bob)
	if _, ok := a.currentStatusAction(context, "properties"); ok {
		t.Fatal("Properties drawn for alice still runs with bob selected")
	}
}

// Details: Enter at 2, then Up (not at a server root), Refresh, and the
// selected row's Properties. Enter opens the row's child as a double-click
// does, from the footer and from the keyboard alike.
func TestStatusDetailsActionsAndEnter(t *testing.T) {
	st, pane := statusDetails(t)
	a := st.a
	want := []string{"Help", "Enter", "Up", "Refresh", "Properties", "Quit"}
	if got := statusLabels(a); !slices.Equal(got, want) {
		t.Fatalf("Details on a folder: %v, want %v", got, want)
	}
	if target := statusDetailsPropertyTarget(pane); target == nil || target.data.key() != st.alice.data.key() {
		t.Fatalf("Properties target %v, want the selected row's role", target)
	}

	pane.grid.SetSelectedCell(1, 0)
	drawStatusRow(a, 120)
	a.statusMenu.RunCell(statusSlot(a, "enter"))
	if got := a.explorer.Selected(); got != st.bob {
		t.Fatalf("footer Enter selected %v, want bob", got)
	}

	pane.currentNode = st.login
	pane.grid.SetSelectedCell(2, 0)
	if !pane.HandleKey(key(tcell.KeyEnter)) || a.explorer.Selected() != st.carol {
		t.Fatalf("keyboard Enter selected %v, want carol", a.explorer.Selected())
	}

	pane.currentNode = st.root
	pane.showRows([]string{"Property", "Value"}, [][]string{{"Name", "srv"}}, nil)
	if got := statusLabels(a); slices.Contains(got, "Up") {
		t.Fatalf("Details on the server root offers Up: %v", got)
	}
}

// Up selects the shown node's parent in the tree, which Details follows.
func TestStatusDetailsUpSelectsTheParent(t *testing.T) {
	st, _ := statusDetails(t)
	a := st.a
	drawStatusRow(a, 120)
	a.statusMenu.RunCell(statusSlot(a, "up"))
	if got := a.explorer.Selected(); got != st.roles {
		t.Fatalf("Up selected %v, want the Roles folder", got)
	}
}

// More than one selected row names no single object: no Properties, and
// Enter is greyed.
func TestStatusDetailsMultiSelectionHasNoTarget(t *testing.T) {
	st, pane := statusDetails(t)
	pane.grid.HandleKey(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModShift))
	if pane.grid.SelectedRowCount() != 2 {
		t.Fatal("setup: two rows not selected")
	}
	if target := statusDetailsPropertyTarget(pane); target != nil {
		t.Fatalf("two rows: Properties target %v, want none", target)
	}
	for _, action := range st.a.statusActions() {
		if action.key == "enter" && action.Enabled() {
			t.Fatal("two rows: Enter enabled")
		}
	}
}

// With Object Explorer hidden, ObjectExplorer brings it back, focused.
func TestStatusHiddenExplorerOffersObjectExplorer(t *testing.T) {
	st, _ := statusDetails(t)
	a := st.a
	a.hideExplorer()
	drawStatusRow(a, 120)
	i := statusSlot(a, "explorer")
	if i < 0 {
		t.Fatalf("hidden explorer: %v has no ObjectExplorer", statusLabels(a))
	}
	a.statusMenu.RunCell(i)
	if a.explorerHidden() || a.panels.Focused() {
		t.Fatalf("ObjectExplorer: hidden %v, panels focused %v", a.explorerHidden(), a.panels.Focused())
	}
}

// A panel's open menu takes Alt+digit, which must not press a footer button
// behind it.
func TestStatusAltDigitGoesToAnOpenPanelMenu(t *testing.T) {
	st, pane := statusDetails(t)
	a := st.a
	drawStatusRow(a, 120)
	pane.grid.HandleKey(tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModCtrl))
	if !a.panels.OverlayActive() {
		t.Fatal("setup: the grid's cell menu did not open")
	}
	a.handleGlobalKey(altDigit('1'))
	if help, ok := builtDialog[*HelpDialog](a); ok && help.Visible() {
		t.Fatal("Alt+1 over the panel's menu pressed Help behind it")
	}
	if !a.panels.OverlayActive() {
		t.Fatal("Alt+1 did not reach the panel's menu: it closed")
	}
}

// Monitor follows Refresh only while the selection's connection is open;
// gone, it leaves Refresh where it was (gossms's
// TestStatusExplorerRefreshKeepsItsPositionWhenMonitorDisappears).
func TestStatusExplorerRefreshKeepsItsPositionWhenMonitorDisappears(t *testing.T) {
	st := newSelectionTree(t)
	a := st.a
	st.selectNode(t, st.root)
	actions := a.statusActions()
	if actions[4].key != "refresh" || actions[5].key != "activity" {
		t.Fatalf("connected Explorer actions = %v", statusLabels(a))
	}
	st.sc.Close()
	actions = a.statusActions()
	if actions[4].key != "refresh" ||
		slices.ContainsFunc(actions, func(action statusAction) bool { return action.key == "activity" }) {
		t.Fatalf("closed connection moved Refresh or kept Monitor: %v", statusLabels(a))
	}
}

// Whatever the width, the shown actions are an ordered prefix under their own
// numbers and one of their labels; More comes last, holds exactly the rest
// under their numbers, and hides nothing that would have fitted.
func TestStatusOverflowIsAlwaysLastAndContainsOnlyTheRemainingSuffix(t *testing.T) {
	for _, contextName := range []string{"explorer", "details"} {
		for _, hidden := range []bool{false, true} {
			t.Run(contextName+"/hidden="+strconv.FormatBool(hidden), func(t *testing.T) {
				st, _ := statusDetails(t)
				a, s := st.a, screenOf(st.a)
				if hidden {
					a.hideExplorer()
				}
				if contextName == "explorer" {
					st.selectNode(t, st.alice)
					a.panels.Focus(false)
				}
				for width := 30; width <= 180; width++ {
					s.SetSize(width, 30)
					a.layoutAll()
					a.drawStatusMenu(s)
					row := a.statusMenu
					if row.Uniformed() {
						checkUniformStatusRow(t, s, a.statusMenuRect, row)
						continue
					}
					// Blank slots are neither placed nor hidden, but every
					// action, shown or in More, keeps its slot number, and More
					// takes the number of the first action it holds.
					var cells []int
					for i, cell := range row.Cells {
						if cell.Label != "" {
							cells = append(cells, i)
						}
					}
					shown, end := 0, a.statusMenuRect.X
					for n, i := range cells {
						cell := row.Cells[i]
						if cell.Rect.IsZero() {
							continue
						}
						if n != shown || cell.Rect.X <= end || cell.Rect.Right() > a.statusMenuRect.Right() {
							t.Fatalf("width %d: visible actions are not an ordered prefix: %v", width, statusLabels(a))
						}
						text := strings.TrimLeft(s.Row(cell.Rect.Y)[cell.Rect.X:cell.Rect.Right()], " ")
						labels := append([]string{cell.Label}, cell.Shorts...)
						if !slices.ContainsFunc(labels, func(label string) bool {
							return strings.TrimSpace(text) == strconv.Itoa(i+1)+label
						}) {
							t.Fatalf("width %d: action %d has incorrect number or label: %q", width, n, text)
						}
						shown++
						end = cell.Rect.Right()
					}
					if shown == len(cells) {
						if !row.More.Rect.IsZero() || len(row.Hidden) != 0 {
							t.Fatalf("width %d: fitting actions still have overflow", width)
						}
						continue
					}
					if shown == 0 || row.More.Rect.IsZero() || row.More.Rect.X <= end ||
						row.More.Rect.Right() > a.statusMenuRect.Right() {
						t.Fatalf("width %d: More is not after all visible actions", width)
					}
					text := strings.TrimLeft(s.Row(row.More.Rect.Y)[row.More.Rect.X:], " ")
					if !strings.HasPrefix(text, strconv.Itoa(cells[shown]+1)+row.More.Label) {
						t.Fatalf("width %d: More = %q, want position %d before %q", width, text, cells[shown]+1, row.More.Label)
					}
					items := row.OverflowItems(nil, nil, row.RunCell)
					if len(items) != len(cells)-shown {
						t.Fatalf("width %d: overflow lost remaining actions", width)
					}
					// Numbers are right-aligned to the widest (the last).
					numberW := len(strconv.Itoa(row.Hidden[len(row.Hidden)-1] + 1))
					for n, item := range items {
						i := cells[shown+n]
						label := row.Cells[i].Label
						if row.Cells[i].Selected {
							label = controls.ChoiceMark + label
						}
						if row.Hidden[n] != i || item.Label != fmt.Sprintf("%*d %s", numberW, i+1, label) ||
							item.Shortcut != "Alt+"+strconv.Itoa((i+1)%10) {
							t.Fatalf("width %d: overflow reordered or skipped remaining actions", width)
						}
					}
					next := row.Cells[cells[shown]]
					if len(next.Shorts) > 0 {
						next.Label = next.Shorts[len(next.Shorts)-1]
					}
					nextEnd := end + controls.ToolRowGap + core.DisplayWidth(next.Label) +
						1 + len(strconv.Itoa(len(row.Cells)))
					if len(items) > 1 {
						nextEnd += controls.ToolRowGap + row.More.Rect.W
					}
					if nextEnd <= a.statusMenuRect.Right() {
						t.Fatalf("width %d: next action fits without losing More", width)
					}
				}
			})
		}
	}
}

// checkUniformStatusRow: ten equal slots fill the footer, each showing its
// slot number and the longest of its Label and Shorts that fits that slot
// (number, label, one space), nothing behind More. One shortening level for
// the whole row once drew Dtls in a slot that holds Details.
func checkUniformStatusRow(t *testing.T, s *tuikittest.Screen, r core.Rect, row *controls.ToolRow) {
	t.Helper()
	if len(row.Cells) != statusSlotCount || !row.More.Rect.IsZero() || len(row.Hidden) != 0 {
		t.Fatalf("width %d: uniform footer has %d slots, hidden %v", r.W, len(row.Cells), row.Hidden)
	}
	x := r.X
	for i, cell := range row.Cells {
		if cell.Rect.X != x || cell.Rect.W < r.W/statusSlotCount || cell.Rect.W > r.W/statusSlotCount+1 {
			t.Fatalf("width %d: slot %d = %+v", r.W, i, cell.Rect)
		}
		text := strings.TrimSpace(s.Row(cell.Rect.Y)[cell.Rect.X:cell.Rect.Right()])
		number := strconv.Itoa(i + 1)
		want := number
		if cell.Label != "" {
			labels := append([]string{cell.Label}, cell.Shorts...)
			k := slices.IndexFunc(labels, func(label string) bool {
				// Every number is right-aligned in the width of "10".
				return len(strconv.Itoa(len(row.Cells)))+core.DisplayWidth(label)+1 <= cell.Rect.W
			})
			if k < 0 {
				t.Fatalf("width %d: slot %d holds none of %q", r.W, i, labels)
			}
			want = number + labels[k]
		}
		if text != want {
			t.Fatalf("width %d: slot %d shows %q, want %q", r.W, i, text, want)
		}
		x = cell.Rect.Right()
	}
	if x != r.Right() {
		t.Fatalf("width %d: slots end at %d", r.W, x)
	}
}
