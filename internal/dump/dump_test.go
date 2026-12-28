package dump

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/pgmo"
)

func TestParseVersion(t *testing.T) {
	for _, tc := range []struct {
		in           string
		major, minor int
		str          string
	}{
		{"pg_dump (PostgreSQL) 18.7 (Ubuntu 18.7-0ubuntu0.26.04.1)\n", 18, 7, "pg_dump 18.7"},
		{"pg_dump (PostgreSQL) 15.20", 15, 20, "pg_dump 15.20"},
		{"pg_dump (PostgreSQL) 19devel", 19, 0, "pg_dump 19devel"},
		{"pg_dump (PostgreSQL) 19beta1", 19, 0, "pg_dump 19beta1"},
	} {
		c, err := parseVersion(tc.in)
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if c.Major != tc.major || c.Minor != tc.minor || c.String() != tc.str {
			t.Errorf("%q: got %d.%d %q, want %d.%d %q", tc.in, c.Major, c.Minor, c.String(), tc.major, tc.minor, tc.str)
		}
	}
	if _, err := parseVersion("pg_dump 18"); err == nil {
		t.Error("a line without (PostgreSQL) parsed")
	}
}

// A client dumps its own major and older; a newer server is refused, naming
// the version to install.
func TestCheckServer(t *testing.T) {
	c := &Client{Major: 17, Minor: 2, Version: "17.2"}
	for _, v := range []pgmo.ServerVersion{150004, 170000, 170009} {
		if err := c.CheckServer(v); err != nil {
			t.Errorf("%d: %v", v, err)
		}
	}
	err := c.CheckServer(180001)
	if err == nil || !strings.Contains(err.Error(), "install pg_dump 18") {
		t.Errorf("18.1 on a 17 client: %v", err)
	}
	r := &Client{Tool: PgRestore, Major: 16, Version: "16.4"}
	err = r.CheckServer(170000)
	if err == nil || err.Error() != "pg_restore 16.4 cannot restore into a PostgreSQL 17 server: install pg_restore 17 or later" {
		t.Errorf("17 on a 16 pg_restore: %v", err)
	}
	a := &Client{Tool: PgDumpAll, Major: 15, Version: "15.2"}
	if err := a.CheckServer(180000); err == nil || !strings.Contains(err.Error(), "pg_dumpall 15.2 cannot dump") {
		t.Errorf("18 on a 15 pg_dumpall: %v", err)
	}
}

// fakeTool writes an executable script in dir printing tool's version line.
func fakeTool(t *testing.T, dir string, tool Tool, version string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fakes")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, string(tool))
	script := "#!/bin/sh\necho '" + string(tool) + " (PostgreSQL) " + version + "'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// withInstallDirs points installDirs at patterns for the test's own tree.
func withInstallDirs(t *testing.T, pats ...string) {
	t.Helper()
	saved := installDirs
	installDirs = func() []string { return pats }
	t.Cleanup(func() { installDirs = saved })
}

// A configured directory is the only place looked: its tool is found
// whatever PATH holds, and one missing there is not looked for elsewhere.
func TestFindInConfiguredDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "bin18")
	path := fakeTool(t, dir, PgRestore, "18.1")
	fakeTool(t, filepath.Join(root, "onpath"), PgDump, "18.1")
	t.Setenv("PATH", filepath.Join(root, "onpath"))
	withInstallDirs(t)

	c, err := Find(context.Background(), PgRestore, dir)
	if err != nil || c.Path != path || c.Tool != PgRestore || c.Major != 18 || c.String() != "pg_restore 18.1" {
		t.Fatalf("Find = %+v, %v", c, err)
	}
	_, err = Find(context.Background(), PgDump, dir)
	var nf *NotFoundError
	if !errors.As(err, &nf) || !errors.Is(err, ErrNotFound) || nf.Dir != dir || !strings.Contains(err.Error(), dir) {
		t.Errorf("pg_dump missing from the directory: %v", err)
	}
}

// PATH comes first; without the tool there, the usual install directories,
// the newest major version first (18 before 9, numerically).
func TestFindOnPathThenInstallDirs(t *testing.T) {
	root := t.TempDir()
	onPath := fakeTool(t, filepath.Join(root, "onpath"), PgDump, "16.3")
	for _, v := range []string{"9", "18", "17"} {
		fakeTool(t, filepath.Join(root, "lib", v, "bin"), PgDumpAll, v+".2")
	}
	fakeTool(t, filepath.Join(root, "lib", "18", "bin"), PgDump, "18.2")
	t.Setenv("PATH", filepath.Join(root, "onpath"))
	withInstallDirs(t, filepath.Join(root, "lib", "*", "bin"))

	if c, err := Find(context.Background(), PgDump, ""); err != nil || c.Path != onPath || c.Major != 16 {
		t.Errorf("pg_dump = %+v, %v; want PATH's 16", c, err)
	}
	if c, err := Find(context.Background(), PgDumpAll, ""); err != nil || c.Major != 18 ||
		c.Path != filepath.Join(root, "lib", "18", "bin", "pg_dumpall") {
		t.Errorf("pg_dumpall = %+v, %v; want the installed 18", c, err)
	}
	_, err := Find(context.Background(), PgRestore, "")
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "pg_restore was not found on PATH") {
		t.Errorf("pg_restore nowhere: %v", err)
	}
}

// Recheck reads the version again: a client replaced since Find by an
// older one is refused before it runs.
func TestRecheckReadsTheVersionAgain(t *testing.T) {
	dir := t.TempDir()
	fakeTool(t, dir, PgDump, "18.1")
	withInstallDirs(t)
	c, err := Find(context.Background(), PgDump, dir)
	if err != nil {
		t.Fatal(err)
	}
	fakeTool(t, dir, PgDump, "16.9")
	err = c.Recheck(context.Background(), 180000)
	if c.Major != 16 || err == nil || !strings.Contains(err.Error(), "pg_dump 16.9 cannot dump a PostgreSQL 18 server") {
		t.Errorf("after a downgrade: %+v, %v", c, err)
	}
	os.Remove(filepath.Join(dir, "pg_dump"))
	if err := c.Recheck(context.Background(), 180000); err == nil {
		t.Error("a removed client passed")
	}
}

func TestGlobMajor(t *testing.T) {
	for _, tc := range []struct {
		pat, path string
		want      int
	}{
		{"/usr/lib/postgresql/*/bin", "/usr/lib/postgresql/18/bin", 18},
		{"/usr/pgsql-*/bin", "/usr/pgsql-9/bin", 9},
		{"/opt/homebrew/opt/postgresql@*/bin", "/opt/homebrew/opt/postgresql@17/bin", 17},
		{"/Applications/Postgres.app/Contents/Versions/*/bin", "/Applications/Postgres.app/Contents/Versions/16.4/bin", 16},
		{"/Applications/Postgres.app/Contents/Versions/*/bin", "/Applications/Postgres.app/Contents/Versions/latest/bin", 0},
	} {
		if got := globMajor(tc.pat, tc.path); got != tc.want {
			t.Errorf("globMajor(%q) = %d, want %d", tc.path, got, tc.want)
		}
	}
}

// The password never reaches the command line nor the environment: it is
// in a password file the connection names, which wins over the user's own
// PGPASSFILE and PGPASSWORD. The runtime parameters (which libpq would
// refuse as keywords) are left out, the application name is the tool's.
func TestCommand(t *testing.T) {
	t.Setenv("PGPASSWORD", "stale")
	t.Setenv("PGSERVICEFILE", "/home/u/services.conf")
	c := &Client{Tool: PgRestore, Path: "/fake/pg_restore"}
	co := pgmo.ConnectionOptions{Host: "h1", Port: 5418, Database: "other db", User: "u", Password: "s3cret pw",
		Service: "pg18", ApplicationName: "pgMS", Params: map[string]string{"search_path": "app"},
		ConnString: "passfile=/home/u/.pgpass sslcertmode=allow"}
	cmd, files, err := c.command(context.Background(), co, []string{"--list", "x.dump"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cmd.Args, " ")
	if strings.Contains(joined, "s3cret") || strings.Contains(joined, "password=") {
		t.Fatalf("password on the command line: %s", joined)
	}
	if cmd.Args[0] != c.Path || !strings.HasPrefix(cmd.Args[1], "--dbname=") ||
		!slices.Equal(cmd.Args[2:], []string{"--no-password", "--list", "x.dump"}) {
		t.Errorf("args %q", cmd.Args)
	}
	for _, want := range []string{"host=h1", "port=5418", "dbname='other db'", "user=u", "service=pg18",
		"application_name='pgMS - pg_restore'", "sslcertmode=allow"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s: %s", want, joined)
		}
	}
	if strings.Contains(joined, "search_path") {
		t.Errorf("runtime parameter passed as a keyword: %s", joined)
	}
	// The last passfile is the run's own: libpq takes the last of a
	// repeated keyword.
	i := strings.LastIndex(joined, "passfile=")
	path, _, _ := strings.Cut(strings.Trim(joined[i+len("passfile="):], "'"), "'")
	if b, err := os.ReadFile(path); err != nil || string(b) != "*:*:*:*:s3cret pw\n"+ownerLine(os.Getpid()) {
		t.Errorf("password file %s = %q, %v", path, b, err)
	}
	for _, kv := range cmd.Env {
		if strings.Contains(kv, "s3cret") || strings.HasPrefix(kv, "PGPASSWORD=") {
			t.Errorf("in the environment: %s", kv)
		}
	}
	if !slices.Contains(cmd.Env, "PGSERVICEFILE=/home/u/services.conf") {
		t.Error("the environment was not passed on")
	}
	files.remove()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("password file left behind: %v", err)
	}

	// A password inside the connection string is moved out of it too.
	cmd, files, err = c.command(context.Background(),
		pgmo.ConnectionOptions{ConnString: "postgres://u:s3cret@h1/db"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer files.remove()
	if joined := strings.Join(cmd.Args, " "); strings.Contains(joined, "s3cret") || !strings.Contains(joined, "passfile=") {
		t.Errorf("args %q", cmd.Args)
	}

	// With none, libpq resolves it as pgMS's connection did: the service,
	// PGPASSWORD, ~/.pgpass — no file of the run's own.
	cmd, files, err = c.command(context.Background(), pgmo.ConnectionOptions{Service: "pg18"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer files.remove()
	if joined := strings.Join(cmd.Args, " "); strings.Contains(joined, "passfile") || !slices.Contains(cmd.Env, "PGPASSWORD=stale") {
		t.Errorf("args %q, PGPASSWORD dropped: %v", cmd.Args, !slices.Contains(cmd.Env, "PGPASSWORD=stale"))
	}

	// A key passphrase would have to go on the command line: refused.
	_, _, err = c.command(context.Background(), pgmo.ConnectionOptions{Host: "h1", ConnString: "sslpassword=k3y"}, nil)
	if err == nil || strings.Contains(err.Error(), "k3y") || !strings.Contains(err.Error(), "sslpassword") {
		t.Errorf("sslpassword: %v", err)
	}
}

// A password in the service's entry would beat the password file: a run with a
// password of its own reads a copy of the entry without it, removed after. One
// without reads the user's file.
func TestCommandServicePassword(t *testing.T) {
	file := filepath.Join(t.TempDir(), "services.conf")
	if err := os.WriteFile(file, []byte("[other]\npassword=o\n\n[svc]\r\nhost=h1\r\n# mine\r\npassword=stale\r\nuser=u\r\n[last]\nport=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGSERVICEFILE", file)
	c := &Client{Tool: PgDump, Path: "/fake/pg_dump"}
	serviceFile := func(co pgmo.ConnectionOptions) (string, runFiles) {
		t.Helper()
		cmd, files, err := c.command(context.Background(), co, nil)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, kv := range cmd.Env {
			if p, ok := strings.CutPrefix(kv, "PGSERVICEFILE="); ok {
				paths = append(paths, p)
			}
		}
		if len(paths) != 1 {
			t.Fatalf("PGSERVICEFILE %q", paths)
		}
		return paths[0], files
	}

	check := func(co pgmo.ConnectionOptions) {
		t.Helper()
		path, files := serviceFile(co)
		if b, err := os.ReadFile(path); err != nil || string(b) != "[svc]\nhost=h1\n# mine\nuser=u\n"+ownerLine(os.Getpid()) {
			t.Errorf("service file %s = %q, %v", path, b, err)
		}
		files.remove()
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("service file left behind: %v", err)
		}
	}
	check(pgmo.ConnectionOptions{Service: "svc", Password: "typed"})
	check(pgmo.ConnectionOptions{ConnString: "service=svc password=typed"})

	for _, co := range []pgmo.ConnectionOptions{
		{Service: "svc"},                     // the entry's password is the one to use
		{Service: "last", Password: "typed"}, // none to leave out
		{Service: "gone", Password: "typed"}, // libpq's to refuse
		{Host: "h1", Password: "typed"},      // no service
	} {
		path, files := serviceFile(co)
		files.remove()
		if path != file {
			t.Errorf("%+v: service file %s, want the user's", co, path)
		}
	}
	t.Setenv("PGSERVICE", "svc")
	check(pgmo.ConnectionOptions{Password: "typed"})
}

// Script's arguments for each content, the privileges and the tables.
func TestScriptArgs(t *testing.T) {
	for _, c := range []struct {
		o    ScriptOptions
		want []string
	}{
		{ScriptOptions{Schema: true}, []string{"--schema-only", "--encoding=UTF8"}},
		{ScriptOptions{Schema: true, NoPrivileges: true}, []string{"--schema-only", "--encoding=UTF8", "--no-privileges"}},
		{ScriptOptions{Data: true}, []string{"--data-only", "--inserts", "--encoding=UTF8"}},
		{ScriptOptions{Schema: true, Data: true}, []string{"--inserts", "--encoding=UTF8"}},
		{ScriptOptions{Data: true, Tables: []string{TablePattern("S.x", `a*"b`), TablePattern("public", "t")}},
			[]string{"--data-only", "--inserts", "--encoding=UTF8", "--strict-names",
				`--table="S.x"."a*""b"`, `--table="public"."t"`}},
	} {
		if got := scriptArgs(c.o); !slices.Equal(got, c.want) {
			t.Errorf("scriptArgs(%+v) = %q, want %q", c.o, got, c.want)
		}
	}
}

func TestQuoteValue(t *testing.T) {
	if got := quoteValue(`C:\Users\Jo O'Neil\x`); got != `'C:\\Users\\Jo O\'Neil\\x'` {
		t.Errorf("got %s", got)
	}
}

// The password file matches everything, escapes what libpq unescapes, and
// only its owner reads it.
func TestPassFile(t *testing.T) {
	if got := passFileLine(`a:b\c`); got != `*:*:*:*:a\:b\\c`+"\n" {
		t.Errorf("line = %q", got)
	}
	path, err := writePassFile("pw")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "*:*:*:*:pw\n"+ownerLine(os.Getpid()) {
		t.Errorf("file = %q, %v", b, err)
	}
	if fi, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("mode = %v, %v", fi.Mode(), err)
	}
}

func TestStripRestrict(t *testing.T) {
	in := "--\n-- PostgreSQL database dump\n--\n\n\\restrict AbC123\n\nSET x = 1;\n\\unrestrict AbC123\n\n"
	want := "--\n-- PostgreSQL database dump\n--\n\n\nSET x = 1;\n\n"
	if got := StripRestrict(in); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// A line merely mentioning it inside a function body is not at a line
	// start and stays.
	body := "SELECT '\\restrict x';\n"
	if got := StripRestrict(body); got != body {
		t.Errorf("got %q", got)
	}
	// Nor is one that starts a line there: it has not pg_dump's key. The dump of
	// an older pg_dump has no line of its own.
	body = "CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$ SELECT '\n\\restrict k\n\\unrestrict k\n' $$;\n"
	head := "--\n-- PostgreSQL database dump\n--\n\n"
	if got, want := StripRestrict(head+"\\restrict AbC123\n\n"+body+"\\unrestrict AbC123\n\n"), head+"\n"+body+"\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := StripRestrict(head + body); got != head+body {
		t.Errorf("without a key: got %q", got)
	}
}
