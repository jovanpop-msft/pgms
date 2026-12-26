package db

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
)

const azurePostgresScope = "https://ossrdbms-aad.database.windows.net/.default"

// EntraDraft contains unsaved identity inputs, separate from profile-facing settings.
type EntraDraft struct {
	Connection                     config.Connection
	TenantID, ClientID, TokenScope string
}

// EntraConfig is an immutable, token-free configuration validated before sign-in.
type EntraConfig struct {
	connection         config.Connection
	tenantID, clientID string
	scope              string
	fabric             bool
	pool               *pgxpool.Config
}

// ConnectTimeout bounds the database phase, including preview compute startup.
func (c *EntraConfig) ConnectTimeout() time.Duration {
	if c != nil && c.fabric {
		return 2 * time.Minute
	}
	return connectTimeout
}

// ValidateEntra performs static validation only; it neither signs in nor dials.
func ValidateEntra(draft EntraDraft) (*EntraConfig, error) {
	c := draft.Connection
	if c.SSH != nil {
		return nil, errors.New("an SSH connection does not support Entra authentication")
	}
	if c.AuthMethod != config.AuthEntraMFA && c.AuthMethod != config.AuthEntraDeviceCode {
		return nil, errors.New("select an Entra authentication method")
	}
	host := strings.ToLower(strings.TrimSpace(c.Host))
	fabric, err := entraHost(host)
	if err != nil {
		return nil, err
	}
	if c.Port == 0 {
		c.Port = config.DefaultPort
	}
	if c.Port < 1 || c.Port > 65535 {
		return nil, errors.New("the Entra Port must be between 1 and 65535")
	}
	if strings.TrimSpace(c.Database) == "" || strings.TrimSpace(c.User) == "" {
		return nil, errors.New("sign-in requires Database and User Name")
	}
	if strings.ContainsRune(c.Database, 0) || strings.ContainsRune(c.User, 0) {
		return nil, errors.New("the Entra Database and User Name cannot contain NUL")
	}
	if fabric && c.Database != "postgres" {
		return nil, errors.New("the Fabric HorizonDB preview supports only database postgres")
	}
	tenant, client := draft.TenantID, draft.ClientID
	if client != "" && !entraIdentityValue(client) {
		return nil, errors.New("the Client ID must not contain whitespace or control characters")
	}
	if tenant != "" && !entraIdentityValue(tenant) {
		return nil, errors.New("the Tenant ID must not contain whitespace or control characters")
	}
	scope := azurePostgresScope
	// HorizonDB's connection sample requests the oss-rdbms resource too.
	if fabric && draft.TokenScope != "" {
		scope = strings.TrimSpace(draft.TokenScope)
		if !entraIdentityValue(scope) {
			return nil, errors.New("the Fabric Token Scope must be a single scope without embedded whitespace or control characters")
		}
	}
	if err := entraEnvironmentError(os.Environ()); err != nil {
		return nil, err
	}
	// Copy only supported inputs. Stale password/service/profile fields never
	// become effective settings or escape in the connected server's Opts.
	c = config.Connection{
		AuthMethod: c.AuthMethod, Host: host, Port: c.Port,
		Database: c.Database, User: c.User, SSLMode: pgmo.SSLModeVerifyFull,
		SSLRootCert: c.SSLRootCert,
	}
	cfg := &EntraConfig{connection: c, tenantID: tenant, clientID: client, scope: scope, fabric: fabric}
	ca := c.SSLRootCert
	if ca == "" {
		ca = "system"
	}
	values := url.Values{
		"dbname": {c.Database}, "user": {c.User},
		"sslmode": {"verify-full"}, "sslrootcert": {ca},
		"sslcertmode": {"disable"}, "passfile": {os.DevNull},
		"application_name": {RoleExplorer.ApplicationName()},
		"connect_timeout":  {strconv.Itoa(int(cfg.ConnectTimeout().Seconds()))},
	}
	// libpq URI parameters use percent escapes; '+' is a literal, not a space.
	u := url.URL{Scheme: "postgresql", Host: net.JoinHostPort(host, strconv.Itoa(c.Port)), RawQuery: strings.ReplaceAll(values.Encode(), "+", "%20")}
	pool, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		return nil, errors.New("connection configuration failed; check Root Certificate and explicit connection fields")
	}
	pgmo.UseCancelRequests(&pool.ConnConfig.Config)
	pgmo.UseNoticeRouting(&pool.ConnConfig.Config)
	pgmo.UseUTF8(&pool.ConnConfig.Config)
	cfg.pool = pool
	return cfg, nil
}

func entraIdentityValue(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

// The DNS suffixes of Azure Database for PostgreSQL and Fabric HorizonDB
// servers: the hosts an Entra sign-in accepts and whose captions are cut to
// their first label (ServerConn.ShortAddress).
const (
	azureHostSuffix  = ".postgres.database.azure.com"
	fabricHostSuffix = ".horizondb.fabric.microsoft.com"
)

func entraHost(host string) (bool, error) {
	fabric := strings.HasSuffix(host, fabricHostSuffix)
	suffix := azureHostSuffix
	if fabric {
		suffix = fabricHostSuffix
	}
	prefix, ok := strings.CutSuffix(host, suffix)
	if ok && len(host) <= 253 && (fabric || !strings.Contains(prefix, ".")) {
		valid := true
		for label := range strings.SplitSeq(prefix, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				valid = false
				break
			}
			for _, r := range label {
				if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
					valid = false
				}
			}
		}
		if valid {
			return fabric, nil
		}
	}
	return false, errors.New("sign-in requires a canonical Azure PostgreSQL or Fabric HorizonDB hostname")
}

// Keep this boundary in sync with the pinned pgx parseEnvSettings, not all PG* names.
var entraPGEnv = []string{
	"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPASSFILE",
	"PGAPPNAME", "PGCONNECT_TIMEOUT", "PGSSLMODE", "PGSSLKEY", "PGSSLCERT",
	"PGSSLCERTMODE", "PGSSLSNI", "PGSSLROOTCERT", "PGSSLPASSWORD",
	"PGSSLNEGOTIATION", "PGTARGETSESSIONATTRS", "PGSERVICE", "PGSERVICEFILE",
	"PGTZ", "PGOPTIONS", "PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION",
	"PGCHANNELBINDING", "PGREQUIREAUTH",
}

func entraEnvironmentError(environ []string) error {
	var names []string
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		if name == "PGSSLCERTMODE" ||
			value != "" && (slices.Contains(entraPGEnv, name) || name == "SSL_CERT_FILE" || name == "SSL_CERT_DIR") {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	return fmt.Errorf("sign-in does not support environment overrides: %s", strings.Join(slices.Compact(names), ", "))
}

const entraSignInRequired = "Sign-in required; disconnect and connect again"
const entraRootRecovery = "disconnect and connect again from the server root"

//lint:ignore ST1005 The authentication contract specifies this user-facing message verbatim.
var errEntraSignInRequired = errors.New(entraSignInRequired)

// EntraToken is a single-use acquisition result, never profile-facing data.
type EntraToken struct {
	mu      sync.Mutex
	value   string
	expires time.Time
	config  *EntraConfig
}

func (*EntraToken) String() string   { return "[private Entra token]" }
func (*EntraToken) GoString() string { return "[private Entra token]" }

type entraOwner struct {
	mu          sync.Mutex
	value       string
	expires     time.Time
	active      bool
	established bool
	ctx         context.Context
	cancel      context.CancelFunc
	key         string
	config      *EntraConfig
}

var entraGeneration atomic.Uint64

func newEntraOwner(cfg *EntraConfig, token *EntraToken) (*entraOwner, error) {
	if cfg == nil || cfg.pool == nil || token == nil {
		return nil, errors.New("sign-in requires validated configuration and an acquired token")
	}
	token.mu.Lock()
	defer token.mu.Unlock()
	if token.config != cfg || token.value == "" {
		return nil, errors.New("the Entra token is missing, already used, or belongs to another configuration")
	}
	lifetime, cancel := context.WithCancel(context.Background())
	o := &entraOwner{
		value: token.value, expires: token.expires, active: true,
		ctx: lifetime, cancel: cancel, config: cfg,
		key: "entra-workspace-" + strconv.FormatUint(entraGeneration.Add(1), 10),
	}
	token.value, token.expires, token.config = "", time.Time{}, nil
	return o, nil
}

func (o *entraOwner) invalidate() {
	o.mu.Lock()
	o.active, o.value, o.expires = false, "", time.Time{}
	o.mu.Unlock()
	o.cancel()
}

func (o *entraOwner) check(ctx context.Context, now time.Time, validity bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !o.active || o.ctx.Err() != nil {
		return errEntraSignInRequired
	}
	if validity && (o.value == "" || o.expires.Sub(now) < time.Minute) {
		return errEntraSignInRequired
	}
	return nil
}

// IsEntra also treats unknown runtime markers as nonordinary, failing closed.
func (sc *ServerConn) IsEntra() bool {
	return sc != nil && (sc.Opts.AuthMethod != config.AuthPassword || sc.entra != nil)
}

// WorkspaceKey is a runtime identity for Entra; ordinary connections return "".
func (sc *ServerConn) WorkspaceKey() string {
	if sc == nil || sc.entra == nil {
		return ""
	}
	return sc.entra.key
}

// EntraActive reports ownership, not remaining token validity or server health.
func (sc *ServerConn) EntraActive() bool {
	if sc == nil || sc.entra == nil || !sc.IsOpen() {
		return false
	}
	sc.entra.mu.Lock()
	defer sc.entra.mu.Unlock()
	return sc.entra.check(context.Background(), time.Time{}, false) == nil
}

// InvalidateEntra drops the workspace credential without waiting for pool closure.
// Call on the root before detaching its children; closing a child alone never does this.
func (sc *ServerConn) InvalidateEntra() {
	if sc != nil && sc.entra != nil {
		sc.entra.invalidate()
	}
}

// ConnectEntra consumes token and opens a root with an independent workspace lifetime.
// ctx bounds only this request, not the successfully attached workspace.
func ConnectEntra(ctx context.Context, cfg *EntraConfig, token *EntraToken, role Role) (*ServerConn, error) {
	owner, err := newEntraOwner(cfg, token)
	if err != nil {
		return nil, err
	}
	pool := cfg.pool.Copy()
	pool.BeforeConnect = owner.beforeConnect
	pool.AfterConnect = owner.afterConnect
	pool.ConnConfig.Tracer = entraRequestTracer{}
	sc, err := openEntraServer(ctx, owner, pool, cfg.connection, role, true)
	if err != nil {
		owner.invalidate()
		reason := strings.ReplaceAll(err.Error(), entraSignInRequired, "Sign-in required")
		return nil, errors.New(reason + "; try Connect again")
	}
	owner.mu.Lock()
	owner.established = true
	owner.mu.Unlock()
	return sc, err
}

// ConnectChild reuses an explicitly associated workspace, never ambient resolution.
// An ordinary request is Connect, on the server parent is on when only the
// database differs (pinnedOptions).
func ConnectChild(ctx context.Context, parent *ServerConn, opts config.Connection, role Role, o ...ChildOption) (*ServerConn, error) {
	if parent != nil && (opts.SSH != nil || parent.sshPin != nil) {
		var hold *SSHRouteHold
		for _, c := range o {
			hold = c.hold
		}
		return connectSSHChild(ctx, parent, opts, role, hold)
	}
	if !parent.IsEntra() && opts.AuthMethod == config.AuthPassword {
		same := opts
		if parent != nil {
			same.Database = parent.Opts.Database
		}
		if parent == nil || same != parent.Opts {
			return Connect(ctx, opts, role)
		}
		co, err := parent.pinnedOptions(opts, role)
		if err != nil {
			return nil, err
		}
		return dial(ctx, opts, co, role)
	}
	if parent == nil || parent.entra == nil || parent.entraPool == nil || !parent.EntraActive() {
		return nil, errors.New("an Entra child requires its active parent workspace")
	}
	expected := parent.entra.config.connection
	compare := opts
	compare.Database = expected.Database
	if compare != expected || strings.TrimSpace(opts.Database) == "" ||
		strings.ContainsRune(opts.Database, 0) || parent.entra.config.fabric && opts.Database != "postgres" {
		return nil, errors.New("an Entra child may change only the permitted database and application purpose")
	}
	pool := parent.entraPool.Copy()
	pool.ConnConfig.Database = opts.Database
	return openEntraServer(ctx, parent.entra, pool, opts, role, false)
}

// ChildOption is an option of ConnectChild.
type ChildOption struct{ hold *SSHRouteHold }

// WithSSHRouteHold dials an SSH child on hold's route, so its parent may
// already be closed (Query > Reconnect).
func WithSSHRouteHold(h *SSHRouteHold) ChildOption { return ChildOption{h} }

// connectSSHChild is ConnectChild under an SSH route: the child reuses the
// parent's pinned route, or hold's, and may change only the database
// (D102); anything else is refused before any dial, never retried directly.
func connectSSHChild(ctx context.Context, parent *ServerConn, opts config.Connection, role Role, hold *SSHRouteHold) (*ServerConn, error) {
	same, base := opts, parent.Opts
	same.Database = base.Database
	ok := (parent.sshPin != nil || hold != nil) && opts.AuthMethod == config.AuthPassword &&
		same.SSH != nil && base.SSH != nil && *same.SSH == *base.SSH
	same.SSH, base.SSH = nil, nil
	if !ok || same != base {
		return nil, refuseSSH(nil, ReasonRouteNotAuthorized, SSHPhaseStart, errors.New("ssh: a child may change only the database"))
	}
	var pin *sshPin
	var err error
	if hold != nil {
		pin, err = hold.Acquire()
	} else {
		pin, err = parent.sshPin.ref()
	}
	if err != nil {
		return nil, refusePin(sshStartFields(config.SnapshotOf(&opts)), err)
	}
	return dialSSH(ctx, opts, role, pin, parent.sshSecrets)
}

func openEntraServer(ctx context.Context, owner *entraOwner, cfg *pgxpool.Config, opts config.Connection, role Role, root bool) (*ServerConn, error) {
	owner.mu.Lock()
	err := owner.check(ctx, time.Now(), true)
	owner.mu.Unlock()
	if err != nil {
		return nil, err
	}
	request, cancel := context.WithTimeout(ctx, owner.config.ConnectTimeout())
	stop := context.AfterFunc(owner.ctx, cancel)
	defer func() { stop(); cancel() }()
	cfg.ConnConfig.RuntimeParams["application_name"] = role.ApplicationName()
	pool, err := pgxpool.NewWithConfig(request, cfg)
	if err != nil {
		return nil, errors.New("the Entra connection pool could not be opened")
	}
	srv, err := pgmo.NewServer(request, pool)
	if err != nil {
		pool.Close()
		return nil, owner.connectionError(err, root)
	}
	sc := newServerConn(request, opts, srv, role)
	sc.entra, sc.entraPool, sc.entraRoot = owner, cfg.Copy(), root
	owner.mu.Lock()
	err = owner.check(request, time.Time{}, false)
	owner.mu.Unlock()
	if err != nil {
		sc.Close()
		return nil, err
	}
	return sc, nil
}

func (o *entraOwner) connectionError(err error, root bool) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.active {
		return errEntraSignInRequired
	}
	text := err.Error()
	if o.value != "" {
		text = strings.ReplaceAll(text, o.value, "[redacted]")
	}
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) && connect.Config != nil && connect.Config.Password != "" {
		text = strings.ReplaceAll(text, connect.Config.Password, "[redacted]")
	}
	var server *pgconn.PgError
	if !root && errors.As(err, &server) && strings.HasPrefix(server.Code, "28") && !strings.Contains(text, entraRootRecovery) {
		text += "; " + entraRootRecovery
	}
	// Do not retain an error object which could carry a credential-bearing config.
	return errors.New(text)
}

func (o *entraOwner) beforeConnect(ctx context.Context, cc *pgx.ConnConfig) error {
	request := entraRequestContext(ctx)
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.check(ctx, time.Now(), true); err != nil {
		return err
	}
	if err := o.check(request, time.Now(), true); err != nil {
		return err
	}
	c := o.config.connection
	if cc.Host != c.Host || int(cc.Port) != c.Port || cc.User != c.User ||
		strings.TrimSpace(cc.Database) == "" || o.config.fabric && cc.Database != "postgres" ||
		cc.TLSConfig == nil || cc.TLSConfig.InsecureSkipVerify || cc.TLSConfig.ServerName != c.Host || cc.TLSConfig.RootCAs == nil ||
		len(cc.Fallbacks) != 0 || cc.SSLCertMode != "disable" {
		return errors.New("the Entra physical connection does not match the validated target and TLS policy")
	}
	cc.Password = o.value
	credential, established, onPgError := cc.Password, o.established, cc.OnPgError
	cc.OnPgError = func(conn *pgconn.PgConn, err *pgconn.PgError) bool {
		for _, field := range []*string{
			&err.Severity, &err.SeverityUnlocalized, &err.Code, &err.Message,
			&err.Detail, &err.Hint, &err.InternalQuery, &err.Where,
			&err.SchemaName, &err.TableName, &err.ColumnName, &err.DataTypeName,
			&err.ConstraintName, &err.File, &err.Routine,
		} {
			*field = strings.ReplaceAll(*field, credential, "[redacted]")
		}
		if established && strings.HasPrefix(err.Code, "28") {
			err.Message += "; " + entraRootRecovery
		}
		return onPgError == nil || onPgError(conn, err)
	}
	pendingContext := func(ctx context.Context) (context.Context, context.CancelFunc) {
		pending, cancel := context.WithCancel(ctx)
		stopOwner := context.AfterFunc(o.ctx, cancel)
		stopRequest := context.AfterFunc(request, cancel)
		return pending, func() { stopOwner(); stopRequest(); cancel() }
	}
	lookup := cc.LookupFunc
	cc.LookupFunc = func(ctx context.Context, host string) ([]string, error) {
		if err := request.Err(); err != nil {
			return nil, err
		}
		lookupCtx, cancel := pendingContext(ctx)
		defer cancel()
		return lookup(lookupCtx, host)
	}
	dial := cc.DialFunc
	var pending *entraPendingConn
	var connected atomic.Bool
	cc.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		// pgx reuses this dialer for cancel requests after the opening request ends.
		if connected.Load() {
			return dial(ctx, network, address)
		}
		dialCtx, cancel := pendingContext(ctx)
		defer cancel()
		if err := request.Err(); err != nil {
			return nil, err
		}
		conn, err := dial(dialCtx, network, address)
		if err != nil {
			return nil, err
		}
		pending = &entraPendingConn{Conn: conn}
		pending.stopOwner = context.AfterFunc(o.ctx, func() { _ = conn.Close() })
		pending.stopRequest = context.AfterFunc(request, func() { _ = conn.Close() })
		return pending, nil
	}
	cc.AfterNetConnect = func(ctx context.Context, _ *pgconn.Config, conn net.Conn) (net.Conn, error) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if err := o.check(request, time.Now(), true); err != nil {
			return conn, err
		}
		return conn, o.check(ctx, time.Now(), true)
	}
	configured := cc.AfterConnect
	cc.AfterConnect = func(ctx context.Context, c *pgconn.PgConn) error {
		if configured != nil {
			if err := configured(ctx, c); err != nil {
				return err
			}
		}
		if pending != nil {
			pending.finish()
		}
		connected.Store(true)
		return nil
	}
	return nil
}

func (o *entraOwner) afterConnect(ctx context.Context, _ *pgx.Conn) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.check(entraRequestContext(ctx), time.Time{}, false); err != nil {
		return err
	}
	return o.check(ctx, time.Time{}, false)
}

type entraPendingConn struct {
	net.Conn
	stopOwner, stopRequest func() bool
}

func (c *entraPendingConn) finish() {
	c.stopOwner()
	c.stopRequest()
}

func (c *entraPendingConn) Close() error {
	c.finish()
	return c.Conn.Close()
}

// puddle deliberately detaches constructor cancellation, but delegates Value.
// Carry the actual acquire request through that existing pool boundary.
type entraRequestKey struct{}
type entraRequestTracer struct{}

func entraRequestContext(ctx context.Context) context.Context {
	if request, ok := ctx.Value(entraRequestKey{}).(context.Context); ok {
		return request
	}
	return ctx
}

func (entraRequestTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return context.WithValue(ctx, entraRequestKey{}, ctx)
}
func (entraRequestTracer) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}
func (entraRequestTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (entraRequestTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
