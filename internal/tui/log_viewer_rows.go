package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/gokit/textutil"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/format"
	"github.com/radix29/pgms/internal/maintenance"
	"github.com/radix29/pgms/internal/serverlog"
)

// log_viewer_rows.go is what the read's rows become on screen: grid columns,
// the client-side filter, the summary line, and shared text helpers. The read
// is in log_viewer_load.go.

// logTimeLayout is how an entry's time is shown in the grid and an export:
// as the log writes it, in log_timezone, to the millisecond; the details
// pane adds the zone (logTimeZoneLayout), which the default cell width
// would cut.
const (
	logTimeLayout     = "2006-01-02 15:04:05.000"
	logTimeZoneLayout = logTimeLayout + " MST"
)

// logColumn is one grid column: its header in the grid (the sort marker on
// Time) and in an export, and its cell.
type logColumn struct {
	header, export string
	cell           func(logRow) string
	// optional columns are left out when no entry read has a value: the
	// stderr format has a process, role or database only as far as
	// log_line_prefix writes it.
	optional bool
}

var (
	logColTime     = logColumn{header: "Time ▼", export: "Time", cell: func(r logRow) string { return formatLogTime(r.entry.Time, logTimeLayout) }}
	logColSeverity = logColumn{header: "Severity", export: "Severity", cell: func(r logRow) string { return r.entry.Severity }}
	logColPID      = logColumn{header: "PID", export: "PID", optional: true, cell: func(r logRow) string { return logInt(r.entry.PID) }}
	logColUser     = logColumn{header: "User", export: "User", optional: true, cell: func(r logRow) string { return r.entry.User }}
	logColDatabase = logColumn{header: "Database", export: "Database", optional: true, cell: func(r logRow) string { return r.entry.Database }}
	// Statement is the statement an entry was logged for (csvlog's query,
	// jsonlog's statement), flattened onto one line; Show Value opens it
	// whole (showValue).
	logColStatement = logColumn{header: "Statement", export: "Statement", optional: true, cell: func(r logRow) string { return flattenLogText(r.entry.Statement) }}
	// Internal query is the query run inside the server (a function's, an
	// extension's) that the entry is about — csvlog's internal_query,
	// jsonlog's internal_query, stderr's QUERY line — flattened like
	// Statement and opened whole the same way.
	logColInternalQuery = logColumn{header: "Internal query", export: "Internal query", optional: true, cell: func(r logRow) string { return flattenLogText(r.entry.InternalQuery) }}
	logColMessage       = logColumn{header: "Message", export: "Message", cell: func(r logRow) string { return flattenLogText(r.entry.Message) }}
	logColFile          = logColumn{header: "File", export: "File", cell: func(r logRow) string { return r.file }}
)

// logGridColumns are the headers of an empty grid.
var logGridColumns = []string{logColTime.header, logColSeverity.header, logColMessage.header}

// columns are the grid's columns for what was read: the File column only
// while more than one file is merged (Severity says nothing of which file a
// row came from), the optional ones only when some entry has a value.
// Message is last, taking whatever width is left, unless a Statement or
// Internal query column follows it: those last, so they rather than Message
// are what a narrow panel squeezes (Message keeps the cell cap; the details
// pane has it whole).
func (lv *LogViewer) columns() []logColumn {
	cols := []logColumn{logColTime}
	if lv.multiFile() {
		cols = append(cols, logColFile)
	}
	for _, c := range []logColumn{logColSeverity, logColPID, logColUser, logColDatabase, logColMessage, logColStatement, logColInternalQuery} {
		if !c.optional || slices.ContainsFunc(lv.entries, func(r logRow) bool { return c.cell(r) != "" }) {
			cols = append(cols, c)
		}
	}
	return cols
}

func logHeaders(cols []logColumn, export bool) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = c.header
		if export {
			out[i] = c.export
		}
	}
	return out
}

func logCells(cols []logColumn, r logRow) []string {
	return slicex.Map(cols, func(c logColumn) string { return c.cell(r) })
}

// applyFilter rebuilds shown from entries and hands it to the grid, the
// cursor back on the first row: the filter changed what the rows are.
func (lv *LogViewer) applyFilter() {
	lv.filterShown()
	cols := lv.columns()
	lv.Grid.SetData(logHeaders(cols, false), lv.gridRows(cols))
	lv.Details.Scroll = 0
	lv.setStatus(lv.summary())
}

// refreshShown is applyFilter for rows a follow step added: the cursor stays
// on the entry it was on, unless it was on the newest (row 0), where it stays
// to show what arrives. keep false (a truncated file dropped rows) puts it
// back on the newest.
func (lv *LogViewer) refreshShown(keep bool) {
	var was *pgmo.LogEntry
	if r, ok := lv.selectedLogRow(); ok && lv.Grid.SelectedRow() > 0 && keep {
		was = r.entry
	}
	lv.filterShown()
	cols := lv.columns()
	redrawGrid(lv.Grid, logHeaders(cols, false), lv.gridRows(cols))
	row := 0
	if was != nil {
		row = max(slices.IndexFunc(lv.shown, func(r logRow) bool { return r.entry == was }), 0)
	}
	if row != lv.Grid.SelectedRow() || row == 0 {
		lv.Details.Scroll = 0
	}
	lv.Grid.SetSelectedRow(row)
	lv.setStatus(lv.summary())
}

// filterShown narrows entries to shown: a case-insensitive substring over
// the severity, SQLSTATE, the messages, statement, role, database,
// application and process. Empty shows everything.
func (lv *LogViewer) filterShown() {
	lv.Details.Invalidate()
	needle := strings.ToLower(strings.TrimSpace(lv.filter.Value()))
	lv.shown = lv.shown[:0]
	for _, r := range lv.entries {
		if needle == "" || logEntryMatches(r.entry, needle) {
			lv.shown = append(lv.shown, r)
		}
	}
}

func (lv *LogViewer) gridRows(cols []logColumn) [][]string {
	return slicex.Map(lv.shown, func(r logRow) []string { return logCells(cols, r) })
}

// summary is the status line under the grid: how much is shown, of which
// file(s), and whether Follow is on.
func (lv *LogViewer) summary() string {
	var s string
	switch {
	case len(lv.entries) == 0:
		s = fmt.Sprintf("%s — no entries", lv.scopeLabel())
	case len(lv.shown) == len(lv.entries):
		s = fmt.Sprintf("%s — %d entries", lv.scopeLabel(), len(lv.entries))
	default:
		s = fmt.Sprintf("%s — %d of %d entries match the filter", lv.scopeLabel(), len(lv.shown), len(lv.entries))
	}
	return s + lv.droppedSuffix() + lv.clipSuffix() + lv.readErrSuffix() + lv.followSuffix()
}

// droppedSuffix says how many of the oldest entries Follow let go, or "".
func (lv *LogViewer) droppedSuffix() string {
	if lv.dropped == 0 {
		return ""
	}
	return fmt.Sprintf(" — the oldest %d dropped (Refresh reads them again)", lv.dropped)
}

// clipSuffix says a file was read from past its start, or "".
func (lv *LogViewer) clipSuffix() string {
	if len(lv.clips) == 0 {
		return ""
	}
	c := lv.clips[0]
	return fmt.Sprintf(" — %s: the last %s of %s", c.file, maintenance.Size(serverlog.ReadLimit), maintenance.Size(c.size))
}

// readErrSuffix says how much of the selection the grid shows, or "" when
// every file was read.
func (lv *LogViewer) readErrSuffix() string {
	if len(lv.readErrs) == 0 {
		return ""
	}
	first := lv.readErrs[0]
	return fmt.Sprintf(" — %d of %d files read (%s: %v)",
		len(lv.sel)-len(lv.readErrs), len(lv.sel), first.file, displayError(first.err))
}

// followSuffix says Follow is on.
func (lv *LogViewer) followSuffix() string {
	if !lv.follow {
		return ""
	}
	return fmt.Sprintf(" — following (every %d s)", int(logFollowInterval/time.Second))
}

// setStatus writes the panel's one-line state into the grid's status bar,
// beside the rows it describes.
func (lv *LogViewer) setStatus(s string) { lv.Grid.SetStatus(s) }

// logEntryMatches reports whether needle (already lowercased) appears in one
// of the entry's texts.
func logEntryMatches(e *pgmo.LogEntry, needle string) bool {
	for _, s := range []string{e.Severity, e.SQLState, e.Message, e.Detail, e.Hint, e.Context,
		e.Statement, e.InternalQuery, e.User, e.Database, e.Application, e.BackendType, logInt(e.PID)} {
		if strings.Contains(strings.ToLower(s), needle) {
			return true
		}
	}
	return false
}

// flattenLogText makes one grid line out of a log text: a message can carry
// newlines and tabs, and a grid cell is one row tall. The details pane shows
// the text as written.
func flattenLogText(s string) string {
	if !strings.ContainsAny(s, textutil.Breaks) {
		return s
	}
	return textutil.Collapse(s)
}

// sortLogRowsDesc orders merged rows newest first. The sort is stable and the
// input is in selection order, file by file and in file order, so a time
// shared across files breaks by file then position, the same every time.
func sortLogRowsDesc(rows []logRow) []logRow {
	slices.SortStableFunc(rows, func(a, b logRow) int {
		return b.at.Compare(a.at)
	})
	return rows
}

// splitLogLines breaks a text into the lines the log wrote, which the details
// pane wraps one by one rather than reflowing a paragraph.
func splitLogLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Split(s, "\n")
}

// selectedLogRow is the row the grid's cursor is on, and whether there is one.
func (lv *LogViewer) selectedLogRow() (logRow, bool) {
	row := lv.Grid.SelectedRow()
	if row < 0 || row >= len(lv.shown) {
		return logRow{}, false
	}
	return lv.shown[row], true
}

// formatLogTime renders an entry's time in layout; "" for a line without
// one.
func formatLogTime(t time.Time, layout string) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(layout)
}

// logInt renders a number a log field holds, "" for none.
func logInt[T int | int64](n T) string {
	if n == 0 {
		return ""
	}
	return strconv.FormatInt(int64(n), 10)
}

// showValue is the grid's Show Value: the Statement and Internal query
// columns open the selected entry's text as logged — not the flattened
// cell — in a new SQL query window connected to nothing, there to read or
// rework rather than run against this server by accident (the Activity
// Monitor's query column). Every other cell is left to the grid's popup.
func (lv *LogViewer) showValue(_ int, column, _ string) bool {
	r, ok := lv.selectedLogRow()
	if !ok {
		return false
	}
	var sql string
	switch column {
	case logColStatement.header:
		sql = r.entry.Statement
	case logColInternalQuery.header:
		sql = r.entry.InternalQuery
	}
	if strings.TrimSpace(sql) == "" {
		return false
	}
	return lv.app.openValuePanel(column, format.LangSQL, sql)
}
