package tui

import (
	"context"
	"slices"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/tuikittest"
)

// The right-click menu of a text field acts on that field or on nothing
// (gossms 8a3071a).

// syncClipboard makes a's clipboard synchronous, its reads "PASTED"; the
// returned slice collects what is copied.
func syncClipboard(a *App) *[]string {
	copied := new([]string)
	a.clip().Go = func(_ string, fn func()) { fn() }
	a.clip().NativeWrite = func(s string) bool { *copied = append(*copied, s); return true }
	a.clip().NativeRead = func() (string, bool) { return "PASTED", true }
	a.clip().Post = a.wake.Queue
	return copied
}

// menuAction is the open context menu's action labelled label.
func menuAction(t *testing.T, a *App, label string) func() {
	t.Helper()
	for _, it := range a.contextMenu.Items() {
		if it.Label == label {
			return it.Action
		}
	}
	t.Fatalf("no %q in the open menu %q", label, openMenuLabels(a))
	return nil
}

// A menu opened on one query's editor does nothing once another query has the
// focus, and works while its own does.
func TestClipboardMenuActsOnlyOnItsField(t *testing.T) {
	for _, tc := range []struct {
		label, text string // the menu item, and its own editor's text after it
		copied      []string
	}{
		{"Cut", "", []string{"first"}},
		{"Copy", "first", []string{"first"}},
		{"Paste", "PASTED", nil},
		{"Select All", "first", nil},
	} {
		for _, moved := range []bool{false, true} {
			name := tc.label
			if moved {
				name += "/focus moved"
			}
			t.Run(name, func(t *testing.T) {
				a, first := newQueryApp(t)
				copied := syncClipboard(a)
				first.editor.SetText("first")
				if tc.label != "Select All" {
					first.editor.SelectAll()
				}
				first.editor.OnRightClick(50, 5)
				action := menuAction(t, a, tc.label)

				wantText, wantCopied := tc.text, tc.copied
				var second *QueryPanel
				if moved {
					second = a.openQueryWithText(nil, "", "second")
					if tc.label != "Select All" {
						second.editor.SelectAll()
					}
					wantText, wantCopied = "first", nil
				}
				action()
				a.wake.Drain()

				if got := first.editor.Text(); got != wantText {
					t.Errorf("its own editor holds %q, want %q", got, wantText)
				}
				if !slices.Equal(*copied, wantCopied) {
					t.Errorf("copied %q, want %q", *copied, wantCopied)
				}
				if tc.label == "Select All" && first.editor.HasSelection() == moved {
					t.Errorf("its own editor selected = %v", !moved)
				}
				if second != nil && (second.editor.Text() != "second" ||
					tc.label == "Select All" && second.editor.HasSelection()) {
					t.Errorf("the other editor was changed: %q, selected %v", second.editor.Text(), second.editor.HasSelection())
				}
			})
		}
	}
}

// A property sheet is one target whichever row has the focus, so its menu is
// bound to the row too.
func TestClipboardMenuActsOnlyOnItsSheetRow(t *testing.T) {
	for _, moved := range []bool{false, true} {
		a := newFrameApp(140, 45)
		copied := syncClipboard(a)
		one, two := propsheet.Text("One", "one", 20), propsheet.Text("Two", "two", 20)
		form := propsheet.NewForm(one, two)
		d := a.propDialog()
		if !d.show(&db.ServerConn{Server: pgmotest.New(t).Server()}, pgmotest.DefaultDatabase, "Test", "", "", func() []propPage {
			return []propPage{{title: "P", load: func(context.Context) (*propsheet.Form, propApply, error) {
				return form, func(context.Context) error { return nil }, nil
			}}}
		}) {
			t.Fatal("show refused an open connection")
		}
		drainUntil(t, a, func() bool { return d.PageState(0) == propsheet.PageReady }, "the page to load")
		a.modals.Sync()
		a.draw()
		at := func(label string) (int, int) {
			x, y, ok := screenOf(a).Find(label)
			if !ok {
				t.Fatalf("setup: no row %q on screen", label)
			}
			return x, y
		}
		x, y := at("One")
		if !a.openDialogClipboardMenu(x, y) {
			t.Fatal("setup: no menu on the first row")
		}
		one.SelectAll()
		cut := menuAction(t, a, "Cut")
		if moved {
			if x, y = at("Two"); !d.FocusClipboardTargetAt(x, y) {
				t.Fatal("setup: the second row took no focus")
			}
			two.SelectAll()
		}
		cut()
		wantOne, wantCopied := "", []string{"one"}
		if moved {
			wantOne, wantCopied = "one", nil
		}
		if one.Value() != wantOne || two.Value() != "two" || !slices.Equal(*copied, wantCopied) {
			t.Errorf("focus moved %v: rows %q and %q, copied %q", moved, one.Value(), two.Value(), *copied)
		}
	}
}

// Replacing the Definition pane closes the menu open on it, but not another
// menu, and the old menu's Copy takes nothing from the new pane.
func TestReplacedDefinitionPaneClosesItsClipboardMenu(t *testing.T) {
	a := newFrameApp(120, 40)
	copied := syncClipboard(a)
	pane := a.newDetailBrowser()
	t.Cleanup(pane.close)
	a.detailBrowser = pane
	a.jumpToPanel(a.panels.AddPanel(pane))
	show := func(name string) {
		pane.prepareObjectPane(a, &explorerNode{label: name, data: nodeData{Type: NodeFunction, DBName: "appdb", Schema: "app", Name: name}})
		a.layoutAll()
		a.focusPanels()
		pane.objectPane.definition.SetText(name)
		pane.objectPane.definition.SelectAll()
		if a.activeClipboardTarget() != clipboardTarget(pane.objectPane.definition) {
			t.Fatalf("setup: %s's definition is not the clipboard target", name)
		}
	}
	show("f")
	pane.objectPane.definition.OnRightClick(50, 5)
	stale := menuAction(t, a, "Copy")
	stale()
	if !slices.Equal(*copied, []string{"f"}) {
		t.Fatalf("copied %q, want the definition", *copied)
	}

	show("g")
	if a.contextMenu.OverlayActive() || len(a.contextMenu.Items()) != 0 {
		t.Error("the replaced definition's menu is still there")
	}
	stale()
	if len(*copied) != 1 {
		t.Errorf("the replaced definition's Copy took %q", (*copied)[1:])
	}

	pane.objectPane.definition.OnRightClick(50, 5)
	a.contextMenu.Show(1, 1, []controls.MenuItem{{Label: "other"}})
	show("h")
	if !a.contextMenu.OverlayActive() || openMenuLabels(a)[0] != "other" {
		t.Error("replacing the definition closed a menu that was not its own")
	}
}

// A closed clipboard menu keeps neither its field nor the actions holding it,
// whether a key or the mouse closed it.
func TestClosedClipboardMenuForgetsItsField(t *testing.T) {
	for name, closeMenu := range map[string]func(a *App){
		"key": func(a *App) { a.handleKey(tuikittest.Key(tcell.KeyEscape, tcell.ModNone)) },
		"mouse": func(a *App) {
			a.handleMouse(tcell.NewEventMouse(1, 30, tcell.Button1, 0))
			a.handleMouse(tcell.NewEventMouse(1, 30, tcell.ButtonNone, 0))
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, qp := newQueryApp(t)
			qp.editor.OnRightClick(50, 5)
			closeMenu(a)
			if a.contextMenu.OverlayActive() || len(a.contextMenu.Items()) != 0 {
				t.Errorf("open %v, still holds %d items", a.contextMenu.OverlayActive(), len(a.contextMenu.Items()))
			}
		})
	}
}
