package cli

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo/pgmotest"
)

// dbWriteFake is contextFake recording the database statements; refuse is
// the SQLSTATE the server answers them with.
func dbWriteFake(sent *[]string, refuse string) *contextFake {
	c := newDBFake()
	c.extra = func(f *pgmotest.Fake) {
		exec := func(q pgmotest.Query) pgmotest.Result {
			if refuse != "" {
				return pgmotest.Result{Err: &pgconn.PgError{Code: refuse, Message: "refused"}}
			}
			*sent = append(*sent, q.Text)
			return pgmotest.Result{Tag: "OK"}
		}
		f.OnExec("ALTER DATABASE", exec)
		f.OnExec("CREATE DATABASE", exec)
		f.OnExec("DROP DATABASE", exec)
	}
	return c
}

func TestDBWrite(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want []string
		exit int
	}{
		{[]string{"set", "secret", "--option", "connection_limit=5", "--option", "IS_TEMPLATE=on",
			"--reset", "myext.flag"}, []string{
			"ALTER DATABASE secret WITH CONNECTION LIMIT = 5",
			"ALTER DATABASE secret WITH IS_TEMPLATE = true",
			`ALTER DATABASE secret RESET "myext.flag"`}, 0},
		// Not in pg_settings, but the server stores them.
		{[]string{"set", "secret", "--parameter", "ROLE=app", "--reset", "session_authorization"}, []string{
			`ALTER DATABASE secret SET role = 'app'`, `ALTER DATABASE secret RESET session_authorization`}, 0},
		{[]string{"drop", "secret", "--confirm", "secret", "--close-connections"},
			[]string{"DROP DATABASE secret WITH (FORCE)"}, 0},
		// Refused before anything is sent.
		{[]string{"drop", "secret", "--confirm", "Secret"}, nil, 7},
		{[]string{"drop", "template0", "--confirm", "template0"}, nil, 7},
		{[]string{"drop", "gone", "--confirm", "gone"}, nil, 8},
		{[]string{"create", "secret"}, nil, 2},
		{[]string{"create", "new", "--template", "gone"}, nil, 8},
		{[]string{"create", "new", "--owner", ""}, nil, 2},
		{[]string{"set", "secret"}, nil, 2},
		{[]string{"set", "secret", "--option", "IS_TEMPLATE=maybe"}, nil, 2},
		{[]string{"set", "secret", "--option", "CONNECTION_LIMIT=-2"}, nil, 2},
		{[]string{"set", "secret", "--option", "ENCODING=UTF8"}, nil, 2},
		{[]string{"set", "secret", "--reset", "a.b", "--parameter", "A.B=1"}, nil, 2},
	} {
		var sent []string
		argv := append([]string{"db"}, c.argv...)
		exit, env := runServer(t, dbWriteFake(&sent, ""), append(argv, "--server", "db1", "--allow", "admin")...)
		if exit != c.exit || !slices.Equal(sent, c.want) {
			t.Errorf("%q: exit %d, sent %q; want %d, %q\n%v", c.argv, exit, sent, c.exit, c.want, env["errors"])
		}
	}
}

// A database in use is BLOCKED, and a dry run sends nothing.
func TestDBDropInUseAndDryRun(t *testing.T) {
	var sent []string
	exit, env := runServer(t, dbWriteFake(&sent, "55006"),
		"db", "drop", "secret", "--confirm", "secret", "--server", "db1", "--allow", "admin")
	if exit != 7 {
		t.Errorf("in use: exit %d, %v", exit, env["errors"])
	}
	exit, env = runServer(t, dbWriteFake(&sent, ""),
		"db", "create", "new", "--template", "template0", "--connection-limit", "3", "--server", "db1", "--allow", "admin", "--dry-run")
	data, _ := env["data"].(map[string]any)
	if exit != 0 || len(sent) != 0 || data["sql"] != "CREATE DATABASE new WITH TEMPLATE = template0 CONNECTION LIMIT = 3;\n" ||
		data["connectionLimit"] != "3" {
		t.Errorf("dry run: exit %d, sent %q, %v", exit, sent, env)
	}
}
