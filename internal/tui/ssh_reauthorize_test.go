package tui

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"go/ast"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	_ "unsafe"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/db/sshtest"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// servicePanel is a query panel over a real tunnel under the ambient
// PGSERVICE, its root closed so the panel is the route's last owner; the
// service file is then replaced by one whose sslrootcert=system conflicts
// with the route's mode, so a dial that read it again would be refused.
// It returns the panel's one service stub.
func servicePanel(t *testing.T, pg *sshtest.PGFake) (*App, *QueryPanel, string) {
	t.Helper()
	db.CloseServiceStubs()
	svc := filepath.Join(t.TempDir(), "pg_service.conf")
	if err := os.WriteFile(svc, []byte("[svc]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGSERVICEFILE", svc)
	t.Setenv("PGSERVICE", "svc")
	root := sshConn(t, pg)
	a, qp := newQueryApp(t)
	t.Cleanup(func() {
		qp.Close()
		db.AwaitSSHCleanups()
		db.CloseServiceStubs()
	})
	a.connectForQueryPanel(qp, root, pgmotest.DefaultDatabase, nil)
	drainUntil(t, a, func() bool { return qp.connected() }, "the panel's connect")
	root.Close()
	db.AwaitSSHCleanups()
	stub := oneStub(t)
	if err := os.WriteFile(svc, []byte("[svc]\nsslrootcert=system\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return a, qp, stub
}

func stubs() []string {
	m, _ := filepath.Glob(filepath.Join(config.ConfigDir(), "pgservice-stub-*.conf"))
	return m
}

func oneStub(t *testing.T) string {
	t.Helper()
	if m := stubs(); len(m) == 1 {
		return m[0]
	} else {
		t.Fatalf("stubs %q, want one", m)
	}
	return ""
}

// stubID is stub's FileInfo with its file identity read now: on Windows,
// os.Stat defers it to the first SameFile, which would read the path again.
func stubID(t *testing.T, stub string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(stub)
	if err != nil || !os.SameFile(fi, fi) {
		t.Fatalf("stub %q: %v", stub, err)
	}
	return fi
}

// sameStub checks the route still has the stub it was pinned with: the
// same file, not one created again.
func sameStub(t *testing.T, stub string, was os.FileInfo) {
	t.Helper()
	now, err := os.Stat(oneStub(t))
	if err != nil || !os.SameFile(was, now) || oneStub(t) != stub {
		t.Errorf("the stub was replaced: %v", err)
	}
}

func reconnected(a *App, qp *QueryPanel) func() bool {
	return func() bool {
		return qp.connectingTo == "" && (qp.connected() || strings.Contains(a.statusText, "rror"))
	}
}

// stubGone checks closing the panel ends the route: the hold released once.
func stubGone(t *testing.T, a *App, qp *QueryPanel) {
	t.Helper()
	qp.Close()
	db.AwaitSSHCleanups()
	drainUntil(t, a, func() bool { return len(stubs()) == 0 }, "the stub's removal")
}

func TestQueryReconnectPinnedRoute(t *testing.T) {
	t.Run("last_owner", func(t *testing.T) {
		a, qp, stub := servicePanel(t, &sshtest.PGFake{})
		was := stubID(t, stub)
		qp.Reconnect()
		drainUntil(t, a, reconnected(a, qp), "the reconnect")
		if !qp.connected() || qp.routeHold != nil {
			t.Fatalf("status %q, hold %v", a.statusText, qp.routeHold)
		}
		sameStub(t, stub, was)
		stubGone(t, a, qp)
	})
	// The close may drop the route's last reference in the background at
	// any moment: Reconnect holds the route before it closes.
	t.Run("hold_before_close", func(t *testing.T) {
		fd := tuiFuncs(t)["QueryPanel.Reconnect"]
		if fd == nil {
			t.Fatal("no QueryPanel.Reconnect")
		}
		var order []string
		ast.Inspect(fd, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if name := exprName(c.Fun); name == "holdRoute" || name == "closeConnection" {
					order = append(order, name)
				}
			}
			return true
		})
		if !slices.Equal(order, []string{"holdRoute", "closeConnection"}) {
			t.Errorf("Reconnect calls %v, want the hold before the close", order)
		}
	})
	t.Run("failed_then_retry", func(t *testing.T) {
		var fail atomic.Bool
		a, qp, stub := servicePanel(t, &sshtest.PGFake{Answer: func(sql string) (sshtest.Reply, bool) {
			if strings.Contains(sql, "current_setting('search_path')") && fail.Load() {
				return sshtest.Reply{Err: sshtest.Error("XX000", "boom")}, true
			}
			return sshtest.Reply{}, false
		}})
		was := stubID(t, stub)
		fail.Store(true)
		qp.Reconnect()
		drainUntil(t, a, reconnected(a, qp), "the failed reconnect")
		if qp.connected() || qp.routeHold == nil {
			t.Fatalf("connected %v, hold %v after a failed open", qp.connected(), qp.routeHold)
		}
		fail.Store(false)
		sameStub(t, stub, was)
		qp.Reconnect()
		drainUntil(t, a, reconnected(a, qp), "the retry")
		if !qp.connected() {
			t.Fatalf("status %q", a.statusText)
		}
		sameStub(t, stub, was)
		stubGone(t, a, qp)
	})
	t.Run("failed_then_closed", func(t *testing.T) {
		var fail atomic.Bool
		a, qp, _ := servicePanel(t, &sshtest.PGFake{Answer: func(sql string) (sshtest.Reply, bool) {
			if strings.Contains(sql, "current_setting('search_path')") && fail.Load() {
				return sshtest.Reply{Err: sshtest.Error("XX000", "boom")}, true
			}
			return sshtest.Reply{}, false
		}})
		fail.Store(true)
		qp.Reconnect()
		drainUntil(t, a, reconnected(a, qp), "the failed reconnect")
		if qp.connected() || qp.routeHold == nil {
			t.Fatalf("connected %v, hold %v after a failed open", qp.connected(), qp.routeHold)
		}
		stubGone(t, a, qp)
	})
	t.Run("discarded", func(t *testing.T) {
		block := make(chan struct{})
		var armed, blocked atomic.Bool
		a, qp, stub := servicePanel(t, &sshtest.PGFake{Answer: func(sql string) (sshtest.Reply, bool) {
			// The first reconnect's session open waits until superseded.
			if strings.Contains(sql, "current_setting('search_path')") && armed.CompareAndSwap(true, false) {
				blocked.Store(true)
				<-block
			}
			return sshtest.Reply{}, false
		}})
		was := stubID(t, stub)
		old := qp.conn
		armed.Store(true)
		qp.Reconnect()
		drainUntil(t, a, blocked.Load, "the first open")
		a.dialQueryPanel(t.Context(), qp, old.Opts, "", old, qp.routeHold, nil, nil)
		drainUntil(t, a, func() bool { return qp.connected() }, "the second dial")
		close(block)
		db.AwaitSSHCleanups()
		sameStub(t, stub, was)
		stubGone(t, a, qp)
	})
	// The superseded result lands while the newer dial is still in flight,
	// which then fails: the hold is the panel's, kept for the retry.
	t.Run("discarded_then_failed", func(t *testing.T) {
		first, second := make(chan struct{}), make(chan struct{})
		var opens, blocked atomic.Int32
		var armed, failing atomic.Bool
		failing.Store(true)
		a, qp, stub := servicePanel(t, &sshtest.PGFake{Answer: func(sql string) (sshtest.Reply, bool) {
			if !strings.Contains(sql, "current_setting('search_path')") || !armed.Load() {
				return sshtest.Reply{}, false
			}
			switch opens.Add(1) {
			case 1:
				blocked.Add(1)
				<-first
				return sshtest.Reply{}, false
			case 2:
				blocked.Add(1)
				<-second
			}
			if failing.Load() {
				return sshtest.Reply{Err: sshtest.Error("XX000", "boom")}, true
			}
			return sshtest.Reply{}, false
		}})
		was := stubID(t, stub)
		old := qp.conn
		armed.Store(true)
		qp.Reconnect()
		drainUntil(t, a, func() bool { return blocked.Load() == 1 }, "the first open")
		a.dialQueryPanel(t.Context(), qp, old.Opts, "", old, qp.routeHold, nil, nil)
		drainUntil(t, a, func() bool { return blocked.Load() == 2 }, "the second open")
		close(first)
		settle := time.Now().Add(300 * time.Millisecond)
		drainUntil(t, a, func() bool { return time.Now().After(settle) }, "the discarded result")
		db.AwaitSSHCleanups()
		close(second)
		drainUntil(t, a, reconnected(a, qp), "the failed dial")
		db.AwaitSSHCleanups()
		if qp.connected() || qp.routeHold == nil {
			t.Fatalf("connected %v, hold %v after a failed open", qp.connected(), qp.routeHold)
		}
		sameStub(t, stub, was)
		failing.Store(false)
		qp.Reconnect()
		drainUntil(t, a, reconnected(a, qp), "the retry")
		if !qp.connected() {
			t.Fatalf("status %q", a.statusText)
		}
		sameStub(t, stub, was)
		stubGone(t, a, qp)
	})
	t.Run("change_database", func(t *testing.T) {
		a, qp, stub := servicePanel(t, &sshtest.PGFake{})
		was := stubID(t, stub)
		qp.changeDatabase("other")
		drainUntil(t, a, reconnected(a, qp), "the move")
		if !qp.connected() || qp.conn.Opts.Database != "other" {
			t.Fatalf("status %q", a.statusText)
		}
		sameStub(t, stub, was)
		stubGone(t, a, qp)
	})
}

func sshFileText(t *testing.T) string {
	t.Helper()
	return trustFile(t, "ssh_connections.json")
}

// configNewRecordID is internal/config's record-id seam (newRecordID).
//
//go:linkname configNewRecordID github.com/radix29/pgms/internal/config.newRecordID
var configNewRecordID func() string

// reauthAllocs counts the record ids a Re-authorize write allocates and its
// reads of the key a seal needs.
type reauthAllocs struct{ ids, keys atomic.Int32 }

func spyReauthAllocs(t *testing.T) *reauthAllocs {
	s := &reauthAllocs{}
	oldID, oldStep := configNewRecordID, configFSStep
	t.Cleanup(func() { configNewRecordID, configFSStep = oldID, oldStep })
	configNewRecordID = func() string { s.ids.Add(1); return oldID() }
	configFSStep = func(step, name string) error {
		if step == "open" && name == "pgms.key" {
			s.keys.Add(1)
		}
		return oldStep(step, name)
	}
	return s
}

// none fails t unless the write allocated no id and read no key.
func (s *reauthAllocs) none(t *testing.T) {
	t.Helper()
	if n, k := s.ids.Load(), s.keys.Load(); n != 0 || k != 0 {
		t.Errorf("a write that gave up allocated %d record ids and read the key %d times", n, k)
	}
}

func historyIndex(d *ConnectDialog, id string) int {
	return slices.IndexFunc(d.historyConns, func(c config.Connection) bool { return c.RecordID == id })
}

// lockedRecord saves c, its database password remembered, then drops its
// route_auth seal and picks it from History: not authorized, locked.
func lockedRecord(t *testing.T, a *App, d *ConnectDialog, c config.Connection) string {
	t.Helper()
	pickSaved(t, a, d, c, "pw")
	id := d.sshRec.RecordID
	d.Hide()
	editSSHRecord(t, func(r map[string]any) { r["route_auth"] = "" })
	a.cfg = config.Load()
	d.Show()
	i := historyIndex(d, id)
	d.history.SetSelected(i)
	d.applyHistory(i)
	if d.sshRec == nil || d.sshRec.SSHState != config.SSHStateNotAuthorized {
		t.Fatalf("picked %+v, want a route not authorized", d.sshRec)
	}
	return id
}

// raiseReauthorize presses Re-authorize route…, the database password
// typed again to be remembered, and waits for the confirmation: the trust
// is read off the UI goroutine.
func raiseReauthorize(t *testing.T, a *App, d *ConnectDialog) {
	t.Helper()
	d.fPassword.SetValue("pw")
	d.cbRemember.SetChecked(true)
	if !d.ButtonGroup().Run(connectBtnReauthorize) || a.confirmDialog().Visible() {
		t.Fatalf("no Re-authorize, or its trust read on the UI goroutine: %q", a.statusText)
	}
	drainUntil(t, a, a.confirmDialog().Visible, "the Re-authorize confirmation")
}

// answerReauthorize answers the confirmation and waits for the write, run
// off the UI goroutine, to be adopted.
func answerReauthorize(t *testing.T, a *App, yes bool) {
	t.Helper()
	if yes {
		answerDelete(t, a, false)
	} else {
		answerConfirm(t, a, false)
	}
	savesInFlight.Wait()
	drainUntil(t, a, func() bool { return a.saves.reauth == nil }, "the re-authorize write")
}

// switchable is lockedRecord plus a second, authorized profile of f's
// route; the locked one is shown.
func switchable(t *testing.T, a *App, d *ConnectDialog, f *sshFixture) (old, second string) {
	t.Helper()
	old = lockedRecord(t, a, d, f.draft)
	c := f.draft
	c.Database = "second"
	pickSaved(t, a, d, c, "pw")
	second = d.sshRec.RecordID
	i := historyIndex(d, old)
	d.history.SetSelected(i)
	d.applyHistory(i)
	return old, second
}

// pinOther pins another key for f's endpoint in pgMS's store.
func pinOther(t *testing.T, f *sshFixture) {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	other, _ := ssh.NewPublicKey(pub)
	store := knownhosts.Line([]string{knownhosts.Normalize(f.addr)}, other) + "\n"
	if err := os.WriteFile(filepath.Join(config.ConfigDir(), "known_hosts"), []byte(store), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReauthorizeRoute(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	old := lockedRecord(t, a, d, f.draft)
	raiseReauthorize(t, a, d)
	d.fPassword.SetValue("pw2")
	answerReauthorize(t, a, true)
	r := d.sshRec
	if r == nil || r.RecordID == old || r.SSHState != config.SSHStateValid || a.statusText != "Route re-authorized" {
		t.Fatalf("status %q, record %+v", a.statusText, r)
	}
	if d.fPassword.Value() != "pw2" {
		t.Errorf("the database password typed meanwhile was replaced by %q", d.fPassword.Value())
	}
	if d.ButtonGroup().Run(connectBtnReauthorize) {
		t.Error("Re-authorize offered for an authorized route")
	}
	if i := d.history.Selected(); i < 0 || d.historyConns[i].RecordID != r.RecordID {
		t.Error("the History highlight did not follow the new record")
	}
	if _, ok := a.cfg.SSHSealsOf(old); ok {
		t.Error("the old record is kept")
	}
	if s, _ := a.cfg.SSHSealsOf(r.RecordID); s.RouteAuth == "" || s.Password == "" {
		t.Errorf("seals %+v", s)
	}
	d.ButtonGroup().Run(connectBtnConnect)
	waitConnect(t, a, d)
	if len(a.connections) != 1 {
		t.Fatalf("connections %d, status %q", len(a.connections), a.statusText)
	}
}

func TestReauthorizeShowsFullRoute(t *testing.T) {
	for _, pinned := range []bool{true, false} {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, pinned, "")
		c := f.draft
		c.SSLMode, c.SSLRootCert, c.ExtraProperties = "verify-full", filepath.Join(t.TempDir(), "root.crt"), "application_name=probe search_path=app"
		lockedRecord(t, a, d, c)
		raiseReauthorize(t, a, d)
		msg := a.confirmDialog().Message()
		trust := "not yet trusted; confirmed on first connect"
		if pinned {
			trust = "ssh-ed25519 " + ssh.FingerprintSHA256(f.hostKey) + " in the pgms store"
		}
		for _, want := range []string{f.addr, "u@", "key file", c.SSH.KeyFile, "pg@db.internal:5432", "verify-full", c.SSLRootCert,
			"application_name=probe", "search_path=app", c.Database, "database password", trust} {
			if !strings.Contains(msg, want) {
				t.Errorf("pinned %v: %q missing from\n%s", pinned, want, msg)
			}
		}
		answerReauthorize(t, a, false)

		d.cbRemember.SetChecked(false)
		d.ButtonGroup().Run(connectBtnReauthorize)
		drainUntil(t, a, a.confirmDialog().Visible, "the confirmation")
		if msg := a.confirmDialog().Message(); !strings.Contains(msg, "Remember: nothing") {
			t.Errorf("Remember off:\n%s", msg)
		}
		answerReauthorize(t, a, false)
	}
}

// A tampered value with a control character is quoted: it cannot forge a
// line of the confirmation.
func TestReauthorizeMessageQuotesControls(t *testing.T) {
	c := config.Connection{Host: "db", Port: 5432, User: "pg\nHost key: forged", Database: "d\rx",
		ExtraProperties: "application_name=a\nRemember: forged", SSH: &config.SSHSettings{User: "u\nSSH: forged", Host: "b", Port: 22, Auth: config.SSHAuthAgent}}
	msg := reauthorizeMessage(c, false, "")
	for _, l := range strings.Split(msg, "\n") {
		if strings.Contains(l, "forged") && !strings.Contains(l, "\\n") {
			t.Errorf("forged line %q in\n%s", l, msg)
		}
	}
	if strings.Contains(msg, "\r") {
		t.Errorf("a carriage return in\n%s", msg)
	}
}

func TestReauthorizeStaleConfirmation(t *testing.T) {
	stale := func(t *testing.T, change func(*App, *ConnectDialog, *sshFixture), yes bool, want string) (*App, *ConnectDialog, string) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		old := lockedRecord(t, a, d, f.draft)
		raiseReauthorize(t, a, d)
		change(a, d, f)
		before := sshFileText(t)
		s := spyReauthAllocs(t)
		if yes {
			answerDelete(t, a, false)
		} else {
			answerConfirm(t, a, false)
		}
		savesInFlight.Wait()
		s.none(t)
		drainUntil(t, a, func() bool { return a.saves.reauth == nil }, "the re-authorize write")
		if sshFileText(t) != before || !strings.Contains(a.statusText, want) {
			t.Errorf("status %q, file changed %v", a.statusText, sshFileText(t) != before)
		}
		if _, ok := a.cfg.SSHSealsOf(old); !ok {
			t.Error("the old record is gone")
		}
		noContact(t, f)
		return a, d, old
	}
	t.Run("declined", func(t *testing.T) {
		a, _, old := stale(t, func(*App, *ConnectDialog, *sshFixture) {}, false, "")
		if e := slices.DeleteFunc(slices.Clone(a.cfg.Connections), func(c config.Connection) bool { return c.SSH == nil }); len(e) != 1 || e[0].RecordID != old {
			t.Errorf("entries %+v", e)
		}
	})
	t.Run("record_changed", func(t *testing.T) {
		_, d, old := stale(t, func(*App, *ConnectDialog, *sshFixture) {
			editSSHRecord(t, func(r map[string]any) { r["database"] = "other" })
		}, true, "changed since the confirmation")
		if i := historyIndex(d, old); i < 0 || d.historyConns[i].Database != "other" {
			t.Error("History does not show the file's record")
		}
		if d.fDatabase.Value() != "other" || d.fPassword.Value() != "pw" {
			t.Errorf("the form shows database %q, password kept %v", d.fDatabase.Value(), d.fPassword.Value() == "pw")
		}
	})
	t.Run("record_deleted", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		lockedRecord(t, a, d, f.draft)
		raiseReauthorize(t, a, d)
		path := filepath.Join(config.ConfigDir(), "ssh_connections.json")
		b, _ := os.ReadFile(path)
		var file map[string]any
		json.Unmarshal(b, &file)
		file["connections"] = []any{}
		b, _ = json.Marshal(file)
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		answerReauthorize(t, a, true)
		if !strings.Contains(a.statusText, "changed since the confirmation") || d.fHost.Value() != "" || d.sshRec != nil {
			t.Errorf("status %q, form host %q, record %+v", a.statusText, d.fHost.Value(), d.sshRec)
		}
	})
	t.Run("owner_closed", func(t *testing.T) {
		stale(t, func(_ *App, d *ConnectDialog, _ *sshFixture) { d.Hide() }, true, "Not re-authorized")
	})
	t.Run("trust_unreadable", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		lockedRecord(t, a, d, f.draft)
		store := filepath.Join(config.ConfigDir(), "known_hosts")
		if err := os.Remove(store); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(store, 0o700); err != nil {
			t.Fatal(err)
		}
		d.ButtonGroup().Run(connectBtnReauthorize)
		drainUntil(t, a, func() bool { return strings.HasPrefix(a.statusText, "Cannot re-authorize: ") }, "the refusal")
		if a.confirmDialog().Visible() || d.reauthBusy {
			t.Error("a confirmation without a trust decision, or still busy")
		}
	})
	t.Run("owner_switched", func(t *testing.T) {
		stale(t, func(a *App, d *ConnectDialog, f *sshFixture) {
			c := f.draft
			c.Database = "second"
			pickSaved(t, a, d, c, "pw")
		}, true, "Not re-authorized")
	})
	t.Run("trust_changed", func(t *testing.T) {
		_, d, old := stale(t, func(_ *App, d *ConnectDialog, f *sshFixture) {
			pinOther(t, f)
			d.fDatabase.SetValue("edited")
		}, true, "trust changed")
		if d.fDatabase.Value() != "edited" {
			t.Errorf("the database typed during the write was replaced by %q", d.fDatabase.Value())
		}
		if i := d.history.Selected(); i < 0 || d.historyConns[i].RecordID != old {
			t.Error("the History highlight left the record shown")
		}
	})
	t.Run("trust_revoked", func(t *testing.T) {
		stale(t, func(_ *App, _ *ConnectDialog, f *sshFixture) {
			store := filepath.Join(config.ConfigDir(), "known_hosts")
			b, err := os.ReadFile(store)
			if err != nil {
				t.Fatal(err)
			}
			b = append(b, "@revoked "+knownhosts.Line([]string{knownhosts.Normalize(f.addr)}, f.hostKey)+"\n"...)
			if err := os.WriteFile(store, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}, true, "trust changed")
	})
}
func TestReauthorizeTrustLockContention(t *testing.T) {
	hold := func(t *testing.T) func() {
		p, err := config.OpenPrivateDir(config.ConfigDir())
		if err != nil {
			t.Fatal(err)
		}
		l, err := p.Lock("known_hosts.lock", 0)
		if err != nil {
			t.Fatal(err)
		}
		return func() { l.Close(); p.Close() }
	}
	t.Run("trust_read_off_ui", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		lockedRecord(t, a, d, f.draft)
		release := hold(t)
		start := time.Now()
		d.ButtonGroup().Run(connectBtnReauthorize)
		if took := time.Since(start); took > time.Second {
			t.Errorf("the trust read blocked the UI for %v", took)
		}
		release()
		drainUntil(t, a, a.confirmDialog().Visible, "the confirmation")
		answerReauthorize(t, a, false)
	})
	t.Run("single_flight", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		lockedRecord(t, a, d, f.draft)
		release := hold(t)
		d.ButtonGroup().Run(connectBtnReauthorize)
		d.ButtonGroup().Run(connectBtnReauthorize)
		if !strings.Contains(a.statusText, "already running") {
			t.Errorf("a second press during the trust read: status %q", a.statusText)
		}
		release()
		drainUntil(t, a, a.confirmDialog().Visible, "the confirmation")
		answerDelete(t, a, false)
		d.ButtonGroup().Run(connectBtnReauthorize)
		if !strings.Contains(a.statusText, "already running") {
			t.Errorf("a press during the write: status %q", a.statusText)
		}
		savesInFlight.Wait()
		drainUntil(t, a, func() bool { return a.saves.reauth == nil }, "the re-authorize write")
	})
	t.Run("late_result_dropped", func(t *testing.T) {
		for _, over := range []string{"confirm", "dialog"} {
			a, d := newConnectApp(t)
			f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
			lockedRecord(t, a, d, f.draft)
			release := hold(t)
			d.ButtonGroup().Run(connectBtnReauthorize)
			if over == "confirm" {
				a.confirmDialog().ShowConfirmDefaultNo("Other", "another question", func(bool) {})
			} else {
				a.helpDialog().Show()
			}
			release()
			drainUntil(t, a, func() bool { return strings.Contains(a.statusText, "another dialog is open") }, "the dropped result")
			if over == "confirm" && a.confirmDialog().Message() != "another question" {
				t.Errorf("the open confirmation was replaced: %q", a.confirmDialog().Message())
			}
			if over == "dialog" && a.confirmDialog().Visible() {
				t.Error("a confirmation opened under another dialog")
			}
			if d.reauthBusy {
				t.Error("a dropped result left Re-authorize busy")
			}
		}
	})
	t.Run("owner_closed_during_read", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		lockedRecord(t, a, d, f.draft)
		release := hold(t)
		d.ButtonGroup().Run(connectBtnReauthorize)
		d.Hide()
		release()
		drainUntil(t, a, func() bool { return strings.Contains(a.statusText, "dialog closed") }, "the dropped result")
		if a.confirmDialog().Visible() {
			t.Error("a confirmation for a closed dialog")
		}
	})
	t.Run("saves_wait", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		old := lockedRecord(t, a, d, f.draft)
		raiseReauthorize(t, a, d)
		release := hold(t)
		answerDelete(t, a, false)
		a.cfg.IndentWidth = 3
		saved := false
		a.saveConfig(func(err error) {
			if err != nil {
				t.Errorf("queued save: %v", err)
			}
			saved = true
		})
		if a.saves.job != nil {
			t.Error("a config save started during the Re-authorize write")
		}
		release()
		savesInFlight.Wait()
		drainUntil(t, a, func() bool { return saved }, "the queued save")
		if config.Load().IndentWidth != 3 {
			t.Error("the queued save was not written")
		}
		if _, ok := a.cfg.SSHSealsOf(old); ok {
			t.Errorf("not re-authorized: %q", a.statusText)
		}
	})
	t.Run("flush_waits", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		old := lockedRecord(t, a, d, f.draft)
		raiseReauthorize(t, a, d)
		release := hold(t)
		answerDelete(t, a, false)
		a.cfg.IndentWidth = 3
		a.saveConfig(nil)
		go func() {
			time.Sleep(300 * time.Millisecond)
			release()
		}()
		a.FlushSaves(4 * time.Second)
		savesInFlight.Wait()
		if _, ok := a.cfg.SSHSealsOf(old); ok || a.saves.reauth != nil {
			t.Error("FlushSaves did not adopt the Re-authorize write")
		}
		if config.Load().IndentWidth != 3 || strings.Contains(sshFileText(t), old) {
			t.Error("the flushed save or the Re-authorize write is missing")
		}
	})
	t.Run("owner_ended_during_write", func(t *testing.T) {
		for _, end := range []string{"closed", "switched"} {
			a, d := newConnectApp(t)
			f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
			old, second := switchable(t, a, d, f)
			raiseReauthorize(t, a, d)
			release := hold(t)
			before := sshFileText(t)
			answerDelete(t, a, false)
			if end == "closed" {
				d.Hide()
			} else {
				d.applyHistory(historyIndex(d, second))
			}
			release()
			savesInFlight.Wait()
			drainUntil(t, a, func() bool { return a.saves.reauth == nil }, "the re-authorize write")
			if sshFileText(t) != before || !strings.Contains(a.statusText, "another profile was picked") {
				t.Errorf("%s: status %q, file changed %v", end, a.statusText, sshFileText(t) != before)
			}
			if _, ok := a.cfg.SSHSealsOf(old); !ok {
				t.Errorf("%s: the record was replaced", end)
			}
		}
	})
	t.Run("owner_switched_after_check", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		old, second := switchable(t, a, d, f)
		raiseReauthorize(t, a, d)
		reached, cont := make(chan struct{}), make(chan struct{})
		var once sync.Once
		prev := configFSStep
		t.Cleanup(func() { configFSStep = prev })
		configFSStep = func(step, name string) error {
			if step == "rename" && name == "ssh_connections.json" {
				once.Do(func() { close(reached); <-cont })
			}
			return nil
		}
		answerDelete(t, a, false)
		select {
		case <-reached:
		case <-time.After(5 * time.Second):
			t.Fatal("the write did not reach its rename")
		}
		d.applyHistory(historyIndex(d, second))
		close(cont)
		savesInFlight.Wait()
		drainUntil(t, a, func() bool { return a.saves.reauth == nil }, "the re-authorize write")
		if _, ok := a.cfg.SSHSealsOf(old); ok {
			t.Fatalf("not re-authorized: %q", a.statusText)
		}
		if d.sshRec == nil || d.sshRec.RecordID != second || d.fDatabase.Value() != "second" {
			t.Errorf("the form left the profile picked: %+v", d.sshRec)
		}
		if i := d.history.Selected(); i < 0 || d.historyConns[i].RecordID != second {
			t.Error("the History highlight left the profile picked")
		}
	})
	t.Run("flush_deadline", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		lockedRecord(t, a, d, f.draft)
		raiseReauthorize(t, a, d)
		release := hold(t)
		answerDelete(t, a, false)
		a.cfg.IndentWidth = 3
		a.saveConfig(nil)
		a.FlushSaves(100 * time.Millisecond)
		if config.Load().IndentWidth == 3 || a.saves.reauth == nil {
			t.Error("FlushSaves went on past its deadline")
		}
		release()
		savesInFlight.Wait()
		drainUntil(t, a, func() bool { return a.saves.reauth == nil }, "the re-authorize write")
	})
	t.Run("retry_succeeds", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		old := lockedRecord(t, a, d, f.draft)
		raiseReauthorize(t, a, d)
		release := hold(t)
		sshLock := make(chan error, 1)
		go func() {
			time.Sleep(150 * time.Millisecond)
			// The write does not keep the SSH file lock while it waits.
			p, err := config.OpenPrivateDir(config.ConfigDir())
			if err == nil {
				l, lerr := p.Lock("ssh_connections.json.lock", 150*time.Millisecond)
				if err = lerr; err == nil {
					l.Close()
				}
				p.Close()
			}
			sshLock <- err
			time.Sleep(150 * time.Millisecond)
			release()
		}()
		answerReauthorize(t, a, true)
		if r := d.sshRec; r == nil || r.RecordID == old || r.SSHState != config.SSHStateValid {
			t.Errorf("status %q, record %+v", a.statusText, r)
		}
		if err := <-sshLock; err != nil {
			t.Errorf("the SSH file lock during the trust lock's hold: %v", err)
		}
	})
	t.Run("changed_during_hold", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		old := lockedRecord(t, a, d, f.draft)
		raiseReauthorize(t, a, d)
		release := hold(t)
		answerDelete(t, a, false)
		time.Sleep(150 * time.Millisecond)
		// Edited under the SSH file lock, between two tries: the next try
		// compares again.
		p, err := config.OpenPrivateDir(config.ConfigDir())
		if err != nil {
			t.Fatal(err)
		}
		l, err := p.Lock("ssh_connections.json.lock", 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		editSSHRecord(t, func(r map[string]any) { r["database"] = "other" })
		l.Close()
		p.Close()
		release()
		savesInFlight.Wait()
		drainUntil(t, a, func() bool { return a.saves.reauth == nil }, "the re-authorize write")
		if !strings.Contains(a.statusText, "changed since the confirmation") {
			t.Errorf("status %q", a.statusText)
		}
		if _, ok := a.cfg.SSHSealsOf(old); !ok {
			t.Error("the changed record was replaced")
		}
	})
	t.Run("settings_busy", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		old := lockedRecord(t, a, d, f.draft)
		raiseReauthorize(t, a, d)
		release := hold(t)
		before := sshFileText(t)
		s := spyReauthAllocs(t)
		start := time.Now()
		answerDelete(t, a, false)
		if took := time.Since(start); took > time.Second {
			t.Errorf("the answer blocked the UI for %v", took)
		}
		savesInFlight.Wait()
		// Each try of the trust lock fails at once: the write gives up at
		// the 5 s deadline, having allocated nothing.
		if took := time.Since(start); took > 7*time.Second {
			t.Errorf("settings busy after %v, past the 5 s deadline", took)
		}
		s.none(t)
		drainUntil(t, a, func() bool { return a.saves.reauth == nil }, "the re-authorize write")
		release()
		if sshFileText(t) != before || !strings.Contains(a.statusText, "settings busy") {
			t.Errorf("status %q, file changed %v", a.statusText, sshFileText(t) != before)
		}
		if _, ok := a.cfg.SSHSealsOf(old); !ok {
			t.Error("the record was replaced")
		}
		noContact(t, f)
		if d.reauthBusy {
			t.Fatal("Re-authorize still busy after its write")
		}
		d.ButtonGroup().Run(connectBtnReauthorize)
		drainUntil(t, a, a.confirmDialog().Visible, "a second confirmation")
		answerReauthorize(t, a, false)
	})
}

// A fresh draft is saved, its route authorized, only by its first
// successful connect.
func TestFreshSSHDraftAuthorizedOnSubmit(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	submitDraft(d, f.draft)
	if sshRecords(a) != 0 {
		t.Error("the draft was saved before it connected")
	}
	waitConnect(t, a, d)
	waitForSaves(t, a)
	if len(a.connections) != 1 || sshRecords(a) != 1 {
		t.Fatalf("connections %d, records %d, status %q", len(a.connections), sshRecords(a), a.statusText)
	}
	c := config.Load().MatchByHost("")
	if len(c) != 1 {
		t.Fatalf("saved %+v", c)
	}
	d.Show()
	pickRecord(t, d, c[0].RecordID)
}

// A record whose password seal does not open is still picked as authorized
// (picking opens only route_auth); the submit fails, nothing dialled.
func TestFailedSealHistoryToSubmit(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	pickSaved(t, a, d, f.draft, "pw")
	id := d.sshRec.RecordID
	d.Hide()
	sealSwap(t)
	a.cfg = config.Load()
	pickRecord(t, d, id)
	before := configFiles(t)
	d.ButtonGroup().Run(connectBtnConnect)
	waitConnect(t, a, d)
	if len(a.connections) != 0 || !strings.HasPrefix(a.statusText, "Cannot connect: the saved credentials do not open") {
		t.Errorf("connections %d, status %q", len(a.connections), a.statusText)
	}
	if configFiles(t) != before {
		t.Error("the files changed")
	}
	noContact(t, f)
}

func TestNoCredentialSealOpenedAtEntryPoints(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, d := newConnectApp(t, config.Connection{AuthMethod: config.AuthPassword, Host: "h", Port: 5432, Database: "d", User: "u",
			Password: "direct-secret", RememberPassword: true})
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "", func(s *sshtest.Server) { s.Password = "pwB" })
		rec, err := a.cfg.AddSSH(passwordAuth(f.draft), config.NewSecret(config.SecretDBPassword, []byte("pw"), true),
			config.NewSecret(config.SecretSSHPassword, []byte("pwB"), true))
		if err != nil {
			t.Fatal(err)
		}
		a.saveConfig(a.logSaveError)
		waitForSaves(t, a)
		// Neither credential seal opens: listing, picking and the preview
		// never notice.
		editSSHRecord(t, func(r map[string]any) { r["password"], r["ssh_secret"] = r["route_auth"], r["route_auth"] })
		a.cfg = config.Load()
		pickRecord(t, d, rec.RecordID)
		d.refreshConnStr()
		if a.statusText != readyStatus || alertText(a) != "" || !strings.Contains(d.fConnStr.Text(), "db.internal") {
			t.Errorf("status %q, alert %q, preview %q", a.statusText, alertText(a), d.fConnStr.Text())
		}
		// The submit opens them, and fails before any contact.
		d.ButtonGroup().Run(connectBtnConnect)
		waitConnect(t, a, d)
		if len(a.connections) != 0 || !strings.HasPrefix(a.statusText, "Cannot connect: the saved credentials do not open") {
			t.Errorf("connections %d, status %q", len(a.connections), a.statusText)
		}
		noContact(t, f)
	})
}

func TestKeyLinkCrashRecovery(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		pickSaved(t, a, d, f.draft, "pw")
		id := d.sshRec.RecordID
		d.Hide()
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
		a.cfg = config.Load()
		pickRecord(t, d, id)
		d.ButtonGroup().Run(connectBtnConnect)
		waitConnect(t, a, d)
		if len(a.connections) != 1 {
			t.Fatalf("status %q", a.statusText)
		}
		if got, err := os.ReadFile(key); err != nil || !bytes.Equal(got, want) {
			t.Errorf("key changed: %v", err)
		}
		if _, err := os.Lstat(tmp); !os.IsNotExist(err) {
			t.Errorf("temp kept: %v", err)
		}
	})
}

// An alias a stalled writer left in both files is refused at the TUI's
// lookups; the SSH record, picked by id, is never dialled for it.
func TestAliasRaceAfterFinalCheckRefusedAtLookup(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		pickSaved(t, a, d, f.draft, "pw")
		id := d.sshRec.RecordID
		d.Hide()
		if err := a.cfg.SetSSHProfile(id, "tun", config.AllowRead); err != nil {
			t.Fatal(err)
		}
		direct := config.Connection{AuthMethod: config.AuthPassword, Host: "h", Port: 5432, Database: "d", User: "u"}
		a.cfg.AddOrUpdate(direct)
		if err := a.cfg.SetProfile(direct.GeneratedName(), "spare", config.AllowAdmin); err != nil {
			t.Fatal(err)
		}
		a.saveConfig(a.logSaveError)
		waitForSaves(t, a)
		path := filepath.Join(config.ConfigDir(), "config.json")
		b, _ := os.ReadFile(path)
		if err := os.WriteFile(path, bytes.Replace(b, []byte(`"spare"`), []byte(`"tun"`), 1), 0o600); err != nil {
			t.Fatal(err)
		}
		editSSHRecord(t, func(r map[string]any) { r["route_auth"] = r["password"] })
		a.cfg = config.Load()
		if _, err := a.cfg.ProfileByName("tun"); !errors.Is(err, config.ErrProfileAmbiguous) {
			t.Fatalf("lookup = %v", err)
		}
		before := configFiles(t)
		d.Show()
		openProfile(t, d, historyIndex(d, id))
		a.profileDialog().allowChoice.Select(config.AllowWrite)
		pd := a.profileDialog()
		pd.HandleKey(key(tcell.KeyEnter))
		if !pd.Visible() || !strings.Contains(pd.status.Text(), "already used") {
			t.Errorf("Profile OK: visible %v, status %q", pd.Visible(), pd.status.Text())
		}
		if configFiles(t) != before {
			t.Error("the files changed")
		}
		noContact(t, f)
	})
}

// A route is authorized again by each new connect: after a success, a
// record whose route_auth no longer opens is refused, not dialled.
func TestReconnectReacquiresRoute(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		pickSaved(t, a, d, f.draft, "pw")
		id := d.sshRec.RecordID
		d.ButtonGroup().Run(connectBtnConnect)
		waitConnect(t, a, d)
		waitForSaves(t, a)
		if len(a.connections) != 1 {
			t.Fatalf("status %q", a.statusText)
		}
		editSSHRecord(t, func(r map[string]any) { r["route_auth"] = r["password"] })
		a.cfg = config.Load()
		counts := f.srv.Counts()
		d.Show()
		d.applyHistory(historyIndex(d, id))
		d.ButtonGroup().Run(connectBtnConnect)
		waitConnect(t, a, d)
		if len(a.connections) != 1 || a.statusText != "Cannot connect: "+sshNotAuthorized || !reflect.DeepEqual(f.srv.Counts(), counts) {
			t.Errorf("connections %d, status %q, counts %+v -> %+v", len(a.connections), a.statusText, counts, f.srv.Counts())
		}
	})
}

// Quitting removes the process's service stubs, after the SSH cleanups'
// fence (D156).
func TestShutdownRemovesServiceStubs(t *testing.T) {
	a, _, _ := servicePanel(t, &sshtest.PGFake{})
	a.shutdown()
	if m, _ := filepath.Glob(filepath.Join(config.ConfigDir(), "pgservice-stub-*")); len(m) != 0 {
		t.Errorf("left %q", m)
	}
}

// Connecting a saved SSH profile again touches its last_used.
func TestSSHReconnectTouchesLastUsed(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	pickSaved(t, a, d, f.draft, "pw")
	id := d.sshRec.RecordID
	editSSHRecord(t, func(r map[string]any) { r["last_used"] = "2001-01-01T00:00:00Z" })
	a.cfg = config.Load()
	opts := *d.sshRec
	opts.Password = "pw"
	a.rememberConnection(opts)
	waitForSaves(t, a)
	if got := sshFileText(t); strings.Contains(got, "2001-01-01") || !strings.Contains(got, id) {
		t.Errorf("last_used not touched:\n%s", got)
	}
}
