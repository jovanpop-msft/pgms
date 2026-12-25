package tui

import (
	"runtime/debug"

	"github.com/radix29/tuikit/dialogs"
	"github.com/radix29/tuikit/layout"
)

// app_panel_close.go is closing a panel and quitting. A query panel with an
// open transaction asks first (confirmOpenTransaction), then one with
// unsaved text asks to save it (gossms's save prompts).

// closePanelAt removes the panel at index i, first releasing what it owns
// through layout.Disposable (a query panel's dedicated connection, an
// in-flight read), which would otherwise run to completion server-side and
// post its result against a panel that is no longer hosted. One interface
// check, not a per-type switch.
func (a *App) closePanelAt(i int) {
	if d, ok := a.panels.PanelAt(i).(layout.Disposable); ok {
		d.Close()
	}
	a.panels.RemovePanel(i)
	a.releaseClosedPanelMemory()
}

// releaseClosedPanelMemory hands a closed panel's heap back to the OS. A
// panel can hold every row of its last result set while open, and dropping
// the panel only makes garbage: Go's pacer collects it whenever it decides to
// and the scavenger returns pages later still. debug.FreeOSMemory does both.
//
// On a background goroutine because it is a full blocking GC plus a scavenge,
// long enough on a multi-gigabyte heap to stall a redraw. Nothing waits on the
// result.
func (a *App) releaseClosedPanelMemory() {
	if !a.reclaiming.CompareAndSwap(false, true) {
		return // one is already running; it will sweep this panel's heap too
	}
	a.safego("reclaiming a closed panel's memory", func() {
		defer a.reclaiming.Store(false)
		debug.FreeOSMemory()
	})
}

// requestClosePanel implements Ctrl+W / File > Close and a tab's [x] button.
// A panel whose layout.Closable reports false can't be closed; the tab bar
// omits its [x] and this is Ctrl+W's backstop.
//
// A query panel whose session holds an open transaction or whose editor has
// unsaved changes asks first, the transaction first, as SSMS does.
func (a *App) requestClosePanel(i int) {
	p := a.panels.PanelAt(i)
	if !layout.PanelClosable(p) {
		return
	}
	qp, ok := p.(*QueryPanel)
	if !ok {
		a.closePanelAt(i)
		return
	}
	a.confirmOpenTransaction(qp, "closing the window", func() {
		if !qp.Dirty() {
			a.closePanelByPointer(qp)
			return
		}
		// Three-way, not Yes/No: "No" here discards the panel's unsaved
		// text, so Escape must not silently mean it.
		a.confirmDialog().ShowConfirmCancel("Close Query",
			qp.Title()+" has unsaved changes. Save before closing?",
			func(answer dialogs.ConfirmAnswer) {
				switch answer {
				case dialogs.ConfirmYes:
					a.saveQueryPanel(qp, false, func() { a.closePanelByPointer(qp) })
				case dialogs.ConfirmNo:
					a.closePanelByPointer(qp)
				}
				// ConfirmCancel: the panel stays open, unsaved.
			})
	})
}

// closePanelByPointer closes p by finding its index now: a prompt's
// callback holds the panel, whose index may have moved meanwhile.
func (a *App) closePanelByPointer(p layout.Panel) {
	for i := range a.panels.Count() {
		if a.panels.PanelAt(i) == p {
			a.closePanelAt(i)
			return
		}
	}
}

// requestQuit implements Ctrl+Q / File > Exit: offers to commit every query
// panel's open transaction and save every unsaved one before tearing the
// screen down, and abandons the quit if a prompt is cancelled, a commit
// fails or a Save is backed out of. It reports whether quitting went
// through; a prompt quits from its callback.
func (a *App) requestQuit() (quitting bool) {
	var pending []*QueryPanel
	for i := range a.panels.Count() {
		if qp, ok := a.panels.PanelAt(i).(*QueryPanel); ok && qp.needsQuitPrompt() {
			pending = append(pending, qp)
		}
	}
	if len(pending) == 0 {
		a.quit()
		return true
	}
	a.askBeforeQuit(pending, 0)
	return false
}

// needsQuitPrompt reports whether quitting would lose something of p's.
func (p *QueryPanel) needsQuitPrompt() bool {
	return p.Dirty() || p.hasOpenTransaction()
}

// askBeforeQuit walks panels from index i, asking about each one's open
// transaction and then its unsaved changes, and quits once it runs off the
// end. Recursion through the dialogs' callbacks, since each answer (and its
// COMMIT or write) must land before the next question; panels are
// re-checked as reached, as one may have closed meanwhile.
//
// A cancelled prompt, a failed commit, or a Save refused or backed out of (at
// the file dialog, or at the changed-on-disk question) stops the walk and
// leaves the app open.
func (a *App) askBeforeQuit(panels []*QueryPanel, i int) {
	for i < len(panels) && (!a.panelHosted(panels[i]) || !panels[i].needsQuitPrompt()) {
		i++
	}
	if i >= len(panels) {
		a.quit()
		return
	}
	qp := panels[i]
	next := func() { a.askBeforeQuit(panels, i+1) }
	a.confirmOpenTransaction(qp, "exiting", func() {
		if !qp.Dirty() {
			next()
			return
		}
		a.confirmDialog().ShowConfirmCancel("Exit pgMS",
			qp.Title()+" has unsaved changes. Save before exiting?",
			func(answer dialogs.ConfirmAnswer) {
				switch answer {
				case dialogs.ConfirmYes:
					a.saveQueryPanel(qp, false, next)
				case dialogs.ConfirmNo:
					next()
				}
				// ConfirmCancel: abandon the quit; every panel stays as it is.
			})
	})
}

func (a *App) closeActivePanel() {
	if i := a.panels.ActiveIndex(); i >= 0 {
		a.requestClosePanel(i)
	}
}
