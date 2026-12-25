package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/format"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
)

// procReadTimeout bounds one pg_stat_activity read: a moment on any server,
// so one that takes this long is a server not answering.
const procReadTimeout = 30 * time.Second

// terminateWait is how long Terminate Session waits for the process to exit
// (pgmo.Server.TerminateBackend's wait), so the refresh that follows shows
// it gone rather than still rolling back.
const terminateWait = 5 * time.Second

// amProcKind is which read an amProcTab shows.
type amProcKind int

const (
	// procProcesses is every session, a grid (gossms's Sessions).
	procProcesses amProcKind = iota
	// procBlocking is the blocking tree (gossms's Block).
	procBlocking
	// procLocks is pg_locks, a grid.
	procLocks
	// procProgress is pg_stat_progress_*, a grid.
	procProgress
)

// amProcOption is one of a tab's toolbar switches (gossms's
// activity.ProcOption): what the next read includes.
type amProcOption struct {
	// Label names the switch on the toolbar.
	Label string
	// Key is the switch's letter shortcut on the tab, lower case.
	Key rune
	// On is the switch's state in a new panel.
	On bool
}

// Indexes into the Processes tab's options.
const (
	procOptIdle = iota
	procOptSystem
)

// processOptions are the Processes tab's switches, all off at first: idle
// client sessions are left out (an idle session in a transaction is not
// idle, and stays), and the server's own processes too.
var processOptions = []amProcOption{
	{Label: "Idle Sessions", Key: 'i'},
	{Label: "System Processes", Key: 's'},
}

// lockOptions are the Locks tab's: off shows every lock, held and awaited.
var lockOptions = []amProcOption{{Label: "Waiting Only", Key: 'w'}}

// progressOptions are the Progress tab's: Auto Refresh, on at first,
// re-reads with each dashboard sample while the tab shows, so a command's
// progress moves at the panel's rate (and stops with its Pause).
var progressOptions = []amProcOption{{Label: "Auto Refresh", Key: 'a', On: true}}

// The options' indexes on the Locks and Progress tabs.
const (
	lockOptWaiting  = 0
	progressOptAuto = 0
)

// amProcTab is an Activity Monitor tab over pg_stat_activity: Processes
// (pgmo.Server.Sessions as a grid) and Blocking (pgmo.BlockingTree), and
// over pg_locks (Locks) and pg_stat_progress_* (Progress), each joined to a
// pg_stat_activity read for its processes. gossms's amProcTab, whose helper
// procedures are pgmo reads here: read when first shown and on Refresh; no
// timer but Progress's Auto Refresh, which follows the dashboards' samples.
//
// Both read on the panel's own connection (ActivityMonitor.feedConn), a
// pool: a read is a moment, so it does not hold up the collector's tick the
// way gossms's procedures, each on a connection of its own, could.
type amProcTab struct {
	am   *ActivityMonitor
	kind amProcKind

	options []amProcOption
	// on is which of options are switched on, by index. Per panel, not
	// saved.
	on []bool

	grid     *controls.DataGrid
	rows     procRows
	status   string
	busy     bool
	sampleAt time.Time

	// rect is the tab's page in the panel's group; focused its inner focus,
	// which the group sets.
	rect    core.Rect
	focused bool
}

// newProcTab creates a tab of kind; nothing reads until first shown.
func (am *ActivityMonitor) newProcTab(kind amProcKind) *amProcTab {
	pt := &amProcTab{am: am, kind: kind}
	switch kind {
	case procProcesses:
		pt.options = processOptions
	case procLocks:
		pt.options = lockOptions
	case procProgress:
		pt.options = progressOptions
	}
	pt.on = make([]bool, len(pt.options))
	for i, o := range pt.options {
		pt.on[i] = o.On
	}
	return pt
}

// toggleOption flips option i and re-reads, so the grid always shows what
// the switches say.
func (pt *amProcTab) toggleOption(i int) {
	if pt.busy {
		return
	}
	pt.on[i] = !pt.on[i]
	pt.am.buildTools()
	pt.refresh()
}

// optionByKey is the index of the option whose shortcut is r, either case;
// -1 for none.
func (pt *amProcTab) optionByKey(r rune) int {
	return slices.IndexFunc(pt.options, func(o amProcOption) bool {
		return o.Key == unicode.ToLower(r)
	})
}

// optionID names option i's toolbar cell (ToolCell.ID), for its letter.
func (pt *amProcTab) optionID(i int) string {
	return "option:" + string(pt.options[i].Key)
}

// optionLabel is option i's toolbar label, its state as a check box.
func (pt *amProcTab) optionLabel(i int) string {
	return controls.CheckMark(pt.on[i]) + pt.options[i].Label
}

// OverlayActive implements layout.OverlayPanel: the shown tab's grid has its
// menu or popup open.
func (am *ActivityMonitor) OverlayActive() bool { return am.group.OverlayActive() }

// FocusedClipboardTarget implements core.ClipboardHost: the shown grid tab's
// grid (Ctrl+C copies its selected cells) or its open viewer, else nil.
func (am *ActivityMonitor) FocusedClipboardTarget() core.ClipboardTarget {
	return am.group.FocusedClipboardTarget()
}

// procTab is the showing process tab, nil on a dashboard.
func (am *ActivityMonitor) procTab() *amProcTab { return am.procTabFor(am.tab) }

// procTabFor is tab's process tab, nil for a dashboard.
func (am *ActivityMonitor) procTabFor(tab amTab) *amProcTab {
	switch tab {
	case amTabProcesses:
		return am.procs
	case amTabBlocking:
		return am.blk
	case amTabLocks:
		return am.locks
	case amTabProgress:
		return am.prog
	}
	return nil
}

// procTabs are every grid tab, shown or not.
func (am *ActivityMonitor) procTabs() []*amProcTab {
	return []*amProcTab{am.procs, am.blk, am.locks, am.prog}
}

// newGrid builds the grid with query-panel behaviour: cell cursor, row
// numbers, clipboard, and Show Value.
func (pt *amProcTab) newGrid() *controls.DataGrid {
	g := controls.NewDataGrid()
	g.Focus(pt.focused)
	// A held gesture on the old rows ends before new ones go in.
	g.OnSourceChanging = func() {
		pt.am.group.CancelPageInput(slices.Index(pt.am.tabs, pt.amTab()))
	}
	g.SetCellCursor(true)
	g.SetRowNumbers(true)
	// A value clipped in its column previews whole under the pointer
	// (tuikit's passive cell tooltips): every column on Blocking, Locks and
	// Progress, as gossms's Block tab; on Processes the query alone, as its
	// Sessions sql_text (e30c2c2), and the wait_event's lock-wait hint
	// (activity_monitor_waits.go). Hover only: no focus, selection or input
	// taken.
	g.SetCellTooltips(true)
	if pt.kind == procProcesses {
		g.CanShowCellTooltip = func(_, col int) bool {
			return col == g.ColumnIndex(colQuery) || col == g.ColumnIndex(colWaitEvent)
		}
	}
	g.SetStatusStyle(theme.StyleGridStatus)
	g.OnCopyRequest = pt.am.app.copyWithStatus
	g.SetMaxCellWidth(pt.am.app.cfg.MaxCellLength + 2)
	// A process's statement (the query column, on every tab that has one)
	// opens in its own SQL editor pane, connected to nothing: it is there to
	// read or rework, not to run against the monitored server by accident
	// (gossms's Block sql text). Every other column is text, left to the
	// grid's own popup.
	g.OnShowValue = func(_ int, column, value string) bool {
		if column == colQuery && strings.TrimSpace(value) != "" {
			return pt.am.app.openValuePanel(column, format.LangSQL, value)
		}
		return pt.am.app.openCellValuePanel(query.KindText, column, value)
	}
	g.OnMenuItems = pt.menuItems
	return g
}

// menuItems is the grid's own part of its cell menu, for the selected row's
// process: Cancel Query and Terminate Session (gossms's Kill Process). Both
// are disabled with a note on a row that names none, and gated on the
// process's role (gate.SignalRights): a superuser's process and one with no
// role are a superuser's to signal. A blocker the read did not return has
// no role to gate on, so only the server answers for it.
func (pt *amProcTab) menuItems() []controls.MenuItem {
	pid, s, ok := pt.selectedProcess()
	cancel := controls.MenuItem{Label: "Cancel Query..."}
	term := controls.MenuItem{Label: "Terminate Session..."}
	sc := pt.am.feedConn
	if !ok || sc == nil || sc.Server == nil {
		for _, it := range []*controls.MenuItem{&cancel, &term} {
			it.Enabled = func() bool { return false }
			it.Note = "no process"
		}
		return []controls.MenuItem{cancel, term}
	}
	cancel.Action = func() { pt.lookUpProcess(pid, procCancel) }
	term.Action = func() { pt.lookUpProcess(pid, procTerminate) }
	if s == nil {
		return []controls.MenuItem{cancel, term}
	}
	// Gated on the probed Object Explorer connection: the panel's own is the
	// same login, and no one probes it.
	t := gate.SignalTarget(s)
	return []controls.MenuItem{
		gate.Item(cancel, pt.am.conn, t, gate.SignalRights()...),
		gate.Item(term, pt.am.conn, t, gate.SignalRights()...),
	}
}

// procSignal is which of the two signals a menu item sends.
type procSignal int

const (
	procCancel procSignal = iota
	procTerminate
)

// title is the signal's dialog title.
func (sig procSignal) title() string {
	if sig == procTerminate {
		return "Terminate Session"
	}
	return "Cancel Query"
}

// lookUpProcess reads the process afresh before asking: the grid may be
// minutes old and a PID is reused once its process ends, so the
// confirmation names the role, database and query the signal will actually
// hit.
func (pt *amProcTab) lookUpProcess(pid int, sig procSignal) {
	conn := pt.am.feedConn
	if conn == nil || conn.Server == nil {
		return
	}
	pt.am.app.setStatus(fmt.Sprintf("Reading process %d...", pid))
	pt.am.app.safego("reading process "+strconv.Itoa(pid), func() {
		ctx, cancel := context.WithTimeout(conn.Server.Context(), procReadTimeout)
		defer cancel()
		s, err := conn.Server.SessionByPID(ctx, pid)
		pt.am.app.postAndWake(func() { pt.confirmSignal(pid, sig, s, err) })
	})
}

// confirmSignal asks before the signal, or says why there is none to ask
// about.
func (pt *amProcTab) confirmSignal(pid int, sig procSignal, s *pgmo.Session, err error) {
	if !pt.am.app.panelHosted(pt.am) || pt.am.feedConn == nil {
		return
	}
	app := pt.am.app
	app.setStatus("")
	switch {
	case errors.Is(err, pgmo.ErrNotFound):
		app.alertDialog().ShowAlert(sig.title(), fmt.Sprintf("Process %d has ended.", pid))
		pt.refresh()
		return
	case err != nil:
		app.alertDialog().ShowAlert(sig.title(), fmt.Sprintf("Process %d could not be read: %v", pid, err))
		return
	case s.IsCurrent:
		// The read ran on the connection the signal would go out on.
		app.alertDialog().ShowAlert(sig.title(), fmt.Sprintf(
			"Process %d is this Activity Monitor's own connection and cannot be signalled from here.", pid))
		return
	}
	app.confirmDialog().ShowConfirmDefaultNo(sig.title(), signalPrompt(sig, s), func(confirmed bool) {
		if confirmed {
			pt.signal(pid, sig)
		}
	})
}

// signalPrompt names what is about to be signalled and what follows. A
// server process (no role) says so rather than showing blanks; a query cut
// to its first line.
func signalPrompt(sig procSignal, s *pgmo.Session) string {
	q, _, cut := strings.Cut(strings.TrimSpace(s.Query), "\n")
	if cut {
		q += " …"
	}
	q = core.Truncate(q, 60)
	head := fmt.Sprintf("Cancel the query of process %d?", s.PID)
	tail := "The query stops with an error; the session stays connected, and a transaction it was in is left aborted."
	if sig == procTerminate {
		head = fmt.Sprintf("Terminate process %d?", s.PID)
		tail = "The session is disconnected. Any open transaction it has is rolled back, which can take as long as the work it undoes."
	}
	return fmt.Sprintf("%s\n\nRole: %s\nDatabase: %s\nApplication: %s\nClient: %s\nState: %s\nQuery: %s\n\n%s",
		head, orNone(s.Role), orNone(s.Database), orNone(s.ApplicationName), orNone(clientText(s)),
		orNone(s.State), orNone(q), tail)
}

// signal sends sig to pid on the panel's connection, then refreshes the tab.
func (pt *amProcTab) signal(pid int, sig procSignal) {
	conn := pt.am.feedConn
	if conn == nil || conn.Server == nil {
		return
	}
	verb := "Cancelling the query of"
	if sig == procTerminate {
		verb = "Terminating"
	}
	var delivered bool
	pt.am.app.runWithProgress(progressJob{
		title:   sig.title(),
		message: fmt.Sprintf("%s process %d...", verb, pid),
		what:    strings.ToLower(sig.title()) + " " + strconv.Itoa(pid),
		sc:      conn,
	}, func(ctx context.Context, _ progressReport) error {
		var err error
		if sig == procTerminate {
			delivered, err = conn.Server.TerminateBackend(ctx, pid, terminateWait)
		} else {
			delivered, err = conn.Server.CancelBackend(ctx, pid)
		}
		return err
	}, func(err error, cancelled bool) {
		if !pt.am.app.panelHosted(pt.am) || conn.IsEntra() && !conn.EntraActive() {
			return
		}
		pt.am.app.setStatus(signalStatus(pid, sig, delivered, err, cancelled))
		pt.refresh()
	})
}

// signalStatus is the status line after a signal. A false answer without an
// error is the server's "not a backend process" (ended, or an auxiliary
// process no signal reaches), or for a terminate one that has not exited
// within terminateWait.
func signalStatus(pid int, sig procSignal, delivered bool, err error, cancelled bool) string {
	switch {
	case cancelled:
		// The signal may have reached the server before the cancel; the
		// refresh shows which.
		return fmt.Sprintf("%s of process %d cancelled", sig.title(), pid)
	case err != nil:
		return fmt.Sprintf("%s of process %d failed: %s", sig.title(), pid, firstErrorLine(err.Error()))
	case !delivered && sig == procTerminate:
		return fmt.Sprintf("Process %d has not exited: it had ended, is not a backend process, or is still exiting", pid)
	case !delivered:
		return fmt.Sprintf("Process %d was not signalled: it had ended or is not a backend process", pid)
	case sig == procTerminate:
		return fmt.Sprintf("Process %d terminated", pid)
	}
	return fmt.Sprintf("Query of process %d cancelled", pid)
}

// selectedProcess is the PID of the grid's selected row and its session (nil
// for a blocker the read did not return).
func (pt *amProcTab) selectedProcess() (int, *pgmo.Session, bool) {
	if pt.grid == nil {
		return 0, nil, false
	}
	row := pt.grid.SelectedRow()
	if row < 0 || row >= len(pt.rows.pids) {
		return 0, nil, false
	}
	return pt.rows.pids[row], pt.rows.sessions[row], true
}

// setStatus shows the tab's state in the grid's status bar.
func (pt *amProcTab) setStatus(s string) {
	pt.status = s
	if pt.grid != nil {
		pt.grid.SetStatus(s)
	}
}

// activate is first-show work: build the grid, read once. Called from setTab
// and when the panel's connection arrives; cheap afterwards.
func (pt *amProcTab) activate() {
	if pt.grid == nil {
		pt.grid = pt.newGrid()
		pt.SetBounds(pt.rect.X, pt.rect.Y, pt.rect.W, pt.rect.H)
		pt.setStatus("")
	}
	if pt.sampleAt.IsZero() && !pt.busy {
		pt.refresh()
	}
}

// panicRepair releases the busy latch after a panic in the read (see
// App.safegoRepair), which skips the completion callback that clears it.
func (pt *amProcTab) panicRepair() {
	if !pt.am.app.panelHosted(pt.am) || pt.am.conn.IsEntra() && !pt.am.conn.EntraActive() {
		return
	}
	pt.busy = false
	pt.setStatus("Stopped unexpectedly — see the log for details")
	pt.am.buildTools()
}

// procResult is one tab's read: the processes, and for Locks and Progress
// their own view and the relations named in other databases.
type procResult struct {
	sessions []*pgmo.Session
	locks    []*pgmo.Lock
	progress *pgmo.Progress
	names    relNames

	// descs are the wait events' descriptions, when the read asked for
	// them: descsOf is the server they were read from (nil descs before
	// 17), nil when not asked or not read.
	descs   waitDescs
	descsOf *pgmo.Server
}

// view names what the tab reads, for its status line and its goroutine.
func (pt *amProcTab) view() string {
	switch pt.kind {
	case procLocks:
		return "pg_locks"
	case procProgress:
		return "pg_stat_progress_*"
	}
	return "pg_stat_activity"
}

// refresh reads the tab's views into the grid.
func (pt *amProcTab) refresh() {
	if pt.am.conn.IsEntra() && !pt.am.conn.EntraActive() {
		pt.setStatus(entraRecoveryMessage)
		return
	}
	if pt.busy {
		return
	}
	conn := pt.am.feedConn
	if conn == nil || conn.Server == nil {
		if pt.am.connecting {
			pt.setStatus("Connecting...")
		} else {
			pt.setStatus("Not connected")
		}
		return
	}
	pt.busy = true
	pt.setStatus("Reading " + pt.view() + "...")
	pt.am.buildTools()

	// Every tab but Processes without System Processes reads every
	// process: a head blocker, a lock holder or a command in progress may
	// be a server process (an autovacuum worker).
	scope := pgmo.AllSessions
	if pt.kind == procProcesses && !pt.on[procOptSystem] {
		scope = pgmo.ClientSessions
	}
	kind := pt.kind
	descs := pt.am.waitDescsOf != conn.Server
	pt.am.app.safegoRepair("reading "+pt.view(), pt.panicRepair, func() {
		ctx, cancel := context.WithTimeout(conn.Server.Context(), procReadTimeout)
		defer cancel()
		res, err := readProcTab(ctx, conn.Server, kind, scope, descs)
		at := time.Now()
		pt.am.app.postAndWake(func() { pt.applyResult(res, err, at) })
	})
}

// readProcTab is kind's read. Locks and Progress read their view first and
// the processes after, so a process is there for each row unless it ended
// in between; then the relations the view left unnamed, in their own
// databases — one a role may not connect to stays an OID; then, when descs
// asks, the wait events' descriptions.
func readProcTab(ctx context.Context, srv *pgmo.Server, kind amProcKind, scope pgmo.SessionScope, descs bool) (procResult, error) {
	var (
		res  procResult
		need relNeed
		err  error
	)
	switch kind {
	case procLocks:
		if res.locks, err = srv.Locks(ctx); err != nil {
			return res, err
		}
		need = lockNeed(res.locks)
	case procProgress:
		if res.progress, err = srv.Progress(ctx); err != nil {
			return res, err
		}
		need = progressNeed(res.progress)
	}
	if res.sessions, err = srv.Sessions(ctx, scope); err != nil {
		return res, err
	}
	res.names = nameRelations(ctx, srv, need)
	if descs {
		res.descs, res.descsOf = readWaitDescs(ctx, srv)
	}
	return res, nil
}

// readWaitDescs reads srv's wait event descriptions for the hints, and
// the server they are from: nil descriptions on a server before 17, which
// refuses the read; a nil server for a read that failed otherwise, to be
// asked again — the hints are a nicety, not the tab's read.
func readWaitDescs(ctx context.Context, srv *pgmo.Server) (waitDescs, *pgmo.Server) {
	ws, err := srv.WaitEvents(ctx)
	switch {
	case err == nil:
		return newWaitDescs(ws), srv
	case errors.Is(err, pgmo.ErrUnsupportedVersion):
		return nil, srv
	}
	return nil, nil
}

// nameRelations reads need's names, database by database. A database that
// cannot be read (no CONNECT, datallowconn off, gone) is left out, its
// relations shown by OID: naming is a nicety, not the read.
func nameRelations(ctx context.Context, srv *pgmo.Server, need relNeed) relNames {
	if len(need) == 0 {
		return nil
	}
	names := relNames{}
	for _, d := range slices.Sorted(maps.Keys(need)) {
		if n, err := srv.DatabaseRef(d).RelationNames(ctx, need[d]); err == nil {
			names[d] = n
		}
	}
	return names
}

// applyResult loads a read into the grid. An error goes to the status line,
// keeping the previous rows as the last true picture.
func (pt *amProcTab) applyResult(res procResult, err error, at time.Time) {
	if !pt.am.app.panelHosted(pt.am) || pt.grid == nil || pt.am.conn.IsEntra() && !pt.am.conn.EntraActive() {
		return
	}
	pt.busy = false
	defer pt.am.buildTools()
	if err != nil {
		pt.setStatus(firstErrorLine(err.Error()))
		return
	}
	pt.sampleAt = at
	if res.descsOf != nil {
		pt.am.waitDescs, pt.am.waitDescsOf = res.descs, res.descsOf
	}
	switch pt.kind {
	case procBlocking:
		pt.rows = blockingRows(res.sessions, at)
	case procLocks:
		pt.rows = lockRows(res.locks, res.sessions, res.names, pt.on[lockOptWaiting], at)
	case procProgress:
		pt.rows = progressRows(res.progress, res.sessions, res.names, at)
	default:
		pt.rows = processRows(res.sessions, pt.on[procOptIdle], at)
	}
	// Re-applied per result, like QueryPanel.renderActiveTab, so Options'
	// max cell length reaches this grid.
	pt.grid.SetMaxCellWidth(pt.am.app.cfg.MaxCellLength + 2)
	// Preserving the view: keep dragged widths; different rows, so not the
	// cursor row — but an Auto Refresh keeps the cursor where it was, as
	// long as there is a row there. The set is the source, so its NULLs
	// draw dimmed.
	row := 0
	if pt.kind == procProgress && pt.grid.SelectedRow() > 0 {
		row = min(pt.grid.SelectedRow(), max(len(pt.rows.set.Rows)-1, 0))
	}
	// With its lock waits' hints (activity_monitor_waits.go).
	var source controls.RowSource = pt.rows.set
	switch pt.kind {
	case procProcesses, procBlocking, procProgress:
		source = sessionWaitHints(pt.rows, res.sessions, pt.am.waitDescs)
	case procLocks:
		source = lockWaitHints(pt.rows, res.sessions)
	}
	pt.grid.SetSourcePreservingView(pt.rows.set.Columns, source)
	pt.grid.SetColumnAlignments(pt.rows.aligns)
	pt.grid.SetSelectedRow(row)
	pt.setStatus(pt.summary(len(res.sessions)))
}

// autoRefresh is a dashboard sample's nudge: the Progress tab re-reads when
// it shows with Auto Refresh on and no read in flight — and not while its
// grid's menu or value popup is open, which a new source would dismiss
// under the user.
func (am *ActivityMonitor) autoRefresh() {
	pt := am.procTab()
	if pt != am.prog || !pt.on[progressOptAuto] || pt.busy || pt.grid == nil || pt.grid.OverlayActive() {
		return
	}
	pt.refresh()
}

// summary is the status line after a read: the rows and when. The
// Blocking and Progress tabs say when there is nothing, rather than leave an
// empty grid to explain itself.
func (pt *amProcTab) summary(read int) string {
	at := pt.sampleAt.Format("15:04:05")
	n := len(pt.rows.set.Rows)
	switch pt.kind {
	case procBlocking:
		if n == 0 {
			return fmt.Sprintf("No blocking among %d process(es)  %s", read, at)
		}
		return fmt.Sprintf("%d process(es) blocking or blocked  %s", n, at)
	case procLocks:
		waiting := 0
		for _, row := range pt.rows.set.Rows {
			if row[3] == "f" {
				waiting++
			}
		}
		if pt.on[lockOptWaiting] {
			return fmt.Sprintf("%d lock(s) awaited  %s", n, at)
		}
		return fmt.Sprintf("%d lock(s), %d awaited  %s", n, waiting, at)
	case procProgress:
		if n == 0 {
			return fmt.Sprintf("No command in progress  %s", at)
		}
		return fmt.Sprintf("%d command(s) in progress  %s", n, at)
	}
	return fmt.Sprintf("%d process(es)  %s", n, at)
}

// amTab is the panel tab pt is.
func (pt *amProcTab) amTab() amTab {
	switch pt.kind {
	case procBlocking:
		return amTabBlocking
	case procLocks:
		return amTabLocks
	case procProgress:
		return amTabProgress
	}
	return amTabProcesses
}

// SetBounds gives the grid the tab's page; it draws its own status bar.
func (pt *amProcTab) SetBounds(x, y, w, h int) {
	pt.rect = core.Rect{X: x, Y: y, W: w, H: h}
	if pt.grid != nil {
		pt.grid.SetBounds(pt.rect.X, pt.rect.Y, pt.rect.W, pt.rect.H)
	}
}

// Bounds implements controls.TabContent.
func (pt *amProcTab) Bounds() core.Rect { return pt.rect }

// Focused implements core.Focusable.
func (pt *amProcTab) Focused() bool { return pt.focused }

// Focus implements core.Focusable: the group's inner focus, passed to the
// grid.
func (pt *amProcTab) Focus(v bool) {
	pt.focused = v
	if pt.grid != nil {
		pt.grid.Focus(v)
	}
}

// FocusedClipboardTarget implements core.ClipboardHost; nil (not a typed
// nil) before the grid exists.
func (pt *amProcTab) FocusedClipboardTarget() core.ClipboardTarget {
	if pt.grid == nil {
		return nil
	}
	return pt.grid
}

// Draw renders the page, then the grid's popups.
func (pt *amProcTab) Draw(s tcell.Screen) {
	pt.DrawContent(s)
	pt.DrawOverlay(s)
}

// DrawContent renders the grid; its menu and value popup extend outside its
// rect and must paint over everything, hence DrawOverlay.
func (pt *amProcTab) DrawContent(s tcell.Screen) {
	core.FillRect(s, pt.rect, ' ', theme.StylePanel())
	if pt.grid == nil {
		return
	}
	pt.grid.Draw(s)
}

// DrawOverlay draws the grid's menu and value popup.
func (pt *amProcTab) DrawOverlay(s tcell.Screen) {
	if pt.grid == nil {
		return
	}
	pt.grid.DrawOverlay(s)
}

// OverlayActive implements core.Overlay.
func (pt *amProcTab) OverlayActive() bool { return pt.grid != nil && pt.grid.OverlayActive() }

// HandleKey implements core.KeyHandler.
func (pt *amProcTab) HandleKey(ev *tcell.EventKey) bool {
	return pt.grid != nil && pt.grid.HandleKey(ev)
}

// HandleMouse implements core.MouseHandler.
func (pt *amProcTab) HandleMouse(ev *tcell.EventMouse) bool {
	return pt.grid != nil && pt.grid.HandleMouse(ev)
}

// procTabsReady activates the showing process tab once the panel's
// connection exists: one shown while it was connecting said so and read
// nothing.
func (am *ActivityMonitor) procTabsReady() {
	if pt := am.procTab(); pt != nil {
		pt.activate()
	}
}
