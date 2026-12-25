package tui

import (
	"github.com/gdamore/tcell/v3"
	"github.com/radix29/tuikit/core"
)

// HandleKey routes keys to F5 (execute), Ctrl+Enter (select the statement
// at the cursor), Ctrl+R (reload IntelliSense), Ctrl+PgUp/PgDn (result
// tabs), the splitter's Ctrl+Up/Down while the results hold focus, or the
// sub-region holding focus.
func (p *QueryPanel) HandleKey(ev *tcell.EventKey) bool {
	// The active results page's popup (the grid's context menu or Show Value,
	// the plan's summary popup) gets every key: they are centred on the
	// screen, whatever holds focus.
	if p.resultsShown && p.tabs.OverlayActive() {
		return p.tabs.HandleKey(ev)
	}
	// So does the editor's completion popup, but for F5, Ctrl+Enter and Ctrl+R:
	// left to the editor, F5 and Ctrl+R did nothing while suggestions showed,
	// and Ctrl+Enter typed a line break (gossms 6fefba3).
	if p.editor.OverlayActive() {
		if ev.Key() != tcell.KeyF5 && ev.Key() != tcell.KeyCtrlR && !core.IsCtrlEnter(ev) {
			return p.editor.HandleKey(ev)
		}
		p.editor.CloseCompletion()
	}
	if ev.Key() == tcell.KeyF5 {
		p.Execute()
		return true
	}
	if ev.Key() == tcell.KeyCtrlR && !p.resultsFocused {
		p.refreshCompletionCache()
		return true
	}
	// Ctrl+Enter selects the statement at the cursor for F5 to run; both
	// encodings, the modern protocol's and VTE's bare LF (core.IsCtrlEnter).
	// Outside SQL it does nothing but is still consumed: the editor would type
	// a line break.
	if core.IsCtrlEnter(ev) {
		p.selectStatementAtCursor()
		return true
	}
	// Ctrl+PgUp/PgDn cycle the result tabs, where the terminal reports Ctrl,
	// whichever half holds focus.
	if p.tabs.HandleNavigation(ev) {
		return true
	}
	if !p.resultsFocused {
		return p.editor.HandleKey(ev)
	}
	if p.splitter.HandleKey(ev) {
		p.layoutChildren()
		return true
	}
	if p.onMessagesTab() && ev.Key() == tcell.KeyEnter && ev.Modifiers() == tcell.ModNone {
		if row, _ := p.messages.CursorPos(); p.goToMessageLine(row) {
			return true
		}
	}
	if p.tabs.HandleKey(ev) {
		return true
	}
	if ev.Key() == tcell.KeyEscape {
		p.setResultsFocused(false)
		return true
	}
	return false
}

// OverlayActive implements layout.OverlayPanel: the active results page's
// popup or the editor's completion is open.
func (p *QueryPanel) OverlayActive() bool {
	return p.resultsShown && p.tabs.OverlayActive() || p.editor.OverlayActive()
}

// pressHeader gives a fresh Button1 press to the connection bar: the database
// action, else the session cells. HeaderBar swallows a press on a greyed
// action, so why it is withheld is said here.
func (p *QueryPanel) pressHeader(ev *tcell.EventMouse) bool {
	if p.frame.HandleHeaderMouse(ev, true) {
		if p.connectionHeader.ActionDisabled {
			p.app.setStatus(p.databaseReason())
		}
		return true
	}
	mx, my := ev.Position()
	return p.sessionTools.Press(p.toolRect, mx, my, p.app.contextMenu, p.frame.Bounds())
}

// HandleMouse routes mouse events to the connection bar, the splitter, the
// result tabs, the editor or the results area.
func (p *QueryPanel) HandleMouse(ev *tcell.EventMouse) bool {
	// A release goes to every latch owner wherever it lands, so a drag that
	// left its widget still ends; the group passes it to its active page
	// only, so a hidden page (the plan's detail hover, gossms 2ef900f) never
	// sees it. An open popup's owner gets the real event, the rest a release
	// nowhere.
	if ev.Buttons() == tcell.ButtonNone {
		p.dragZone.Release()
		editorEv, groupEv, splitterEv := ev, ev, ev
		if p.resultsShown && p.tabs.OverlayActive() {
			editorEv, splitterEv = core.ReleaseNowhere(ev), core.ReleaseNowhere(ev)
		} else if p.editor.OverlayActive() {
			groupEv, splitterEv = core.ReleaseNowhere(ev), core.ReleaseNowhere(ev)
		}
		if !p.resultsShown {
			groupEv = core.ReleaseNowhere(ev)
		}
		handled := p.splitter.HandleMouse(splitterEv)
		if handled {
			p.layoutChildren()
		}
		handled = p.editor.HandleMouse(editorEv) || handled
		return p.tabs.HandleMouseWithFresh(groupEv, false) || handled
	}
	_, held := p.dragZone.Owner()
	// An open popup gets every event, as in HandleKey.
	if p.resultsShown && p.tabs.OverlayActive() {
		p.dragZone.Arm(ev, qZoneResults)
		p.setResultsFocused(true)
		return p.tabs.HandleMouseWithFresh(ev, !held)
	}
	if p.editor.OverlayActive() {
		handled := p.editor.HandleMouse(ev)
		if handled && !held {
			// The press may have closed the popup: the rest of it is still the
			// editor's.
			p.dragZone.Arm(ev, qZoneEditor)
		}
		return handled
	}
	mx, my := ev.Position()
	// From the arming press to its release, events belong to the sub-region
	// that claimed it, wherever the pointer drifts.
	if p.dragZone.Route(ev, p.routeDrag) {
		return true
	}
	if r := p.frame.Bounds(); mx < r.X || mx >= r.X+r.W {
		return false
	}
	if p.resultsShown && p.splitter.HandleMouse(ev) {
		p.layoutChildren()
		p.dragZone.Arm(ev, qZoneSplitter)
		return true
	}
	// The connection bar acts on the press; qZoneHeader swallows the drag.
	if ev.Buttons() == tcell.Button1 && p.pressHeader(ev) {
		p.dragZone.Arm(ev, qZoneHeader)
		return true
	}
	// A left or right click decides which sub-region has the keyboard.
	if ev.Buttons() == tcell.Button1 || ev.Buttons() == tcell.Button2 {
		if p.editor.HandleMouse(ev) {
			p.dragZone.Arm(ev, qZoneEditor)
			p.setResultsFocused(false)
			return true
		}
		p.wentToLine = false
		if p.resultsShown && p.tabs.Bounds().Contains(mx, my) {
			p.dragZone.Arm(ev, qZoneResults)
			contentPress := p.tabs.Rects().Content.Contains(mx, my)
			handled := p.tabs.HandleMouseWithFresh(ev, true)
			// A press on the content takes focus, except a double-click on an
			// error that sent the caret to its line; a strip press only
			// switches the tab.
			if handled && contentPress {
				p.setResultsFocused(!p.wentToLine)
			}
			return handled
		}
		p.dragZone.Arm(ev, qZoneUnclaimed)
		return false
	}
	if p.editor.HandleMouse(ev) {
		return true
	}
	return p.resultsShown && p.tabs.HandleMouseWithFresh(ev, true)
}

// routeDrag delivers a held-Button1 event to the sub-region that armed the
// gesture; an unclaimed press swallows it. The group owns capture within
// the results area, its strip included.
func (p *QueryPanel) routeDrag(ev *tcell.EventMouse, zone queryDragZone) {
	switch zone {
	case qZoneSplitter:
		if p.splitter.HandleMouse(ev) {
			p.layoutChildren()
		}
	case qZoneEditor:
		p.editor.HandleMouse(ev)
	case qZoneResults:
		p.tabs.HandleMouseWithFresh(ev, false)
	}
}
