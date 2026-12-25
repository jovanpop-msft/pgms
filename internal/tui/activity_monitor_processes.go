package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/controls"
)

// activity_monitor_processes.go turns a pgmo.Sessions read into the rows of
// the Activity Monitor's Processes and Blocking tabs (gossms's Sessions and
// Block, there sp_WhoIsActive's and sp_block's result sets): pure functions,
// so the shape is tested without a server.

// procRows is one tab's grid content: the result set, and per row the
// process it shows (nil for a blocker the read did not return) and its PID.
type procRows struct {
	set      query.ResultSet
	sessions []*pgmo.Session
	pids     []int
	// aligns right-aligns the PID and age columns.
	aligns []controls.ColumnAlign
}

// The column headers. pg_stat_activity's names where a column is one of its
// own, so they read as psql shows them; the ages and client are derived.
const (
	colPID         = "pid"
	colBlockTree   = "blocking_tree"
	colDatabase    = "datname"
	colRole        = "usename"
	colApplication = "application_name"
	colClient      = "client"
	colBackendType = "backend_type"
	colState       = "state"
	colWaitType    = "wait_event_type"
	colWaitEvent   = "wait_event"
	colBlockedBy   = "blocked_by"
	colXactAge     = "xact_age"
	colStateAge    = "state_age"
	colQuery       = "query"
)

// procColumns are both tabs' columns after the first: the Processes tab's
// pid, the Blocking tab's tree.
var procColumns = []string{colDatabase, colRole, colApplication, colClient, colBackendType,
	colState, colWaitType, colWaitEvent, colBlockedBy, colXactAge, colStateAge, colQuery}

// readTime is the server's clock at the read: the reading session's own
// query_start, which is the read's statement start. Ages measured from it
// are not skewed by the client's clock; a read that did not return its own
// session falls back to now.
func readTime(sessions []*pgmo.Session, now time.Time) time.Time {
	for _, s := range sessions {
		if s != nil && s.IsCurrent && !s.QueryStart.IsZero() {
			return s.QueryStart
		}
	}
	return now
}

// processRows is the Processes tab: every process the read returned but the
// reading one (the monitor's own), idle client sessions only when idle is
// set, in PID order.
func processRows(sessions []*pgmo.Session, idle bool, now time.Time) procRows {
	at := readTime(sessions, now)
	r := newProcRows(colPID)
	for _, s := range sessions {
		if s == nil || s.IsCurrent || (!idle && s.State == "idle") {
			continue
		}
		r.add(strconv.Itoa(s.PID), s, s.PID, at)
	}
	return r
}

// blockingRows is the Blocking tab: pgmo.BlockingTree drawn as an indented
// tree in its first column, head blockers at the left, each waiter under
// what it waits on, once: blocked_by has its other blockers. Empty when
// nothing blocks.
func blockingRows(sessions []*pgmo.Session, now time.Time) procRows {
	at := readTime(sessions, now)
	r := newProcRows(colBlockTree)
	var walk func(n *pgmo.BlockingNode, prefix, branch string)
	walk = func(n *pgmo.BlockingNode, prefix, branch string) {
		r.add(prefix+branch+strconv.Itoa(n.PID), n.Session, n.PID, at)
		// A root's children hang from column 0; a child's from under its own
		// branch.
		next := prefix
		switch branch {
		case "├─ ":
			next += "│  "
		case "└─ ":
			next += "   "
		}
		for i, c := range n.Blocked {
			b := "├─ "
			if i == len(n.Blocked)-1 {
				b = "└─ "
			}
			walk(c, next, b)
		}
	}
	for _, root := range pgmo.BlockingTree(sessions) {
		walk(root, "", "")
	}
	return r
}

// newProcRows starts an empty session set whose first column is first.
func newProcRows(first string) procRows {
	return newRows(append([]string{first}, procColumns...), colPID, colXactAge, colStateAge)
}

// newRows starts an empty set of cols, those named in right right-aligned.
func newRows(cols []string, right ...string) procRows {
	aligns := make([]controls.ColumnAlign, len(cols))
	for i, c := range cols {
		if slices.Contains(right, c) {
			aligns[i] = controls.AlignRight
		}
	}
	return procRows{set: query.ResultSet{Columns: cols}, aligns: aligns}
}

// add appends one process's row, its first cell given. A nil s (a blocker
// the read did not return) has every other cell NULL; so has every value the
// server left empty — no wait, no client, details withheld from this role —
// as pg_stat_activity shows them.
func (r *procRows) add(first string, s *pgmo.Session, pid int, at time.Time) {
	row := make([]string, len(r.set.Columns))
	row[0] = first
	if s != nil {
		copy(row[1:], []string{s.Database, s.Role, s.ApplicationName, clientText(s), s.BackendType,
			s.State, s.WaitEventType, s.WaitEvent, pidList(s.BlockedBy),
			age(at, s.XactStart), age(at, s.StateChange), s.Query})
	}
	r.addRow(row, s, pid)
}

// addRow appends row, the process it shows (nil for none read) and its PID
// (0 for none). An empty cell is a NULL: a session tab's first cell never
// is, a prepared transaction's lock has no PID.
func (r *procRows) addRow(row []string, s *pgmo.Session, pid int) {
	i := len(r.set.Rows)
	r.set.Rows = append(r.set.Rows, row)
	for c := range row {
		if row[c] == "" {
			row[c] = "NULL"
			r.set.MarkNull(i, c)
		}
	}
	r.sessions = append(r.sessions, s)
	r.pids = append(r.pids, pid)
}

// clientText is where a client connected from: its host name where the
// server resolved one (log_hostname), else its address, with the port;
// "local" over a Unix socket; "" for a process with no client.
func clientText(s *pgmo.Session) string {
	switch {
	case s.ClientPort == -1:
		return "local"
	case s.ClientPort == 0:
		return ""
	}
	host := s.ClientHostname
	if host == "" {
		host = s.ClientAddr
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]" // IPv6
	}
	return host + ":" + strconv.Itoa(s.ClientPort)
}

// pidList is a BlockedBy list as the cell shows it: "812, 815".
func pidList(pids []int) string {
	parts := slicex.Map(pids, strconv.Itoa)
	return strings.Join(parts, ", ")
}

// age is the time from since to at as [Nd ]hh:mm:ss, "" for a zero since
// (no transaction, no state). A since past at (the clocks of two reads) is
// zero, not negative.
func age(at, since time.Time) string {
	if since.IsZero() {
		return ""
	}
	d := max(at.Sub(since), 0).Truncate(time.Second)
	days := int(d / (24 * time.Hour))
	d -= time.Duration(days) * 24 * time.Hour
	hms := fmt.Sprintf("%02d:%02d:%02d", int(d/time.Hour), int(d/time.Minute)%60, int(d/time.Second)%60)
	if days > 0 {
		return fmt.Sprintf("%dd %s", days, hms)
	}
	return hms
}
