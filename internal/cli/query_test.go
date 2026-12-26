package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo/pgmotest"

	"github.com/radix29/pgms/internal/cli/cmd"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/query"
)

// fakeSession is a query session that answers from canned results: run
// streams sets to the sink and returns the result. It records what the
// command sent.
type fakeSession struct {
	sets    [][][]string // per set, its rows; the columns are a, b
	oids    []uint32     // a's and b's types; int4 and text when nil
	result  query.Result
	sent    []string // Execute and ExecuteToSink scripts, in order
	ended   []bool   // EndTransaction's commit arguments
	endErr  error
	closed  bool
	onBegin func() query.Result // Execute("BEGIN")'s answer
	types   map[string]query.ParamType
	opts    int // options ExecuteToSink was given

	plan     []byte            // PlanJSON of ExplainEstimated and of a script's Execute
	execSets []query.ResultSet // Sets of a script's Execute
	parse    query.Result      // Parse's answer
}

// ExplainEstimated answers result with plan as its PlanJSON.
func (s *fakeSession) ExplainEstimated(_ context.Context, script string, opts ...query.Option) *query.Result {
	s.sent = append(s.sent, script)
	s.opts = len(opts)
	r := s.result
	r.PlanJSON = s.plan
	return &r
}

func (s *fakeSession) Parse(_ context.Context, script string, _ ...query.Option) *query.Result {
	s.sent = append(s.sent, script)
	r := s.parse
	return &r
}

// ParamTypes answers from types; a name not in it is no type.
func (s *fakeSession) ParamTypes(_ context.Context, names []string) ([]query.ParamType, error) {
	return slicex.Map(names, func(n string) query.ParamType { return s.types[n] }), nil
}

func (s *fakeSession) Execute(_ context.Context, script string, _ ...query.Option) *query.Result {
	s.sent = append(s.sent, script)
	switch {
	case script != "BEGIN":
		// plan actual's run: its plans and the sets it did not explain.
		r := s.result
		r.PlanJSON, r.Sets = s.plan, s.execSets
		return &r
	case s.onBegin != nil:
		r := s.onBegin()
		return &r
	}
	return &query.Result{Tx: query.TxActive}
}

func (s *fakeSession) ExecuteToSink(_ context.Context, script string, sink query.RowSink, opts ...query.Option) *query.Result {
	s.sent = append(s.sent, script)
	s.opts = len(opts)
	for _, rows := range s.sets {
		oids := s.oids
		if oids == nil {
			oids = []uint32{23, 25}
		}
		if err := sink.BeginSet([]string{"a", "b"}, oids); err != nil {
			panic(err)
		}
		for _, r := range rows {
			isNull := slicex.Map(r, func(c string) bool { return c == "NULL" })
			if err := sink.Row(r, isNull); err != nil {
				panic(err)
			}
		}
		if err := sink.EndSet(len(rows)); err != nil {
			panic(err)
		}
	}
	r := s.result
	return &r
}

func (s *fakeSession) EndTransaction(_ context.Context, commit bool) error {
	s.ended = append(s.ended, commit)
	return s.endErr
}

func (s *fakeSession) Close() { s.closed = true }

// queryHarness is a command tree over a fake server and session, and what
// the run did.
type queryHarness struct {
	sess    *fakeSession
	dialled int
	role    db.Role // of the last dial
	cfg     *config.Config
	audit   string
}

func newQueryHarness(t *testing.T) *queryHarness {
	h := &queryHarness{sess: &fakeSession{}, cfg: &config.Config{}, audit: filepath.Join(t.TempDir(), "audit.jsonl")}
	h.cfg.Connections = []config.Connection{
		{Name: "a", Host: "db1", Port: 5433, Database: "app", User: "alice", Profile: "dev", MaxAllow: config.AllowWrite},
	}
	return h
}

func (h *queryHarness) deps(t *testing.T) cmd.Deps {
	return cmd.Deps{
		LoadConfig: func() (*config.Config, error) { return h.cfg, nil },
		Connect: func(_ context.Context, _ config.Connection, role db.Role) (*db.ServerConn, error) {
			h.dialled++
			h.role = role
			return &db.ServerConn{Server: pgmotest.New(t).Server()}, nil
		},
		OpenSession: func(context.Context, *db.ServerConn, string) (cmd.Session, error) { return h.sess, nil },
	}
}

func (h *queryHarness) run(t *testing.T, stdin string, argv ...string) runResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	env := Env{
		Stdin: strings.NewReader(stdin), Stdout: &stdout, Stderr: &stderr,
		Getenv: func(string) string { return "" },
		ReadFile: func(path string) ([]byte, error) {
			if path == "fix.sql" {
				return []byte("UPDATE t SET x = 1;\n"), nil
			}
			return nil, fs.ErrNotExist
		},
		AuditPath: h.audit,
	}
	exit := run(context.Background(), newCommandTree(h.deps(t)), argv, env)
	return runResult{exit, stdout.String(), stderr.String()}
}

// TestReadOnlySession: a run held at read connects read-only, whatever else
// does not, and a write the server refuses there says why.
func TestReadOnlySession(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want db.Role
	}{
		{[]string{"query", "run", "-p", "dev", "--sql", "SELECT 1"}, db.RoleCLIRead},
		{[]string{"query", "run", "-p", "dev", "--sql", "SELECT 1", "--allow", "write"}, db.RoleCLI},
		{[]string{"query", "run", "-p", "dev", "--sql", "DELETE FROM t", "--allow", "write"}, db.RoleCLI},
		{[]string{"plan", "actual", "-p", "dev", "--sql", "SELECT 1"}, db.RoleCLIRead},
		{[]string{"plan", "actual", "-p", "dev", "--sql", "SELECT 1", "--allow", "write"}, db.RoleCLI},
		{[]string{"plan", "estimated", "-p", "dev", "--sql", "DELETE FROM t"}, db.RoleCLI},
		{[]string{"data", "export", "-p", "dev", "--sql", "SELECT 1", "--out-file", filepath.Join(t.TempDir(), "x.csv")}, db.RoleCLIRead},
	} {
		h := newQueryHarness(t)
		h.sess.result = query.Result{Messages: []query.Message{{IsError: true,
			Err: &pgconn.PgError{Code: "25006", Severity: "ERROR", Message: "cannot execute INSERT in a read-only transaction"}}}}
		r := h.run(t, "", tc.argv...)
		if h.dialled != 1 || h.role != tc.want {
			t.Errorf("%v: %d dials, role %d, want %d\n%s", tc.argv, h.dialled, h.role, tc.want, r.stdout)
		}
		if got := strings.Contains(r.stdout+r.stderr, "classed read, so it ran on a read-only session"); got != (tc.want == db.RoleCLIRead) {
			t.Errorf("%v: hint %v\n%s%s", tc.argv, got, r.stdout, r.stderr)
		}
	}
	// The profile's ceiling holds a run at read whatever --allow says.
	h := newQueryHarness(t)
	h.cfg.Connections[0].MaxAllow = config.AllowRead
	if h.run(t, "", "query", "run", "-p", "dev", "--sql", "SELECT 1", "--allow", "admin"); h.role != db.RoleCLIRead {
		t.Errorf("under a read ceiling: role %d", h.role)
	}
}

func TestQueryClassify(t *testing.T) {
	h := newQueryHarness(t)
	r := h.run(t, "", "query", "classify", "--sql", "SELECT 1; SELECT public.f(); DROP TABLE t", "-o", "json")
	if r.exit != 0 {
		t.Fatalf("exit %d\n%s", r.exit, r.stdout)
	}
	env := envelope(t, r.stdout)
	data := env["data"].(map[string]any)
	if data["detectedClass"] != "ddl" || data["statementCount"] != "3" || data["flags"] != "exec, uncounted" {
		t.Errorf("data %v", data)
	}
	rows := env["resultSets"].([]any)[0].(map[string]any)["rows"].([]any)
	if got := rows[1].([]any); got[1] != "write" || !strings.Contains(got[4].(string), "public.f") {
		t.Errorf("row 2 %v", got)
	}
	if h.dialled != 0 {
		t.Error("classify connected")
	}
}

func TestQueryClassifyAllow(t *testing.T) {
	h := newQueryHarness(t)
	r := h.run(t, "", "query", "classify", "--sql", "DELETE FROM t", "--allow", "read")
	if r.exit != 7 || !strings.Contains(r.stdout, "STATEMENTS: DELETE t (line 1)") ||
		!strings.Contains(r.stdout, "HINT: Re-run with --allow write") {
		t.Errorf("exit %d\n%s", r.exit, r.stdout)
	}
	// A refusal is logged even for a read command.
	if b, err := os.ReadFile(h.audit); err != nil || !strings.Contains(string(b), `"class":"write"`) ||
		!strings.Contains(string(b), `"outcome":"blocked"`) {
		t.Errorf("audit %s %v", b, err)
	}
}

func TestSQLInput(t *testing.T) {
	h := newQueryHarness(t)
	for _, tc := range []struct {
		argv  []string
		stdin string
		exit  int
		want  string
	}{
		{[]string{"query", "classify"}, "", 2, "no SQL given"},
		{[]string{"query", "classify", "-Q", "SELECT 1", "--file", "fix.sql"}, "", 2, "--sql and --file both given"},
		{[]string{"query", "classify", "--file", "fix.sql"}, "", 0, "DETECTED_CLASS: write"},
		{[]string{"query", "classify", "--file", "nope.sql"}, "", 2, "--file nope.sql"},
		{[]string{"query", "classify", "--file", "-"}, "TRUNCATE t", 0, "DETECTED_CLASS: ddl"},
		{[]string{"query", "classify", "--sql-base64", base64.StdEncoding.EncodeToString([]byte("VACUUM"))}, "", 0, "not-in-transaction"},
		{[]string{"query", "classify", "--sql-base64", "%%%"}, "", 2, "not Base64"},
		{[]string{"query", "run", "--file", "-", "--password-stdin", "--server", "h"}, "", 2, "both read stdin"},
	} {
		r := h.run(t, tc.stdin, tc.argv...)
		if r.exit != tc.exit || !strings.Contains(r.stdout, tc.want) {
			t.Errorf("%q: exit %d, want %d and %q\n%s", tc.argv, r.exit, tc.exit, tc.want, r.stdout)
		}
	}
}

func TestQueryRunRefusesBeforeConnecting(t *testing.T) {
	h := newQueryHarness(t)
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"-p", "dev", "--sql", "DELETE FROM t"}, "Re-run with --allow write"},
		// The profile's ceiling is write: --allow ddl does not lift it.
		{[]string{"-p", "dev", "--sql", "DROP TABLE t", "--allow", "ddl"}, "The profile's ceiling (max_allow) is write"},
		{[]string{"-p", "dev", "--sql", "BEGIN; DELETE FROM t; COMMIT", "--allow", "write", "--transaction", "rollback"}, "controls transactions itself"},
		{[]string{"-p", "dev", "--sql", "CREATE INDEX CONCURRENTLY i ON t (x)", "--allow", "write", "--transaction", "commit"}, "is ddl"},
		{[]string{"--server", "h", "--sql", "VACUUM t", "--allow", "ddl", "--transaction", "rollback"}, "refuses inside a transaction block"},
		{[]string{"--server", "h", "--sql", "SELECT pg_terminate_backend(1)", "--allow", "ddl"}, "function pg_terminate_backend is administration"},
	} {
		r := h.run(t, "", append([]string{"query", "run"}, tc.argv...)...)
		if r.exit != 7 || !strings.Contains(r.stdout, tc.want) {
			t.Errorf("%q: exit %d, want 7 and %q\n%s", tc.argv, r.exit, tc.want, r.stdout)
		}
	}
	if h.dialled != 0 {
		t.Errorf("dialled %d times", h.dialled)
	}
}

func TestQueryRunDryRun(t *testing.T) {
	h := newQueryHarness(t)
	r := h.run(t, "", "query", "run", "-p", "dev", "--sql", "UPDATE t SET x = 1", "--allow", "write", "--dry-run")
	if r.exit != 0 || !strings.Contains(r.stdout, "DETECTED_CLASS: write\nALLOWED_CLASS: write") || h.dialled != 0 {
		t.Errorf("exit %d, dialled %d\n%s", r.exit, h.dialled, r.stdout)
	}
}

func TestQueryRunStreamsRowsAndCountsTags(t *testing.T) {
	h := newQueryHarness(t)
	h.sess.sets, h.sess.oids = [][][]string{{{"1", "t"}, {"2", "NULL"}}}, []uint32{23, 16}
	h.sess.result = query.Result{Tx: query.TxIdle, Statements: 2, Messages: []query.Message{
		{Text: "SELECT 2", Tag: "SELECT 2"},
		{Text: "UPDATE 3", Tag: "UPDATE 3"},
		{Text: "NOTICE:  hello", Notice: &pgconn.Notice{Severity: "NOTICE", Message: "hello"}},
	}}
	r := h.run(t, "", "query", "run", "-p", "dev", "--sql", "SELECT a, b FROM t; UPDATE t SET x = 1", "--allow", "write", "-o", "json")
	if r.exit != 0 {
		t.Fatalf("exit %d\n%s", r.exit, r.stdout)
	}
	env := envelope(t, r.stdout)
	set := env["resultSets"].([]any)[0].(map[string]any)
	rows := set["rows"].([]any)
	// int4 is a number, bool true, NULL null.
	if rows[0].([]any)[0] != float64(1) || rows[0].([]any)[1] != true || rows[1].([]any)[1] != nil {
		t.Errorf("rows %v", rows)
	}
	if cols := set["columns"].([]any); cols[0].(map[string]any)["type"] != "int4" || cols[1].(map[string]any)["type"] != "bool" {
		t.Errorf("columns %v", cols)
	}
	if env["rowsAffected"] != float64(3) || len(env["messages"].([]any)) != 3 {
		t.Errorf("rowsAffected %v, messages %v", env["rowsAffected"], env["messages"])
	}
	if !h.sess.closed || len(h.sess.ended) != 0 {
		t.Errorf("closed %v, ended %v", h.sess.closed, h.sess.ended)
	}
	if b, _ := os.ReadFile(h.audit); !strings.Contains(string(b), `"class":"write"`) || !strings.Contains(string(b), `"profile":"dev"`) ||
		!strings.Contains(string(b), `"--sql=sha256:`) || strings.Contains(string(b), "UPDATE t") {
		t.Errorf("audit %s", b)
	}
}

func TestQueryRunTransaction(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		result     query.Result
		ended      []bool
		outcome    string
		exit       int
	}{
		{"rollback", "rollback", query.Result{Tx: query.TxActive}, []bool{false}, "rolled-back", 0},
		{"commit", "commit", query.Result{Tx: query.TxActive}, []bool{true}, "committed", 0},
		{"commit after an error", "commit", query.Result{Tx: query.TxFailed, Stopped: true, Messages: []query.Message{
			{Text: "ERROR: duplicate key", IsError: true, Line: 2,
				Err: &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: "23505", Message: "duplicate key", Detail: "Key (id)=(1) already exists."}},
		}}, []bool{false}, "rolled-back", 5},
		{"ended by the script", "commit", query.Result{Tx: query.TxIdle}, nil, "ended-by-script", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newQueryHarness(t)
			h.sess.result = tc.result
			r := h.run(t, "", "query", "run", "-p", "dev", "--sql", "INSERT INTO t VALUES (1)", "--allow", "write",
				"--transaction", tc.mode, "-o", "json")
			if r.exit != tc.exit {
				t.Fatalf("exit %d, want %d\n%s", r.exit, tc.exit, r.stdout)
			}
			if len(h.sess.sent) == 0 || h.sess.sent[0] != "BEGIN" {
				t.Errorf("sent %q", h.sess.sent)
			}
			if !equalBools(h.sess.ended, tc.ended) {
				t.Errorf("ended %v, want %v", h.sess.ended, tc.ended)
			}
			env := envelope(t, r.stdout)
			if got := env["data"].(map[string]any)["transaction"]; got != tc.outcome {
				t.Errorf("transaction %v, want %s", got, tc.outcome)
			}
			if tc.name == "commit after an error" {
				e := firstError(t, env)
				if e["code"] != "SQL_ERROR" || e["sqlState"] != "23505" || e["line"] != float64(2) ||
					e["detail"] != "Key (id)=(1) already exists." {
					t.Errorf("error %v", e)
				}
			}
		})
	}
}

// A lost connection says what is known of the script's changes: a wrapped run's
// were rolled back, unless it was the COMMIT that got no answer.
func TestQueryRunConnectionLost(t *testing.T) {
	lost := query.Result{SessionLost: true, Messages: []query.Message{{Text: "unexpected EOF", IsError: true}}}
	for _, tc := range []struct {
		name, mode string
		result     query.Result
		endErr     error
		outcome    any
		hint       string
	}{
		{"plain", "auto", lost, nil, nil, "check the data before running it again"},
		{"wrapped", "commit", lost, nil, "rolled-back", "nothing the script changed was kept"},
		{"in the COMMIT", "commit", query.Result{Tx: query.TxActive}, fmt.Errorf("%w: EOF", query.ErrCommitUnknown), "unknown", "check the data"},
	} {
		h := newQueryHarness(t)
		h.sess.result, h.sess.endErr = tc.result, tc.endErr
		r := h.run(t, "", "query", "run", "-p", "dev", "--sql", "INSERT INTO t VALUES (1)", "--allow", "write",
			"--transaction", tc.mode, "-o", "json")
		env := envelope(t, r.stdout)
		e := firstError(t, env)
		data, _ := env["data"].(map[string]any)
		if hint, _ := e["hint"].(string); r.exit != 3 || e["code"] != "CONNECTION_FAILED" || data["transaction"] != tc.outcome || !strings.Contains(hint, tc.hint) {
			t.Errorf("%s: exit %d, transaction %v, error %v", tc.name, r.exit, data["transaction"], e)
		}
	}
}

func equalBools(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestQueryRunPermissionDenied(t *testing.T) {
	h := newQueryHarness(t)
	h.sess.result = query.Result{Messages: []query.Message{{Text: "ERROR: permission denied", IsError: true,
		Err: &pgconn.PgError{Severity: "ERROR", Code: "42501", Message: "permission denied for table t"}}}}
	r := h.run(t, "", "query", "run", "-p", "dev", "--sql", "SELECT * FROM t")
	if r.exit != 9 || !strings.Contains(r.stdout, "ERROR_CODE: PERMISSION_DENIED\nSQLSTATE: 42501") {
		t.Errorf("exit %d\n%s", r.exit, r.stdout)
	}
}

func TestQueryRunConnectFailures(t *testing.T) {
	h := newQueryHarness(t)
	for _, tc := range []struct {
		err  error
		exit int
	}{
		{&pgconn.PgError{Code: "28P01", Message: "password authentication failed"}, 4},
		{&pgconn.PgError{Code: "3D000", Message: "database does not exist"}, 8},
		{errors.New("connection refused"), 3},
	} {
		d := h.deps(t)
		d.Connect = func(context.Context, config.Connection, db.Role) (*db.ServerConn, error) { return nil, tc.err }
		var stdout, stderr bytes.Buffer
		exit := run(context.Background(), newCommandTree(d), []string{"query", "run", "-p", "dev", "-Q", "SELECT 1"},
			Env{Stdout: &stdout, Stderr: &stderr, Getenv: func(string) string { return "" }})
		if exit != tc.exit || !strings.Contains(stdout.String(), "SERVER: db1:5433\nDATABASE: app") {
			t.Errorf("%v: exit %d, want %d\n%s", tc.err, exit, tc.exit, stdout.String())
		}
	}
}

func TestRowsOnlyFormatsSummaryOnStderr(t *testing.T) {
	h := newQueryHarness(t)
	h.sess.sets = [][][]string{{{"1", "=x"}}}
	h.sess.result = query.Result{Messages: []query.Message{{Text: "SELECT 1", Tag: "SELECT 1"}}}
	r := h.run(t, "", "query", "run", "-p", "dev", "--sql", "SELECT 1, '=x'", "-o", "csv", "--csv-neutralize-formulas")
	if r.exit != 0 || r.stdout != "a,b\n1,'=x\n" || !strings.Contains(r.stderr, "STATUS: OK") {
		t.Errorf("exit %d\nstdout %q\nstderr %q", r.exit, r.stdout, r.stderr)
	}
}

func TestQueryRunParams(t *testing.T) {
	const stmt = "SELECT * FROM t WHERE id = $1 AND d >= $2"
	for _, tc := range []struct {
		name   string
		sql    string
		params []string
		exit   int
		want   string
		sent   bool
	}{
		{"bound", stmt, []string{"1=42:int4", "$2=2026-01-02 10:00:00.5+01:timestamptz"}, 0, "", true},
		{"no equals", stmt, []string{"42:int4"}, 2, "no '='", false},
		{"no type", stmt, []string{"1=42"}, 2, "no ':type'", false},
		{"bad number", stmt, []string{"0=1:int4"}, 2, "not a parameter number", false},
		{"typmod", stmt, []string{"1=1:numeric(9,2)", "2=2026-01-02:date"}, 2, "no length, precision or scale", false},
		{"twice", stmt, []string{"1=1:int4", "$1=2:int4"}, 2, "$1 given more than once", false},
		{"two statements", "SELECT $1; SELECT 2", []string{"1=1:int4"}, 2, "one statement; this one has 2", false},
		{"unused", "SELECT $1", []string{"1=1:int4", "2=1:int4"}, 2, "$2 is not in the script", false},
		{"missing", stmt, []string{"1=1:int4"}, 2, "uses $2 but no --param", false},
		{"in a literal", "SELECT '$2', $1", []string{"1=1:int4"}, 0, "", true},
		{"unknown type", "SELECT $1", []string{"1=1:nope"}, 8, `type "nope" does not exist`, false},
		{"DateStyle date", stmt, []string{"1=1:int4", "2=01/02/2026:date"}, 2, `"01/02/2026" is read by the session's DateStyle`, false},
		{"date array", "SELECT $1", []string{"1={2026-01-02,02.01.2026}:date[]"}, 2, `"02.01.2026"`, false},
		{"money", "SELECT $1", []string{"1=12.50:money"}, 2, "lc_monetary", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newQueryHarness(t)
			h.sess.types = map[string]query.ParamType{
				"int4":        {OID: 23, Name: "integer"},
				"date":        {OID: 1082, Name: "date", Dates: true},
				"date[]":      {OID: 1182, Name: "date[]", Dates: true},
				"timestamptz": {OID: 1184, Name: "timestamp with time zone", Dates: true},
				"money":       {OID: 790, Name: "money", Money: true},
			}
			argv := []string{"query", "run", "-p", "dev", "--sql", tc.sql}
			for _, p := range tc.params {
				argv = append(argv, "--param", p)
			}
			r := h.run(t, "", argv...)
			if r.exit != tc.exit || !strings.Contains(r.stdout, tc.want) {
				t.Fatalf("exit %d, want %d and %q\n%s", r.exit, tc.exit, tc.want, r.stdout)
			}
			if sent := len(h.sess.sent) > 0; sent != tc.sent || (sent && h.sess.opts != 1) {
				t.Errorf("sent %q with %d options", h.sess.sent, h.sess.opts)
			}
			if b, _ := os.ReadFile(h.audit); strings.Contains(string(b), "42:int4") {
				t.Errorf("audit holds a parameter value: %s", b)
			}
		})
	}
}

// --max-rows-affected: what the counts cannot show is refused before
// connecting, or on the server before the script is sent; within the limit
// the wrapping transaction commits, over it it rolls back.
func TestQueryRunMaxRowsAffected(t *testing.T) {
	const created = "CREATE TEMP TABLE w (a int); INSERT INTO w SELECT 1"
	tag := func(tags ...string) query.Result {
		r := query.Result{Tx: query.TxActive}
		for _, s := range tags {
			r.Messages = append(r.Messages, query.Message{Text: s, Tag: s})
		}
		return r
	}
	for _, tc := range []struct {
		name, sql, limit string
		extra            []string
		result           query.Result
		exit             int
		want             string
		sent             bool
		ended            []bool
	}{
		{"within", created, "3", nil, tag("INSERT 0 1", "UPDATE 2"), 0, "MAX_ROWS_AFFECTED: 3\nTRANSACTION: committed", true, []bool{true}},
		{"over", created, "2", nil, tag("INSERT 0 1", "UPDATE 2"), 7, "3 rows affected, over --max-rows-affected 2", true, []bool{false}},
		{"zero", "SELECT 1", "0", nil, tag("SELECT 1"), 0, "TRANSACTION: committed", true, []bool{true}},
		{"rollback asked", created, "3", []string{"--transaction", "rollback"}, tag("INSERT 0 1"), 0, "TRANSACTION: rolled-back", true, []bool{false}},
		{"negative", created, "-1", nil, query.Result{}, 2, "-1 is negative", false, nil},
		{"uncounted", "TRUNCATE t", "9", nil, query.Result{}, 7, "cannot count every row", false, nil},
		{"dry run", "DO 'x'", "9", []string{"--dry-run"}, query.Result{}, 7, "cannot count every row", false, nil},
		{"view", "DELETE FROM v", "9", nil, query.Result{}, 7, "DELETE v (line 1): app.v is a view", false, nil},
		{"unknown", "DELETE FROM nope", "9", nil, query.Result{}, 7, "no table by that name in database", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newContextFake()
			c.extra = func(f *pgmotest.Fake) {
				f.Database(pgmotest.DefaultDatabase).On(") AS o(cls, catalog, oid, type, schema, name, tbl, member)", func(q pgmotest.Query) pgmotest.Result {
					r := pgmotest.Result{Types: searchRowTypes}
					if q.Arg(0) == "v" {
						r.Rows = [][]any{searchRow(10, "view", "app", "v", "", "app.v")}
					}
					return r
				})
			}
			h := newQueryHarness(t)
			h.sess.result = tc.result
			argv := append([]string{"query", "run", "--server", "h", "--allow", "ddl", "--sql", tc.sql, "--max-rows-affected=" + tc.limit}, tc.extra...)
			r := runTree(t, context.Background(), newCommandTree(c.deps(t, h)), argv...)
			if r.exit != tc.exit || !strings.Contains(r.stdout, tc.want) {
				t.Fatalf("exit %d, want %d and %q\n%s", r.exit, tc.exit, tc.want, r.stdout)
			}
			if (len(h.sess.sent) > 0) != tc.sent || !slices.Equal(h.sess.ended, tc.ended) {
				t.Errorf("sent %q ended %v; want sent %v, ended %v", h.sess.sent, h.sess.ended, tc.sent, tc.ended)
			}
		})
	}
}
