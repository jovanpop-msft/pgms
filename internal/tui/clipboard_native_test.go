package tui

import (
	"slices"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/query"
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
				if !slices.Equal(copied, tc.copied) {
					t.Errorf("copied %q, want %q", copied, tc.copied)
				}
			})
		}
	}
}
