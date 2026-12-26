package config

// An SSH profile's settings, the one validator that runs at save, load and
// dial, the canonical route its seals authenticate, and the effective TLS
// settings of an SSH connection (D131).

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgservicefile"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/sqltext"
)

// SSHAuth is how pgMS authenticates to the SSH server.
type SSHAuth string

const (
	SSHAuthAgent    SSHAuth = "agent"
	SSHAuthKey      SSHAuth = "key"
	SSHAuthPassword SSHAuth = "password"
)

// SSHSettings is an SSH profile's ssh object: the bastion pgMS tunnels
// through.
type SSHSettings struct {
	Host    string  `json:"host"`
	Port    int     `json:"port"`
	User    string  `json:"user"`
	Auth    SSHAuth `json:"auth"`
	KeyFile string  `json:"key_file,omitempty"`
}

// SSHSettingsError is a profile the validator refuses (state
// ssh-settings-invalid); Reason names the field.
type SSHSettingsError struct{ Reason string }

func (e *SSHSettingsError) Error() string { return "SSH settings invalid: " + e.Reason }

func invalid(format string, a ...any) error {
	return &SSHSettingsError{fmt.Sprintf(format, a...)}
}

// sshRouteKeywords are the connection keywords Custom Properties must not
// set on an SSH profile: the route's own.
var sshRouteKeywords = map[string]bool{
	"service": true, "host": true, "hostaddr": true, "port": true, "user": true, "sslmode": true, "sslrootcert": true,
}

var sslModes = map[pgmo.SSLMode]bool{
	pgmo.SSLModeDisable: true, pgmo.SSLModeAllow: true, pgmo.SSLModePrefer: true,
	pgmo.SSLModeRequire: true, pgmo.SSLModeVerifyCA: true, pgmo.SSLModeVerifyFull: true,
}

// ValidateSSH is the one validator of an SSH profile (data-model §2): every
// field present and well-formed, no service, Entra auth, host list or
// socket. It expects NormalizeSSH's defaults (ports set).
func ValidateSSH(c *Connection) error {
	s := c.SSH
	if s == nil {
		s = &SSHSettings{}
	}
	for _, f := range []struct{ name, v string }{
		{"name", c.Name}, {"id", c.RecordID}, {"host", c.Host}, {"database", c.Database}, {"user", c.User},
		{"sslmode", string(c.SSLMode)}, {"sslrootcert", c.SSLRootCert}, {"extra_properties", c.ExtraProperties},
		{"ssh.host", s.Host}, {"ssh.user", s.User}, {"ssh.auth", string(s.Auth)}, {"ssh.key_file", s.KeyFile},
	} {
		if strings.IndexByte(f.v, 0) >= 0 {
			return invalid("%s contains a NUL byte", f.name)
		}
	}
	switch {
	case c.SSH == nil:
		return invalid("SSH settings are missing")
	case c.AuthMethod != AuthPassword:
		return invalid("SSH connections do not support Entra authentication")
	case c.Service != "":
		return invalid("SSH connections cannot use a service")
	}
	if err := checkHost("Host", c.Host); err != nil {
		return err
	}
	if c.Port < 1 || c.Port > 65535 {
		return invalid("Port must be between 1 and 65535")
	}
	if c.User == "" {
		return invalid("User is required")
	}
	if c.SSLMode == "" {
		return invalid("SSL Mode is required")
	}
	if !sslModes[c.SSLMode] {
		return invalid("SSL Mode %q is not a libpq sslmode", c.SSLMode)
	}
	for entry := range strings.FieldsFuncSeq(c.ExtraProperties, func(r rune) bool {
		return r == ';' || r == '&' || r == '\n' || r == '\r'
	}) {
		k, _, _ := strings.Cut(entry, "=")
		if k = strings.TrimSpace(k); sshRouteKeywords[sqltext.LowerASCII(k)] {
			return invalid("Custom Properties cannot set %s on an SSH connection", k)
		}
	}
	if err := checkHost("SSH Host", s.Host); err != nil {
		return err
	}
	if s.Port < 1 || s.Port > 65535 {
		return invalid("SSH Port must be between 1 and 65535")
	}
	if s.User == "" {
		return invalid("SSH User is required")
	}
	switch s.Auth {
	case SSHAuthKey:
		if s.KeyFile == "" {
			return invalid("Key file is required")
		}
		if !filepath.IsAbs(s.KeyFile) || filepath.Clean(s.KeyFile) != s.KeyFile {
			return invalid("Key file must be a clean absolute path")
		}
	case SSHAuthAgent, SSHAuthPassword:
		if s.KeyFile != "" {
			return invalid("Key file is only for key authentication")
		}
	default:
		return invalid("unknown SSH authentication %q", s.Auth)
	}
	return nil
}

// checkHost refuses all but one host name or IP address: no list, socket
// directory, brackets, zone, port, space, control character or backslash.
// A ':' is only an IPv6 literal's.
func checkHost(label, h string) error {
	switch {
	case h == "":
		return invalid("%s is required", label)
	case strings.Contains(h, ","):
		return invalid("%s must be one host", label)
	case strings.HasPrefix(h, "/"):
		return invalid("%s cannot be a socket directory", label)
	}
	if strings.ContainsFunc(h, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' }) ||
		strings.ContainsAny(h, "[]%") || strings.Contains(h, ":") && !isIPv6(h) {
		return invalid("%s must be a host name or IP address, without brackets, zone or port", label)
	}
	return nil
}

func isIPv6(h string) bool {
	a, err := netip.ParseAddr(h)
	return err == nil && a.Is6()
}

// NormalizeSSH applies the submit defaults (DB port 5432, SSH port 22) and
// canonical spellings: an IPv6 host compressed and lower-case, the key file
// cleaned, the SSL mode lower-case. It never reads the environment.
func NormalizeSSH(c *Connection) {
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	c.Host = canonicalHost(c.Host)
	c.SSLMode = pgmo.SSLMode(sqltext.LowerASCII(string(c.SSLMode)))
	if s := c.SSH; s != nil {
		if s.Port == 0 {
			s.Port = 22
		}
		s.Host = canonicalHost(s.Host)
		if s.KeyFile != "" {
			s.KeyFile = filepath.Clean(s.KeyFile)
		}
	}
}

func canonicalHost(h string) string {
	if isIPv6(h) {
		return netip.MustParseAddr(h).String()
	}
	return h
}

// Route is the canonical, authorized route of an SSH profile (data-model
// §3): what route_auth and every sealed secret are bound to.
type Route struct {
	SSHToken, SSHUser, SSHAuth, KeyFile string
	DBHost, DBPort, DBUser              string
	SSLMode, SSLRootCert                string
	ExtraProperties                     string
}

// RouteOf is a validated, normalized c's route. SSHToken is the endpoint as
// known_hosts spells it: the host, or [host]:port off port 22.
func RouteOf(c *Connection) Route {
	token := c.SSH.Host
	if c.SSH.Port != 22 {
		token = "[" + c.SSH.Host + "]:" + strconv.Itoa(c.SSH.Port)
	}
	return Route{
		SSHToken: token, SSHUser: c.SSH.User, SSHAuth: string(c.SSH.Auth), KeyFile: c.SSH.KeyFile,
		DBHost: c.Host, DBPort: strconv.Itoa(c.Port), DBUser: c.User,
		SSLMode: string(c.SSLMode), SSLRootCert: c.SSLRootCert, ExtraProperties: c.ExtraProperties,
	}
}

// RouteSnapshot is the route an SSH connection was authorized for, taken
// once and carried to the dial; Database is outside the route.
type RouteSnapshot struct {
	ID       string
	Route    Route
	Database string
}

func SnapshotOf(c *Connection) RouteSnapshot {
	return RouteSnapshot{ID: c.RecordID, Route: RouteOf(c), Database: c.Database}
}

// TLSHost is what EffectiveSSHTLS reads of the machine, injected for tests.
type TLSHost struct {
	LookupEnv   func(string) (string, bool)
	UserHomeDir func() (string, error)
	Stat        func(string) (fs.FileInfo, error)
	ReadFile    func(string) ([]byte, error)
	GOOS        string
}

// OSTLSHost is this machine.
func OSTLSHost() TLSHost {
	return TLSHost{os.LookupEnv, os.UserHomeDir, os.Stat, os.ReadFile, sshGOOS}
}

// serviceFile is config.ServiceFile's platform default on h, with home ""
// when unknown.
func (h TLSHost) serviceFile(appData, home string) string {
	homeFile := ""
	if home != "" {
		homeFile = filepath.Join(home, ".pg_service.conf")
	}
	if h.GOOS == "windows" && appData != "" {
		p := filepath.Join(appData, "postgresql", ".pg_service.conf")
		if _, err := h.Stat(p); errors.Is(err, fs.ErrNotExist) && homeFile != "" {
			if _, err := h.Stat(homeFile); err == nil {
				return homeFile
			}
		}
		return p
	}
	return homeFile
}

// EffectiveTLS is the TLS an SSH connection uses, resolved once over the
// profile, the ambient PGSERVICE entry, PG* variables and the platform
// defaults, as pgx would: the dial pins it rather than letting pgx look
// again. RootCertSource is "profile", "PGSERVICE", "PGSSLROOTCERT" or
// "default". Fill is the service entry's keys pgMS does not set itself
// (nil with no service) but its secrets: password (nil when absent) and
// sslpassword are held, so that no printing shows them.
type EffectiveTLS struct {
	Mode, RootCert, RootCertSource string
	ClientCert, ClientKey          string
	Service                        string
	Fill                           map[string]string
	Password, SSLPassword          *SecretHolder
}

// SSHTLSConflictError is sslrootcert=system, which libpq allows only with
// verify-full, under another mode.
type SSHTLSConflictError struct{ Source, Mode string }

func (e *SSHTLSConflictError) Error() string {
	return "sslrootcert=system from " + e.Source + " requires SSL Mode verify-full, not " + e.Mode
}

// serviceOwnKeys are the service-file keys the route or pgMS sets.
var serviceOwnKeys = map[string]bool{
	"host": true, "port": true, "user": true, "sslmode": true, "sslrootcert": true, "sslcert": true, "sslkey": true,
	"service": true, "servicefile": true, "application_name": true, "connect_timeout": true, "password": true,
}

// EffectiveSSHTLS resolves snap's TLS at mode ("" for the route's own).
// Precedence per setting: the profile, the PGSERVICE entry, the PG*
// variable, the platform default (pgx v5.13.0 defaults.go and
// defaults_windows.go by h.GOOS). An empty variable is unset.
func EffectiveSSHTLS(snap RouteSnapshot, mode string, h TLSHost) (EffectiveTLS, error) {
	env := func(k string) string { v, _ := h.LookupEnv(k); return v }
	exists := func(p string) bool { _, err := h.Stat(p); return err == nil }
	if mode == "" {
		mode = snap.Route.SSLMode
	}
	eff := EffectiveTLS{Mode: mode}

	// The platform defaults.
	var dir string
	home, herr := h.UserHomeDir()
	if herr != nil {
		home = ""
	}
	svcFile := h.serviceFile(env("APPDATA"), home)
	if h.GOOS == "windows" {
		if app := env("APPDATA"); app != "" {
			dir = filepath.Join(app, "postgresql")
		}
	} else if home != "" {
		dir = filepath.Join(home, ".postgresql")
	}
	var root, cert, key string
	if dir != "" {
		if c, k := filepath.Join(dir, "postgresql.crt"), filepath.Join(dir, "postgresql.key"); exists(c) && exists(k) {
			cert, key = c, k
		}
		if r := filepath.Join(dir, "root.crt"); exists(r) {
			root = r
		}
	}
	rootSource := "default"
	if v := env("PGSSLROOTCERT"); v != "" {
		root, rootSource = v, "PGSSLROOTCERT"
	}
	if v := env("PGSSLCERT"); v != "" {
		cert = v
	}
	if v := env("PGSSLKEY"); v != "" {
		key = v
	}
	if v := env("PGSERVICEFILE"); v != "" {
		svcFile = v
	}

	if eff.Service = env("PGSERVICE"); eff.Service != "" {
		b, err := h.ReadFile(svcFile)
		var sf *pgservicefile.Servicefile
		if err == nil {
			sf, err = pgservicefile.ParseServicefile(bytes.NewReader(b))
		}
		if err != nil {
			return EffectiveTLS{}, fmt.Errorf("failed to read service file: %v", svcFile)
		}
		svc, err := sf.GetService(eff.Service)
		if err != nil {
			return EffectiveTLS{}, fmt.Errorf("unable to find service: %v", eff.Service)
		}
		eff.Fill = map[string]string{}
		for k, v := range svc.Settings {
			switch {
			case k == "sslrootcert":
				root, rootSource = v, "PGSERVICE"
			case k == "sslcert":
				cert = v
			case k == "sslkey":
				key = v
			case k == "password":
				eff.Password = NewSecret(SecretDBPassword, []byte(v), false)
			case k == "sslpassword":
				eff.SSLPassword = NewSecret(SecretSSLPassword, []byte(v), false)
			case serviceOwnKeys[k], (k == "dbname" || k == "database") && snap.Database != "":
			default:
				eff.Fill[k] = v
			}
		}
	}
	if snap.Route.SSLRootCert != "" {
		root, rootSource = snap.Route.SSLRootCert, "profile"
	}
	if root != "" {
		eff.RootCert, eff.RootCertSource = root, rootSource
	}
	eff.ClientCert, eff.ClientKey = cert, key
	if root == "system" && mode != string(pgmo.SSLModeVerifyFull) {
		return EffectiveTLS{}, &SSHTLSConflictError{rootSource, mode}
	}
	return eff, nil
}
