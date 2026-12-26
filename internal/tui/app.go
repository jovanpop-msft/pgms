// Package tui is pgms's application: the app shell, Object Explorer, Details,
// Properties, query panels and dialogs, over tuikit. Everything here knows
// about pgmo and config.Connection; tuikit knows nothing of either.
//
// The frame (this file, app_events.go, app_focus.go, app_dialogs.go, menu.go
// and the dialogs they open) is gossms's internal/tui at ffa8e8b6afc7 adapted:
// what stays is every mechanism whose action exists in pgms yet; the rest
// arrives with the phase that brings its action (docs/open-threads.md § Connect dialog and status bar).
package tui

import (
	"context"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/dump"
	"github.com/radix29/tuikit/clipboard"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/dialogs"
	"github.com/radix29/tuikit/layout"
	"github.com/radix29/tuikit/loop"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/widgets"
)

// App is the root application struct, owning the screen and every UI panel —
// the one place tuikit controls are bound to PostgreSQL-specific behaviour.
type App struct {
	// screen is nil until Run initialises it, and in every App a test builds
	// without setScreen.
	screen tcell.Screen

	explorerSplit *layout.Splitter

	explorer *ObjectExplorer

	// detailBrowser is the always-present Object Explorer Details panel (see
	// DetailBrowser.Closable), the first in panels. Its own field rather than
	// found via panels: every selection change feeds it.
	detailBrowser *DetailBrowser

	// panels is the right-hand stack of tabs; the query panels in it are what
	// EmergencySave keeps.
	panels *layout.PanelManager

	// drag is the Object Explorer node drag toward the query editor: armed by
	// a Button1 press over a draggable node, started past the threshold,
	// dropped on release (handleMouse, routeRelease, dropExplorerNode).
	drag core.Drag[*explorerNode]

	// schemaMoveRun owns Move to Schema's schema list, from its read through
	// the confirmation: any new input abandons it, so the list never opens over
	// what the user went on to do (gossms 688a309, e1059aa).
	schemaMoveRun latest

	// buttonPress tracks whether Button1 is held, wherever the gesture
	// started. The per-widget latches only catch a resend staying inside one
	// widget; this lets handleMouse tell a drag that started elsewhere and
	// drifted across the status row from a fresh press there.
	buttonPress core.PressLatch

	// gestureOwner is the region that claimed the Button1 press currently
	// held. Without it a drag that wanders out of its region is handed to
	// whatever it wanders over: crossing the splitter would resize the panes.
	// Released on ButtonNone.
	gestureOwner core.Gesture[appGestureOwner]

	// gestureOverlay holds the modal layer as it stood when the current
	// gesture began (overlaySnapshot), so handleMouse can drop held Button1
	// once a dialog, context menu or menu dropdown has opened or closed since.
	gestureOverlay core.OverlayGuard[overlayStack]

	menuBar     *controls.MenuBar
	toolbar     *controls.Toolbar
	contextMenu *controls.ContextMenu

	// clipboardMenuTarget is the field an open right-click clipboard menu is
	// bound to, clipboardMenuItems that menu's items (showClipboardMenu); both
	// nil once it closes.
	clipboardMenuTarget clipboardTarget
	clipboardMenuItems  []controls.MenuItem

	// statusText is the status line's message.
	statusText string

	// statusRect is the footer's message line, statusMenuRect its button row
	// below (status_menu.go); both zero while the terminal is too small.
	statusRect, statusMenuRect core.Rect

	// statusMenu is the button row as last drawn: the click and Alt+digit
	// paths act on what is on screen.
	statusMenu *controls.ToolRow

	// statusHistoryDialog records every status message from startup, open or
	// not, and logStatus feeds it from background goroutines, so unlike every
	// other dialog (app_dialogs.go) it is built eagerly in buildUI.
	statusHistoryDialog *StatusHistoryDialog

	// modals holds every dialog built so far, registered by dialogOf, and the
	// live z-order of the open ones (see dialog_stack.go).
	modals dialogs.Stack

	cfg *config.Config

	// connections is Object Explorer's connections, one root each, in the
	// order they were made (app_connections.go).
	connections    []*db.ServerConn
	entraAttempt   *entraConnectAttempt
	entraWorkspace *db.ServerConn
	entraDial      func(context.Context, *db.EntraConfig, func(db.DeviceCodePrompt), func(string)) (*db.ServerConn, error)

	// groupBySchema is View > Group by Schema (P8.3), off at startup and
	// never saved: flat schema.name lists, goSSMS's default. Flipped by
	// toggleGroupBySchema (View menu, Alt+G, the explorer's title button).
	groupBySchema bool

	// actualPlanEnabled is Query > Actual Execution Plan (the toolbar's
	// Act.Plan), off at startup and never saved: Execute runs each statement
	// EXPLAIN takes under EXPLAIN ANALYZE, rolled back (query_panel_plan.go).
	actualPlanEnabled bool

	// metaEnabled is Query > Output Column Metadata (the toolbar's Meta), off
	// at startup and never saved: a run's Messages list each result set's
	// columns and types (column_meta.go). QueryPanel.setResult reads it on the
	// UI goroutine once the run returns.
	metaEnabled bool

	// wordWrap is Edit > Word Wrap (Alt+Z), off at startup and never saved:
	// display-only soft wrapping of every query editor and of Details'
	// definition, applied to the open ones by toggleWordWrap and to new ones
	// by NewQueryPanel and newObjectDetailPane.
	wordWrap bool

	// savedFilters remembers each filtered folder's nodeFilter by identity
	// (filterKey), so a reconnect or a Refresh above it comes back filtered;
	// session only. filterMu guards it: fetchChildren restores from it on the
	// loading goroutine, applyNodeFilter writes from the UI goroutine.
	savedFilters map[filterKey]*nodeFilter
	filterMu     sync.Mutex

	// completion is IntelliSense's catalog snapshots, one per server
	// identity and database (completionKey, completion_inventory.go).
	completion map[string]*completionInventory
	// completionParams is the configuration parameters it offers, one per
	// server identity (connectionIdentity, completion_settings.go).
	completionParams map[string]*completionSettings

	// saves is the background config saves (app_saves.go).
	saves appSaves

	// events is the event loop (tuikit's loop.EventLoop, wired by
	// eventLoop): it drains wake, coalesces pointer motion and draws. Its
	// LastButtons is the previous mouse event's button state, which tells a
	// resent held button from a fresh press.
	events loop.EventLoop

	// discardMouseGesture swallows the rest of a press that crossed the
	// too-small screen, so it ends before it can activate controls that
	// became visible again (gossms a048389).
	discardMouseGesture bool

	// clipDispatcher moves text between the widgets and the system clipboard;
	// reach it through App.clip, which builds it.
	clipDispatcher *clipboard.Dispatcher

	// wake is the queue background goroutines hand results to the UI
	// goroutine through (see postAndWake), and the gate ordering quit's
	// screen.Fini() against a wake in flight (tuikit's loop.Poster).
	wake loop.Poster

	// tasks is the Background Tasks registry (tasks.go), wired to wake by
	// wireTasks.
	tasks loop.Tasks

	// queryPanelCnt numbers new query panels' titles ("Q1", "Q2", …).
	queryPanelCnt int

	// startupPath is the file OpenAtStartup named, "" for none, and
	// startupPanel the query panel Run opened it in until the first connect
	// connects it (connectStartupPanel).
	startupPath  string
	startupPanel *QueryPanel

	// reclaiming is true while releaseClosedPanelMemory's background
	// FreeOSMemory is running, so closing several panels in a row queues one
	// reclaim rather than one per panel.
	reclaiming atomic.Bool
}

// readyStatus is the status line's opening message. The keys that work
// before anything is open are on the button row below it (gossms 10f5be3).
const readyStatus = "Ready"

// NewApp constructs the application.
func NewApp() *App {
	a := new(App{
		statusText: readyStatus,
		cfg:        config.Load(),
	})
	// Editors built where the config is out of reach pick the width up from
	// this default; the ones that can reach it call SetIndentWidth as well, so a
	// live change from Options reaches them without a restart.
	editor.SetDefaultIndentWidth(a.cfg.IndentWidth)
	a.wireTasks()
	return a
}

// Run initialises the screen and enters the event loop.
func (a *App) Run() error {
	s, err := core.Init()
	if err != nil {
		return fmt.Errorf("init screen: %w", err)
	}
	a.setScreen(s)
	defer s.Fini()
	defer a.shutdown()

	applyColorTheme(s, a.cfg.Theme)
	a.buildUI()
	a.layoutAll()
	a.safego("removing a killed run's credential files", dump.SweepRunFiles)
	// Before the Connect dialog, so the dialog opens over the file's panel.
	a.openStartupFile()
	// Open Connect on startup — nothing works without a server. modals.Sync
	// must run before the first draw: draw renders the open dialogs, which
	// are otherwise synced only inside the event loop, so the dialog would not
	// appear until the first keypress.
	a.connectDialog().Show()
	a.modals.Sync()
	a.draw()

	// tcell v3 has no PollEvent/PostEvent; events come from the EventQ()
	// channel, which Fini() closes, so the loop exits on quit without a
	// sentinel. loop.EventLoop owns the frame skipping: a motion event with
	// more already queued is not drawn, and the last of a burst always is.
	a.eventLoop().Run()
	return nil
}

// shutdown closes the connections as the event loop ends, then waits, within
// the SSH cleanup budget, for the owners' pending releases (FR-056), then
// removes the service stubs left to the process, as the CLI does (D156).
func (a *App) shutdown() {
	a.closeConnections()
	db.AwaitSSHCleanups()
	db.CloseServiceStubs()
}

// eventLoop returns a's event loop, wiring its handlers on first use, so a
// test App that never ran Run dispatches through the same path (gossms
// 24b9517).
//
// Every Dispatch, whatever woke it, drains wake first (loop.Poster.Drain) and
// syncs the modal stack so input routing sees what the drained callbacks
// changed. The filter comes next. It first ends a Dispatch whose drained
// callback quit (SaveOnSignal closes wake and Fini()s the screen): nothing is
// routed or drawn after that. Then the clipboard's share: a bracketed paste's
// markers and every key between them, and the terminal's OSC 52 reply to a
// Ctrl+V. After the event, the stack is synced again before drawing: the event
// may have opened or closed a dialog, and draw() renders straight from
// modals.Open().
func (a *App) eventLoop() *loop.EventLoop {
	l := &a.events
	if l.Key != nil {
		return l
	}
	l.Screen = a.screen
	l.Poster = &a.wake
	l.Before = a.modals.Sync
	l.Filter = func(ev tcell.Event) (consumed, skip bool) {
		if a.wake.Closed() {
			return true, true
		}
		return a.clip().HandleEvent(ev)
	}
	l.Resize = a.layoutAll
	l.Key = a.handleKey
	l.Mouse = a.handleMouse
	l.After = func() {
		a.modals.Sync()
		a.abandonStaleFormat()
		a.explorer.syncActiveDatabase()
	}
	l.Draw = a.draw
	return l
}

// handleEvent dispatches one event and reports whether the event loop should
// quit and whether the event needs a frame. Run owns the drawing, so a test
// can count frames across an event sequence.
func (a *App) handleEvent(ev tcell.Event) (quit bool, need loop.Frame) {
	return a.eventLoop().Dispatch(ev)
}

// postAndWake queues fn to run on the UI goroutine and immediately wakes the
// event loop, without waiting for an unrelated key or mouse event. Call it from
// a background goroutine, never from the UI goroutine.
//
// This is how every background operation in internal/tui reports its result,
// and the only way one should: writing the two calls out by hand invites
// nesting the wakeup inside the very closure waiting to be drained, which never
// fires.
func (a *App) postAndWake(fn func()) { a.wake.Post(fn) }

// drainPending runs the callbacks background goroutines have posted. The event
// loop drains wake at the top of every Dispatch itself (eventLoop); tests
// without an event loop call this by hand.
func (a *App) drainPending() { a.wake.Drain() }

// wakeEventLoop nudges the event loop to run one more iteration (drain and
// redraw). From a background goroutine only; see loop.Poster.Wake.
func (a *App) wakeEventLoop() { a.wake.Wake() }

// animateUntil wakes the event loop every period until done closes — the
// redraw clock for a widgets.Spinner, which is drawn from elapsed time and has
// nothing else to repaint it while the work it stands for is quiet
// (loop.Runner.Tick).
func (a *App) animateUntil(what string, period time.Duration, done <-chan struct{}) {
	a.runner().Tick(what, period, done, a.wakeEventLoop)
}

// buildUI creates all UI components from tuikit building blocks.
func (a *App) buildUI() {
	a.explorer = NewObjectExplorer(a)
	a.explorer.Focus(true)

	a.explorerSplit = newVerticalSplitter()

	a.panels = layout.NewPanelManager()
	a.panels.SetFramed(true)
	a.panels.EmptyText = "(no panels open)"
	a.panels.OnCloseTab = a.requestClosePanel
	a.detailBrowser = a.newDetailBrowser()
	a.panels.AddPanel(a.detailBrowser)

	a.menuBar = a.newMenuBar()

	// The toolbar's query buttons and Activity Monitor; the plan toggles
	// (P12) join them when they land.
	a.toolbar = controls.NewToolbar()
	a.toolbar.SetButtons(a.queryToolbar())
	a.menuBar.SetToolbar(a.toolbar)

	a.contextMenu = new(controls.ContextMenu{})

	// Every other dialog is built on first use (app_dialogs.go).
	a.statusHistoryDialog = NewStatusHistoryDialog(a)
	a.modals.Register(a.statusHistoryDialog)
}

// newVerticalSplitter is the app's explorer | panels split: the explorer
// starts at 25% and can take at most 80%.
//
// The bar is the one border the explorer's frame and the panels' frame share
// (SetJoinedFrames), not a line between two borders of their own, which cost
// three columns. Focus marks it as always belonging to the focused frame:
// keyboard focus is always on one side or the other, and each draws it as
// part of its box. draw makes its ends that frame's corners (SetActiveSide),
// so a focused ┬/┴ does not paint the other frame's border.
func newVerticalSplitter() *layout.Splitter {
	sp := layout.NewSplitter(layout.SplitterVertical, 0.25)
	sp.SetLimits(0.1, 0.8)
	sp.SetJoinedFrames(true)
	sp.Focus(true)
	return sp
}

// layoutAll recalculates every region from current screen size.
func (a *App) layoutAll() {
	// Dialogs first, and above the too-small guard: a dialog that outgrows the
	// terminal draws its borders and button row off-screen while still taking
	// every key, so the smallest sizes are where re-fitting matters most.
	a.modals.Relayout()

	// Zero until placed below: a too-small terminal draws no footer and
	// takes no click on one.
	a.statusRect, a.statusMenuRect = core.Rect{}, core.Rect{}
	if a.statusMenu != nil {
		a.statusMenu.Layout(core.Rect{}, "")
	}
	if a.screenTooSmall() {
		// A press held across the shrink cannot land on what comes back:
		// the rest of it is swallowed (handleMouse).
		a.menuBar.Close()
		if a.events.LastButtons()&^loop.WheelButtons != tcell.ButtonNone {
			a.discardMouseGesture = true
			a.drag.Release()
			a.gestureOwner.Release()
			a.routeRelease(core.ReleaseNowhere(tcell.NewEventMouse(0, 0, tcell.ButtonNone, 0)))
		}
		return
	}
	w, h := a.screen.Size()
	// The footer is two rows: the status line, then the button row.
	const menuH, footerH = 1, 2
	contentH := h - menuH - footerH
	a.statusRect = core.Rect{Y: h - 2, W: w, H: 1}
	a.statusMenuRect = core.Rect{Y: h - 1, W: w, H: 1}

	a.menuBar.SetBounds(0, 0, w)
	a.explorerSplit.SetBounds(0, menuH, w, contentH)

	// A hidden explorer is a collapsed first pane: an empty FirstRect, and
	// the panels get the whole width. Otherwise both rects take the bar's
	// column, where the two frames share a border.
	left := a.explorerSplit.FirstRect()
	right := a.explorerSplit.SecondRect()
	a.explorer.SetBounds(left.X, left.Y, left.W, left.H)
	a.panels.SetBounds(right.X, right.Y, right.W, right.H)
}

// screenTooSmall reports a terminal below the 20x5 minimum, where draw shows
// only the resize hint and input is limited to Escape and Ctrl+Q.
func (a *App) screenTooSmall() bool {
	if a.screen == nil {
		return false
	}
	w, h := a.screen.Size()
	return w < 20 || h < 5
}

// undersizeHint is the text draw shows instead of the UI below the minimum
// size. An open dialog is not drawn there and gets only Escape (handleKey), so
// the hint says one is waiting: Ctrl+Q with unsaved work otherwise opens its
// prompt invisibly and looks like it has done nothing. Escape is the one
// answer offered because it is always the safe one (cancel, keep everything);
// Tab/Enter stay blocked rather than acting on buttons nobody can see.
func (a *App) undersizeHint() string {
	const hint = "Resize terminal (min 20x5)."
	if a.modals.Top() != nil {
		return hint + " A dialog is waiting: Esc cancels it."
	}
	return hint
}

func (a *App) draw() {
	s := a.screen
	w, h := s.Size()
	s.Clear()
	// Clear leaves the terminal cursor where it was. An Editor shows it while
	// it draws active and nothing else ever hides it; whatever is active this
	// frame shows it again below.
	s.HideCursor()
	if a.screenTooSmall() {
		hint := widgets.StateRegion{
			Rect: core.Rect{W: w, H: h},
			StateOptions: widgets.StateOptions{
				State: widgets.StateFrame{Text: a.undersizeHint()},
				Style: func(widgets.StateFrame) tcell.Style { return theme.StyleStatusBar() },
				Wrap:  true,
			},
		}
		hint.Draw(s)
		s.Show()
		return
	}

	a.menuBar.Draw(s)
	if !a.explorerHidden() {
		a.explorer.Draw(s)
	}

	// Status line. DrawTextLine, not DrawTextClipped: a status can carry an
	// error joined from several, and DrawTextClipped drops the line break,
	// running the second message into the first without a space.
	if r := a.statusRect; r.W > 0 {
		statusStyle := theme.StyleStatusBar()
		core.FillRect(s, r, ' ', statusStyle)
		textW := r.W - 2
		if pos := a.caretPosition(); pos != "" {
			// On a narrow terminal the message needs the row more.
			if posW := core.DisplayWidth(pos); posW*3 <= textW {
				core.DrawTextRight(s, 1, r.Y, textW, statusStyle, pos)
				textW -= posW + 2
			}
		}
		core.DrawTextLine(s, 1, r.Y, textW, statusStyle, a.statusText+a.runningTasksSuffix())
	}
	a.drawStatusMenu(s)
	a.panels.DrawContent(s)
	// After both frames: the bar joins the edges they each drew on it, its
	// ends as the focused frame's corners.
	side := layout.SideFirst
	if a.panels.Focused() {
		side = layout.SideSecond
	}
	a.explorerSplit.SetActiveSide(side)
	a.explorerSplit.Draw(s)
	// Then the panels' floating menus and popups, exactly once, over the
	// finished workspace and the footer (tuikit layout.LayeredPanel, gossms
	// f47631a): drawn before the join, the bar cut through a popup's border.
	a.panels.DrawOverlay(s)

	// Overlays last, so the panels and status bar don't paint over the rows the
	// menu dropdown and context menu extend into. The toolbar's and Object
	// Explorer's hints are the lowest layer: any open overlay hides them.
	overlays := a.overlaySnapshot()
	if overlays.menuBar || overlays == (overlayStack{}) {
		a.menuBar.DrawOverlay(s)
	}
	if !a.explorerHidden() && overlays == (overlayStack{}) {
		a.explorer.DrawOverlay(s)
	}
	a.drawDragGhost(s, w)

	// Modal dialogs, drawn bottom-to-top so a nested dialog paints over its
	// parent. An open one has the keyboard, so an editor beneath it, still
	// drawn active, must not leave its cursor blinking inside the dialog; an
	// editor in the dialog shows it again.
	if a.modals.Top() != nil {
		s.HideCursor()
	}
	a.modals.Draw(s)

	// The context menu tops everything: it can open over a dialog's field.
	a.contextMenu.DrawOverlay(s)

	s.Show()
}

// caretPosition is the active query editor's caret for the right end of the
// status bar, "" when the active panel has no query editor. Both numbers are
// 1-based; the column is the drawn one, as SSMS's Col is (a tab counts as its
// width).
func (a *App) caretPosition() string {
	qp := a.activeQueryPanel()
	if qp == nil {
		return ""
	}
	row, _ := qp.editor.CursorPos()
	return fmt.Sprintf("Ln %d, Col %d", row+1, qp.editor.CursorColumn()+1)
}

// quit tears the screen down unconditionally — Fini closes EventQ(), ending
// Run's loop. User actions want requestQuit instead.
//
// a.wake.Close marks the app quitting and calls Fini() under the lock a wake
// sends under, so a racing wakeEventLoop either completes its send first or
// sees the close and skips it, never sending on the closed channel.
//
// screen is nil for an App a test builds without setScreen, and quitting
// (a.wake.Closed) is what everything else keys off, so it must be set either
// way.
func (a *App) quit() {
	a.wake.Close(func() {
		if a.screen != nil {
			a.screen.Fini()
		}
	})
}

// setStatus puts msg on the status bar and in the status history.
func (a *App) setStatus(msg string) {
	a.statusText = msg
	// nil for an App a test builds without buildUI.
	if a.statusHistoryDialog != nil {
		a.statusHistoryDialog.Record(msg)
	}
}

// logStatus records msg in the log file and the status-history dialog but,
// unlike setStatus, leaves a.statusText alone — for diagnostic detail that
// shouldn't clobber the status bar, such as a config-save failure.
func (a *App) logStatus(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Print(msg)
	if a.statusHistoryDialog != nil {
		a.statusHistoryDialog.Record(msg)
	}
}
