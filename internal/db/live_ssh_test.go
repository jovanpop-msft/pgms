//go:build livedb

package db

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
)

// The SSH live lane (quickstart §6): -livedb names the cluster, the flags
// below the bastion in front of it. No flag carries a secret: the key file
// must be unencrypted, and the DB password comes from -livedb's own
// resolution (service file, password file) and stays in memory.
var (
	livessh      = flag.String("livessh", "", "bastion as user@host[:port] (the SSH live tests)")
	livesshkey   = flag.String("livesshkey", "", "unencrypted private key file for -livessh")
	livesshfp    = flag.String("livesshfp", "", "the bastion's SHA256: host key fingerprint, verified out of band")
	livesshdb    = flag.String("livesshdb", "", "the database host[:port] as the bastion resolves it (default: -livedb's endpoint)")
	livesslroot  = flag.String("livesslroot", "", "CA file the database certificate chains to (verify-full legs)")
	livewrong    = flag.String("livewrongname", "", "a name reaching the database through the bastion that its certificate does not carry")
	liveoldbuild = flag.String("liveprefeature", "", "path of a retained pre-feature pgms build (SC-009)")
)

// liveSSHConnection is -livedb reached through -livessh, as the Connect
// dialog would save it, in an isolated config directory whose pgMS trust
// store pins the bastion only when its key matches -livesshfp.
func liveSSHConnection(t *testing.T) config.Connection {
	t.Helper()
	c := liveConnection(t)
	if *livessh == "" || *livesshkey == "" {
		t.Skip("no -livessh/-livesshkey")
	}
	sshUser, sshAddr, ok := strings.Cut(*livessh, "@")
	if !ok || sshUser == "" {
		t.Fatalf("-livessh %q is not user@host[:port]", *livessh)
	}
	sshHost, sshPort := liveHostPort(t, sshAddr, 22)
	key, err := filepath.Abs(*livesshkey)
	if err != nil {
		t.Fatal(err)
	}

	// Resolve the database's user, name and password the direct way before
	// the config directory moves: a service and the password file are found
	// through the real home.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	direct, err := Connect(ctx, c, RoleExplorer)
	if err != nil {
		t.Fatal(err)
	}
	host, port := direct.Endpoint()
	cc := direct.Server.Pool().Config().ConnConfig
	user, database, password := cc.User, cc.Database, cc.Password
	direct.Close()
	if *livesshdb != "" {
		host, port = liveHostPort(t, *livesshdb, port)
	}

	home := t.TempDir()
	for _, env := range []string{"XDG_CONFIG_HOME", "HOME", "APPDATA", "USERPROFILE"} {
		t.Setenv(env, home)
	}
	conn := config.Connection{Name: "live-ssh", AuthMethod: config.AuthPassword,
		Host: host, Port: port, Database: database, User: user, Password: password, SSLMode: pgmo.SSLModeDisable,
		SSH:      &config.SSHSettings{Host: sshHost, Port: sshPort, User: sshUser, Auth: config.SSHAuthKey, KeyFile: key},
		RecordID: "live-ssh", SSHState: config.SSHStateValid}
	trustLiveBastion(t, conn)
	return conn
}

// trustLiveBastion pins conn's bastion in the isolated store, refusing a key
// whose fingerprint is not -livesshfp: the out-of-band check the TOFU
// prompt asks the user for.
func trustLiveBastion(t *testing.T, conn config.Connection) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sc, err := Connect(ctx, conn, RoleExplorer)
	if err == nil {
		sc.Close()
		return
	}
	se, ok := errors.AsType[*SSHError](err)
	if !ok {
		t.Fatal(err)
	}
	offer, ok := se.UnknownHostKey()
	if !ok {
		t.Fatal(err)
	}
	if *livesshfp == "" || offer.Fingerprint != *livesshfp {
		t.Skipf("the bastion offers %s %s; pass it as -livesshfp once verified out of band", offer.Type, offer.Fingerprint)
	}
	if err := TrustHostKey(ctx, conn.SSH.Host, conn.SSH.Port, offer); err != nil {
		t.Fatal(err)
	}
}

// liveHostPort splits host[:port], def when the port is absent.
func liveHostPort(t *testing.T, s string, def int) (string, int) {
	t.Helper()
	h, p, err := net.SplitHostPort(s)
	if err != nil {
		return strings.Trim(s, "[]"), def
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return h, n
}

// withVerifyFull is c checked with verify-full against -livesslroot.
func withVerifyFull(t *testing.T, c config.Connection) config.Connection {
	t.Helper()
	if *livesslroot == "" {
		t.Skip("no -livesslroot")
	}
	root, err := filepath.Abs(*livesslroot)
	if err != nil {
		t.Fatal(err)
	}
	c.SSLMode, c.SSLRootCert = pgmo.SSLModeVerifyFull, root
	return c
}

// TestSSHCancelLive (SC-007, FR-054): a statement cancelled over the
// tunnel ends with 57014, and the same backend answers the next query —
// over plaintext and over verify-full.
func TestSSHCancelLive(t *testing.T) {
	base := liveSSHConnection(t)
	for _, leg := range []struct {
		name string
		conn func(*testing.T) config.Connection
	}{
		{"plaintext", func(*testing.T) config.Connection { return base }},
		{"verify_full", func(t *testing.T) config.Connection { return withVerifyFull(t, base) }},
	} {
		t.Run(leg.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			sc, err := Connect(ctx, leg.conn(t), RoleQuery)
			if err != nil {
				t.Fatal(err)
			}
			defer sc.Close()
			c, err := sc.Server.Pool().Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Release()
			var pid int
			if err := c.QueryRow(ctx, "SELECT pg_catalog.pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := c.Exec(ctx, "SELECT pg_catalog.pg_sleep(60)")
				done <- err
			}()
			for active := false; !active; {
				if ctx.Err() != nil {
					t.Fatal("the statement never became active")
				}
				var state string
				err := sc.Server.Pool().QueryRow(ctx,
					"SELECT COALESCE(state, '') FROM pg_catalog.pg_stat_activity WHERE pid = $1", pid).Scan(&state)
				if err != nil {
					t.Fatal(err)
				}
				active = state == "active"
				time.Sleep(50 * time.Millisecond)
			}
			if err := c.Conn().PgConn().CancelRequest(ctx); err != nil {
				t.Fatal(err)
			}
			err = <-done
			if pe, ok := errors.AsType[*pgconn.PgError](err); !ok || pe.Code != "57014" {
				t.Fatalf("the cancelled statement: %v, want 57014", err)
			}
			var again int
			if err := c.QueryRow(ctx, "SELECT pg_catalog.pg_backend_pid()").Scan(&again); err != nil {
				t.Fatal(err)
			}
			if again != pid {
				t.Errorf("pg_backend_pid() %d after the cancel, want %d", again, pid)
			}
		})
	}
}

// TestSSHVerifyFullRejectsWrongName (FR-014): verify-full checks the
// database host name, not the bastion's: the configured name connects, a
// name the certificate does not carry fails with pg-cert-name.
func TestSSHVerifyFullRejectsWrongName(t *testing.T) {
	c := withVerifyFull(t, liveSSHConnection(t))
	if *livewrong == "" {
		t.Skip("no -livewrongname")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sc, err := Connect(ctx, c, RoleExplorer)
	if err != nil {
		t.Fatalf("the certificate's own name: %v", err)
	}
	sc.Close()

	c.Host, _ = liveHostPort(t, *livewrong, c.Port)
	sc, err = Connect(ctx, c, RoleExplorer)
	if err == nil {
		sc.Close()
		t.Fatalf("%s accepted under verify-full", c.Host)
	}
	if se, ok := errors.AsType[*SSHError](err); !ok || se.Reason != ReasonPGCertName {
		t.Errorf("%s: %v, want %s", c.Host, err, ReasonPGCertName)
	}
}

// TestActivityMonitorOverSSH (FR-063): over the tunnel the server reports
// the bastion side as the client, the session carries the role's
// application_name, and "via" stays in pgMS's own labels.
func TestActivityMonitorOverSSH(t *testing.T) {
	c := liveSSHConnection(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sc, err := Connect(ctx, c, RoleActivityMonitor)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	var peer string
	if err := sc.Server.Pool().QueryRow(ctx,
		"SELECT COALESCE(pg_catalog.host(pg_catalog.inet_client_addr()), '')").Scan(&peer); err != nil {
		t.Fatal(err)
	}
	sessions, err := sc.Server.Sessions(ctx, pgmo.ClientSessions)
	if err != nil {
		t.Fatal(err)
	}
	var mine []*pgmo.Session
	for _, s := range sessions {
		if s.ApplicationName == RoleActivityMonitor.ApplicationName() {
			mine = append(mine, s)
		}
		if strings.Contains(s.ApplicationName, " via ") {
			t.Errorf("session %d application_name %q names the route", s.PID, s.ApplicationName)
		}
	}
	if len(mine) == 0 {
		t.Fatalf("no session with application_name %q", RoleActivityMonitor.ApplicationName())
	}
	for _, s := range mine {
		if s.ClientAddr != peer {
			t.Errorf("session %d client %q, want the server-reported peer %q", s.PID, s.ClientAddr, peer)
		}
	}
	if name := c.GeneratedName(); !strings.Contains(name, " via "+c.SSH.User+"@") {
		t.Errorf("label %q does not name the route", name)
	}
}

// TestPreFeatureBinaryIgnoresSSHFile (SC-009): a retained pre-feature build
// run against a configuration directory holding an SSH profile lists only
// the direct profile, refuses the SSH profile's name without dialling its
// bastion or database, and leaves ssh_connections.json as it was. The
// pre-feature TUI's Save stays in the built-binary checklist (quickstart §6).
func TestPreFeatureBinaryIgnoresSSHFile(t *testing.T) {
	if *liveoldbuild == "" {
		t.Skip("no -liveprefeature")
	}
	old, err := filepath.Abs(*liveoldbuild)
	if err != nil {
		t.Fatal(err)
	}
	bastion, bastionDials := countingListener(t)
	database, databaseDials := countingListener(t)

	home := t.TempDir()
	env := []string{"XDG_CONFIG_HOME", "HOME", "APPDATA", "USERPROFILE"}
	for _, e := range env {
		t.Setenv(e, home)
	}
	cfg := config.Load()
	dbHost, dbPort := splitAddr(t, database)
	cfg.AddOrUpdate(config.Connection{Host: dbHost, Port: dbPort, Database: "postgres", User: "direct-user"})
	sshHost, sshPort := splitAddr(t, bastion)
	_, err = cfg.AddSSH(config.Connection{Profile: "viabastion", MaxAllow: config.AllowRead, AuthMethod: config.AuthPassword,
		Host: dbHost, Port: dbPort, Database: "postgres", User: "tunnel-user", SSLMode: pgmo.SSLModeVerifyFull,
		SSH: &config.SSHSettings{Host: sshHost, Port: sshPort, User: "jump", Auth: config.SSHAuthPassword}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	sshFile := filepath.Join(dir, "pgms", "ssh_connections.json")
	before, err := os.ReadFile(sshFile)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(sshFile)
	if err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) (string, error) {
		cmd := exec.Command(old, args...)
		cmd.Env = os.Environ()
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return out.String(), err
	}
	out, err := run("profile", "list", "--all", "-o", "json")
	if err != nil {
		t.Fatalf("profile list: %v\n%s", err, out)
	}
	if !strings.Contains(out, "direct-user") || strings.Contains(out, "viabastion") || strings.Contains(out, "tunnel-user") {
		t.Errorf("profile list --all:\n%s", out)
	}
	if out, err := run("server", "info", "-p", "viabastion", "-o", "json"); err == nil {
		t.Errorf("server info -p viabastion succeeded:\n%s", out)
	}
	if n, m := bastionDials.Load(), databaseDials.Load(); n != 0 || m != 0 {
		t.Errorf("%d bastion and %d database dials", n, m)
	}
	after, err := os.ReadFile(sshFile)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(sshFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) || !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Error("the pre-feature build changed ssh_connections.json")
	}
}

// countingListener is a loopback address counting the connections made to
// it; each is closed at once.
func countingListener(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var n atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			c.Close()
		}
	}()
	return ln.Addr().String(), &n
}
