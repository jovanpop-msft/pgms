package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
)

// sshConn is a valid, normalized SSH profile.
func sshConn() *Connection {
	return &Connection{
		Name: "prod", Host: "db.internal", Port: 5432, Database: "sales", User: "app",
		SSLMode: "verify-full", RecordID: "4f3c2a10-8b7e-4d21-9a55-0c1d2e3f4a5b",
		SSH: &SSHSettings{Host: "bastion.example.com", Port: 22, User: "jump", Auth: SSHAuthPassword},
	}
}

// keyPath is an absolute, clean key file path on this OS.
func keyPath(name string) string {
	p, _ := filepath.Abs(filepath.Join("keys", name))
	return p
}

// wantInvalid asserts ValidateSSH refuses c with a reason holding want.
func wantInvalid(t *testing.T, c *Connection, want string) {
	t.Helper()
	err := ValidateSSH(c)
	var se *SSHSettingsError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), want) || !strings.HasPrefix(err.Error(), "SSH settings invalid: ") {
		t.Fatalf("ValidateSSH = %v, want an SSHSettingsError about %q", err, want)
	}
}

func TestSSHProfileValidationAtSaveLoadAndDial(t *testing.T) {
	t.Run("validator", func(t *testing.T) {
		valid := map[string]func(c *Connection){
			"password": func(c *Connection) {},
			"agent":    func(c *Connection) { c.SSH.Auth = SSHAuthAgent },
			"key":      func(c *Connection) { c.SSH.Auth, c.SSH.KeyFile = SSHAuthKey, keyPath("id_ed25519") },
			"params":   func(c *Connection) { c.ExtraProperties = "search_path=app;statement_timeout=5s" },
			"no_db":    func(c *Connection) { c.Database = "" },
		}
		for name, edit := range valid {
			c := sshConn()
			edit(c)
			if err := ValidateSSH(c); err != nil {
				t.Errorf("%s: ValidateSSH = %v", name, err)
			}
		}
		invalid := []struct {
			name, want string
			edit       func(c *Connection)
		}{
			{"no_ssh", "SSH settings are missing", func(c *Connection) { c.SSH = nil }},
			{"no_host", "Host is required", func(c *Connection) { c.Host = "" }},
			{"host_list", "one host", func(c *Connection) { c.Host = "db1,db2" }},
			{"socket", "socket directory", func(c *Connection) { c.Host = "/var/run/postgresql" }},
			{"port", "Port", func(c *Connection) { c.Port = 70000 }},
			{"no_port", "Port", func(c *Connection) { c.Port = 0 }},
			{"no_user", "User is required", func(c *Connection) { c.User = "" }},
			{"no_sslmode", "SSL Mode is required", func(c *Connection) { c.SSLMode = "" }},
			{"bad_sslmode", "SSL Mode", func(c *Connection) { c.SSLMode = "VERIFY-FULL" }},
			{"service", "service", func(c *Connection) { c.Service = "prod" }},
			{"entra", "Entra", func(c *Connection) { c.AuthMethod = AuthEntraMFA }},
			{"param_host", "Custom Properties", func(c *Connection) { c.ExtraProperties = "search_path=x; Host=evil" }},
			{"param_sslmode", "Custom Properties", func(c *Connection) { c.ExtraProperties = "SSLMODE=disable" }},
			{"param_service", "Custom Properties", func(c *Connection) { c.ExtraProperties = "service=other" }},
			{"no_ssh_host", "SSH Host is required", func(c *Connection) { c.SSH.Host = "" }},
			{"ssh_port", "SSH Port", func(c *Connection) { c.SSH.Port = 0 }},
			{"ssh_port_high", "SSH Port", func(c *Connection) { c.SSH.Port = 65536 }},
			{"no_ssh_user", "SSH User is required", func(c *Connection) { c.SSH.User = "" }},
			{"unknown_auth", "authentication", func(c *Connection) { c.SSH.Auth = "gssapi" }},
			{"key_without_file", "Key file is required", func(c *Connection) { c.SSH.Auth = SSHAuthKey }},
			{"key_relative", "absolute", func(c *Connection) { c.SSH.Auth, c.SSH.KeyFile = SSHAuthKey, "id_rsa" }},
			{"password_with_file", "Key file", func(c *Connection) { c.SSH.KeyFile = keyPath("id_rsa") }},
			{"agent_with_file", "Key file", func(c *Connection) { c.SSH.Auth, c.SSH.KeyFile = SSHAuthAgent, keyPath("id_rsa") }},
			{"nul_name", "name contains a NUL byte", func(c *Connection) { c.Name = "a\x00b" }},
			{"nul_id", "id contains a NUL byte", func(c *Connection) { c.RecordID = "a\x00b" }},
			{"nul_user", "user contains a NUL byte", func(c *Connection) { c.User = "a\x00b" }},
			{"nul_ssh_user", "ssh.user contains a NUL byte", func(c *Connection) { c.SSH.User = "a\x00b" }},
			{"nul_params", "extra_properties contains a NUL byte", func(c *Connection) { c.ExtraProperties = "a=\x00" }},
			{"nul_host", "host contains a NUL byte", func(c *Connection) { c.Host = "a\x00b" }},
			{"nul_database", "database contains a NUL byte", func(c *Connection) { c.Database = "a\x00b" }},
			{"nul_ssh_host", "ssh.host contains a NUL byte", func(c *Connection) { c.SSH.Host = "a\x00b" }},
			{"nul_ssh_auth", "ssh.auth contains a NUL byte", func(c *Connection) { c.SSH.Auth = "key\x00" }},
			{"nul_sslrootcert", "sslrootcert contains a NUL byte", func(c *Connection) { c.SSLRootCert = "a\x00b" }},
			{"nul_key_file", "ssh.key_file contains a NUL byte", func(c *Connection) { c.SSH.Auth, c.SSH.KeyFile = SSHAuthKey, keyPath("a")+"\x00" }},
			{"param_hostaddr", "Custom Properties", func(c *Connection) { c.ExtraProperties = "hostaddr=10.0.0.9" }},
			{"param_port", "Custom Properties", func(c *Connection) { c.ExtraProperties = "port=6000" }},
			{"param_user", "Custom Properties", func(c *Connection) { c.ExtraProperties = "user=postgres" }},
			{"param_sslrootcert", "Custom Properties", func(c *Connection) { c.ExtraProperties = "sslrootcert=/x.crt" }},
			{"param_amp", "Custom Properties", func(c *Connection) { c.ExtraProperties = "a=1&host=x" }},
			{"param_cr", "Custom Properties", func(c *Connection) { c.ExtraProperties = "a=1\rhost=x" }},
			{"param_lf", "Custom Properties", func(c *Connection) { c.ExtraProperties = "a=1\nhost=x" }},
			{"key_not_clean", "clean absolute", func(c *Connection) {
				c.SSH.Auth = SSHAuthKey
				c.SSH.KeyFile = keyPath("a") + string(filepath.Separator) + ".." + string(filepath.Separator) + "id_rsa"
			}},
		}
		for _, tc := range invalid {
			c := sshConn()
			tc.edit(c)
			t.Run(tc.name, func(t *testing.T) { wantInvalid(t, c, tc.want) })
		}
	})
	t.Run("save", sshValidationSave)
	t.Run("load", sshValidationLoad)
}

func TestSSHProfileHostRejectsEmbeddedPort(t *testing.T) {
	t.Run("validator", func(t *testing.T) {
		for _, host := range []string{"db:6000", "[db]:6000", "[::1]", "fe80::1%eth0", "db%eth0", "::ffff:1.2.3.4:5432x",
			"a b", "a\rb", "a\nb", "a\vb", "a\u00a0b", `a\b`} {
			c := sshConn()
			c.Host = host
			t.Run("db_"+host, func(t *testing.T) { wantInvalid(t, c, "Host") })
			c = sshConn()
			c.SSH.Host = host
			t.Run("ssh_"+host, func(t *testing.T) { wantInvalid(t, c, "SSH Host") })
		}
		for _, host := range []string{"2001:db8::1", "::1", "10.0.0.5", "db-1.example.com"} {
			c := sshConn()
			c.Host, c.SSH.Host = host, host
			if err := ValidateSSH(c); err != nil {
				t.Errorf("host %s: %v", host, err)
			}
		}
	})
}

func TestSSHProfileIPv6HostNormalized(t *testing.T) {
	t.Run("normalize", func(t *testing.T) {
		c := sshConn()
		c.Host, c.SSH.Host = "2001:DB8::0:1", "FE80::0:1"
		NormalizeSSH(c)
		if c.Host != "2001:db8::1" || c.SSH.Host != "fe80::1" {
			t.Fatalf("hosts %q, %q; want 2001:db8::1, fe80::1", c.Host, c.SSH.Host)
		}
		if err := ValidateSSH(c); err != nil {
			t.Fatal(err)
		}
		r := RouteOf(c)
		if r.DBHost != "2001:db8::1" || r.SSHToken != "fe80::1" {
			t.Fatalf("route %+v", r)
		}
		c.SSH.Port = 2222
		if r := RouteOf(c); r.SSHToken != "[fe80::1]:2222" {
			t.Fatalf("ssh_token %q, want [fe80::1]:2222", r.SSHToken)
		}
	})
	t.Run("save", sshIPv6Save)
}

func TestSSHSubmitDefaultsAndEnvironmentPrecedence(t *testing.T) {
	t.Run("normalize", func(t *testing.T) {
		for k, v := range map[string]string{"PGHOST": "evil", "PGPORT": "1", "PGUSER": "evil", "PGSSLMODE": "disable"} {
			t.Setenv(k, v)
		}
		c := sshConn()
		c.Port, c.SSH.Port, c.SSLMode = 0, 0, "Verify-Full"
		c.SSH.Auth, c.SSH.KeyFile = SSHAuthKey, keyPath("x")+string(filepath.Separator)+".."+string(filepath.Separator)+"id_rsa"
		NormalizeSSH(c)
		if c.Port != 5432 || c.SSH.Port != 22 || c.SSLMode != "verify-full" || c.Host != "db.internal" || c.User != "app" {
			t.Fatalf("normalized %+v", c)
		}
		if c.SSH.KeyFile != keyPath("id_rsa") {
			t.Fatalf("key_file %q, want %q", c.SSH.KeyFile, keyPath("id_rsa"))
		}
		if err := ValidateSSH(c); err != nil {
			t.Fatal(err)
		}
		r := RouteOf(c)
		want := Route{SSHToken: "bastion.example.com", SSHUser: "jump", SSHAuth: "key", KeyFile: keyPath("id_rsa"),
			DBHost: "db.internal", DBPort: "5432", DBUser: "app", SSLMode: "verify-full"}
		if r != want {
			t.Fatalf("route %+v, want %+v", r, want)
		}
	})
}

func TestSSHConnectionKeys(t *testing.T) {
	c := *sshConn()
	direct := c
	direct.SSH = nil
	if c.IdentityKey() == direct.IdentityKey() || c.InstanceKey() == direct.InstanceKey() {
		t.Fatal("an SSH route keys as the direct cluster")
	}
	if direct.InstanceKey() != InstanceKey(c.Host, c.Port) {
		t.Fatalf("direct InstanceKey %q", direct.InstanceKey())
	}
	if want := direct.IdentityKey() + "\x00jump@bastion.example.com"; c.IdentityKey() != want {
		t.Fatalf("IdentityKey %q, want %q", c.IdentityKey(), want)
	}
	other := c
	s := *c.SSH
	s.User = "other"
	other.SSH = &s
	if other.InstanceKey() == c.InstanceKey() {
		t.Fatal("another SSH user shares the InstanceKey")
	}
	for _, tc := range []struct {
		host string
		port int
		name string
	}{
		{"bastion.example.com", 22, "db.internal,5432,sales,app via jump@bastion.example.com"},
		{"bastion.example.com", 2222, "db.internal,5432,sales,app via jump@bastion.example.com:2222"},
		{"fe80::1", 2222, "db.internal,5432,sales,app via jump@[fe80::1]:2222"},
	} {
		s := *c.SSH
		s.Host, s.Port = tc.host, tc.port
		c.SSH = &s
		if got := c.GeneratedName(); got != tc.name {
			t.Errorf("GeneratedName = %q, want %q", got, tc.name)
		}
	}
	upper := c
	s = *c.SSH
	s.Host = "FE80::1"
	upper.SSH = &s
	if upper.InstanceKey() != c.InstanceKey() {
		t.Error("the SSH host's case changes the InstanceKey")
	}
}

// stubs is a ServiceStubs on a fresh private directory, shut down at the end.
func stubs(t *testing.T) (*ServiceStubs, *PrivateDir, string) {
	t.Helper()
	p, dir := privateDir(t)
	s := NewServiceStubs(p)
	t.Cleanup(s.Shutdown)
	return s, p, dir
}

// stubPath is where s keeps name's stub.
func stubPath(s *ServiceStubs, dir, name string) string {
	h := sha256.Sum256([]byte(name))
	return filepath.Join(dir, "pgservice-stub-"+s.instance+"-"+hex.EncodeToString(h[:8])+".conf")
}

// acquire is s.Acquire(name), failing the test on an error.
func acquire(t *testing.T, s *ServiceStubs, name string) string {
	t.Helper()
	path, err := s.Acquire(name)
	if err != nil {
		t.Fatalf("Acquire(%q): %v", name, err)
	}
	return path
}

func TestSSHServiceStubLifecycle(t *testing.T) {
	t.Run("created_once", func(t *testing.T) {
		s, _, dir := stubs(t)
		path := acquire(t, s, "prod")
		if again := acquire(t, s, "prod"); again != path || path != stubPath(s, dir, "prod") {
			t.Fatalf("paths %q, %q; want %q", path, again, stubPath(s, dir, "prod"))
		}
		if b, _ := os.ReadFile(path); string(b) != "[prod]\n" {
			t.Fatalf("stub holds %q", b)
		}
		want := []string{"pgservice-stub-" + s.instance + ".lock", filepath.Base(path)}
		slices.Sort(want)
		if got := dirNames(dir); !slices.Equal(got, want) {
			t.Fatalf("directory holds %v, want %v", got, want)
		}
	})
	t.Run("policy", func(t *testing.T) {
		for _, plant := range []string{"file", "symlink"} {
			t.Run(plant, func(t *testing.T) {
				s, _, dir := stubs(t)
				path := stubPath(s, dir, "prod")
				if plant == "file" {
					os.WriteFile(path, []byte("[evil]\nhost=evil\n"), 0o600)
				} else {
					os.WriteFile(filepath.Join(dir, "elsewhere"), []byte("[prod]\n"), 0o600)
					linkTo(t, "elsewhere", path)
				}
				if _, err := s.Acquire("prod"); !errors.Is(err, ErrServiceStub) {
					t.Fatalf("Acquire over a planted %s = %v, want ErrServiceStub", plant, err)
				}
				if fi, err := os.Lstat(path); err != nil || (plant == "symlink") == fi.Mode().IsRegular() {
					t.Fatalf("planted %s touched: %v", plant, err)
				}
			})
		}
	})
	t.Run("immutable", func(t *testing.T) {
		t.Run("replaced", func(t *testing.T) {
			s, _, dir := stubs(t)
			path := acquire(t, s, "prod")
			other := filepath.Join(dir, "other")
			os.WriteFile(other, []byte("[prod]\n"), 0o600)
			// Moved aside first: Windows cannot replace a file held open.
			if err := os.Rename(path, filepath.Join(dir, "aside")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(other, path); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Acquire("prod"); !errors.Is(err, ErrServiceStub) {
				t.Fatalf("Acquire of a replaced stub = %v", err)
			}
		})
		t.Run("linked", func(t *testing.T) {
			s, _, dir := stubs(t)
			path := acquire(t, s, "prod")
			if err := os.Link(path, filepath.Join(dir, "copy")); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Acquire("prod"); !errors.Is(err, ErrServiceStub) {
				t.Fatalf("Acquire of a linked stub = %v", err)
			}
		})
		t.Run("rewritten", func(t *testing.T) {
			s, _, _ := stubs(t)
			path := acquire(t, s, "prod")
			if err := os.WriteFile(path, []byte("[prod]\nhost=evil\n"), 0o600); err != nil {
				t.Fatal(err) // the held handle shares writing
			}
			if _, err := s.Acquire("prod"); !errors.Is(err, ErrServiceStub) {
				t.Fatalf("Acquire of a rewritten stub = %v", err)
			}
		})
	})
	t.Run("last_release_deletes", func(t *testing.T) {
		s, _, _ := stubs(t)
		path := acquire(t, s, "prod")
		acquire(t, s, "prod")
		s.Release("prod")
		if !exists(path) {
			t.Fatal("stub deleted while referenced")
		}
		s.Release("prod")
		if exists(path) {
			t.Fatal("stub kept after the last release")
		}
	})
	t.Run("shutdown", func(t *testing.T) {
		s, _, dir := stubs(t)
		acquire(t, s, "prod")
		acquire(t, s, "test")
		s.Shutdown()
		if names := dirNames(dir); len(names) != 0 {
			t.Fatalf("after Shutdown the directory holds %v", names)
		}
	})
	t.Run("sweep_stale", func(t *testing.T) {
		s, _, dir := stubs(t)
		for _, name := range []string{
			"pgservice-stub-00000000000000aa.lock", "pgservice-stub-00000000000000aa-0123456789abcdef.conf",
			"pgservice-stub-00000000000000bb-0123456789abcdef.conf",
		} {
			os.WriteFile(filepath.Join(dir, name), []byte("[x]\n"), 0o600)
		}
		s.Sweep()
		if names := dirNames(dir); len(names) != 0 {
			t.Fatalf("after Sweep the directory holds %v", names)
		}
	})
	t.Run("sweep_skips_live", func(t *testing.T) {
		live, p, dir := stubs(t)
		path := acquire(t, live, "prod")
		sweeper := NewServiceStubs(p)
		sweeper.Sweep() // on Windows the held stub handle also blocks its deletion
		if !exists(path) || !exists(filepath.Join(dir, "pgservice-stub-"+live.instance+".lock")) {
			t.Fatalf("Sweep removed a live instance's files: %v", dirNames(dir))
		}
		if b, _ := os.ReadFile(path); string(b) != "[prod]\n" {
			t.Fatalf("live stub holds %q", b)
		}
		// Another instance sweeps between this one's lock create and lock.
		t.Run("at_create", func(t *testing.T) {
			s, p, _ := stubs(t)
			swept := false
			setFSStep(t, func(step, name string) error {
				if step == "opened" && name == s.lockName() && !swept {
					swept = true
					NewServiceStubs(p).Sweep()
				}
				return nil
			})
			acquire(t, s, "prod")
			if !swept {
				t.Fatal("the sweep never ran")
			}
		})
	})
	t.Run("sweep_pattern_only", func(t *testing.T) {
		s, _, dir := stubs(t)
		keep := []string{
			"pgservice-stub-00000000000000AA.lock", "pgservice-stub-00000000000000a.lock",
			"pgservice-stub-00000000000000aa.conf", "pgservice-stub-00000000000000aa-0123.conf",
			"pgservice-stub-00000000000000aa-0123456789abcdef.conf.bak", "pgservice-stub-.lock", "pg_service.conf",
		}
		for _, name := range keep {
			os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600)
		}
		s.Sweep()
		slices.Sort(keep)
		if got := dirNames(dir); !slices.Equal(got, keep) {
			t.Fatalf("Sweep touched non-matching names: %v", got)
		}
	})
	t.Run("no_service", func(t *testing.T) {
		s, _, dir := stubs(t)
		if path, err := s.Acquire(""); path != "" || err != nil {
			t.Fatalf("Acquire(\"\") = %q, %v", path, err)
		}
		if names := dirNames(dir); len(names) != 0 {
			t.Fatalf("no service, yet the directory holds %v", names)
		}
	})
}

func TestSSHServiceStubFailure(t *testing.T) {
	// A check failing after the create removes the new file: a later
	// Acquire creates it again.
	t.Run("opened", func(t *testing.T) {
		s, _, dir := stubs(t)
		path := stubPath(s, dir, "prod")
		setFSStep(t, func(step, name string) error {
			if step == "opened" && name == filepath.Base(path) {
				return errors.New("injected")
			}
			return nil
		})
		if _, err := s.Acquire("prod"); !errors.Is(err, ErrServiceStub) {
			t.Fatalf("Acquire = %v, want ErrServiceStub", err)
		}
		if exists(path) {
			t.Fatal("stub left behind")
		}
		setFSStep(t, func(string, string) error { return nil })
		acquire(t, s, "prod")
	})
	t.Run("lock_create_retry", func(t *testing.T) {
		s, _, _ := stubs(t)
		failed := false
		setFSStep(t, func(step, name string) error {
			if step == "opened" && name == s.lockName() && !failed {
				failed = true
				return errors.New("injected")
			}
			return nil
		})
		acquire(t, s, "prod")
	})
	t.Run("name_crlf", func(t *testing.T) {
		for _, name := range []string{"a\nb", "a\rb", "prod\n"} {
			s, _, dir := stubs(t)
			if path, err := s.Acquire(name); !errors.Is(err, ErrServiceStub) || path != "" {
				t.Errorf("Acquire(%q) = %q, %v", name, path, err)
			}
			if names := dirNames(dir); len(names) != 0 {
				t.Errorf("Acquire(%q) left %v", name, names)
			}
		}
	})
}

// fakeHost is a TLSHost over in-memory files; a path in denied fails to stat
// and read with a permission error.
type fakeHost struct {
	goos   string
	env    map[string]string
	home   string // "" fails UserHomeDir
	files  map[string]string
	denied map[string]bool
}

func (f fakeHost) host() TLSHost {
	return TLSHost{
		GOOS: f.goos,
		LookupEnv: func(k string) (string, bool) {
			v, ok := f.env[k]
			return v, ok
		},
		UserHomeDir: func() (string, error) {
			if f.home == "" {
				return "", errors.New("no home")
			}
			return f.home, nil
		},
		Stat: func(p string) (fs.FileInfo, error) {
			if f.denied[p] {
				return nil, fs.ErrPermission
			}
			if _, ok := f.files[p]; !ok {
				return nil, fs.ErrNotExist
			}
			return nil, nil
		},
		ReadFile: func(p string) ([]byte, error) {
			if f.denied[p] {
				return nil, fs.ErrPermission
			}
			s, ok := f.files[p]
			if !ok {
				return nil, fs.ErrNotExist
			}
			return []byte(s), nil
		},
	}
}

// resolve is EffectiveSSHTLS for sshConn as edited, at the route's mode.
func resolve(f fakeHost, edit func(c *Connection)) (EffectiveTLS, error) {
	c := sshConn()
	c.Database = ""
	if edit != nil {
		edit(c)
	}
	return EffectiveSSHTLS(SnapshotOf(c), "", f.host())
}

func TestAmbientPGServiceFillsUnsetOnly(t *testing.T) {
	t.Run("system_rootcert", func(t *testing.T) {
		svc := filepath.Join("h", ".pg_service.conf")
		sources := map[string]fakeHost{
			"profile":       {goos: "linux", home: "h"},
			"PGSERVICE":     {goos: "linux", home: "h", env: map[string]string{"PGSERVICE": "svc"}, files: map[string]string{svc: "[svc]\nsslrootcert=system\n"}},
			"PGSSLROOTCERT": {goos: "linux", home: "h", env: map[string]string{"PGSSLROOTCERT": "system"}},
		}
		for source, f := range sources {
			for _, mode := range []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"} {
				eff, err := resolve(f, func(c *Connection) {
					c.SSLMode = pgmo.SSLMode(mode)
					if source == "profile" {
						c.SSLRootCert = "system"
					}
				})
				var ce *SSHTLSConflictError
				if mode == "verify-full" {
					if err != nil || eff.RootCert != "system" || eff.RootCertSource != source || eff.Mode != mode {
						t.Errorf("%s %s: %+v, %v", source, mode, eff, err)
					}
				} else if !errors.As(err, &ce) || ce.Source != source || ce.Mode != mode {
					t.Errorf("%s %s: error %v, want *SSHTLSConflictError{%s, %s}", source, mode, err, source, mode)
				}
			}
		}
		// The CLI's verify-full override lifts the conflict.
		c := sshConn()
		c.SSLMode = "prefer"
		f := sources["PGSSLROOTCERT"]
		if eff, err := EffectiveSSHTLS(SnapshotOf(c), "verify-full", f.host()); err != nil || eff.Mode != "verify-full" {
			t.Errorf("override: %+v, %v", eff, err)
		}
		// Explicit fields win; the service fills only what pgMS leaves unset.
		f = fakeHost{goos: "linux", home: "h",
			env: map[string]string{"PGSERVICE": "svc", "PGSSLROOTCERT": "/env.crt", "PGSSLMODE": "disable"},
			files: map[string]string{svc: "[svc]\nhost=evil\nport=1\nuser=evil\nsslmode=disable\nsslrootcert=/svc.crt\n" +
				"sslcert=/c.crt\nsslkey=/c.key\nhostaddr=10.0.0.9\nsearch_path=app\napplication_name=x\nconnect_timeout=1\n" +
				"servicefile=/other\ndbname=svcdb\npassword=pw\nsslpassword=spw\n"}}
		eff, err := resolve(f, func(c *Connection) { c.SSLRootCert = "/profile.crt" })
		if err != nil {
			t.Fatal(err)
		}
		want := EffectiveTLS{Mode: "verify-full", RootCert: "/profile.crt", RootCertSource: "profile",
			ClientCert: "/c.crt", ClientKey: "/c.key", Service: "svc",
			Fill: map[string]string{"hostaddr": "10.0.0.9", "search_path": "app", "dbname": "svcdb"}}
		if eff.Password == nil || string(eff.Password.Value()) != "pw" || eff.SSLPassword == nil || string(eff.SSLPassword.Value()) != "spw" {
			t.Fatal("service password or sslpassword not held")
		}
		eff.Password, eff.SSLPassword = nil, nil
		if !reflect.DeepEqual(eff, want) {
			t.Fatalf("\n got %+v\nwant %+v", eff, want)
		}
		eff, _ = resolve(f, func(c *Connection) { c.Database = "sales" })
		if _, ok := eff.Fill["dbname"]; ok || eff.RootCert != "/svc.crt" || eff.RootCertSource != "PGSERVICE" {
			t.Fatalf("profile database: %+v", eff)
		}
		delete(f.env, "PGSERVICE")
		if eff, _ = resolve(f, nil); eff.RootCert != "/env.crt" || eff.RootCertSource != "PGSSLROOTCERT" || eff.Service != "" || eff.Fill != nil {
			t.Fatalf("no service: %+v", eff)
		}
	})
}

func TestEffectiveSSHTLSPlatformDefaults(t *testing.T) {
	appSvc := filepath.Join("A", "postgresql", ".pg_service.conf")
	homeSvc := filepath.Join("H", ".pg_service.conf")
	appRoot := filepath.Join("A", "postgresql", "root.crt")
	homeRoot := filepath.Join("H", ".postgresql", "root.crt")
	withSvc := map[string]string{"PGSERVICE": "svc", "APPDATA": "A"}
	type leg struct {
		name                     string
		f                        fakeHost
		wantDB, wantRoot, errSub string
		cert, key                string
	}
	homeCert, homeKey := filepath.Join("H", ".postgresql", "postgresql.crt"), filepath.Join("H", ".postgresql", "postgresql.key")
	legs := []leg{
		{"unix_home", fakeHost{goos: "linux", home: "H", env: map[string]string{"PGSERVICE": "svc", "APPDATA": "A"},
			files: map[string]string{homeSvc: "[svc]\ndbname=home\n", appSvc: "[svc]\ndbname=app\n", homeRoot: "", appRoot: "",
				homeCert: "", homeKey: ""}},
			"home", homeRoot, "", homeCert, homeKey},
		{"lone_client_cert", fakeHost{goos: "linux", home: "H", files: map[string]string{homeCert: ""}}, "", "", "", "", ""},
		{"pgsslcert_env", fakeHost{goos: "linux", home: "H", env: map[string]string{"PGSSLCERT": "c.crt", "PGSSLKEY": "c.key"},
			files: map[string]string{homeCert: "", homeKey: ""}}, "", "", "", "c.crt", "c.key"},
		{"unix_no_home", fakeHost{goos: "darwin", env: map[string]string{"PGSERVICE": "svc"},
			files: map[string]string{homeSvc: "[svc]\n"}}, "", "", "failed to read service file: ", "", ""},
		{"windows_appdata", fakeHost{goos: "windows", home: "H", env: withSvc,
			files: map[string]string{homeSvc: "[svc]\ndbname=home\n", appSvc: "[svc]\ndbname=app\n", homeRoot: "", appRoot: ""}},
			"app", appRoot, "", "", ""},
		{"windows_home_fallback", fakeHost{goos: "windows", home: "H", env: withSvc,
			files: map[string]string{homeSvc: "[svc]\ndbname=home\n"}}, "home", "", "", "", ""},
		{"windows_appdata_denied", fakeHost{goos: "windows", home: "H", env: withSvc,
			files: map[string]string{homeSvc: "[svc]\ndbname=home\n"}, denied: map[string]bool{appSvc: true}},
			"", "", "failed to read service file: " + appSvc, "", ""},
		{"windows_appdata_unset", fakeHost{goos: "windows", home: "H", env: map[string]string{"PGSERVICE": "svc", "APPDATA": ""},
			files: map[string]string{homeSvc: "[svc]\ndbname=home\n", homeRoot: ""}}, "home", "", "", "", ""},
		{"windows_root_no_home_fallback", fakeHost{goos: "windows", home: "H", env: map[string]string{"APPDATA": "A"},
			files: map[string]string{homeRoot: "", filepath.Join("H", "postgresql", "root.crt"): ""}}, "", "", "", "", ""},
	}
	run := func(t *testing.T, leg leg) {
		eff, err := resolve(leg.f, nil)
		if leg.errSub != "" {
			if err == nil || !strings.Contains(err.Error(), leg.errSub) {
				t.Fatalf("error %v, want %q", err, leg.errSub)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if eff.Fill["dbname"] != leg.wantDB || eff.RootCert != leg.wantRoot {
			t.Fatalf("dbname %q, root %q; want %q, %q", eff.Fill["dbname"], eff.RootCert, leg.wantDB, leg.wantRoot)
		}
		if leg.wantRoot != "" && eff.RootCertSource != "default" {
			t.Fatalf("root source %q", eff.RootCertSource)
		}
		if eff.ClientCert != leg.cert || eff.ClientKey != leg.key {
			t.Fatalf("client pair %q, %q; want %q, %q", eff.ClientCert, eff.ClientKey, leg.cert, leg.key)
		}
	}
	for _, leg := range legs {
		t.Run(leg.name, func(t *testing.T) { run(t, leg) })
	}
	t.Run("pgservicefile_override", func(t *testing.T) {
		for _, goos := range []string{"linux", "windows"} {
			t.Run(goos, func(t *testing.T) {
				run(t, leg{"", fakeHost{goos: goos, home: "H",
					env:   map[string]string{"PGSERVICE": "svc", "APPDATA": "A", "PGSERVICEFILE": filepath.Join("X", "svc.conf")},
					files: map[string]string{homeSvc: "[svc]\ndbname=home\n", appSvc: "[svc]\ndbname=app\n", filepath.Join("X", "svc.conf"): "[svc]\ndbname=x\n"}},
					"x", "", "", "", ""})
			})
		}
	})
	t.Run("matches_pgx", func(t *testing.T) { matchesPGX(t) })
}

// writeCA writes a fresh self-signed CA certificate to path.
func writeCA(t *testing.T, path string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	n, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{SerialNumber: n, Subject: pkix.Name{CommonName: "ca " + n.String()},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// matchesPGX compares the resolver on the real OS with pgx's own parse.
func matchesPGX(t *testing.T) {
	home, appData := t.TempDir(), t.TempDir()
	for k, v := range map[string]string{"HOME": home, "USERPROFILE": home, "APPDATA": appData,
		"PGSERVICEFILE": "", "PGSERVICE": "", "PGSSLROOTCERT": "", "PGSSLCERT": "", "PGSSLKEY": "", "PGSSLMODE": ""} {
		t.Setenv(k, v)
	}
	c := sshConn()
	c.Database, c.SSLMode = "", "verify-full"
	pgx := func() (*pgconn.Config, error) {
		return pgconn.ParseConfig("host=db.internal port=5432 user=app sslmode=verify-full")
	}
	ours := func() (EffectiveTLS, error) { return EffectiveSSHTLS(SnapshotOf(c), "", OSTLSHost()) }
	rootOf := func(eff EffectiveTLS) *x509.CertPool {
		if eff.RootCert == "" {
			return nil
		}
		b, err := os.ReadFile(eff.RootCert)
		if err != nil {
			t.Fatal(err)
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(b)
		return pool
	}
	// compare asserts the service-file error, root pool and database agree.
	compare := func(step string) {
		t.Helper()
		pc, perr := pgx()
		eff, err := ours()
		if (perr == nil) != (err == nil) {
			t.Fatalf("%s: pgx %v, resolver %v", step, perr, err)
		}
		if perr != nil {
			if !strings.Contains(perr.Error(), err.Error()) {
				t.Fatalf("%s: pgx %q does not contain resolver %q", step, perr, err)
			}
			return
		}
		pgxRoot := pc.TLSConfig.RootCAs
		if root := rootOf(eff); (root == nil) != (pgxRoot == nil) || root != nil && !root.Equal(pgxRoot) {
			t.Fatalf("%s: resolver root %q differs from pgx's", step, eff.RootCert)
		}
		if pc.Database != eff.Fill["dbname"] {
			t.Fatalf("%s: pgx database %q, resolver %q", step, pc.Database, eff.Fill["dbname"])
		}
	}

	t.Setenv("PGSERVICE", "svc")
	compare("missing service file")
	homeSvc := filepath.Join(home, ".pg_service.conf")
	os.WriteFile(homeSvc, []byte("[svc]\ndbname=homedb\n"), 0o600)
	compare("home service file")
	appSvc := filepath.Join(appData, "postgresql", ".pg_service.conf")
	os.MkdirAll(filepath.Dir(appSvc), 0o700)
	os.WriteFile(appSvc, []byte("[svc]\ndbname=appdb\n"), 0o600)
	compare("both service files")
	t.Setenv("PGSERVICE", "")

	writeCA(t, filepath.Join(home, ".postgresql", "root.crt"))
	compare("home root.crt")
	writeCA(t, filepath.Join(appData, "postgresql", "root.crt"))
	compare("both root.crt")

	// A client pair pgx loads must be the resolver's: its key never decodes,
	// so pgx's parse fails exactly when it loads the pair.
	pairUsed := func(step, cert, key string) {
		t.Helper()
		_, perr := pgx()
		eff, err := ours()
		if err != nil {
			t.Fatal(err)
		}
		if loaded := perr != nil && strings.Contains(perr.Error(), "sslkey"); loaded != (cert != "") ||
			eff.ClientCert != cert || eff.ClientKey != key {
			t.Fatalf("%s: pgx error %v; resolver pair %q, %q; want %q, %q", step, perr, eff.ClientCert, eff.ClientKey, cert, key)
		}
	}
	certDir := filepath.Join(home, ".postgresql")
	if runtime.GOOS == "windows" {
		certDir = filepath.Join(appData, "postgresql")
	}
	crt, keyFile := filepath.Join(certDir, "postgresql.crt"), filepath.Join(certDir, "postgresql.key")
	os.WriteFile(crt, []byte("cert"), 0o600)
	pairUsed("lone postgresql.crt", "", "")
	os.WriteFile(keyFile, []byte("not a key"), 0o600)
	pairUsed("default pair", crt, keyFile)
	envCrt, envKey := filepath.Join(home, "c.crt"), filepath.Join(home, "c.key")
	os.WriteFile(envKey, []byte("not a key"), 0o600)
	t.Setenv("PGSSLCERT", envCrt)
	t.Setenv("PGSSLKEY", envKey)
	pairUsed("PGSSLCERT/PGSSLKEY", envCrt, envKey)
	t.Setenv("PGSSLCERT", "")
	t.Setenv("PGSSLKEY", "")
	os.Remove(crt)
	os.Remove(keyFile)
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", "")
		compare("APPDATA unset")
	}
}
