package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/db/sshtest"
)

func TestRouteSnapshotRequiredOnEveryPath(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		sshHome(t)
		saveSSH(t, "tun", config.SSHAuthPassword)
		// A record with no route_auth is not authorized, whatever the
		// service and PGPASSWORD, as pgx reads them, offer.
		editSSHFile(t, func(r map[string]any) { r["route_auth"] = "" })
		pgService(t, "password=svc-secret\n")
		t.Setenv("PGPASSWORD", "ambient")
		h := &sshHarness{}
		// The last refused before its --sslmode is checked (step 4 before 5).
		for _, argv := range [][]string{{"profile", "test", "tun"}, {"server", "info", "-p", "tun"}, {"server", "info", "-p", "tun", "--sslmode", "require"}} {
			wantSSHError(t, h.run(t, append(argv, "-o", "json")...), 4, "AUTH_FAILED", "ssh-route-not-authorized", "tun")
		}
		if h.dials != 0 || h.loads != 0 {
			t.Errorf("%d dials, %d direct loads", h.dials, h.loads)
		}
	})
}

func TestCLILoaderFailureOrder(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	if err := os.Remove(filepath.Join(config.ConfigDir(), "pgms.key")); err != nil {
		t.Fatal(err)
	}
	h := &sshHarness{}
	// Step 3 (presence) before step 4 (route authorization) before step 5 (TLS).
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--server", "x", "--sslmode", "require"),
		2, "USAGE_ERROR", "", "--server")
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "require"),
		4, "AUTH_FAILED", "ssh-route-not-authorized")
	// Step 2 (a client tool) before step 3.
	backup := []string{"maint", "backup", "app", "--to", "app.dump", "--allow", "admin", "-p", "tun", "-o", "json"}
	wantSSHError(t, h.run(t, append(backup, "--port=x")...), 2, "USAGE_ERROR", "ssh-unsupported", "client tool")

	// Step 5 before step 6 (no saved SSH password) before step 7 (the
	// service's sslrootcert=system against prefer).
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
	editSSHFile(t, func(r map[string]any) { r["ssh_secret"], r["remember_ssh_secret"] = "", false })
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "require"), 2, "USAGE_ERROR", "", "verify-full")
	pgService(t, "sslrootcert=system\n")
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json"), 4, "AUTH_FAILED", "ssh-secret-missing")

	// Step 1 (an invalid profile) before step 2, held parse error or not.
	editSSHFile(t, func(r map[string]any) { r["extra_properties"] = "hostaddr=10.0.0.1" })
	for _, argv := range [][]string{backup, append(backup, "--sslmode", "bogus"), {"server", "info", "-p", "tun", "-o", "json"},
		{"profile", "test", "tun", "-o", "json"}, {"profile", "test", "tun", "-o", "json", "--sslmode", "bogus"}} {
		wantSSHError(t, h.run(t, argv...), 2, "USAGE_ERROR", "ssh-unsupported", "not valid")
	}
	if h.dials != 0 || h.tools != 0 {
		t.Errorf("%d dials, %d tool calls", h.dials, h.tools)
	}
}

func TestCLIUnnamedSSHProfileDisplay(t *testing.T) {
	sshHome(t)
	c := saveSSH(t, "", config.SSHAuthPassword)
	const display = "db.internal via [127.0.0.1]:1"
	r := (&sshHarness{}).run(t, "profile", "show", c.GeneratedName(), "-o", "json")
	if r.exit != 0 {
		t.Fatalf("exit %d\n%s", r.exit, r.stdout)
	}
	data := envelope(t, r.stdout)["data"].(map[string]any)
	if data["name"] != display || data["generatedName"] != nil {
		t.Errorf("name %v, generatedName %v; want %q and none", data["name"], data["generatedName"], display)
	}
	r = (&sshHarness{}).run(t, "profile", "test", c.GeneratedName(), "-o", "json")
	if strings.Contains(r.stdout, "alice@") || strings.Contains(r.stdout, "ops@") {
		t.Errorf("a user in the display:\n%s", r.stdout)
	}
}

func TestCLIProfileListEmptyCountsSSH(t *testing.T) {
	sshHome(t)
	saveSSH(t, "", config.SSHAuthPassword)
	r := (&sshHarness{}).run(t, "profile", "list", "-o", "json")
	if !strings.Contains(r.stdout, "1 recent connection(s)") {
		t.Errorf("exit %d:\n%s", r.exit, r.stdout)
	}
}

func TestCLIProfileListShowsSSHGeneratedName(t *testing.T) {
	sshHome(t)
	c := saveSSH(t, "", config.SSHAuthPassword)
	r := (&sshHarness{}).run(t, "profile", "list", "--all", "-o", "json")
	if r.exit != 0 || !strings.Contains(r.stdout, `"`+c.GeneratedName()+`"`) {
		t.Fatalf("exit %d, no %q row:\n%s", r.exit, c.GeneratedName(), r.stdout)
	}
	r = (&sshHarness{}).run(t, "profile", "list", "--all")
	if !strings.Contains(r.stdout, c.GeneratedName()) {
		t.Errorf("text lacks %q:\n%s", c.GeneratedName(), r.stdout)
	}
}

// TestCLIUnloadableSSHFile: with ssh_connections.json present but not
// loadable, a named profile resolves to nothing, not even a direct profile
// of an SSH alias's name; profile list warns and lists the direct ones.
// With no SSH file a direct profile resolves as before.
func TestCLIUnloadableSSHFile(t *testing.T) {
	t.Run("corrupt", func(t *testing.T) {
		sshHome(t)
		saveDirect(t, "tun")
		saveSSH(t, "ssh", config.SSHAuthPassword)
		// The alias takes the direct profile's name, as a newer pgMS's file
		// this one cannot read may hold.
		editSSHFile(t, func(rec map[string]any) { rec["profile"] = "tun" })
		corruptSSHFile(t)
		h := &sshHarness{env: map[string]string{}}
		for _, argv := range [][]string{{"server", "info", "-p", "tun"}, {"profile", "test", "tun"}, {"profile", "show", "tun"}} {
			wantSSHError(t, h.run(t, append(argv, "-o", "json")...), 1, "GENERAL_ERROR", "", "SSH profiles could not be read")
		}
		h.env["PGMS_PROFILE"] = "tun"
		wantSSHError(t, h.run(t, "server", "info", "-o", "json"), 1, "GENERAL_ERROR", "", "SSH profiles could not be read")
		delete(h.env, "PGMS_PROFILE")
		if h.dials != 0 {
			t.Errorf("%d dials", h.dials)
		}
		r := h.run(t, "profile", "list", "-o", "json")
		if w := warnings(envelope(t, r.stdout)); r.exit != 0 || len(w) != 1 || !strings.Contains(w[0], "SSH profiles could not be read") ||
			!strings.Contains(r.stdout, `"tun"`) {
			t.Errorf("exit %d, warnings %q:\n%s", r.exit, w, r.stdout)
		}
	})
	t.Run("absent", func(t *testing.T) {
		sshHome(t)
		saveDirect(t, "dev")
		h := &sshHarness{}
		h.run(t, "server", "info", "-p", "dev", "-o", "json")
		if h.dials != 1 {
			t.Errorf("%d dials", h.dials)
		}
	})
	// No config directory: config.json falls back to .\pgms, and there is
	// no SSH file to warn about.
	t.Run("no_config_dir", func(t *testing.T) {
		sshHome(t)
		saveDirect(t, "dev")
		b, err := os.ReadFile(filepath.Join(config.ConfigDir(), "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		t.Chdir(t.TempDir())
		if err := os.Mkdir("pgms", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join("pgms", "config.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, env := range []string{"XDG_CONFIG_HOME", "HOME", "AppData"} {
			t.Setenv(env, "")
		}
		h := &sshHarness{}
		for _, argv := range [][]string{{"profile", "show", "dev"}, {"profile", "list"}} {
			if r := h.run(t, append(argv, "-o", "json")...); r.exit != 0 || len(warnings(envelope(t, r.stdout))) != 0 {
				t.Errorf("%v: exit %d:\n%s", argv, r.exit, r.stdout)
			}
		}
		h.run(t, "server", "info", "-p", "dev", "-o", "json")
		if h.dials != 1 {
			t.Errorf("%d dials", h.dials)
		}
	})
}

// corruptSSHFile makes the SSH profile file one this pgMS cannot load.
func corruptSSHFile(t *testing.T) {
	t.Helper()
	path := filepath.Join(config.ConfigDir(), "ssh_connections.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, regexp.MustCompile(`"version":\s*\d+`).ReplaceAll(b, []byte(`"version":99`)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// editSSHFile rewrites the SSH profile file's records through edit.
func editSSHFile(t *testing.T, edit func(rec map[string]any)) {
	t.Helper()
	path := filepath.Join(config.ConfigDir(), "ssh_connections.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	for _, r := range f["connections"].([]any) {
		edit(r.(map[string]any))
	}
	if b, err = json.Marshal(f); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// swapSeal gives a record's field another seal, which never opens there.
func swapSeal(field, from string) func(map[string]any) {
	return func(r map[string]any) { r[field] = r[from] }
}

func TestCLILoaderOpensSealsAfterRouteAuth(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	h := &sshHarness{}
	// The credentials' seals never open: a step-5 refusal still wins.
	editSSHFile(t, func(r map[string]any) { r["password"], r["ssh_secret"] = r["route_auth"], r["route_auth"] })
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "require"), 2, "USAGE_ERROR", "", "verify-full")
	// route_auth does not open: step 4 wins over step 5.
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	editSSHFile(t, swapSeal("route_auth", "password"))
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "require"), 4, "AUTH_FAILED", "ssh-route-not-authorized")
	// A bad timeout is refused before any seal opens.
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--connect-timeout", "0"), 2, "USAGE_ERROR", "", "--connect-timeout 0")
	if h.loads != 0 {
		t.Errorf("%d direct loads", h.loads)
	}
}

func TestCLIHeldParseErrorBeforeSealOpen(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	editSSHFile(t, swapSeal("route_auth", "password"))
	h := &sshHarness{}
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "bogus"), 2, "USAGE_ERROR", "", "verify-full")
	if h.loads != 0 {
		t.Errorf("%d direct loads", h.loads)
	}
}

func TestCLIUnknownHostNoPromptNoWrite(t *testing.T) {
	srv := &sshtest.Server{User: "ops", Password: "ssh-secret"}
	tn := cliTunnel(t, srv)
	if err := os.WriteFile(tn.store, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json")
	wantSSHError(t, r, 3, "CONNECTION_FAILED", "ssh-host-unknown")
	if h, _ := firstError(t, envelope(t, r.stdout))["hint"].(string); !strings.Contains(h, "Connect once in the TUI") {
		t.Errorf("hint %q", h)
	}
	if b, err := os.ReadFile(tn.store); err != nil || len(b) != 0 {
		t.Errorf("known_hosts written: %q, %v", b, err)
	}
	if c := srv.Counts(); c.AuthRequested || c.PGDials != 0 {
		t.Errorf("past the host key: %+v", c)
	}
}

func TestCLIGeneratedNameLookup(t *testing.T) {
	sshHome(t)
	c := saveSSH(t, "", config.SSHAuthPassword)
	h := &sshHarness{}
	wantSSHError(t, h.run(t, "server", "info", "-p", c.GeneratedName(), "-o", "json"), 3, "CONNECTION_FAILED", "ssh-unreachable")
	if h.dials != 0 {
		t.Errorf("%d direct dials", h.dials)
	}
}

func TestFailedSealCLIResolution(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		argv        []string
	}{
		{"db_seal", "password", nil},
		{"ssh_seal", "ssh_secret", nil},
		{"explicit_password", "password", []string{"--password-env", "PW"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sshHome(t)
			saveSSH(t, "tun", config.SSHAuthPassword)
			editSSHFile(t, swapSeal(tc.field, "route_auth"))
			h := &sshHarness{env: map[string]string{"PW": "typed"}}
			wantSSHError(t, h.run(t, append([]string{"server", "info", "-p", "tun", "-o", "json"}, tc.argv...)...),
				4, "AUTH_FAILED", "ssh-route-not-authorized")
		})
	}
	// No saved database password: libpq's chain supplies one.
	t.Run("no_db_password", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
		editSSHFile(t, func(r map[string]any) { r["password"] = "" })
		t.Setenv("PGPASSWORD", "ambient")
		r := (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json")
		if r.exit != 0 || !strings.Contains(r.stdout, `"PGPASSWORD"`) {
			t.Errorf("exit %d:\n%s%s", r.exit, r.stdout, r.stderr)
		}
	})
}

// raceAlias gives a direct profile the SSH profile's alias tun behind the
// alias check, as a save racing its final check would.
func raceAlias(t *testing.T) {
	t.Helper()
	cfg := config.Load()
	c := config.Connection{Host: "h", Port: 5432, Database: "d", User: "u"}
	cfg.AddOrUpdate(c)
	if err := cfg.SetProfile(c.GeneratedName(), "spare", config.AllowAdmin); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.ConfigDir(), "config.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(b, []byte(`"spare"`), []byte(`"tun"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCLIProfileCeilingAmbiguous(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	raceAlias(t)
	h := &sshHarness{}
	wantSSHError(t, h.run(t, "query", "run", "-p", "tun", "--sql", "DELETE FROM t", "--allow", "write", "-o", "json"),
		2, "USAGE_ERROR", "", "more than one saved profile")
	if h.dials != 0 {
		t.Errorf("%d dials", h.dials)
	}
}

func TestSSHAliasUniqueAcrossFiles(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	raceAlias(t)
	wantSSHError(t, (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json"), 2, "USAGE_ERROR", "", "more than one saved profile")
}

func TestAliasRaceAfterFinalCheckRefusedAtLookup(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		sshHome(t)
		saveSSH(t, "tun", config.SSHAuthPassword)
		raceAlias(t)
		h := &sshHarness{}
		// route_auth does not open: the ambiguity, not step 4, is reported.
		editSSHFile(t, swapSeal("route_auth", "password"))
		wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json"), 2, "USAGE_ERROR", "", "more than one saved profile")
		if h.dials != 0 {
			t.Errorf("%d dials", h.dials)
		}
	})
}

// tunConn is the saved profile tun as the loader hands it to db.ConnectSSH.
func tunConn(t *testing.T) (config.Connection, db.SSHSecrets) {
	t.Helper()
	c, err := config.Load().ProfileByName("tun")
	if err != nil {
		t.Fatal(err)
	}
	c.Password, c.SSHState, c.AuthMethod = "db-secret", config.SSHStateValid, config.AuthPassword
	return c, db.SSHSecrets{Password: func() []byte { return []byte("ssh-secret") }}
}

func TestCLISSHChannelLimit(t *testing.T) {
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
	c, secrets := tunConn(t)
	// Hold connections, a channel each, until the session has no slot left.
	for i := 0; ; i++ {
		sc, err := db.ConnectSSH(t.Context(), c, db.RoleCLI, secrets)
		if se, ok := errors.AsType[*db.SSHError](err); ok && se.Reason == db.ReasonChannelLimit {
			break
		}
		if err != nil || i > 64 {
			t.Fatalf("connection %d: %v", i, err)
		}
		t.Cleanup(sc.Close)
	}
	wantSSHError(t, (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json"), 3, "CONNECTION_FAILED", "ssh-channel-limit")
}

// failingStarts serves sessions that, once pgmo read the version, send a
// notice, then refuse the startup with a FATAL; settings instead fails the
// session's settings read.
func failingStarts(settings bool) func(net.Conn) {
	var armed atomic.Bool
	pg := &sshtest.PGFake{Database: "postgres",
		Startup: func(int) []pgproto3.BackendMessage {
			if !armed.Load() {
				return nil
			}
			m := []pgproto3.BackendMessage{sshtest.Notice("startup " + sshtest.Canary)}
			if !settings {
				m = append(m, sshtest.Fatal("53300", "too many "+sshtest.Canary))
			}
			return m
		},
		Answer: func(sql string) (sshtest.Reply, bool) {
			if strings.Contains(sql, "'server_version_num'") {
				armed.Store(true)
			} else if settings && armed.Load() && strings.Contains(sql, "current_setting('search_path')") {
				return sshtest.Reply{Err: sshtest.Error("XX000", sshtest.Canary)}, true
			}
			return sshtest.Reply{}, false
		}}
	return pg.Serve
}

func TestSSHDedicatedSessionStartFailsCLI(t *testing.T) {
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = failingStarts(false) })
	r := (&sshHarness{}).run(t, "query", "run", "-p", "tun", "--sql", "SELECT 1", "-o", "json")
	if e := firstError(t, envelope(t, r.stdout)); r.exit == 0 || e["attemptId"] == nil {
		t.Errorf("exit %d, %v", r.exit, e)
	}
	noCanary(t, r.stdout, r.stderr)
}

// failedStart checks r's --verbose trace holds the reported attempt's fail
// line, and nothing shows the server's text.
func failedStart(t *testing.T, r runResult) {
	t.Helper()
	wantFailLine(t, r, r.exit, firstError(t, envelope(t, r.stdout))["code"].(string), "")
	noCanary(t, r.stdout, r.stderr)
}

func TestDedicatedSessionStartFails(t *testing.T) {
	t.Run("query", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = failingStarts(false) })
		failedStart(t, (&sshHarness{}).run(t, "query", "run", "-p", "tun", "--sql", "SELECT 1", "-o", "json", "--verbose"))
	})
	t.Run("maint", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) {
			tn.serve, tn.allow = failingStarts(false), config.AllowDDL
		})
		// D161: no session-start fail line; the server's text stays out.
		r := (&sshHarness{}).run(t, "maint", "vacuum", "-p", "tun", "--all", "--allow", "ddl", "-o", "json")
		if r.exit == 0 {
			t.Error("the failed start succeeded")
		}
		noCanary(t, r.stdout, r.stderr)
	})
}

// recoveryFake serves sessions answering pg_is_in_recovery() with inRecovery,
// counting the reads.
func recoveryFake(inRecovery string, reads *atomic.Int32) func(net.Conn) {
	pg := &sshtest.PGFake{Database: "postgres", Answer: func(sql string) (sshtest.Reply, bool) {
		if !strings.Contains(sql, "pg_is_in_recovery") {
			return sshtest.Reply{}, false
		}
		reads.Add(1)
		return sshtest.Reply{Columns: []sshtest.Column{{Name: "pg_is_in_recovery", OID: 16}}, Rows: [][]any{{inRecovery}}}, true
	}}
	return pg.Serve
}

// TestSSHReadOnlyPinnedTranslation: a read-only command's
// target_session_attrs comes from the pinned settings, translated to the
// primary or standby check, the service file not read again.
func TestSSHReadOnlyPinnedTranslation(t *testing.T) {
	for _, tc := range []struct {
		name, entry, env, inRecovery string
	}{
		{"service_read_write", "target_session_attrs=read-write\n", "", "f"},
		{"service_read_only", "target_session_attrs=read-only\n", "read-write", "t"},
		{"env_read_write", "", "read-write", "f"},
		// Translated to primary, a server in recovery would be refused.
		{"other_kept", "target_session_attrs=prefer-standby\n", "read-write", "t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = recoveryFake(tc.inRecovery, &reads) })
			file := pgService(t, tc.entry)
			if tc.env != "" {
				t.Setenv("PGTARGETSESSIONATTRS", tc.env)
			}
			var stdout, stderr bytes.Buffer
			exit := run(context.Background(), newCommandTree((&sshHarness{}).deps()), []string{"query", "run", "-p", "tun", "--sql", "SELECT 1", "-o", "json"},
				Env{Stdout: &stdout, Stderr: garbleOnWarn{&stderr, file}, Getenv: os.Getenv, LookupEnv: os.LookupEnv})
			if exit != 0 || reads.Load() == 0 {
				t.Errorf("exit %d, %d recovery reads\n%s%s", exit, reads.Load(), stdout.String(), stderr.String())
			}
		})
	}
}

// TestCLIServiceStubsRemovedAtExit: Main leaves no stub of its own, and its
// first stub sweeps a dead instance's.
func TestCLIServiceStubsRemovedAtExit(t *testing.T) {
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
	pgService(t, "")
	dead := filepath.Join(config.ConfigDir(), "pgservice-stub-0123456789abcdef-0123456789abcdef.conf")
	if err := os.WriteFile(dead, []byte("[svc]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if exit := Main(context.Background(), []string{"profile", "test", "tun", "-o", "json"},
		Env{Stdout: &stdout, Stderr: &stderr, Getenv: os.Getenv, LookupEnv: os.LookupEnv}); exit != 0 {
		t.Fatalf("exit %d\n%s%s", exit, stdout.String(), stderr.String())
	}
	if left, _ := filepath.Glob(filepath.Join(config.ConfigDir(), "pgservice-stub-*")); len(left) != 0 {
		t.Errorf("stubs left: %q", left)
	}
}

// TestSSHServiceStubFailure: a stub that cannot be created fails the
// connect before any dial, CONNECTION_FAILED with its reason and no
// attempt id.
func TestSSHServiceStubFailure(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		srv := &sshtest.Server{User: "ops", Password: "ssh-secret"}
		cliTunnel(t, srv)
		pgService(t, "search_path=s1\n")
		h := &sshHarness{}
		if r := h.run(t, "profile", "test", "tun", "-o", "json"); r.exit != 0 {
			t.Fatalf("exit %d\n%s%s", r.exit, r.stdout, r.stderr)
		}
		// The instance's next stub of svc is taken: its exclusive creation fails.
		locks, _ := filepath.Glob(filepath.Join(config.ConfigDir(), "pgservice-stub-*.lock"))
		if len(locks) != 1 {
			t.Fatalf("stub locks %q", locks)
		}
		sum := sha256.Sum256([]byte("svc"))
		stub := strings.TrimSuffix(locks[0], ".lock") + "-" + hex.EncodeToString(sum[:8]) + ".conf"
		// The run's own stub goes with its pool's release, which may follow it.
		for i := 0; i < 100; i++ {
			if _, err := os.Stat(stub); err != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := os.WriteFile(stub, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		dials := srv.Counts().PGDials
		r := h.run(t, "profile", "test", "tun", "-o", "json")
		wantSSHError(t, r, 3, "CONNECTION_FAILED", "ssh-service-stub")
		if e := firstError(t, envelope(t, r.stdout)); e["attemptId"] != nil {
			t.Errorf("attemptId %v", e["attemptId"])
		}
		if srv.Counts().PGDials != dials {
			t.Error("dialed past the stub failure")
		}
	})
}

// TestAmbientPGServiceFillsUnsetOnly: the service's sslrootcert=system
// conflicts with the profile's prefer, refused before authentication; at
// verify-full it is accepted, and the dial proceeds.
func TestAmbientPGServiceFillsUnsetOnly(t *testing.T) {
	t.Run("system_rootcert_cli", func(t *testing.T) {
		srv := &sshtest.Server{User: "ops", Password: "ssh-secret"}
		cliTunnel(t, srv)
		pgService(t, "sslrootcert=system\n")
		r := (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json")
		wantSSHError(t, r, 2, "USAGE_ERROR", "ssh-tls-conflict")
		if h, _ := firstError(t, envelope(t, r.stdout))["hint"].(string); !strings.Contains(h, "PGSERVICE") || !strings.Contains(h, "prefer") {
			t.Errorf("hint %q names no source and mode", h)
		}
		if strings.Contains(r.stderr, "below verify-full") || srv.Counts().AuthRequested {
			t.Errorf("past the conflict:\n%s", r.stderr)
		}
	})
	// The fixture CA as the system roots, in a child process: x509's
	// fallback roots can be set once, and only take over under GODEBUG.
	t.Run("system_rootcert_cli_ok", func(t *testing.T) {
		if os.Getenv("PGMS_TEST_FALLBACK_ROOTS") == "" {
			c := exec.Command(os.Args[0], "-test.run=^TestAmbientPGServiceFillsUnsetOnly$/^system_rootcert_cli_ok$", "-test.v")
			c.Env = append(os.Environ(), "PGMS_TEST_FALLBACK_ROOTS=1", "GODEBUG=x509usefallbackroots=1")
			if out, err := c.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: TestAmbientPGServiceFillsUnsetOnly/system_rootcert_cli_ok") {
				t.Fatalf("child: %v\n%s", err, out)
			}
			return
		}
		cfg, ca, err := sshtest.SelfSignedTLS()
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(ca)
		x509.SetFallbackRoots(roots)
		stub := &sshtest.PGStub{TLS: cfg}
		t.Cleanup(stub.Close)
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = stub.Serve })
		pgService(t, "sslrootcert=system\n")
		r := (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json", "--sslmode", "verify-full")
		if r.exit != 0 || strings.Contains(r.stderr, "below verify-full") || stub.TLSSessions() == 0 {
			t.Errorf("exit %d, %d TLS sessions:\n%s%s", r.exit, stub.TLSSessions(), r.stdout, r.stderr)
		}
	})
}

func TestNoCredentialSealOpenedAtEntryPoints(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		sshHome(t)
		saveSSH(t, "tun", config.SSHAuthPassword)
		cfg := config.Load()
		cfg.AddOrUpdate(config.Connection{Host: "h", Port: 5432, Database: "d", User: "u", Password: "direct-secret", RememberPassword: true})
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
		h := &sshHarness{}
		// No seal opens for show, so none of the broken ones fails it.
		editSSHFile(t, func(r map[string]any) {
			r["route_auth"], r["password"], r["ssh_secret"] = r["password"], r["route_auth"], r["route_auth"]
		})
		if r := h.run(t, "profile", "show", "tun"); r.exit != 0 {
			t.Errorf("exit %d\n%s", r.exit, r.stderr)
		}
		// No direct seal on the SSH route, whatever step ends it.
		wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "require"), 4, "AUTH_FAILED", "ssh-route-not-authorized")
		if h.loads != 0 {
			t.Errorf("%d direct loads", h.loads)
		}
	})
}

func TestKeyLinkCrashRecovery(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
		key := filepath.Join(config.ConfigDir(), "pgms.key")
		want, err := os.ReadFile(key)
		if err != nil {
			t.Fatal(err)
		}
		// A publication's crash between its link and the temp's removal.
		tmp := key + ".tmp1234567"
		if err := os.Rename(key, tmp); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(tmp, key); err != nil {
			t.Fatal(err)
		}
		if r := (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json"); r.exit != 0 {
			t.Fatalf("exit %d\n%s%s", r.exit, r.stdout, r.stderr)
		}
		if got, err := os.ReadFile(key); err != nil || !bytes.Equal(got, want) {
			t.Errorf("key changed: %v", err)
		}
		if _, err := os.Lstat(tmp); !os.IsNotExist(err) {
			t.Errorf("temp kept: %v", err)
		}
	})
}

func TestReauthorizeThenCLIAliasLookup(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
		cfg := config.Load()
		p, err := cfg.ProfileByName("tun")
		if err != nil {
			t.Fatal(err)
		}
		snap, ok := cfg.SSHSnapshot(p.RecordID)
		if !ok {
			t.Fatal("no snapshot")
		}
		j, err := cfg.BeginReauthorize(snap, p, config.NewSecret(config.SecretDBPassword, []byte("db-secret"), true),
			config.NewSecret(config.SecretSSHPassword, []byte("ssh-secret"), true), nil)
		if err != nil {
			t.Fatal(err)
		}
		j.Run()
		if _, err := cfg.EndReauthorize(j); err != nil {
			t.Fatal(err)
		}
		if r := (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json"); r.exit != 0 {
			t.Errorf("exit %d\n%s%s", r.exit, r.stdout, r.stderr)
		}
	})
}

func TestReconnectReacquiresRoute(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
		h := &sshHarness{}
		if r := h.run(t, "profile", "test", "tun", "-o", "json"); r.exit != 0 {
			t.Fatalf("exit %d\n%s%s", r.exit, r.stdout, r.stderr)
		}
		// The next invocation authorizes the route afresh.
		editSSHFile(t, swapSeal("route_auth", "password"))
		wantSSHError(t, h.run(t, "profile", "test", "tun", "-o", "json"), 4, "AUTH_FAILED", "ssh-route-not-authorized")
	})
}

// profile show and profile list report an SSH profile from its metadata,
// each password as whether its seal is saved.
func TestCLISSHProfileFields(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	h := &sshHarness{}
	want := map[string]any{"name": "tun", "kind": "profile", "host": "db.internal", "port": "5432", "database": "app", "user": "alice",
		"sslmode": "verify-full", "sshHost": "127.0.0.1", "sshPort": "1", "sshUser": "ops", "sshAuth": "password",
		"password": "saved", "sshSecret": "saved"}
	check := func(row string) {
		t.Helper()
		data := envelope(t, h.run(t, "profile", "show", "tun", "-o", "json").stdout)["data"].(map[string]any)
		for k, v := range want {
			if data[k] != v {
				t.Errorf("show %s = %v, want %v", k, data[k], v)
			}
		}
		if rows := setRows(t, envelope(t, h.run(t, "profile", "list", "-o", "json").stdout)); len(rows) != 1 || rows[0] != row {
			t.Errorf("list %q, want %q", rows, row)
		}
	}
	check("[tun profile db.internal 5432 app alice <nil> read saved]")
	editSSHFile(t, func(r map[string]any) { r["ssh_secret"], r["remember_ssh_secret"] = "", false })
	want["sshSecret"] = "none"
	check("[tun profile db.internal 5432 app alice <nil> read saved]")
	editSSHFile(t, func(r map[string]any) { r["password"] = "" })
	want["password"] = "none"
	check("[tun profile db.internal 5432 app alice <nil> read none]")
}

// TestAgentContextListsSSHProfiles: the profiles set holds the SSH profiles
// from their metadata beside the direct ones, by name.
func TestAgentContextListsSSHProfiles(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	d := newContextFake().deps(t, newQueryHarness(t))
	r := runTree(t, context.Background(), newCommandTree(d), "agent", "context", "--server", "db9", "-o", "json")
	if rows := contextSet(t, envelope(t, r.stdout), "profiles"); len(rows) != 2 || rows[0][0] != "dev" || rows[1][0] != "tun" {
		t.Errorf("profiles %v", rows)
	}

	// An unloadable SSH file: profile list's warning.
	corruptSSHFile(t)
	r = runTree(t, context.Background(), newCommandTree(d), "agent", "context", "--server", "db9", "-o", "json")
	if w := warnings(envelope(t, r.stdout)); r.exit != 0 || len(w) != 1 || !strings.Contains(w[0], "The SSH profiles could not be read") {
		t.Errorf("exit %d, warnings %q:\n%s", r.exit, w, r.stdout)
	}
}

// toolCommands are the client-tool commands an SSH profile refuses.
var toolCommands = [][]string{
	{"maint", "backup", "app", "--to", "app.dump", "--allow", "admin"},
	{"maint", "backup-globals", "--to", "g.sql", "--no-role-passwords", "--allow", "admin"},
	{"maint", "restore", "app", "--from", "app.dump", "--allow", "admin"},
}

func TestSSHToolRefusalEntryPoints(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		sshHome(t)
		saveSSH(t, "tun", config.SSHAuthPassword)
		for _, argv := range toolCommands {
			h := &sshHarness{}
			wantSSHError(t, h.run(t, append(argv, "-p", "tun", "-o", "json")...), 2, "USAGE_ERROR", "ssh-unsupported", argv[1])
			if h.tools != 0 || h.dials != 0 {
				t.Errorf("%s: %d tool calls, %d dials", argv[1], h.tools, h.dials)
			}
		}
	})
}

func TestSSHSecretCanary(t *testing.T) {
	t.Run("tool", func(t *testing.T) {
		sshHome(t)
		saveSSH(t, "tun", config.SSHAuthPassword)
		for _, argv := range toolCommands {
			h := &sshHarness{}
			r := h.run(t, append(argv, "-p", "tun", "-o", "json", "--verbose")...)
			wantSSHError(t, r, 2, "USAGE_ERROR", "ssh-unsupported")
			if h.tools != 0 {
				t.Errorf("%s: %d DumpTools calls", argv[1], h.tools)
			}
			for _, s := range []string{"ssh-secret", "db-secret"} {
				if containsAny(r, s) {
					t.Errorf("%s: %s in the output", argv[1], s)
				}
			}
		}
	})
	// Over a refused bastion, then a working tunnel.
	t.Run("output", func(t *testing.T) {
		sshHome(t)
		saveSSH(t, "tun", config.SSHAuthPassword)
		canaries := func(want int, argv ...string) {
			for _, format := range []string{"json", "text", "csv"} {
				r := (&sshHarness{}).run(t, append(argv, "-o", format, "--verbose")...)
				if (r.exit == 0) != (want == 0) {
					t.Errorf("%s: exit %d\n%s%s", format, r.exit, r.stdout, r.stderr)
				}
				for _, s := range []string{"ssh-secret", "db-secret"} {
					if containsAny(r, s) {
						t.Errorf("%s: %s in the output", format, s)
					}
				}
			}
		}
		canaries(3, "server", "info", "-p", "tun")
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
		canaries(0, "profile", "test", "tun")
	})
}

func containsAny(r runResult, s string) bool {
	return strings.Contains(r.stdout, s) || strings.Contains(r.stderr, s)
}

func TestWindowsAgentRefused(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("the agent is refused on Windows only")
		}
		sshHome(t)
		saveSSH(t, "ag", config.SSHAuthAgent)
		h := &sshHarness{}
		wantSSHError(t, h.run(t, "server", "info", "-p", "ag", "-o", "json"), 2, "USAGE_ERROR", "ssh-unsupported", "agent")
		// Step 1 before step 5, with a parse error held.
		wantSSHError(t, h.run(t, "server", "info", "-p", "ag", "-o", "json", "--sslmode", "bogus"), 2, "USAGE_ERROR", "ssh-unsupported", "agent")
		for _, argv := range [][]string{{"profile", "test", "ag", "-o", "json"}, {"profile", "test", "ag", "-o", "json", "--sslmode", "bogus"}} {
			wantSSHError(t, h.run(t, argv...), 2, "USAGE_ERROR", "ssh-unsupported", "agent")
		}
		if h.dials != 0 {
			t.Errorf("%d dials", h.dials)
		}
	})
}
