package tui

import (
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/serverlog"
	"github.com/radix29/tuikit/containers"
	"github.com/radix29/tuikit/layout"
	"github.com/radix29/tuikit/widgets"
)

// log_viewer.go is the Server Log viewer: gossms's Log File Viewer
// (log_viewer*.go at 1613e24866d7) ported over pgmo's server log (P6.4) —
// one panel per connection showing one file of the log directory, or several
// merged into one time-sorted grid, and following the current file as the
// collector writes it. Its shell is tuikit's GridDetailView (viewer_panel.go).
// This file holds state and construction; see log_viewer_toolbar.go, _load.go
// (the read, follow and rotate), _rows.go (grid rows), _files.go (file
// selection and export), _draw.go and _input.go.
//
// gossms's families (SQL Server, Agent, Database Mail) are the log's file
// formats here: the collector writes the same entries once per format in
// log_destination, so a format is chosen and its files listed, and files of
// two formats are never merged (every entry would appear twice). Its Search
// dialog has no counterpart: xp_readerrorlog searched server-side, while
// pg_read_binary_file returns bytes, so the file is read and the Filter
// field narrows it (docs/decisions.md § Server Log viewer).

// logReadTimeout bounds one listing or one file's read.
const logReadTimeout = 60 * time.Second

// logFollowInterval is how often Follow reads what the collector wrote
// since.
const logFollowInterval = 2 * time.Second

// logFollowKeep is how many entries Follow lets the grid grow to before it
// drops the oldest: hours on a busy server would otherwise take memory without
// bound. A read of more keeps them all, and Follow keeps that many.
const logFollowKeep = 100_000

// logFilterLabel and logFilterWidth size the toolbar's filter field, the only
// editable control on the row: it takes whatever the selectors and buttons
// leave, down to this floor.
const (
	logFilterLabel = "Filter:"
	logFilterWidth = 24
)

// logFormats are the file formats the panel offers, in the order its Format
// selector lists them. The first read picks pgmo's ServerLog.PreferredFormat:
// csvlog and jsonlog carry every field of an entry, stderr only what
// log_line_prefix writes.
var logFormats = []pgmo.LogFormat{pgmo.LogStderr, pgmo.LogCSV, pgmo.LogJSON}

// logRow is one entry together with the file it was read from, which a
// merged grid has to name (File column, details pane). at is what it sorts
// by: the entry's time, or for a line the server did not format (a child
// process's output, no prefix) the time of the entry before it in its file,
// so it stays where it was written.
type logRow struct {
	entry *pgmo.LogEntry
	file  string
	at    time.Time
}

// logFileError is one selected file that could not be read. A merged read
// reports these beside what did come back.
type logFileError struct {
	file string
	err  error
}

// logClip is a file read from past its start: its last serverlog.ReadLimit bytes
// of size.
type logClip struct {
	file string
	size int64
}

// logTail is where Follow continues a file.
type logTail struct {
	file *pgmo.LogFile
	tail *serverlog.Tail
	last time.Time // the last row's at, for a following unformatted line
}

// LogViewer is the Server Log panel: a grid of one or more log files'
// entries over a details pane showing the selected entry in full.
//
// Reads run on the Object Explorer connection's pool, each a one-shot query
// bounded by logReadTimeout, as gossms's on its host connection.
type LogViewer struct {
	*containers.GridDetailView

	app  *App
	conn *db.ServerConn

	// format is the file format the selectors address: the one whose files
	// the file selector lists. formatSet reports it chosen — by the user or
	// by the first read (ServerLog.PreferredFormat).
	format    pgmo.LogFormat
	formatSet bool

	// sel is the set of files on screen by name, all of format, newest
	// first; empty means the current file of format, which the next read
	// resolves.
	sel []string

	// filesChecklist is the Select Files... menu: its ticks are a draft, read as
	// a set (showLogFileChecklist).
	filesChecklist containers.ChecklistSelector[string]

	// readErrs are the selected files the last read could not fetch; clips
	// the ones read from past their start.
	readErrs []logFileError
	clips    []logClip

	// info is how the server logs and what the role may do, from the last
	// read; files the log directory's listing (every format), newest first.
	info  *pgmo.ServerLog
	files []*pgmo.LogFile

	// entries is everything read, merged and sorted newest first; shown is
	// the filtered subset the grid is built from.
	entries []logRow
	shown   []logRow

	// keep is how many entries Follow keeps (logFollowKeep, or what the last
	// read brought when more); dropped how many it has let go since that read.
	keep, dropped int

	// follow reads what the collector writes to the current file every
	// logFollowInterval; tail is where (nil while the selection is not the
	// single current file). followGen stops a superseded tick chain.
	follow    bool
	tail      *logTail
	followGen int
	closed    bool

	filter *widgets.InputField

	// read guards the in-flight read or follow step: a superseded result
	// applies only if still the most recent, and Close cancels it.
	read latest
	busy bool

	// held is a mouse button down on the panel; deferred is a follow step that
	// landed during that gesture or under the grid's popup (receiveFollow).
	held     bool
	deferred *logFollow
}

// NewLogViewer creates the panel for one server connection, pointed at the
// current file of the preferred format. Nothing is read until Load runs.
func NewLogViewer(app *App, sc *db.ServerConn) *LogViewer {
	lv := new(LogViewer{
		GridDetailView: newViewerPanel(app, "─── Selected entry ─── "+layout.ResizeHint, 0.6),
		app:            app,
		conn:           sc,
		filter:         widgets.NewInputField(logFilterLabel, logFilterWidth, false),
	})
	lv.Field = lv.filter
	// Unlike gossms's, the filter keeps its room: a file name fills the File
	// selector, and the buttons going behind More costs less than the filter
	// going altogether.
	lv.ReserveField = true
	lv.ToolsDisabled = func() bool { return !lv.toolsEnabled() }
	lv.OnFieldMenu = func(field *widgets.InputField, x, y int) {
		lv.app.showClipboardMenu(field, x, y)
		lv.app.contextMenu.MarkContext()
	}
	lv.Details.Empty = "No entry selected"
	lv.Details.Key = func() any {
		if row, ok := lv.selectedLogRow(); ok {
			return row.entry
		}
		return nil
	}
	lv.Details.Lines = func(width int) []string {
		row, _ := lv.selectedLogRow()
		return lv.detailLines(row, width)
	}
	// The last column (Message, or Statement / Internal query when shown)
	// takes whatever the others leave.
	lv.Grid.SetFillLastColumn(true)
	lv.Grid.OnShowValue = lv.showValue
	lv.buildTools()
	return lv
}

// Title returns the panel's tab title (Panel interface).
func (lv *LogViewer) Title() string { return "Server Log — " + lv.conn.Address() }

// SetActive marks this panel focused (Activatable interface). Losing the focus
// ends the gesture, whose release may go elsewhere.
func (lv *LogViewer) SetActive(v bool) {
	lv.Focus(v)
	if !v {
		lv.held = false
		lv.flushFollow()
	}
}

// Close cancels any in-flight read, rejects its queued result and stops
// Follow. Called from App.closePanelAt; the connection belongs to App.
func (lv *LogViewer) Close() {
	lv.closed = true
	lv.followGen++
	lv.deferred = nil
	lv.CancelMouseDrag()
	lv.read.Abandon()
}
