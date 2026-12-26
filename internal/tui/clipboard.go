package tui

import (
	"github.com/gdamore/tcell/v3"
	"github.com/radix29/tuikit/clipboard"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
)

// clipboardTarget is any widget that can take part in Copy/Cut/Paste: an alias
// for core.ClipboardTarget, which lives there so tuikit's dialogs can hand one
// back (see core.ClipboardHost). widgets.InputField, editor.Editor,
// controls.DataGrid and propsheet.PropertySheet satisfy it structurally.
type clipboardTarget = core.ClipboardTarget

// clip is the App's clipboard.Dispatcher, built on first use (on the UI
// goroutine, as every caller is) so an App a test builds as a bare literal has
// one too. It moves text between activeClipboardTarget and the system
// clipboard: newest copy wins, OSC 52 fallback, a paste aimed once and dropped
// if its target changed before the text arrived, bracketed paste as one edit
// (see tuikit's clipboard.Dispatcher for the bugs each part names).
func (a *App) clip() *clipboard.Dispatcher {
	if a.clipDispatcher == nil {
		a.clipDispatcher = &clipboard.Dispatcher{
			Screen: func() tcell.Screen { return a.screen },
			// The explicit nil: activeClipboardTarget's nil interface converts to a
			// nil clipboard.Target, which Paste and Deliver test for.
			Resolve: func() clipboard.Target {
				if t := a.activeClipboardTarget(); t != nil {
					return t
				}
				return nil
			},
			Token: func() any { return clipboardTargetToken(a.modals.Top()) },
			Post:  a.postAndWake,
			Go:    a.safego,
			// Every Target comes from Resolve, so it is a clipboardTarget.
			Pasted: func(t clipboard.Target) { a.notifyClipboardEdit(t.(clipboardTarget)) },
			// OSC 52 has no acknowledgement, so the caller's "Copied to clipboard"
			// may be false: VTE (xfce4-terminal, GNOME Terminal) ignores OSC 52
			// writes. Overwrites the caller's status, which it set synchronously,
			// before this ran.
			Unconfirmed: func() { a.setStatus("Copied via terminal (may be unsupported)") },
			NativeWrite: func(text string) bool { return clipboardWriter(text) },
		}
	}
	return a.clipDispatcher
}

// activeClipboardTarget resolves which widget Copy/Cut/Paste acts on now: the
// focused field in the frontmost open dialog, or, while the panels have the
// keyboard, what the active one names as a core.ClipboardHost (a query panel:
// its editor, grid or Messages). nil when nothing focused can participate.
func (a *App) activeClipboardTarget() clipboardTarget {
	if a.screenTooSmall() {
		return nil
	}
	// An open dialog owns the clipboard outright: its focused field, or nothing.
	// Never fall past it to a panel underneath, or Ctrl+X with a dialog open
	// would cut the selection of the panel behind it. A dialog that isn't a
	// ClipboardHost has no text, so nil.
	if target, owned := a.modals.ClipboardTarget(); owned {
		return target
	}
	// With Object Explorer focused the panel behind it is not a target, or
	// Ctrl+X there would cut the query's current line. A panel's open popup owns
	// the keyboard whichever side has the focus (handleKey).
	if !a.panels.Focused() && !a.panels.OverlayActive() {
		return nil
	}
	return a.panels.FocusedClipboardTarget()
}

// copySelection runs Copy (Ctrl+C / Edit > Copy) using the target's native
// copy contract (core.ClipboardCopyText: a DataGrid copies its viewer
// selection, else its cells, blocks or marked rows). The host owns delivery
// and status, not widget selection rules.
func (a *App) copySelection() {
	if text, ok := core.ClipboardCopyText(a.activeClipboardTarget()); ok {
		a.copyWithStatus(text)
	} else if t := lineClipboardTarget(a.activeClipboardTarget()); t != nil {
		a.copyWithStatus(t.CopyLine())
	}
}

// lineClipboardTarget is t when Copy and Cut take its current line whole: a
// non-empty text editor with nothing selected, as in SSMS. nil otherwise.
func lineClipboardTarget(t clipboardTarget) core.ClipboardLineTarget {
	if t == nil || t.HasSelection() || !t.CanSelectAll() {
		return nil
	}
	lt, _ := t.(core.ClipboardLineTarget)
	return lt
}

// cutSelection runs Cut (Ctrl+X / Edit > Cut): like copySelection, but
// also removes the selected text from the target.
func (a *App) cutSelection() {
	target := a.activeClipboardTarget()
	if target == nil {
		return
	}
	cut := target.Cut
	if !target.HasSelection() {
		lt := lineClipboardTarget(target)
		if lt == nil {
			return
		}
		cut = lt.CutLine
	}
	// "" means nothing was cut (a password field refuses Cut): keep the clipboard,
	// report nothing, and tell no dialog its field changed.
	text := cut()
	if text == "" {
		return
	}
	a.writeClipboard(text)
	a.setStatus("Cut to clipboard")
	a.notifyClipboardEdit(target)
}

// notifyClipboardEdit tells the frontmost dialog that a Cut or Paste changed
// one of its fields, so it can follow up as after a keystroke (see
// core.ClipboardEditHandler).
func (a *App) notifyClipboardEdit(target clipboardTarget) {
	a.modals.ClipboardEdited(target)
}

// writeClipboard sends text to the clipboard: the native OS clipboard
// (xclip/xsel/wl-copy/pbcopy, the Win32 API on Windows) off the UI thread,
// falling back to OSC 52, the newest of several copies winning. See
// clipboard.Dispatcher.Copy.
func (a *App) writeClipboard(text string) { a.clip().Copy(text) }

// clipboardWriter is clipboard.Write, swapped by tests (read at each write, so
// a swap reaches a Dispatcher already built).
var clipboardWriter = clipboard.Write

// copyWithStatus is writeClipboard plus the status-line acknowledgement, for
// a Copy that is the whole interaction (Key Diagnostics' Copy button): nothing
// else on screen changes, so without the message there is no sign it worked.
func (a *App) copyWithStatus(text string) {
	a.writeClipboard(text)
	a.setStatus("Copied to clipboard")
}

// pasteFromClipboard runs Paste (Ctrl+V / Edit > Paste): the target is resolved
// once, now, and the text dropped unless that widget (and, through
// clipboardTargetToken, that field) is still the target when it arrives — a
// paste aimed at a closed dialog's field would otherwise land in the panel
// behind it. See clipboard.Dispatcher.Paste and Deliver.
func (a *App) pasteFromClipboard() { a.clip().Paste() }

// clipboardTargetToken is the identity of the field a host has focus on, or nil
// from a host that doesn't distinguish its fields. See
// core.ClipboardTargetTokener.
func clipboardTargetToken(top Dialog) any {
	if t, ok := top.(core.ClipboardTargetTokener); ok {
		return t.ClipboardTargetToken()
	}
	return nil
}

// selectAllInTarget runs Select All (Ctrl+A / Edit > Select All) on whichever
// widget Copy/Cut/Paste would act on.
func (a *App) selectAllInTarget() {
	if target := a.activeClipboardTarget(); target != nil {
		target.SelectAll()
	}
}

// showClipboardMenu pops up the standard right-click menu for a text field at
// (x,y) — Cut, Copy, Paste and Select All, or Copy and Select All on a read-only
// one (controls.ClipboardMenuItems) — wired to the same App-level actions as
// the shortcuts and the Edit menu, so each acts on activeClipboardTarget.
func (a *App) showClipboardMenu(target clipboardTarget, x, y int) {
	if target == nil {
		return
	}
	a.contextMenu.Show(x, y, controls.ClipboardMenuItems(target, controls.ClipboardActions{
		Cut:       a.cutSelection,
		Copy:      a.copySelection,
		Paste:     a.pasteFromClipboard,
		SelectAll: a.selectAllInTarget,
	}))
}

// openDialogClipboardMenu is a right-click on a dialog's text field: the
// frontmost dialog focuses the field under the pointer (core.ClipboardFocuser)
// and the field's Cut/Copy/Paste menu opens there. One route for every dialog,
// so no field needs its own right-click handler. False when no dialog is open,
// it has no field there, or it isn't a focuser: the click then routes as usual.
func (a *App) openDialogClipboardMenu(x, y int) bool {
	f, ok := a.modals.Top().(core.ClipboardFocuser)
	if !ok || !f.FocusClipboardTargetAt(x, y) {
		return false
	}
	target, _ := a.modals.ClipboardTarget()
	a.showClipboardMenu(target, x, y)
	if target != nil {
		a.contextMenu.MarkContext()
	}
	return true
}
