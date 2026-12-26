package tui

import (
	"github.com/gdamore/tcell/v3"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/gokit/textenc"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/format"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/pgms/internal/tui/planview"
	"github.com/radix29/pgms/internal/tui/sqledit"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/layout"
	"github.com/radix29/tuikit/theme"
)

// query_panel.go is the query window (P9.4): gossms's QueryPanel at
// 1613e24866d7 adapted. A SQL editor above a results area, separated by a
// resizable Splitter; once a query has run, the results area grows a tab
// bar, one tab per result set plus Messages (command tags, notices,
// errors). The run itself is query_panel_exec.go, drawing
// query_panel_draw.go, input query_panel_input.go, the tabs
// query_panel_tabs.go, Results To Text query_panel_text.go, Results To File
// query_panel_export.go, a grid's sort query_panel_sort.go. Files are
// app_panel_actions.go, Format Document format_document.go; plans come with
// P12.

// ResultsMode selects how a query panel shows a run's result sets, as
// SSMS's Query > Results To Grid/Text/File.
type ResultsMode int

const (
	ResultsModeGrid ResultsMode = iota
	ResultsModeText
	ResultsModeFile
)

// QueryPanel holds a SQL editor and its results, on a session of its own.
// It implements layout.Panel.
type QueryPanel struct {
	// frame draws connectionHeader above the body (queryPanelBody).
	frame *layout.TitleFrame
	// connectionHeader is the connection bar: the server and user, the
	// database as the picker's action, and sessionStrip at its right.
	connectionHeader *controls.HeaderBar
	title            string
	editor           *editor.Editor
	// completion is the editor's IntelliSense provider.
	completion *sqlCompletion
	// nameMarks are the script's table names, for underlining the unknown ones
	// (query_panel_names.go).
	nameMarks nameMarks
	results   *controls.DataGrid
	messages  *editor.Editor // read-only; backs the Messages tab
	// resultsText is read-only and backs a result set's tab under Results To
	// Text (textTabActive).
	resultsText *editor.Editor
	splitter    *layout.Splitter
	active      bool
	app         *App
	// lang is what the editor's text is written in: it picks the highlighter
	// and Edit > Format Document's formatter, and only SQL runs. Set only
	// through setLanguage, so the two never disagree; the zero value, SQL,
	// matches NewQueryPanel's editor.
	lang format.Language
	// resultsMode is Query > Results To Grid/Text/File's choice for this
	// panel; runMode is the one the run in flight or the last run started
	// with, which the menu can change mid-run.
	resultsMode, runMode ResultsMode
	// runText is the script the last run sent, whose result is on screen.
	runText string

	// resultsShown is false until the first run, or the first notice a run
	// attempt leaves (showResultsPane): until then the editor takes the
	// whole panel, as in SSMS. Once shown, the pane stays.
	resultsShown bool

	// conn is the panel's own connection (db.RoleQuery), dialled from the
	// Object Explorer connection it was opened on: IntelliSense reads
	// through its pool. nil = never connected; it may outlive a disconnect,
	// so Reconnect has its options to redial with.
	conn *db.ServerConn
	// session is the one session every run of this panel executes on,
	// opened on conn; nil exactly when conn is nil or closed.
	session *query.Session
	// database is the session's current_database(). Fixed by the
	// connection: PostgreSQL has no USE (docs/ui-rules.md), so the
	// header's picker opens a new one (changeDatabase).
	database string
	// pid is the session's backend process id, shown in the connection bar.
	pid uint32
	// settings is the session's search_path, statement_timeout and
	// current_schemas as last read (after every run), shown in the
	// connection bar; pins are the settings chosen there, set again on the tab's
	// next session (query_panel_session.go).
	settings query.Settings
	pins     []sessionPin
	// manualCommit is the session tools' Autocommit off: each run opens a
	// transaction block as psql's AUTOCOMMIT off does.
	manualCommit bool
	// sessionTools is the session settings' cells in the connection bar, on
	// toolRect, where sessionStrip last placed them.
	sessionTools controls.ToolRow
	toolRect     core.Rect
	// tx is the session's transaction state after its last statement,
	// read from pgconn, never guessed (docs/ui-rules.md). It decides whether
	// closing, reconnecting or quitting asks to commit first.
	tx query.TxStatus

	// connectingTo is the server connectForQueryPanel is still dialling for
	// this panel, "" when none; connectingDB the database it asked for.
	connectingTo, connectingDB string
	connectSource              *db.ServerConn
	// connectRun owns the dial in flight: a newer dial or Close supersedes it.
	connectRun latest
	// routeHold keeps an SSH route's pin across Reconnect until a
	// replacement is accepted or the panel closes.
	routeHold *db.SSHRouteHold
	// profile is the saved profile conn was opened from, "" for none: the
	// connection bar's name for the server.
	profile string

	filePath  string    // last path opened or saved; "" if never saved
	fileStamp fileStamp // filePath on disk as last read or written; see saveQueryPanel
	savedText string    // editor text as of the last save/load; compared by Dirty; set only by markSaved
	// fileEnc and fileEOL are how the opened file was encoded on disk, so
	// Save writes it back in the same shape rather than converting to
	// LF-separated UTF-8. Zero values suit a panel with no file
	// (decodeTextFile).
	fileEnc textenc.Encoding
	fileEOL textenc.EOL
	// fileLossy says filePath holds bytes that could not be decoded, shown as
	// U+FFFD: saving over it destroys them, so saveQueryPanel asks.
	fileLossy bool
	// dirty caches Dirty's answer for document version dirtyVer; dirtyValid
	// false forces a recompute (markSaved clears it).
	dirty      bool
	dirtyVer   uint64
	dirtyValid bool

	// sorts is the column order picked for each grid tab of result, with a
	// header click or the cell menu (query_panel_sort.go).
	sorts resultSorts

	// sortRun sorts a set too large to sort on the UI goroutine, and
	// sortRunKey is the order it is producing.
	sortRun    latest
	sortRunKey sortRunKey

	// formatRun is a Format Document too large for the UI goroutine, and
	// formatJob what it read (format_document.go); nil when none is running.
	formatRun latest
	formatJob *formatJob

	result *query.Result // last run's result; nil until the first, and after an estimated plan
	// planView is the Execution Plan tab: nil until a plan, and after a run
	// that made none (query_panel_plan.go). With result nil it is an
	// estimated plan's, its notes in planMessages (resultTabs).
	planView     *planview.PlanView
	planMessages []query.Message

	// whatIf is What-If Index's last draft here, offered again: an index is
	// rarely right the first time.
	whatIf whatIfDraft
	// tabs hosts the results area (gossms a7538d2): one page per resultTabs
	// label, its ActiveIndex the only selection authority. Result pages
	// borrow the shared grid or resultsText; Messages and the plan are
	// children of their own. It draws the strip and, for the pages the grid
	// does not cover, the status footer.
	tabs *controls.TabGroup

	// execStart is when the run in flight began, for the elapsed timer the
	// execDone ticker repaints.
	execStart time.Time
	// progress is the run in flight's live row counter, nil otherwise.
	progress *query.Progress
	// resultsNotice is a one-shot message ("No query to execute") outranking
	// the computed status line until the next run starts.
	resultsNotice string

	// messageErrorLines, messageLines and messageCols are, per rendered
	// line of the Messages tab, whether it belongs to an error, the 1-based
	// editor line that error points at (0 for none) and the 0-based column
	// on it. messageNotices is the notice the line belongs to, nil for any
	// other message.
	messageErrorLines []bool
	messageLines      []int
	messageCols       []int
	messageNotices    []*pgconn.Notice
	// wentToLine is set by goToMessageLine, so the click that called it
	// leaves focus in the editor.
	wentToLine bool

	// resultsFocused tracks which sub-region gets keyboard input: the
	// editor (false) or the results area (true).
	resultsFocused bool

	// dragZone is the sub-region that claimed the Button1 press being held.
	dragZone core.Gesture[queryDragZone]

	// textMemo is the last Results To Text rendering and what it was
	// rendered from, so switching tabs back does not format again.
	textMemo struct {
		key   textKey
		lines *editor.LineBuffer
	}
	// textRun formats a set too large to format on the UI goroutine, and
	// textRunKey is the rendering it is formatting.
	textRun    latest
	textRunKey textKey
	executing  bool
	cancel     func()
	// ending is "Committing" or "Rolling back" while endTransaction holds
	// the latch with no cancel, "" otherwise.
	ending string
	// execDone is closed when the run's goroutine exits, stopping the
	// elapsed-time ticker.
	execDone chan struct{}
}

// queryDragZone names the QueryPanel sub-region owning a mouse gesture.
type queryDragZone int

const (
	qZoneSplitter queryDragZone = iota
	qZoneHeader
	qZoneEditor
	qZoneResults
	qZoneUnclaimed
)

// NewQueryPanel creates an unconnected query panel titled title.
func NewQueryPanel(app *App, title string) *QueryPanel {
	results := controls.NewDataGrid()
	results.SetCellCursor(true)
	results.SetRowNumbers(true)
	results.SetTrailingSeparator(theme.Active().ShowGridTrailingSeparator)
	results.OnCopyRequest = app.copyWithStatus
	results.OnRowDoubleClick = func(int) { results.ShowValue() }
	p := &QueryPanel{
		app:      app,
		title:    title,
		editor:   editor.NewEditor(sqledit.Highlighter(theme.Active())),
		results:  results,
		splitter: layout.NewStackSplitter("─── Results ─── " + layout.ResizeHint),
	}
	results.SetStatusStyle(p.resultsStatusStyle)
	// The document's own bar, not the gap between tool windows
	// (theme.StyleInnerSplitter).
	p.splitter.SetInner(true)
	p.frame = layout.NewTitleFrame(queryPanelBody{p})
	p.buildSessionTools()
	p.connectionHeader = &controls.HeaderBar{Title: true, ActionAfterLeft: true,
		OnAction: p.openDatabasePicker, RightContent: &sessionStrip{p: p}}
	p.frame.SetHeader(p.connectionHeader)
	p.editor.SetIndentWidth(app.cfg.IndentWidth)
	p.editor.SetIndentRule(sqledit.IndentRule(p.editor))
	sqledit.Configure(p.editor)
	p.editor.SetCurrentLineHighlight(true)
	p.editor.SetWrapMode(app.wordWrap)
	p.editor.SetPairFinder(sqledit.PairAt)
	p.editor.SetUnderliner(p.unknownTableSpans)
	p.messages = editor.NewEditor(p.messagesHighlighter)
	p.messages.SetReadOnly(true)
	p.messages.OnDoubleClick = p.goToMessageLine
	p.messages.OnRightClick = func(x, y int) { app.showClipboardMenu(p.messages, x, y) }
	p.resultsText = editor.NewEditor(nil)
	p.resultsText.SetReadOnly(true)
	p.resultsText.SetIndentWidth(app.cfg.IndentWidth)
	p.resultsText.OnRightClick = func(x, y int) { app.showClipboardMenu(p.resultsText, x, y) }
	// A json, xml or picture cell opens in a panel of its own instead of the
	// grid's popup, decided by the column's type OID (cell_value.go).
	results.OnShowValue = func(col int, column, value string) bool {
		return app.openCellValuePanel(p.columnKind(col), column, value)
	}
	results.OnSortRequest = p.setResultSort
	results.CanSort = func() bool {
		_, ok := p.activeResultSet()
		return ok && p.resultsMode != ResultsModeText
	}
	results.OnMenuItems = p.gridCellMenuItems
	results.OnGridMenuItems = p.gridExportMenuItems
	p.editor.OnRightClick = func(x, y int) { app.showClipboardMenu(p.editor, x, y) }
	// A triple-click, or a double-click on a line number, selects the statement
	// there, as Ctrl+Enter does at the cursor. A single click on a line number
	// selects the line (the editor's own); one on the text only places the cursor.
	// Declined outside SQL rather than unset there: unset, a line number would
	// no longer select its line.
	p.editor.OnBlockClick = func(row, col int) bool {
		return p.lang == format.LangSQL && sqledit.SelectStatementAt(p.editor, row, col)
	}
	p.tabs = controls.NewTabGroupWithPages([]controls.TabPage{{HideFooter: true}}, func(int) {
		p.renderActiveTab()
	})
	p.tabs.Layout = controls.TabGroupLayout{FooterRows: 1, MinHeight: 2, Hidden: true}
	p.tabs.Navigation = controls.TabNavigation{ConsumeBoundary: true}
	p.tabs.ActiveSummary = false
	p.tabs.ContentFocusOnly = true
	p.tabs.SetSharedContent(results)
	results.OnSourceChanging = func() { p.tabs.CancelPageInput(p.tabs.ActiveIndex()) }
	p.completion = app.installCompletion(p.editor, func() (*db.ServerConn, string) { return p.conn, p.database })
	p.completion.path = p.sessionPath
	p.completion.off = func() bool { return p.lang != format.LangSQL }
	return p
}

// Title returns the panel's tab title: the file's base name once associated
// with one, otherwise the counter-based "Q1".
func (p *QueryPanel) Title() string {
	if p.filePath != "" {
		return filepath.Base(p.filePath)
	}
	return p.title
}

// FilePath returns the path this panel was last opened from or saved to, ""
// if never.
func (p *QueryPanel) FilePath() string { return p.filePath }

// markSaved records the editor's current text as the saved state. Every
// write of savedText goes through here, so the Dirty cache never answers for
// the old baseline. It ends the undo step being typed, so that Undo stops at
// the saved text (and the panel reads clean there).
func (p *QueryPanel) markSaved() {
	p.editor.BreakUndoRun()
	p.savedText = p.editor.Text()
	p.dirtyValid = false
}

// Text is the editor's text, for EmergencySave (recoverablePanel).
func (p *QueryPanel) Text() string { return p.editor.Text() }

// TextExt is the file extension of the text's language, for EmergencySave.
func (p *QueryPanel) TextExt() string { return p.lang.Ext() }

// Dirty reports whether the editor holds changes not yet saved to filePath,
// or any content at all for a panel never saved (layout.Dirty, the tab's
// "*"). Cached per document version: the tab bar asks every frame, and a
// recompute walks the document rather than building Text(). Text, not
// versions: undoing back to the saved text reads as clean.
func (p *QueryPanel) Dirty() bool {
	doc := p.editor.Document()
	if v := doc.Version(); !p.dirtyValid || v != p.dirtyVer {
		p.dirty = !docEquals(doc, p.savedText)
		p.dirtyVer, p.dirtyValid = v, true
	}
	return p.dirty
}

// docEquals reports whether doc's text is s (doc's lines joined by '\n', as
// Editor.Text builds it) without building that string.
func docEquals(doc *editor.Document, s string) bool {
	pos := 0
	for i := range doc.Len() {
		if i > 0 {
			if pos >= len(s) || s[pos] != '\n' {
				return false
			}
			pos++
		}
		for _, r := range doc.Line(i) {
			if !utf8.ValidRune(r) {
				r = utf8.RuneError // what string(line) writes for it
			}
			c, n := utf8.DecodeRuneInString(s[pos:])
			if n == 0 || c != r {
				return false
			}
			pos += n
		}
	}
	return pos == len(s)
}

// SetBounds positions the panel and lays out the editor, splitter and
// results.
func (p *QueryPanel) SetBounds(x, y, w, h int) { p.frame.SetBounds(x, y, w, h) }

// queryPanelBody is the panel below its connection bar: the editor and, once
// shown, the splitter and results.
type queryPanelBody struct{ p *QueryPanel }

func (b queryPanelBody) SetBounds(x, y, w, h int) {
	b.p.splitter.SetBounds(x, y, w, h)
	b.p.layoutChildren()
}

func (b queryPanelBody) Draw(s tcell.Screen)        { b.p.drawBody(s) }
func (b queryPanelBody) DrawOverlay(s tcell.Screen) { b.p.drawBodyOverlay(s) }

func (p *QueryPanel) layoutChildren() {
	if !p.resultsShown {
		r := p.splitter.Bounds()
		p.editor.SetBounds(r.X, r.Y, r.W, r.H)
		p.tabs.SetBounds(0, 0, 0, 0)
		return
	}
	top := p.splitter.FirstRect()
	bottom := p.splitter.SecondRect()
	p.editor.SetBounds(top.X, top.Y, top.W, top.H)
	p.tabs.SetBounds(bottom.X, bottom.Y, bottom.W, bottom.H)
}

// SetResultsMode changes how results show (Query > Results To …); the
// active tab re-renders at once, so Grid and Text apply to the result on
// screen. File applies from the next run.
func (p *QueryPanel) SetResultsMode(m ResultsMode) {
	p.resultsMode = m
	label := map[ResultsMode]string{
		ResultsModeGrid: "Results To Grid",
		ResultsModeText: "Results To Text",
		ResultsModeFile: "Results To File",
	}[m]
	p.bindResultTabs(p.tabs.ActiveIndex())
	p.app.setStatus(label + " selected for " + p.Title())
}

// showResultsPane lays out the results area below the editor; see
// resultsShown.
func (p *QueryPanel) showResultsPane() {
	if p.resultsShown {
		return
	}
	p.resultsShown = true
	p.layoutChildren()
}

// SetActive marks this panel as focused.
func (p *QueryPanel) SetActive(v bool) {
	p.active = v
	p.syncFocusVisuals()
}

// editorHasFocus and resultsHasFocus report whether that sub-region holds
// keyboard focus; both need the panel itself focused.
func (p *QueryPanel) editorHasFocus() bool  { return p.active && !p.resultsFocused }
func (p *QueryPanel) resultsHasFocus() bool { return p.active && p.resultsFocused }

// syncFocusVisuals applies editorHasFocus/resultsHasFocus to the editor's
// cursor and the active results page (the group focuses only that child),
// so at most one sub-region shows as focused.
func (p *QueryPanel) syncFocusVisuals() {
	p.editor.Focus(p.editorHasFocus())
	p.tabs.Focus(p.resultsHasFocus())
}

// setResultsFocused moves keyboard focus between the editor and results.
func (p *QueryPanel) setResultsFocused(v bool) {
	p.resultsFocused = v
	p.syncFocusVisuals()
}

// enterCtrlCycle selects the stop App's Ctrl+Tab cycle enters the panel at:
// the results in reverse when there are results to show, otherwise the
// editor (gossms 6047c02).
func (p *QueryPanel) enterCtrlCycle(reverse bool) {
	p.setResultsFocused(reverse && p.tabCount() > 0)
}

// stepCtrlCycle takes the cycle's inner step: results to editor in reverse,
// or editor to results forward when there are results. false, with the
// selection unchanged, means the cycle leaves the panel.
func (p *QueryPanel) stepCtrlCycle(reverse bool) bool {
	if reverse != p.resultsFocused || !reverse && p.tabCount() == 0 {
		return false
	}
	p.setResultsFocused(!reverse)
	return true
}

// activeResultSet returns the result set the active tab shows, or ok false
// when the active tab is Messages or the plan, or there is no result. The
// group's ActiveIndex is the only selection authority.
func (p *QueryPanel) activeResultSet() (query.ResultSet, bool) {
	index := p.tabs.ActiveIndex()
	if p.result == nil || index < 0 || index >= len(p.result.Sets) {
		return query.ResultSet{}, false
	}
	return p.result.Sets[index], true
}

// FocusedClipboardTarget implements core.ClipboardHost: Copy/Cut/Paste act
// on the editor, or on the results page showing (the group answers with
// its actual child) while the results hold focus. A results page's overlay
// (the grid's Show Value viewer) outranks the editor whichever half has
// focus, as it keeps its own selection while open.
func (p *QueryPanel) FocusedClipboardTarget() core.ClipboardTarget {
	if p.resultsShown && (p.resultsHasFocus() || p.tabs.OverlayActive()) {
		return p.tabs.FocusedClipboardTarget()
	}
	return p.editor
}

// selectStatementAtCursor is Ctrl+Enter and Query > Execute at Cursor: it selects
// the statement at the cursor. Other languages than SQL have none.
func (p *QueryPanel) selectStatementAtCursor() {
	if p.lang == format.LangSQL {
		sqledit.SelectStatementAtCursor(p.editor)
	}
}
