// Package db wraps pgmo for pgms's connection management: the one
// conversion from a saved config.Connection to the pgmo.ConnectionOptions it
// dials, the application_name each kind of connection reports, the
// ServerConn the UI holds, and what its role may do (capabilities.go).
//
// gossms's internal/db at 765e0891e2a3 adapted.
package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
)

// connectTimeout bounds one connection attempt per host (dial, TLS, login),
// as connect_timeout. pgmo's version read after it is bounded by Connect's
// ctx alone.
const connectTimeout = 30 * time.Second

// Role says what a connection is for, which decides the application_name it
// reports in pg_stat_activity and the server log (D5), as SSMS names its
// sessions per window type.
type Role int

const (
	// RoleExplorer is Object Explorer and everything reading through it.
	RoleExplorer Role = iota
	// RoleQuery is a query panel's own connection.
	RoleQuery
	// RoleActivityMonitor is the Activity Monitor's collectors.
	RoleActivityMonitor
	// RoleCLI is a command-line call's connection (internal/cli): one per
	// process, so agents' sessions are told apart from the TUI's in
	// pg_stat_activity.
	RoleCLI
	// RoleCLIRead is RoleCLI for a call held at reading: its sessions start
	// read-only (readOnly).
	RoleCLIRead
)

// ApplicationName returns the application_name a connection in role r
// reports.
func (r Role) ApplicationName() string {
	switch r {
	case RoleQuery:
		return "pgMS - Query"
	case RoleActivityMonitor:
		return "pgMS - Activity Monitor"
	case RoleCLI, RoleCLIRead:
		return "pgMS - CLI"
	default:
		return "pgMS"
	}
}

// ServerConn is a connected pgmo.Server plus the saved connection it was
// opened from and what its role may do.
type ServerConn struct {
	Opts   config.Connection
	Server *pgmo.Server

	capabilityFields
	// systemID is the cluster's system identifier, 0 until read
	// (ProbeSystemID).
	systemID  atomic.Uint64
	entra     *entraOwner
	entraPool *pgxpool.Config
	entraRoot bool
	// ssh and sshPin are an SSH route's lease on its tunnel and its pinned
	// route, released once by Close.
	ssh        *sshLease
	sshPin     *sshPin
	sshOnce    sync.Once
	sshSecrets SSHSecrets // what its children dial with

	// closed is atomic: Close runs on the UI goroutine while loaders ask
	// IsOpen from theirs. Not derived from Server.Context(), so a bare
	// &ServerConn{} (tests) reads open.
	closed atomic.Bool
}

// Connect opens a connection for role. Cancelling ctx aborts the attempt in
// flight; connectTimeout applies per host. ctx covers only the attempt:
// the connection lives until Close.
//
// A Custom Properties entry Connect would refuse fails here, before
// anything is dialled, worded for the Connect dialog (ParseExtraProperties).
//
// An Object Explorer connection also probes its cluster-scope capabilities
// under ctx (ProbeCapabilities); other roles would pay a round trip for an
// answer nothing reads.
func Connect(ctx context.Context, opts config.Connection, role Role) (*ServerConn, error) {
	if opts.SSH != nil {
		return dialSSH(ctx, opts, role, nil, SSHSecrets{})
	}
	co, err := ToOptions(opts, role)
	if err != nil {
		return nil, err
	}
	return dial(ctx, opts, co, role)
}

// dial is Connect once opts have become co.
func dial(ctx context.Context, opts config.Connection, co pgmo.ConnectionOptions, role Role) (*ServerConn, error) {
	srv, err := pgmo.Connect(ctx, co)
	if err != nil {
		return nil, err
	}
	return newServerConn(ctx, opts, srv, role), nil
}

// SSHSecrets are what an SSH connect is given beyond its record: the
// password or the key's passphrase, read only when the credentials are
// resolved, and the pin a TOFU acceptance committed (TrustHostKey).
// Pinned, when set, is told the effective sslmode once ConnectSSH pinned the
// route, before any dial; a child connection's dial does not call it.
type SSHSecrets struct {
	Password, Passphrase func() []byte
	Trusted              *HostKeyOffer
	Pinned               func(tlsMode string)
}

// ConnectSSH is Connect on opts' SSH route with secrets.
func ConnectSSH(ctx context.Context, opts config.Connection, role Role, secrets SSHSecrets) (*ServerConn, error) {
	return dialSSH(ctx, opts, role, nil, secrets)
}

// dialSSH is Connect on an SSH route: the route pinned (pin, nil to pin
// opts' own), every dial through its tunnel, never a direct one.
func dialSSH(ctx context.Context, opts config.Connection, role Role, pin *sshPin, secrets SSHSecrets) (*ServerConn, error) {
	// Fail closed (data-model §4): a record not authorized gets no
	// credential read, lease or dial.
	if opts.SSHState != config.SSHStateValid {
		if pin != nil {
			pin.release()
		}
		reason := ReasonRouteNotAuthorized
		switch opts.SSHState {
		case config.SSHStateInvalid:
			reason = ReasonUnsupported
		case config.SSHStateNoSecretSaved:
			reason = ReasonSecretMissing
		}
		return nil, refuseSSH(sshStartFields(config.SnapshotOf(&opts)), reason, SSHPhaseStart, errors.New("ssh: record state "+string(opts.SSHState)))
	}
	if pin == nil {
		var err error
		if pin, err = pinSSHRoute(config.SnapshotOf(&opts), "", config.OSTLSHost(), sshStubs); err != nil {
			return nil, refusePin(sshStartFields(config.SnapshotOf(&opts)), err)
		}
		if secrets.Pinned != nil {
			secrets.Pinned(pin.TLS.Mode)
		}
	}
	co, err := sshToOptions(opts, role, pin)
	if err == nil {
		var creds *sshCredentials
		if creds, err = resolveSSHCredentials(opts.SSH, secrets.Password, secrets.Passphrase); err == nil {
			if secrets.Trusted != nil {
				creds.committed = secrets.Trusted.committed
			}
			l := tunnels.acquire(pin.Snap, opts.SSH, creds, connectTimeout)
			var srv *pgmo.Server
			if srv, err = connectOverTunnel(ctx, co, l); err == nil {
				sc := newServerConn(ctx, opts, srv, role)
				sc.ssh, sc.sshPin, sc.sshSecrets = l, pin, secrets
				return sc, nil
			}
			pin.release()
			return nil, err
		}
	}
	pin.release()
	if se, ok := errors.AsType[*SSHError](err); ok && !se.Final() {
		return nil, refuseSSHAs(sshStartFields(config.SnapshotOf(&opts)), se)
	}
	return nil, refusePin(sshStartFields(config.SnapshotOf(&opts)), err)
}

// newServerConn is Connect's tail over a connected srv; ctx is the
// caller's, for the capability probe.
func newServerConn(ctx context.Context, opts config.Connection, srv *pgmo.Server, role Role) *ServerConn {
	sc := &ServerConn{Opts: opts, Server: srv}
	if role == RoleExplorer {
		sc.ProbeCapabilities(ctx)
	}
	return sc
}

// ToOptions is the single conversion from config.Connection to the
// pgmo.ConnectionOptions Connect dials, used by the Connect dialog's preview
// too, so what it shows is what is sent. An empty field stays empty, so
// libpq's chain — the service's entry, PG* variables, the password file —
// supplies it (D7).
func ToOptions(opts config.Connection, role Role) (pgmo.ConnectionOptions, error) {
	if opts.AuthMethod != config.AuthPassword {
		return pgmo.ConnectionOptions{}, errors.New("manual server Connect is required for Entra; ordinary connection options are unavailable")
	}
	params, err := ParseExtraProperties(opts.ExtraProperties)
	if err != nil {
		return pgmo.ConnectionOptions{}, err
	}
	co := pgmo.ConnectionOptions{
		Host:            opts.Host,
		Port:            opts.Port,
		Database:        opts.Database,
		User:            opts.User,
		Password:        opts.Password,
		Service:         opts.Service,
		SSLMode:         opts.SSLMode,
		SSLRootCert:     opts.SSLRootCert,
		ApplicationName: role.ApplicationName(),
		ConnectTimeout:  connectTimeout,
		Params:          params,
	}
	if role == RoleCLIRead {
		readOnly(&co)
	}
	return co, nil
}

// readOnly makes every session of co start with default_transaction_read_only
// on, over a Custom Properties entry of that name. It is a startup parameter,
// not a SET, so RESET ALL and DISCARD ALL return to it, and it wins over the
// server's, the database's and the role's own setting.
//
// target_session_attrs' read-write and read-only test that very setting, so
// one would refuse every server and the other accept any: they become primary
// and standby, which test recovery instead.
func readOnly(co *pgmo.ConnectionOptions) {
	const setting = "default_transaction_read_only"
	params := map[string]string{setting: "on"}
	for k, v := range co.Params {
		if !strings.EqualFold(k, setting) {
			params[k] = v
		}
	}
	co.Params = params
	cs, err := co.ConnectionString(false)
	if err != nil {
		return // the dial says why
	}
	cfg, err := pgconn.ParseConfig(cs) // resolves the service file and PGTARGETSESSIONATTRS
	if err != nil || cfg.ValidateConnect == nil {
		return
	}
	switch reflect.ValueOf(cfg.ValidateConnect).Pointer() {
	case reflect.ValueOf(pgconn.ValidateConnectTargetSessionAttrsReadWrite).Pointer():
		co.TargetSessionAttrs = pgmo.TargetSessionPrimary
	case reflect.ValueOf(pgconn.ValidateConnectTargetSessionAttrsReadOnly).Pointer():
		co.TargetSessionAttrs = pgmo.TargetSessionStandby
	}
}

// BuildConnectionString is the Connect dialog's Connection String tab: opts
// as one keyword/value string, password masked (pgmo.MaskedPassword), every
// parameter pgMS sends but application_name and connect_timeout, which the
// dialog does not offer and the user cannot change.
func BuildConnectionString(opts config.Connection) (string, error) {
	co, err := ToOptions(opts, RoleExplorer)
	if err != nil {
		return "", err
	}
	co.ApplicationName, co.ConnectTimeout = "", 0
	return co.ConnectionString(true)
}

// dialogKeywords are the connection keywords a Connect dialog field sets, or
// pgMS itself; Custom Properties refuses them by name rather than leaving
// pgmo to refuse them in its own terms.
var dialogKeywords = map[string]string{
	"host": "Host", "hostaddr": "Host", "port": "Port", "dbname": "Database",
	"database": "Database", "user": "User", "password": "Password",
	"service": "Service", "sslmode": "SSL Mode", "sslrootcert": "Root Certificate",
	"application_name": "", "connect_timeout": "",
}

// ParseExtraProperties reads the Connect dialog's Custom Properties: server
// runtime parameters (search_path, statement_timeout, …) as key=value
// entries separated by ';', '&' or line breaks, surrounding spaces trimmed.
// nil for none.
//
// Refused, each worded for the dialog: an entry that is not key=value, a key
// given twice, a key a dialog field sets, and whatever pgmo refuses as a
// runtime parameter (a connection keyword such as passfile, a name that is
// not a setting's).
func ParseExtraProperties(s string) (map[string]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	out := map[string]string{}
	seen := map[string]string{}
	for entry := range strings.FieldsFuncSeq(s, func(r rune) bool {
		return r == ';' || r == '&' || r == '\n' || r == '\r'
	}) {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		k, v, ok := strings.Cut(entry, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("custom property %q is not key=value", entry)
		}
		lk := strings.ToLower(k)
		if field, reserved := dialogKeywords[lk]; reserved {
			if field == "" {
				return nil, fmt.Errorf("custom property %q is set by pgMS itself", k)
			}
			return nil, fmt.Errorf("custom property %q is the %s field's — set it there", k, field)
		}
		if prev, dup := seen[lk]; dup {
			return nil, fmt.Errorf("custom properties %q and %q name the same setting", prev, k)
		}
		seen[lk] = k
		out[k] = strings.TrimSpace(v)
	}
	// pgmo's own checks (a setting's name, not a connection keyword), with
	// its Go-side wording replaced.
	if _, err := (pgmo.ConnectionOptions{Params: out}).ConnectionString(true); err != nil {
		msg := err.Error()
		if i := strings.Index(msg, "Params key "); i >= 0 {
			msg = msg[i+len("Params key "):]
			msg = strings.Replace(msg, "write it in ConnString", "Custom Properties takes runtime parameters only", 1)
		}
		return nil, errors.New("custom property " + msg)
	}
	return out, nil
}

// PasswordSource names where a connection without a typed password gets one
// from, libpq's chain resolved as pgx resolves it: "PGPASSWORD", "the
// service file" or "the password file". "" when a password is typed, when
// nothing supplies one, and when the options do not resolve (a missing
// service, an unreadable certificate) — the dial will say why.
func PasswordSource(opts config.Connection) string {
	if opts.Password != "" {
		return ""
	}
	co, err := ToOptions(opts, RoleExplorer)
	if err != nil {
		return ""
	}
	cs, err := co.ConnectionString(false)
	if err != nil {
		return ""
	}
	cfg, err := pgconn.ParseConfig(cs)
	if err != nil || cfg.Password == "" {
		return ""
	}
	switch {
	case os.Getenv("PGPASSWORD") != "":
		return "PGPASSWORD"
	case serviceHasPassword(cs):
		return "the service file"
	}
	return "the password file"
}

// serviceHasPassword reports whether the options in connection string cs
// read a password from their service's entry: pgx, with the password file
// pointed at the null device, still finds one.
func serviceHasPassword(cs string) bool {
	cfg, err := pgconn.ParseConfig(cs + " passfile=" + os.DevNull)
	return err == nil && cfg.Password != ""
}

// Close disconnects: pgmo's Close cancels Server.Context() (every statement
// in flight) before closing the pools.
func (sc *ServerConn) Close() {
	if sc == nil {
		return
	}
	sc.closed.Store(true)
	if sc.entraRoot {
		sc.InvalidateEntra()
	}
	if sc.ssh != nil {
		// The owner close fences at once and drains in the background.
		sc.sshOnce.Do(func() { sc.ssh.ownerClose(sc.Server.Close, sc.sshPin.release) })
		return
	}
	if sc.Server != nil {
		sc.Server.Close()
	}
}

// IsOpen reports whether sc is non-nil and not yet closed. Safe from any
// goroutine.
func (sc *ServerConn) IsOpen() bool {
	return sc != nil && !sc.closed.Load()
}

// Label is the Object Explorer root's text: "host[:port] (user, PostgreSQL
// 18.1)", from what the connection resolved to — the service's host, the
// default user — rather than the fields, which may be empty. Port 5432 is
// not shown. A nil Server falls back to the fields and leaves the version
// out.
func (sc *ServerConn) Label() string {
	name, user := sc.Address(), sc.User()
	version := ""
	if sc.Server != nil {
		version = sc.Server.Version().String()
	}
	switch {
	case user != "" && version != "":
		return fmt.Sprintf("%s (%s, %s)", name, user, version)
	case user != "":
		return fmt.Sprintf("%s (%s)", name, user)
	}
	return name
}

// Address is Label's "host[:port]" alone: the server, for a heading that
// names its release apart (the Activity Monitor's).
func (sc *ServerConn) Address() string {
	host, port := sc.Endpoint()
	if host == "" {
		host = sc.Opts.DisplayName()
	}
	return config.HostPort(host, port)
}

// ShortAddress is Address for a heading with no saved profile to name it:
// an Azure Database for PostgreSQL or Fabric HorizonDB host is cut to its
// first label ("orders" for orders.postgres.database.azure.com), the port
// kept; any other host — an IP literal, an on-premises name — is Address
// unchanged. gossms ff18f68's short Azure/Fabric name.
func (sc *ServerConn) ShortAddress() string {
	host, port := sc.Endpoint()
	lower := strings.ToLower(host)
	if !strings.HasSuffix(lower, azureHostSuffix) && !strings.HasSuffix(lower, fabricHostSuffix) {
		return sc.Address()
	}
	short, _, _ := strings.Cut(host, ".")
	return config.HostPort(short, port)
}

// ClusterKey keys the cluster the connection reached: config.InstanceKey of
// its Endpoint, so two connections to one address share it whatever their
// fields said; through an SSH tunnel, plus the route.
func (sc *ServerConn) ClusterKey() string {
	c := sc.Opts
	c.Host, c.Port = sc.Endpoint()
	return c.InstanceKey()
}

// Cluster is what the backup history finds the cluster's backups by: its
// address, and its system identifier once ProbeSystemID has read it.
func (sc *ServerConn) Cluster() config.Cluster {
	c := config.Cluster{Key: sc.ClusterKey()}
	if id := sc.systemID.Load(); id != 0 {
		c.SystemID = strconv.FormatUint(id, 10)
	}
	return c
}

// ProbeSystemID reads the cluster's system identifier for Cluster, once, best
// effort: a role may be refused it, and the address then stands alone.
// ProbeCapabilities calls it; a connection of another role does so itself.
func (sc *ServerConn) ProbeSystemID(ctx context.Context) {
	if sc.systemID.Load() != 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, capabilityProbeTimeout)
	defer cancel()
	if id, err := sc.Server.SystemIdentifier(ctx); err == nil {
		sc.systemID.Store(id)
	}
}

// Endpoint is the host and port the connection is on, a service's or the
// environment's included; of several hosts, the one that answered. A nil
// Server falls back to the fields: host "" when they name none, port
// DefaultPort when it is blank.
func (sc *ServerConn) Endpoint() (host string, port int) {
	if sc.Server != nil {
		if ep := sc.Server.Endpoint(); ep != (pgmo.Endpoint{}) {
			return ep.Host, ep.Port
		}
	}
	host, port = sc.Opts.Host, sc.Opts.Port
	if port == 0 {
		port = config.DefaultPort
	}
	return host, port
}

// Options is ToOptions of the connection's own fields for something else
// that must reach the same server — pg_dump, another connection: pinned to
// the Endpoint, since of several hosts another could answer this time. An
// SSH connection has none (FR-081): a tool would connect around the tunnel.
func (sc *ServerConn) Options(role Role) (pgmo.ConnectionOptions, error) {
	if sc.Opts.SSH != nil {
		return pgmo.ConnectionOptions{}, ErrToolsDirectOnly
	}
	return sc.pinnedOptions(sc.Opts, role)
}

// ErrToolsDirectOnly is Options' refusal on an SSH connection.
var ErrToolsDirectOnly = errors.New("the client tools run only on a direct connection, not through an SSH tunnel")

// pinnedOptions is ToOptions, pinned to sc's Endpoint while sc is open. A
// closed sc pins nothing: Reconnect resolves the hosts again.
func (sc *ServerConn) pinnedOptions(opts config.Connection, role Role) (pgmo.ConnectionOptions, error) {
	co, err := ToOptions(opts, role)
	if err != nil || sc.Server == nil || !sc.IsOpen() {
		return co, err
	}
	ep := sc.Server.Endpoint()
	if ep == (pgmo.Endpoint{}) {
		return co, nil
	}
	return co.PinnedTo(ep)
}

// User is the role the connection logged in as: what libpq's chain resolved
// (the service's user, PGUSER, the OS user) when the field is empty. ""
// for a nil Server, which falls back to nothing resolved.
func (sc *ServerConn) User() string {
	if sc.Server != nil {
		if p := sc.Server.Pool(); p != nil {
			return p.Config().ConnConfig.User
		}
	}
	return sc.Opts.User
}
