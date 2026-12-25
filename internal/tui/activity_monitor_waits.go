package tui

import (
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/controls"
)

// activity_monitor_waits.go is the grid tabs' explanatory wait hints
// (gossms's blockWaitTooltip on its Block tab, 2e81d08): hovering a
// wait_event cell (Processes, Blocking, Progress), or an awaited lock's
// locktype on Locks, says what the process waits for, what usually causes
// it, and which processes are in its way. A heavyweight-lock wait is
// explained here, event by event; any other wait by the server's own
// description of its event (pg_wait_events, 17+) and what its wait type
// means — the events differ between releases, the types do not. SQL Server's
// LCK_M_* modes become PostgreSQL's Lock wait events, whose names are
// pg_locks' lock types (pg_wait_events, type 'Lock', on 17 and 18; the
// same names in the 15 and 16 server binaries, applytransaction from 16).

// lockWait is one Lock wait event's hint: what is awaited, and why a
// process usually waits for it.
type lockWait struct {
	name, explanation string
}

// lockWaits are the hints by wait_event. An event missing here (a release
// adding one) gets no hint: the cell's ordinary preview stands.
var lockWaits = map[string]lockWait{
	"relation": {"a lock on a table or other relation",
		"Another transaction holds a conflicting lock or queued first. DDL (ALTER TABLE, TRUNCATE, " +
			"VACUUM FULL, …) takes ACCESS EXCLUSIVE, which even reads wait behind — queued, it holds up " +
			"later reads too. Held until that transaction ends."},
	"transactionid": {"another transaction to end",
		"This process wants a row that transaction updated, deleted or locked (SELECT … FOR UPDATE/SHARE) " +
			"and has not committed. It goes on when that transaction commits or rolls back — " +
			"a blocker idle in transaction waits on its client."},
	"tuple": {"a lock on a row",
		"Other processes want the same row, and one queued before this one: it waits its turn behind them " +
			"for the transaction holding the row to end. Usual when many sessions update one row."},
	"virtualxid": {"other transactions to end",
		"CREATE INDEX CONCURRENTLY, REINDEX CONCURRENTLY and DETACH PARTITION CONCURRENTLY wait for every " +
			"transaction that could still see the old state, even one that never touched the table."},
	"object": {"a lock on a database object that is not a relation",
		"DDL in another transaction (an ALTER or DROP) holds the type, schema, function, role or other " +
			"object until that transaction ends."},
	"page": {"a lock on a page of a relation",
		"Index maintenance takes page locks briefly (GIN's pending-list cleanup); another process holds one " +
			"on the same page."},
	"extend": {"to extend a relation",
		"Another process is adding pages to the same table or index (a bulk INSERT or COPY). Normally brief; " +
			"long waits point at slow storage."},
	"frozenid": {"to update pg_database.datfrozenxid and datminmxid",
		"Another VACUUM is advancing the database's frozen-ID horizon; one at a time. Brief."},
	"advisory": {"an advisory lock",
		"The application took it with pg_advisory_lock() or pg_advisory_xact_lock(), and its meaning is the " +
			"application's. A session-level advisory lock survives COMMIT: it is held until released or the " +
			"session ends."},
	"userlock": {"a user lock",
		"A lock type reserved for the old contrib/userlock module; PostgreSQL itself does not take it."},
	"spectoken": {"a speculative insertion lock",
		"INSERT … ON CONFLICT met another process's concurrent insert of the same key and waits for it to " +
			"commit or roll back before deciding."},
	"applytransaction": {"a remote transaction being applied",
		"A logical replication subscriber's parallel apply workers wait on each other while applying a " +
			"streamed transaction."},
}

// waitTypes explain each wait_event_type but Lock (lockWaits explains
// those event by event): the types PostgreSQL 15-18 report, InjectionPoint
// from 17. A type missing here gets no explanation.
var waitTypes = map[string]string{
	"Activity": "An idle background process waiting in its main loop for work (the checkpointer, " +
		"WAL writer, autovacuum launcher, …). Normal.",
	"BufferPin": "Waiting for exclusive access to a data buffer another process has pinned: usually " +
		"VACUUM waiting for a query or open cursor still reading the page.",
	"Client": "Waiting for the client: to send a command (every idle session waits here) or to read " +
		"results. Idle in transaction, it keeps its locks meanwhile.",
	"Extension":      "Waiting in an extension's code; its meaning is the extension's.",
	"InjectionPoint": "Waiting at an injection point, a testing facility.",
	"IO": "Waiting for an I/O operation to finish. Long or frequent IO waits point at slow storage, " +
		"or a working set larger than shared_buffers.",
	"IPC": "Waiting for another process: a parallel worker, a synchronous standby confirming a " +
		"commit, the end of a checkpoint, …",
	"LWLock": "Waiting for a lightweight lock guarding shared memory. Normally brief; many sessions " +
		"waiting on the same one mean contention for it.",
	"Timeout": "Waiting for a delay to pass, which the process chose: pg_sleep, a vacuum cost delay, " +
		"a recovery apply delay, …",
}

// waitKey is a wait event: its wait_event_type and wait_event (an event
// name can recur under two types: SyncRep is IPC and LWLock).
type waitKey struct{ typ, name string }

// waitDescs are the server's descriptions of its wait events
// (Server.WaitEvents): nil before 17, which has no pg_wait_events.
type waitDescs map[waitKey]string

// newWaitDescs is ws by event.
func newWaitDescs(ws []*pgmo.WaitEvent) waitDescs {
	d := make(waitDescs, len(ws))
	for _, w := range ws {
		if w != nil {
			d[waitKey{w.Type, w.Name}] = w.Description
		}
	}
	return d
}

// sessionWaitHint is s's hint: a heavyweight-lock wait's from lockWaits;
// any other — and a lock event lockWaits lacks — the server's description
// of the event where descs has it, then what its type means. Both name the
// processes in its way. "" when s waits on nothing nothing explains.
func sessionWaitHint(s *pgmo.Session, byPID map[int]*pgmo.Session, descs waitDescs) string {
	if s == nil || s.WaitEventType == "" {
		return ""
	}
	if s.WaitEventType == "Lock" {
		if hint := waitHint(s.WaitEvent, s.BlockedBy, byPID); hint != "" {
			return hint
		}
	}
	var parts []string
	if d := descs[waitKey{s.WaitEventType, s.WaitEvent}]; d != "" {
		parts = append(parts, s.WaitEvent+": "+strings.TrimSuffix(d, ".")+".")
	}
	if t := waitTypes[s.WaitEventType]; t != "" {
		parts = append(parts, t)
	}
	if parts == nil {
		return ""
	}
	return withBlockers(strings.Join(parts, " "), s.BlockedBy, byPID)
}

// waitHint is the hint for a wait on a heavyweight lock of type event (a
// Lock wait event, which is pg_locks' locktype), naming the processes in
// its way; "" for an event lockWaits lacks.
func waitHint(event string, blockedBy []int, byPID map[int]*pgmo.Session) string {
	w, ok := lockWaits[event]
	if !ok {
		return ""
	}
	return withBlockers("Waiting for "+w.name+". "+w.explanation, blockedBy, byPID)
}

// withBlockers is hint naming the processes in blockedBy, with the state
// of each byPID has (the read returned it).
func withBlockers(hint string, blockedBy []int, byPID map[int]*pgmo.Session) string {
	if len(blockedBy) == 0 {
		return hint
	}
	parts := make([]string, len(blockedBy))
	for i, pid := range blockedBy {
		parts[i] = strconv.Itoa(pid)
		if b := byPID[pid]; b != nil && b.State != "" {
			parts[i] += " (" + b.State + ")"
		}
	}
	label := "PID "
	if len(parts) > 1 {
		label = "PIDs "
	}
	return hint + " Blocked by " + label + strings.Join(parts, ", ") + "."
}

// hintGridRows is a grid tab's source: the rows as read, with each row's
// hint on one column's cell (controls.CellTooltipSource). A row without
// one keeps the cell's ordinary preview.
type hintGridRows struct {
	query.ResultSet
	hints []string
	col   int
}

// CellTooltip implements controls.CellTooltipSource.
func (s hintGridRows) CellTooltip(row, col int) string {
	if col != s.col || row < 0 || row >= len(s.hints) {
		return ""
	}
	return s.hints[row]
}

// sessionWaitHints is r's source, r being a Processes, Blocking or
// Progress read: each wait's hint on its wait_event cell. all is the whole
// read, so a blocker the tab leaves out (Processes without idle sessions)
// still shows its state.
func sessionWaitHints(r procRows, all []*pgmo.Session, descs waitDescs) hintGridRows {
	byPID := sessionsByPID(all)
	hints := slicex.Map(r.sessions, func(s *pgmo.Session) string { return sessionWaitHint(s, byPID, descs) })
	return hintGridRows{ResultSet: r.set, hints: hints, col: slices.Index(r.set.Columns, colWaitEvent)}
}

// lockWaitHints is r's source, r being a Locks read: an awaited lock's hint
// on its locktype cell, with the blockers of the process awaiting it (a
// process awaits one heavyweight lock at a time, so its BlockedBy are this
// lock's). A granted lock has none.
func lockWaitHints(r procRows, all []*pgmo.Session) hintGridRows {
	byPID := sessionsByPID(all)
	typ, granted := slices.Index(r.set.Columns, colLockType), slices.Index(r.set.Columns, colGranted)
	hints := make([]string, len(r.set.Rows))
	for i, row := range r.set.Rows {
		if row[granted] != boolText(false) {
			continue
		}
		var blockedBy []int
		if s := r.sessions[i]; s != nil {
			blockedBy = s.BlockedBy
		}
		hints[i] = waitHint(row[typ], blockedBy, byPID)
	}
	return hintGridRows{ResultSet: r.set, hints: hints, col: typ}
}

var _ controls.CellTooltipSource = hintGridRows{}
