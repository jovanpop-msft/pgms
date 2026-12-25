package dump

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/radix29/pgmo"
)

// backup.go is the Backup dialog's run (P13.3): pg_dump of one database to
// a file or a directory, in any of its four formats, its --verbose lines
// handed on as they come.

// Format is pg_dump's output format (--format).
type Format int

// The formats, in the order the Backup dialog lists them.
const (
	// FormatCustom is one compressed archive file, read back by pg_restore.
	FormatCustom Format = iota
	// FormatDirectory is a directory of one file per table and a table of
	// contents, read by pg_restore; the only format dumped in parallel.
	FormatDirectory
	// FormatTar is a tar archive of the directory format, never compressed.
	FormatTar
	// FormatPlain is an SQL script, replayed by psql.
	FormatPlain
)

// formatNames are the formats' --format values, by Format.
var formatNames = [...]string{"custom", "directory", "tar", "plain"}

// String is the format's --format value ("custom").
func (f Format) String() string {
	if f < 0 || int(f) >= len(formatNames) {
		return "custom"
	}
	return formatNames[f]
}

// Ext is the file extension a dump of this format is named with: ".dump"
// (pg_dump's documentation's), ".tar", ".sql", and none for a directory.
func (f Format) Ext() string {
	switch f {
	case FormatDirectory:
		return ""
	case FormatTar:
		return ".tar"
	case FormatPlain:
		return ".sql"
	}
	return ".dump"
}

// Contents is what of the database a dump holds.
type Contents int

// The contents.
const (
	ContentsAll      Contents = iota // definitions and data
	ContentsSchema                   // --schema-only
	ContentsData                     // --data-only
	ContentsPreData                  // --section=pre-data: definitions but indexes, constraints, triggers and rules
	ContentsPostData                 // --section=post-data: those
)

// contentsFlags are the contents' arguments, pg_dump's and pg_restore's alike,
// by Contents.
var contentsFlags = [...]string{"", "--schema-only", "--data-only", "--section=pre-data", "--section=post-data"}

// arg is c's argument, "" for everything.
func (c Contents) arg() (string, error) {
	if c < 0 || int(c) >= len(contentsFlags) {
		return "", fmt.Errorf("unknown contents %d", c)
	}
	return contentsFlags[c], nil
}

// NeedsTables reports whether c restores into tables that must be there
// already: it holds none itself.
func (c Contents) NeedsTables() bool { return c == ContentsData || c == ContentsPostData }

// The compression methods (DumpOptions.Compression). The zero value is
// pg_dump's default: gzip for the custom and directory formats, none for
// plain; tar is never compressed.
const (
	CompressDefault = ""
	CompressNone    = "none"
	CompressGzip    = "gzip"
	CompressLZ4     = "lz4"
	CompressZstd    = "zstd"
)

// DumpOptions are what Dump passes pg_dump.
type DumpOptions struct {
	Format Format
	// Path is the file written, or the directory for FormatDirectory: one
	// that does not exist yet, or is empty.
	Path string
	// Jobs is the number of tables dumped at once (--jobs), directory format
	// only; 0 and 1 are one.
	Jobs     int
	Contents Contents
	// Schemas and Tables limit the dump to what they match; ExcludeSchemas
	// and ExcludeTables leave out what they match. Each is a pg_dump
	// pattern (psql's: * and ? wildcards, an unquoted name folded to lower
	// case), passed as one argument each: SplitPatterns reads a list. Every
	// one of Schemas and Tables must match something (--strict-names), and
	// Tables goes with neither Schemas nor ExcludeSchemas, which pg_dump
	// ignores beside --table: a dump lacking what was asked for is an error,
	// not a success.
	Schemas, ExcludeSchemas []string
	Tables, ExcludeTables   []string
	// ExcludeTableData are patterns of tables dumped without their rows.
	ExcludeTableData []string
	// Encoding is the database's (pgmo.Database.Encoding), "" when not known.
	// The dump is in it, as pg_dump's default, unless a pattern holds a
	// character past ASCII (encodingArgs).
	Encoding string
	// NoPrivileges leaves out GRANT and REVOKE (--no-privileges).
	NoPrivileges bool
	// NoOwner leaves out ownership (--no-owner), Clean drops each object
	// before creating it (--clean), with IF EXISTS when IfExists is set
	// (--if-exists, which needs Clean), and Create starts the script with
	// CREATE DATABASE and a connection to it (--create): FormatPlain only.
	// pg_dump ignores them for an archive, whose restore decides them
	// (RestoreOptions).
	NoOwner, Clean, IfExists, Create bool
	// Compression is one of the Compress constants.
	Compression string
	// Progress, when set, receives each --verbose line without its
	// "pg_dump: " prefix ("dumping contents of table \"public.t\""), on the
	// run's own goroutine.
	Progress func(line string)
}

// DumpResult is what a finished Dump reports.
type DumpResult struct {
	// Bytes is the size written: the file's, or the directory's files'.
	Bytes int64
	// Warnings are pg_dump's warning lines, without "pg_dump: warning: ".
	Warnings []string
}

// SplitPatterns reads a comma-separated list of pg_dump patterns, as the
// Backup dialog's fields hold them: each trimmed, empty ones dropped, a
// comma inside double quotes part of the name ("a,b").
func SplitPatterns(s string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	flush := func() {
		if p := strings.TrimSpace(cur.String()); p != "" {
			out = append(out, p)
		}
		cur.Reset()
	}
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
		case r == ',' && !quoted:
			flush()
			continue
		}
		cur.WriteRune(r)
	}
	flush()
	return out
}

// dumpArgs is Dump's pg_dump arguments but the connection, with path the
// file or directory pg_dump writes (Dump's staging path, or o.Path for a
// command line shown).
func (c *Client) dumpArgs(o DumpOptions, path string) ([]string, error) {
	if strings.TrimSpace(o.Path) == "" {
		return nil, errors.New("a destination is required")
	}
	if o.Format < FormatCustom || o.Format > FormatPlain {
		return nil, fmt.Errorf("unknown format %d", o.Format)
	}
	args := []string{"--format=" + o.Format.String(), "--file=" + path}
	switch {
	case o.Jobs > 1 && o.Format != FormatDirectory:
		return nil, errors.New("parallel jobs need the directory format")
	case o.Jobs > 1:
		args = append(args, "--jobs="+strconv.Itoa(o.Jobs))
	}
	contents, err := o.Contents.arg()
	if err != nil {
		return nil, err
	}
	if contents != "" {
		args = append(args, contents)
	}
	if err := o.CheckSwitches(); err != nil {
		return nil, err
	}
	args = appendFlags(args, []flagArg{
		{o.Create, "--create"}, {o.Clean, "--clean"}, {o.IfExists, "--if-exists"},
		{o.NoOwner, "--no-owner"}, {o.NoPrivileges, "--no-privileges"},
	})
	comp, err := c.compressArg(o)
	if err != nil {
		return nil, err
	}
	if comp != "" {
		args = append(args, comp)
	}
	if hasPattern(o.Tables) && (hasPattern(o.Schemas) || hasPattern(o.ExcludeSchemas)) {
		return nil, errors.New("pg_dump ignores the schema patterns when tables are included: " +
			"write a schema's tables as \"schema.*\" among them")
	}
	if hasPattern(o.Schemas) || hasPattern(o.Tables) {
		args = append(args, "--strict-names")
	}
	for _, l := range []struct {
		flag     string
		patterns []string
	}{
		{"--schema=", o.Schemas}, {"--exclude-schema=", o.ExcludeSchemas},
		{"--table=", o.Tables}, {"--exclude-table=", o.ExcludeTables},
		{"--exclude-table-data=", o.ExcludeTableData},
	} {
		for _, p := range l.patterns {
			if p = strings.TrimSpace(p); p != "" {
				args = append(args, l.flag+p)
			}
		}
	}
	return append(append(args, o.encodingArgs()...), "--verbose"), nil
}

// encodingArgs is --encoding=UTF8 where a pattern needs it: pg_dump sends the
// server its patterns, which are UTF-8, in the encoding it dumps in, so in a
// LATIN1 database one holding an é matched nothing. Otherwise the database's
// own stays, whose every byte can be dumped. A SQL_ASCII database converts
// nothing: its names match as the bytes stored.
func (o DumpOptions) encodingArgs() []string {
	if o.Encoding == "" || o.Encoding == "UTF8" || o.Encoding == "SQL_ASCII" {
		return nil
	}
	for _, patterns := range [][]string{o.Schemas, o.ExcludeSchemas, o.Tables, o.ExcludeTables, o.ExcludeTableData} {
		for _, p := range patterns {
			if strings.ContainsFunc(p, func(r rune) bool { return r > unicode.MaxASCII }) {
				return []string{"--encoding=UTF8"}
			}
		}
	}
	return nil
}

// CheckSwitches is why o's plain script switches do not go together, or with
// its format and contents; nil when they do.
func (o DumpOptions) CheckSwitches() error {
	switch {
	case o.Format != FormatPlain && (o.NoOwner || o.Clean || o.IfExists || o.Create):
		return errors.New("--no-owner, --clean, --if-exists and --create are for the plain format: " +
			"an archive's are chosen when it is restored")
	case o.IfExists && !o.Clean:
		return errors.New("--if-exists needs --clean")
	case o.Clean && o.Contents == ContentsData:
		return errCleanDataOnly
	}
	return nil
}

// errCleanDataOnly is pg_dump's and pg_restore's own refusal.
var errCleanDataOnly = errors.New("--clean drops definitions, which a data-only run does not hold")

// flagArg is an argument given when on.
type flagArg struct {
	on   bool
	flag string
}

// appendFlags adds the flags that are on to args.
func appendFlags(args []string, flags []flagArg) []string {
	for _, f := range flags {
		if f.on {
			args = append(args, f.flag)
		}
	}
	return args
}

// hasPattern reports whether patterns has one that is not blank.
func hasPattern(patterns []string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return strings.TrimSpace(p) != "" })
}

// compressArg is o's --compress argument, "" for pg_dump's default. From
// pg_dump 16 it names a method; before, it is a gzip level, 0 for none.
func (c *Client) compressArg(o DumpOptions) (string, error) {
	switch o.Compression {
	case CompressDefault:
		return "", nil
	case CompressNone, CompressGzip, CompressLZ4, CompressZstd:
	default:
		return "", fmt.Errorf("unknown compression %q", o.Compression)
	}
	if o.Format == FormatTar && o.Compression != CompressNone {
		return "", errors.New("the tar format cannot be compressed")
	}
	if c.Major >= 16 {
		return "--compress=" + o.Compression, nil
	}
	switch o.Compression {
	case CompressNone:
		return "--compress=0", nil
	case CompressGzip:
		return "--compress=6", nil // pg_dump's own gzip default
	}
	return "", fmt.Errorf("%s compression needs pg_dump 16 or later (this is %s)", o.Compression, c)
}

// CommandLine is the pg_dump command Dump runs for o, for the user to read:
// the connection without its password (a password file of the run's own
// carries it), the destination as given rather than the staging path.
func (c *Client) CommandLine(co pgmo.ConnectionOptions, dbName string, o DumpOptions) (string, error) {
	cl := *c
	cl.Tool = PgDump
	args, err := cl.dumpArgs(o, o.Path)
	if err != nil {
		return "", err
	}
	return cl.commandLine(co, dbName, args)
}

// commandLine is the command command runs with args on dbName of co, as this
// platform's shell would read it (shellLine): the connection without its password.
func (c *Client) commandLine(co pgmo.ConnectionOptions, dbName string, args []string) (string, error) {
	co.Database = dbName
	conn, _, err := c.connection(co)
	if err != nil {
		return "", err
	}
	words := append([]string{c.Path, "--dbname=" + conn, "--no-password"}, args...)
	return shellLine(words), nil
}

// CheckDestination checks o.Path before a run, reporting whether it exists
// (a file the run would replace, or an empty directory it would fill): a
// file format refuses a directory, the directory format a file or a
// directory with anything in it, and either a parent directory that does
// not exist.
func CheckDestination(o DumpOptions) (exists bool, err error) {
	path := strings.TrimSpace(o.Path)
	if path == "" {
		return false, errors.New("a destination is required")
	}
	if o.Format == FormatDirectory {
		path = filepath.Clean(path) // "dir/" is dir, its parent not itself
	}
	parent := filepath.Dir(path)
	if st, err := os.Stat(parent); err != nil || !st.IsDir() {
		return false, fmt.Errorf("the folder %s does not exist", parent)
	}
	st, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case o.Format != FormatDirectory && st.IsDir():
		return true, fmt.Errorf("%s is a folder: add a file name", path)
	case o.Format == FormatDirectory && !st.IsDir():
		return true, fmt.Errorf("%s is a file: the directory format writes a folder", path)
	case o.Format == FormatDirectory:
		entries, err := os.ReadDir(path)
		if err != nil {
			return true, err
		}
		if len(entries) > 0 {
			return true, fmt.Errorf("the folder %s is not empty", path)
		}
	}
	return true, nil
}

// Dump runs pg_dump on dbName of the cluster co connects to, writing o.Path
// (SchemaOnly's connection handling, version recheck and cancellation).
//
// pg_dump writes a staging file or directory beside o.Path, renamed over it
// once pg_dump succeeds: a failed or cancelled run leaves no half-written
// dump, and an existing file it was to replace untouched — pg_dump itself
// truncates its file before it has connected. The staging file is created
// readable by its owner alone, as pg_dump creates a directory format's
// directory (0700): a dump holds the database's data.
func (c *Client) Dump(ctx context.Context, co pgmo.ConnectionOptions, server pgmo.ServerVersion,
	dbName string, o DumpOptions) (*DumpResult, error) {
	cur := *c
	c = &cur
	c.Tool = PgDump
	if err := c.Recheck(ctx, server); err != nil {
		return nil, err
	}
	if _, err := c.dumpArgs(o, o.Path); err != nil {
		return nil, err
	}
	exists, err := CheckDestination(o)
	if err != nil {
		return nil, err
	}
	co.Database = dbName
	return c.runStaged(ctx, co, strings.TrimSpace(o.Path), o.Format == FormatDirectory, exists, o.Progress,
		func(stage string) ([]string, error) { return c.dumpArgs(o, stage) })
}

// runStaged runs c on co writing path, through a staging file or directory
// (dir) beside it renamed over it once the tool succeeds — Dump's, and
// DumpGlobals'. args is the tool's arguments for the staging path; exists
// says CheckDestination found path (an empty directory, or a file the run
// replaces). The tool's --verbose lines go to progress.
func (c *Client) runStaged(ctx context.Context, co pgmo.ConnectionOptions, path string, dir, exists bool,
	progress func(string), args func(stage string) ([]string, error)) (*DumpResult, error) {
	path, err := destPath(path, exists)
	if err != nil {
		return nil, err
	}
	stage, err := stagePath(path, dir)
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			os.RemoveAll(stage)
		}
	}()
	a, err := args(stage)
	if err != nil {
		return nil, err
	}
	cmd, files, err := c.command(ctx, co, a)
	if err != nil {
		return nil, err
	}
	defer files.remove()
	res := &DumpResult{}
	msgs, err := c.runVerbose(cmd, files, progress, &res.Warnings)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if msg := msgs.failure(); msg != "" {
			return nil, fmt.Errorf("%s: %s", c, msg)
		}
		return nil, fmt.Errorf("%s: %w", c, err)
	}
	if dir && exists {
		// CheckDestination found it empty; Rename does not replace a
		// directory on every platform.
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(stage, path); err != nil {
		return nil, err
	}
	committed = true
	res.Bytes = treeSize(path)
	return res, nil
}

// destPath is the path the staging one is made beside and renamed over:
// without a trailing separator, which would put the staging directory inside
// the destination, and, for one that exists, past any symbolic link, which
// the rename would replace instead of what it points to.
func destPath(path string, exists bool) (string, error) {
	path = filepath.Clean(path)
	if !exists {
		return path, nil
	}
	return filepath.EvalSymlinks(path)
}

// runVerbose runs cmd, c's tool, on files, reading its stderr with readVerbose; the
// error is Start's or Wait's. If stderr cannot be read to its end the pipe is
// closed, so the tool never blocks writing to it, and the messages say so
// (toolMessages.readErr) — a warning as well, for a run that succeeds.
func (c *Client) runVerbose(cmd *exec.Cmd, files runFiles, progress func(string), warnings *[]string) (*toolMessages, error) {
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return &toolMessages{}, err
	}
	if err := files.start(cmd); err != nil {
		return &toolMessages{}, err
	}
	msgs := readVerbose(stderr, c.name(), progress, warnings)
	if msgs.readErr != nil {
		stderr.Close()
		*warnings = append(*warnings, msgs.readFailure())
	}
	return msgs, cmd.Wait()
}

// stagePath creates the empty file, or directory (isDir), a tool writes
// for path, hidden beside it so the rename over it stays on one filesystem.
func stagePath(path string, isDir bool) (string, error) {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	pattern := "." + base + ".*.pgms-partial"
	if isDir {
		return os.MkdirTemp(dir, pattern)
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// treeSize is the size of the file at path, or of the files under it.
func treeSize(path string) int64 {
	var n int64
	filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// toolMessages is what readVerbose kept of a tool's stderr for its error.
type toolMessages struct {
	// errs are the error, detail and hint lines, their continuations joined,
	// the first maxErrLines of them; errCount counts every error line but
	// the benign ones.
	errs     []string
	errCount int
	// benign counts the lines holding a benignError, serverErrs those
	// holding any other server error ("ERROR:  "): counted in whole lines,
	// whatever prefix the line has, since pg_restore --jobs's workers write
	// their prefixes and their messages to one stderr in separate writes —
	// a prefix can end up on another line than its message, never a message
	// split.
	benign, serverErrs int
	// ignored is pg_restore's own count of the errors it went on past
	// ("errors ignored on restore: N"), 0 for none or another tool. Not
	// exact under --jobs, where a worker's errors can go uncounted: it says
	// that there were some, errCount how many.
	ignored int
	tail    []string // the last lines read, for a failure with no error line
	// readErr is why reading stopped before the end, nil at the end: what
	// the tool wrote after it is unknown.
	readErr error
}

// readFailure is what a run says of readErr.
func (m *toolMessages) readFailure() string {
	return fmt.Sprintf("its messages could not be read to the end: %v", m.readErr)
}

// failure is the message a failed run reports: its error lines, else the
// last lines it wrote. A pg_restore that went on past errors says how many
// and the first: the rest are the same kind of line, hundreds of them for a
// dump of objects the target already has.
func (m *toolMessages) failure() string {
	if m.readErr != nil {
		read := *m
		read.readErr = nil
		return strings.TrimSpace(read.failure() + " (" + m.readFailure() + ")")
	}
	switch {
	case m.ignored > 0 && len(m.errs) > 0:
		return fmt.Sprintf("%d error(s) ignored on restore, the rest restored; the first: %s",
			m.errCount, m.errs[0])
	case len(m.errs) > 0:
		return strings.Join(m.errs, " ")
	}
	return strings.Join(m.tail, " ")
}

// tailLines is how many trailing lines toolMessages keeps, maxErrLines how
// many error lines.
const (
	tailLines   = 3
	maxErrLines = 10
)

// ignoredPrefix is pg_restore's closing warning after errors it went on past.
const ignoredPrefix = "errors ignored on restore: "

// onlyBenign reports whether pg_restore went on past errors and every one
// was a benignError: the restore did all it was asked. Never of messages not
// read to the end.
func (m *toolMessages) onlyBenign() bool {
	return m.readErr == nil && m.ignored > 0 && m.benign > 0 && m.serverErrs == 0
}

// benignError reports whether a pg_restore error is one that changes
// nothing restored: pg_restore 17 and later opens every session with SET
// transaction_timeout = 0, a setting a server before 17 does not have, so a
// restore into one always fails it — once per connection — and pgMS's client
// is the newest.
func benignError(msg string) bool {
	return strings.Contains(msg, `unrecognized configuration parameter "transaction_timeout"`)
}

// toolLine is raw without the tool's "tool: " prefix, ok false for a line
// without one (a continuation). pg_restore --jobs's workers write to one
// stderr and their lines interleave — "pg_restore:pg_restore:  from TOC
// entry …", then "from TOC entry …" alone on the next line — so a repeated
// prefix is one, and a pg_restore line opening as its messages do is one
// whose prefix went to another line.
func toolLine(raw string, tool Tool) (string, bool) {
	name := string(tool) + ":"
	t, ok := raw, false
	for {
		s := strings.TrimLeft(t, " ")
		if !strings.HasPrefix(s, name) {
			break
		}
		t, ok = s[len(name):], true
	}
	if ok {
		return strings.TrimLeft(t, " "), true
	}
	if tool == PgRestore {
		s := strings.TrimLeft(raw, " ")
		for _, p := range []string{"error: ", "warning: ", "from TOC entry ", "while "} {
			if strings.HasPrefix(s, p) {
				return s, true
			}
		}
	}
	return raw, false
}

// maxLine is how much of one stderr line is kept. pg_restore prints a failed
// statement whole ("Command was: …"), so a line can be as long as a literal.
const maxLine = 64 * 1024

// readLine is r's next line without its line ending, cut to max bytes (at a
// whole character, "…" after it) but always read to its end. The last line
// needs no newline; after it the error is io.EOF. Any other error comes with
// what was read of the line.
func readLine(r *bufio.Reader, max int) (string, error) {
	var line []byte
	n := 0 // the bytes read, the line ending included
	for {
		b, err := r.ReadSlice('\n')
		n += len(b)
		// Two bytes over max, so a line of max bytes keeps its "\r\n" to trim.
		line = append(line, b[:min(len(b), max+2-len(line))]...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF && n > 0 {
			err = nil
		}
		if n == len(line) {
			line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		}
		if len(line) <= max {
			return string(line), err
		}
		cut := max
		for cut > max-utf8.UTFMax && cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		return string(line[:cut]) + "…", err
	}
}

// readVerbose reads a tool's stderr to its end, however long its lines
// (readLine), or to a read error, kept as readErr: each line without the
// "tool: " prefix (toolLine) goes to progress, a warning to warnings as
// well, and error, detail and hint lines are kept for the error, joined by
// what continues them: libpq's tab-indented second line, and the server's
// DETAIL and HINT lines of a failed statement (pg_restore's). The
// statement's CONTEXT and "Command was:" text, SQL running to many lines, is
// not kept. pg_restore names the archive entry before its error ("from TOC
// entry 1; 3079 16434 EXTENSION pg_cron radu"), which leads the error kept;
// its benignError lines are counted apart, wherever in a line they fall.
func readVerbose(r io.Reader, tool Tool, progress func(string), warnings *[]string) *toolMessages {
	m := &toolMessages{}
	inErr := false
	entry := ""
	addErr := func(msg string) {
		if len(m.errs) < maxErrLines {
			m.errs = append(m.errs, msg)
			inErr = true
		}
	}
	br := bufio.NewReader(r)
	for {
		raw, err := readLine(br, maxLine)
		if err != nil {
			if err != io.EOF {
				m.readErr = err
			}
			break
		}
		if tool == PgRestore && benignError(raw) {
			m.benign++
			inErr, entry = false, ""
			continue
		}
		if strings.Contains(raw, "ERROR:  ") {
			m.serverErrs++
		}
		line, ok := toolLine(raw, tool)
		if !ok {
			// A continuation of the line before: libpq's indented second line,
			// the server's DETAIL and HINT; anything else ends the error.
			t := strings.TrimSpace(raw)
			switch {
			case t == "" || !inErr:
			case strings.HasPrefix(raw, "\t"), strings.HasPrefix(t, "DETAIL:"), strings.HasPrefix(t, "HINT:"):
				m.errs[len(m.errs)-1] += " " + t
			default:
				inErr = false
			}
			continue
		}
		m.tail = append(m.tail, line)
		if len(m.tail) > tailLines {
			m.tail = m.tail[1:]
		}
		inErr = false
		switch {
		case strings.HasPrefix(line, "from TOC entry "):
			entry = tocEntryLabel(line)
		case strings.HasPrefix(line, "error: "):
			msg := strings.TrimSpace(strings.TrimPrefix(line, "error: "))
			if inner, ok := toolLine(msg, tool); ok {
				msg = inner // "error: pg_restore: …", interleaved
			}
			if strings.HasPrefix(msg, "from TOC entry ") || strings.HasPrefix(msg, "while ") {
				// Another line's text after this error's prefix: its message
				// comes on a line of its own.
				if strings.HasPrefix(msg, "from TOC entry ") {
					entry = tocEntryLabel(msg)
				}
				break
			}
			m.errCount++
			if entry != "" {
				msg, entry = entry+": "+msg, ""
			}
			addErr(msg)
		case strings.HasPrefix(line, "detail: "), strings.HasPrefix(line, "hint: "):
			addErr(line)
		case strings.HasPrefix(line, "warning: "):
			w := strings.TrimPrefix(line, "warning: ")
			if n, ok := strings.CutPrefix(w, ignoredPrefix); ok {
				m.ignored, _ = strconv.Atoi(strings.TrimSpace(n))
			}
			*warnings = append(*warnings, w)
		}
		if progress != nil {
			progress(line)
		}
	}
	return m
}

// tocEntryLabel is the entry a "from TOC entry 1; 3079 16434 EXTENSION
// pg_cron radu" line names, without its number and catalog ids.
func tocEntryLabel(line string) string {
	_, rest, ok := strings.Cut(line, "; ")
	if !ok {
		return ""
	}
	f := strings.SplitN(rest, " ", 3)
	if len(f) < 3 {
		return ""
	}
	return strings.TrimSpace(f[2])
}
