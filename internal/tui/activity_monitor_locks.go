package tui

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/maintenance"
)

// activity_monitor_locks.go turns pgmo's Locks and Progress reads into the
// rows of the Activity Monitor's Locks and Progress tabs: pure functions,
// as the Processes tab's are. Each row is joined to the process it belongs
// to from a pg_stat_activity read beside it (role, query, waits), which
// also gates the grid's Cancel Query and Terminate Session.

// The Locks tab's columns: pg_locks' names, then wait_age (derived from
// waitstart), the two that pair a waiter with its holders (blocked_by,
// blocks) and the process's from pg_stat_activity.
const (
	colLockType    = "locktype"
	colMode        = "mode"
	colGranted     = "granted"
	colWaitAge     = "wait_age"
	colBlocks      = "blocks"
	colRelation    = "relation"
	colPage        = "page"
	colTuple       = "tuple"
	colVirtualXID  = "virtualxid"
	colXID         = "transactionid"
	colClassID     = "classid"
	colObjID       = "objid"
	colObjSubID    = "objsubid"
	colVirtualXact = "virtualtransaction"
	colFastPath    = "fastpath"
)

var lockColumns = []string{colPID, colLockType, colMode, colGranted, colWaitAge, colBlockedBy, colBlocks,
	colDatabase, colRelation,
	colPage, colTuple, colVirtualXID, colXID, colClassID, colObjID, colObjSubID, colVirtualXact, colFastPath,
	colRole, colApplication, colState, colQuery}

// The Progress tab's columns: the command and its target, the phase worded
// with its counts as the maintenance progress dialog words it, the share of
// the phase's counted work done, then the process's.
const (
	colCommand  = "command"
	colProgress = "progress"
	colDone     = "done"
	colQueryAge = "query_age"
)

var progressColumns = []string{colPID, colCommand, colDatabase, colRelation, colProgress, colDone,
	colBackendType, colRole, colApplication, colWaitType, colWaitEvent, colQueryAge, colQuery}

// relNames are relation names read per database (pgmo's
// Database.RelationNames) for the OIDs a cluster-wide read left unnamed:
// pg_locks and pg_stat_progress_* name only the reading database's
// relations.
type relNames map[string]map[pgmo.OID]pgmo.ObjectName

// relation is a relation's cell: the name the read gave, else the one
// read in its database, else its OID; "" for none.
func (n relNames) relation(database string, oid pgmo.OID, schema, name string) string {
	switch {
	case oid == 0:
		return ""
	case name != "":
		return pgsql.QualifiedName(schema, name)
	}
	if o, ok := n[database][oid]; ok {
		return o.QualifiedName()
	}
	return strconv.FormatUint(uint64(oid), 10)
}

// relNeed are the OIDs to name, by database.
type relNeed map[string][]pgmo.OID

// add records oid of database when the read left it unnamed. A shared
// catalog (no database) is always named.
func (n relNeed) add(database string, oid pgmo.OID, name string) {
	if oid == 0 || name != "" || database == "" || slices.Contains(n[database], oid) {
		return
	}
	n[database] = append(n[database], oid)
}

// lockNeed are the relations locks leaves unnamed.
func lockNeed(locks []*pgmo.Lock) relNeed {
	need := relNeed{}
	for _, l := range locks {
		need.add(l.Database, l.RelationOID, l.RelationName)
	}
	return need
}

// progressNeed are the relations and indexes p leaves unnamed.
func progressNeed(p *pgmo.Progress) relNeed {
	need := relNeed{}
	if p == nil {
		return need
	}
	target := func(t pgmo.ProgressTarget) { need.add(t.Database, t.RelationOID, t.RelationName) }
	for _, r := range p.Vacuum {
		target(r.ProgressTarget)
	}
	for _, r := range p.Analyze {
		target(r.ProgressTarget)
	}
	for _, r := range p.CreateIndex {
		target(r.ProgressTarget)
		need.add(r.Database, r.IndexOID, r.IndexName)
	}
	for _, r := range p.Cluster {
		target(r.ProgressTarget)
	}
	for _, r := range p.Copy {
		target(r.ProgressTarget)
	}
	return need
}

// sessionsByPID indexes a pg_stat_activity read.
func sessionsByPID(sessions []*pgmo.Session) map[int]*pgmo.Session {
	m := make(map[int]*pgmo.Session, len(sessions))
	for _, s := range sessions {
		if s != nil {
			m[s.PID] = s
		}
	}
	return m
}

// lockRows is the Locks tab: every lock but the reading session's own,
// only those awaited when waiting is set, in the read's order (PID, granted
// first). A lock's object columns are set as pg_locks sets them for its
// type; the process's columns come from sessions, NULL for a process
// sessions did not return (ended between the reads, or a prepared
// transaction's lock, which has no PID). An awaited lock's blocked_by is its
// process's (a process awaits one lock at a time), a held one's blocks the
// processes waiting for it.
func lockRows(locks []*pgmo.Lock, sessions []*pgmo.Session, names relNames, waiting bool, now time.Time) procRows {
	at := readTime(sessions, now)
	by := sessionsByPID(sessions)
	r := newRows(lockColumns, colPID, colWaitAge, colPage, colTuple, colXID, colClassID, colObjID, colObjSubID)
	waiters := slices.DeleteFunc(slices.Clone(locks), func(l *pgmo.Lock) bool { return l == nil || l.Granted })
	for _, l := range locks {
		if l == nil || l.IsCurrent || (waiting && l.Granted) {
			continue
		}
		s := by[l.PID]
		row := make([]string, len(lockColumns))
		row[0] = pidText(l.PID)
		row[1], row[2], row[3] = l.LockType, l.Mode, boolText(l.Granted)
		if !l.Granted {
			row[4] = age(at, l.WaitStart)
			if s != nil {
				row[5] = pidList(s.BlockedBy)
			}
		}
		row[6] = pidList(lockBlocks(l, waiters, by))
		row[7] = l.Database
		row[8] = names.relation(l.Database, l.RelationOID, l.RelationSchema, l.RelationName)
		row[9], row[10] = nonNegative(l.Page), nonNegative(l.Tuple)
		row[11] = l.VirtualXID
		if l.TransactionID != 0 {
			row[12] = strconv.FormatUint(uint64(l.TransactionID), 10)
		}
		// pgmo has 0 for a NULL, which only the lock types that always set the
		// column tell from a 0.
		object := l.LockType == "object" || l.LockType == "advisory"
		apply := l.LockType == "applytransaction"
		if object || l.ClassID != 0 {
			row[13] = strconv.FormatUint(uint64(l.ClassID), 10)
		}
		if object || apply || l.ObjID != 0 {
			row[14] = strconv.FormatUint(uint64(l.ObjID), 10)
		}
		if object || apply || l.ObjSubID != 0 {
			row[15] = strconv.Itoa(l.ObjSubID)
		}
		row[16], row[17] = l.VirtualTransaction, boolText(l.FastPath)
		if s != nil {
			row[18], row[19], row[20], row[21] = s.Role, s.ApplicationName, s.State, s.Query
		}
		r.addRow(row, s, l.PID)
	}
	return r
}

// lockBlocks are the processes waiting for l among waiters, the awaited locks,
// in their order; none for a lock no one waits for. The waiters queued ahead
// of one are in its blocked_by alone: they hold nothing. Processes of one
// parallel query do not block each other.
func lockBlocks(l *pgmo.Lock, waiters []*pgmo.Lock, by map[int]*pgmo.Session) []int {
	leader := func(pid int) int {
		if s := by[pid]; s != nil && s.LeaderPID != 0 {
			return s.LeaderPID
		}
		return pid
	}
	var pids []int
	for _, w := range waiters {
		if l.Blocks(w) && leader(l.PID) != leader(w.PID) {
			pids = append(pids, w.PID)
		}
	}
	return pids
}

// progressRow is one command in progress before it is a row, for the
// PID order across the six views.
type progressRow struct {
	pid     int
	command string
	target  pgmo.ProgressTarget
	step    maintenance.Step
}

// progressRows is the Progress tab: every command reporting progress, in
// PID order — a CLUSTER, VACUUM FULL or REPACK rebuilding its indexes shows in two
// views, so twice. The phase and counts are worded as the maintenance
// progress dialog words them; a command whose details the server withheld
// from this role shows its PID, command and database alone.
func progressRows(p *pgmo.Progress, sessions []*pgmo.Session, names relNames, now time.Time) procRows {
	at := readTime(sessions, now)
	by := sessionsByPID(sessions)
	var all []progressRow
	if p != nil {
		for _, v := range p.Vacuum {
			all = append(all, progressRow{pid: v.PID, command: "VACUUM", target: v.ProgressTarget, step: maintenance.VacuumStep(v)})
		}
		for _, a := range p.Analyze {
			all = append(all, progressRow{pid: a.PID, command: "ANALYZE", target: a.ProgressTarget, step: maintenance.AnalyzeStep(a)})
		}
		for _, c := range p.CreateIndex {
			named := *c
			if named.IndexName == "" && named.IndexOID != 0 {
				if o, ok := names[c.Database][c.IndexOID]; ok {
					named.IndexName = o.Name
				}
			}
			all = append(all, progressRow{pid: c.PID, command: c.Command, target: c.ProgressTarget,
				step: maintenance.CreateIndexStep(&named, true)})
		}
		for _, c := range p.Cluster {
			all = append(all, progressRow{pid: c.PID, command: c.Command, target: c.ProgressTarget, step: maintenance.ClusterStep(c)})
		}
		for _, c := range p.Copy {
			all = append(all, progressRow{pid: c.PID, command: c.Command, target: c.ProgressTarget, step: maintenance.CopyStep(c)})
		}
		for _, b := range p.BaseBackup {
			row := progressRow{pid: b.PID, command: "BASE BACKUP", step: maintenance.BaseBackupStep(b)}
			row.target.DetailsHidden = b.DetailsHidden
			all = append(all, row)
		}
	}
	slices.SortStableFunc(all, func(a, b progressRow) int { return cmp.Compare(a.pid, b.pid) })

	r := newRows(progressColumns, colPID, colDone, colQueryAge)
	for _, c := range all {
		s := by[c.pid]
		t := c.target
		row := make([]string, len(progressColumns))
		row[0] = pidText(c.pid)
		row[1] = c.command
		row[2] = t.Database
		if !t.DetailsHidden {
			row[3] = names.relation(t.Database, t.RelationOID, t.RelationSchema, t.RelationName)
			row[4], row[5] = c.step.Text, c.step.Percent()
		}
		if s != nil {
			row[6], row[7], row[8] = s.BackendType, s.Role, s.ApplicationName
			row[9], row[10] = s.WaitEventType, s.WaitEvent
			row[11], row[12] = age(at, s.QueryStart), s.Query
		}
		r.addRow(row, s, c.pid)
	}
	return r
}

// pidText is a PID's cell, "" (NULL) for none.
func pidText(pid int) string {
	if pid == 0 {
		return ""
	}
	return strconv.Itoa(pid)
}

// boolText is a boolean as psql shows it.
func boolText(b bool) string {
	if b {
		return "t"
	}
	return "f"
}

// nonNegative is n's cell, "" (NULL) for pgmo's -1 for none.
func nonNegative(n int) string {
	if n < 0 {
		return ""
	}
	return strconv.Itoa(n)
}
