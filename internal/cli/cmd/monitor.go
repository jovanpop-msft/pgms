package cmd

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
)

// MonitorCommands is the monitor group: its node and its commands. Its
// summary names only what exists.
func MonitorCommands(d Deps) []*spec.Command {
	return []*spec.Command{
		{
			Path:    []string{"monitor"},
			Summary: "Show the server's sessions, its blocking chains, what its sessions wait on and its costliest statements; end a session",
			Class:   spec.ClassRead,
		},
		monitorSessionsCommand(d),
		monitorBlockingCommand(d),
		monitorWaitsCommand(d),
		monitorTopQueriesCommand(d),
		monitorKillCommand(d),
	}
}

// The monitor sessions options. --session-database, not --database: that is
// the connection's -d; --role and --application are pg_stat_activity's
// usename and application_name, gossms's --login and --program.
const (
	optActive          = "active"
	optSessionDatabase = "session-database"
	optRole            = "role"
	optApplication     = "application"
)

// hiddenWarning is the warning for n sessions whose details the server
// withheld from the role; "" for none. A role sees its own sessions whole
// and the others' PID, database, role and application only.
func hiddenWarning(n int, what string) string {
	if n == 0 {
		return ""
	}
	s := "s"
	if n == 1 {
		s = ""
	}
	return fmt.Sprintf("%d session%s of other roles %s: the server withholds their state, wait and query from a role "+
		"without "+readAllStats+" or those roles' privileges.", n, s, what)
}

// isRunning reports a session running a statement now: what --active keeps
// and what query_ms is measured for.
func isRunning(s *pgmo.Session) bool {
	return s.State == "active" || s.State == "fastpath function call"
}

// ageCell is the milliseconds from since to the read's server time, NULL
// when since is zero (no transaction, no query) or the read has no time.
func ageCell(s *pgmo.Session, since time.Time) *string {
	if since.IsZero() || s.SampledAt.IsZero() {
		return nil
	}
	return int64Cell(max(s.SampledAt.Sub(since), 0).Milliseconds())
}

// queryAgeCell is query_ms: how long the running statement has run, NULL for
// a session not running one.
func queryAgeCell(s *pgmo.Session) *string {
	if !isRunning(s) {
		return nil
	}
	return ageCell(s, s.QueryStart)
}

// clientCell is where a session connected from: address:port, psql's
// [local] for a Unix socket, NULL for a process with no client (or one
// hidden from the role).
func clientCell(s *pgmo.Session) *string {
	switch {
	case s.ClientPort == -1:
		return ptr("[local]")
	case s.ClientAddr == "":
		return nil
	}
	return ptr(net.JoinHostPort(s.ClientAddr, strconv.Itoa(s.ClientPort)))
}

// pidsCell is a PID list, comma-separated, NULL when empty.
func pidsCell(pids []int) *string {
	if len(pids) == 0 {
		return nil
	}
	parts := slicex.Map(pids, strconv.Itoa)
	return ptr(strings.Join(parts, ","))
}

// queryIDCell is a query id, NULL for 0: not computed (compute_query_id), or
// hidden.
func queryIDCell(id int64) *string {
	if id == 0 {
		return nil
	}
	return int64Cell(id)
}

// --- monitor sessions -------------------------------------------------------

func monitorSessionsCommand(d Deps) *spec.Command {
	return &spec.Command{
		Path:    []string{"monitor", "sessions"},
		Summary: "List the server's sessions: role, database, client, state, wait, blockers and query",
		Description: "One row per server process of pg_stat_activity, by pid, the CLI's own left out: the client " +
			"sessions unless --include-system adds the server's own processes (autovacuum, WAL senders, the " +
			"checkpointer, background workers). pg_stat_activity is cluster-wide: every database's sessions, " +
			"whichever -d connects to. client is address:port, [local] for a Unix socket, NULL for no client. " +
			"state is the client's (active, idle, idle in transaction, …; NULL for a server process); " +
			"wait_event_type and wait_event what it waits on now, NULL when it is not waiting; blocked_by the " +
			"processes holding a heavyweight lock it waits for (pg_blocking_pids), comma-separated — 0 is a " +
			"prepared transaction. xact_ms is how long its transaction has been open, query_ms how long the " +
			"running statement has run (NULL when it runs none), both against the server's clock at the read. " +
			"query is the running statement, or for an idle session its last one, cut at " +
			"track_activity_query_size bytes. --active keeps the sessions running a statement; " +
			"--session-database, --role and --application keep those whose value equals the one given, exactly. " +
			"Without " + readAllStats + " (or the role's privileges) another role's session shows its pid, " +
			"database, role and application only — details_hidden true, warned — and --active leaves it out.",
		Options: append(ConnectOptions(),
			spec.Option{Name: optActive, Type: spec.TypeBool, Help: "Only sessions running a statement"},
			spec.Option{Name: optSessionDatabase, Type: spec.TypeString,
				Help: "Only sessions connected to this database (exact name); -d is the one the CLI connects to"},
			spec.Option{Name: optRole, Type: spec.TypeString, Help: "Only sessions of this role (exact name)"},
			spec.Option{Name: optApplication, Type: spec.TypeString, Help: "Only sessions whose application_name is this (exact)"},
			spec.Option{Name: optIncludeSystem, Type: spec.TypeBool, Help: "Add the server's own processes"},
		),
		Class: spec.ClassRead,
		Run:   d.monitorSessions,
		Examples: []string{
			"pgms monitor sessions -p prod-ro",
			"pgms monitor sessions --active --session-database sales -p prod-ro -o json",
			"pgms monitor sessions --role app_user --application psql -p dev",
		},
	}
}

// sessionFilter is monitor sessions' filters; an empty string keeps every
// session.
type sessionFilter struct {
	Active                      bool
	Database, Role, Application string
}

func (f sessionFilter) keep(s *pgmo.Session) bool {
	eq := func(want, got string) bool { return want == "" || want == got }
	return (!f.Active || isRunning(s)) && eq(f.Database, s.Database) && eq(f.Role, s.Role) &&
		eq(f.Application, s.ApplicationName)
}

func (d Deps) monitorSessions(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	f := sessionFilter{Active: inv.Values[optActive].(bool)}
	f.Database, _ = inv.Values[optSessionDatabase].(string)
	f.Role, _ = inv.Values[optRole].(string)
	f.Application, _ = inv.Values[optApplication].(string)
	scope := pgmo.ClientSessions
	if inv.Values[optIncludeSystem].(bool) {
		scope = pgmo.AllSessions
	}

	res := &output.Result{}
	sc, err := d.connectServer(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()

	all, err := sc.Server.Sessions(ctx, scope)
	if err != nil {
		return res, readError(err)
	}
	// A hidden session still shows its database, role and application, so
	// those filters apply to it; its state does not, so --active drops it.
	visible := f
	visible.Active = false
	var kept []*pgmo.Session
	hidden := 0
	for _, s := range all {
		if s.IsCurrent {
			continue
		}
		if s.DetailsHidden && visible.keep(s) {
			hidden++
		}
		if f.keep(s) {
			kept = append(kept, s)
		}
	}
	what := "are shown with their details hidden"
	if f.Active {
		what = "are left out by --active"
	}
	if w := hiddenWarning(hidden, what); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	res.Sets = []output.Set{sessionsSet(kept)}
	return res, nil
}

// sessionsSet is monitor sessions' result set.
func sessionsSet(sessions []*pgmo.Session) output.Set {
	set := output.Set{Name: "sessions", Columns: []output.Column{
		{Name: "pid", Type: "int4"}, {Name: "role", Type: "text", Nullable: true},
		{Name: "database", Type: "text", Nullable: true}, {Name: "application", Type: "text", Nullable: true},
		{Name: "client", Type: "text", Nullable: true}, {Name: "backend_type", Type: "text", Nullable: true},
		{Name: "state", Type: "text", Nullable: true}, {Name: "wait_event_type", Type: "text", Nullable: true},
		{Name: "wait_event", Type: "text", Nullable: true}, {Name: "blocked_by", Type: "text", Nullable: true},
		{Name: "backend_start", Type: "timestamptz", Nullable: true},
		{Name: "xact_start", Type: "timestamptz", Nullable: true}, {Name: "xact_ms", Type: "int8", Nullable: true},
		{Name: "query_start", Type: "timestamptz", Nullable: true}, {Name: "query_ms", Type: "int8", Nullable: true},
		{Name: "query_id", Type: "int8", Nullable: true}, {Name: "details_hidden", Type: "bool"},
		{Name: "query", Type: "text", Nullable: true},
	}}
	for _, s := range sessions {
		set.Rows = append(set.Rows, []*string{
			ptr(strconv.Itoa(s.PID)), orNull(s.Role), orNull(s.Database), orNull(s.ApplicationName),
			clientCell(s), orNull(s.BackendType), orNull(s.State), orNull(s.WaitEventType), orNull(s.WaitEvent),
			pidsCell(s.BlockedBy), timeCell(s.BackendStart), timeCell(s.XactStart), ageCell(s, s.XactStart),
			timeCell(s.QueryStart), queryAgeCell(s), queryIDCell(s.QueryID), boolCell(s.DetailsHidden),
			orNull(s.Query),
		})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// --- monitor blocking -------------------------------------------------------

func monitorBlockingCommand(d Deps) *spec.Command {
	return &spec.Command{
		Path:    []string{"monitor", "blocking"},
		Summary: "Show the blocking chains: each head blocker and the sessions waiting behind it, as a tree",
		Description: "One row per process in a blocking chain, read from every process (the same read as monitor " +
			"sessions --include-system), in tree order: each chain's head, then the processes waiting on it, " +
			"depth first, by pid at each level; chains by head pid. head is the chain's head blocker — a " +
			"process that blocks and is not itself blocked — and depth its distance from it (0 the head). " +
			"Blocking is a heavyweight lock wait (pg_blocking_pids); an I/O, latch or client wait is not. A " +
			"process waiting on several others (the lock's holders and the waiters queued ahead of it) is " +
			"listed once, under the one nearest a head (the lowest pid of several), blocked_by naming them " +
			"all. A head the read does not show — pid 0, " +
			"a prepared transaction (pg_prepared_xacts), or one that ended between — has NULL details. A " +
			"cycle — a deadlock in the moment before deadlock_timeout lets the server break it, no head " +
			"anywhere — is reported once, headed by its lowest pid, cycle true on the processes in the loop. " +
			"xact_ms is how long a process's transaction has been open, the usual measure of a head blocker " +
			"idle in transaction; query its running statement, or for an idle session its last one. No " +
			"blocking is an empty set, status ok. Without " + readAllStats + " another role's process shows " +
			"its pid, database, role and application only, warned; its blockers are found all the same.",
		Options: ConnectOptions(),
		Class:   spec.ClassRead,
		Run:     d.monitorBlocking,
		Examples: []string{
			"pgms monitor blocking -p prod-ro",
			"pgms monitor blocking -p prod-ro -o json",
		},
	}
}

func (d Deps) monitorBlocking(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	res := &output.Result{}
	sc, err := d.connectServer(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()

	all, err := sc.Server.Sessions(ctx, pgmo.AllSessions)
	if err != nil {
		return res, readError(err)
	}
	rows := blockingRows(all)
	hidden := 0
	for _, r := range rows {
		if r.node.Session != nil && r.node.Session.DetailsHidden {
			hidden++
		}
	}
	if w := hiddenWarning(hidden, "in the chains are shown with their details hidden"); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	res.Sets = []output.Set{blockingSet(rows)}
	return res, nil
}

// chainRow is one process in a blocking chain: its chain's head, its depth
// below it, and whether it is in a cycle.
type chainRow struct {
	node  *pgmo.BlockingNode
	head  int
	depth int
	cycle bool
}

// blockingRows is pgmo's BlockingTree as rows in tree order, the processes
// on a wait cycle marked. The tree lists each process once; blocked_by names
// all its blockers.
func blockingRows(sessions []*pgmo.Session) []chainRow {
	onCycle := cyclePIDs(sessions)
	var rows []chainRow
	var walk func(n *pgmo.BlockingNode, head, depth int)
	walk = func(n *pgmo.BlockingNode, head, depth int) {
		rows = append(rows, chainRow{node: n, head: head, depth: depth, cycle: onCycle[n.PID]})
		for _, c := range n.Blocked {
			walk(c, head, depth+1)
		}
	}
	for _, root := range pgmo.BlockingTree(sessions) {
		walk(root, root.PID, 0)
	}
	return rows
}

// cyclePIDs is the processes that, following BlockedBy, come back to
// themselves: the members of a wait cycle. The processes a head blocker alone
// accounts for are taken out first: following every path of a long queue on
// one lock, which has no cycle, took seconds at a thousand waiters.
func cyclePIDs(sessions []*pgmo.Session) map[int]bool {
	blockedBy := map[int][]int{}
	for _, s := range sessions {
		if s != nil && len(s.BlockedBy) > 0 {
			blockedBy[s.PID] = s.BlockedBy
		}
	}
	waiters, pending := map[int][]int{}, map[int]int{}
	var free []int // processes waiting on nothing left in blockedBy
	for pid, by := range blockedBy {
		pending[pid] = len(by)
		for _, b := range by {
			if blockedBy[b] == nil && waiters[b] == nil {
				free = append(free, b)
			}
			waiters[b] = append(waiters[b], pid)
		}
	}
	for len(free) > 0 {
		p := free[len(free)-1]
		free = free[:len(free)-1]
		delete(blockedBy, p)
		for _, w := range waiters[p] {
			if pending[w]--; pending[w] == 0 {
				free = append(free, w)
			}
		}
	}
	on := map[int]bool{}
	for start := range blockedBy {
		seen := map[int]bool{}
		stack := append([]int(nil), blockedBy[start]...)
		for len(stack) > 0 {
			p := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if p == start {
				on[start] = true
				break
			}
			if !seen[p] {
				seen[p] = true
				stack = append(stack, blockedBy[p]...)
			}
		}
	}
	return on
}

// blockingSet is monitor blocking's result set.
func blockingSet(rows []chainRow) output.Set {
	set := output.Set{Name: "blocking", Columns: []output.Column{
		{Name: "head", Type: "int4"}, {Name: "depth", Type: "int4"}, {Name: "cycle", Type: "bool"},
		{Name: "pid", Type: "int4"}, {Name: "blocked_by", Type: "text", Nullable: true},
		{Name: "wait_event_type", Type: "text", Nullable: true}, {Name: "wait_event", Type: "text", Nullable: true},
		{Name: "state", Type: "text", Nullable: true}, {Name: "xact_ms", Type: "int8", Nullable: true},
		{Name: "query_ms", Type: "int8", Nullable: true}, {Name: "role", Type: "text", Nullable: true},
		{Name: "database", Type: "text", Nullable: true}, {Name: "application", Type: "text", Nullable: true},
		{Name: "details_hidden", Type: "bool", Nullable: true}, {Name: "query", Type: "text", Nullable: true},
	}}
	for _, r := range rows {
		row := []*string{ptr(strconv.Itoa(r.head)), ptr(strconv.Itoa(r.depth)), boolCell(r.cycle),
			ptr(strconv.Itoa(r.node.PID))}
		if s := r.node.Session; s != nil {
			row = append(row, pidsCell(s.BlockedBy), orNull(s.WaitEventType), orNull(s.WaitEvent), orNull(s.State),
				ageCell(s, s.XactStart), queryAgeCell(s), orNull(s.Role), orNull(s.Database),
				orNull(s.ApplicationName), boolCell(s.DetailsHidden), orNull(s.Query))
		} else {
			row = append(row, make([]*string, 11)...)
		}
		set.Rows = append(set.Rows, row)
	}
	set.TotalRowCount = len(set.Rows)
	return set
}
