package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/radix29/pgms/internal/cli/connect"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db/sshtest"
)

// tunnel is cliTunnel's fixture; its options set the first six fields.
type tunnel struct {
	serve   func(net.Conn)                            // the database behind the bastion; a PGFake when nil
	front   func(t *testing.T, sshAddr string) string // the bastion address the profile dials; srv's when nil
	conn    func(*config.Connection)                  // edits the profile before it is saved
	alias   string                                    // the profile's name; "tun" when empty
	allow   config.AllowClass                         // its ceiling; read when empty
	secret  *config.SecretHolder                      // its saved SSH secret; the password "ssh-secret" when nil
	sshAddr string                                    // the address the profile dials, pinned
	store   string                                    // the pgMS known_hosts
}

// cliTunnel saves the SSH profile "tun" (password auth, "ssh-secret",
// sslmode prefer) whose bastion is srv, pinned, forwarding its database to
// a PGFake.
func cliTunnel(t *testing.T, srv *sshtest.Server, opts ...func(*tunnel)) *tunnel {
	t.Helper()
	tn := &tunnel{serve: (&sshtest.PGFake{Database: "postgres"}).Serve}
	for _, o := range opts {
		o(tn)
	}
	sshHome(t)
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go tn.serve(c)
		}
	}()
	stubAddr := l.Addr().String()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	srv.HostKeys, srv.Targets = []ssh.Signer{hostKey}, map[string]string{stubAddr: stubAddr}
	sshAddr, err := srv.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	if tn.front != nil {
		sshAddr = tn.front(t, sshAddr)
	}
	tn.sshAddr = sshAddr
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "pgms"), 0o700); err != nil {
		t.Fatal(err)
	}
	pin := knownhosts.Line([]string{knownhosts.Normalize(sshAddr)}, hostKey.PublicKey()) + "\n"
	tn.store = filepath.Join(dir, "pgms", "known_hosts")
	if err := os.WriteFile(tn.store, []byte(pin), 0o600); err != nil {
		t.Fatal(err)
	}

	dbHost, dbPort := hostPort(t, stubAddr)
	sshHost, sshPort := hostPort(t, sshAddr)
	conn := config.Connection{Host: dbHost, Port: dbPort, Database: "postgres", User: "pg", SSLMode: "prefer",
		SSH: &config.SSHSettings{Host: sshHost, Port: sshPort, User: "ops", Auth: config.SSHAuthPassword}}
	if tn.conn != nil {
		tn.conn(&conn)
	}
	if tn.secret == nil {
		tn.secret = config.NewSecret(config.SecretSSHPassword, []byte("ssh-secret"), true)
	}
	cfg := config.Load()
	c, err := cfg.AddSSH(conn, config.NewSecret(config.SecretDBPassword, []byte("db-secret"), true), tn.secret)
	if err != nil {
		t.Fatalf("AddSSH: %v", err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	cfg = config.Load()
	if tn.alias == "" {
		tn.alias = "tun"
	}
	if tn.allow == "" {
		tn.allow = config.AllowRead
	}
	if err := cfg.SetProfile(c.Name, tn.alias, tn.allow); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	return tn
}

func hostPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return h, n
}

func TestCLISSHTunnelProfileTest(t *testing.T) {
	srv := &sshtest.Server{User: "ops", Password: "ssh-secret"}
	cliTunnel(t, srv)
	h := &sshHarness{}
	r := h.run(t, "profile", "test", "tun", "-o", "json")
	if c := srv.Counts(); r.exit != 0 || h.dials != 0 || c.PGDials == 0 {
		t.Fatalf("exit %d, %d direct dials, counts %+v\n%s%s", r.exit, h.dials, c, r.stdout, r.stderr)
	}
	if r := h.run(t, "query", "run", "-p", "tun", "--sql", "SELECT 1", "-o", "json"); r.exit != 0 {
		t.Fatalf("query: exit %d\n%s%s", r.exit, r.stdout, r.stderr)
	}
	// prefer is below verify-full: one stderr warning.
	if !strings.Contains(r.stderr, "below verify-full") {
		t.Errorf("no TLS warning:\n%s", r.stderr)
	}
}

// An unnamed profile is reported by its display, a non-default port
// included.
func TestCLIUnnamedSSHProfileTestDisplay(t *testing.T) {
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
	cfg := config.Load()
	p, err := cfg.ProfileByName("tun")
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetProfile(p.Name, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	display := fmt.Sprintf("127.0.0.1:%d via [127.0.0.1]:%d", p.Port, p.SSH.Port)
	r := (&sshHarness{}).run(t, "profile", "test", p.GeneratedName(), "-o", "json")
	if data, _ := envelope(t, r.stdout)["data"].(map[string]any); r.exit != 0 || data["profile"] != display {
		t.Errorf("exit %d, want profile %q:\n%s", r.exit, display, r.stdout)
	}
}

func TestKeyboardInteractiveRefusalIsTerminal(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		srv := &sshtest.Server{User: "ops", KeyboardInteractive: func(ask ssh.KeyboardInteractiveChallenge) error {
			_, err := ask("", "", []string{"Code: "}, []bool{true})
			return err
		}}
		cliTunnel(t, srv)
		h := &sshHarness{}
		r := h.run(t, "profile", "test", "tun", "-o", "json")
		wantSSHError(t, r, 4, "AUTH_FAILED", "ssh-auth-unsupported")
		if c := srv.Counts(); h.dials != 0 || c.PGDials != 0 {
			t.Fatalf("%d direct dials, counts %+v", h.dials, c)
		}
	})
}

// TestCLISSHAuth: the SSH credential failures, and the key and its
// passphrase, the database and an explicit password over a working tunnel.
func TestCLISSHAuth(t *testing.T) {
	t.Run("auth_failed", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "other"})
		wantSSHError(t, (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json"), 4, "AUTH_FAILED", "ssh-auth-failed")
	})
	t.Run("secret_missing", func(t *testing.T) {
		srv := &sshtest.Server{User: "ops", Password: "ssh-secret"}
		cliTunnel(t, srv)
		editSSHFile(t, func(r map[string]any) { r["ssh_secret"], r["remember_ssh_secret"] = "", false })
		wantSSHError(t, (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json"), 4, "AUTH_FAILED", "ssh-secret-missing", "never prompts")
		if srv.Counts().AuthRequested {
			t.Error("reached the bastion")
		}
	})
	t.Run("saved_database_password", func(t *testing.T) {
		pg := &sshtest.PGFake{Database: "postgres", Password: "db-secret"}
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = pg.Serve })
		if r := (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json"); r.exit != 0 || !strings.Contains(r.stdout, `"profile"`) {
			t.Errorf("exit %d:\n%s%s", r.exit, r.stdout, r.stderr)
		}
	})
	t.Run("database_password_env", func(t *testing.T) {
		var startups []map[string]string
		var mu sync.Mutex
		pg := &sshtest.PGFake{Database: "postgres", Password: "typed", Startups: func(m map[string]string) {
			mu.Lock()
			defer mu.Unlock()
			startups = append(startups, m)
		}}
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = pg.Serve })
		h := &sshHarness{env: map[string]string{"PW": "typed"}}
		r := h.run(t, "profile", "test", "tun", "-o", "json", "--database", "other", "--password-env", "PW")
		mu.Lock()
		defer mu.Unlock()
		if r.exit != 0 || !strings.Contains(r.stdout, `"env:PW"`) || len(startups) == 0 || startups[0]["database"] != "other" {
			t.Errorf("exit %d, startups %v:\n%s%s", r.exit, startups, r.stdout, r.stderr)
		}
	})
	for _, tc := range []struct{ name, passphrase string }{{"key", ""}, {"key_passphrase", "key-secret"}} {
		t.Run(tc.name, func(t *testing.T) {
			pub, priv, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			block, err := ssh.MarshalPrivateKey(priv, "")
			if tc.passphrase != "" {
				block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(tc.passphrase))
			}
			if err != nil {
				t.Fatal(err)
			}
			keyFile := filepath.Join(t.TempDir(), "id_ed25519")
			if err := os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
				t.Fatal(err)
			}
			sshPub, err := ssh.NewPublicKey(pub)
			if err != nil {
				t.Fatal(err)
			}
			srv := &sshtest.Server{User: "ops", AuthorizedKeys: []ssh.PublicKey{sshPub}}
			cliTunnel(t, srv, func(tn *tunnel) {
				tn.conn = func(c *config.Connection) { c.SSH.Auth, c.SSH.KeyFile = config.SSHAuthKey, keyFile }
				tn.secret = config.NewSecret(config.SecretSSHPassphrase, []byte(tc.passphrase), tc.passphrase != "")
			})
			if tc.passphrase == "" {
				editSSHFile(t, func(r map[string]any) { r["ssh_secret"], r["remember_ssh_secret"] = "", false })
			}
			if r := (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json"); r.exit != 0 || srv.Counts().PGDials == 0 {
				t.Errorf("exit %d:\n%s%s", r.exit, r.stdout, r.stderr)
			}
		})
	}
}

// An explicit cancellation keeps today's classification, with no reason.
func TestCLISSHExplicitCancel(t *testing.T) {
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret", Faults: sshtest.Faults{Stall: sshtest.StallAuth}})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	r := (&sshHarness{ctx: ctx}).run(t, "profile", "test", "tun", "-o", "json")
	wantSSHError(t, r, 130, "CANCELLED", "")

	// Open's own classification of the canceled final error, as the
	// handler sees it: no SSH reason.
	cfg, err := config.LoadMetadata()
	if err != nil {
		t.Fatal(err)
	}
	inv := &spec.Invocation{Values: map[string]any{connect.OptTimeout: 15}, Given: map[string]bool{}, Present: map[string]bool{}}
	tg, err := connect.Resolve(inv, cfg, "tun")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	_, err = connect.Open(ctx, tg, nil)
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Reason != "" || e.Code != output.CodeConnectionFailed {
		t.Errorf("%#v", err)
	}
}
