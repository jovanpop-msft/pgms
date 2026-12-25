package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/layout"
)

// The Server Log viewer as a containers.GridDetailView with a staged
// ChecklistSelector: gossms's viewer_panel_test.go and log_viewer_merge_test.go
// over pgMS's twin, and what Follow adds.

var _ layout.LayeredPanel = (*LogViewer)(nil)

// chooseMenuItem runs the open context menu's entry whose label contains want
// as a keyboard user would (highlight, Enter), so a KeepOpen checklist row
// leaves the menu up and refreshed.
func chooseMenuItem(t *testing.T, a *App, want string) {
	t.Helper()
	if !a.contextMenu.OverlayActive() {
		t.Fatalf("no menu is open to choose %q from", want)
	}
	for i, it := range a.contextMenu.Items() {
		if strings.Contains(it.Label, want) {
			a.contextMenu.SetHover(i)
			a.contextMenu.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", 0))
			return
		}
	}
	t.Fatalf("no menu entry matching %q in %q", want, openMenuLabels(a))
}

// checklistViewer is a viewer on b.log, the current file of three.
func checklistViewer(t *testing.T) *LogViewer {
	t.Helper()
	l := newFakeLog()
	l.add("log/old.log", logLine(0, 1, "LOG", "in old"), false)
	l.add("log/a.log", logLine(1, 1, "LOG", "in a"), false)
	l.add("log/b.log", logLine(2, 1, "LOG", "in b"), true)
	return hostedLogViewer(t, l)
}

// Ticks are a draft: nothing is read until the Read entry, and what it reads
// is the ticked set, newest first whatever the tick order.
func TestLogViewerChecklistReadsNothingUntilApplied(t *testing.T) {
	lv := checklistViewer(t)
	a := lv.app
	lv.showLogFileMenu()
	chooseMenuItem(t, a, "Select Files...")
	if d := lv.filesChecklist.Draft(); !slices.Equal(d, []string{"b.log"}) {
		t.Fatalf("draft seeded with %v, want the file on screen", d)
	}
	chooseMenuItem(t, a, "b.log")
	chooseMenuItem(t, a, "old.log")
	if lv.busy || !slices.Equal(lv.sel, []string{"b.log"}) {
		t.Fatalf("a tick read or selected: busy %v, sel %v", lv.busy, lv.sel)
	}
	if labels := openMenuLabels(a); labels[len(labels)-1] != "Read old.log" {
		t.Errorf("Read entry of one file is %q", labels[len(labels)-1])
	}
	chooseMenuItem(t, a, "b.log")
	chooseMenuItem(t, a, "Read 2 files")
	if a.contextMenu.OverlayActive() {
		t.Error("Read left the checklist open")
	}
	drainUntil(t, a, func() bool { return !lv.busy }, "the merged read")
	if !slices.Equal(lv.sel, []string{"b.log", "old.log"}) || len(lv.entries) != 2 {
		t.Errorf("sel %v, %d entries", lv.sel, len(lv.entries))
	}
}

// Escape drops the draft; the next showing starts from what is on screen,
// keeping a selected file the listing no longer has. Clear and Select All
// replace the whole draft, and an empty one cannot be read.
func TestLogViewerChecklistReopenAndBulk(t *testing.T) {
	lv := checklistViewer(t)
	a := lv.app
	accepted := []string{"b.log", "removed.log"}
	lv.sel = slices.Clone(accepted)
	lv.showLogFileChecklist()
	chooseMenuItem(t, a, "a.log")
	a.contextMenu.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", 0))
	if !slices.Equal(lv.sel, accepted) {
		t.Fatalf("dismissal selected %v", lv.sel)
	}
	lv.showLogFileChecklist()
	if d := lv.filesChecklist.Draft(); !slices.Equal(d, accepted) {
		t.Fatalf("reopened with %v, want %v", d, accepted)
	}
	openMenuItem(t, a, "Read 2 files")

	chooseMenuItem(t, a, "Clear")
	read := openMenuItem(t, a, "Read 0 files")
	if read.Enabled() || read.Note != "tick at least one file" {
		t.Errorf("empty Read: enabled %v, note %q", read.Enabled(), read.Note)
	}
	chooseMenuItem(t, a, "Select All")
	if d := lv.filesChecklist.Draft(); !slices.Equal(d, []string{"b.log", "a.log", "old.log"}) {
		t.Errorf("Select All drafted %v", d)
	}
	if lv.busy || !slices.Equal(lv.sel, accepted) {
		t.Error("a bulk action read or selected")
	}
}

// A new entry shows from its first line, by whatever input reached it; input
// that stays on the entry leaves the details where they were scrolled.
func TestLogViewerDetailsFollowSelection(t *testing.T) {
	mouse := func(r core.Rect, row int, b tcell.ButtonMask, mods tcell.ModMask) *tcell.EventMouse {
		return tcell.NewEventMouse(r.X+4, r.Y+2+row, b, mods)
	}
	key := func(k tcell.Key, mods tcell.ModMask) func(*LogViewer, core.Rect) {
		return func(lv *LogViewer, _ core.Rect) { lv.HandleKey(tcell.NewEventKey(k, "", mods)) }
	}
	for _, tc := range []struct {
		name            string
		input           func(*LogViewer, core.Rect)
		wantRow, scroll int
	}{
		{"down", key(tcell.KeyDown, 0), 1, 0},
		{"shift down", key(tcell.KeyDown, tcell.ModShift), 1, 0},
		{"press", func(lv *LogViewer, r core.Rect) { lv.HandleMouse(mouse(r, 2, tcell.Button1, 0)) }, 2, 0},
		{"held drag", func(lv *LogViewer, r core.Rect) {
			lv.HandleMouse(mouse(r, 0, tcell.Button1, 0))
			lv.HandleMouse(mouse(r, 2, tcell.Button1, 0))
		}, 2, 0},
		{"same row press", func(lv *LogViewer, r core.Rect) { lv.HandleMouse(mouse(r, 0, tcell.Button1, 0)) }, 0, 5},
		{"right", key(tcell.KeyRight, 0), 0, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newFakeLog()
			l.add("log/a.log", logLine(0, 1, "LOG", "one")+logLine(1, 1, "LOG", "two")+logLine(2, 1, "LOG", "three"), true)
			lv := hostedLogViewer(t, l)
			lv.SetActive(true)
			lv.Grid.SetSelectedCell(0, 0)
			lv.Details.Scroll = 5
			tc.input(lv, lv.Grid.Bounds())
			if lv.Grid.SelectedRow() != tc.wantRow || lv.Details.Scroll != tc.scroll {
				t.Errorf("row %d scroll %d, want %d and %d", lv.Grid.SelectedRow(), lv.Details.Scroll, tc.wantRow, tc.scroll)
			}
		})
	}
}

// Shift+Tab undoes Tab, and a filter the row has no room for keeps no focus.
func TestLogViewerFilterFocus(t *testing.T) {
	lv := checklistViewer(t)
	lv.SetActive(true)
	backtab := tcell.NewEventKey(tcell.KeyBacktab, "", 0)
	lv.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if !lv.FieldFocused() || !lv.filter.Focused() {
		t.Fatal("Tab did not focus the filter")
	}
	lv.HandleKey(tcell.NewEventKey(tcell.KeyRune, "f", 0))
	if lv.follow || lv.filter.Value() != "f" {
		t.Errorf("f in the filter: follow %v, text %q", lv.follow, lv.filter.Value())
	}
	if !lv.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", 0)) || lv.filter.Value() != "" || len(lv.shown) != 1 {
		t.Error("Escape did not clear the filter")
	}
	if lv.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", 0)) {
		t.Error("Escape in an empty filter was not left to App")
	}
	if !lv.HandleKey(backtab) || lv.FieldFocused() || !lv.Grid.Focused() {
		t.Error("Shift+Tab did not go back to the grid")
	}
	if lv.HandleKey(backtab) {
		t.Error("Shift+Tab on the grid did not leave the panel")
	}
	lv.SetFieldFocused(true)
	lv.SetBounds(0, 0, 30, 40)
	if lv.FieldVisible() || lv.FieldFocused() || !lv.Grid.Focused() {
		t.Error("a hidden filter kept the focus")
	}
}

// A grey cell answers neither a click nor F5, and a click runs a live one
// once however long the button is held.
func TestLogViewerBusyToolbarIsInert(t *testing.T) {
	lv := checklistViewer(t)
	fired := 0
	lv.Tools.Cells[logToolRefresh].Action = func() { fired++ }
	r := lv.Tools.Cells[logToolRefresh].Rect
	if r.IsZero() {
		t.Fatal("Refresh did not fit")
	}
	click := func() {
		for _, b := range []tcell.ButtonMask{tcell.Button1, tcell.Button1, tcell.ButtonNone} {
			lv.HandleMouse(tcell.NewEventMouse(r.X+1, r.Y, b, 0))
		}
	}
	f5 := tcell.NewEventKey(tcell.KeyF5, "", 0)
	lv.busy = true
	click()
	if !lv.HandleKey(f5) || fired != 0 {
		t.Errorf("busy: Refresh ran %d times", fired)
	}
	lv.busy = false
	click()
	lv.HandleKey(f5)
	if fired != 2 {
		t.Errorf("idle: Refresh ran %d times, want 2 (a click, an F5)", fired)
	}
}

// Ctrl+C in the Show Value popup copies its selected text, through App.
func TestLogViewerValuePopupTakesCtrlC(t *testing.T) {
	lv := checklistViewer(t)
	a := lv.app
	a.menuBar = controls.NewMenuBar()
	a.focusPanels()
	var copied []string
	a.clip().Go = func(_ string, fn func()) { fn() }
	a.clip().NativeWrite = func(text string) bool { copied = append(copied, text); return true }
	lv.Grid.SetSelectedCell(0, 0)
	lv.Grid.ShowValue()
	for range 4 {
		a.handleKey(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModShift))
	}
	a.handleKey(tcell.NewEventKey(tcell.KeyCtrlC, "", 0))
	if !slices.Equal(copied, []string{"2026"}) {
		t.Errorf("copied %q, want the popup's selection", copied)
	}
}

// A read finished but not yet applied when its panel closes changes nothing.
func TestLogViewerQueuedLoadAfterClose(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("closed %v", closed), func(t *testing.T) {
			f := pgmotest.New(t)
			l := newFakeLog()
			l.add("log/a.log", logLine(0, 1, "LOG", "one"), true)
			l.install(f)
			a := newTestApp()
			lv := NewLogViewer(a, &db.ServerConn{Server: f.Server()})
			i := a.panels.AddPanel(lv)
			lv.Load()
			for deadline := time.Now().Add(uiTimeout); a.wake.Pending() == 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the read was never queued")
				}
			}
			if closed {
				a.closePanelAt(i)
			}
			a.drainPending()
			if applied := len(lv.entries) == 1; applied == closed {
				t.Errorf("applied %v with closed %v", applied, closed)
			}
		})
	}
}

// New rows end a splitter drag and close the grid's popup, so a follow step
// waits for both; the event that ends them installs it, and Follow goes on.
func TestLogViewerFollowWaitsForGestureAndPopup(t *testing.T) {
	for _, tc := range []struct {
		name        string
		start, stop func(*LogViewer)
		held        func(*LogViewer) bool
	}{
		{"splitter drag",
			func(lv *LogViewer) {
				lv.HandleMouse(tcell.NewEventMouse(4, lv.Splitter.SplitPos(), tcell.Button1, 0))
			},
			func(lv *LogViewer) { lv.HandleMouse(tcell.NewEventMouse(4, 5, tcell.ButtonNone, 0)) },
			func(lv *LogViewer) bool { return lv.Splitter.Dragging() }},
		{"blur",
			func(lv *LogViewer) {
				lv.HandleMouse(tcell.NewEventMouse(4, lv.Splitter.SplitPos(), tcell.Button1, 0))
			},
			func(lv *LogViewer) { lv.SetActive(false) },
			func(lv *LogViewer) bool { return lv.Splitter.Dragging() }},
		{"popup",
			func(lv *LogViewer) { lv.Grid.ShowValue() },
			func(lv *LogViewer) { lv.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", 0)) },
			func(lv *LogViewer) bool { return lv.OverlayActive() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newFakeLog()
			l.add("log/a.log", logLine(0, 1, "LOG", "one"), true)
			lv := hostedLogViewer(t, l)
			lv.SetActive(true)
			lv.follow = true
			tc.start(lv)
			l.appendTo("log/a.log", logLine(1, 1, "LOG", "two"))
			lv.followStep()
			drainUntil(t, lv.app, func() bool { return lv.deferred != nil || lv.tail != nil }, "the follow step")
			if len(lv.entries) != 1 || !tc.held(lv) {
				t.Fatalf("the step landed during it: %d entries, still held %v", len(lv.entries), tc.held(lv))
			}
			tc.stop(lv)
			if len(lv.entries) != 2 || lv.deferred != nil || lv.tail == nil || !lv.follow {
				t.Errorf("after it: %d entries, deferred %v, tail %v, follow %v", len(lv.entries), lv.deferred != nil, lv.tail != nil, lv.follow)
			}
		})
	}
}

// A Refresh supersedes the step that is waiting: applied after it, its rows
// would show twice.
func TestLogViewerRefreshDropsAWaitingFollowStep(t *testing.T) {
	l := newFakeLog()
	l.add("log/a.log", logLine(0, 1, "LOG", "one"), true)
	lv := hostedLogViewer(t, l)
	lv.follow = true
	lv.held = true
	l.appendTo("log/a.log", logLine(1, 1, "LOG", "two"))
	lv.followStep()
	drainUntil(t, lv.app, func() bool { return lv.deferred != nil }, "the follow step")
	lv.Refresh()
	drainUntil(t, lv.app, func() bool { return !lv.busy }, "the refresh")
	lv.held = false
	lv.flushFollow()
	if len(lv.entries) != 2 {
		t.Errorf("%d entries, want 2", len(lv.entries))
	}
}
