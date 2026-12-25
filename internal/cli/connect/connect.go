// Package connect turns a command line into a PostgreSQL connection: the
// connection options, a saved profile with the caller's overrides, the
// password sources, and Connect's failures as exit codes (docs/cli.md
// § Connecting).
//
// Ported from gossms internal/cli/connect (7fbc13e). The precedence is the
// same — command line > environment variable > profile — and below it, for
// a field still empty, libpq's own chain: the service file's entry, the PG*
// variables, the password file (~/.pgpass), the default (D7). A profile's
// saved password is sealed to where it may be sent (config.connectionAAD);
// Resolve keeps that promise after decryption by dropping it whenever an
// override changes the destination or weakens TLS.
//
// Unlike SQL Server's, a PostgreSQL connection may need no password at all
// (peer, trust, cert, a password file entry), so a missing one is not
// refused before dialling: the server says whether it wanted one.
package connect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/cli/args"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// Option names, as Invocation.Values keys them.
const (
	OptServer        = "server"
	OptPort          = "port"
	OptDatabase      = "database"
	OptUser          = "user"
	OptService       = "service"
	OptPasswordEnv   = "password-env"
	OptPasswordStdin = "password-stdin"
	OptSSLMode       = "sslmode"
	OptSSLRootCert   = "sslrootcert"
	OptTimeout       = "connect-timeout"
)

// DefaultConnectTimeout is --connect-timeout's default, in seconds, and
// MaxConnectTimeout its ceiling: db.Connect bounds every attempt at 30 s
// itself, so a longer value would be a promise nothing keeps.
const (
	DefaultConnectTimeout = 15
	MaxConnectTimeout     = 30
)

// sslModes is --sslmode's values, weakest first: libpq's order, which
// redirected ranks by.
var sslModes = []pgmo.SSLMode{
	pgmo.SSLModeDisable, pgmo.SSLModeAllow, pgmo.SSLModePrefer,
	pgmo.SSLModeRequire, pgmo.SSLModeVerifyCA, pgmo.SSLModeVerifyFull,
}

// Options is the connection options a command that connects takes, after
// --profile (or its positional profile argument).
func Options() []spec.Option {
	modes := slicex.Map(sslModes, func(m pgmo.SSLMode) string { return string(m) })
	return []spec.Option{
		{Name: OptServer, Short: "S", Type: spec.TypeString, Env: "PGMS_SERVER",
			Help: "Host: a name, an IP address, a Unix-socket directory, or a comma-separated list (libpq's host)"},
		{Name: OptPort, Type: spec.TypeInt, Help: "Port (libpq's default, 5432, when neither this nor the profile, service or PGPORT gives one)"},
		{Name: OptDatabase, Short: "d", Type: spec.TypeString, Env: "PGMS_DATABASE", Help: "Database to connect to"},
		{Name: OptUser, Short: "U", Type: spec.TypeString, Env: "PGMS_USER", Help: "Role to log in as"},
		{Name: OptService, Type: spec.TypeString, Env: "PGMS_SERVICE",
			Help: "Entry in the connection service file (~/.pg_service.conf) supplying what is not given"},
		{Name: OptPasswordEnv, Type: spec.TypeString,
			Help: "Name of the environment variable holding the password"},
		{Name: OptPasswordStdin, Type: spec.TypeBool, Help: "Read the password from stdin"},
		{Name: OptSSLMode, Type: spec.TypeEnum, Enum: modes, Env: "PGMS_SSLMODE", Help: "TLS mode (libpq's sslmode)"},
		{Name: OptSSLRootCert, Type: spec.TypeString, Help: "CA file verify-ca and verify-full check the server certificate against"},
		{Name: OptTimeout, Type: spec.TypeInt, Default: fmt.Sprint(DefaultConnectTimeout),
			Help: fmt.Sprintf("Connect timeout in seconds, 1 to %d", MaxConnectTimeout)},
	}
}

// Target is a resolved connection: what to dial, and what the answer needs
// to say about where it came from.
type Target struct {
	Conn    config.Connection
	Profile string // the profile name as saved, or the generated name used; empty ad hoc
	// Ceiling is the profile's MaxAllow ceiling (config.Connection.Ceiling);
	// AllowAdmin ad hoc.
	Ceiling config.AllowClass
	// Password says where the password came from: "profile", "env:<VAR>",
	// "stdin", or "none" — libpq's chain (PGPASSWORD, the service file, the
	// password file) may still supply one (db.PasswordSource).
	Password string
	// SavedPasswordDropped is set when the profile had a password the
	// overrides made unusable.
	SavedPasswordDropped bool
	// ReadOnly has Open start every session read-only (db.RoleCLIRead).
	ReadOnly bool
	Timeout  time.Duration
}

// Resolve builds the connection inv asks for: profile (a saved connection
// found by config.Config.ProfileByName; empty for ad hoc) with every given
// connection option laid over it. Every failure is an *output.Error: a usage
// error, NOT_FOUND for an unknown profile, AUTH_FAILED for an unreadable
// password source.
func Resolve(inv *spec.Invocation, cfg *config.Config, profile string) (*Target, error) {
	t, base, err := resolveConn(inv, cfg, profile)
	if err != nil {
		return nil, err
	}
	c := t.Conn
	if profile != "" && redirected(base, c) {
		t.SavedPasswordDropped = base.Password != "" || base.PasswordUnreadable()
		c.Password = ""
	} else if c.Password != "" {
		t.Password = "profile"
	}
	if err := readPassword(inv, &c, t); err != nil {
		return nil, err
	}
	if t.Password == "none" {
		if src := db.PasswordSource(c); src != "" {
			t.Password = src
		}
	}
	t.Conn = c
	return t, nil
}

// Describe is where inv would connect, read as Resolve reads it but without
// reading a password (stdin is the handler's to read): the address, the
// database and the role as the fields give them. A call Resolve would refuse
// gets what could be read: empty strings at worst.
func Describe(inv *spec.Invocation, cfg *config.Config, profile string) (server, database, login string) {
	t, _, err := resolveConn(inv, cfg, profile)
	if err != nil {
		return "", "", ""
	}
	return Address(t.Conn), t.Conn.Database, t.Conn.User
}

// resolveConn is Resolve up to the password: the profile with the overrides
// laid over it, in t.Conn (the profile's saved password still in it), and
// the profile's own connection Resolve's password step compares against.
func resolveConn(inv *spec.Invocation, cfg *config.Config, profile string) (*Target, config.Connection, error) {
	t := &Target{Ceiling: config.AllowAdmin, Password: "none"}
	var base config.Connection
	if profile != "" {
		p, err := cfg.ProfileByName(profile)
		if err != nil {
			return nil, base, profileNotFound(cfg, profile)
		}
		base = p
		t.Profile = cmpOr(p.Profile, p.GeneratedName())
		t.Ceiling = p.Ceiling()
	}
	// Runtime-only: a saved connection always uses ordinary authentication,
	// and the command line cannot run the Entra sign-ins, which prompt.
	base.AuthMethod = config.AuthPassword

	c := base
	given := func(name string) bool { return inv.Given[name] }
	str := func(name string) string { s, _ := inv.Values[name].(string); return s }

	if given(OptServer) {
		host := strings.TrimSpace(str(OptServer))
		if host == "" {
			return nil, base, usage("--server is empty", "")
		}
		c.Host = host
	}
	if given(OptPort) {
		p := inv.Values[OptPort].(int)
		if p < 1 || p > 65535 {
			return nil, base, usage(fmt.Sprintf("--port %d: a port is 1 to 65535", p), "")
		}
		c.Port = p
	}
	if given(OptService) {
		c.Service = strings.TrimSpace(str(OptService))
	}
	// An ad-hoc call names its server, or a service that does: libpq's
	// fallbacks alone (PGHOST, a local socket) would connect an agent to
	// whatever happens to answer there.
	if profile == "" && c.Host == "" && c.Service == "" {
		return nil, base, usage("no server: give a profile (-p), --server or --service",
			"Run `pgms profile list` for the saved profiles.")
	}
	if given(OptDatabase) {
		c.Database = str(OptDatabase)
	}
	if given(OptUser) {
		c.User = str(OptUser)
	}
	if given(OptSSLMode) {
		c.SSLMode = pgmo.SSLMode(str(OptSSLMode))
	}
	if given(OptSSLRootCert) {
		c.SSLRootCert = str(OptSSLRootCert)
	}
	secs := inv.Values[OptTimeout].(int)
	if secs < 1 || secs > MaxConnectTimeout {
		return nil, base, usage(fmt.Sprintf("--connect-timeout %d: give 1 to %d seconds", secs, MaxConnectTimeout), "")
	}
	t.Timeout = time.Duration(secs) * time.Second
	t.Conn = c
	return t, base, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// redirected reports whether c sends the password somewhere base's sealing
// did not agree to: another host, port, role or service, or weaker TLS — the
// sslmode lowered, or the server certificate checked against another CA.
// The database is the same destination.
func redirected(base, c config.Connection) bool {
	return !strings.EqualFold(base.Host, c.Host) || dialPort(base.Port) != dialPort(c.Port) ||
		base.User != c.User || base.Service != c.Service ||
		sslRank(c.SSLMode) < sslRank(base.SSLMode) || base.SSLRootCert != c.SSLRootCert
}

// dialPort is p as dialled: 0 is the default port.
func dialPort(p int) int {
	if p == 0 {
		return config.DefaultPort
	}
	return p
}

// sslRank orders the modes by strength; "" dials as prefer, libpq's default.
func sslRank(m pgmo.SSLMode) int {
	if m == "" {
		m = pgmo.SSLModePrefer
	}
	return max(slices.Index(sslModes, m), 0)
}

// readPassword takes the password from --password-env or --password-stdin
// (at most one). Either replaces a saved one.
func readPassword(inv *spec.Invocation, c *config.Connection, t *Target) error {
	name, _ := inv.Values[OptPasswordEnv].(string)
	stdin, _ := inv.Values[OptPasswordStdin].(bool)
	if name == "" && !stdin {
		return nil
	}
	if name != "" && stdin {
		return usage("--password-env and --password-stdin both given", "Give one password source.")
	}
	if name != "" {
		v := ""
		if inv.Getenv != nil {
			v = inv.Getenv(name)
		}
		if v == "" {
			return output.NewError(output.CodeAuthFailed, fmt.Sprintf("--password-env %s: the variable is not set or empty", name), "")
		}
		c.Password, t.Password = v, "env:"+name
		return nil
	}
	if inv.Stdin == nil {
		return output.NewError(output.CodeAuthFailed, "--password-stdin: no stdin", "")
	}
	data, err := io.ReadAll(io.LimitReader(inv.Stdin, 64<<10))
	if err != nil {
		return output.NewError(output.CodeAuthFailed, "--password-stdin: "+err.Error(), "")
	}
	// One line: what `echo pw |` and PowerShell's pipe send.
	data, _, _ = bytes.Cut(data, []byte("\n"))
	data = bytes.TrimSuffix(data, []byte("\r"))
	if len(data) == 0 {
		return output.NewError(output.CodeAuthFailed, "--password-stdin: stdin held no password", "")
	}
	c.Password, t.Password = string(data), "stdin"
	return nil
}

// Address is the server c dials, as the envelope names it: host, with
// ":port" when the port is set and not 5432; "service <name>" when only a
// service names it; "" when nothing does.
func Address(c config.Connection) string {
	switch {
	case c.Host == "" && c.Service != "":
		return "service " + c.Service
	case c.Host == "":
		return ""
	}
	return config.HostPort(c.Host, c.Port)
}

func usage(msg, hint string) *output.Error {
	return output.NewError(output.CodeUsageError, msg, hint)
}

// profileNotFound is NOT_FOUND for name, with a did-you-mean over the saved
// profile names.
func profileNotFound(cfg *config.Config, name string) *output.Error {
	names := slicex.Map(cfg.Profiles(), func(p config.Connection) string { return p.Profile })
	hint := "Run `pgms profile list` for the saved profiles (`--all` adds unnamed recent connections)."
	if s := args.Suggest(name, names); s != "" {
		hint = fmt.Sprintf("Did you mean %s? ", s) + hint
	}
	return output.NewError(output.CodeNotFound, fmt.Sprintf("no profile or saved connection named %q", name), hint)
}

// ProfileNotFound is the NOT_FOUND error Resolve answers for an unknown
// profile, for commands that look one up themselves.
func ProfileNotFound(cfg *config.Config, name string) error { return profileNotFound(cfg, name) }

// ConnectFunc is db.Connect's shape, so tests can stand in for a server.
type ConnectFunc func(ctx context.Context, opts config.Connection, role db.Role) (*db.ServerConn, error)

// Open dials t as a command-line connection (db.RoleCLI, or
// db.RoleCLIRead when t.ReadOnly) within t.Timeout,
// mapping a failure to its exit code (Classify).
func Open(ctx context.Context, t *Target, connect ConnectFunc) (*db.ServerConn, error) {
	dctx, cancel := context.WithTimeout(ctx, t.Timeout)
	defer cancel()
	role := db.RoleCLI
	if t.ReadOnly {
		role = db.RoleCLIRead
	}
	sc, err := connect(dctx, t.Conn, role)
	if err != nil {
		timedOut := ctx.Err() == nil && errors.Is(dctx.Err(), context.DeadlineExceeded)
		return nil, Classify(err, timedOut, t)
	}
	return sc, nil
}

// SQLSTATEs a connect fails with when the server refused the credentials:
// 28P01 invalid_password, 28000 invalid_authorization_specification (no
// pg_hba.conf entry, a role that may not log in).
var authFailed = []string{"28P01", "28000"}

// Classify maps a connect failure to an *output.Error: TIMEOUT when the
// attempt ran out of time (timedOut, or a network timeout), AUTH_FAILED when
// the server refused the credentials, NOT_FOUND when the database does not
// exist (3D000), CONNECTION_FAILED otherwise. Keyed on SQLSTATEs and error
// types, never the text.
func Classify(err error, timedOut bool, t *Target) *output.Error {
	msg := err.Error()
	if pe, ok := pgmo.AsPgError(err); ok {
		switch {
		case slices.Contains(authFailed, pe.Code):
			hint := "Check the role and password, and the server's pg_hba.conf."
			if t != nil && t.Password == "profile" {
				hint = "The saved password was sent; if it changed, reconnect in the TUI with the new one, or pass --password-env/--password-stdin."
			}
			return output.NewError(output.CodeAuthFailed, msg, hint)
		case pe.Code == "3D000":
			return output.NewError(output.CodeNotFound, msg,
				"The database does not exist. Pass --database postgres to connect anyway.")
		}
	}
	ne, isNet := errors.AsType[net.Error](err)
	if timedOut || errors.Is(err, context.DeadlineExceeded) || (isNet && ne.Timeout()) {
		hint := ""
		if t != nil {
			hint = fmt.Sprintf("Raise --connect-timeout (now %d s, at most %d).", int(t.Timeout/time.Second), MaxConnectTimeout)
		}
		return output.NewError(output.CodeTimeout, msg, hint)
	}
	return output.NewError(output.CodeConnectionFailed, msg, "")
}
