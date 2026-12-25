package tui

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/format"
	"github.com/radix29/tuikit/core"
)

// fakeLog is a server log directory behind pgmotest: files by path, newest
// first, the current file per format, and the role's privileges. A test
// appends to, truncates or rotates a file between reads.
type fakeLog struct {
	mu        sync.Mutex
	files     map[string][]byte
	order     []string // paths, newest first
	current   map[pgmo.LogFormat]string
	canList   bool
	canName   bool
	canRotate bool
}

const fakeLogPrefix = "%m [%p] %q%u@%d "

func newFakeLog() *fakeLog {
	return &fakeLog{files: map[string][]byte{}, current: map[pgmo.LogFormat]string{}, canList: true, canName: true}
}

// add puts a file at the front of the listing, current in its format if cur.
func (l *fakeLog) add(path, text string, cur bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.files[path] = []byte(text)
	l.order = append([]string{path}, l.order...)
	if cur {
		l.current[pgmo.LogFormatOf(path)] = path
	}
}

func (l *fakeLog) set(path, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.files[path] = []byte(text)
}

func (l *fakeLog) appendTo(path, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.files[path] = append(l.files[path], text...)
}

// install answers pgmo's server log reads on f.
func (l *fakeLog) install(f *pgmotest.Fake) {
	b := uint32(pgtype.BoolOID)
	tx := uint32(pgtype.TextOID)
	f.On("pg_catalog.pg_rotate_logfile()', 'EXECUTE'", func(pgmotest.Query) pgmotest.Result {
		l.mu.Lock()
		defer l.mu.Unlock()
		return pgmotest.Result{Types: []uint32{b, tx, tx, tx, b, tx, tx, tx, b, b, b, b},
			Rows: [][]any{{true, "stderr,csvlog", "log", "postgresql-%H.log", false, fakeLogPrefix, "UTC", "C",
				l.canList, l.canName, true, l.canRotate}}}
	})
	f.On("SELECT ARRAY[", func(pgmotest.Query) pgmotest.Result {
		l.mu.Lock()
		defer l.mu.Unlock()
		return pgmotest.Result{Types: []uint32{pgtype.TextArrayOID},
			Rows: [][]any{{[]string{l.current[pgmo.LogStderr], l.current[pgmo.LogCSV], l.current[pgmo.LogJSON]}}}}
	})
	f.On("FROM pg_catalog.pg_ls_logdir()", func(pgmotest.Query) pgmotest.Result {
		l.mu.Lock()
		defer l.mu.Unlock()
		r := pgmotest.Result{Types: []uint32{tx, tx, pgtype.Int8OID, pgtype.TimestamptzOID, b}}
		t0 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
		for i, p := range l.order {
			cur := slices.Contains(slices.Collect(maps.Values(l.current)), p)
			r.Rows = append(r.Rows, []any{p[len("log/"):], p, int64(len(l.files[p])), t0.Add(-time.Duration(i) * time.Hour), cur})
		}
		return r
	})
	f.On("has_function_privilege", func(pgmotest.Query) pgmotest.Result {
		l.mu.Lock()
		defer l.mu.Unlock()
		return pgmotest.Result{Types: []uint32{b}, Rows: [][]any{{l.canName}}}
	})
	f.On("pg_read_binary_file($1", func(q pgmotest.Query) pgmotest.Result {
		l.mu.Lock()
		defer l.mu.Unlock()
		types := []uint32{pgtype.Int8OID, pgtype.Int8OID, pgtype.ByteaOID}
		data, ok := l.files[q.Arg(0).(string)]
		if !ok {
			return pgmotest.Result{Types: types, Rows: [][]any{{nil, int64(0), []byte{}}}}
		}
		size, off, n := int64(len(data)), q.Arg(1).(int64), q.Arg(2).(int64)
		if off < 0 {
			off = max(size+off, 0)
		}
		end := min(off+n, size)
		chunk := []byte{}
		if off < end {
			chunk = slices.Clone(data[off:end])
		}
		return pgmotest.Result{Types: types, Rows: [][]any{{size, off, chunk}}}
	})
}

// logLine is one stderr-format line of process pid at second sec.
func logLine(sec, pid int, label, text string) string {
	ts := time.Date(2026, 12, 11, 9, 0, sec, 0, time.UTC).Format("2006-01-02 15:04:05.000 MST")
	return ts + " [" + itoa(pid) + "] radu@app " + label + ":  " + text + "\n"
}

func itoa(n int) string { return logInt(n) }

// hostedLogViewer is a viewer on l, hosted and laid out, its first read
// landed.
func hostedLogViewer(t *testing.T, l *fakeLog) *LogViewer {
	t.Helper()
	f := pgmotest.New(t)
	l.install(f)
	a := newTestApp()
	lv := NewLogViewer(a, &db.ServerConn{Server: f.Server()})
	a.panels.AddPanel(lv)
	lv.SetBounds(0, 0, 160, 40)
	lv.Load()
	drainUntil(t, a, func() bool { return !lv.busy }, "the read")
	return lv
}

func gridText(lv *LogViewer) string {
	c := core.NewBuffer(160, 40)
	lv.Draw(c)
	return strings.Join(c.Rows(), "\n")
}

// The first read shows the current file of the format the collector writes
// (csvlog preferred, stderr here as no csvlog file is current), newest
// first, a continuation line folded into its entry, the details in full.
func TestLogViewerReadsTheCurrentFile(t *testing.T) {
	l := newFakeLog()
	l.add("log/old.log", logLine(0, 1, "LOG", "an older file"), false)
	l.add("log/cur.log", logLine(1, 10, "LOG", "database system is ready")+
		logLine(2, 11, "ERROR", `relation "x" does not exist at character 15`)+
		logLine(2, 11, "STATEMENT", "select * from x")+
		"some child process output\n", true)
	lv := hostedLogViewer(t, l)
	if lv.format != pgmo.LogStderr || !slices.Equal(lv.sel, []string{"cur.log"}) {
		t.Fatalf("format %v, sel %v; status %q", lv.format, lv.sel, lv.Grid.Status())
	}
	if len(lv.entries) != 3 {
		t.Fatalf("%d entries: %+v", len(lv.entries), lv.entries)
	}
	// The unformatted line has no time; it sorts with the entry before it.
	if got := []string{lv.shown[0].entry.Message, lv.shown[1].entry.Message, lv.shown[2].entry.Message}; got[0] != `relation "x" does not exist at character 15` ||
		got[1] != "some child process output" || got[2] != "database system is ready" {
		t.Errorf("order %q", got)
	}
	if h := logHeaders(lv.columns(), false); !slices.Equal(h, []string{"Time ▼", "Severity", "PID", "User", "Database", "Message", "Statement"}) {
		t.Errorf("columns %q", h)
	}
	if s := lv.Grid.Status(); s != "stderr log cur.log — 3 entries" {
		t.Errorf("status %q", s)
	}
	d := strings.Join(lv.detailLines(lv.shown[0], 80), "\n")
	for _, want := range []string{"Severity  ERROR", "Process   11", "Session   radu@app", "File      cur.log", "Statement\n  select * from x"} {
		if !strings.Contains(d, want) {
			t.Errorf("details lack %q:\n%s", want, d)
		}
	}
	if !strings.Contains(gridText(lv), "Format: stderr ▾") || !strings.Contains(gridText(lv), "File: cur.log ▾") {
		t.Errorf("toolbar:\n%s", gridText(lv))
	}
	if formats := lv.offeredFormats(); !slices.Equal(formats, []pgmo.LogFormat{pgmo.LogStderr}) {
		t.Errorf("formats %v", formats)
	}
}

// Merging two files adds the File column and sorts across them; the filter
// matches a statement and a role as well as a message.
func TestLogViewerMergesAndFilters(t *testing.T) {
	l := newFakeLog()
	l.add("log/a.log", logLine(0, 1, "LOG", "first file"), false)
	l.add("log/b.log", logLine(5, 2, "ERROR", "boom")+logLine(5, 2, "STATEMENT", "select boom()"), true)
	lv := hostedLogViewer(t, l)
	lv.ShowFiles([]string{"a.log", "b.log"})
	drainUntil(t, lv.app, func() bool { return !lv.busy }, "the merged read")
	if !slices.Equal(lv.sel, []string{"b.log", "a.log"}) || len(lv.entries) != 2 {
		t.Fatalf("sel %v, %d entries", lv.sel, len(lv.entries))
	}
	if h := logHeaders(lv.columns(), false); h[1] != "File" {
		t.Errorf("columns %q", h)
	}
	lv.filter.SetValue("BOOM()")
	lv.applyFilter()
	if len(lv.shown) != 1 || lv.shown[0].file != "b.log" {
		t.Errorf("filter on the statement: %+v", lv.shown)
	}
	if !strings.Contains(lv.Grid.Status(), "1 of 2 entries match the filter") {
		t.Errorf("status %q", lv.Grid.Status())
	}
	if x := lv.exportText(); !strings.HasPrefix(x, "Time\tFile\tSeverity\tPID\tUser\tDatabase\tMessage\tStatement\n") || !strings.Contains(x, "\tb.log\tERROR\t2\tradu\tapp\tboom\tselect boom()\n") {
		t.Errorf("export %q", x)
	}
}

// Follow reads what was appended: the newest stays under a cursor on the
// newest, and a cursor elsewhere stays on its entry.
func TestLogViewerFollowAppends(t *testing.T) {
	l := newFakeLog()
	l.add("log/cur.log", logLine(0, 1, "LOG", "one")+logLine(1, 1, "LOG", "two"), true)
	lv := hostedLogViewer(t, l)
	if lv.tail == nil {
		t.Fatal("no tail on the current file")
	}
	l.appendTo("log/cur.log", logLine(2, 1, "LOG", "three"))
	lv.setFollow(true)
	drainUntil(t, lv.app, func() bool { return lv.tail != nil && len(lv.entries) == 3 }, "the follow step")
	if lv.Grid.SelectedRow() != 0 || lv.shown[0].entry.Message != "three" {
		t.Errorf("cursor %d on %q", lv.Grid.SelectedRow(), lv.shown[0].entry.Message)
	}
	if !strings.Contains(lv.Grid.Status(), "following") || !strings.Contains(gridText(lv), "Follow: On") {
		t.Errorf("status %q", lv.Grid.Status())
	}
	lv.Grid.SetSelectedRow(1) // "two"
	l.appendTo("log/cur.log", logLine(3, 1, "LOG", "four"))
	lv.followStep()
	drainUntil(t, lv.app, func() bool { return lv.tail != nil && len(lv.entries) == 4 }, "the second step")
	if r, _ := lv.selectedLogRow(); r.entry.Message != "two" {
		t.Errorf("cursor moved to %q", r.entry.Message)
	}
	lv.setFollow(false)
	if lv.follow || strings.Contains(lv.Grid.Status(), "following") {
		t.Errorf("Follow still on: %q", lv.Grid.Status())
	}
}

// Follow drops the oldest entries past what it keeps, and says so; a read
// starts over.
func TestLogViewerFollowDropsTheOldest(t *testing.T) {
	l := newFakeLog()
	l.add("log/cur.log", logLine(0, 1, "LOG", "one")+logLine(1, 1, "LOG", "two"), true)
	lv := hostedLogViewer(t, l)
	if lv.keep != logFollowKeep {
		t.Fatalf("keep %d", lv.keep)
	}
	lv.keep = 3
	l.appendTo("log/cur.log", logLine(2, 1, "LOG", "three")+logLine(3, 1, "LOG", "four"))
	lv.setFollow(true)
	drainUntil(t, lv.app, func() bool { return lv.tail != nil && len(lv.entries) > 2 }, "the follow step")
	if len(lv.entries) != 3 || lv.entries[0].entry.Message != "four" || lv.entries[2].entry.Message != "two" ||
		!strings.Contains(lv.Grid.Status(), "oldest 1 dropped") {
		t.Errorf("%d entries, status %q", len(lv.entries), lv.Grid.Status())
	}
	lv.Refresh()
	drainUntil(t, lv.app, func() bool { return !lv.busy }, "the refresh")
	if len(lv.entries) != 4 || strings.Contains(lv.Grid.Status(), "dropped") {
		t.Errorf("after Refresh: %d entries, status %q", len(lv.entries), lv.Grid.Status())
	}
}

// Follow stopping itself after a frame leaves "Follow: On" painted until the
// next one: a press on it does nothing, rather than starting Follow again.
func TestLogViewerStaleFollowPress(t *testing.T) {
	l := newFakeLog()
	l.add("log/a.log", logLine(0, 1, "LOG", "x"), true)
	lv := hostedLogViewer(t, l)
	press := func() {
		r := lv.Tools.Cells[logToolFollow].Rect
		lv.HandleMouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.Button1, 0))
		lv.HandleMouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.ButtonNone, 0))
	}
	lv.follow = true
	gridText(lv)
	lv.stopFollow()
	press()
	if lv.follow {
		t.Error("a press on the stale Follow: On started it again")
	}
	gridText(lv)
	press()
	if !lv.follow {
		t.Error("a press on Follow: Off as drawn did not start it")
	}
	drainUntil(t, lv.app, func() bool { return lv.tail != nil }, "the follow step")
}

// A rotation while following finishes the old file and follows the new
// one, both on screen; a truncated file is read again from its start.
func TestLogViewerFollowRotatesAndTruncates(t *testing.T) {
	l := newFakeLog()
	l.add("log/a.log", logLine(0, 1, "LOG", "in a"), true)
	lv := hostedLogViewer(t, l)
	lv.follow = true
	l.appendTo("log/a.log", logLine(1, 1, "LOG", "last in a"))
	l.add("log/b.log", logLine(2, 1, "LOG", "in b"), true)
	lv.followStep()
	drainUntil(t, lv.app, func() bool { return lv.tail != nil && len(lv.entries) == 3 }, "the rotation step")
	if !slices.Equal(lv.sel, []string{"b.log", "a.log"}) || lv.tail.file.Name != "b.log" || lv.shown[0].entry.Message != "in b" {
		t.Fatalf("sel %v, tail %v, newest %q", lv.sel, lv.tail.file.Name, lv.shown[0].entry.Message)
	}
	// Re-reading the two keeps following the newer, the current one.
	lv.Refresh()
	drainUntil(t, lv.app, func() bool { return !lv.busy }, "the refresh")
	if !lv.follow || lv.tail == nil || lv.tail.file.Name != "b.log" || !strings.Contains(lv.Grid.Status(), "following") {
		t.Fatalf("refresh of the merged pair: follow %v, tail %v, status %q", lv.follow, lv.tail, lv.Grid.Status())
	}
	l.set("log/b.log", logLine(3, 1, "LOG", "b2"))
	lv.followStep()
	drainUntil(t, lv.app, func() bool {
		return lv.tail != nil && slices.ContainsFunc(lv.entries, func(r logRow) bool { return r.entry.Message == "b2" })
	}, "the truncation step")
	if slices.ContainsFunc(lv.entries, func(r logRow) bool { return r.entry.Message == "in b" }) || len(lv.entries) != 3 {
		t.Errorf("entries after truncation: %d", len(lv.entries))
	}
}

// Picking an older file stops Follow: it reads what is being written.
func TestLogViewerOlderFileStopsFollow(t *testing.T) {
	l := newFakeLog()
	l.add("log/a.log", logLine(0, 1, "LOG", "in a"), false)
	l.add("log/b.log", logLine(1, 1, "LOG", "in b"), true)
	lv := hostedLogViewer(t, l)
	lv.follow = true
	lv.ShowFiles([]string{"a.log"})
	drainUntil(t, lv.app, func() bool { return !lv.busy }, "the read")
	if lv.follow || lv.tail != nil {
		t.Errorf("follow %v, tail %v", lv.follow, lv.tail)
	}
}

// A role that may neither list nor name the files is told what it needs
// before anything is read; Rotate follows ServerLog.CanRotate.
func TestLogViewerSaysWhatTheRoleNeeds(t *testing.T) {
	l := newFakeLog()
	l.add("log/a.log", logLine(0, 1, "LOG", "x"), true)
	l.canList, l.canName = false, false
	lv := hostedLogViewer(t, l)
	if g := gridText(lv); !strings.Contains(g, "pg_monitor") {
		t.Errorf("grid:\n%s", g)
	}
	if !lv.toolDisabled(logToolRotate) || !strings.Contains(lv.toolReason(logToolRotate), "pg_rotate_logfile") {
		t.Error("Rotate live for a role that may not")
	}

	// pg_monitor on 16: may name the current files, not list the directory.
	l.canName = true
	l.canRotate = true
	lv.Refresh()
	drainUntil(t, lv.app, func() bool { return !lv.busy }, "the second read")
	if len(lv.entries) != 1 || len(lv.files) != 1 || lv.toolDisabled(logToolRotate) {
		t.Errorf("entries %d, files %d, status %q", len(lv.entries), len(lv.files), lv.Grid.Status())
	}
}

// The toolbar's constants name their cells, F toggles Follow when the grid
// declines the key, and Tab walks grid -> filter -> out.
func TestLogViewerKeys(t *testing.T) {
	l := newFakeLog()
	l.add("log/a.log", logLine(0, 1, "LOG", "x"), true)
	lv := hostedLogViewer(t, l)
	for i, want := range map[int]string{logToolFormat: "Format:", logToolFile: "File:", logToolRefresh: "Refresh",
		logToolFollow: "Follow:", logToolRotate: "Rotate...", logToolExport: "Export..."} {
		if !strings.HasPrefix(lv.Tools.Cells[i].Label, want) {
			t.Errorf("cell %d is %q, want %q", i, lv.Tools.Cells[i].Label, want)
		}
	}
	lv.HandleKey(tcell.NewEventKey(tcell.KeyRune, "f", 0))
	if !lv.follow {
		t.Error("F did not turn Follow on")
	}
	drainUntil(t, lv.app, func() bool { return lv.tail != nil }, "the follow step")
	lv.HandleKey(tcell.NewEventKey(tcell.KeyRune, "F", 0))
	if lv.follow {
		t.Error("F did not turn Follow off")
	}
	if !lv.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", 0)) || !lv.FieldFocused() {
		t.Error("Tab did not focus the filter")
	}
	if lv.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", 0)) || lv.FieldFocused() {
		t.Error("Tab did not leave the panel")
	}
}

// An entry without a time sorts with the one before it in its file; ties
// keep file order.
func TestSortLogRowsDescKeepsUntimedLines(t *testing.T) {
	tl := &logTail{file: &pgmo.LogFile{Name: "f"}}
	t0 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	rows := tl.rows([]*pgmo.LogEntry{
		{Time: t0, Message: "a"}, {Message: "untimed"}, {Time: t0.Add(time.Second), Message: "b"},
	})
	got := sortLogRowsDesc(rows)
	if got[0].entry.Message != "b" || got[1].entry.Message != "a" || got[2].entry.Message != "untimed" {
		t.Errorf("order %q %q %q", got[0].entry.Message, got[1].entry.Message, got[2].entry.Message)
	}
}

// Every toolbar cell is drawn or in the More menu at any width (gossms's
// TestNoLogViewerToolbarButtonIsUnreachableAtAnyWidth), and the filter field
// keeps its room while the row is twice its width, a long file name sending
// the buttons behind More first.
func TestLogViewerToolbarAtAnyWidth(t *testing.T) {
	sawOverflow := false
	for w := 20; w <= 200; w++ {
		lv := NewLogViewer(newTestApp(), &db.ServerConn{})
		lv.format, lv.formatSet = pgmo.LogCSV, true
		lv.sel = []string{"postgresql-2026-12-11_085849.csv"}
		lv.SetBounds(0, 0, w, 40)
		lv.refreshToolLabels()
		lv.LayoutTools()
		inMenu := map[int]bool{}
		for _, i := range lv.Tools.Hidden {
			inMenu[i] = true
		}
		for i, c := range lv.Tools.Cells {
			if c.Rect.IsZero() != inMenu[i] {
				t.Fatalf("width %d: cell %d (%q) is neither drawn nor in the More menu", w, i, c.Label)
			}
		}
		if len(lv.Tools.Hidden) > 0 {
			sawOverflow = true
			if lv.Tools.More.Rect.IsZero() && w > 12 {
				t.Fatalf("width %d: %d cells hidden with no More cell", w, len(lv.Tools.Hidden))
			}
		}
		need := core.DisplayWidth(logFilterLabel) + 1 + logFilterWidth + 2
		if w >= 2*need && !lv.FieldVisible() {
			t.Fatalf("width %d: no filter field", w)
		}
	}
	if !sawOverflow {
		t.Fatal("nothing overflowed at any width, so this proves nothing")
	}
}

// Show Value on the Statement and Internal query columns opens the entry's
// text as logged — not the flattened cell — in an unconnected SQL query
// window; an entry without one, and any other column, stay the grid's popup.
// A log with neither has neither column.
func TestLogViewerStatementShowValueOpensSQLPanel(t *testing.T) {
	l := newFakeLog()
	l.add("log/cur.log", logLine(1, 10, "LOG", "database system is ready")+
		logLine(2, 11, "ERROR", "division by zero")+
		logLine(2, 11, "STATEMENT", "select 1/0")+
		"\t  from t -- second line\n"+
		logLine(3, 12, "ERROR", "relation \"nope\" does not exist")+
		logLine(3, 12, "QUERY", "select * from nope")+
		"\t  where true -- second line\n", true)
	lv := hostedLogViewer(t, l)
	a := lv.app
	if len(lv.shown) != 3 {
		t.Fatalf("fixture: %d entries", len(lv.shown))
	}
	// Newest first: the QUERY entry, the STATEMENT entry, the plain one.
	stmt, internal := lv.shown[1].entry.Statement, lv.shown[0].entry.InternalQuery
	if !strings.Contains(stmt, "\n") || !strings.Contains(internal, "\n") {
		t.Fatalf("fixture: statement %q, internal query %q", stmt, internal)
	}
	if h := logHeaders(lv.columns(), false); !slices.Equal(h[len(h)-3:], []string{"Message", "Statement", "Internal query"}) {
		t.Errorf("columns %q", h)
	}
	stmtCol, internalCol := lv.Grid.ColumnIndex(logColStatement.header), lv.Grid.ColumnIndex(logColInternalQuery.header)
	if stmtCol < 0 || internalCol < 0 {
		t.Fatalf("Statement column %d, Internal query column %d", stmtCol, internalCol)
	}
	showAt := func(row, col int) {
		lv.Grid.DismissOverlay()
		lv.Grid.SetCursorCell(row, col)
		lv.Grid.ShowValue()
	}

	showAt(1, lv.Grid.ColumnIndex(logColMessage.header))
	if a.activeQueryPanel() != nil || !lv.Grid.OverlayActive() {
		t.Error("Show Value on Message did not stay the grid's popup")
	}
	showAt(2, stmtCol)
	if a.activeQueryPanel() != nil {
		t.Error("Show Value on an entry without a statement opened a query window")
	}
	showAt(1, internalCol)
	if a.activeQueryPanel() != nil {
		t.Error("Show Value on an entry without an internal query opened a query window")
	}

	var prev *QueryPanel
	for _, c := range []struct {
		row, col    int
		want, title string
	}{{1, stmtCol, stmt, "Statement.sql"}, {0, internalCol, internal, "Internal query.sql"}} {
		showAt(c.row, c.col)
		qp := a.activeQueryPanel()
		if qp == nil || qp == prev {
			t.Fatalf("Show Value on %s opened no query window", c.title)
		}
		if strings.TrimSpace(qp.editor.Text()) != strings.TrimSpace(c.want) || qp.lang != format.LangSQL ||
			qp.conn != nil || qp.Dirty() || qp.Title() != c.title {
			t.Errorf("panel text %q, lang %v, conn %v, dirty %v, title %q",
				qp.editor.Text(), qp.lang, qp.conn, qp.Dirty(), qp.Title())
		}
		prev = qp
	}

	l2 := newFakeLog()
	l2.add("log/cur.log", logLine(1, 10, "LOG", "database system is ready"), true)
	if lv := hostedLogViewer(t, l2); lv.Grid.ColumnIndex(logColStatement.header) >= 0 || lv.Grid.ColumnIndex(logColInternalQuery.header) >= 0 {
		t.Errorf("a log without statements has a Statement or Internal query column: %q", logHeaders(lv.columns(), false))
	}
}
