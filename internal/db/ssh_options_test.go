package db

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db/sshtest"
)

// sshProfile is a valid, normalized SSH profile whose database host is
// db.internal.
func sshProfile() config.Connection {
	return config.Connection{
		Name: "s", RecordID: "r1", AuthMethod: config.AuthPassword,
		Host: "db.internal", Port: 5432, Database: "app", User: "alice", SSLMode: pgmo.SSLModeDisable,
		SSH: &config.SSHSettings{Host: "bastion.example", Port: 22, User: "ops", Auth: config.SSHAuthAgent},
	}
}

// ambientService writes body as the entry of service svc and makes it the
// ambient PGSERVICE; it returns the file's path.
func ambientService(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pg_service.conf")
	writeFile(t, path, "[svc]\n"+body)
	t.Setenv("PGSERVICEFILE", path)
	t.Setenv("PGSERVICE", "svc")
	return path
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func testStubs(t *testing.T) (*config.ServiceStubs, string) {
	t.Helper()
	dir := t.TempDir()
	p, err := config.OpenPrivateDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := config.NewServiceStubs(p)
	t.Cleanup(func() { s.Shutdown(); p.Close() })
	return s, dir
}

// stubCount counts a ServiceStubs' references.
type stubCount struct {
	serviceStubRefs
	acquires, releases int
	fail               error
}

func (s *stubCount) Acquire(name string) (string, error) {
	s.acquires++
	if s.fail != nil {
		return "", s.fail
	}
	return s.serviceStubRefs.Acquire(name)
}

func (s *stubCount) Release(name string) {
	s.releases++
	s.serviceStubRefs.Release(name)
}

func pinOf(t *testing.T, c config.Connection, h config.TLSHost, stubs serviceStubRefs) *sshPin {
	t.Helper()
	if stubs == nil {
		stubs, _ = testStubs(t)
	}
	pin, err := pinSSHRoute(config.SnapshotOf(&c), "", h, stubs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pin.release)
	return pin
}

func sshOptions(t *testing.T, c config.Connection, role Role, pin *sshPin) pgmo.ConnectionOptions {
	t.Helper()
	co, err := sshToOptions(c, role, pin)
	if err != nil {
		t.Fatal(err)
	}
	return co
}

// parsed is pgx's parse of co as pgmo writes it.
func parsed(t *testing.T, co pgmo.ConnectionOptions) *pgconn.Config {
	t.Helper()
	cs, err := co.ConnectionString(false)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgconn.ParseConfig(cs)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// stubConnect connects co through a transport whose every dial reaches
// stub, as the tunnel's channels do, and counts the dials.
func stubConnect(t *testing.T, co pgmo.ConnectionOptions, stub *sshtest.PGStub) (*pgmo.Server, *atomic.Int32, error) {
	t.Helper()
	addr, err := stub.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stub.Close)
	co.ConnString = "default_query_exec_mode=simple_protocol" // the stub speaks the simple protocol only
	dials := new(atomic.Int32)
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	lookup := func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv, err := pgmo.Connect(ctx, co, pgmo.WithTransport(dial, lookup))
	if err == nil {
		t.Cleanup(srv.Close)
	}
	return srv, dials, err
}

// testCA is a CA's PEM and a function issuing its server certificates.
func testCA(t *testing.T) ([]byte, func(name string) *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(name string) *tls.Config {
		lk, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{
			SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		ld, err := x509.CreateCertificate(rand.Reader, leaf, ca, &lk.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{ld}, PrivateKey: lk}}}
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), issue
}

// defaultRootCert is pgx's platform default root certificate path.
func defaultRootCert(home string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("APPDATA"), "postgresql", "root.crt")
	}
	return filepath.Join(home, ".postgresql", "root.crt")
}

func TestSSHOptionsOneRepresentation(t *testing.T) {
	t.Run("every_key", func(t *testing.T) {
		clearLibpqEnv(t)
		ambientService(t, "hostaddr=127.0.0.1\nsslnegotiation=postgres\noptions=-c geqo=off\nsearch_path=s1\n"+
			"dbname=svcdb\npassword=svcpw\nsslpassword=sp\napplication_name=svcapp\nconnect_timeout=3\n"+
			"target_session_attrs=any\nwork_mem=8MB\n")
		c := sshProfile()
		c.SSLMode = pgmo.SSLModeVerifyFull
		c.ExtraProperties = "work_mem=4MB"
		pin := pinOf(t, c, config.OSTLSHost(), nil)
		co := sshOptions(t, c, RoleExplorer, pin)
		if _, err := co.ConnectionString(false); err != nil {
			t.Fatalf("pgmo refused the options: %v", err)
		}
		if co.SSLMode != "" || co.SSLRootCert != "" || co.SSLCert != "" || co.SSLKey != "" || co.Service != "" {
			t.Errorf("TLS or service fields set: %+v", co)
		}
		if co.Database != "app" || co.Password != "svcpw" || co.ApplicationName != "pgMS" || co.Params["work_mem"] != "4MB" {
			t.Errorf("fields = %q %q %q %v", co.Database, co.Password, co.ApplicationName, co.Params)
		}
		want := map[string]string{
			"hostaddr": "127.0.0.1", "sslnegotiation": "postgres", "options": "-c geqo=off", "search_path": "s1",
			"sslpassword": "sp", "target_session_attrs": "any", "sslmode": "verify-full",
			"sslrootcert": "", "sslcert": "", "sslkey": "", "servicefile": pin.stub,
		}
		if len(co.ExtraKeywords) != len(want) {
			t.Errorf("ExtraKeywords = %v, want %v", co.ExtraKeywords, want)
		}
		for k, v := range want {
			if got, ok := co.ExtraKeywords[k]; !ok || got != v {
				t.Errorf("ExtraKeywords[%s] = %q, %v, want %q", k, got, ok, v)
			}
		}
		if pin.stub == "" {
			t.Error("no service stub")
		}
	})

	t.Run("tls_keywords", func(t *testing.T) {
		home := clearLibpqEnv(t)
		root := filepath.Join(home, "ca.pem")
		caPEM, _ := testCA(t)
		writeFile(t, root, string(caPEM))
		t.Setenv("PGSSLROOTCERT", root)
		c := sshProfile()
		c.SSLMode = pgmo.SSLModeVerifyFull
		co := sshOptions(t, c, RoleQuery, pinOf(t, c, config.OSTLSHost(), nil))
		if co.SSLMode != "" || co.SSLRootCert != "" {
			t.Errorf("SSLMode %q SSLRootCert %q set as fields", co.SSLMode, co.SSLRootCert)
		}
		if co.ExtraKeywords["sslmode"] != "verify-full" || co.ExtraKeywords["sslrootcert"] != root {
			t.Errorf("ExtraKeywords = %v", co.ExtraKeywords)
		}
		os.Unsetenv("PGSSLROOTCERT")
		cfg := parsed(t, co)
		if cfg.TLSConfig == nil || cfg.TLSConfig.RootCAs == nil || cfg.TLSConfig.ServerName != "db.internal" {
			t.Fatalf("TLS = %+v", cfg.TLSConfig)
		}
	})

	t.Run("explicit_empty_suppresses", func(t *testing.T) {
		home := clearLibpqEnv(t)
		c := sshProfile()
		c.SSLMode = pgmo.SSLModeRequire
		pin := pinOf(t, c, config.OSTLSHost(), nil)
		caPEM, _ := testCA(t)
		writeFile(t, defaultRootCert(home), string(caPEM)) // after the pin
		co := sshOptions(t, c, RoleExplorer, pin)
		if v, ok := co.ExtraKeywords["sslrootcert"]; !ok || v != "" {
			t.Fatalf("sslrootcert = %q, %v, want explicit ''", v, ok)
		}
		if cfg := parsed(t, co); cfg.TLSConfig == nil || cfg.TLSConfig.RootCAs != nil {
			t.Errorf("default root.crt read: %+v", cfg.TLSConfig)
		}
	})

	t.Run("read_only", func(t *testing.T) {
		clearLibpqEnv(t)
		ambientService(t, "Default_Transaction_Read_Only=off\nsearch_path=s1\n")
		c := sshProfile()
		pin := pinOf(t, c, config.OSTLSHost(), nil)
		co := sshOptions(t, c, RoleCLIRead, pin)
		stub := &sshtest.PGStub{}
		if _, _, err := stubConnect(t, co, stub); err != nil {
			t.Fatal(err)
		}
		su := stub.Startups()[0]
		if su["default_transaction_read_only"] != "on" || su["search_path"] != "s1" {
			t.Errorf("startup = %v", su)
		}
		if _, ok := su["Default_Transaction_Read_Only"]; ok {
			t.Errorf("the service's read-only override reached the server: %v", su)
		}
		// The read-only role parses the service file no more: a
		// target_session_attrs the ambient entry gains after the pin
		// reaches no option.
		ambientService(t, "Default_Transaction_Read_Only=off\nsearch_path=s1\ntarget_session_attrs=read-write\n")
		if again := sshOptions(t, c, RoleCLIRead, pin); again.TargetSessionAttrs != co.TargetSessionAttrs {
			t.Errorf("TargetSessionAttrs %q after the ambient change, %q before: re-parsed", again.TargetSessionAttrs, co.TargetSessionAttrs)
		}
	})

	t.Run("direct_unchanged", func(t *testing.T) {
		clearLibpqEnv(t)
		t.Setenv("PGTARGETSESSIONATTRS", "read-write")
		c := config.Connection{Host: "h", SSLMode: pgmo.SSLModeRequire, AuthMethod: config.AuthPassword}
		co, err := ToOptions(c, RoleCLIRead)
		if err != nil {
			t.Fatal(err)
		}
		if co.TargetSessionAttrs != pgmo.TargetSessionPrimary {
			t.Errorf("TargetSessionAttrs %q", co.TargetSessionAttrs)
		}
		if co.ExtraKeywords != nil || co.SSLMode != "require" {
			t.Errorf("direct options changed: %+v", co)
		}
	})
}

func TestSSHPinnedTLSResolution(t *testing.T) {
	t.Run("service_changed", func(t *testing.T) {
		clearLibpqEnv(t)
		file := ambientService(t, "search_path=s1\n")
		c := sshProfile()
		pin := pinOf(t, c, config.OSTLSHost(), nil)
		writeFile(t, file, "not [ a service file")
		if cfg := parsed(t, sshOptions(t, c, RoleExplorer, pin)); cfg.RuntimeParams["search_path"] != "s1" {
			t.Errorf("search_path = %q", cfg.RuntimeParams["search_path"])
		}
	})

	t.Run("explicit_empty", func(t *testing.T) {
		clearLibpqEnv(t)
		c := sshProfile()
		co := sshOptions(t, c, RoleExplorer, pinOf(t, c, config.OSTLSHost(), nil))
		for _, k := range []string{"sslrootcert", "sslcert", "sslkey"} {
			if v, ok := co.ExtraKeywords[k]; !ok || v != "" {
				t.Errorf("%s = %q, %v, want explicit ''", k, v, ok)
			}
		}
		if cs, _ := co.ConnectionString(false); !strings.Contains(cs, "sslrootcert=''") {
			t.Errorf("connection string %q", cs)
		}
	})

	t.Run("rebuilds", func(t *testing.T) {
		clearLibpqEnv(t)
		ambientService(t, "search_path=s1\n")
		h := config.OSTLSHost()
		reads := 0
		read := h.ReadFile
		h.ReadFile = func(p string) ([]byte, error) { reads++; return read(p) }
		real, _ := testStubs(t)
		stubs := &stubCount{serviceStubRefs: real}
		c := sshProfile()
		pin := pinOf(t, c, h, stubs)
		for _, r := range []Role{RoleExplorer, RoleQuery, RoleCLIRead} {
			if cfg := parsed(t, sshOptions(t, c, r, pin)); cfg.RuntimeParams["search_path"] != "s1" {
				t.Errorf("role %d: search_path = %q", r, cfg.RuntimeParams["search_path"])
			}
		}
		if reads != 1 || stubs.acquires != 1 {
			t.Errorf("service reads %d, stub acquires %d; want 1, 1", reads, stubs.acquires)
		}
	})

	t.Run("no_service", func(t *testing.T) {
		clearLibpqEnv(t)
		real, dir := testStubs(t)
		stubs := &stubCount{serviceStubRefs: real}
		c := sshProfile()
		pin := pinOf(t, c, config.OSTLSHost(), stubs)
		co := sshOptions(t, c, RoleExplorer, pin)
		if _, ok := co.ExtraKeywords["servicefile"]; ok || pin.stub != "" || stubs.acquires != 0 {
			t.Errorf("servicefile %v, stub %q, acquires %d", co.ExtraKeywords, pin.stub, stubs.acquires)
		}
		if names := dirNames(t, dir); len(names) != 0 {
			t.Errorf("stub dir holds %v", names)
		}
	})

	t.Run("stub_refused", func(t *testing.T) {
		clearLibpqEnv(t)
		ambientService(t, "search_path=s1\n")
		real, _ := testStubs(t)
		stubs := &stubCount{serviceStubRefs: real, fail: fmt.Errorf("%w: injected", config.ErrServiceStub)}
		c := sshProfile()
		pin, err := pinSSHRoute(config.SnapshotOf(&c), "", config.OSTLSHost(), stubs)
		if !errors.Is(err, config.ErrServiceStub) || pin != nil {
			t.Errorf("pin %v, err %v; want ErrServiceStub", pin, err)
		}
	})

	t.Run("every_fill", func(t *testing.T) {
		for _, tc := range []struct {
			name, entry, profilePW, wantPW string
			env                            bool
		}{
			{"service_password", "password=svcpw\n", "", "svcpw", false},
			{"empty_password", "password=\n", "", "filepw", true},
			{"profile_password", "password=svcpw\n", "profpw", "profpw", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home := clearLibpqEnv(t)
				root := filepath.Join(home, "ca.pem")
				caPEM, _ := testCA(t)
				writeFile(t, root, string(caPEM))
				ambientService(t, tc.entry+"sslrootcert="+root+"\nsearch_path=s1\noptions=-c geqo=off\n"+
					"target_session_attrs=any\ndbname=svcdb\nlock_timeout=5s\n")
				if tc.env {
					t.Setenv("PGPASSWORD", "envpw")
					pass := filepath.Join(home, "pgpass")
					writeFile(t, pass, "db.internal:5432:svcdb:alice:filepw\n")
					t.Setenv("PGPASSFILE", pass)
				}
				c := sshProfile()
				c.Database, c.Password, c.SSLMode, c.ExtraProperties = "", tc.profilePW, pgmo.SSLModeVerifyFull, "work_mem=4MB"
				want, err := pgconn.ParseConfig("host=db.internal port=5432 user=alice sslmode=verify-full " +
					"application_name='pgMS - Query' connect_timeout=30 work_mem=4MB" + passwordKeyword(tc.profilePW))
				if err != nil {
					t.Fatal(err)
				}
				co := sshOptions(t, c, RoleQuery, pinOf(t, c, config.OSTLSHost(), nil))
				got := parsed(t, co)
				if co.Password != "" {
					got.Password = co.Password // pgmo sets the field on the parsed config
				}
				if fmt.Sprint(got.RuntimeParams) != fmt.Sprint(want.RuntimeParams) || got.Password != tc.wantPW ||
					got.Password != want.Password || got.Database != want.Database || got.User != want.User ||
					(got.ValidateConnect == nil) != (want.ValidateConnect == nil) ||
					!got.TLSConfig.RootCAs.Equal(want.TLSConfig.RootCAs) || got.TLSConfig.ServerName != want.TLSConfig.ServerName {
					t.Errorf("pinned parse differs from pgx's:\n got %v %q %q\nwant %v %q %q",
						got.RuntimeParams, got.Password, got.Database, want.RuntimeParams, want.Password, want.Database)
				}
			})
		}
	})

	t.Run("stub_released", func(t *testing.T) {
		clearLibpqEnv(t)
		ambientService(t, "search_path=s1\n")
		stubs, _ := testStubs(t)
		c := sshProfile()
		pin, err := pinSSHRoute(config.SnapshotOf(&c), "", config.OSTLSHost(), stubs)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(pin.stub); err != nil {
			t.Fatal(err)
		}
		pin.release()
		if _, err := os.Stat(pin.stub); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stub after release: %v", err)
		}
	})

	t.Run("explicit_database", func(t *testing.T) {
		for _, role := range []Role{RoleExplorer, RoleQuery, RoleActivityMonitor, RoleCLI, RoleCLIRead} {
			t.Run(fmt.Sprint("role", int(role)), func(t *testing.T) {
				clearLibpqEnv(t)
				ambientService(t, "dbname=svcdb\napplication_name=svcapp\n")
				for _, db := range []string{"app", ""} {
					c := sshProfile()
					c.Database = db
					pin := pinOf(t, c, config.OSTLSHost(), nil)
					if v, ok := pin.TLS.Fill["application_name"]; ok {
						t.Errorf("database %q: the service's application_name %q pinned", db, v)
					}
					co := sshOptions(t, c, role, pin)
					if v, ok := co.ExtraKeywords["dbname"]; ok != (db == "") || ok && v != "svcdb" {
						t.Errorf("database %q: dbname keyword %q, %v", db, v, ok)
					}
					if db == "" {
						// A rebuild for a database drops the pinned dbname.
						c.Database = "app"
						if v, ok := sshOptions(t, c, role, pin).ExtraKeywords["dbname"]; ok {
							t.Errorf("rebuild for app: dbname keyword %q", v)
						}
						c.Database = ""
					}
					stub := &sshtest.PGStub{}
					srv, _, err := stubConnect(t, co, stub)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := srv.DatabaseQuerier("other").Exec(context.Background(), "select 1"); err != nil {
						t.Fatal(err)
					}
					su := stub.Startups()
					wantRoot := db
					if db == "" {
						wantRoot = "svcdb"
					}
					if su[0]["database"] != wantRoot || su[len(su)-1]["database"] != "other" {
						t.Errorf("database %q: startups %v", db, su)
					}
					for _, s := range su {
						if s["application_name"] != role.ApplicationName() {
							t.Errorf("application_name = %q", s["application_name"])
						}
					}
				}
			})
		}
	})

	t.Run("hold_release_once", func(t *testing.T) {
		clearLibpqEnv(t)
		ambientService(t, "search_path=s1\n")
		real, _ := testStubs(t)
		stubs := &stubCount{serviceStubRefs: real}
		c := sshProfile()
		pin := pinOf(t, c, config.OSTLSHost(), stubs)
		h, err := holdSSHRoute(pin)
		if err != nil {
			t.Fatal(err)
		}
		res, err := h.Acquire()
		if err != nil {
			t.Fatal(err)
		}
		defer res.release()
		h.Release()
		h.Release()
		if stubs.acquires != 3 || stubs.releases != 1 {
			t.Errorf("acquires %d, releases %d; want 3, 1", stubs.acquires, stubs.releases)
		}
		if _, err := os.Stat(res.stub); err != nil {
			t.Errorf("stub gone under the result's reference: %v", err)
		}
	})
}

// passwordKeyword is the connection-string password keyword of a profile
// password, none when it is empty.
func passwordKeyword(v string) string {
	if v == "" {
		return ""
	}
	return " password='" + v + "'"
}

func TestSSHReadOnlyPinnedTranslation(t *testing.T) {
	t.Run("pure", func(t *testing.T) {
		for _, tc := range []struct {
			entry, env string
			want       pgmo.TargetSessionAttrs
			keep       string
		}{
			{"target_session_attrs=read-write\n", "", pgmo.TargetSessionPrimary, ""},
			{"target_session_attrs=read-only\n", "read-write", pgmo.TargetSessionStandby, ""},
			{"", "read-write", pgmo.TargetSessionPrimary, ""},
			{"", "read-only", pgmo.TargetSessionStandby, ""},
			{"target_session_attrs=prefer-standby\n", "read-write", "", "prefer-standby"},
		} {
			clearLibpqEnv(t)
			file := ambientService(t, tc.entry+"search_path=s1\n")
			c := sshProfile()
			pin := pinOf(t, c, config.OSTLSHost(), nil)
			writeFile(t, file, "not [ a service file")
			if tc.env != "" {
				t.Setenv("PGTARGETSESSIONATTRS", tc.env)
			}
			co := sshOptions(t, c, RoleCLIRead, pin)
			v, ok := co.ExtraKeywords["target_session_attrs"]
			if co.TargetSessionAttrs != tc.want || ok != (tc.keep != "") || v != tc.keep {
				t.Errorf("%q/%q: TargetSessionAttrs %q, keyword %q %v", tc.entry, tc.env, co.TargetSessionAttrs, v, ok)
			}
			if _, err := co.ConnectionString(false); err != nil {
				t.Error(err)
			}
			if co2 := sshOptions(t, c, RoleQuery, pin); co2.TargetSessionAttrs != "" {
				t.Errorf("RoleQuery translated: %q", co2.TargetSessionAttrs)
			}
		}
	})
}

// TestSSHPinRefusalsTyped: a TLS conflict or a stub failure at a connect or
// a child is refused with its reason, before any dial.
func TestSSHPinRefusalsTyped(t *testing.T) {
	c := sshProfile()
	c.SSHState = config.SSHStateValid
	t.Run("tls_conflict", func(t *testing.T) {
		clearLibpqEnv(t)
		t.Setenv("PGSSLROOTCERT", "system")
		c := c
		c.SSLMode = pgmo.SSLModeRequire
		_, err := Connect(t.Context(), c, RoleQuery)
		wantReason(t, err, ReasonTLSConflict, SSHPhaseStart)
	})
	failing := &stubCount{fail: fmt.Errorf("%w: injected", config.ErrServiceStub)}
	t.Run("stub", func(t *testing.T) {
		clearLibpqEnv(t)
		ambientService(t, "search_path=s1\n")
		old := sshStubs
		sshStubs = failing
		t.Cleanup(func() { sshStubs = old })
		_, err := Connect(t.Context(), c, RoleQuery)
		wantReason(t, err, ReasonServiceStub, SSHPhaseStart)
	})
	t.Run("child_stub", func(t *testing.T) {
		parent := &ServerConn{Opts: c, sshPin: &sshPin{TLS: config.EffectiveTLS{Service: "svc"}, stubs: failing}}
		_, err := ConnectChild(t.Context(), parent, c, RoleQuery)
		wantReason(t, err, ReasonServiceStub, SSHPhaseStart)
	})
}

// TestLazyStubsRetryOpen: a config directory that cannot be opened fails
// that Acquire only; a later one opens it.
func TestLazyStubsRetryOpen(t *testing.T) {
	home := t.TempDir()
	blocker := filepath.Join(home, "cfg")
	writeFile(t, blocker, "")
	for _, k := range []string{"APPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(k, blocker)
	}
	s := &lazyStubs{}
	if _, err := s.Acquire("svc"); !errors.Is(err, config.ErrServiceStub) {
		t.Fatalf("Acquire under a file: %v, want ErrServiceStub", err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	p, err := s.Acquire("svc")
	if err != nil || p == "" {
		t.Fatalf("Acquire once the directory can open: %q, %v", p, err)
	}
	s.Release("svc")
	s.stubs.Shutdown()
	s.dir.Close()
}

func TestAmbientPGServiceFillsUnsetOnly(t *testing.T) {
	t.Run("system_rootcert_dial", func(t *testing.T) {
		clearLibpqEnv(t)
		t.Setenv("PGSSLROOTCERT", "system")
		c := sshProfile()
		c.SSLMode = pgmo.SSLModeRequire
		var conflict *config.SSHTLSConflictError
		if _, err := pinSSHRoute(config.SnapshotOf(&c), "", config.OSTLSHost(), nil); !errors.As(err, &conflict) {
			t.Fatalf("err = %v, want SSHTLSConflictError", err)
		}

		c.SSLMode = pgmo.SSLModeVerifyFull
		pin := pinOf(t, c, config.OSTLSHost(), nil)
		tlsCfg, _, err := sshtest.SelfSignedTLS()
		if err != nil {
			t.Fatal(err)
		}
		_, dials, err := stubConnect(t, sshOptions(t, c, RoleExplorer, pin), &sshtest.PGStub{TLS: tlsCfg})
		if err == nil || dials.Load() == 0 {
			t.Errorf("verify-full + system: dials %d, err %v; want a dial the system roots refuse", dials.Load(), err)
		}

		bad := *pin
		bad.TLS.Mode = "require"
		if _, err := sshToOptions(c, RoleExplorer, &bad); !errors.As(err, &conflict) {
			t.Errorf("dial re-check: err = %v", err)
		}

		d := config.Connection{Host: "h", SSLMode: pgmo.SSLModePrefer, SSLRootCert: "system", AuthMethod: config.AuthPassword}
		if co, err := ToOptions(d, RoleExplorer); err != nil || co.ExtraKeywords != nil || co.SSLMode != "prefer" || co.SSLRootCert != "system" {
			t.Errorf("direct route changed: %+v, %v", co, err)
		}
	})
}

func TestSSHVerifyFullHostnameOffline(t *testing.T) {
	home := clearLibpqEnv(t)
	caPEM, issue := testCA(t)
	root := filepath.Join(home, "ca.pem")
	writeFile(t, root, string(caPEM))
	c := sshProfile()
	c.SSLMode, c.SSLRootCert = pgmo.SSLModeVerifyFull, root
	pin := pinOf(t, c, config.OSTLSHost(), nil)
	for name, ok := range map[string]bool{"db.internal": true, "bastion.example": false, "127.0.0.1": false} {
		stub := &sshtest.PGStub{TLS: issue(name)}
		_, _, err := stubConnect(t, sshOptions(t, c, RoleExplorer, pin), stub)
		if (err == nil) != ok {
			t.Errorf("certificate for %s: err = %v", name, err)
		}
	}
}

func TestSSHProfileValidationAtSaveLoadAndDial(t *testing.T) {
	t.Run("dial", func(t *testing.T) {
		clearLibpqEnv(t)
		c := sshProfile()
		pin := pinOf(t, c, config.OSTLSHost(), nil)
		for _, mutate := range []func(*config.Connection){
			func(c *config.Connection) { c.Service = "svc" },
			func(c *config.Connection) { c.Host = "a,b" },
			func(c *config.Connection) { c.SSH = nil },
			func(c *config.Connection) { c.ExtraProperties = "sslmode=disable" },
		} {
			bad := sshProfile()
			mutate(&bad)
			var invalid *config.SSHSettingsError
			if _, err := sshToOptions(bad, RoleExplorer, pin); !errors.As(err, &invalid) {
				t.Errorf("%+v: err = %v, want SSHSettingsError", bad, err)
			}
		}
	})
}

// FR-081: an SSH connection hands no client tool its options (a tool would
// connect around the tunnel, with the password in its environment); a
// direct one still does.
func TestToolOptionsDirectOnly(t *testing.T) {
	ssh := &ServerConn{Opts: config.Connection{Host: "db.internal", Password: "canary-secret", SSH: &config.SSHSettings{Host: "bastion", Port: 22, User: "jump"}}}
	if co, err := ssh.Options(RoleExplorer); !errors.Is(err, ErrToolsDirectOnly) || co.Password != "" || co.Host != "" {
		t.Errorf("SSH: %+v, %v", co, err)
	}
	direct := &ServerConn{Opts: config.Connection{Host: "db.internal"}}
	if co, err := direct.Options(RoleExplorer); err != nil || co.Host != "db.internal" {
		t.Errorf("direct: %+v, %v", co, err)
	}
}
