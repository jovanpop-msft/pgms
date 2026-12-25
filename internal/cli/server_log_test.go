package cli

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/cli/cmd"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// logFake is a pgmotest server answering pgmo's server log reads: the
// settings and privileges (ServerLog), the current files, the listing and
// the file reads. log_timezone is Europe/Berlin; the collector writes
// stderr and jsonlog, log/b.json and log/b.log now, log/a.json before them.
type logFake struct {
	collector, canList, canName, canRead bool
	files                                map[string]string // path → content
	listed                               []string          // paths, newest first
}

// logJSON is a jsonlog file: a LOG on the 15th, then two ERRORs on the
// 16th, CET.
const logJSON = `{"timestamp":"2026-12-15 09:00:00.000 CET","pid":11,"error_severity":"LOG","message":"database system is ready"}
{"timestamp":"2026-12-16 10:00:00.000 CET","pid":12,"user":"app","dbname":"shop","application_name":"psql","error_severity":"ERROR","state_code":"42P01","message":"relation \"orders\" does not exist","statement":"select * from orders"}
{"timestamp":"2026-12-16 11:00:00.000 CET","pid":13,"user":"app","dbname":"shop","error_severity":"ERROR","state_code":"23505","message":"duplicate key value","detail":"Key (id)=(1) already exists."}
`

func newLogFake() *logFake {
	return &logFake{collector: true, canList: true, canName: true, canRead: true,
		files: map[string]string{
			"log/b.json": logJSON,
			"log/b.log":  "2026-12-16 11:00:00.000 CET [13] ERROR:  duplicate key value\n",
			"log/a.json": `{"timestamp":"2026-12-14 08:00:00.000 CET","pid":10,"error_severity":"LOG","message":"older file"}` + "\n",
		},
		listed: []string{"log/b.json", "log/b.log", "log/a.json"}}
}

func (l *logFake) server(t *testing.T) *pgmotest.Fake {
	f := pgmotest.New(t)
	settingsTypes := []uint32{pgtype.BoolOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID,
		pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID}
	f.On("pg_catalog.pg_rotate_logfile()', 'EXECUTE'", func(pgmotest.Query) pgmotest.Result {
		return pgmotest.Result{Types: settingsTypes, Rows: [][]any{{l.collector, "stderr,jsonlog", "log",
			"postgresql-%a.log", false, "%m [%p] ", "Europe/Berlin", "C", l.canList, l.canName, l.canRead, false}}}
	})
	f.On("pg_ls_logdir", func(pgmotest.Query) pgmotest.Result {
		var rows [][]any
		for i, p := range l.listed {
			mod := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC).Add(-time.Duration(i) * time.Hour)
			rows = append(rows, []any{strings.TrimPrefix(p, "log/"), p, int64(len(l.files[p])), mod, i < 2})
		}
		return pgmotest.Result{Types: []uint32{pgtype.TextOID, pgtype.TextOID, pgtype.Int8OID,
			pgtype.TimestamptzOID, pgtype.BoolOID}, Rows: rows}
	})
	f.On("SELECT ARRAY[", pgmotest.Rows([]any{[]string{"log/b.log", "", "log/b.json"}}))
	f.On("SELECT pg_catalog.has_function_privilege(", pgmotest.Rows([]any{l.canName}))
	f.On("pg_read_binary_file", func(q pgmotest.Query) pgmotest.Result {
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
		return pgmotest.Result{Types: types, Rows: [][]any{{size, off, []byte(data[min(off, size):end])}}}
	})
	return f
}

func (l *logFake) deps(t *testing.T, h *queryHarness) cmd.Deps {
	d := h.deps(t)
	d.Connect = func(context.Context, config.Connection, db.Role) (*db.ServerConn, error) {
		return &db.ServerConn{Server: l.server(t).Server()}, nil
	}
	return d
}

func runLog(t *testing.T, l *logFake, argv ...string) (int, map[string]any) {
	t.Helper()
	h := newQueryHarness(t)
	r := runTree(t, context.Background(), newCommandTree(l.deps(t, h)), append(append([]string{"server", "log", "-p", "dev"}, argv...), "-o", "json")...)
	return r.exit, envelope(t, r.stdout)
}

// logMessages is the set's message column.
func logMessages(env map[string]any) []string {
	return slicex.Map(env["resultSets"].([]any)[0].(map[string]any)["rows"].([]any), func(r any) string { return r.([]any)[7].(string) })
}

func TestServerLog(t *testing.T) {
	l := newLogFake()
	exit, env := runLog(t, l)
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	data := env["data"].(map[string]any)
	for k, want := range map[string]any{"file": "b.json", "logFormat": "jsonlog", "current": "true",
		"fileSize": strconv.Itoa(len(logJSON)), "readFrom": "0", "logTimeZone": "Europe/Berlin", "matched": "3"} {
		if data[k] != want {
			t.Errorf("%s = %v, want %v", k, data[k], want)
		}
	}
	rows := env["resultSets"].([]any)[0].(map[string]any)["rows"].([]any)
	if len(rows) != 3 {
		t.Fatalf("%d rows", len(rows))
	}
	// time in log_timezone with its offset, typed columns, NULL where none.
	got := rows[1].([]any)
	want := []any{"2026-12-16 10:00:00.000+01:00", "ERROR", "42P01", float64(12), "app", "shop", "psql",
		`relation "orders" does not exist`, nil, nil, nil, "select * from orders"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row 2 column %d = %v, want %v", i, got[i], want[i])
		}
	}

	for _, c := range []struct {
		name string
		argv []string
		want []string
	}{
		{"search, every one must match", []string{"--search", "ERROR", "--search", "ORDERS"}, []string{`relation "orders" does not exist`}},
		{"search over the detail", []string{"--search", "already exists"}, []string{"duplicate key value"}},
		{"since, in log_timezone", []string{"--since", "2026-12-16T10:30"}, []string{"duplicate key value"}},
		{"since, the date's midnight", []string{"--since", "2026-12-16"}, []string{`relation "orders" does not exist`, "duplicate key value"}},
		{"since with a zone", []string{"--since", "2026-12-16 09:00Z"}, []string{`relation "orders" does not exist`, "duplicate key value"}},
		{"lines keeps the last", []string{"--lines", "1"}, []string{"duplicate key value"}},
		{"archive", []string{"--archive", "1"}, []string{"older file"}},
		{"another format", []string{"--log-format", "stderr"}, []string{"duplicate key value"}},
	} {
		exit, env := runLog(t, l, c.argv...)
		if exit != 0 {
			t.Errorf("%s: exit %d: %v", c.name, exit, env["errors"])
			continue
		}
		if got := logMessages(env); strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if _, env := runLog(t, l, "--lines", "1"); env["data"].(map[string]any)["matched"] != "3" {
		t.Errorf("matched counts before --lines: %v", env["data"])
	}
}

func TestServerLogRefusals(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*logFake)
		argv  []string
		exit  int
		text  string
	}{
		{"no collector", func(l *logFake) { l.collector = false }, nil, 11, "logging_collector"},
		{"neither list nor name", func(l *logFake) { l.canList, l.canName = false, false }, nil, 9, "pg_monitor"},
		{"an archive without listing", func(l *logFake) { l.canList = false }, []string{"--archive", "1"}, 9, "older log files"},
		{"no read", func(l *logFake) { l.canRead = false }, nil, 9, "pg_read_binary_file"},
		{"archive past the last", nil, []string{"--archive", "2"}, 8, "archive 2 does not exist"},
		{"a format with no file", nil, []string{"--log-format", "csvlog"}, 8, "no csvlog file"},
		{"a file removed since", func(l *logFake) { delete(l.files, "log/b.json") }, nil, 8, "no such file"},
		{"since not a date", nil, []string{"--since", "16/12/2026"}, 2, "not a date"},
		{"lines negative", nil, []string{"--lines", "-1"}, 2, "negative"},
		{"search empty", nil, []string{"--search", " "}, 2, "empty"},
	} {
		l := newLogFake()
		if c.setup != nil {
			c.setup(l)
		}
		exit, env := runLog(t, l, c.argv...)
		errs := env["errors"].([]any)
		if exit != c.exit || len(errs) == 0 || !strings.Contains(errs[0].(map[string]any)["message"].(string), c.text) {
			t.Errorf("%s: exit %d, errors %v; want %d with %q", c.name, exit, errs, c.exit, c.text)
		}
	}

	// Naming the current file without listing: the current file still reads.
	l := newLogFake()
	l.canList = false
	if exit, env := runLog(t, l); exit != 0 || env["data"].(map[string]any)["file"] != "b.json" {
		t.Errorf("current file by name: exit %d, %v", exit, env["data"])
	}
}

// A file longer than the read's limit is read from its last 16 MB: the
// entry cut is skipped, a warning says so.
func TestServerLogClipped(t *testing.T) {
	l := newLogFake()
	l.files["log/b.json"] = `{"message":"` + strings.Repeat("x", 17<<20) + "\"}\n" + logJSON
	exit, env := runLog(t, l, "--lines", "0")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env["errors"])
	}
	if got := logMessages(env); len(got) != 3 || got[0] != "database system is ready" {
		t.Errorf("messages %q", got)
	}
	if w := warnings(env); len(w) != 1 || !strings.Contains(w[0], "older entries are not shown") {
		t.Errorf("warnings %v", w)
	}
	if env["data"].(map[string]any)["readFrom"] == "0" {
		t.Errorf("readFrom %v", env["data"])
	}
}
