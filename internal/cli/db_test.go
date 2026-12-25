package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/slicex"
)

// newDBFake is contextFake with sizes and space: postgres and unlisted
// sized, secret's size refused (no CONNECT, and pg_read_all_stats is not
// what the fake's size read checks); space read in postgres and unlisted.
func newDBFake() *contextFake {
	c := newContextFake()
	c.sizes = map[string]int64{"postgres": 8 << 20, "unlisted": 3 << 20, "template0": 7 << 20}
	c.space = map[string][]any{
		"postgres": {int64(8 << 20), int64(5 << 20), int64(2 << 20), int64(512 << 10)},
		"unlisted": {int64(3 << 20), int64(1 << 20), int64(1 << 20), int64(0)},
	}
	return c
}

func TestDBList(t *testing.T) {
	exit, env := runServer(t, newDBFake(), "db", "list", "-p", "dev")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	// name oid owner encoding provider collate ctype locale tablespace
	// limit allow template invalid can_connect size comment.
	want := []string{
		"[postgres 16390 postgres UTF8 libc C.UTF-8 C.UTF-8 <nil> pg_default -1 true false false true 8.00 <nil>]",
		"[secret 16390 postgres UTF8 libc C.UTF-8 C.UTF-8 <nil> pg_default -1 true false false false <nil> <nil>]",
		// Created after the privileges were read: can_connect unknown.
		"[unlisted 16390 postgres UTF8 libc C.UTF-8 C.UTF-8 <nil> pg_default -1 true false false <nil> 3.00 <nil>]",
	}
	if got := setRows(t, env); !slices.Equal(got, want) {
		t.Errorf("rows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if w := warnings(env); len(w) != 1 || !strings.Contains(w[0], "Size not read for secret") ||
		!strings.Contains(w[0], "pg_read_all_stats") {
		t.Errorf("warnings %v", w)
	}

	_, env = runServer(t, newDBFake(), "db", "list", "-p", "dev", "--include-templates")
	names := slicex.Map(setRows(t, env), func(r string) string { return strings.Fields(strings.Trim(r, "[]"))[0] })
	if !slices.Equal(names, []string{"postgres", "secret", "template0", "unlisted"}) {
		t.Errorf("--include-templates: %v", names)
	}
}

func TestDBInfo(t *testing.T) {
	exit, env := runServer(t, newDBFake(), "db", "info", "postgres", "-p", "dev")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	data := env["data"].(map[string]any)
	for k, want := range map[string]any{
		"name": "postgres", "localeProvider": "libc", "locale": nil, "canConnect": "true", "sizeMb": "8.00",
		"tablesMb": "5.00", "indexesMb": "2.00", "toastMb": "0.50", "otherMb": "0.50", "aclDefault": "true",
	} {
		if data[k] != want {
			t.Errorf("%s = %v, want %v", k, data[k], want)
		}
	}
	if w := warnings(env); len(w) != 0 {
		t.Errorf("warnings %v", w)
	}
	if got := contextSet(t, env, "privileges"); len(got) != 1 || got[0][0] != "PUBLIC" || got[0][1] != "CONNECT" {
		t.Errorf("privileges %v", got)
	}

	// No CONNECT: the record stands, the size and the space are named.
	exit, env = runServer(t, newDBFake(), "db", "info", "secret", "-p", "dev")
	if exit != 0 {
		t.Fatalf("secret: exit %d: %v", exit, env)
	}
	data = env["data"].(map[string]any)
	if data["canConnect"] != "false" || data["sizeMb"] != nil || data["tablesMb"] != nil {
		t.Errorf("secret: %v", data)
	}
	if w := warnings(env); len(w) != 2 || !strings.Contains(w[1], "lacks CONNECT") {
		t.Errorf("secret: warnings %v", w)
	}

	// The name matches exactly.
	if exit, env = runServer(t, newDBFake(), "db", "info", "Postgres", "-p", "dev"); exit != 8 {
		t.Errorf("Postgres: exit %d, want 8: %v", exit, env)
	}
}

func TestDBSpace(t *testing.T) {
	exit, env := runServer(t, newDBFake(), "db", "space", "--all", "-p", "dev", "--unit", "kb")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	want := []string{"[postgres 8192 5120 2048 512 512]", "[unlisted 3072 1024 1024 0 1024]"}
	if got := setRows(t, env); !slices.Equal(got, want) {
		t.Errorf("rows %v, want %v", got, want)
	}
	w := warnings(env)
	if len(w) != 2 || !strings.HasPrefix(w[0], "secret: space not read: the role lacks CONNECT") ||
		!strings.HasPrefix(w[1], "template0: space not read: it does not allow connections") {
		t.Errorf("warnings %v", w)
	}

	for _, tc := range []struct {
		args []string
		exit int
	}{
		{[]string{"secret"}, 9},
		{[]string{"template0"}, 8},
		{[]string{"nosuch"}, 8},
		{nil, 2},
		{[]string{"postgres", "--all"}, 2},
	} {
		if exit, env := runServer(t, newDBFake(), append([]string{"db", "space", "-p", "dev"}, tc.args...)...); exit != tc.exit {
			t.Errorf("%v: exit %d, want %d: %v", tc.args, exit, tc.exit, env)
		}
	}
}

func TestDBTableSizes(t *testing.T) {
	c := newDBFake()
	c.tableSizes = map[string][][]any{"unlisted": {
		{uint32(1), "app", "big", int64(1 << 20), int64(1 << 20), int64(2 << 20), int64(10), int64(0), int64(0), int64(0)},
		{uint32(2), "app", "many", int64(1 << 20), int64(0), int64(1 << 20), int64(1000), int64(0), int64(0), int64(0)},
		{uint32(3), "app", "fresh", int64(8192), int64(0), int64(8192), int64(-1), int64(0), int64(0), int64(0)},
	}}
	exit, env := runServer(t, c, "db", "table-sizes", "unlisted", "-p", "dev")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	want := []string{"[app big 10 2.00 1.00 1.00]", "[app many 1000 1.00 1.00 0.00]", "[app fresh <nil> 0.01 0.01 0.00]"}
	if got := setRows(t, env); !slices.Equal(got, want) {
		t.Errorf("rows\n%v\nwant\n%v", got, want)
	}

	_, env = runServer(t, c, "db", "table-sizes", "unlisted", "-p", "dev", "--sort-by", "rows", "--top", "2")
	if got := setRows(t, env); len(got) != 2 || !strings.Contains(got[0], "many") || !strings.Contains(got[1], "big") {
		t.Errorf("--sort-by rows --top 2: %v", got)
	}
	if exit, _ := runServer(t, c, "db", "table-sizes", "unlisted", "-p", "dev", "--top", "-1"); exit != 2 {
		t.Errorf("--top -1: exit %d, want 2", exit)
	}
}
