// Package dump runs PostgreSQL's client tools — pg_dump, pg_restore and
// pg_dumpall — for pgMS (D12): pgmo stays a pure SQL library, so what shells
// out lives here. Headless: the standard library, pgmo's connection options
// and config's service file path only.
//
// A tool is found in the configured directory, else on PATH, else in the
// platform's usual install directories (Find), and its version read again
// before every run: pg_dump refuses a server of a newer major version than
// its own, and saying so before it starts names the fix (install a newer
// client) rather than relaying its error.
//
// The connection goes on the command line as keyword/value text without
// the password, which goes in a password file of the run's own (passfile,
// mode 0600, removed after), so no other user of the machine reads it from
// the process list or the process environment (command).
package dump

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"

	"github.com/radix29/pgms/internal/config"
)

// Tool is one of the client tools pgMS runs, named as its executable.
type Tool string

// The client tools.
const (
	PgDump    Tool = "pg_dump"
	PgRestore Tool = "pg_restore"
	PgDumpAll Tool = "pg_dumpall"
)

// Client is one client tool found and its version.
type Client struct {
	// Tool is which tool it is; the zero value reads as pg_dump.
	Tool Tool
	// Path is the executable's absolute path.
	Path string
	// Major and Minor are its version, 18 and 7 for 18.7; Minor is 0 for a
	// development build ("19devel", "19beta1").
	Major, Minor int
	// Version is the version as the tool prints it ("18.7 (Ubuntu
	// 18.7-0ubuntu0.26.04.1)"), for a message.
	Version string
}

// name is the tool's name, pg_dump for a zero Tool.
func (c *Client) name() Tool {
	if c.Tool == "" {
		return PgDump
	}
	return c.Tool
}

// String is "pg_dump 18.7" for a message.
func (c *Client) String() string {
	if f := strings.Fields(c.Version); len(f) > 0 {
		return string(c.name()) + " " + f[0]
	}
	return fmt.Sprintf("%s %d", c.name(), c.Major)
}

// ErrNotFound is what Find's error wraps when the tool is nowhere it looks.
var ErrNotFound = errors.New("not found")

// NotFoundError is Find's error for a tool it did not find: in Dir when one
// is configured, else on PATH and in the usual install directories.
type NotFoundError struct {
	Tool Tool
	Dir  string
}

func (e *NotFoundError) Error() string {
	if e.Dir != "" {
		return fmt.Sprintf("%s was not found in %s (Tools > Options > Client Tools)", e.Tool, e.Dir)
	}
	return fmt.Sprintf("%s was not found on PATH: install the PostgreSQL client tools, "+
		"or set their directory in Tools > Options", e.Tool)
}

// Unwrap makes errors.Is(err, ErrNotFound) hold.
func (e *NotFoundError) Unwrap() error { return ErrNotFound }

// installDirs is where Find looks when PATH has no tool: the usual bin
// directories of the platform's installers, each a glob whose one wildcard
// is the major version. A variable for tests.
var installDirs = defaultInstallDirs

// defaultInstallDirs is installDirs for this platform.
func defaultInstallDirs() []string {
	switch runtime.GOOS {
	case "windows":
		var dirs []string
		for _, env := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
			if pf := os.Getenv(env); pf != "" {
				dirs = append(dirs, filepath.Join(pf, "PostgreSQL", "*", "bin"))
			}
		}
		return dirs
	case "darwin":
		return []string{
			"/Applications/Postgres.app/Contents/Versions/*/bin",
			"/opt/homebrew/opt/postgresql@*/bin",
			"/usr/local/opt/postgresql@*/bin",
		}
	default:
		return []string{
			"/usr/lib/postgresql/*/bin", // Debian, Ubuntu
			"/usr/pgsql-*/bin",          // the PGDG RPMs
		}
	}
}

// Find locates tool and reads its version (`--version`). dir, when set, is
// the only place looked in (the Options dialog's client tools directory);
// otherwise PATH, then the platform's usual install directories, the
// newest major version first — a Windows installer does not add its bin
// directory to PATH. A tool not found is a *NotFoundError.
func Find(ctx context.Context, tool Tool, dir string) (*Client, error) {
	path, err := lookTool(tool, dir)
	if err != nil {
		return nil, err
	}
	c := &Client{Tool: tool, Path: path}
	if err := c.readVersion(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// lookTool is Find's search, without running anything.
func lookTool(tool Tool, dir string) (string, error) {
	if dir != "" {
		// LookPath on a path tries Windows' executable extensions too.
		path, err := exec.LookPath(filepath.Join(dir, string(tool)))
		if err != nil {
			return "", &NotFoundError{Tool: tool, Dir: dir}
		}
		return filepath.Abs(path)
	}
	if path, err := exec.LookPath(string(tool)); err == nil {
		return filepath.Abs(path)
	}
	for _, d := range installedDirs() {
		if path, err := exec.LookPath(filepath.Join(d, string(tool))); err == nil {
			return path, nil
		}
	}
	return "", &NotFoundError{Tool: tool}
}

// installedDirs is installDirs' matches, the newest major version first
// (18 before 9, by number), the patterns' order among equals.
func installedDirs() []string {
	type dir struct {
		path  string
		major int
	}
	var dirs []dir
	seen := map[string]bool{} // Windows' ProgramFiles and ProgramW6432 are often one
	for _, pat := range installDirs() {
		matches, _ := filepath.Glob(pat)
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				dirs = append(dirs, dir{m, globMajor(pat, m)})
			}
		}
	}
	slices.SortStableFunc(dirs, func(a, b dir) int { return b.major - a.major })
	return slicex.Map(dirs, func(d dir) string { return d.path })
}

// globMajor is the major version the wildcard of pat matched in path ("18"
// of /usr/lib/postgresql/18/bin, "17" of postgresql@17, "16" of Postgres.app's
// "16" or "16.4"), 0 when it is not a number.
func globMajor(pat, path string) int {
	pre, _, _ := strings.Cut(pat, "*")
	if len(path) < len(pre) {
		return 0
	}
	rest := path[len(pre):]
	end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(rest)
	}
	n, _ := strconv.Atoi(rest[:end])
	return n
}

// readVersion runs `Path --version` and sets the version fields from it.
func (c *Client) readVersion(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, c.Path, "--version").Output()
	if err != nil {
		return fmt.Errorf("%s --version: %w", c.Path, err)
	}
	v, err := parseVersion(string(out))
	if err != nil {
		return fmt.Errorf("%s: %w", c.Path, err)
	}
	c.Major, c.Minor, c.Version = v.Major, v.Minor, v.Version
	return nil
}

// versionLine matches what --version prints: "pg_dump (PostgreSQL) 18.7
// (Ubuntu 18.7-0ubuntu0.26.04.1)", "pg_restore (PostgreSQL) 19devel".
var versionLine = regexp.MustCompile(`\(PostgreSQL\) ((\d+)(?:\.(\d+))?\S*.*)`)

// parseVersion reads a --version line.
func parseVersion(s string) (*Client, error) {
	m := versionLine.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return nil, fmt.Errorf("unrecognised version %q", strings.TrimSpace(s))
	}
	c := &Client{Version: strings.TrimSpace(m[1])}
	c.Major, _ = strconv.Atoi(m[2])
	if m[3] != "" {
		c.Minor, _ = strconv.Atoi(m[3])
	}
	return c, nil
}

// CheckServer refuses a server whose major version is newer than the
// client's: pg_dump and pg_dumpall cannot dump one ("server version
// mismatch"), and pg_restore's SQL is not known to it.
func (c *Client) CheckServer(server pgmo.ServerVersion) error {
	if sm := int(server) / 10000; sm > c.Major {
		verb := "dump"
		if c.name() == PgRestore {
			verb = "restore into"
		}
		return fmt.Errorf("%s cannot %s a PostgreSQL %d server: install %s %d or later", c, verb, sm, c.name(), sm)
	}
	return nil
}

// Recheck reads the tool's version again into c and checks it against
// server: a run is preceded by one, on a copy of the client, so a client upgraded, downgraded or removed since
// Find is caught before it starts rather than by its error.
func (c *Client) Recheck(ctx context.Context, server pgmo.ServerVersion) error {
	if err := c.readVersion(ctx); err != nil {
		return err
	}
	return c.CheckServer(server)
}

// ScriptOptions are what Script passes pg_dump.
type ScriptOptions struct {
	// Schema writes the definitions, Data the rows as INSERT statements; at
	// least one is set.
	Schema, Data bool
	// NoPrivileges leaves out GRANT and REVOKE (--no-privileges).
	NoPrivileges bool
	// Tables limits the dump to these relations — tables, views,
	// materialized views, sequences and foreign tables — each a TablePattern.
	// Every one must match (--strict-names). pg_dump then writes nothing
	// else: no schema, type or extension.
	Tables []string
}

// TablePattern is the --table pattern matching the relation schema.name
// alone: quoted, its case and any wildcard are taken literally.
func TablePattern(schema, name string) string {
	return pgsql.QuoteIdentAlways(schema) + "." + pgsql.QuoteIdentAlways(name)
}

// Script runs pg_dump on dbName of the cluster co connects to and writes its
// plain script to w as it comes, UTF-8 whatever the database's encoding, and
// returns pg_dump's warnings. co is the connection's own options
// (db.ServerConn.Options), dbName replacing its database; how they reach
// pg_dump is command's. server is the connected server's version, checked
// against the client's version, read again, first (Recheck). Cancelling ctx
// kills pg_dump. On an error w holds part of a script.
func (c *Client) Script(ctx context.Context, co pgmo.ConnectionOptions, server pgmo.ServerVersion,
	dbName string, o ScriptOptions, w io.Writer) ([]string, error) {
	// A copy: c may be read on another goroutine (a dialog's label).
	cur := *c
	c = &cur
	if err := c.Recheck(ctx, server); err != nil {
		return nil, err
	}
	co.Database = dbName
	cmd, files, err := c.command(ctx, co, scriptArgs(o))
	if err != nil {
		return nil, err
	}
	defer files.remove()
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = w, &stderr
	err = files.start(cmd)
	if err == nil {
		err = cmd.Wait()
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("%s: %s: %w", c, msg, err)
		}
		return nil, fmt.Errorf("%s: %w", c, err)
	}
	var warnings []string
	for line := range strings.Lines(stderr.String()) {
		if _, msg, ok := strings.Cut(strings.TrimSpace(line), "warning: "); ok {
			warnings = append(warnings, msg)
		}
	}
	return warnings, nil
}

// scriptArgs is Script's pg_dump arguments but the connection.
func scriptArgs(o ScriptOptions) []string {
	var args []string
	switch {
	case !o.Data:
		args = append(args, "--schema-only")
	case !o.Schema:
		args = append(args, "--data-only", "--inserts")
	default:
		args = append(args, "--inserts")
	}
	args = append(args, "--encoding=UTF8")
	if o.NoPrivileges {
		args = append(args, "--no-privileges")
	}
	if len(o.Tables) > 0 {
		args = append(args, "--strict-names")
		for _, t := range o.Tables {
			args = append(args, "--table="+t)
		}
	}
	return args
}

// command is the tool run with args on the connection co, whose
// credentials never reach the tool's command line or the environment it is
// given (P13.2) — both readable by other users of the machine, and the
// command line the one a process list or an audit log shows:
//
//   - the connection goes first, as --dbname keyword/value text without the
//     password, with application_name "pgMS - <tool>" and without co's
//     runtime parameters (Custom Properties): the tool sets the session it
//     needs, and libpq would refuse them as keywords;
//   - a password — co.Password, or one inside co.ConnString — goes in a
//     password file of the run's own (passFile), named by the connection's
//     passfile keyword, which beats a PGPASSFILE or a passfile the user
//     set; PGPASSWORD, which would beat the file, is left out of the
//     environment, and a password in the service's entry, which would too,
//     is left out of a copy of the entry the run reads instead
//     (writeServiceFile);
//   - with none, libpq resolves it as pgMS's own connection did: the
//     service file (service=), PGPASSWORD, then ~/.pgpass — the user's
//     own, so the environment is passed on as it is;
//   - a client key passphrase (sslpassword) has no file libpq reads, so a
//     connection with one is refused rather than put on the command line.
//   - --no-password follows the connection: a password libpq finds nowhere
//     fails the run rather than being asked for on the terminal.
//
// The caller starts the tool with files.start and removes them once it has
// exited: pg_dump -j and pg_dumpall open connections all along the run.
func (c *Client) command(ctx context.Context, co pgmo.ConnectionOptions, args []string) (*exec.Cmd, runFiles, error) {
	conn, password, err := c.connection(co)
	if err != nil {
		return nil, nil, err
	}
	env := messagesInC(os.Environ())
	var files runFiles
	if password != "" {
		path, err := writePassFile(password)
		if err != nil {
			return nil, nil, err
		}
		files = append(files, path)
		conn += " passfile=" + quoteValue(path)
		env = withoutEnv(env, "PGPASSWORD")
		service, err := writeServiceFile(co)
		if err != nil {
			files.remove()
			return nil, nil, err
		}
		if service != "" {
			files = append(files, service)
			env = append(withoutEnv(env, "PGSERVICEFILE"), "PGSERVICEFILE="+service)
		}
	}
	// --no-password: a password libpq cannot find is an error, never a
	// prompt — the tool would read it from the terminal pgMS is drawing on.
	cmd := exec.CommandContext(ctx, c.Path, append([]string{"--dbname=" + conn, "--no-password"}, args...)...)
	cmd.Env = env
	// Cancelled, the tool is interrupted rather than killed: on SIGINT
	// pg_dump and pg_restore send the server a cancel request for each of
	// their sessions before they exit. Killed, a session waiting on a lock
	// stays on the server, and its statement — a restore's DROP — runs once
	// the lock is free. Windows has no SIGINT to send: there it is killed.
	// One still running WaitDelay later is killed (and Wait gives up on the
	// workers of a -j run holding stderr open).
	cmd.Cancel = func() error { return interrupt(cmd.Process) }
	cmd.WaitDelay = 5 * time.Second
	return cmd, files, nil
}

// messagesInC is env with the tools' messages untranslated: pgMS reads them
// — "error: ", "warning: ", "creating ", pg_restore's count of ignored errors
// — and a tool installed with its translations writes them in the user's
// language. LC_ALL, which overrides LC_MESSAGES, gives way to LC_CTYPE, so
// the character set stays the user's. The server's own messages follow its
// lc_messages, which only a superuser may set.
func messagesInC(env []string) []string {
	ctype := ""
	for _, kv := range env {
		if name, val, _ := strings.Cut(kv, "="); strings.EqualFold(name, "LC_ALL") {
			ctype = val
		}
	}
	if ctype != "" {
		env = append(withoutEnv(env, "LC_ALL", "LC_CTYPE"), "LC_CTYPE="+ctype)
	}
	return append(withoutEnv(env, "LC_ALL", "LC_MESSAGES", "LANGUAGE"), "LC_MESSAGES=C")
}

// interrupt sends p SIGINT, or kills it where there is none (Windows).
func interrupt(p *os.Process) error {
	if err := p.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return p.Kill()
	}
	return nil
}

// sslPasswordKeyword finds a sslpassword keyword in keyword/value text as
// pgmo writes it (each keyword at the start or after a space).
var sslPasswordKeyword = regexp.MustCompile(`(^|\s)sslpassword=`)

// connection is command's --dbname text and the password kept out of it.
// co is read back through pgmo's parser first, so a password or a passfile
// inside its ConnString is a field like any other.
func (c *Client) connection(co pgmo.ConnectionOptions) (conn, password string, err error) {
	co.Params, co.ApplicationName = nil, "pgMS - "+string(c.name())
	full, err := co.ConnectionString(false)
	if err != nil {
		return "", "", err
	}
	n, err := pgmo.ParseConnectionString(full)
	if err != nil {
		return "", "", err
	}
	if sslPasswordKeyword.MatchString(n.ConnString) {
		return "", "", fmt.Errorf("%s: a connection with a client key passphrase (sslpassword) cannot be "+
			"passed without putting the passphrase on its command line", c.name())
	}
	password, n.Password = n.Password, ""
	conn, err = n.ConnectionString(false)
	return conn, password, err
}

// quoteValue is s as a quoted keyword/value value (a path may hold spaces
// or, on Windows, backslashes), as libpq unquotes it.
func quoteValue(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(s) + "'"
}

// withoutEnv is env less the variables named, matched without regard to
// case (Windows' environment is case-insensitive).
func withoutEnv(env []string, names ...string) []string {
	return slices.DeleteFunc(env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) })
	})
}

// writePassFile writes a password file matching every host, port, database
// and user with password, readable by its owner alone (os.CreateTemp's
// 0600, in the user's temporary directory), and returns its path; the
// caller removes it.
func writePassFile(password string) (string, error) {
	path, err := writeTemp(passFilePattern, passFileLine(password))
	if err != nil {
		return "", fmt.Errorf("password file: %w", err)
	}
	return path, nil
}

// writeTemp writes text, and the line naming pgMS's process (SweepRunFiles),
// to a new file only its owner reads, named by pattern (os.CreateTemp), and
// returns its path.
func writeTemp(pattern, text string) (string, error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	_, werr := f.WriteString(text + ownerLine(os.Getpid()))
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// writeServiceFile is the service file for a run whose password pgMS has:
// when the entry co names (or PGSERVICE does) holds a password, a copy of the
// entry without it, whose path is returned and which the caller removes. libpq
// takes the entry's password before any password file, where pgMS's own
// connection took the one it was given. "" when the entry holds none, or
// cannot be read: libpq then says what is wrong with it.
func writeServiceFile(co pgmo.ConnectionOptions) (string, error) {
	full, err := co.ConnectionString(false)
	if err != nil {
		return "", err
	}
	n, err := pgmo.ParseConnectionString(full)
	if err != nil {
		return "", err
	}
	name := n.Service
	if name == "" {
		name = os.Getenv("PGSERVICE")
	}
	if name == "" {
		return "", nil
	}
	b, err := os.ReadFile(config.ServiceFile())
	if err != nil {
		return "", nil
	}
	entry, found := serviceWithoutPassword(string(b), name)
	if !found {
		return "", nil
	}
	path, err := writeTemp(serviceFilePattern, entry)
	if err != nil {
		return "", fmt.Errorf("service file: %w", err)
	}
	return path, nil
}

// serviceWithoutPassword is the entry [name] of a service file's text less its
// password, and whether it had one. The first entry of that name is the one
// libpq reads.
func serviceWithoutPassword(text, name string) (entry string, found bool) {
	var b strings.Builder
	in := false
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			if in {
				break
			}
			in = line == "["+name+"]"
		}
		if !in {
			continue
		}
		if key, _, _ := strings.Cut(line, "="); strings.TrimSpace(key) == "password" {
			found = true
			continue
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String(), found
}

// passFileLine is the password file's one line: every field a wildcard but
// the password, whose ':' and '\' are escaped as libpq reads them.
func passFileLine(password string) string {
	esc := strings.NewReplacer(`\`, `\\`, ":", `\:`).Replace(password)
	return "*:*:*:*:" + esc + "\n"
}

// restrictLine is the psql meta-command pg_dump 17.6 and later writes ahead of
// a dump's first statement, after its opening comment: \restrict KEY, a key
// made for the run. \unrestrict KEY ends the dump.
var restrictLine = regexp.MustCompile(`\A(?:--[^\n]*\n|\r?\n)*(\\restrict (\S+)\r?\n)`)

// StripRestrict removes pg_dump's \restrict and \unrestrict lines: psql
// meta-commands guarding a replay through psql, which a query window would
// send to the server as SQL and fail on. A file keeps them, for psql. Only the
// two with the dump's own key go: the same words can start a line of a
// function's body or a comment.
func StripRestrict(script string) string {
	m := restrictLine.FindStringSubmatchIndex(script)
	if m == nil {
		return script
	}
	head, key, rest := script[:m[2]], script[m[4]:m[5]], script[m[3]:]
	if i := strings.LastIndex(rest, "\n\\unrestrict "+key); i >= 0 {
		_, tail, _ := strings.Cut(rest[i+1:], "\n")
		rest = rest[:i+1] + tail
	}
	return head + rest
}
