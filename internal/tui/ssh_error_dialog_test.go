package tui

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	_ "unsafe" // go:linkname

	"github.com/gdamore/tcell/v3"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/db/sshtest"
	"github.com/radix29/tuikit/core"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// sshFailure submits c through a's Connect dialog and waits for the SSH
// Connection Error dialog.
func sshFailure(t *testing.T, a *App, c config.Connection) *SSHErrorDialog {
	t.Helper()
	d := a.connectDialog()
	submitDraft(d, c)
	waitConnect(t, a, d)
	e := a.sshErrorDialog()
	if !e.Visible() || alertText(a) != "" {
		t.Fatalf("no SSH error dialog: status %q, alert %q", a.statusText, alertText(a))
	}
	return e
}

func sshErrorText(d *SSHErrorDialog) string {
	var b strings.Builder
	for _, l := range d.Lines() {
		b.WriteString(l.Text + "\n")
	}
	return b.String()
}

// pressSave presses Save diagnostics… and returns the name the file dialog
// offers.
func pressSave(t *testing.T, a *App, d *SSHErrorDialog) string {
	t.Helper()
	i := slices.Index(d.Buttons(), "Save diagnostics…")
	if i < 0 {
		t.Fatalf("buttons %q", d.Buttons())
	}
	d.SetButtons(d.Buttons(), i)
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	fd := a.fileDialog()
	if !fd.Visible() {
		t.Fatal("no file dialog")
	}
	return fd.FocusedField().Value()
}

// saveTo picks path in the open file dialog, through the overwrite prompt
// answered yes when confirm, and waits for the save's status.
func saveTo(t *testing.T, a *App, path string, confirm bool) {
	t.Helper()
	fd := a.fileDialog()
	a.statusText = ""
	if confirm {
		fd.OnConfirmOverwrite(path, func() { fd.OnChoose(path) })
		a.confirmDialog().HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	} else {
		fd.OnChoose(path)
	}
	drainUntil(t, a, func() bool { return strings.Contains(a.statusText, "diagnostics") }, "the save")
}

// saveDiagnostics saves d's report to a new file and returns its text.
func saveDiagnostics(t *testing.T, a *App, d *SSHErrorDialog) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), pressSave(t, a, d))
	saveTo(t, a, path, false)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (status %q)", err, a.statusText)
	}
	return string(b)
}

var channelStart = regexp.MustCompile(`ssh: attempt=([0-9a-f]{8}) [^\n]* kind=channel `)

// channelIDs are the channel attempts log traced, in order.
func channelIDs(log string) []string {
	var ids []string
	for _, m := range channelStart.FindAllStringSubmatch(log, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

func closedPort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// failingStartup is an open SSH connection whose sessions are refused once
// armed.
func failingStartup(t *testing.T) (*db.ServerConn, *atomic.Bool) {
	armed := new(atomic.Bool)
	conn := sshConn(t, &sshtest.PGFake{Startup: func(int) []pgproto3.BackendMessage {
		if !armed.Load() {
			return nil
		}
		return []pgproto3.BackendMessage{sshtest.Fatal("53300", "too many "+canary)}
	}})
	return conn, armed
}

// The dialog opens for an interactive Connect and a Query > Reconnect over
// SSH; a New Query window's failure stays on the status line.
func TestSSHErrorDialogScope(t *testing.T) {
	t.Run("connect", func(t *testing.T) {
		a, _ := newConnectApp(t)
		stub := &sshtest.PGStub{Script: sshtest.PGFail}
		t.Cleanup(stub.Close)
		d := sshFailure(t, a, newSSHFixture(t, stub.Serve, true, "").draft)
		if !strings.HasPrefix(a.statusText, "Connection error") || !strings.Contains(sshErrorText(d), "Attempt ") {
			t.Errorf("status %q, dialog:\n%s", a.statusText, sshErrorText(d))
		}
	})
	t.Run("reconnect", func(t *testing.T) {
		conn, armed := failingStartup(t)
		e, qp := sessionPanel(t, conn)
		armed.Store(true)
		qp.Reconnect()
		drainUntil(t, e.App, func() bool { return qp.connectingTo == "" }, "the reconnect")
		if d := e.sshErrorDialog(); !d.Visible() || !strings.Contains(sshErrorText(d), "Attempt ") {
			t.Errorf("no SSH error dialog: status %q", e.statusText)
		}
		noCanary(t, e.texts()...)
	})
	t.Run("new_query", func(t *testing.T) {
		conn, armed := failingStartup(t)
		a, qp := newQueryApp(t)
		armed.Store(true)
		a.connectForQueryPanel(qp, conn, pgmotest.DefaultDatabase, nil)
		drainUntil(t, a, func() bool { return strings.HasPrefix(a.statusText, "Connection error") }, "the failed open")
		if d, ok := builtDialog[*SSHErrorDialog](a); ok && d.Visible() || alertText(a) != "" {
			t.Errorf("a modal for a New Query window: alert %q", alertText(a))
		}
	})
}

// A direct connection keeps the Connection Error alert, and never builds
// the SSH dialog.
func TestSSHErrorDialogDirectUnchanged(t *testing.T) {
	a, d := newConnectApp(t)
	submitDraft(d, config.Connection{AuthMethod: config.AuthPassword, Host: "127.0.0.1", Port: closedPort(t),
		Database: "postgres", User: "pg", Password: "pw", SSLMode: "disable"})
	waitConnect(t, a, d)
	if got := alertText(a); !strings.HasPrefix(got, "Could not connect to 127.0.0.1: ") {
		t.Errorf("alert %q", got)
	}
	if _, ok := builtDialog[*SSHErrorDialog](a); ok {
		t.Error("the SSH error dialog was built for a direct connection")
	}
}

// pgFailure is a Connect dialog failure at PostgreSQL's startup, and its
// pinned report.
func pgFailure(t *testing.T) (*App, *SSHErrorDialog, string) {
	a, _ := newConnectApp(t)
	stub := &sshtest.PGStub{Script: sshtest.PGFail}
	t.Cleanup(stub.Close)
	d := sshFailure(t, a, newSSHFixture(t, stub.Serve, true, "").draft)
	return a, d, strings.Join(d.report, "\n") + "\n"
}

// The saved report is the dialog's, in a file private to the user.
func TestSaveDiagnosticsPrivateFile(t *testing.T) {
	a, d, want := pgFailure(t)
	if !strings.HasPrefix(want, "pgMS SSH diagnostics — attempt ") {
		t.Fatalf("report %q", want)
	}
	path := filepath.Join(t.TempDir(), pressSave(t, a, d))
	saveTo(t, a, path, false)
	if a.statusText != "Saved SSH diagnostics to "+path {
		t.Errorf("status %q", a.statusText)
	}
	// ReadKeyFile reads only a regular file owned by and private to the user.
	if b, err := config.ReadKeyFile(path); err != nil || string(b) != want {
		t.Errorf("read back %q, %v; want %q", b, err, want)
	}
	if !d.Visible() {
		t.Error("the dialog closed on save")
	}
}

// The file is created exclusively, never through a temp: a link is
// refused, nothing written.
func TestSaveDiagnosticsCreatesPrivateFile(t *testing.T) {
	a, d, want := pgFailure(t)
	dir := t.TempDir()
	path := filepath.Join(dir, pressSave(t, a, d))
	saveTo(t, a, path, false)
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("directory holds %d entries", len(entries))
	}
	if b, _ := os.ReadFile(path); string(b) != want {
		t.Errorf("file %q", b)
	}

	other := filepath.Join(dir, "other.txt")
	os.WriteFile(other, []byte("keep"), 0o600)
	link := filepath.Join(dir, "link.txt")
	linkTo(t, other, link)
	pressSave(t, a, d)
	saveTo(t, a, link, true)
	fi, err := os.Lstat(link)
	if b, _ := os.ReadFile(other); err != nil || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 || string(b) != "keep" ||
		!strings.HasPrefix(a.statusText, "Could not save SSH diagnostics: ") {
		t.Errorf("status %q, target %q", a.statusText, b)
	}
}

// A confirmed overwrite removes the file and creates a new one; declined,
// nothing is written.
func TestSaveDiagnosticsConfirmedOverwrite(t *testing.T) {
	a, d, want := pgFailure(t)
	path := filepath.Join(t.TempDir(), "old.txt")
	os.WriteFile(path, []byte("old"), 0o644)
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	os.SameFile(old, old)

	pressSave(t, a, d)
	fd := a.fileDialog()
	fd.OnConfirmOverwrite(path, func() { fd.OnChoose(path) })
	a.confirmDialog().HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", tcell.ModNone))
	a.drainPending()
	if b, _ := os.ReadFile(path); string(b) != "old" {
		t.Errorf("declined, file %q", b)
	}

	saveTo(t, a, path, true)
	b, err := config.ReadKeyFile(path)
	if err != nil || string(b) != want {
		t.Fatalf("read back %q, %v (status %q)", b, err, a.statusText)
	}
	if now, _ := os.Stat(path); os.SameFile(old, now) {
		t.Error("the old file was rewritten in place")
	}
}

// configFSStep is internal/config's fspolicy test seam (fsStep), reached
// here without exporting it.
//
//go:linkname configFSStep github.com/radix29/pgms/internal/config.fsStep
var configFSStep func(step, name string) error

// A name that reappears between the confirmed overwrite's remove and its
// create fails the save: the dialog says so and the intruder is untouched.
func TestSaveDiagnosticsNameSwapBetweenRemoveAndCreate(t *testing.T) {
	a, d, _ := pgFailure(t)
	path := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := configFSStep
	t.Cleanup(func() { configFSStep = old })
	configFSStep = func(step, name string) error {
		if step == "removed" && name == "out.txt" {
			return os.WriteFile(path, []byte("intruder"), 0o644)
		}
		return nil
	}
	pressSave(t, a, d)
	saveTo(t, a, path, true)
	if a.statusText != "Could not save SSH diagnostics: file changed while saving; not saved" {
		t.Errorf("status %q", a.statusText)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "intruder" {
		t.Errorf("the intruding file now holds %q, %v", b, err)
	}
}

// The save asks for a replace only for a path that exists, which the file
// dialog chooses only after a confirmed overwrite, and shows the write's
// failure.
func TestSaveDiagnosticsReplaceOnlyConfirmed(t *testing.T) {
	a, d, want := pgFailure(t)
	path := filepath.Join(t.TempDir(), "out.txt")
	var got []bool
	d.write = func(p string, data []byte, replace bool) error {
		if p != path || string(data) != want {
			t.Errorf("wrote %q to %s", data, p)
		}
		got = append(got, replace)
		return errors.New("file changed while saving; not saved")
	}
	pressSave(t, a, d)
	saveTo(t, a, path, false)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pressSave(t, a, d)
	saveTo(t, a, path, true)
	if !slices.Equal(got, []bool{false, true}) || a.statusText != "Could not save SSH diagnostics: file changed while saving; not saved" {
		t.Errorf("replace %v, status %q", got, a.statusText)
	}
}

// The SSH error and passphrase dialogs are built once, through dialogOf,
// and registered.
func TestSSHDialogAccessors(t *testing.T) {
	a := &App{cfg: &config.Config{}}
	a.buildUI()
	e, p := a.sshErrorDialog(), a.passphraseDialog()
	if a.sshErrorDialog() != e || a.passphraseDialog() != p {
		t.Error("a second accessor call built another dialog")
	}
	registered := map[Dialog]bool{}
	for _, d := range a.modals.Registered() {
		registered[d] = true
	}
	if !registered[e] || !registered[p] {
		t.Errorf("registered: ssh error %v, passphrase %v", registered[e], registered[p])
	}
}

// The details show the phase, each field and the store path with its line,
// wrapped to fit the dialog; a value with a control character is dropped.
func TestSSHErrorDialogDetails(t *testing.T) {
	a, _ := newConnectApp(t)
	stub := &sshtest.PGStub{Script: sshtest.PGFail}
	t.Cleanup(stub.Close)
	c := newSSHFixture(t, stub.Serve, true, "").draft
	c.RecordID, c.SSHState = "details", config.SSHStateValid
	_, err := db.ConnectSSH(t.Context(), c, db.RoleQuery, db.SSHSecrets{})
	var se *db.SSHError
	if !errors.As(err, &se) || !se.Final() {
		t.Fatalf("err %v", err)
	}
	long := strings.Repeat("x", 150)
	se.Fields = append(se.Fields, db.SSHField{Key: "db", Value: long}, db.SSHField{Key: "note", Value: "u\nphase: forged"})
	se.Store, se.StorePath, se.StoreLine = "pgms", filepath.Join(t.TempDir(), strings.Repeat("d", 80), "known_hosts"), 7
	d := a.sshErrorDialog()
	d.ShowError(strings.Repeat("h", 120), se)
	text := sshErrorText(d)
	for _, want := range []string{"phase: pg", "db: " + long, "store: pgms " + se.StorePath + ":7"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q missing from\n%s", want, text)
		}
	}
	if strings.Contains(text, "forged") {
		t.Errorf("a control character's value shown:\n%s", text)
	}
	rows, r := 0, d.Rect()
	for _, l := range d.Lines() {
		w := r.W - 4 - l.Indent
		switch {
		case l.Wrap:
			rows += len(core.WrapText(l.Text, w))
		case core.DisplayWidth(l.Text) > w:
			t.Errorf("clipped: %q", l.Text)
		default:
			rows++
		}
	}
	if rows > r.H-6 {
		t.Errorf("%d rows in a dialog of height %d", rows, r.H)
	}

	// No store: no store row; a store without a line: no ":0".
	for _, c := range []struct{ store, path, want string }{
		{"", "", ""},
		{"pgms", se.StorePath, "store: pgms " + se.StorePath},
	} {
		se.Store, se.StorePath, se.StoreLine = c.store, c.path, 0
		d.ShowError("h", se)
		var got []string
		for _, l := range d.Lines() {
			if strings.HasPrefix(l.Text, "store") || strings.HasSuffix(l.Text, ":0") || strings.Contains(l.Text, "line 0") {
				got = append(got, l.Text)
			}
		}
		if want := slices.DeleteFunc([]string{c.want}, func(s string) bool { return s == "" }); !slices.Equal(got, want) {
			t.Errorf("store %q: rows %q, want %q", c.store, got, want)
		}
	}
}

// The report is pinned when the dialog opens: later attempts, traced, do
// not change what is saved.
func TestSaveDiagnosticsAfterLaterAttempts(t *testing.T) {
	a, _ := newConnectApp(t)
	stub := &sshtest.PGStub{Script: sshtest.PGFail}
	t.Cleanup(stub.Close)
	f := newSSHFixture(t, stub.Serve, true, "")
	d := sshFailure(t, a, f.draft)
	want := strings.Join(d.report, "\n") + "\n"
	c := f.draft
	c.RecordID, c.SSHState = "later", config.SSHStateValid
	for range 3 {
		if _, err := db.ConnectSSH(t.Context(), c, db.RoleQuery, db.SSHSecrets{}); err == nil {
			t.Fatal("a later attempt connected")
		}
	}
	if got := saveDiagnostics(t, a, d); got != want {
		t.Errorf("saved\n%s\nwant\n%s", got, want)
	}
}

// Each failure class, saved and read back: the report names the dialog's
// attempt and holds its fail line.
func TestSSHTracePhasesPerFailureClass(t *testing.T) {
	t.Run("report", func(t *testing.T) {
		for _, c := range []struct {
			name, phase, reason string
			fixture             func(t *testing.T) config.Connection
		}{
			{"tcp_refused", "tcp", db.ReasonUnreachable, func(t *testing.T) config.Connection {
				c := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "").draft
				c.SSH.Port = closedPort(t)
				return c
			}},
			{"hostkey_mismatch", "hostkey", db.ReasonHostKeyMismatch, func(t *testing.T) config.Connection {
				f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
				f.hostKey = otherKey(t)
				f.pin(t)
				return f.draft
			}},
			{"auth", "auth", db.ReasonAuthFailed, func(t *testing.T) config.Connection {
				c := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "").draft
				c.SSH.User = "nobody"
				return c
			}},
			{"channel", "channel", db.ReasonForwardingRefused, func(t *testing.T) config.Connection {
				return newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "", func(s *sshtest.Server) { s.Faults.Reject = ssh.Prohibited }).draft
			}},
			{"pg_auth", "pg", db.ReasonPGAuth, func(t *testing.T) config.Connection {
				stub := &sshtest.PGStub{Script: sshtest.PGFail}
				t.Cleanup(stub.Close)
				return newSSHFixture(t, stub.Serve, true, "").draft
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				a, _ := newConnectApp(t)
				d := sshFailure(t, a, c.fixture(t))
				id := d.attempt
				got := saveDiagnostics(t, a, d)
				if !strings.HasPrefix(got, "pgMS SSH diagnostics — attempt "+id+" — ") ||
					!strings.Contains(got, "ssh: attempt="+id+" phase="+c.phase+" result=fail ") || !strings.Contains(got, " reason="+c.reason) {
					t.Errorf("report:\n%s", got)
				}
			})
		}
	})
}

func otherKey(t *testing.T) ssh.PublicKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s.PublicKey()
}

// The status line, the dialog and the saved report's header name the last
// channel attempt, the one the log traced.
func TestSSHChannelAttemptIDMatches(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, _ := newConnectApp(t)
		e := newEgressApp(t, a)
		stub := &sshtest.PGStub{Script: sshtest.PGFail}
		t.Cleanup(stub.Close)
		d := sshFailure(t, a, newSSHFixture(t, stub.Serve, true, "").draft)
		ids := channelIDs(e.log.String())
		if len(ids) == 0 {
			t.Fatalf("no channel traced:\n%s", e.log)
		}
		id := ids[len(ids)-1]
		if !strings.Contains(a.statusText, "attempt="+id) || !strings.Contains(sshErrorText(d), "Attempt "+id) {
			t.Errorf("status %q, dialog:\n%s; want %s", a.statusText, sshErrorText(d), id)
		}
		if got := saveDiagnostics(t, a, d); !strings.HasPrefix(got, "pgMS SSH diagnostics — attempt "+id+" — ") {
			t.Errorf("report:\n%s", got)
		}
	})
}

// The bastion's banner and refusal message reach no status line, dialog
// line or saved report.
func TestSSHErrorRenderingBoundary(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, _ := newConnectApp(t)
		e := newEgressApp(t, a)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "", func(s *sshtest.Server) {
			s.Faults = sshtest.Faults{Reject: ssh.Prohibited, RejectMessage: "refused " + canary, Banner: "banner " + canary}
		})
		d := sshFailure(t, a, f.draft)
		noCanary(t, append(e.texts(), sshErrorText(d), saveDiagnostics(t, a, d))...)
	})
}

// A pgMS pin refusal's dialog shows the ssh-keygen -R remedy for the store.
func TestHostKeyMismatchHintRendering(t *testing.T) {
	t.Run("dialog", func(t *testing.T) {
		a, _ := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
		line := knownhosts.Line([]string{knownhosts.Normalize(f.addr)}, otherKey(t)) + "\n"
		store := filepath.Join(config.ConfigDir(), "known_hosts")
		os.MkdirAll(filepath.Dir(store), 0o700)
		if err := os.WriteFile(store, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := sshErrorText(sshFailure(t, a, f.draft)); !strings.Contains(got, "ssh-keygen -R ") || !strings.Contains(got, store) {
			t.Errorf("dialog:\n%s", got)
		}
	})
}

// Case h: A refused TLS, B's open rejected after the deadline. The dialog
// and the saved report's name are B's timeout on the channel.
func TestPooledDialTimeoutClassification(t *testing.T) {
	t.Run("h_tui", func(t *testing.T) {
		scratchConfigHome(t)
		a := newEgressApp(t, nil)
		stub := &sshtest.PGStub{}
		t.Cleanup(stub.Close)
		f := newSSHFixture(t, stub.Serve, true, "", func(s *sshtest.Server) { s.Faults.LateReject = 1500 * time.Millisecond })
		c := f.draft
		c.RecordID, c.SSHState = "h", config.SSHStateValid
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		_, err := db.ConnectSSH(ctx, c, db.RoleQuery, db.SSHSecrets{})
		cancel()
		ids := channelIDs(a.log.String())
		if len(ids) != 2 {
			t.Fatalf("channels %v, err %v", ids, err)
		}
		a.reportConnectError(connectTarget(c), err, true)
		d := a.sshErrorDialog()
		if !d.Visible() || !strings.Contains(sshErrorText(d), "Attempt "+ids[1]) {
			t.Fatalf("dialog:\n%s", sshErrorText(d))
		}
		name := pressSave(t, a.App, d)
		if name != "pgms-ssh-"+ids[1]+".txt" {
			t.Errorf("name %q", name)
		}
		path := filepath.Join(t.TempDir(), name)
		saveTo(t, a.App, path, false)
		b, _ := os.ReadFile(path)
		if got := string(b); !strings.Contains(got, "ssh: attempt="+ids[1]+" phase=channel result=fail ") || !strings.Contains(got, " reason="+db.ReasonTimeout) {
			t.Errorf("report:\n%s", got)
		}
	})
}

// A provisional error shows the fixed text: no attempt, no Save
// diagnostics….
func TestProvisionalSSHErrorNeverReported(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a := newTestApp()
		a.reportConnectError("bastion", &db.SSHError{Reason: db.ReasonTimeout, AttemptID: "0123abcd"}, true)
		d := a.sshErrorDialog()
		got := sshErrorText(d)
		if !d.Visible() || !strings.Contains(got, "The SSH connection attempt did not complete.") || strings.Contains(got, "0123abcd") ||
			!slices.Equal(d.Buttons(), []string{"OK"}) {
			t.Errorf("dialog %v:\n%s", d.Buttons(), got)
		}
	})
}

// A startup refused after a TLS channel and a plain one reports the last.
func TestPGStartupFailureAfterMultipleChannelAttempts(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, _ := newConnectApp(t)
		e := newEgressApp(t, a)
		stub := &sshtest.PGStub{Script: sshtest.PGFail}
		t.Cleanup(stub.Close)
		d := sshFailure(t, a, newSSHFixture(t, stub.Serve, true, "").draft)
		ids := channelIDs(e.log.String())
		if len(ids) != 2 || d.attempt != ids[1] || !strings.Contains(sshErrorText(d), "Attempt "+ids[1]) {
			t.Fatalf("channels %v, dialog:\n%s", ids, sshErrorText(d))
		}
		if !strings.Contains(e.log.String(), "ssh: attempt="+ids[0]+" phase=pg result=fail") {
			t.Errorf("the first channel's line:\n%s", e.log)
		}
	})
}

// linkTo makes link a symlink to target or, where symlinks need a privilege
// (Windows), a junction to target's directory.
func linkTo(t *testing.T, target, link string) {
	t.Helper()
	if os.Symlink(target, link) == nil {
		return
	}
	if runtime.GOOS != "windows" {
		t.Fatal("no symlink")
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, filepath.Dir(target)).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
}
