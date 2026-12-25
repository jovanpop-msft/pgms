package tui

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/tuikittest"
)

// Ported from gossms 988e0c2 (prop_dialog_script_test.go), over tuikit's
// da97907.

// dirtyForm returns a one-row Form holding edited, reported as an edit
// away from an empty baseline so the form is Dirty. The value is pasted
// rather than SetValue'd — SetValue resets the dirty baseline along with
// the text, being the post-load/post-Apply setter — and pasted rather than
// typed, since InputField ignores keys until it is focused, and focus is
// only applied at Draw time.
func dirtyForm(t *testing.T, edited string) (*propsheet.Form, *propsheet.TextRow) {
	t.Helper()
	row := propsheet.Text("Name", "", 40)
	row.Paste(edited)
	f := propsheet.NewForm(row)
	if row.Value() != edited {
		t.Fatalf("setup: row holds %q, want %q", row.Value(), edited)
	}
	if !f.Dirty() {
		t.Fatal("setup: form did not become dirty after its row was edited")
	}
	return f, row
}

// newSheetDialog builds a PropDialog whose every page is loaded and dirty,
// without touching a server: forms are installed from OnLoadPage exactly
// as PropDialog.onLoadPage does, minus its goroutine. rowFor, if non-nil,
// receives each page's edited row.
func newSheetDialog(t *testing.T, pages []propPage, applies map[int]propApply, rowFor func(int, *propsheet.TextRow)) *PropDialog {
	t.Helper()
	sheet := withScreen(propsheet.NewPropertySheet("Test Properties"), tuikittest.NewScreen(120, 40))
	d := &PropDialog{PropertySheet: sheet, pages: pages, applyFn: applies}

	titles := slicex.Map(pages, func(p propPage) string { return p.title })
	d.SetPages(titles)
	d.OnLoadPage = func(page, seq int) {
		f, row := dirtyForm(t, "edited-"+titles[page])
		d.SetPageForm(page, seq, f)
		if rowFor != nil {
			rowFor(page, row)
		}
	}
	d.Show()
	for i := range pages {
		d.SelectPage(i)
	}
	if got := len(d.DirtyPages()); got != len(pages) {
		t.Fatalf("setup: %d dirty pages, want %d", got, len(pages))
	}
	return d
}

func TestDiscardedRefreshPageIsExcludedFromApply(t *testing.T) {
	for _, state := range []string{"loading", "error"} {
		t.Run(state, func(t *testing.T) {
			var applied []int
			d := newSheetDialog(t, []propPage{{title: "General"}, {title: "Other"}},
				map[int]propApply{
					0: func(context.Context) error { applied = append(applied, 0); return nil },
					1: func(context.Context) error { applied = append(applied, 1); return nil },
				}, nil)
			d.SelectPage(0)
			pendingSeq := 0
			d.OnLoadPage = func(_ int, seq int) { pendingSeq = seq }
			var proceed func()
			d.ConfirmDiscard = func(_ int, next func()) { proceed = next }
			d.Refresh(0)
			if pages, _ := d.dirtyApplyFns(); proceed == nil || len(pages) != 2 {
				t.Fatal("refresh discarded edits before confirmation")
			}
			proceed()
			if pendingSeq == 0 || d.PageState(0) != propsheet.PageLoading {
				t.Fatal("confirmed refresh did not start loading")
			}
			if state == "error" {
				d.SetPageError(0, pendingSeq, errors.New("refresh failed"))
			}
			d.Commit()
			pages, fns := d.dirtyApplyFns()
			if len(pages) != 1 || pages[0] != 1 || len(fns) != 1 {
				t.Fatalf("preflight selected pages %v and %d closures; want only unrelated page [1]",
					pages, len(fns))
			}
			for _, fn := range fns {
				if err := fn(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if len(applied) != 1 || applied[0] != 1 {
				t.Errorf("applied pages %v, want only unrelated page [1]", applied)
			}
		})
	}
}

func TestPropertiesDiscardPromptCannotRefreshReplacementPages(t *testing.T) {
	for _, target := range []int{0, 1} {
		t.Run(fmt.Sprintf("old-page=%d", target), func(t *testing.T) {
			a := newTestApp()
			s := tuikittest.NewScreen(120, 40)
			a.screen = s
			a.modals.SetScreen(s)
			d := newSheetDialog(t, []propPage{{title: "General"}, {title: "Other"}}, nil, nil)
			d.app = a
			d.ConfirmDiscard = d.onConfirmDiscard
			d.SelectPage(target)
			a.modals.Register(d)
			confirm := a.confirmDialog()
			a.modals.Register(confirm)
			a.modals.Sync()
			a.handleKey(tuikittest.Key(tcell.KeyF5))
			a.modals.Sync()
			a.modals.Draw(s)
			if a.modals.Top() != confirm {
				t.Fatal("Refresh did not open the actual nested discard prompt")
			}
			if _, _, found := s.Find("Discard Changes"); !found {
				t.Fatal("discard prompt was not rendered")
			}

			loads := 0
			fresh, row := dirtyForm(t, "replacement object's edit")
			d.OnLoadPage = func(page, seq int) {
				loads++
				d.SetPageForm(page, seq, fresh)
			}
			d.SetPages([]string{"Replacement object"})
			d.Show()
			a.modals.Sync()
			if a.modals.Top() != confirm || loads != 1 {
				t.Fatal("replacement setup lost the pending nested prompt")
			}
			a.handleKey(tuikittest.Key(tcell.KeyEnter))
			a.modals.Sync()
			a.modals.Draw(s)
			if confirm.Visible() || a.modals.Top() != d {
				t.Fatal("answering the prompt did not return to Properties")
			}
			if loads != 1 || d.PageForm(0) != fresh || !fresh.Dirty() || row.Value() != "replacement object's edit" {
				t.Fatal("the old prompt reloaded or discarded the replacement object's form")
			}
			if _, _, found := s.Find("replacement object's edit"); !found {
				t.Fatal("replacement object's edited value was not rendered")
			}
		})
	}
}
