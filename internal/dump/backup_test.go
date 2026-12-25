package dump

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/radix29/pgmo"
)

func TestSplitPatterns(t *testing.T) {
	for in, want := range map[string][]string{
		"":                       nil,
		" , ,":                   nil,
		"public":                 {"public"},
		"public, sales ,app_*":   {"public", "sales", "app_*"},
		`"My,Schema", x`:         {`"My,Schema"`, "x"},
		`s.t, "Odd"."A,B" ,z.*`:  {"s.t", `"Odd"."A,B"`, "z.*"},
		`unterminated "a,b, c`:   {`unterminated "a,b, c`},
		"tab\tsep, newline\nend": {"tab\tsep", "newline\nend"},
	} {
		if got := SplitPatterns(in); !slices.Equal(got, want) {
			t.Errorf("SplitPatterns(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDumpArgs(t *testing.T) {
	c18 := &Client{Path: "/x/pg_dump", Major: 18, Minor: 7, Version: "18.7"}
	c15 := &Client{Path: "/x/pg_dump", Major: 15, Minor: 4, Version: "15.4"}
	for _, tc := range []struct {
		name string
		c    *Client
		o    DumpOptions
		want []string
		err  string
	}{
		{name: "custom default", c: c18, o: DumpOptions{Path: "a.dump"},
			want: []string{"--format=custom", "--file=F", "--verbose"}},
		{name: "directory jobs schema-only filters", c: c18,
			o: DumpOptions{Format: FormatDirectory, Path: "d", Jobs: 4, Contents: ContentsSchema,
				Schemas: []string{"public", " "}, ExcludeSchemas: []string{"tmp*"}, ExcludeTables: []string{`"Big"`}},
			want: []string{"--format=directory", "--file=F", "--jobs=4", "--schema-only", "--strict-names",
				"--schema=public", "--exclude-schema=tmp*", `--exclude-table="Big"`, "--verbose"}},
		// A pattern that matches nothing fails the dump (--strict-names).
		{name: "tables", c: c18, o: DumpOptions{Path: "a", Schemas: []string{" "}, Tables: []string{"public.t", "app.*"}},
			want: []string{"--format=custom", "--file=F", "--strict-names", "--table=public.t", "--table=app.*", "--verbose"}},
		{name: "exclusions alone", c: c18, o: DumpOptions{Path: "a", ExcludeTables: []string{"t"}},
			want: []string{"--format=custom", "--file=F", "--exclude-table=t", "--verbose"}},
		// pg_dump would leave the schemas out without a word.
		{name: "tables and schemas", c: c18, o: DumpOptions{Path: "a", Schemas: []string{"s"}, Tables: []string{"public.t"}},
			err: "ignores the schema patterns"},
		{name: "tables and excluded schemas", c: c18, o: DumpOptions{Path: "a", ExcludeSchemas: []string{"s"}, Tables: []string{"*.t"}},
			err: "ignores the schema patterns"},
		// pg_dump sends its patterns, UTF-8, in the encoding of the dump.
		{name: "a pattern past ASCII, LATIN1", c: c18, o: DumpOptions{Path: "a", ExcludeTableData: []string{"tablé"}, Encoding: "LATIN1"},
			want: []string{"--format=custom", "--file=F", "--exclude-table-data=tablé", "--encoding=UTF8", "--verbose"}},
		{name: "an ASCII pattern, LATIN1", c: c18, o: DumpOptions{Path: "a", ExcludeTables: []string{"t"}, Encoding: "LATIN1"},
			want: []string{"--format=custom", "--file=F", "--exclude-table=t", "--verbose"}},
		{name: "a pattern past ASCII, SQL_ASCII", c: c18, o: DumpOptions{Path: "a", ExcludeTables: []string{"é"}, Encoding: "SQL_ASCII"},
			want: []string{"--format=custom", "--file=F", "--exclude-table=é", "--verbose"}},
		{name: "one job is no flag", c: c18, o: DumpOptions{Format: FormatDirectory, Path: "d", Jobs: 1},
			want: []string{"--format=directory", "--file=F", "--verbose"}},
		{name: "plain data-only zstd", c: c18, o: DumpOptions{Format: FormatPlain, Path: "a.sql",
			Contents: ContentsData, Compression: CompressZstd},
			want: []string{"--format=plain", "--file=F", "--data-only", "--compress=zstd", "--verbose"}},
		{name: "15 none is level 0", c: c15, o: DumpOptions{Path: "a", Compression: CompressNone},
			want: []string{"--format=custom", "--file=F", "--compress=0", "--verbose"}},
		{name: "15 gzip is level 6", c: c15, o: DumpOptions{Format: FormatPlain, Path: "a", Compression: CompressGzip},
			want: []string{"--format=plain", "--file=F", "--compress=6", "--verbose"}},
		{name: "15 lz4", c: c15, o: DumpOptions{Path: "a", Compression: CompressLZ4}, err: "needs pg_dump 16"},
		{name: "tar compressed", c: c18, o: DumpOptions{Format: FormatTar, Path: "a", Compression: CompressGzip},
			err: "tar format cannot be compressed"},
		{name: "tar none", c: c18, o: DumpOptions{Format: FormatTar, Path: "a", Compression: CompressNone},
			want: []string{"--format=tar", "--file=F", "--compress=none", "--verbose"}},
		{name: "jobs on custom", c: c18, o: DumpOptions{Path: "a", Jobs: 2}, err: "directory format"},
		{name: "plain switches", c: c18, o: DumpOptions{Format: FormatPlain, Path: "a", Create: true, Clean: true, IfExists: true,
			NoOwner: true, NoPrivileges: true, ExcludeTableData: []string{"log*", " "}},
			want: []string{"--format=plain", "--file=F", "--create", "--clean", "--if-exists", "--no-owner", "--no-privileges",
				"--exclude-table-data=log*", "--verbose"}},
		{name: "sections", c: c18, o: DumpOptions{Path: "a", Contents: ContentsPostData, NoPrivileges: true},
			want: []string{"--format=custom", "--file=F", "--section=post-data", "--no-privileges", "--verbose"}},
		// pg_dump would leave them out without a word.
		{name: "owner in an archive", c: c18, o: DumpOptions{Path: "a", NoOwner: true}, err: "plain format"},
		{name: "if-exists alone", c: c18, o: DumpOptions{Format: FormatPlain, Path: "a", IfExists: true}, err: "needs --clean"},
		{name: "clean data", c: c18, o: DumpOptions{Format: FormatPlain, Path: "a", Clean: true, Contents: ContentsData}, err: "data-only"},
		{name: "unknown contents", c: c18, o: DumpOptions{Path: "a", Contents: 9}, err: "unknown contents"},
		{name: "no path", c: c18, o: DumpOptions{Path: " "}, err: "destination is required"},
		{name: "unknown compression", c: c18, o: DumpOptions{Path: "a", Compression: "brotli"}, err: "unknown compression"},
	} {
		got, err := tc.c.dumpArgs(tc.o, "F")
		switch {
		case tc.err != "":
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: err %v, want %q", tc.name, err, tc.err)
			}
		case err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case !slices.Equal(got, tc.want):
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

func TestFormatExt(t *testing.T) {
	for f, want := range map[Format]string{FormatCustom: ".dump", FormatDirectory: "", FormatTar: ".tar", FormatPlain: ".sql"} {
		if got := f.Ext(); got != want {
			t.Errorf("%s: %q", f, got)
		}
	}
}

func TestCommandLineHidesThePassword(t *testing.T) {
	c := &Client{Tool: PgRestore, Path: "/opt/pg 18/pg_dump", Major: 18}
	co := pgmo.ConnectionOptions{Host: "h1", Port: 5418, Database: "radu", User: "u", Password: "s3cret"}
	got, err := c.CommandLine(co, "sales db", DumpOptions{Path: "/tmp/my dump.dump", Schemas: []string{"app*"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "s3cret") || strings.Contains(got, "passfile") {
		t.Errorf("password shown: %s", got)
	}
	wants := []string{"'/opt/pg 18/pg_dump' ", "dbname='\\''sales db'\\''", "'pgMS - pg_dump'",
		"--no-password", "'--file=/tmp/my dump.dump'", "'--schema=app*'", "--verbose"}
	if runtime.GOOS == "windows" {
		wants = []string{`"/opt/pg 18/pg_dump" `, "dbname='sales db'", "'pgMS - pg_dump'",
			"--no-password", `"--file=/tmp/my dump.dump"`, "--schema=app*", "--verbose"}
	}
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s: %s", want, got)
		}
	}
}

func TestCheckDestination(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.dump")
	os.WriteFile(file, []byte("x"), 0o600)
	empty := filepath.Join(dir, "empty")
	os.Mkdir(empty, 0o700)
	full := filepath.Join(dir, "full")
	os.Mkdir(full, 0o700)
	os.WriteFile(filepath.Join(full, "toc.dat"), nil, 0o600)
	for _, tc := range []struct {
		o      DumpOptions
		exists bool
		err    string
	}{
		{o: DumpOptions{Path: filepath.Join(dir, "new.dump")}},
		{o: DumpOptions{Path: file}, exists: true},
		{o: DumpOptions{Path: empty}, exists: true, err: "is a folder"},
		{o: DumpOptions{Path: filepath.Join(dir, "nodir", "a.dump")}, err: "does not exist"},
		{o: DumpOptions{Format: FormatDirectory, Path: filepath.Join(dir, "newdir")}},
		{o: DumpOptions{Format: FormatDirectory, Path: empty}, exists: true},
		{o: DumpOptions{Format: FormatDirectory, Path: full}, exists: true, err: "not empty"},
		{o: DumpOptions{Format: FormatDirectory, Path: file}, exists: true, err: "is a file"},
		{o: DumpOptions{Path: ""}, err: "required"},
	} {
		exists, err := CheckDestination(tc.o)
		if exists != tc.exists || (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s %s: %v, %v", tc.o.Format, tc.o.Path, exists, err)
		}
	}
}

func TestReadVerbose(t *testing.T) {
	in := "pg_dump: reading schemas\n" +
		"pg_dump: warning: there are circular foreign-key constraints on this table:\n" +
		"pg_dump: dumping contents of table \"public.t\"\n" +
		"pg_dump: error: connection to server at \"h\", port 1 failed: Connection refused\n" +
		"\tIs the server running on that host and accepting TCP/IP connections?\n" +
		"pg_dump: hint: Consider using a full dump.\n"
	var lines, warnings []string
	m := readVerbose(strings.NewReader(in), PgDump, func(l string) { lines = append(lines, l) }, &warnings)
	if len(lines) != 5 || lines[0] != "reading schemas" || lines[2] != `dumping contents of table "public.t"` {
		t.Errorf("progress %q", lines)
	}
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], "there are circular") {
		t.Errorf("warnings %q", warnings)
	}
	want := `connection to server at "h", port 1 failed: Connection refused Is the server running on that host ` +
		"and accepting TCP/IP connections? hint: Consider using a full dump."
	if got := m.failure(); got != want {
		t.Errorf("failure\n got %q\nwant %q", got, want)
	}
	// No error line: the last lines say what happened.
	m = readVerbose(strings.NewReader("pg_dump: a\npg_dump: b\npg_dump: c\npg_dump: d\n"), PgDump, nil, &warnings)
	if got := m.failure(); got != "b c d" {
		t.Errorf("tail %q", got)
	}
}

// A line is cut to max bytes at a whole character, never its ending counted,
// and the next line starts where it should.
func TestReadLine(t *testing.T) {
	long := strings.Repeat("x", 9000)
	in := "abcd\r\n\nabcde\nabc\u00e9f\n" + long + "\nend"
	br := bufio.NewReader(strings.NewReader(in))
	for i, want := range []string{"abcd", "", "abcd\u2026", "abc\u2026", "xxxx\u2026", "end"} {
		if got, err := readLine(br, 4); got != want || err != nil {
			t.Errorf("line %d: %q, %v, want %q", i, got, err, want)
		}
	}
	if got, err := readLine(br, 4); got != "" || err != io.EOF {
		t.Errorf("at the end: %q, %v", got, err)
	}
}

// A read error is reported, and a restore whose messages were cut short is
// never one that only met benign errors.
func TestReadVerboseReadError(t *testing.T) {
	in := "pg_restore: error: could not execute query: ERROR:  unrecognized configuration parameter \"transaction_timeout\"\n" +
		"pg_restore: warning: errors ignored on restore: 1\n" +
		"pg_restore: creating TABLE \"public.t\"\n"
	var warnings []string
	m := readVerbose(io.MultiReader(strings.NewReader(in), iotest.ErrReader(errors.New("boom"))), PgRestore, nil, &warnings)
	if m.onlyBenign() {
		t.Error("only benign errors, of messages not read to the end")
	}
	if got := m.failure(); !strings.Contains(got, "creating TABLE") || !strings.HasSuffix(got, "could not be read to the end: boom)") {
		t.Errorf("failure %q", got)
	}
}

// fakeDump writes a pg_dump that reports 18.7, prints two verbose lines
// and writes "dumped" to its --file (a directory's toc.dat for -Fd), or,
// with fail, truncates its file, prints an error and exits 1.
func fakeDump(t *testing.T, fail bool) *Client {
	t.Helper()
	path := fakeTool(t, t.TempDir(), PgDump, "18.7")
	script := `#!/bin/sh
case "$1" in --version) echo 'pg_dump (PostgreSQL) 18.7'; exit 0;; esac
for a in "$@"; do
  case "$a" in --file=*) f="${a#--file=}";; --format=directory) d=1;; esac
done
echo 'pg_dump: reading schemas' >&2
echo 'pg_dump: dumping contents of table "public.t"' >&2
`
	if fail {
		script += `: > "$f"
echo 'pg_dump: error: query failed: ERROR:  permission denied for table t' >&2
exit 1
`
	} else {
		script += `if [ -n "$d" ]; then echo dumped > "$f/toc.dat"; else echo dumped > "$f"; fi
`
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Client{Tool: PgDump, Path: path, Major: 18, Minor: 7}
}

// A run writes a staging file renamed over the destination: the file is the
// tool's output, 0600, and nothing else is left in the folder.
func TestDumpWritesThroughAStagingFile(t *testing.T) {
	c := fakeDump(t, false)
	dir := t.TempDir()
	dest := filepath.Join(dir, "db.dump")
	os.WriteFile(dest, []byte("old"), 0o644)
	var lines []string
	res, err := c.Dump(context.Background(), pgmo.ConnectionOptions{Service: "x"}, 180000, "db",
		DumpOptions{Path: dest, Progress: func(l string) { lines = append(lines, l) }})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "dumped\n" || res.Bytes != 7 {
		t.Errorf("dest %q, %d bytes", b, res.Bytes)
	}
	if st, _ := os.Stat(dest); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if len(lines) != 2 || lines[1] != `dumping contents of table "public.t"` {
		t.Errorf("progress %q", lines)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("left in the folder: %v", entries)
	}

	// The directory format fills an empty directory that exists, or makes one.
	for _, d := range []string{filepath.Join(dir, "new"), filepath.Join(dir, "empty")} {
		if strings.HasSuffix(d, "empty") {
			os.Mkdir(d, 0o755)
		}
		if _, err := c.Dump(context.Background(), pgmo.ConnectionOptions{Service: "x"}, 180000, "db",
			DumpOptions{Format: FormatDirectory, Path: d, Jobs: 2}); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(d, "toc.dat")); string(b) != "dumped\n" {
			t.Errorf("%s: toc %q", d, b)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 3 {
		t.Errorf("left in the folder: %v", entries)
	}
}

// A failed run reports pg_dump's error and leaves the file it was to
// replace as it was, with no staging file behind.
func TestDumpFailureKeepsTheOldFile(t *testing.T) {
	c := fakeDump(t, true)
	dir := t.TempDir()
	dest := filepath.Join(dir, "db.dump")
	os.WriteFile(dest, []byte("old"), 0o644)
	_, err := c.Dump(context.Background(), pgmo.ConnectionOptions{Service: "x"}, 180000, "db", DumpOptions{Path: dest})
	if err == nil || err.Error() != "pg_dump 18.7: query failed: ERROR:  permission denied for table t" {
		t.Errorf("err %v", err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "old" {
		t.Errorf("dest %q", b)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("left in the folder: %v", entries)
	}
	// A refused destination does not run at all.
	if _, err := c.Dump(context.Background(), pgmo.ConnectionOptions{}, 180000, "db",
		DumpOptions{Format: FormatDirectory, Path: dest}); err == nil || !strings.Contains(err.Error(), "is a file") {
		t.Errorf("a file as a directory: %v", err)
	}
	// A server newer than the client is refused before anything is written.
	if _, err := c.Dump(context.Background(), pgmo.ConnectionOptions{}, 190000, "db",
		DumpOptions{Path: filepath.Join(dir, "n.dump")}); err == nil || !strings.Contains(err.Error(), "cannot dump") {
		t.Errorf("a newer server: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("left in the folder: %v", entries)
	}
}
