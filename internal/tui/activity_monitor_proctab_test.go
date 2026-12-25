package tui

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/format"
)

// amT0 is the fixtures' read time: the reading session's query_start.
var amT0 = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

// amSessionTypes are pgmo's session read's column types, in SELECT order.
var amSessionTypes = []uint32{
	pgtype.Int4OID, pgtype.Int4OID, pgtype.OIDOID, pgtype.TextOID,
	pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextOID, pgtype.TextOID, pgtype.Int4OID,
	pgtype.TimestamptzOID, pgtype.TimestamptzOID, pgtype.TimestamptzOID, pgtype.TimestamptzOID,
	pgtype.TextOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.Int8OID, pgtype.Int8OID, pgtype.Int8OID, pgtype.TextOID, pgtype.TextOID,
	pgtype.BoolOID, pgtype.BoolOID, pgtype.Int4ArrayOID, pgtype.TimestamptzOID,
}

// amSessionRow is s as pgmo's session read returns it.
func amSessionRow(s pgmo.Session) []any {
	ts := func(t time.Time) any {
		if t.IsZero() {
			return nil
		}
		return t
	}
	var blocked any
	if s.BlockedBy != nil {
		b := slicex.Map(s.BlockedBy, func(p int) int32 { return int32(p) })
		blocked = b
	}
	return []any{int32(s.PID), int32(0), uint32(1), s.Database, uint32(10), s.Role, s.ApplicationName,
		s.ClientAddr, s.ClientHostname, int32(s.ClientPort),
		ts(s.BackendStart), ts(s.XactStart), ts(s.QueryStart), ts(s.StateChange),
		s.WaitEventType, s.WaitEvent, s.State,
		int64(0), int64(0), int64(0), s.Query, s.BackendType,
		s.IsCurrent, s.DetailsHidden, blocked, ts(s.SampledAt)}
}

// amSessions is a server with: the reading session (300), an idle client,
// a blocker (100) holding up 101 and 102, 102 holding up 103, and a hidden
// session.
func amSessions() []pgmo.Session {
	return []pgmo.Session{
		{PID: 100, Database: "app", Role: "alice", ApplicationName: "psql", ClientAddr: "10.0.0.7", ClientPort: 50123,
			XactStart: amT0.Add(-90 * time.Second), StateChange: amT0.Add(-80 * time.Second),
			State: "idle in transaction", Query: "UPDATE t SET a = 1", BackendType: "client backend"},
		{PID: 101, Database: "app", Role: "bob", ClientPort: -1, XactStart: amT0.Add(-time.Minute),
			StateChange: amT0.Add(-time.Minute), WaitEventType: "Lock", WaitEvent: "transactionid",
			State: "active", Query: "UPDATE t SET a = 2", BackendType: "client backend", BlockedBy: []int{100}},
		{PID: 102, Database: "app", Role: "bob", ClientPort: -1, XactStart: amT0.Add(-30 * time.Second),
			StateChange: amT0.Add(-30 * time.Second), WaitEventType: "Lock", WaitEvent: "relation",
			State: "active", Query: "LOCK t", BackendType: "client backend", BlockedBy: []int{100}},
		{PID: 103, Database: "app", Role: "carol", ClientPort: -1, StateChange: amT0.Add(-25*time.Hour - 2*time.Second),
			WaitEventType: "Lock", WaitEvent: "relation", State: "active", Query: "SELECT * FROM t",
			BackendType: "client backend", BlockedBy: []int{102}},
		{PID: 200, Database: "app", Role: "dave", ClientPort: -1, State: "idle", StateChange: amT0.Add(-time.Hour),
			Query: "SELECT 1", BackendType: "client backend"},
		{PID: 250, Database: "app", Role: "erin", DetailsHidden: true},
		{PID: 300, Database: "app", Role: "radu", ApplicationName: "pgMS - Activity Monitor", ClientPort: -1,
			QueryStart: amT0, StateChange: amT0, State: "active", Query: "SELECT …", BackendType: "client backend",
			IsCurrent: true},
	}
}

func ptrs(ss []pgmo.Session) []*pgmo.Session {
	out := make([]*pgmo.Session, len(ss))
	for i := range ss {
		out[i] = &ss[i]
	}
	return out
}

// procCol is the set's column named name, -1 for none.
func procCol(r procRows, name string) int { return slices.Index(r.set.Columns, name) }

// Processes leaves out the reading session and, unless asked, idle ones; an
// empty value is a NULL; ages run from the read's own query_start, not the
// client's clock.
func TestProcessRows(t *testing.T) {
	ss := ptrs(amSessions())
	late := amT0.Add(time.Hour) // the client's clock, ahead: unused
	r := processRows(ss, false, late)
	if want := []int{100, 101, 102, 103, 250}; !slices.Equal(r.pids, want) {
		t.Fatalf("pids %v, want %v", r.pids, want)
	}
	if r.set.Rows[0][procCol(r, colClient)] != "10.0.0.7:50123" || r.set.Rows[1][procCol(r, colClient)] != "local" {
		t.Errorf("clients %q, %q", r.set.Rows[0][procCol(r, colClient)], r.set.Rows[1][procCol(r, colClient)])
	}
	if got := r.set.Rows[0][procCol(r, colXactAge)]; got != "00:01:30" {
		t.Errorf("xact_age %q, want 00:01:30 from the read's own clock", got)
	}
	if got := r.set.Rows[3][procCol(r, colStateAge)]; got != "1d 01:00:02" {
		t.Errorf("a day-long state_age %q", got)
	}
	if got := r.set.Rows[1][procCol(r, colBlockedBy)]; got != "100" {
		t.Errorf("blocked_by %q", got)
	}
	// 101 waits but has no application; the hidden 250 has nothing but its
	// role and database.
	if !r.set.IsNull(1, procCol(r, colApplication)) || r.set.IsNull(1, procCol(r, colWaitEvent)) {
		t.Error("an empty application is not NULL, or a wait is")
	}
	if !r.set.IsNull(4, procCol(r, colState)) || !r.set.IsNull(4, procCol(r, colQuery)) || r.set.IsNull(4, procCol(r, colRole)) {
		t.Error("a hidden session's withheld fields are not NULL, or its role is")
	}
	if r.aligns[procCol(r, colPID)] == 0 || r.aligns[procCol(r, colXactAge)] == 0 || r.aligns[procCol(r, colQuery)] != 0 {
		t.Errorf("aligns %v", r.aligns)
	}

	if all := processRows(ss, true, late); !slices.Contains(all.pids, 200) {
		t.Error("Idle Sessions on left out the idle session")
	}
}

// Blocking draws pgmo.BlockingTree: head blockers at the left, each waiter
// under what it waits on.
func TestBlockingRowsDrawsTheTree(t *testing.T) {
	r := blockingRows(ptrs(amSessions()), amT0)
	tree := slicex.Map(r.set.Rows, func(row []string) string { return row[0] })
	want := []string{"100", "├─ 101", "└─ 102", "   └─ 103"}
	if !slices.Equal(tree, want) {
		t.Fatalf("tree %q, want %q", tree, want)
	}
	// A waiter with waiters of its own above its last sibling keeps the
	// sibling's line running past its own branch.
	mid := blockingRows(ptrs([]pgmo.Session{{PID: 1}, {PID: 2, BlockedBy: []int{1}}, {PID: 3, BlockedBy: []int{1}},
		{PID: 4, BlockedBy: []int{2}}}), amT0)
	midTree := slicex.Map(mid.set.Rows, func(row []string) string { return row[0] })
	if want := []string{"1", "├─ 2", "│  └─ 4", "└─ 3"}; !slices.Equal(midTree, want) {
		t.Errorf("tree %q, want %q", midTree, want)
	}
	if r.set.Columns[0] != colBlockTree || r.sessions[3].PID != 103 || r.pids[3] != 103 {
		t.Errorf("columns %v, row 3 %d", r.set.Columns, r.pids[3])
	}
	if got := blockingRows(ptrs(amSessions()[4:]), amT0); len(got.set.Rows) != 0 {
		t.Errorf("no blocking drew %d rows", len(got.set.Rows))
	}
	// A blocker the read did not return is its PID alone.
	alone := blockingRows(ptrs([]pgmo.Session{{PID: 7, BlockedBy: []int{5}, State: "active"}}), amT0)
	if alone.pids[0] != 5 || alone.sessions[0] != nil || !alone.set.IsNull(0, 1) {
		t.Errorf("an unread blocker: pid %d, session %v", alone.pids[0], alone.sessions[0])
	}
}

// amProcServer is a fake server answering pg_stat_activity with ss, counting
// the reads and recording each one's client-only argument.
type amProcServer struct {
	reads      atomic.Int32
	clientOnly atomic.Bool

	// descReads counts the pg_wait_events reads, answered with waitEvents'
	// rows (type, name, description; none unless a test sets them first).
	descReads  atomic.Int32
	waitEvents [][]any
}

func newAMProcServer(t *testing.T, ss []pgmo.Session) (*db.ServerConn, *amProcServer) {
	f, srv := newAMProcFake(t, ss)
	return &db.ServerConn{Server: f.Server()}, srv
}

// newAMProcFake is newAMProcServer's Fake, for a test adding its own rules
// (after this one's: the sessions read mentions pg_locks too).
func newAMProcFake(t *testing.T, ss []pgmo.Session) (*pgmotest.Fake, *amProcServer) {
	f := pgmotest.New(t)
	srv := &amProcServer{}
	f.On("pg_stat_activity", func(q pgmotest.Query) pgmotest.Result {
		srv.reads.Add(1)
		if len(q.Args) > 0 {
			if b, ok := q.Args[0].(bool); ok {
				srv.clientOnly.Store(b)
			}
		}
		rows := slicex.Map(ss, amSessionRow)
		return pgmotest.Result{Types: amSessionTypes, Rows: rows}
	})
	f.On("pg_wait_events", func(pgmotest.Query) pgmotest.Result {
		srv.descReads.Add(1)
		return pgmotest.Result{Types: []uint32{pgtype.TextOID, pgtype.TextOID, pgtype.TextOID}, Rows: srv.waitEvents}
	})
	return f, srv
}

// The Processes tab reads when first shown, on the panel's connection, and
// again for each switch; the toolbar shows the switches, not the rates.
func TestProcessesTabReadsWhenShown(t *testing.T) {
	am := hostedActivityMonitor(t, 140, 30)
	am.app.cfg.MaxCellLength = config.DefaultMaxCellLength // as Load sets it
	conn, srv := newAMProcServer(t, amSessions())
	am.feedConn = conn

	am.setTab(amTabProcesses)
	drainUntil(t, am.app, func() bool { return !am.procs.sampleAt.IsZero() }, "the first read")
	if n := len(am.procs.rows.pids); n != 5 {
		t.Errorf("%d rows, want 5 (idle and own left out)", n)
	}
	if !srv.clientOnly.Load() {
		t.Error("the first read asked for system processes")
	}
	if amToolLabelled(am, "2 s") != nil || amToolLabelled(am, "Pause") != nil {
		t.Error("the rate controls show on a process tab")
	}
	if !strings.Contains(am.procs.status, "5 process(es)") {
		t.Errorf("status %q", am.procs.status)
	}
	rows := amRender(am, 140, 30)
	if !amRowsContain(rows, "☐ Idle Sessions") || !amRowsContain(rows, "usename") {
		t.Errorf("no switches or grid:\n%s", strings.Join(rows, "\n"))
	}

	// 'p' is the dashboards'; 'i' and 's' are the tab's.
	if amRune(am, 'p') {
		t.Error("P was taken on a process tab")
	}
	amRune(am, 'i')
	drainUntil(t, am.app, func() bool { return !am.procs.busy && srv.reads.Load() == 2 }, "the idle re-read")
	if !slices.Contains(am.procs.rows.pids, 200) {
		t.Error("Idle Sessions left out the idle session")
	}
	amRune(am, 's')
	drainUntil(t, am.app, func() bool { return !am.procs.busy && srv.reads.Load() == 3 }, "the system re-read")
	if srv.clientOnly.Load() {
		t.Error("System Processes still read client sessions only")
	}

	// Leaving and coming back does not re-read; R does.
	am.setTab(amTabHistory)
	am.setTab(amTabProcesses)
	if srv.reads.Load() != 3 {
		t.Error("returning to the tab re-read")
	}
	amRune(am, 'r')
	drainUntil(t, am.app, func() bool { return srv.reads.Load() == 4 && !am.procs.busy }, "the refresh")
}

// The Blocking tab says when nothing blocks; a tab shown before the panel's
// connection exists reads once it does.
func TestBlockingTabWaitsForTheConnection(t *testing.T) {
	am := hostedActivityMonitor(t, 120, 30)
	am.connecting = true
	am.setTab(amTabBlocking)
	if am.blk.status != "Connecting..." {
		t.Errorf("status %q before the connection", am.blk.status)
	}
	conn, srv := newAMProcServer(t, amSessions()[4:])
	am.adopt(conn)
	am.feedConn = conn
	am.connecting = false
	am.procTabsReady()
	drainUntil(t, am.app, func() bool { return !am.blk.sampleAt.IsZero() }, "the read")
	if srv.reads.Load() != 1 {
		t.Errorf("%d reads", srv.reads.Load())
	}
	if srv.clientOnly.Load() {
		t.Error("Blocking read client sessions only: a server process can block")
	}
	if !strings.HasPrefix(am.blk.status, "No blocking among 3 process(es)") {
		t.Errorf("status %q", am.blk.status)
	}
}

// A failed read keeps the rows and says why.
func TestProcessTabReadErrorKeepsTheRows(t *testing.T) {
	am := hostedActivityMonitor(t, 120, 30)
	conn, _ := newAMProcServer(t, amSessions())
	am.feedConn = conn
	am.setTab(amTabProcesses)
	drainUntil(t, am.app, func() bool { return !am.procs.sampleAt.IsZero() }, "the read")
	am.procs.applyResult(procResult{}, errors.New("pgmo: list sessions: connection reset\nmore"), time.Now())
	if len(am.procs.rows.pids) != 5 || am.procs.status != "pgmo: list sessions: connection reset" {
		t.Errorf("rows %d, status %q", len(am.procs.rows.pids), am.procs.status)
	}
}

// The menu's two signals are disabled on no row, and gated on the selected
// process's role: a role not holding pg_signal_backend may signal its own
// sessions only.
func TestProcessMenuGatesTheSignals(t *testing.T) {
	am := hostedActivityMonitor(t, 140, 30)
	conn, _ := newAMProcServer(t, amSessions())
	am.feedConn = conn

	am.setTab(amTabProcesses)
	items := am.procs.menuItems()
	if len(items) != 2 || items[0].Enabled() || items[0].Note != "no process" {
		t.Fatalf("before a read: %+v", items)
	}
	drainUntil(t, am.app, func() bool { return !am.procs.sampleAt.IsZero() }, "the read")

	// The Object Explorer connection, probed as "bob" with no predefined
	// role.
	f := pgmotest.New(t)
	f.On("pg_control_system", pgmotest.Rows([]any{int64(77)}))
	f.On("pg_has_role", pgmotest.Rows([]any{"bob", false, false, false, false, false,
		[]string{"pg_signal_backend"}, []string{},
		[]string{"alice", "bob"}, []bool{false, true}, []bool{false, false}, []bool{false, false}}))
	probed := &db.ServerConn{Server: f.Server()}
	probed.ProbeCapabilities(t.Context())
	am.conn = probed

	am.procs.grid.SetSelectedRow(0) // alice's
	items = am.procs.menuItems()
	if items[0].Label != "Cancel Query..." || items[1].Label != "Terminate Session..." {
		t.Fatalf("labels %q, %q", items[0].Label, items[1].Label)
	}
	if items[0].Enabled() || items[1].Enabled() || items[0].Note != "needs pg_signal_backend" {
		t.Errorf("alice's process offered to bob: note %q", items[0].Note)
	}
	am.procs.grid.SetSelectedRow(1) // bob's own
	if items = am.procs.menuItems(); !items[0].Enabled() || !items[1].Enabled() {
		t.Error("bob's own process withheld from bob")
	}
}

// The prompt names what the signal will hit; the status line says what
// happened, a false answer included.
func TestSignalPromptAndStatus(t *testing.T) {
	s := &pgmo.Session{PID: 101, Role: "bob", Database: "app", ClientPort: -1, State: "active",
		Query: "UPDATE t\nSET a = 2"}
	p := signalPrompt(procTerminate, s)
	for _, want := range []string{"Terminate process 101?", "Role: bob", "Application: (none)", "Client: local",
		"Query: UPDATE t …", "rolled back"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	if p := signalPrompt(procCancel, s); !strings.HasPrefix(p, "Cancel the query of process 101?") {
		t.Errorf("cancel prompt %q", p)
	}
	for _, tc := range []struct {
		sig       procSignal
		ok        bool
		err       error
		cancelled bool
		want      string
	}{
		{procCancel, true, nil, false, "Query of process 101 cancelled"},
		{procTerminate, true, nil, false, "Process 101 terminated"},
		{procCancel, false, nil, false, "Process 101 was not signalled: it had ended or is not a backend process"},
		{procTerminate, false, nil, false, "Process 101 has not exited"},
		{procCancel, false, errors.New("permission denied to cancel query\nDETAIL"), false, "Cancel Query of process 101 failed: permission denied to cancel query"},
		{procTerminate, false, errors.New("x"), true, "Terminate Session of process 101 cancelled"},
	} {
		if got := signalStatus(101, tc.sig, tc.ok, tc.err, tc.cancelled); !strings.HasPrefix(got, tc.want) {
			t.Errorf("status %q, want %q", got, tc.want)
		}
	}
}

// Close drops the tabs' grids and rows with the rest.
func TestActivityMonitorCloseDropsTheProcessTabs(t *testing.T) {
	am := hostedActivityMonitor(t, 120, 30)
	conn, _ := newAMProcServer(t, amSessions())
	am.feedConn = conn
	am.setTab(amTabProcesses)
	drainUntil(t, am.app, func() bool { return !am.procs.sampleAt.IsZero() }, "the read")
	am.Close()
	if am.procs.grid != nil || am.procs.rows.pids != nil || !am.procs.sampleAt.IsZero() {
		t.Error("Close kept the Processes tab's grid or rows")
	}
}

// Show Value on the query column, on every tab that has one, opens the
// statement whole in an unconnected SQL query window (gossms's Block sql
// text); on any other column it stays the grid's popup.
func TestQueryColumnShowValueOpensSQLPanel(t *testing.T) {
	const stmt = "SELECT a,\n       b\n  FROM t -- note\n WHERE a = 1"
	for _, tc := range []struct {
		tab amTab
		pt  func(*ActivityMonitor) *amProcTab
	}{
		{amTabProcesses, func(am *ActivityMonitor) *amProcTab { return am.procs }},
		{amTabBlocking, func(am *ActivityMonitor) *amProcTab { return am.blk }},
		{amTabLocks, func(am *ActivityMonitor) *amProcTab { return am.locks }},
	} {
		am := hostedActivityMonitor(t, 320, 30)
		am.SetActive(true)
		am.setTab(tc.tab)
		pt := tc.pt(am)
		sessions := amSessions()
		for i := range sessions {
			sessions[i].Query = stmt
		}
		pt.applyResult(procResult{sessions: ptrs(sessions), locks: []*pgmo.Lock{
			{PID: 101, LockType: "transactionid", Mode: "ShareLock"}}}, nil, amT0)
		name := amTabLabels[tc.tab]
		if pt.grid.Row(0) == nil {
			t.Fatalf("%s: fixture has no rows", name)
		}

		pt.grid.SetCursorCell(0, pt.grid.ColumnIndex(colRole))
		pt.grid.ShowValue()
		if am.app.activeQueryPanel() != nil || !pt.grid.OverlayActive() {
			t.Errorf("%s: Show Value on role did not stay the grid's popup", name)
		}
		pt.grid.DismissOverlay()

		pt.grid.SetCursorCell(0, pt.grid.ColumnIndex(colQuery))
		pt.grid.ShowValue()
		qp := am.app.activeQueryPanel()
		if qp == nil {
			t.Fatalf("%s: Show Value on query opened no query window", name)
		}
		if strings.TrimSpace(qp.editor.Text()) != stmt || qp.lang != format.LangSQL ||
			qp.conn != nil || qp.Dirty() || qp.Title() != "query.sql" {
			t.Errorf("%s: panel text %q, lang %v, conn %v, dirty %v, title %q",
				name, qp.editor.Text(), qp.lang, qp.conn, qp.Dirty(), qp.Title())
		}
		am.Close()
	}
}
