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
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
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
	// Secrets are an SSH profile's opened SSH secret, for db.ConnectSSH.
	Secrets db.SSHSecrets
}

// Resolve builds the connection inv asks for: profile (a saved connection
// found by config.Config.ProfileByName; empty for ad hoc) with every given
// connection option laid over it. Every failure is an *output.Error: a usage
// error, NOT_FOUND for an unknown profile, AUTH_FAILED for an unreadable
// password source.
func Resolve(inv *spec.Invocation, cfg *config.Config, profile string) (*Target, error) {
	p, err := lookup(cfg, profile)
	if err != nil {
		return nil, err
	}
	if p != nil && p.SSH != nil {
		return resolveSSH(inv, cfg, *p)
	}
	t, base, err := resolveConn(inv, p)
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
	p, err := lookup(cfg, profile)
	if err != nil {
		return "", "", ""
	}
	t, _, err := resolveConn(inv, p)
	if err != nil {
		return "", "", ""
	}
	return Address(t.Conn), t.Conn.Database, t.Conn.User
}

// lookup is Lookup for a profile name, nil for an ad-hoc call ("").
func lookup(cfg *config.Config, profile string) (*config.Connection, error) {
	if profile == "" {
		return nil, nil
	}
	p, err := Lookup(cfg, profile)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// resolveConn is Resolve up to the password: the profile p (nil for an
// ad-hoc call) with the overrides laid over it, in t.Conn (the profile's
// saved password still in it), and the profile's own connection Resolve's
// password step compares against.
func resolveConn(inv *spec.Invocation, p *config.Connection) (*Target, config.Connection, error) {
	t := &Target{Ceiling: config.AllowAdmin, Password: "none"}
	var base config.Connection
	if p != nil {
		base = *p
		t.Profile = cmp.Or(p.Profile, p.GeneratedName())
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
	if p == nil && c.Host == "" && c.Service == "" {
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

// ProfileAmbiguous is the USAGE_ERROR for a name several saved profiles
// answer to (config.ErrProfileAmbiguous).
func ProfileAmbiguous(name string) error {
	return usage(fmt.Sprintf("%q matches more than one saved profile", name), "Rename one of them in the TUI.")
}

// Lookup is name's saved connection in cfg: NOT_FOUND or, for an
// ambiguous name, USAGE_ERROR; with cfg's SSH profiles unloadable,
// SSHFileError for every name.
func Lookup(cfg *config.Config, name string) (config.Connection, error) {
	// Fails closed: the unreadable file may hold an SSH alias of the name a
	// direct profile has, which must not take the route over.
	if err := cfg.SSHError(); err != nil {
		return config.Connection{}, SSHFileError(err)
	}
	c, err := cfg.ProfileByName(name)
	switch {
	case errors.Is(err, config.ErrProfileAmbiguous):
		return c, ProfileAmbiguous(name)
	case err != nil:
		return c, ProfileNotFound(cfg, name)
	}
	return c, nil
}

// SSHFileError is GENERAL_ERROR for an ssh_connections.json that could not
// be loaded (config.Config.SSHError), which hides every SSH profile.
func SSHFileError(err error) *output.Error {
	return output.NewError(output.CodeGeneralError, "The SSH profiles could not be read: "+err.Error(),
		"Repair or remove ssh_connections.json in the configuration directory.")
}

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
	var sc *db.ServerConn
	var err error
	if t.Conn.SSH != nil {
		sc, err = db.ConnectSSH(dctx, t.Conn, role, t.Secrets)
	} else {
		sc, err = connect(dctx, t.Conn, role)
	}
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
	if se, ok := errors.AsType[*db.SSHError](err); ok {
		return classifySSH(se, timedOut, t)
	}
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

// SSH profiles (contracts/cli-ssh-profile.md § Loader stages): the profile
// looked up by its metadata (step 1), then each check below in step order,
// the lowest failing step winning. No secret seal is opened before step 6;
// the command line never prompts.

// sshOverrides are the target overrides an SSH profile refuses by presence
// (step 3), flags then variables.
var sshOverrides = []string{"--server", "--port", "--user", "--service", "--sslrootcert",
	"PGMS_SERVER", "PGMS_USER", "PGMS_SERVICE", "PGMS_SSLROOTCERT"}

// PresenceEnv is the variable no option reads that an SSH profile still
// refuses (args.Options.PresenceEnv).
var PresenceEnv = []string{"PGMS_SSLROOTCERT"}

// Deferred is the options whose bad value an SSH profile reports its own
// refusal before (args.Options.Defer).
var Deferred = []string{OptSSLMode, OptPort}

// toolCommands are the commands running pg_dump, pg_dumpall or pg_restore,
// which an SSH route cannot reach (step 2).
var toolCommands = []string{"maint backup", "maint backup-globals", "maint restore"}

// checkProfile is step 1 for c, an SSH profile: USAGE_ERROR,
// ssh-unsupported, for one the command line cannot connect.
func checkProfile(c config.Connection) error {
	if c.SSHState == config.SSHStateInvalid {
		return sshUsage(db.ReasonUnsupported, fmt.Sprintf("the SSH profile %s is not valid", SSHDisplay(c)), "Open and correct it in the TUI.")
	}
	if c.SSH.Auth == config.SSHAuthAgent && runtime.GOOS == "windows" {
		return sshUsage(db.ReasonUnsupported, "the SSH agent is not supported on Windows",
			"Change the profile's SSH authentication in the TUI.")
	}
	return nil
}

// Refusal is steps 1 and 2 for cmd on c, an SSH profile: step 2 refuses a
// client-tool command, USAGE_ERROR, ssh-unsupported.
func Refusal(cmd *spec.Command, c config.Connection) error {
	if err := checkProfile(c); err != nil {
		return err
	}
	if cmd == nil || !slices.Contains(toolCommands, strings.Join(cmd.Path, " ")) {
		return nil
	}
	return sshUsage(db.ReasonUnsupported, strings.Join(cmd.Path, " ")+" runs a client tool, which cannot use an SSH profile",
		"Run it on a host that reaches the server directly.")
}

// CheckSSH is steps 1, 2, 3 and 5 for inv on c, an SSH profile: what a
// held parse error is checked against (args.Error.Seen), reading no seal.
func CheckSSH(inv *spec.Invocation, c config.Connection) error {
	if err := Refusal(inv.Command, c); err != nil {
		return err
	}
	if err := refuseOverrides(inv); err != nil {
		return err
	}
	return checkSSHMode(inv)
}

// refuseOverrides is step 3: every override present, whatever its value.
func refuseOverrides(inv *spec.Invocation) error {
	var given []string
	for _, n := range sshOverrides {
		if inv.Present[n] {
			given = append(given, n)
		}
	}
	if len(given) == 0 {
		return nil
	}
	return usage("an SSH profile's route cannot be overridden: "+strings.Join(given, ", "),
		"Change the profile in the TUI, or connect without -p.")
}

// checkSSHMode is step 5: an sslmode override, explicit before the
// variable, may only be verify-full.
func checkSSHMode(inv *spec.Invocation) error {
	m, as, ok := sslOverride(inv)
	if ok && m != string(pgmo.SSLModeVerifyFull) {
		return usage(fmt.Sprintf("%s %q: an SSH profile takes only verify-full", as, m),
			"Leave it out to use the profile's TLS mode.")
	}
	return nil
}

// sslOverride is the raw sslmode the caller set, and where, as inv's
// record has it: an empty variable sets none.
func sslOverride(inv *spec.Invocation) (mode, as string, ok bool) {
	if !inv.Given[OptSSLMode] {
		return "", "", false
	}
	s, _ := inv.Values[OptSSLMode].(string)
	if inv.Present["--"+OptSSLMode] {
		return s, "--" + OptSSLMode, true
	}
	return s, "PGMS_SSLMODE", true
}

// resolveSSH is Resolve for c, an SSH profile found by its metadata in
// cfg: steps 1 and 3 to 6; step 2 is the gate's, the client-tool commands
// all being gated. Step 7 (the effective TLS) is the dial's, before any SSH
// access.
func resolveSSH(inv *spec.Invocation, cfg *config.Config, c config.Connection) (*Target, error) {
	if err := checkProfile(c); err != nil {
		return nil, err
	}
	if err := refuseOverrides(inv); err != nil {
		return nil, err
	}
	secs := inv.Values[OptTimeout].(int)
	if secs < 1 || secs > MaxConnectTimeout {
		return nil, usage(fmt.Sprintf("--connect-timeout %d: give 1 to %d seconds", secs, MaxConnectTimeout), "")
	}
	key := readKey()
	seals, _ := cfg.SSHSealsOf(c.RecordID)
	if config.AuthorizeRoute(key, &c, seals) != config.SSHStateValid {
		return nil, notAuthorized(c)
	}
	if err := checkSSHMode(inv); err != nil {
		return nil, err
	}
	dbpw, secret, st := config.OpenCredentials(key, &c, seals)
	if dbpw != nil {
		defer dbpw.Drop()
	}
	switch st {
	case config.SSHStateValid:
	case config.SSHStateNoSecretSaved:
		return nil, sshError(output.CodeAuthFailed, db.ReasonSecretMissing,
			fmt.Sprintf("the SSH profile %s has no saved SSH password, and the command line never prompts", SSHDisplay(c)),
			"Connect once in the TUI with Remember Password ticked.")
	default:
		return nil, notAuthorized(c)
	}
	t := &Target{Profile: SSHDisplay(c), Ceiling: c.Ceiling(), Password: "none", Timeout: time.Duration(secs) * time.Second}
	if dbpw != nil {
		c.Password, t.Password = string(dbpw.Value()), "profile"
	}
	if err := readPassword(inv, &c, t); err != nil {
		if secret != nil {
			secret.Drop()
		}
		return nil, err
	}
	// secret stays for the dial, which reads it lazily.
	if secret != nil {
		get := func() []byte { return secret.Value() }
		if secret.Kind() == config.SecretSSHPassphrase {
			t.Secrets.Passphrase = get
		} else {
			t.Secrets.Password = get
		}
	}
	if inv.Given[OptDatabase] {
		c.Database, _ = inv.Values[OptDatabase].(string)
	}
	if _, _, ok := sslOverride(inv); ok {
		c.SSLMode = pgmo.SSLModeVerifyFull
	}
	c.SSHState, c.AuthMethod = config.SSHStateValid, config.AuthPassword
	t.Conn = c
	// Once the route is pinned, a TLS mode below verify-full warns, on
	// stderr only.
	t.Secrets.Pinned = func(m string) {
		if m != string(pgmo.SSLModeVerifyFull) && inv.Stderr != nil {
			fmt.Fprintf(inv.Stderr, "pgms: warning: the SSH profile's TLS mode %s is below verify-full\n", m)
		}
	}
	return t, nil
}

// readKey is pgms.key, nil when it cannot be read: no route then opens.
func readKey() []byte {
	p, err := config.OpenPrivateDir(config.ConfigDir())
	if err != nil {
		return nil
	}
	defer p.Close()
	key, _ := p.ReadKey()
	return key
}

func notAuthorized(c config.Connection) error {
	return sshError(output.CodeAuthFailed, db.ReasonRouteNotAuthorized,
		fmt.Sprintf("the SSH profile %s is not authorized on this machine", SSHDisplay(c)),
		"Open it in the TUI and connect once to authorize it again.")
}

func sshUsage(reason, msg, hint string) error {
	return sshError(output.CodeUsageError, reason, msg, hint)
}

func sshError(code output.Code, reason, msg, hint string) *output.Error {
	e := output.NewError(code, msg, hint)
	e.Reason = reason
	return e
}

// SSHDisplay is how the command line names an SSH profile: its alias, else
// "<db host:port> via <ssh token>", no user.
func SSHDisplay(c config.Connection) string {
	if c.Profile != "" {
		return c.Profile
	}
	return config.HostPort(c.Host, c.Port) + " via " + config.RouteOf(&c).SSHToken
}

// sshCodes are the SSH reasons whose code is not CONNECTION_FAILED.
var sshCodes = map[string]output.Code{
	db.ReasonUnsupported:        output.CodeUsageError,
	db.ReasonTLSConflict:        output.CodeUsageError,
	db.ReasonAuthUnsupported:    output.CodeAuthFailed,
	db.ReasonAuthFailed:         output.CodeAuthFailed,
	db.ReasonSecretMissing:      output.CodeAuthFailed,
	db.ReasonRouteNotAuthorized: output.CodeAuthFailed,
	db.ReasonTimeout:            output.CodeTimeout,
}

// classifySSH is classify for an SSH route's failure: its local text, and
// the reason and attempt id once final (a provisional error has neither).
// A PostgreSQL failure (pg-*) and a cancellation keep the direct
// classification by the cause, with no reason.
func classifySSH(se *db.SSHError, timedOut bool, t *Target) *output.Error {
	msg := se.Error()
	var e *output.Error
	if strings.HasPrefix(se.Reason, "pg-") || se.Reason == db.ReasonCanceled {
		if cause := db.SSHCause(se); cause != nil {
			e = Classify(cause, timedOut, t)
			e.Message = msg
		} else {
			e = output.NewError(output.CodeConnectionFailed, msg, "")
		}
	} else {
		code, ok := sshCodes[se.Reason]
		if !ok {
			code = output.CodeConnectionFailed
		}
		hint := ""
		switch {
		case code == output.CodeTimeout && t != nil:
			hint = fmt.Sprintf("Raise --connect-timeout (now %d s, at most %d).", int(t.Timeout/time.Second), MaxConnectTimeout)
		case se.Reason == db.ReasonHostUnknown:
			hint = "Connect once in the TUI to verify and pin the SSH host key."
		}
		if tc, ok := errors.AsType[*config.SSHTLSConflictError](db.SSHCause(se)); ok {
			hint = tc.Error() + ": pass --sslmode verify-full."
		}
		e = sshError(code, se.Reason, msg, hint)
	}
	if !se.Final() {
		e.Reason = ""
		return e
	}
	if se.Reason != db.ReasonServiceStub {
		e.AttemptID = se.AttemptID
	}
	return e
}
