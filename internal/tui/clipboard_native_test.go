package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/tuikittest"
)

// Ported from gossms 113b234 (DG02): Ctrl+C and Edit > Copy resolve a grid's
// Copy through tuikit's native contract (core.ClipboardCopyText /
// ClipboardCanCopy), and agree with each other on availability and text.
func TestGridCopyAndEditMenuUseNativeClipboardContract(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*QueryPanel)
		want  string
		ok    bool
	}{
		{"cell", func(*QueryPanel) {}, "cell", true},
		{"empty cell", func(p *QueryPanel) {
			p.results.SetData([]string{"c"}, [][]string{{""}})
		}, "", true},
		{"empty grid", func(p *QueryPanel) {
			p.results.SetData([]string{"c"}, nil)
		}, "", false},
		{"unselected viewer", func(p *QueryPanel) {
			p.results.ShowText("Preview", "viewer")
		}, "cell", true},
		{"selected viewer", func(p *QueryPanel) {
			p.results.ShowText("Preview", "viewer")
			p.results.SelectAll()
		}, "viewer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newFrameApp(100, 30)
			p := a.openQueryWithText(nil, "", "")
			p.setResult(&query.Result{Sets: []query.ResultSet{{
				Columns: []string{"c"}, ColumnOIDs: []uint32{25}, Rows: [][]string{{"cell"}},
			}}}, false)
			a.focusPanels()
			a.layoutAll()
			p.setResultsFocused(true)
			tc.setup(p)
			var writes []string
			a.clip().Go = func(_ string, fn func()) { fn() }
			a.clip().NativeWrite = func(text string) bool {
				writes = append(writes, text)
				return true
			}
			a.copySelection()
			found := false
			for _, m := range a.buildMenus() {
				for _, item := range m.Items {
					if item.Label != "Copy" {
						continue
					}
					found = true
					if item.Enabled() != tc.ok {
						t.Fatal("Edit > Copy availability disagrees with native Copy")
					}
					if tc.ok {
						item.Action()
					}
				}
			}
			want := []string(nil)
			if tc.ok {
				want = []string{tc.want, tc.want}
			}
			if !found || !slices.Equal(writes, want) {
				t.Fatalf("shortcut/menu writes = %q, want %q", writes, want)
			}
		})
	}
}

// The native contract must not weaken a password field's refusal to hand
// over its plaintext.
func TestNativeClipboardIntegrationPreservesProtectedFieldRefusal(t *testing.T) {
	a, d := newConnectApp(t)
	d.Show()
	d.fPassword.SetValue("protected test value")
	d.focusWidget(d.fPassword)
	if d.FocusedClipboardTarget() != d.fPassword {
		t.Fatal("password field is not reachable")
	}
	d.fPassword.SelectAll()
	before := a.statusText
	a.clip().Go = func(_ string, fn func()) { fn() }
	a.clip().NativeWrite = func(string) bool {
		t.Fatal("protected text reached the clipboard")
		return true
	}
	a.copySelection()
	a.cutSelection()
	if a.clip().Copies() != 0 || a.statusText != before || d.fPassword.Value() != "protected test value" {
		t.Fatal("native Copy fallback weakened protected-field refusal")
	}
}

// An ordinary text target keeps its selection contract.
func TestNativeClipboardIntegrationKeepsOrdinaryTextSelection(t *testing.T) {
	a := newFrameApp(100, 30)
	p := a.openQueryWithText(nil, "", "")
	a.focusPanels()
	a.layoutAll()
	p.editor.SetText("selected text")
	p.editor.SelectAll()
	a.clip().Go = func(_ string, fn func()) { fn() }
	var copied string
	a.clip().NativeWrite = func(text string) bool { copied = text; return true }
	a.copySelection()
	if copied != "selected text" || a.clip().Copies() != 1 {
		t.Fatalf("copied %q (%d copies), want the editor's selection once", copied, a.clip().Copies())
	}
}

// Edit > Undo and Redo act on a focused field as on the query editor.
func TestEditMenuUndoReachesAnInputField(t *testing.T) {
	d := twoPaneConnectDialog(t)
	a := d.app
	a.modals.Sync()
	d.focusWidget(d.fHost)
	d.fHost.SetValue("srv")
	for _, r := range "01" {
		d.HandleKey(tcell.NewEventKey(tcell.KeyRune, string(r), tcell.ModNone))
	}
	if got := d.fHost.Value(); got != "srv01" {
		t.Fatalf("typing left %q in the field, want %q", got, "srv01")
	}
	a.editorUndo()
	if got := d.fHost.Value(); got != "srv" {
		t.Errorf("Edit > Undo left %q, want %q", got, "srv")
	}
	a.editorRedo()
	if got := d.fHost.Value(); got != "srv01" {
		t.Errorf("Edit > Redo left %q, want %q", got, "srv01")
	}
}

// The CUA clipboard keys, as SSMS has them: Shift+Delete cuts, Ctrl+Insert
// copies, Shift+Insert pastes, in the editor and in a dialog's field.
// Shift+Delete with nothing selected, and every other modifier, is not a
// clipboard key.
func TestCUAClipboardKeys(t *testing.T) {
	for _, target := range []string{"editor", "field"} {
		for _, tc := range []struct {
			name     string
			key      tcell.Key
			mod      tcell.ModMask
			selected bool
			want     string
			copied   []string
		}{
			{"Shift+Delete cuts", tcell.KeyDelete, tcell.ModShift, true, "", []string{"abc"}},
			{"Shift+Delete without a selection", tcell.KeyDelete, tcell.ModShift, false, "bc", nil},
			{"Delete", tcell.KeyDelete, tcell.ModNone, true, "", nil},
			{"Ctrl+Insert copies", tcell.KeyInsert, tcell.ModCtrl, true, "abc", []string{"abc"}},
			{"Ctrl+Insert without a selection", tcell.KeyInsert, tcell.ModCtrl, false, "abc", nil},
			{"Shift+Insert pastes", tcell.KeyInsert, tcell.ModShift, true, "PASTED", nil},
			{"Insert", tcell.KeyInsert, tcell.ModNone, true, "abc", nil},
			{"Ctrl+Shift+Insert", tcell.KeyInsert, tcell.ModCtrl | tcell.ModShift, true, "abc", nil},
		} {
			t.Run(target+"/"+tc.name, func(t *testing.T) {
				var a *App
				var text func() string
				if target == "editor" {
					var qp *QueryPanel
					a, qp = newQueryApp(t)
					qp.editor.SetText("abc")
					text = qp.editor.Text
				} else {
					d := twoPaneConnectDialog(t)
					a = d.app
					a.modals.Sync()
					d.fHost.SetValue("abc")
					d.focusWidget(d.fHost)
					a.handleKey(tuikittest.Key(tcell.KeyHome, tcell.ModNone))
					text = d.fHost.Value
				}
				want := tc.copied
				if target == "editor" && tc.key == tcell.KeyInsert && tc.mod == tcell.ModCtrl && !tc.selected {
					want = []string{"abc\n"} // as Ctrl+C: the line
				}
				if tc.selected {
					a.activeClipboardTarget().SelectAll()
				}
				var copied []string
				a.clip().Go = func(_ string, fn func()) { fn() }
				a.clip().NativeWrite = func(s string) bool { copied = append(copied, s); return true }
				a.clip().NativeRead = func() (string, bool) { return "PASTED", true }
				a.clip().Post = a.wake.Queue // the test screen has no event queue to wake

				a.handleKey(tuikittest.Key(tc.key, tc.mod))
				a.wake.Drain()

				if got := text(); got != tc.want {
					t.Errorf("text = %q, want %q", got, tc.want)
				}
				if !slices.Equal(copied, want) {
					t.Errorf("copied %q, want %q", copied, want)
				}
			})
		}
	}
}

// Edit > Undo, Redo, Cut and Paste are grey while they would do nothing: no
// history that way, or text the user can't edit.
func TestEditMenuGreysWhatWouldDoNothing(t *testing.T) {
	check := func(a *App, when string, want ...string) {
		t.Helper()
		var got []string
		for _, m := range a.buildMenus() {
			for _, it := range m.Items {
				if m.Label == "Edit" && slices.Contains([]string{"Undo", "Redo", "Cut", "Paste"}, it.Label) && it.Enabled() {
					got = append(got, it.Label)
				}
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: enabled %v, want %v", when, got, want)
		}
	}

	a, qp := newQueryApp(t)
	qp.editor.SetText("SELECT 1;")
	check(a, "editor, no history", "Cut", "Paste")
	qp.editor.Paste("-- note\n")
	check(a, "editor, edited", "Undo", "Cut", "Paste")
	qp.editor.Paste("x")
	a.editorUndo()
	check(a, "editor, one of two undone", "Undo", "Redo", "Cut", "Paste")
	qp.editor.SelectAll()
	qp.editor.SetReadOnly(true)
	check(a, "editor, read-only with a selection")

	d := twoPaneConnectDialog(t)
	a = d.app
	a.modals.Sync()
	d.focusWidget(d.fHost)
	d.fHost.SetValue("srv")
	check(a, "field, no history", "Paste")
	d.fHost.Paste("1")
	check(a, "field, edited", "Undo", "Paste")
	a.editorUndo()
	check(a, "field, undone", "Redo", "Paste")
	d.focusWidget(d.fPassword)
	d.fPassword.SetValue("hunter2")
	d.fPassword.SelectAll()
	check(a, "password with a selection", "Paste")
}

// Ctrl+C and Ctrl+X with nothing selected take the caret's line, from the keys
// and from the Edit menu; read-only text is only copied from, and an empty
// editor or a one-line field gives up nothing.
func TestCopyAndCutTakeTheLineWithNothingSelected(t *testing.T) {
	edit := func(a *App, label string) controls.MenuItem {
		for _, m := range a.buildMenus() {
			for _, it := range m.Items {
				if m.Label == "Edit" && it.Label == label {
					return it
				}
			}
		}
		t.Fatalf("no Edit > %s", label)
		return controls.MenuItem{}
	}
	for _, tc := range []struct {
		name, text    string
		readOnly      bool
		copyTo, cutTo string
		left          string
	}{
		{"line", "aa\nbb", false, "aa\n", "aa\n", "bb"},
		{"read-only", "aa\nbb", true, "aa\n", "", "aa\nbb"},
		{"empty", "", false, "", "", ""},
	} {
		for _, menu := range []bool{false, true} {
			a, qp := newQueryApp(t)
			qp.editor.SetText(tc.text)
			qp.editor.SetReadOnly(tc.readOnly)
			var copied []string
			a.clip().Go = func(_ string, fn func()) { fn() }
			a.clip().NativeWrite = func(s string) bool { copied = append(copied, s); return true }
			run := func(label string, key tcell.Key, want string) {
				t.Helper()
				copied = nil
				if item := edit(a, label); menu && item.Enabled() != (want != "") {
					t.Errorf("%s: Edit > %s enabled = %v", tc.name, label, item.Enabled())
				} else if menu {
					item.Action()
				} else {
					a.handleKey(tuikittest.Key(key, tcell.ModCtrl))
				}
				if got := strings.Join(copied, "|"); got != want {
					t.Errorf("%s: %s (menu %v) copied %q, want %q", tc.name, label, menu, got, want)
				}
			}
			run("Copy", tcell.KeyCtrlC, tc.copyTo)
			run("Cut", tcell.KeyCtrlX, tc.cutTo)
			if got := qp.editor.Text(); got != tc.left {
				t.Errorf("%s: text %q, want %q", tc.name, got, tc.left)
			}
		}
	}
}

// The clipboard keys and the Edit menu act on the query only while the panels
// have the focus: Ctrl+X in Object Explorer cut the line at the caret of the
// query behind it.
func TestClipboardActsOnlyOnTheFocusedSide(t *testing.T) {
	for _, tc := range []struct {
		name     string
		key      tcell.Key
		mod      tcell.ModMask
		menu     string // the Edit item, for a case with no key
		selected bool
		text     string // the query's text with the panels focused
		copied   []string
	}{
		{"Ctrl+X", tcell.KeyCtrlX, tcell.ModCtrl, "", false, "", []string{"SELECT 1\n"}},
		{"Ctrl+X, selected", tcell.KeyCtrlX, tcell.ModCtrl, "", true, "", []string{"SELECT 1"}},
		{"Ctrl+C", tcell.KeyCtrlC, tcell.ModCtrl, "", false, "SELECT 1", []string{"SELECT 1\n"}},
		{"Ctrl+V", tcell.KeyCtrlV, tcell.ModCtrl, "", false, "PASTEDSELECT 1", nil},
		{"Shift+Delete", tcell.KeyDelete, tcell.ModShift, "", true, "", []string{"SELECT 1"}},
		{"Ctrl+Insert", tcell.KeyInsert, tcell.ModCtrl, "", true, "SELECT 1", []string{"SELECT 1"}},
		{"Shift+Insert", tcell.KeyInsert, tcell.ModShift, "", false, "PASTEDSELECT 1", nil},
		{"Edit > Cut", 0, 0, "Cut", true, "", []string{"SELECT 1"}},
		{"Edit > Copy", 0, 0, "Copy", true, "SELECT 1", []string{"SELECT 1"}},
		{"Edit > Paste", 0, 0, "Paste", false, "PASTEDSELECT 1", nil},
		{"Edit > Select All", 0, 0, "Select All", false, "SELECT 1", nil},
	} {
		for _, panels := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/panels focused %v", tc.name, panels), func(t *testing.T) {
				a, qp := newQueryApp(t)
				qp.editor.SetText("SELECT 1")
				if tc.selected {
					qp.editor.SelectAll()
				}
				want, wantCopied := tc.text, tc.copied
				if !panels {
					a.focusExplorer()
					want, wantCopied = "SELECT 1", nil
				}
				var copied []string
				a.clip().Go = func(_ string, fn func()) { fn() }
				a.clip().NativeWrite = func(s string) bool { copied = append(copied, s); return true }
				a.clip().NativeRead = func() (string, bool) { return "PASTED", true }
				a.clip().Post = a.wake.Queue

				if tc.menu == "" {
					a.handleKey(tuikittest.Key(tc.key, tc.mod))
				} else {
					found := false
					for _, m := range a.buildMenus() {
						for _, it := range m.Items {
							if m.Label != "Edit" || it.Label != tc.menu {
								continue
							}
							found = true
							if it.Enabled() != panels {
								t.Errorf("enabled = %v, want %v", it.Enabled(), panels)
							}
							it.Action()
						}
					}
					if !found {
						t.Fatalf("no Edit > %s", tc.menu)
					}
				}
				a.wake.Drain()

				if got := qp.editor.Text(); got != want {
					t.Errorf("text = %q, want %q", got, want)
				}
				if !slices.Equal(copied, wantCopied) {
					t.Errorf("copied %q, want %q", copied, wantCopied)
				}
				if tc.menu == "Select All" && qp.editor.HasSelection() != panels {
					t.Errorf("selected = %v, want %v", qp.editor.HasSelection(), panels)
				}
			})
		}
	}
}

// A panel's open popup owns the keyboard while Object Explorer keeps the
// focus, so Copy still takes the text of the viewer on screen.
func TestCopyReachesAPanelsViewerWithExplorerFocused(t *testing.T) {
	a, qp := newQueryApp(t)
	qp.setResult(&query.Result{Sets: []query.ResultSet{{
		Columns: []string{"c"}, ColumnOIDs: []uint32{25}, Rows: [][]string{{"cell"}},
	}}}, false)
	a.layoutAll()
	qp.setResultsFocused(true)
	qp.results.ShowText("Preview", "viewer")
	qp.results.SelectAll()
	a.focusExplorer()
	if a.panels.Focused() || !a.panels.OverlayActive() {
		t.Fatalf("setup: panels focused %v, overlay %v", a.panels.Focused(), a.panels.OverlayActive())
	}
	var copied string
	a.clip().Go = func(_ string, fn func()) { fn() }
	a.clip().NativeWrite = func(s string) bool { copied = s; return true }
	a.handleKey(tuikittest.Key(tcell.KeyCtrlC, tcell.ModCtrl))
	if copied != "viewer" {
		t.Errorf("copied %q, want the viewer's text", copied)
	}
}
