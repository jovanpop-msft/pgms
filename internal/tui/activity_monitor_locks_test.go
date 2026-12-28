package tui

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/db"
)

// cell is row i's cell in the column named col.
func cell(t *testing.T, r procRows, i int, col string) string {
	t.Helper()
	c := procCol(r, col)
	if c < 0 || i >= len(r.set.Rows) {
		t.Fatalf("no cell %d/%s in %v", i, col, r.set.Columns)
	}
	return r.set.Rows[i][c]
}

// amLocks are: 100's row lock on app's t (unnamed: another database), a
// waiter's (101) lock on the same, 101's advisory lock, a prepared
// transaction's lock, and the reading session's own.
func amLocks() []*pgmo.Lock {
	return []*pgmo.Lock{
		{PID: 100, LockType: "relation", Mode: "RowExclusiveLock", Granted: true, Database: "app",
			RelationOID: 16400, Page: -1, Tuple: -1, VirtualTransaction: "3/7", FastPath: true},
		{PID: 101, LockType: "relation", Mode: "AccessExclusiveLock", WaitStart: amT0.Add(-42 * time.Second),
			Database: "app", RelationOID: 16400, Page: -1, Tuple: -1, VirtualTransaction: "4/2"},
		{PID: 101, LockType: "advisory", Mode: "ExclusiveLock", Granted: true, Database: "app", ClassID: 0, ObjID: 7,
			ObjSubID: 1, Page: -1, Tuple: -1, VirtualTransaction: "4/2"},
		{PID: 0, LockType: "transactionid", Mode: "ExclusiveLock", Granted: true, TransactionID: 812,
			Page: -1, Tuple: -1, VirtualTransaction: "-1/812"},
		{PID: 300, LockType: "relation", Mode: "AccessShareLock", Granted: true, Database: "postgres",
			RelationOID: 12000, RelationSchema: "pg_catalog", RelationName: "pg_locks", Page: -1, Tuple: -1, IsCurrent: true},
	}
}

// Locks leave out the reading session's own; an unnamed relation is named
// from its database's read, else its OID; the object columns are set only
// where pg_locks sets them; a waiter's age runs on the server's clock.
func TestLockRows(t *testing.T) {
	ss := ptrs(amSessions())
	names := relNames{"app": {16400: {Schema: "public", Name: "T"}}}
	r := lockRows(amLocks(), ss, names, false, time.Now())
	if len(r.set.Rows) != 4 {
		t.Fatalf("%d rows, want 4 (own left out)", len(r.set.Rows))
	}
	if got := cell(t, r, 0, colRelation); got != `public."T"` {
		t.Errorf("relation %q", got)
	}
	if cell(t, r, 0, colRole) != "alice" || cell(t, r, 0, colFastPath) != "t" || cell(t, r, 0, colPage) != "NULL" {
		t.Errorf("row 0 %v", r.set.Rows[0])
	}
	if got := cell(t, r, 1, colWaitAge); got != "00:00:42" || cell(t, r, 1, colGranted) != "f" {
		t.Errorf("waiter: wait_age %q granted %q", got, cell(t, r, 1, colGranted))
	}
	if cell(t, r, 0, colBlocks) != "101" || cell(t, r, 0, colBlockedBy) != "NULL" {
		t.Errorf("holder: blocks %q, blocked_by %q", cell(t, r, 0, colBlocks), cell(t, r, 0, colBlockedBy))
	}
	if cell(t, r, 1, colBlocks) != "NULL" || cell(t, r, 1, colBlockedBy) != "100" {
		t.Errorf("waiter: blocks %q, blocked_by %q", cell(t, r, 1, colBlocks), cell(t, r, 1, colBlockedBy))
	}
	if cell(t, r, 2, colBlocks) != "NULL" || cell(t, r, 2, colBlockedBy) != "NULL" {
		t.Errorf("the waiter's held lock pairs: %v", r.set.Rows[2])
	}
	if cell(t, r, 0, colObjID) != "NULL" || cell(t, r, 2, colObjID) != "7" || cell(t, r, 2, colClassID) != "0" {
		t.Errorf("object columns: %v / %v", r.set.Rows[0], r.set.Rows[2])
	}
	if cell(t, r, 3, colPID) != "NULL" || r.pids[3] != 0 || r.sessions[3] != nil || cell(t, r, 3, colXID) != "812" {
		t.Errorf("prepared transaction's lock %v", r.set.Rows[3])
	}

	if got := lockRows(amLocks(), ss, nil, false, time.Now()); cell(t, got, 0, colRelation) != "16400" {
		t.Errorf("unnamed relation %q, want its OID", cell(t, got, 0, colRelation))
	}
	if w := lockRows(amLocks(), ss, names, true, time.Now()); len(w.pids) != 1 || w.pids[0] != 101 {
		t.Errorf("Waiting Only: %v", w.pids)
	}
	if need := lockNeed(amLocks()); !slices.Equal(need["app"], []pgmo.OID{16400}) || len(need) != 1 {
		t.Errorf("need %v", need)
	}
}

// A lock on neither an object nor an advisory key shows the object columns
// pg_locks sets for it: a parallel apply worker's its subscription and which
// of its two locks it is, a speculative insertion's its token (in classid on
// PostgreSQL 15).
func TestLockRowsObjectColumns(t *testing.T) {
	for _, tc := range []struct {
		name string
		lock pgmo.Lock
		want [3]string // classid, objid, objsubid
	}{
		{"object", pgmo.Lock{LockType: "object", ClassID: 2615, ObjID: 2200}, [3]string{"2615", "2200", "0"}},
		{"apply, stream", pgmo.Lock{LockType: "applytransaction", TransactionID: 762, ObjID: 16402}, [3]string{"NULL", "16402", "0"}},
		{"apply, transaction", pgmo.Lock{LockType: "applytransaction", TransactionID: 762, ObjID: 16402, ObjSubID: 1}, [3]string{"NULL", "16402", "1"}},
		{"token", pgmo.Lock{LockType: "spectoken", TransactionID: 728, ObjID: 1}, [3]string{"NULL", "1", "NULL"}},
		{"token on 15", pgmo.Lock{LockType: "spectoken", ClassID: 1}, [3]string{"1", "NULL", "NULL"}},
		{"relation", pgmo.Lock{LockType: "relation", RelationOID: 16400}, [3]string{"NULL", "NULL", "NULL"}},
	} {
		r := lockRows([]*pgmo.Lock{&tc.lock}, nil, nil, false, amT0)
		if got := [3]string{cell(t, r, 0, colClassID), cell(t, r, 0, colObjID), cell(t, r, 0, colObjSubID)}; got != tc.want {
			t.Errorf("%s: classid, objid, objsubid %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A held lock lists each process waiting for it, a prepared transaction's
// too; not a worker of its own parallel query.
func TestLockBlocks(t *testing.T) {
	lock := func(pid int, vxid, mode string, granted bool) *pgmo.Lock {
		return &pgmo.Lock{PID: pid, LockType: "relation", Mode: mode, Granted: granted, RelationOID: 16400,
			Page: -1, Tuple: -1, VirtualTransaction: vxid}
	}
	w1, w2 := lock(11, "2/1", "AccessExclusiveLock", false), lock(12, "3/1", "RowExclusiveLock", false)
	waiters := []*pgmo.Lock{w1, w2}
	by := sessionsByPID([]*pgmo.Session{{PID: 10, LeaderPID: 10}, {PID: 11, LeaderPID: 10}, {PID: 12}})
	for _, tc := range []struct {
		name string
		held *pgmo.Lock
		by   map[int]*pgmo.Session
		want []int
	}{
		{"both", lock(20, "9/1", "ShareLock", true), by, []int{11, 12}},
		{"the conflicting alone", lock(20, "9/1", "RowExclusiveLock", true), by, []int{11}},
		{"a prepared transaction", lock(0, "-1/812", "ShareLock", true), by, []int{11, 12}},
		{"its own parallel worker", lock(10, "1/1", "ShareLock", true), by, []int{12}},
		{"no processes read", lock(10, "1/1", "ShareLock", true), nil, []int{11, 12}},
	} {
		if got := lockBlocks(tc.held, waiters, tc.by); !slices.Equal(got, tc.want) {
			t.Errorf("%s: blocks %v, want %v", tc.name, got, tc.want)
		}
	}
}

// amProgress is a VACUUM by 101 and a REINDEX by 100 in app (their
// relations unnamed), and a base backup hidden from the reading role.
func amProgress() *pgmo.Progress {
	return &pgmo.Progress{
		Vacuum: []*pgmo.VacuumProgress{{ProgressTarget: pgmo.ProgressTarget{PID: 101, Database: "app", RelationOID: 16400},
			Phase: "scanning heap", HeapBlocksScanned: 30, HeapBlocksTotal: 120}},
		CreateIndex: []*pgmo.CreateIndexProgress{{ProgressTarget: pgmo.ProgressTarget{PID: 100, Database: "app", RelationOID: 16400},
			IndexOID: 16410, Command: "REINDEX", Phase: "building index: scanning table", BlocksDone: 1, BlocksTotal: 2}},
		BaseBackup: []*pgmo.BaseBackupProgress{{PID: 90, DetailsHidden: true}},
	}
}

// Progress rows run in PID order across the views, word each phase as the
// maintenance dialog does, and name an index read in its database.
func TestProgressRows(t *testing.T) {
	names := relNames{"app": {16400: {Schema: "public", Name: "t"}, 16410: {Schema: "public", Name: "t_pkey"}}}
	r := progressRows(amProgress(), ptrs(amSessions()), names, time.Now())
	if !slices.Equal(r.pids, []int{90, 100, 101}) {
		t.Fatalf("pids %v", r.pids)
	}
	if cell(t, r, 0, colCommand) != "BASE BACKUP" || cell(t, r, 0, colProgress) != "NULL" || cell(t, r, 0, colDatabase) != "NULL" {
		t.Errorf("hidden backup %v", r.set.Rows[0])
	}
	if got := cell(t, r, 1, colProgress); got != `t_pkey, building index: scanning table, 1 of 2 blocks (50%)` {
		t.Errorf("reindex %q", got)
	}
	if cell(t, r, 1, colRelation) != "public.t" || cell(t, r, 1, colDone) != "50%" || cell(t, r, 1, colRole) != "alice" {
		t.Errorf("reindex %v", r.set.Rows[1])
	}
	if cell(t, r, 2, colCommand) != "VACUUM" || cell(t, r, 2, colDone) != "25%" || cell(t, r, 2, colWaitType) != "Lock" {
		t.Errorf("vacuum %v", r.set.Rows[2])
	}
	need := progressNeed(amProgress())
	if !slices.Equal(need["app"], []pgmo.OID{16400, 16410}) {
		t.Errorf("need %v", need)
	}
}

// amLockTypes are pgmo's lock read's column types, in SELECT order.
var amLockTypes = []uint32{
	pgtype.Int4OID, pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID, pgtype.TimestamptzOID, pgtype.BoolOID,
	pgtype.OIDOID, pgtype.TextOID, pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.Int4OID, pgtype.Int4OID, pgtype.TextOID, pgtype.Int8OID,
	pgtype.OIDOID, pgtype.OIDOID, pgtype.Int4OID, pgtype.TextOID, pgtype.BoolOID,
}

func amLockRow(l *pgmo.Lock) []any {
	var ws any
	if !l.WaitStart.IsZero() {
		ws = l.WaitStart
	}
	return []any{int32(l.PID), l.LockType, l.Mode, l.Granted, ws, l.FastPath,
		uint32(l.DatabaseOID), l.Database, uint32(l.RelationOID), l.RelationSchema, l.RelationName,
		int32(l.Page), int32(l.Tuple), l.VirtualXID, int64(l.TransactionID),
		uint32(l.ClassID), uint32(l.ObjID), int32(l.ObjSubID), l.VirtualTransaction, l.IsCurrent}
}

// The Locks tab reads pg_locks and pg_stat_activity on the panel's
// connection, names app's relation in app, and re-reads on Waiting Only.
func TestLocksTabNamesOtherDatabases(t *testing.T) {
	am := hostedActivityMonitor(t, 160, 30)
	f, _ := newAMProcFake(t, amSessions())
	var lockReads atomic.Int32
	f.On("pg_locks", func(pgmotest.Query) pgmotest.Result {
		lockReads.Add(1)
		rows := slicex.Map(amLocks(), amLockRow)
		return pgmotest.Result{Types: amLockTypes, Rows: rows}
	})
	var asked atomic.Value
	f.Database("app").On("pg_class", func(q pgmotest.Query) pgmotest.Result {
		asked.Store(q.Arg(0))
		return pgmotest.Result{Types: []uint32{pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID},
			Rows: [][]any{{uint32(16400), "public", "t"}}}
	})
	am.feedConn = &db.ServerConn{Server: f.Server()}

	am.setTab(amTabLocks)
	drainUntil(t, am.app, func() bool { return !am.locks.sampleAt.IsZero() }, "the read")
	if got := cell(t, am.locks.rows, 0, colRelation); got != "public.t" {
		t.Errorf("relation %q, want app's name for it", got)
	}
	if oids, _ := asked.Load().([]uint32); !slices.Equal(oids, []uint32{16400}) {
		t.Errorf("asked app for %v", asked.Load())
	}
	if !strings.HasPrefix(am.locks.status, "4 lock(s), 1 awaited") {
		t.Errorf("status %q", am.locks.status)
	}
	if !amRowsContain(amRender(am, 160, 30), "☐ Waiting Only") {
		t.Error("no Waiting Only switch")
	}
	amRune(am, 'w')
	drainUntil(t, am.app, func() bool { return !am.locks.busy && lockReads.Load() == 2 }, "the re-read")
	if len(am.locks.rows.pids) != 1 || !strings.HasPrefix(am.locks.status, "1 lock(s) awaited") {
		t.Errorf("Waiting Only: %v, %q", am.locks.rows.pids, am.locks.status)
	}
	// The grid's menu signals the lock's process, gated on its session.
	am.locks.grid.SetSelectedRow(0)
	if pid, s, ok := am.locks.selectedProcess(); !ok || pid != 101 || s == nil || s.Role != "bob" {
		t.Errorf("selected %d %v %v", pid, s, ok)
	}
}

// Progress reads every view; Auto Refresh, on at first, re-reads with each
// dashboard sample while the tab shows, and not once switched off.
func TestProgressTabAutoRefresh(t *testing.T) {
	am := hostedActivityMonitor(t, 160, 30)
	f, _ := newAMProcFake(t, amSessions())
	var reads atomic.Int32
	f.On("pg_stat_progress_vacuum", func(pgmotest.Query) pgmotest.Result {
		reads.Add(1)
		return pgmotest.Result{}
	})
	for _, v := range []string{"analyze", "create_index", "repack", "copy", "basebackup"} {
		f.On("pg_stat_progress_"+v, pgmotest.Rows())
	}
	am.feedConn = &db.ServerConn{Server: f.Server()}

	if !am.prog.on[progressOptAuto] {
		t.Fatal("Auto Refresh is off in a new panel")
	}
	am.applySample(amSample(1)) // not shown: no read
	if reads.Load() != 0 {
		t.Error("a hidden Progress tab read")
	}
	am.setTab(amTabProgress)
	drainUntil(t, am.app, func() bool { return !am.prog.sampleAt.IsZero() }, "the read")
	if !strings.HasPrefix(am.prog.status, "No command in progress") {
		t.Errorf("status %q", am.prog.status)
	}
	am.applySample(amSample(2))
	drainUntil(t, am.app, func() bool { return reads.Load() == 2 && !am.prog.busy }, "the sample's re-read")

	// An open value popup holds the refresh: a new source would close it.
	am.prog.grid.SetData([]string{"pid"}, [][]string{{"101"}})
	am.prog.grid.ShowValue()
	if !am.prog.grid.OverlayActive() {
		t.Fatal("setup: Show Value opened nothing")
	}
	am.applySample(amSample(3))
	if reads.Load() != 2 || am.prog.busy || !am.prog.grid.OverlayActive() {
		t.Error("a sample re-read under the open popup")
	}
	am.prog.grid.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", tcell.ModNone))

	amRune(am, 'a') // off, and its own re-read
	drainUntil(t, am.app, func() bool { return reads.Load() == 3 && !am.prog.busy }, "the switch's re-read")
	am.applySample(amSample(4))
	if reads.Load() != 3 || am.prog.busy {
		t.Error("a sample re-read with Auto Refresh off")
	}
}
