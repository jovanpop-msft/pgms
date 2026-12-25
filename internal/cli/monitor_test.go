package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// monSessionTypes are pgmo's session read's column types, in SELECT order.
var monSessionTypes = []uint32{
	pgtype.Int4OID, pgtype.Int4OID, pgtype.OIDOID, pgtype.TextOID,
	pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextOID, pgtype.TextOID, pgtype.Int4OID,
	pgtype.TimestamptzOID, pgtype.TimestamptzOID, pgtype.TimestamptzOID, pgtype.TimestamptzOID,
	pgtype.TextOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.Int8OID, pgtype.Int8OID, pgtype.Int8OID, pgtype.TextOID, pgtype.TextOID,
	pgtype.BoolOID, pgtype.BoolOID, pgtype.Int4ArrayOID, pgtype.TimestamptzOID,
}

// monNow is the fake server's clock at every read.
var monNow = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

// monSessionRow is s as pgmo's session read returns it, read at monNow.
func monSessionRow(s pgmo.Session) []any {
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
		int64(0), int64(0), s.QueryID, s.Query, s.BackendType,
		s.IsCurrent, s.DetailsHidden, blocked, monNow}
}

// monSessions is a server with: the CLI's own session (1), an idle client,
// a head blocker (10) idle in transaction for a minute holding up 11 and
// 12, 12 also queued behind 11, 13 a hidden session of
// another role blocked by 12, a two-process cycle (20, 21) with 22 behind
// it, and the checkpointer.
func monSessions() []pgmo.Session {
	min := func(n int) time.Time { return monNow.Add(-time.Duration(n) * time.Minute) }
	return []pgmo.Session{
		{PID: 1, Role: "radu", Database: "app", ApplicationName: "pgms", BackendType: "client backend",
			State: "active", IsCurrent: true},
		{PID: 5, Role: "radu", Database: "app", ApplicationName: "psql", BackendType: "client backend",
			State: "idle", WaitEventType: "Client", WaitEvent: "ClientRead", ClientPort: -1, Query: "select 1"},
		{PID: 10, Role: "app", Database: "shop", ApplicationName: "api", BackendType: "client backend",
			ClientAddr: "10.0.0.7", ClientPort: 50123, State: "idle in transaction", WaitEventType: "Client",
			WaitEvent: "ClientRead", XactStart: min(1), QueryStart: min(1), QueryID: 42, Query: "update t set a = 1"},
		{PID: 11, Role: "app", Database: "shop", ApplicationName: "api", BackendType: "client backend",
			State: "active", WaitEventType: "Lock", WaitEvent: "relation", BlockedBy: []int{10},
			XactStart: min(2), QueryStart: monNow.Add(-1500 * time.Millisecond), Query: "lock table t"},
		{PID: 12, Role: "app", Database: "shop", ApplicationName: "batch", BackendType: "client backend",
			State: "active", WaitEventType: "Lock", WaitEvent: "relation", BlockedBy: []int{10, 11}},
		{PID: 13, Role: "other", Database: "shop", ApplicationName: "api", DetailsHidden: true, BlockedBy: []int{12}},
		{PID: 20, Role: "radu", Database: "app", BackendType: "client backend", State: "active",
			WaitEventType: "Lock", WaitEvent: "relation", BlockedBy: []int{21}},
		{PID: 21, Role: "radu", Database: "app", BackendType: "client backend", State: "active",
			WaitEventType: "Lock", WaitEvent: "relation", BlockedBy: []int{20}},
		{PID: 22, Role: "radu", Database: "app", BackendType: "client backend", State: "active",
			WaitEventType: "Lock", WaitEvent: "relation", BlockedBy: []int{21}},
		{PID: 30, BackendType: "checkpointer", WaitEventType: "Activity", WaitEvent: "CheckpointerMain"},
	}
}

// monFake answers the session read from ss — the client ones only when
// pgmo asks for the client scope — and pg_stat_statements' setup with the
// extension missing.
type monFake struct {
	sessions []pgmo.Session
	scopes   []bool // each session read's $1: client backends only
	// onSignal answers a cancel or terminate; signals is each one sent.
	onSignal func(pid int) pgmotest.Result
	signals  []string
	// senders is the PIDs pg_stat_replication lists.
	senders []int
}

func (m *monFake) server(t *testing.T) *pgmotest.Fake {
	f := pgmotest.New(t)
	f.On("a.pid = $1", func(q pgmotest.Query) pgmotest.Result {
		r := pgmotest.Result{Types: monSessionTypes}
		for _, s := range m.sessions {
			if fmt.Sprint(s.PID) == fmt.Sprint(q.Arg(0)) {
				r.Rows = append(r.Rows, monSessionRow(s))
			}
		}
		return r
	})
	f.On("FROM pg_catalog.pg_stat_replication r", func(pgmotest.Query) pgmotest.Result {
		var r pgmotest.Result
		for _, pid := range m.senders {
			r.Rows = append(r.Rows, []any{int32(pid), uint32(10), "repl", "", "", "", int32(0), nil, int64(0), "",
				nil, nil, nil, nil, nil, nil, nil, int32(0), "", nil, "", true, nil, monNow})
		}
		return r
	})
	f.OnRegexp(`pg_(cancel|terminate)_backend\(`, func(q pgmotest.Query) pgmotest.Result {
		m.signals = append(m.signals, strings.TrimSpace(q.Bound()))
		return m.onSignal(q.Arg(0).(int))
	})
	f.On("pg_stat_activity", func(q pgmotest.Query) pgmotest.Result {
		clientOnly, _ := q.Arg(0).(bool)
		m.scopes = append(m.scopes, clientOnly)
		var rows [][]any
		for _, s := range m.sessions {
			if !clientOnly || s.BackendType == "client backend" || s.BackendType == "" && s.Role != "" {
				rows = append(rows, monSessionRow(s))
			}
		}
		return pgmotest.Result{Types: monSessionTypes, Rows: rows}
	})
	f.On("pg_stat_statements.max", func(pgmotest.Query) pgmotest.Result {
		return pgmotest.Result{Types: []uint32{pgtype.BoolOID, pgtype.TextOID, pgtype.TextOID,
			pgtype.BoolOID, pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.TextOID,
			pgtype.OIDOID, pgtype.BoolOID}, Rows: [][]any{{false, "", "", true, "5000", "top", false, false, "auto",
			uint32(16384), false}}}
	})
	f.On("JOIN pg_catalog.pg_tablespace t", func(pgmotest.Query) pgmotest.Result {
		return pgmotest.Result{Types: databaseTypes}
	})
	return f
}

func runMonitor(t *testing.T, m *monFake, argv ...string) (int, map[string]any) {
	t.Helper()
	d := newQueryHarness(t).deps(t)
	d.Connect = func(context.Context, config.Connection, db.Role) (*db.ServerConn, error) {
		return &db.ServerConn{Server: m.server(t).Server()}, nil
	}
	r := runTree(t, context.Background(), newCommandTree(d), append(argv, "-o", "json")...)
	return r.exit, envelope(t, r.stdout)
}

// rowsOf is a named set's rows, each as fmt prints it.
func rowsOf(t *testing.T, env map[string]any, name string) []string {
	t.Helper()
	return slicex.Map(contextSet(t, env, name), func(r []any) string { return fmt.Sprint(r) })
}

func TestMonitorSessions(t *testing.T) {
	m := &monFake{sessions: monSessions()}
	exit, env := runMonitor(t, m, "monitor", "sessions", "-p", "dev")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	rows := rowsOf(t, env, "sessions")
	want := []string{
		"[5 radu app psql [local] client backend idle Client ClientRead <nil> <nil> <nil> <nil> <nil> <nil> <nil> false select 1]",
		"[10 app shop api 10.0.0.7:50123 client backend idle in transaction Client ClientRead <nil> <nil> " +
			"2026-12-17 08:59:00.000Z 60000 2026-12-17 08:59:00.000Z <nil> 42 false update t set a = 1]",
		"[11 app shop api <nil> client backend active Lock relation 10 <nil> 2026-12-17 08:58:00.000Z 120000 " +
			"2026-12-17 08:59:58.500Z 1500 <nil> false lock table t]",
	}
	if len(rows) != 8 || !slices.Equal(rows[:3], want) {
		t.Errorf("rows (%d):\n%s\nwant first:\n%s", len(rows), strings.Join(rows, "\n"), strings.Join(want, "\n"))
	}
	if !strings.HasPrefix(rows[4], "[13 other shop api ") || !strings.Contains(rows[4], " true <nil>]") {
		t.Errorf("hidden row %s", rows[4])
	}
	if w := warnings(env); len(w) != 1 || !strings.HasPrefix(w[0], "1 session of other roles are shown with") {
		t.Errorf("warnings %v", w)
	}
	if !slices.Equal(m.scopes, []bool{true}) {
		t.Errorf("scopes %v, want client only", m.scopes)
	}
}

func TestMonitorSessionsFilters(t *testing.T) {
	pids := func(env map[string]any) (out []string) {
		for _, r := range contextSet(t, env, "sessions") {
			out = append(out, fmt.Sprint(r[0]))
		}
		return out
	}
	for _, c := range []struct {
		args    []string
		want    []string
		warning string
	}{
		{[]string{"--active"}, []string{"11", "12", "20", "21", "22"}, "are left out by --active"},
		// Exact names: the hidden session's role differs, so it is no
		// warning's.
		{[]string{"--session-database", "shop", "--role", "app"}, []string{"10", "11", "12"}, ""},
		{[]string{"--session-database", "Shop"}, nil, ""},
		{[]string{"--application", "api"}, []string{"10", "11", "13"}, "are shown with"},
		{[]string{"--include-system"}, []string{"5", "10", "11", "12", "13", "20", "21", "22", "30"}, "are shown with"},
	} {
		m := &monFake{sessions: monSessions()}
		exit, env := runMonitor(t, m, append([]string{"monitor", "sessions", "-p", "dev"}, c.args...)...)
		if exit != 0 {
			t.Fatalf("%v: exit %d", c.args, exit)
		}
		if got := pids(env); !slices.Equal(got, c.want) {
			t.Errorf("%v: pids %v, want %v", c.args, got, c.want)
		}
		w := warnings(env)
		if c.warning == "" && len(w) != 0 || c.warning != "" && (len(w) != 1 || !strings.Contains(w[0], c.warning)) {
			t.Errorf("%v: warnings %v, want %q", c.args, w, c.warning)
		}
	}
}

// Each process once, under the blocker nearest the head; the cycle rooted
// at its lowest pid, its members marked; a hidden one's details NULL bar
// what the server still shows.
func TestMonitorBlocking(t *testing.T) {
	m := &monFake{sessions: monSessions()}
	exit, env := runMonitor(t, m, "monitor", "blocking", "-p", "dev")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	got := slicex.Map(contextSet(t, env, "blocking"), func(r []any) string { return fmt.Sprint(r[:5]) })
	want := []string{
		"[10 0 false 10 <nil>]", "[10 1 false 11 10]", "[10 1 false 12 10,11]", "[10 2 false 13 12]",
		"[20 0 true 20 21]", "[20 1 true 21 20]", "[20 2 false 22 21]",
	}
	if !slices.Equal(got, want) {
		t.Errorf("chains\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(m.scopes, []bool{false}) {
		t.Errorf("scopes %v, want every process", m.scopes)
	}
	if w := warnings(env); len(w) != 1 || !strings.Contains(w[0], "in the chains") {
		t.Errorf("warnings %v", w)
	}
}

func TestMonitorBlockingNone(t *testing.T) {
	m := &monFake{sessions: monSessions()[:3]}
	exit, env := runMonitor(t, m, "monitor", "blocking", "-p", "dev")
	if exit != 0 || len(contextSet(t, env, "blocking")) != 0 || len(warnings(env)) != 0 {
		t.Errorf("exit %d, env %v", exit, env)
	}
}

func TestMonitorWaits(t *testing.T) {
	m := &monFake{sessions: monSessions()}
	exit, env := runMonitor(t, m, "monitor", "waits", "-p", "dev")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	data := env["data"].(map[string]any)
	if data["since"] != "2026-12-17 09:00:00.000Z" || data["elapsedMs"] != "0" || data["samples"] != "1" {
		t.Errorf("data %v", data)
	}
	if got := rowsOf(t, env, "waits"); !slices.Equal(got, []string{"[Lock relation 5.00 100.00]"}) {
		t.Errorf("waits %v", got)
	}
	cats := rowsOf(t, env, "categories")
	if len(cats) != 9 || cats[0] != "[Lock 5.00 100.00]" || cats[1] != "[BufferPin 0.00 0.00]" {
		t.Errorf("categories %v", cats)
	}
	if w := warnings(env); len(w) != 1 || !strings.Contains(w[0], "are not counted") {
		t.Errorf("warnings %v", w)
	}

	// --all counts the idle clients and the checkpointer's main loop, under
	// their own types; --top cuts the events, not the shares.
	_, env = runMonitor(t, m, "monitor", "waits", "-p", "dev", "--all", "--top", "2")
	if got := rowsOf(t, env, "waits"); !slices.Equal(got, []string{"[Lock relation 5.00 62.50]", "[Client ClientRead 2.00 25.00]"}) {
		t.Errorf("--all waits %v", got)
	}
	cats = rowsOf(t, env, "categories")
	if len(cats) != 10 || cats[2] != "[Activity 1.00 12.50]" {
		t.Errorf("--all categories %v", cats)
	}
}

func TestMonitorWaitsRefusals(t *testing.T) {
	for _, args := range [][]string{{"--interval", "301"}, {"--interval", "-1"}, {"--top", "-1"}} {
		m := &monFake{}
		if exit, _ := runMonitor(t, m, append([]string{"monitor", "waits", "-p", "dev"}, args...)...); exit != 2 || m.scopes != nil {
			t.Errorf("%v: exit %d, reads %v", args, exit, m.scopes)
		}
	}
}

func TestMonitorTopQueriesRefusals(t *testing.T) {
	exit, env := runMonitor(t, &monFake{}, "monitor", "top-queries", "-p", "dev")
	e := env["errors"].([]any)[0].(map[string]any)
	if exit != 11 || !strings.Contains(e["message"].(string), "CREATE EXTENSION pg_stat_statements") ||
		!strings.Contains(e["hint"].(string), "cluster-wide") {
		t.Errorf("no extension: exit %d, %v", exit, e)
	}
	if exit, _ := runMonitor(t, &monFake{}, "monitor", "top-queries", "-p", "dev", "--statement-database", "nosuch"); exit != 8 {
		t.Errorf("unknown --statement-database: exit %d, want 8", exit)
	}
	if exit, _ := runMonitor(t, &monFake{}, "monitor", "top-queries", "-p", "dev", "--top", "0"); exit != 2 {
		t.Errorf("--top 0: exit %d, want 2", exit)
	}
}
