package tui

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/db/sshtest"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/dialogs"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/widgets"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// sshDraft is an SSH profile no test dials.
func sshDraft(t *testing.T) config.Connection {
	return config.Connection{AuthMethod: config.AuthPassword, Host: "db.internal", Port: 5432, Database: "sales",
		User: "app", SSLMode: pgmo.SSLModeVerifyFull, SSH: &config.SSHSettings{Host: "bastion.example.com", User: "jump",
			Auth: config.SSHAuthKey, KeyFile: filepath.Join(t.TempDir(), "id_ed25519")}}
}

// pickSaved saves c as an SSH profile (dbPass remembered, if any) and picks
// it from History, its route authorized.
func pickSaved(t *testing.T, a *App, d *ConnectDialog, c config.Connection, dbPass string) {
	t.Helper()
	var h *config.SecretHolder
	if dbPass != "" {
		h = config.NewSecret(config.SecretDBPassword, []byte(dbPass), true)
	}
	rec, err := a.cfg.AddSSH(c, h, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.saveConfig(a.logSaveError)
	waitForSaves(t, a)
	pickRecord(t, d, rec.RecordID)
}

func pickRecord(t *testing.T, d *ConnectDialog, id string) {
	t.Helper()
	d.Show()
	d.applyHistory(slices.IndexFunc(d.historyConns, func(c config.Connection) bool { return c.RecordID == id }))
	if d.sshRec == nil || d.sshRec.SSHState != config.SSHStateValid {
		t.Fatalf("picked %+v, want an authorized SSH profile", d.sshRec)
	}
}

// tick clicks cb as the user does, its OnChange run.
func tick(cb *widgets.CheckBox) {
	cb.Focus(true)
	cb.HandleKey(key(tcell.KeyEnter))
	cb.Focus(false)
}

func shown(f *propsheet.Form, r propsheet.Row) bool { return slices.Contains(f.Rows(), r) }

// noContact checks the bastion saw no connection attempt get as far as
// authentication or a database dial.
func noContact(t *testing.T, f *sshFixture) {
	t.Helper()
	if c := f.srv.Counts(); c.AuthRequested || c.PGDials != 0 {
		t.Errorf("the bastion was contacted: %+v", c)
	}
}

func alertText(a *App) string {
	if d := a.alertDialog(); d.Visible() {
		return d.Message()
	}
	return ""
}

func statusLines(a *App) string { return strings.Join(a.statusHistoryDialog.Lines(), "\n") }

// A draft the validator refuses is named in an alert at Connect: nothing is
// saved or dialled.
func TestConnectDialogSSHSubmitErrors(t *testing.T) {
	for _, c := range []struct {
		name, want string
		edit       func(*ConnectDialog)
	}{
		{"ssh_host", "SSH Host is required", func(d *ConnectDialog) { d.fSSHHost.SetValue("") }},
		{"ssh_user", "SSH User is required", func(d *ConnectDialog) { d.fSSHUser.SetValue("") }},
		{"ssh_port", "SSH port", func(d *ConnectDialog) { d.fSSHPort.SetValue("x") }},
		{"key_file", "Key file is required", func(d *ConnectDialog) { d.fKeyFile.SetValue("") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, d := newConnectApp(t)
			f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
			d.Show()
			d.PreFill(&f.draft)
			c.edit(d)
			d.connectFromForm()
			if got := alertText(a); !strings.HasPrefix(got, "Cannot connect: ") || !strings.Contains(got, c.want) {
				t.Errorf("alert %q, want %q", got, c.want)
			}
			if d.connecting || len(a.cfg.MatchByHost("")) != 0 {
				t.Errorf("connecting %v, saved %+v", d.connecting, a.cfg.MatchByHost(""))
			}
			noContact(t, f)
		})
	}
}

// Only the method's rows show; a hidden row keeps no secret.
func TestSSHPageHiddenRows(t *testing.T) {
	_, d := newConnectApp(t)
	d.Show()
	p := d.sshPage
	if shown(p, d.fieldRow(d.fSSHHost)) {
		t.Fatal("a direct entry shows the SSH rows")
	}
	tick(d.cbSSH)
	for _, r := range []propsheet.Row{d.fieldRow(d.fSSHHost), d.fieldRow(d.fSSHPort), d.fieldRow(d.fSSHUser), d.fieldRow(d.ddSSHAuth), d.keyFileRow, d.fieldRow(d.fPassphrase), d.fieldRow(d.cbRememberPhrase)} {
		if !shown(p, r) {
			t.Errorf("key file method hides %T", r)
		}
	}
	if shown(p, d.fieldRow(d.fSSHPassword)) {
		t.Error("key file method shows SSH Password")
	}
	d.fPassphrase.SetValue("phrase")
	d.cbRememberPhrase.SetChecked(true)
	d.sshAuthChoice.Select(config.SSHAuthPassword)
	d.afterInput(d.focusedWidget())
	if shown(p, d.keyFileRow) || shown(p, d.fieldRow(d.fPassphrase)) || !shown(p, d.fieldRow(d.fSSHPassword)) {
		t.Error("password method rows wrong")
	}
	if d.fPassphrase.Value() != "" || d.cbRememberPhrase.Checked() {
		t.Error("the hidden passphrase kept its value")
	}
	d.fSSHPassword.SetValue("pw")
	d.cbRememberSSHPass.SetChecked(true)
	tick(d.cbSSH)
	if shown(p, d.fieldRow(d.fSSHHost)) || d.fSSHPassword.Value() != "" || d.cbRememberSSHPass.Checked() {
		t.Error("unticked: SSH rows shown or the SSH password kept")
	}
	tick(d.cbSSH)
	if runtime.GOOS == "windows" && (slices.Contains(sshAuthMethods(), config.SSHAuthAgent) || statusOf(d) != sshNoAgentNote) {
		t.Error("Windows offers agent authentication")
	}
}

func statusOf(d *ConnectDialog) string { return d.sshNote.Text() }

// Editing a route field starts a new draft; unticking leaves a direct
// entry; ticking again starts a fresh SSH draft.
func TestSSHDraftTransitions(t *testing.T) {
	a, d := newConnectApp(t)
	pickSaved(t, a, d, sshDraft(t), "")
	id := d.sshRec.RecordID
	opts := func() config.Connection {
		o, err := d.currentOptions()
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	d.fDatabase.SetValue("other")
	if opts().RecordID != id {
		t.Error("a database change left the authorized route")
	}
	d.fSSHHost.SetValue("other.example.com")
	if o := opts(); o.RecordID != "" || o.SSHState != "" {
		t.Errorf("an edited route kept %q, %q", o.RecordID, o.SSHState)
	}
	d.fSSHHost.SetValue("bastion.example.com")
	if opts().RecordID != id {
		t.Error("the restored route is not the record's")
	}
	tick(d.cbSSH)
	if o := opts(); o.SSH != nil || o.RecordID != "" {
		t.Errorf("unticked: %+v", o)
	}
	d.setSSLMode(pgmo.SSLModePrefer)
	tick(d.cbSSH)
	if o := opts(); o.SSH == nil || o.RecordID != "" || o.SSLMode != pgmo.SSLModeVerifyFull {
		t.Errorf("ticked again: %+v", o)
	}
}

// A service in a pasted string is refused in SSH mode, the draft unchanged;
// a successful paste changes the PostgreSQL fields only.
func TestPasteKeepsSSHFields(t *testing.T) {
	_, d := newConnectApp(t)
	c := sshDraft(t)
	c.SSH.Port = 2222
	d.Show()
	d.PreFill(&c)
	d.fPassphrase.SetValue("phrase")
	d.cbRememberPhrase.SetChecked(true)
	before, _ := d.currentOptions()
	for _, s := range []string{"service=prod host=h", "service='' host=h", "postgres://h/db?service="} {
		if err := d.applyConnString(s); err == nil {
			t.Errorf("%q pasted", s)
		}
		if after, _ := d.currentOptions(); !reflect.DeepEqual(after, before) {
			t.Errorf("%q changed the draft: %+v", s, after)
		}
	}
	if err := d.applyConnString("host=h2 port=6000 dbname=d2 user=u2 sslmode=verify-full"); err != nil {
		t.Fatal(err)
	}
	after, _ := d.currentOptions()
	if after.Host != "h2" || after.Port != 6000 || after.Database != "d2" || after.User != "u2" {
		t.Errorf("pasted %+v", after)
	}
	if !d.cbSSH.Checked() || *after.SSH != *before.SSH || d.fPassphrase.Value() != "phrase" || !d.cbRememberPhrase.Checked() {
		t.Errorf("the paste changed the SSH fields: %+v", after.SSH)
	}
}

// A new SSH draft defaults to verify-full; a lower mode shows the warning
// beside SSL Mode.
func TestSSHNewProfileDefaultsVerifyFull(t *testing.T) {
	_, d := newConnectApp(t)
	d.Show()
	d.setSSLMode(pgmo.SSLModePrefer)
	tick(d.cbSSH)
	if o, _ := d.currentOptions(); o.SSLMode != pgmo.SSLModeVerifyFull || o.Service != "" {
		t.Fatalf("new draft %q, service %q", o.SSLMode, o.Service)
	}
	if shown(d.properties, d.sshTLSWarn) {
		t.Error("verify-full shows the TLS warning")
	}
	d.focusWidget(d.ddSSLMode)
	for _, k := range []tcell.Key{tcell.KeyF4, tcell.KeyUp, tcell.KeyUp, tcell.KeyUp, tcell.KeyEnter} {
		d.HandleKey(key(k))
	}
	if d.sslMode() != pgmo.SSLModePrefer {
		t.Fatalf("picked %q", d.sslMode())
	}
	if !shown(d.properties, d.sshTLSWarn) || d.sshTLSWarn.Text() != sshTLSWarning {
		t.Errorf("prefer: warning %q", d.sshTLSWarn.Text())
	}
}

// Submitted from the SSH Tunnel page, a mode below verify-full warns on the
// status line and the connect proceeds.
func TestSSHSubmitTLSWarningFromSSHPage(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	d.Show()
	d.PreFill(&f.draft)
	d.setTab(connectTabSSH)
	d.connectFromForm()
	if a.statusText != "Warning: "+sshTLSWarning {
		t.Errorf("status line %q while connecting", a.statusText)
	}
	waitConnect(t, a, d)
	if len(a.connections) != 1 {
		t.Fatalf("not connected: %s", a.statusText)
	}
	if !strings.Contains(statusLines(a), "Warning: "+sshTLSWarning) {
		t.Errorf("no TLS warning:\n%s", statusLines(a))
	}
	// From Properties the page's own warning row shows it: no status line.
	a, d = newConnectApp(t)
	f.pin(t)
	d.Show()
	d.PreFill(&f.draft)
	d.setTab(connectTabProperties)
	d.connectFromForm()
	waitConnect(t, a, d)
	if len(a.connections) != 1 || strings.Contains(statusLines(a), sshTLSWarning) {
		t.Errorf("Properties: connections %d, status lines:\n%s", len(a.connections), statusLines(a))
	}
}

// An SSH connection's labels are a direct one's: no route, SSH user or key
// file (D159).
func TestSSHLabelsNoRoute(t *testing.T) {
	c := sshDraft(t)
	direct := c
	direct.SSH = nil
	for _, w := range []int{0, historyLabelWidth, 20} {
		if l := connectionLabel(c, w); l != connectionLabel(direct, w) {
			t.Errorf("width %d: %q", w, l)
		}
	}

	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	submitDraft(d, f.draft)
	waitConnect(t, a, d)
	if len(a.connections) != 1 {
		t.Fatalf("not connected: %s", a.statusText)
	}
	sc := a.connections[0]
	if h := connectionHeader(a, sc).Instance; strings.Contains(h, sc.Opts.SSH.Host) {
		t.Errorf("header %q", h)
	}
	a.draw()
	if s := screenText(screenOf(a), 40); strings.Contains(s, " via ") || strings.Contains(s, f.draft.SSH.KeyFile) {
		t.Errorf("screen:\n%s", s)
	}
}

// The copied string of an authorized route shows the default ports for
// blank fields, without filling them.
func TestSSHPreviewCopyDefaults(t *testing.T) {
	a, d := newConnectApp(t)
	pickSaved(t, a, d, sshDraft(t), "")
	d.fPort.SetValue("")
	d.fSSHPort.SetValue("")
	d.refreshConnStr()
	if s := d.fConnStr.Text(); !strings.Contains(s, "port=5432") || !strings.Contains(s, "host=db.internal") || strings.Contains(s, "bastion") {
		t.Errorf("preview %q", s)
	}
	if n := d.connStrNote.Text(); !strings.Contains(n, sshConnStrNote) || !strings.Contains(n, "bastion.example.com:22") {
		t.Errorf("note %q", n)
	}
	if d.fPort.Value() != "" || d.fSSHPort.Value() != "" {
		t.Error("the preview filled the ports")
	}
}

// History fills the saved password into its masked field, as a direct
// profile does; the preview and the screen never show it, and no
// PGPASSWORD or password note is read.
func TestSSHPreviewNoCredentialRead(t *testing.T) {
	a, d := newConnectApp(t)
	t.Setenv("PGPASSWORD", "env-"+canary)
	pickSaved(t, a, d, sshDraft(t), "saved-"+canary)
	if d.fPassword.Value() != "saved-"+canary {
		t.Errorf("password field %q", d.fPassword.Value())
	}
	d.setTab(connectTabString)
	a.draw()
	if d.fConnStr.Text() == "" || d.passwordNote.Text() != "" {
		t.Errorf("preview %q, note %q", d.fConnStr.Text(), d.passwordNote.Text())
	}
	noCanary(t, d.fConnStr.Text(), screenText(screenOf(a), 40))
}

func TestSSHProfileValidationAtSaveLoadAndDial(t *testing.T) {
	t.Run("submit", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		c := f.draft
		c.Host = "db1,db2"
		submitDraft(d, c)
		if got := alertText(a); !strings.Contains(got, "SSH settings invalid") {
			t.Errorf("alert %q", got)
		}
		if len(a.cfg.MatchByHost("")) != 0 {
			t.Error("an invalid profile was saved")
		}
		noContact(t, f)
	})
}

func TestSSHProfileHostRejectsEmbeddedPort(t *testing.T) {
	t.Run("submit", func(t *testing.T) {
		for _, edit := range []func(*config.Connection){
			func(c *config.Connection) { c.Host = "db.internal:6000" },
			func(c *config.Connection) { c.SSH.Host = "bastion:22" },
		} {
			a, d := newConnectApp(t)
			f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
			c := f.draft
			ssh := *c.SSH
			c.SSH = &ssh
			edit(&c)
			submitDraft(d, c)
			if got := alertText(a); !strings.Contains(got, "Host") {
				t.Errorf("alert %q", got)
			}
			noContact(t, f)
		}
	})
}

func TestSSHProfileIPv6HostNormalized(t *testing.T) {
	t.Run("preview", func(t *testing.T) {
		a, d := newConnectApp(t)
		c := sshDraft(t)
		c.Host, c.SSH.Host = "2001:DB8::0:1", "FE80::0:1"
		pickSaved(t, a, d, c, "")
		d.fHost.SetValue("2001:DB8::0:1")
		d.refreshConnStr()
		if s := d.fConnStr.Text(); !strings.Contains(s, "2001:db8::1") {
			t.Errorf("preview %q", s)
		}
		if n := d.connStrNote.Text(); !strings.Contains(n, "[fe80::1]:22") {
			t.Errorf("note %q", n)
		}
	})
}

// PG* variables fill nothing the route sets; blank ports are 5432 and 22.
func TestSSHSubmitDefaultsAndEnvironmentPrecedence(t *testing.T) {
	env := func(t *testing.T) {
		for k, v := range map[string]string{"PGHOST": "evil", "PGPORT": "1", "PGUSER": "evil", "PGSSLMODE": "disable"} {
			t.Setenv(k, v)
		}
	}
	t.Run("preview", func(t *testing.T) {
		a, d := newConnectApp(t)
		env(t)
		pickSaved(t, a, d, sshDraft(t), "")
		d.fPort.SetValue("")
		d.refreshConnStr()
		s := d.fConnStr.Text()
		for _, want := range []string{"host=db.internal", "port=5432", "user=app", "sslmode=verify-full"} {
			if !strings.Contains(s, want) {
				t.Errorf("preview %q lacks %s", s, want)
			}
		}
		if strings.Contains(s, "evil") || strings.Contains(s, "disable") {
			t.Errorf("preview %q took the environment", s)
		}
	})
	t.Run("submit", func(t *testing.T) {
		a, d := newConnectApp(t)
		env(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		c := f.draft
		c.Port = 0
		submitDraft(d, c)
		waitConnect(t, a, d)
		if len(a.connections) != 1 {
			t.Fatalf("not connected: %s", a.statusText)
		}
		if o := a.connections[0].Opts; o.Host != "db.internal" || o.Port != 5432 || o.User != "pg" || o.SSH.User != "u" {
			t.Errorf("dialled %+v", o)
		}
	})
}

// Nothing resolves the ambient TLS (service file, PGSSLROOTCERT) before an
// authorized submit, nor when a saved seal fails: PGSSLROOTCERT=system with
// prefer is refused only once the submit resolves it.
func TestSSHPreSubmitNoServiceRead(t *testing.T) {
	t.Run("pre_submit", func(t *testing.T) {
		a, d := newConnectApp(t)
		d.Show()
		t.Setenv("PGSERVICE", "svc")
		t.Setenv("PGSERVICEFILE", t.TempDir()) // a directory: any read fails
		t.Setenv("PGSSLROOTCERT", "system")
		c := sshDraft(t)
		c.SSLMode = pgmo.SSLModePrefer
		d.PreFill(&c)
		d.setTab(connectTabString)
		d.setTab(connectTabProperties)
		a.draw()
		if d.sshTLSWarn.Text() != sshTLSWarning || strings.Contains(statusLines(a), "ervice file") {
			t.Errorf("warning %q; status:\n%s", d.sshTLSWarn.Text(), statusLines(a))
		}
	})
	submit := func(t *testing.T, tamper bool) (*App, *ConnectDialog, *sshFixture) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		c := f.draft
		c.SSLMode = pgmo.SSLModePrefer
		pickSaved(t, a, d, c, "saved")
		if tamper {
			sealSwap(t)
			a.cfg = config.Load()
			pickRecord(t, d, d.sshRec.RecordID)
		}
		t.Setenv("PGSSLROOTCERT", "system")
		d.connectFromForm()
		waitConnect(t, a, d)
		return a, d, f
	}
	t.Run("seal_fails", func(t *testing.T) {
		a, d, f := submit(t, true)
		if !strings.HasPrefix(a.statusText, "Cannot connect: the saved credentials do not open") || d.sshTLSWarn.Text() != sshTLSWarning {
			t.Errorf("status %q, warning %q", a.statusText, d.sshTLSWarn.Text())
		}
		noContact(t, f)
	})
	t.Run("submit", func(t *testing.T) {
		a, d, f := submit(t, false)
		want := "sslrootcert=system from PGSSLROOTCERT requires SSL Mode verify-full"
		if !strings.Contains(a.statusText, want) || !strings.Contains(d.sshTLSWarn.Text(), want) {
			t.Errorf("status %q, field %q", a.statusText, d.sshTLSWarn.Text())
		}
		noContact(t, f)
	})
}

// sealSwap replaces the saved profile's password seal with its route_auth
// seal, which opens for no secret.
func sealSwap(t *testing.T) {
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
	rec := f["connections"].([]any)[0].(map[string]any)
	rec["password"] = rec["route_auth"]
	if b, err = json.Marshal(f); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAmbientPGServiceFillsUnsetOnly(t *testing.T) {
	t.Run("system_rootcert_tui", func(t *testing.T) {
		for _, page := range []int{connectTabProperties, connectTabSSH} {
			systemRootCertRefused(t, page)
		}
	})
}

// systemRootCertRefused submits a prefer draft from page under
// PGSSLROOTCERT=system: an SSL Mode error, never the weak-TLS warning, and
// no dial.
func systemRootCertRefused(t *testing.T, page int) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	t.Setenv("PGSSLROOTCERT", "system")
	d.Show()
	d.PreFill(&f.draft)
	d.setTab(page)
	d.connectFromForm()
	waitConnect(t, a, d)
	want := "sslrootcert=system from PGSSLROOTCERT requires SSL Mode verify-full, not prefer"
	if d.sshTLSWarn.Text() != want || d.focusedWidget() != focusable(d.ddSSLMode) {
		t.Errorf("page %d: SSL Mode error %q, focus %T", page, d.sshTLSWarn.Text(), d.focusedWidget())
	}
	if strings.Contains(statusLines(a), "Warning: ") || alertText(a) != "" {
		t.Errorf("page %d: warned or alerted:\n%s\n%s", page, statusLines(a), alertText(a))
	}
	noContact(t, f)
}

// A service stub pgMS cannot make is a status-line error naming the file:
// no dial, no alert. The failure is injected twice over: the config directory
// is a file, and the service name holds a line break no stub can carry.
func TestSSHServiceStubFailure(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
		if err := os.WriteFile(config.ConfigDir(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		svc := filepath.Join(t.TempDir(), "pg_service.conf")
		if err := os.WriteFile(svc, []byte("[svc\rx]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PGSERVICEFILE", svc)
		t.Setenv("PGSERVICE", "svc\rx")
		c := f.draft
		c.SSLMode = pgmo.SSLModeVerifyFull
		submitDraft(d, c)
		waitConnect(t, a, d)
		if want := "Cannot connect: pgMS could not prepare its copy of the service file " + config.ServiceFile(); a.statusText != want {
			t.Errorf("status %q, want %q", a.statusText, want)
		}
		if alertText(a) != "" {
			t.Errorf("alert %q", alertText(a))
		}
		noContact(t, f)
	})
}

// A bastion that never answers the first auth request holds the attempt
// until Cancel, which ends it.
func TestSSHStallAwaitingNoneReply(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "", func(s *sshtest.Server) {
			s.Faults.Stall = sshtest.StallNoneReply
		})
		submitDraft(d, f.draft)
		drainUntil(t, a, func() bool { return f.srv.Counts().AuthRequested }, "the auth request")
		if !d.connecting {
			t.Fatal("the stalled attempt ended")
		}
		d.ButtonGroup().Run(connectBtnCancel)
		drainUntil(t, a, func() bool { return strings.HasPrefix(a.statusText, "Cancelled connecting") }, "the cancel")
		if len(a.connections) != 0 || f.srv.Counts().PGDials != 0 || alertText(a) != "" {
			t.Errorf("connections %d, counts %+v, alert %q", len(a.connections), f.srv.Counts(), alertText(a))
		}
	})
}

// focusSSH puts focus on f of the SSH Tunnel page.
func focusSSH(d *ConnectDialog, f propsheet.Field) {
	d.setTab(connectTabSSH)
	d.sshPage.FocusField(f)
	d.setFocus(dialogs.IndexOfFocusable(d.focusable, d.tabs))
}

// The SSH Authentication list lays the page out once it closes, picked by
// keys or the mouse.
func TestSSHAuthPickLaysOutRows(t *testing.T) {
	for _, name := range []string{"keys", "mouse"} {
		t.Run(name, func(t *testing.T) {
			a, d := newConnectApp(t)
			d.Show()
			tick(d.cbSSH)
			focusSSH(d, d.ddSSHAuth)
			d.Draw(a.screen)
			if name == "keys" {
				for _, k := range []tcell.Key{tcell.KeyF4, tcell.KeyDown, tcell.KeyEnter} {
					d.HandleKey(tcell.NewEventKey(k, "", 0))
				}
			} else {
				click := func(x, y int) {
					d.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, 0))
					d.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, 0))
					d.Draw(a.screen)
				}
				r := d.ddSSHAuth.Bounds()
				x := r.X + core.DisplayWidth(d.ddSSHAuth.Label()) + 2
				click(x, r.Y)
				click(x, r.Y+1+slices.Index(sshAuthMethods(), config.SSHAuthPassword))
			}
			p := d.sshPage
			if d.ddSSHAuth.OverlayActive() || d.sshAuth() != config.SSHAuthPassword {
				t.Fatalf("open %v, auth %v", d.ddSSHAuth.OverlayActive(), d.sshAuth())
			}
			if !shown(p, d.fieldRow(d.fSSHPassword)) || shown(p, d.keyFileRow) || shown(p, d.fieldRow(d.fPassphrase)) {
				t.Error("the page kept the key file rows")
			}
		})
	}
}

// passwordAuth is c with SSH password authentication.
func passwordAuth(c config.Connection) config.Connection {
	s := *c.SSH
	s.Auth, s.KeyFile = config.SSHAuthPassword, ""
	c.SSH = &s
	return c
}

// A password profile with no SSH password saved connects with the one
// typed; a success saves both Remember boxes and the database.
func TestSSHSavedRecordSubmitSaves(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "", func(s *sshtest.Server) { s.Password = "pwB" })
	pickSaved(t, a, d, passwordAuth(f.draft), "pw")
	id := d.sshRec.RecordID
	connect := func() {
		t.Helper()
		d.connectFromForm()
		waitConnect(t, a, d)
		if d.Visible() {
			t.Fatalf("not connected: %s %s", a.statusText, alertText(a))
		}
		waitForSaves(t, a)
	}
	saved := func() (config.SSHSeals, string) {
		s, _ := a.cfg.SSHSealsOf(id)
		i := slices.IndexFunc(a.cfg.MatchByHost(""), func(c config.Connection) bool { return c.RecordID == id })
		return s, a.cfg.MatchByHost("")[i].Database
	}
	d.connectFromForm()
	if !strings.Contains(a.statusText, "SSH password") || d.connecting {
		t.Fatalf("no SSH password: status %q, connecting %v", a.statusText, d.connecting)
	}
	d.fSSHPassword.SetValue("pwB")
	d.cbRememberSSHPass.SetChecked(true)
	d.fDatabase.SetValue("other")
	connect()
	if s, db := saved(); s.SSHSecret == "" || s.Password == "" || db != "other" {
		t.Errorf("after the first connect: ssh seal %v, db seal %v, database %q", s.SSHSecret != "", s.Password != "", db)
	}
	pickRecord(t, d, id)
	if !d.cbRememberSSHPass.Checked() || !d.cbRemember.Checked() {
		t.Fatal("a saved secret's Remember box is unticked")
	}
	tick(d.cbRememberSSHPass)
	tick(d.cbRemember)
	connect()
	if s, _ := saved(); s.SSHSecret != "" || s.Password != "" {
		t.Errorf("unticked: ssh seal %v, db seal %v", s.SSHSecret != "", s.Password != "")
	}
}

// Picking another saved profile drops what was typed for the first: B's
// bastion gets B's saved password, never A's typed one.
func TestSSHPickDropsTypedSecret(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "", func(s *sshtest.Server) { s.Password = "pwB" })
	b, err := a.cfg.AddSSH(passwordAuth(f.draft), config.NewSecret(config.SecretDBPassword, []byte("pw"), true),
		config.NewSecret(config.SecretSSHPassword, []byte("pwB"), true))
	if err != nil {
		t.Fatal(err)
	}
	pickSaved(t, a, d, passwordAuth(sshDraft(t)), "")
	d.fSSHPassword.SetValue("pwA")
	d.cbRememberSSHPass.SetChecked(true)
	pickRecord(t, d, b.RecordID)
	d.connectFromForm()
	waitConnect(t, a, d)
	if len(a.connections) != 1 || f.srv.Counts().Passwords != 1 {
		t.Errorf("connections %d, counts %+v: %s", len(a.connections), f.srv.Counts(), a.statusText)
	}
}

// Switching to Entra leaves no SSH secret to come back with the SSH page.
func TestSSHSecretsClearedOnEntra(t *testing.T) {
	_, d := newConnectApp(t)
	d.Show()
	tick(d.cbSSH)
	d.fPassphrase.SetValue("phrase")
	d.cbRememberPhrase.SetChecked(true)
	d.setAuthentication(config.AuthEntraMFA)
	d.setAuthentication(config.AuthPassword)
	if !d.sshOn() || d.fPassphrase.Value() != "" || d.cbRememberPhrase.Checked() {
		t.Errorf("ssh %v, passphrase kept %v, remember %v", d.sshOn(), d.fPassphrase.Value() != "", d.cbRememberPhrase.Checked())
	}
}

// A key file left over from the key method is not part of a password
// profile.
func TestSSHHiddenKeyFileIgnored(t *testing.T) {
	_, d := newConnectApp(t)
	c := sshDraft(t)
	d.Show()
	d.PreFill(&c)
	d.sshAuthChoice.Select(config.SSHAuthPassword)
	d.syncSSHRows()
	o, err := d.currentOptions()
	n := sshNormalized(o)
	if err != nil || o.SSH.KeyFile != "" || config.ValidateSSH(&n) != nil {
		t.Errorf("options %+v, %v, validate %v", o.SSH, err, config.ValidateSSH(&n))
	}
}

// Unticking Use SSH tunnel gives the direct entry back its SSL Mode and
// service list.
func TestSSHUntickRestoresDirect(t *testing.T) {
	_, d := newConnectApp(t)
	d.Show()
	d.setSSLMode(pgmo.SSLModeRequire)
	tick(d.cbSSH)
	tick(d.cbSSH)
	if d.sslMode() != pgmo.SSLModeRequire || !slices.Contains(d.ddService.Items(), "pg18") {
		t.Errorf("SSL Mode %q, services %q", d.sslMode(), d.ddService.Items())
	}
}

// The Host and Port fields reach the connection as typed: with SSH off as
// the direct target, with SSH on as the tunnel's destination, never 5432 or
// the SSH port in their place.
func TestSSHPortsReachTheirTargets(t *testing.T) {
	_, d := newConnectApp(t)
	d.Show()
	d.fHost.SetValue("127.0.0.1")
	d.fPort.SetValue("15432")
	tick(d.cbSSH)
	d.fHost.SetValue("postgres")
	d.fPort.SetValue("5432")
	d.fSSHHost.SetValue("127.0.0.1")
	d.fSSHPort.SetValue("2222")
	d.fSSHUser.SetValue("sshuser")
	opts, err := d.currentOptions()
	if err != nil || opts.SSH == nil {
		t.Fatalf("SSH options %+v, %v", opts.SSH, err)
	}
	if r := config.RouteOf(&opts); r.DBHost != "postgres" || r.DBPort != "5432" || r.SSHToken != "[127.0.0.1]:2222" {
		t.Errorf("route db %s:%s via %s", r.DBHost, r.DBPort, r.SSHToken)
	}
	tick(d.cbSSH)
	d.fHost.SetValue("127.0.0.1")
	d.fPort.SetValue("15432")
	opts, err = d.currentOptions()
	if err != nil || opts.SSH != nil || opts.Host != "127.0.0.1" || opts.Port != 15432 {
		t.Errorf("direct %s:%d SSH %v, %v", opts.Host, opts.Port, opts.SSH != nil, err)
	}
}

// A not-authorized or invalid record is locked: its route, endpoint and
// TLS fields refuse edits, SSH and Entra can't be left, and Connect
// refuses with no dial; New is the way out.
func TestSSHLockedRecord(t *testing.T) {
	for _, state := range []config.SSHState{config.SSHStateNotAuthorized, config.SSHStateInvalid} {
		t.Run(string(state), func(t *testing.T) {
			a, d := newConnectApp(t)
			f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
			c := f.draft
			c.RecordID, c.SSHState = "r1", state
			d.Show()
			d.PreFill(&c)
			note := statusOf(d)
			focusSSH(d, d.fSSHHost)
			d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "x", 0))
			tick(d.cbSSH)
			if d.fSSHHost.Value() != c.SSH.Host || statusOf(d) != note || !d.cbSSH.Checked() {
				t.Errorf("host %q, note %q→%q, SSH %v", d.fSSHHost.Value(), note, statusOf(d), d.cbSSH.Checked())
			}
			for _, w := range []interface{ Enabled() bool }{d.ddAuth, d.fHost, d.fPort, d.fUser, d.ddSSLMode, d.fRootCert} {
				if w.Enabled() {
					t.Errorf("%T enabled", w)
				}
			}
			if !d.fConnStr.ReadOnly() || !d.fExtraProps.ReadOnly() {
				t.Error("the connection string or Custom Properties is editable")
			}
			d.ButtonGroup().Run(connectBtnConnect)
			waitConnect(t, a, d)
			if len(a.connections) != 0 || a.statusText != "Cannot connect: "+note {
				t.Errorf("connections %d, status %q", len(a.connections), a.statusText)
			}
			noContact(t, f)
			d.ButtonGroup().Run(connectBtnNew)
			if !d.fSSHHost.Enabled() || !d.fHost.Enabled() || d.fConnStr.ReadOnly() {
				t.Error("New left the form locked")
			}
		})
	}
}

// Key File has a Browse button choosing a file on this machine.
func TestSSHKeyFileBrowse(t *testing.T) {
	a, d := newConnectApp(t)
	d.Show()
	tick(d.cbSSH)
	if !shown(d.sshPage, d.keyFileRow) {
		t.Fatal("no Key File row with Browse")
	}
	d.fPassphrase.SetValue("phrase")
	d.cbRememberPhrase.SetChecked(true)
	focusSSH(d, d.btnKeyFile)
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if !a.fileDialog().Visible() {
		t.Fatal("Browse did not open the file dialog")
	}
	path := filepath.Join(t.TempDir(), "id_rsa")
	a.fileDialog().OnChoose(path)
	if d.fKeyFile.Value() != path {
		t.Errorf("Key File %q", d.fKeyFile.Value())
	}
	// Another key: the old key's passphrase does not go with it.
	if d.fPassphrase.Value() != "" || d.cbRememberPhrase.Checked() {
		t.Errorf("passphrase kept %v, Remember %v", d.fPassphrase.Value() != "", d.cbRememberPhrase.Checked())
	}
	// The same key again keeps them.
	d.fPassphrase.SetValue("phrase")
	d.cbRememberPhrase.SetChecked(true)
	d.btnKeyFile.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	a.fileDialog().OnChoose(path)
	if d.fPassphrase.Value() != "phrase" || !d.cbRememberPhrase.Checked() {
		t.Errorf("same key: passphrase kept %v, Remember %v", d.fPassphrase.Value() != "", d.cbRememberPhrase.Checked())
	}
}

// A saved Agent record has no SSH secret holder: submitting it never
// dereferences one (it is refused or dialled, on Windows refused).
func TestSSHSavedAgentSubmit(t *testing.T) {
	// Offered, so the submit reaches its secret handling on every OS.
	defer func(v bool) { agentOffered = v }(agentOffered)
	agentOffered = true
	a, d := newConnectApp(t)
	c := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "").draft
	c.SSH.Auth, c.SSH.KeyFile = config.SSHAuthAgent, ""
	rec, err := a.cfg.AddSSH(c, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.saveConfig(a.logSaveError)
	waitForSaves(t, a)
	pickRecord(t, d, rec.RecordID)
	rec.SSHState = config.SSHStateValid
	d.submitSSH(rec)
	waitConnect(t, a, d)
	if len(a.connections) != 0 {
		t.Errorf("connected over an agent: %s", a.statusText)
	}
}

// Any edit of an SSH route field drops the SSH secrets typed for the old
// route and their Remember boxes.
func TestSSHRouteEditClearsSecrets(t *testing.T) {
	_, d := newConnectApp(t)
	for _, f := range []*widgets.InputField{d.fSSHHost, d.fSSHPort, d.fSSHUser, d.fKeyFile} {
		d.Show()
		c := sshDraft(t)
		d.PreFill(&c)
		d.fPassphrase.SetValue("phrase")
		d.cbRememberPhrase.SetChecked(true)
		d.fSSHPassword.SetValue("secret")
		d.cbRememberSSHPass.SetChecked(true)
		focusSSH(d, f)
		d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "1", 0))
		if d.fPassphrase.Value() != "" || d.cbRememberPhrase.Checked() || d.fSSHPassword.Value() != "" || d.cbRememberSSHPass.Checked() {
			t.Errorf("%s: an SSH secret survived the route edit", f.Label())
		}
	}
}

// A fresh draft is saved only by its first successful connect: a failed
// dial or a declined TOFU prompt leaves no record and no seal.
func TestSSHDraftUnsavedUntilSuccess(t *testing.T) {
	for _, name := range []string{"dial_fails", "tofu_declined"} {
		t.Run(name, func(t *testing.T) {
			a, d := newConnectApp(t)
			var f *sshFixture
			if name == "dial_fails" {
				f = newSSHFixture(t, func(c net.Conn) { c.Close() }, true, "")
			} else {
				f = newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
			}
			c := f.draft
			c.Password = "pw"
			d.Show()
			d.PreFill(&c)
			d.cbRemember.SetChecked(true)
			d.connectFromForm()
			waitConnect(t, a, d)
			if name == "tofu_declined" {
				if !a.confirmDialog().Visible() {
					t.Fatalf("no TOFU prompt: %q", a.statusText)
				}
				answerConfirm(t, a, false)
				waitConnect(t, a, d)
			}
			waitForSaves(t, a)
			if len(a.connections) != 0 {
				t.Fatal("the attempt connected")
			}
			for _, e := range a.cfg.Connections {
				if e.SSH != nil {
					t.Errorf("record kept: %+v", e)
				}
			}
			if strings.Contains(configFiles(t), f.draft.Host) {
				t.Error("a record or seal was written")
			}
		})
	}
}

// Browsing the open SSL Mode list across verify-full keeps it open: the TLS
// warning row follows once it closes.
func TestSSHSSLModeListStaysOpen(t *testing.T) {
	a, d := newConnectApp(t)
	d.Show()
	tick(d.cbSSH)
	d.focusWidget(d.ddSSLMode)
	d.Draw(a.screen)
	d.HandleKey(tcell.NewEventKey(tcell.KeyF4, "", 0))
	for i := range 5 {
		d.HandleKey(tcell.NewEventKey(tcell.KeyUp, "", 0))
		d.Draw(a.screen)
		if !d.ddSSLMode.OverlayActive() {
			t.Fatalf("Up %d closed the list", i+1)
		}
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if !slices.Contains(d.properties.Rows(), propsheet.Row(d.sshTLSWarn)) {
		t.Error("no TLS warning row after the list closed on a weak mode")
	}
}

// Unticking an SSH record picked from History restores the direct default,
// not an SSL Mode an earlier tick set aside.
func TestSSHUntickAfterHistoryPick(t *testing.T) {
	a, d := newConnectApp(t)
	d.Show()
	want := d.sslMode()
	d.setSSLMode(pgmo.SSLModeDisable)
	tick(d.cbSSH)
	tick(d.cbSSH)
	tick(d.cbSSH)
	pickSaved(t, a, d, sshDraft(t), "")
	tick(d.cbSSH)
	if got := d.sslMode(); got != want {
		t.Errorf("SSL Mode %q after untick, want %q", got, want)
	}
}

// Only the dialog's own prompt turns an SSH error into the waiting text:
// another caller's unknown host key is shown as the error it is.
func TestSSHNeedsInputWithoutPrompt(t *testing.T) {
	a, _ := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
	c := f.draft
	c.RecordID, c.SSHState = "r", config.SSHStateValid
	_, err := db.ConnectSSH(context.Background(), c, db.RoleQuery, db.SSHSecrets{})
	if !sshNeedsInput(err) {
		t.Fatalf("err %v, want an unknown host key", err)
	}
	a.reportConnectError(connectTarget(c), err, true)
	if strings.Contains(a.statusText, "Waiting for your answer") || !a.sshErrorDialog().Visible() {
		t.Errorf("status %q, SSH error dialog not shown", a.statusText)
	}
}

// Declining the TOFU prompt or cancelling the passphrase prompt replaces the
// waiting status.
func TestSSHPromptRefusedStatus(t *testing.T) {
	t.Run("tofu", func(t *testing.T) {
		a, d := newConnectApp(t)
		tofuPrompt(t, a, d, newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, ""))
		answerConfirm(t, a, false)
		if !strings.HasPrefix(a.statusText, "Not connected") {
			t.Errorf("status %q", a.statusText)
		}
	})
	t.Run("passphrase", func(t *testing.T) {
		a, d := newConnectApp(t)
		passphrasePrompt(t, a, d, newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "phrase"))
		a.passphraseDialog().HandleKey(key(tcell.KeyEscape))
		if a.passphraseDialog().Visible() || !strings.HasPrefix(a.statusText, "Not connected") {
			t.Errorf("visible %v, status %q", a.passphraseDialog().Visible(), a.statusText)
		}
	})
	// The Cancel button too; the next prompt's Remember starts unticked.
	t.Run("passphrase_cancel_button", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "phrase")
		passphrasePrompt(t, a, d, f)
		p := a.passphraseDialog()
		p.cbRemember.SetChecked(true)
		p.OnButton(1)
		if p.Visible() || !strings.HasPrefix(a.statusText, "Not connected") || len(a.connections) != 0 {
			t.Errorf("visible %v, status %q, connections %d", p.Visible(), a.statusText, len(a.connections))
		}
		passphrasePrompt(t, a, d, f)
		if p.cbRemember.Checked() {
			t.Error("the prompt's Remember starts ticked")
		}
	})
}

// A keystroke on the SSH page lays nothing out again: the rows follow only a
// changed method.
func TestSSHKeystrokeKeepsLayout(t *testing.T) {
	_, d := newConnectApp(t)
	d.Show()
	c := sshDraft(t)
	d.PreFill(&c)
	focusSSH(d, d.fSSHUser)
	before := &d.sshPage.Rows()[0]
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "x", 0))
	if &d.sshPage.Rows()[0] != before {
		t.Error("a keystroke re-laid out the SSH page")
	}
}

// A saved Agent profile where agent is not offered (Windows) is never
// switched to another method: picked from History it keeps its route and
// shows the refusal, its rows locked; Connect refuses and saves nothing.
func TestSSHUnsupportedAgentProfile(t *testing.T) {
	defer func(v bool) { agentOffered = v }(agentOffered)
	agentOffered = false
	a, d := newConnectApp(t)
	c := sshDraft(t)
	c.SSH.Auth, c.SSH.KeyFile = config.SSHAuthAgent, ""
	pickSaved(t, a, d, c, "")
	o, _ := d.currentOptions()
	if o.SSH.Auth != config.SSHAuthAgent || o.RecordID != d.sshRec.RecordID {
		t.Fatalf("the form switched the profile: %+v", o.SSH)
	}
	if d.sshNote.Text() != sshUnsupportedRec || shown(d.sshPage, d.fieldRow(d.ddSSHAuth)) || d.fSSHHost.Enabled() {
		t.Errorf("note %q, auth row %v, host enabled %v", d.sshNote.Text(), shown(d.sshPage, d.fieldRow(d.ddSSHAuth)), d.fSSHHost.Enabled())
	}
	before := len(a.cfg.Connections)
	d.ButtonGroup().Run(connectBtnConnect)
	if d.connecting || !strings.Contains(a.statusText, sshUnsupportedRec) || len(a.cfg.Connections) != before {
		t.Errorf("connecting %v, status %q, records %d→%d", d.connecting, a.statusText, before, len(a.cfg.Connections))
	}
	tick(d.cbSSH)
	if !d.cbSSH.Checked() || d.fSSHHost.Enabled() {
		t.Error("the locked profile left SSH")
	}
	d.ButtonGroup().Run(connectBtnNew)
	if !d.fSSHHost.Enabled() || d.sshRec != nil {
		t.Error("New left the rows locked")
	}
}

// editSSHRecord rewrites the saved SSH file's first record with edit.
func editSSHRecord(t *testing.T, edit func(map[string]any)) {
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
	edit(f["connections"].([]any)[0].(map[string]any))
	if b, err = json.Marshal(f); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sshRecords(a *App) int {
	n := 0
	for _, e := range a.cfg.Connections {
		if e.SSH != nil {
			n++
		}
	}
	return n
}

// A pick fills the saved password; Connect with it unchanged dials with it
// and leaves its seal as it was; a route edit or leaving SSH empties it.
func TestSSHPickFillsSavedPassword(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	pickSaved(t, a, d, f.draft, "saved-pw")
	id := d.sshRec.RecordID
	before, _ := a.cfg.SSHSealsOf(id)
	if d.fPassword.Value() != "saved-pw" || !d.cbRemember.Checked() {
		t.Fatalf("password %q, remember %v", d.fPassword.Value(), d.cbRemember.Checked())
	}
	d.ButtonGroup().Run(connectBtnConnect)
	waitConnect(t, a, d)
	waitForSaves(t, a)
	if after, _ := a.cfg.SSHSealsOf(id); len(a.connections) != 1 || after.Password != before.Password {
		t.Fatalf("connections %d (%s), password seal rewritten %v", len(a.connections), a.statusText, after.Password != before.Password)
	}
	if c := a.connections[0].Opts; c.Password != "saved-pw" {
		t.Errorf("dialled with %q", c.Password)
	}

	pickRecord(t, d, id)
	focusSSH(d, d.fSSHHost)
	d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "x", 0))
	if d.fPassword.Value() != "" {
		t.Error("a route edit kept the saved password")
	}
	pickRecord(t, d, id)
	tick(d.cbSSH)
	if d.fPassword.Value() != "" {
		t.Error("leaving SSH kept the saved password")
	}
}

// A record the loader marks invalid, here one without an id, is refused at
// Connect: never dialled as a fresh draft, nothing saved.
func TestSSHInvalidRecordNotDialled(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	pickSaved(t, a, d, f.draft, "")
	d.Hide()
	editSSHRecord(t, func(rec map[string]any) { rec["id"] = "" })
	a.cfg = config.Load()
	d.Show()
	i := slices.IndexFunc(d.historyConns, func(c config.Connection) bool { return c.SSH != nil })
	if i < 0 || d.historyConns[i].SSHState != config.SSHStateInvalid {
		t.Fatalf("History %+v", d.historyConns)
	}
	d.applyHistory(i)
	before := configFiles(t)
	d.ButtonGroup().Run(connectBtnConnect)
	waitConnect(t, a, d)
	waitForSaves(t, a)
	if len(a.connections) != 0 || !strings.HasPrefix(a.statusText, "Cannot connect: ") || configFiles(t) != before || sshRecords(a) != 1 {
		t.Errorf("connections %d, status %q, records %d, files changed %v", len(a.connections), a.statusText, sshRecords(a), configFiles(t) != before)
	}
	noContact(t, f)
}

// Undoing an SSH and a database route edit, and switching the method away
// and back, drop the typed secret but never a seal: only an untick does.
func TestSSHRouteUndoKeepsRemember(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "", func(s *sshtest.Server) { s.Password = "pwB" })
	rec, err := a.cfg.AddSSH(passwordAuth(f.draft), config.NewSecret(config.SecretDBPassword, []byte("pw"), true),
		config.NewSecret(config.SecretSSHPassword, []byte("pwB"), true))
	if err != nil {
		t.Fatal(err)
	}
	a.saveConfig(a.logSaveError)
	waitForSaves(t, a)
	pickRecord(t, d, rec.RecordID)
	type edit struct {
		tab  int
		page *propsheet.Form
		f    propsheet.Field
	}
	for _, e := range []edit{{connectTabSSH, d.sshPage, d.fSSHUser}, {connectTabProperties, d.properties, d.fHost}} {
		d.setTab(e.tab)
		e.page.FocusField(e.f)
		d.setFocus(dialogs.IndexOfFocusable(d.focusable, d.tabs))
		d.Draw(a.screen)
		d.HandleKey(tcell.NewEventKey(tcell.KeyRune, "x", 0))
		d.HandleKey(key(tcell.KeyBackspace))
	}
	for _, k := range []tcell.Key{tcell.KeyUp, tcell.KeyDown} {
		focusSSH(d, d.ddSSHAuth)
		d.Draw(a.screen)
		for _, k := range []tcell.Key{tcell.KeyF4, k, tcell.KeyEnter} {
			d.HandleKey(tcell.NewEventKey(k, "", 0))
		}
	}
	if d.sshAuth() != config.SSHAuthPassword || d.fSSHUser.Value() != f.draft.SSH.User || d.fHost.Value() != f.draft.Host {
		t.Fatalf("auth %v, user %q, host %q after the undo", d.sshAuth(), d.fSSHUser.Value(), d.fHost.Value())
	}
	d.connectFromForm()
	waitConnect(t, a, d)
	waitForSaves(t, a)
	if s, _ := a.cfg.SSHSealsOf(rec.RecordID); len(a.connections) != 1 || s.SSHSecret == "" || s.Password == "" {
		t.Errorf("connections %d, ssh seal kept %v, db seal kept %v: %s", len(a.connections), s.SSHSecret != "", s.Password != "", a.statusText)
	}
}

// A success saves what the passphrase prompt's Remember asked for, a fresh
// draft with its database password; the record is then authorized in the
// form and History, and a second Connect reuses it.
func TestSSHPromptRememberSaved(t *testing.T) {
	for _, name := range []string{"fresh", "saved"} {
		t.Run(name, func(t *testing.T) {
			a, d := newConnectApp(t)
			f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "phrase")
			if name == "saved" {
				pickSaved(t, a, d, f.draft, "")
			} else {
				d.Show()
				d.PreFill(&f.draft)
				d.cbRemember.SetChecked(true)
			}
			d.connectFromForm()
			waitConnect(t, a, d)
			if !a.passphraseDialog().Visible() {
				t.Fatalf("no passphrase prompt: %q", a.statusText)
			}
			a.passphraseDialog().cbRemember.SetChecked(true)
			answerPassphrase(a, "phrase")
			waitConnect(t, a, d)
			waitForSaves(t, a)
			if len(a.connections) != 1 || d.sshRec == nil || d.sshRec.SSHState != config.SSHStateValid {
				t.Fatalf("connections %d, record %+v: %s", len(a.connections), d.sshRec, a.statusText)
			}
			id := d.sshRec.RecordID
			if s, ok := a.cfg.SSHSealsOf(id); !ok || s.SSHSecret == "" || name == "fresh" && s.Password == "" {
				t.Errorf("record %v, passphrase sealed %v, password sealed %v", ok, s.SSHSecret != "", s.Password != "")
			}
			if len(d.sshPend) != 0 {
				t.Error("the adopted draft is still pending")
			}
			d.Show()
			if !slices.ContainsFunc(d.historyConns, func(c config.Connection) bool { return c.RecordID == id }) {
				t.Error("the record is not in History")
			}
			d.connectFromForm()
			waitConnect(t, a, d)
			if a.passphraseDialog().Visible() || len(a.connections) != 2 || sshRecords(a) != 1 {
				t.Errorf("prompted %v, connections %d, records %d: %s", a.passphraseDialog().Visible(), len(a.connections), sshRecords(a), a.statusText)
			}
		})
	}
}

// A picked record with no seals unticks both SSH Remember boxes.
func TestSSHPickUnticksUnsavedRemember(t *testing.T) {
	a, d := newConnectApp(t)
	rec, err := a.cfg.AddSSH(passwordAuth(sshDraft(t)), nil, config.NewSecret(config.SecretSSHPassword, []byte("pw"), true))
	if err != nil {
		t.Fatal(err)
	}
	a.saveConfig(a.logSaveError)
	waitForSaves(t, a)
	pickRecord(t, d, rec.RecordID)
	if !d.cbRememberSSHPass.Checked() {
		t.Fatal("the saved password's Remember box is unticked")
	}
	d.cbRememberPhrase.SetChecked(true)
	for _, c := range []config.Connection{passwordAuth(sshDraft(t)), sshDraft(t)} {
		c.SSH.Host = "other-" + string(c.SSH.Auth) + ".example.com"
		pickSaved(t, a, d, c, "")
		if d.cbRememberPhrase.Checked() || d.cbRememberSSHPass.Checked() {
			t.Errorf("%s: Remember passphrase %v, password %v", c.SSH.Auth, d.cbRememberPhrase.Checked(), d.cbRememberSSHPass.Checked())
		}
	}
}

// A profile saved by its first success stays usable before its save is
// adopted, and when the save fails, which the status line names.
func TestSSHPendingProfileUsable(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	if err := os.MkdirAll(filepath.Join(config.ConfigDir(), "ssh_connections.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	submitDraft(d, f.draft)
	waitConnect(t, a, d)
	waitForSaves(t, a)
	if len(a.connections) != 1 || d.sshRec == nil {
		t.Fatalf("not connected: %s", a.statusText)
	}
	if !strings.HasPrefix(a.statusText, "The SSH profile could not be saved: ") {
		t.Errorf("status %q", a.statusText)
	}
	d.sshSaveDone(errors.New("disk full"))
	if !strings.Contains(statusLines(a), "save config: disk full") {
		t.Errorf("logged %q", statusLines(a))
	}
	pickRecord(t, d, d.sshRec.RecordID)
	d.connectFromForm()
	waitConnect(t, a, d)
	if len(a.connections) != 2 {
		t.Errorf("the pending profile was refused: %s", a.statusText)
	}
}

// Changing the database back to the saved one after a change is saved too.
func TestSSHDatabaseBackSaved(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	pickSaved(t, a, d, f.draft, "")
	id, orig := d.sshRec.RecordID, d.sshRec.Database
	for _, db := range []string{"other", orig} {
		d.Show()
		d.fDatabase.SetValue(db)
		d.connectFromForm()
		waitConnect(t, a, d)
		waitForSaves(t, a)
	}
	i := slices.IndexFunc(a.cfg.Connections, func(c config.Connection) bool { return c.RecordID == id })
	if len(a.connections) != 2 || a.cfg.Connections[i].Database != orig {
		t.Errorf("connections %d, database %q, want %q", len(a.connections), a.cfg.Connections[i].Database, orig)
	}
}

// Another caller's needs-input error while the dialog's own prompt is open
// is shown as the error it is.
func TestSSHPromptRaisedOnlyForItsError(t *testing.T) {
	a, d := newConnectApp(t)
	tofuPrompt(t, a, d, newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, ""))
	c := newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "").draft
	c.RecordID, c.SSHState = "r", config.SSHStateValid
	_, err := db.ConnectSSH(context.Background(), c, db.RoleQuery, db.SSHSecrets{})
	if !sshNeedsInput(err) {
		t.Fatalf("err %v, want an unknown host key", err)
	}
	a.reportConnectError(connectTarget(c), err, true)
	if strings.Contains(a.statusText, "Waiting for your answer") || !a.sshErrorDialog().Visible() {
		t.Errorf("status %q, SSH error dialog not shown", a.statusText)
	}
}

// One History pick over another route ticks the record's Remember boxes
// from its seals, and a Connect keeps them.
func TestSSHPickKeepsSavedSecret(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "", func(s *sshtest.Server) { s.Password = "pwB" })
	rec, err := a.cfg.AddSSH(passwordAuth(f.draft), config.NewSecret(config.SecretDBPassword, []byte("pw"), true),
		config.NewSecret(config.SecretSSHPassword, []byte("pwB"), true))
	if err != nil {
		t.Fatal(err)
	}
	a.saveConfig(a.logSaveError)
	waitForSaves(t, a)
	d.Show()
	d.PreFill(&config.Connection{AuthMethod: config.AuthPassword, Host: "elsewhere", User: "other", Database: "x"})
	d.applyHistory(slices.IndexFunc(d.historyConns, func(c config.Connection) bool { return c.RecordID == rec.RecordID }))
	if !d.cbRemember.Checked() || !d.cbRememberSSHPass.Checked() {
		t.Errorf("Remember password %v, SSH password %v", d.cbRemember.Checked(), d.cbRememberSSHPass.Checked())
	}
	d.connectFromForm()
	waitConnect(t, a, d)
	waitForSaves(t, a)
	if s, _ := a.cfg.SSHSealsOf(rec.RecordID); len(a.connections) != 1 || s.SSHSecret == "" || s.Password == "" {
		t.Errorf("connections %d, ssh seal %v, db seal %v: %s", len(a.connections), s.SSHSecret != "", s.Password != "", a.statusText)
	}
}

// A second database change keeps a generated name generated.
func TestSSHDatabaseTwiceKeepsGeneratedName(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
	pickSaved(t, a, d, f.draft, "")
	id := d.sshRec.RecordID
	for _, db := range []string{"other", "third"} {
		d.Show()
		d.fDatabase.SetValue(db)
		d.connectFromForm()
		waitConnect(t, a, d)
		waitForSaves(t, a)
	}
	c := a.cfg.Connections[slices.IndexFunc(a.cfg.Connections, func(c config.Connection) bool { return c.RecordID == id })]
	if c.Database != "third" || c.Name != c.GeneratedName() {
		t.Errorf("database %q, name %q, want %q", c.Database, c.Name, c.GeneratedName())
	}
}

// A draft whose save fails stays usable from History with the secrets it
// remembers, its boxes ticked as they were; an unremembered one is not
// held. Another record is never authorized by it.
func TestSSHPendingSecrets(t *testing.T) {
	for _, remember := range []bool{true, false} {
		t.Run(strconv.FormatBool(remember), func(t *testing.T) {
			a, d := newConnectApp(t)
			f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "", func(s *sshtest.Server) { s.Password = "pwB" })
			if err := os.MkdirAll(filepath.Join(config.ConfigDir(), "ssh_connections.json"), 0o700); err != nil {
				t.Fatal(err)
			}
			c := passwordAuth(f.draft)
			d.Show()
			d.PreFill(&c)
			d.fSSHPassword.SetValue("pwB")
			d.cbRememberSSHPass.SetChecked(remember)
			d.connectFromForm()
			waitConnect(t, a, d)
			waitForSaves(t, a)
			if len(a.connections) != 1 || d.sshRec == nil {
				t.Fatalf("not connected: %s", a.statusText)
			}
			id := d.sshRec.RecordID
			pickRecord(t, d, id)
			if d.cbRememberSSHPass.Checked() != remember {
				t.Errorf("Remember SSH Password %v", d.cbRememberSSHPass.Checked())
			}
			d.connectFromForm()
			waitConnect(t, a, d)
			if remember && len(a.connections) != 2 {
				t.Errorf("the remembered password was not used: %s", a.statusText)
			}
			if remember {
				// Unticked on a later success, both are dropped.
				pickRecord(t, d, id)
				if !d.cbRemember.Checked() {
					t.Fatal("the remembered database password's box is unticked")
				}
				tick(d.cbRememberSSHPass)
				tick(d.cbRemember)
				d.connectFromForm()
				waitConnect(t, a, d)
				pickRecord(t, d, id)
				if d.cbRemember.Checked() || d.cbRememberSSHPass.Checked() {
					t.Errorf("Remember Password %v, SSH Password %v", d.cbRemember.Checked(), d.cbRememberSSHPass.Checked())
				}
				d.connectFromForm()
				if a.statusText != "Cannot connect: type the SSH password; none is saved" {
					t.Errorf("status %q", a.statusText)
				}
			}
			if !remember && (len(a.connections) != 1 || a.statusText != "Cannot connect: type the SSH password; none is saved") {
				t.Errorf("connections %d, status %q", len(a.connections), a.statusText)
			}
			other := passwordAuth(f.draft)
			other.SSH.User = "someone"
			rec, err := a.cfg.AddSSH(other, nil, config.NewSecret(config.SecretSSHPassword, []byte("pwB"), true))
			if err != nil {
				t.Fatal(err)
			}
			before := len(a.connections)
			d.Show()
			d.applyHistory(slices.IndexFunc(d.historyConns, func(c config.Connection) bool { return c.RecordID == rec.RecordID }))
			d.connectFromForm()
			if d.connecting || d.sshRec.SSHState == config.SSHStateValid || len(a.connections) != before {
				t.Errorf("another record: state %q, connecting %v: %s", d.sshRec.SSHState, d.connecting, a.statusText)
			}
			a.cfg.DeleteSSH(id)
			c.RecordID = id
			d.PreFill(&c)
			if d.sshRec.SSHState == config.SSHStateValid || len(d.sshPend) != 0 {
				t.Errorf("a deleted draft: state %q, pending %d", d.sshRec.SSHState, len(d.sshPend))
			}
		})
	}
}

// A wrong passphrase with Remember ticked fails; the next Connect prompts
// again, Remember unticked, and the right one leaves nothing sealed.
func TestSSHRepromptRememberLast(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "phrase")
	pickSaved(t, a, d, f.draft, "")
	id := d.sshRec.RecordID
	d.connectFromForm()
	waitConnect(t, a, d)
	p := a.passphraseDialog()
	p.cbRemember.SetChecked(true)
	answerPassphrase(a, "wrong")
	waitConnect(t, a, d)
	d.connectFromForm()
	waitConnect(t, a, d)
	if !p.Visible() || p.cbRemember.Checked() {
		t.Fatalf("re-prompt %v, Remember %v: %s", p.Visible(), p.cbRemember.Checked(), a.statusText)
	}
	answerPassphrase(a, "phrase")
	waitConnect(t, a, d)
	waitForSaves(t, a)
	if s, _ := a.cfg.SSHSealsOf(id); len(a.connections) != 1 || s.SSHSecret != "" {
		t.Errorf("connections %d, sealed %v: %s", len(a.connections), s.SSHSecret != "", a.statusText)
	}
}

// A not-authorized record's preview is its route only: no string, the
// note naming the tunnel's endpoint.
func TestSSHPreviewNotAuthorized(t *testing.T) {
	_, d := newConnectApp(t)
	c := sshDraft(t)
	c.RecordID, c.SSHState = "r1", config.SSHStateNotAuthorized
	d.Show()
	d.PreFill(&c)
	d.refreshConnStr()
	if d.fConnStr.Text() != "" || !strings.Contains(d.connStrNote.Text(), "bastion.example.com:22") {
		t.Errorf("preview %q, note %q", d.fConnStr.Text(), d.connStrNote.Text())
	}
}

// History lists an SSH profile, and picking it fills the SSH
// Tunnel page rather than a direct connection to its database host.
func TestConnectHistoryListsSSHProfiles(t *testing.T) {
	a, d := newConnectApp(t, config.Connection{Host: "direct", User: "u"})
	ssh := config.Connection{Host: "db.internal", Port: 5432, Database: "sales", User: "app", SSLMode: "verify-full",
		SSH: &config.SSHSettings{Host: "bastion.example.com", Port: 22, User: "jump", Auth: config.SSHAuthPassword}}
	if _, err := a.cfg.AddSSH(ssh, nil, nil); err != nil {
		t.Fatal(err)
	}
	d.Show()
	d.Draw(a.screen)
	t.Cleanup(d.Hide)
	i := slices.IndexFunc(d.historyConns, func(c config.Connection) bool { return c.SSH != nil })
	if len(d.historyConns) != 2 || i < 0 {
		t.Fatalf("History lists %+v", d.historyConns)
	}
	d.applyHistory(i)
	if !d.cbSSH.Checked() || d.fSSHHost.Value() != "bastion.example.com" || d.fHost.Value() != "db.internal" {
		t.Fatalf("picked: ssh %v, %q, %q", d.cbSSH.Checked(), d.fSSHHost.Value(), d.fHost.Value())
	}
}

// trustFile is a file of pgMS's trust store, read; "" when absent.
func trustFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(config.ConfigDir(), name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func hasTrustFile(name string) bool {
	_, err := os.Stat(filepath.Join(config.ConfigDir(), name))
	return err == nil
}

// tofuPrompt submits f's draft, its host key unpinned, and waits for the
// TOFU prompt.
func tofuPrompt(t *testing.T, a *App, d *ConnectDialog, f *sshFixture) {
	t.Helper()
	submitDraft(d, f.draft)
	waitConnect(t, a, d)
	if !a.confirmDialog().Visible() {
		t.Fatalf("no TOFU prompt: %q", a.statusText)
	}
	promptStatus(t, a)
}

// promptStatus checks an open prompt shows the waiting status, no alert.
func promptStatus(t *testing.T, a *App) {
	t.Helper()
	if a.statusText != "Waiting for your answer to the SSH prompt" || alertText(a) != "" {
		t.Errorf("status %q, alert %q", a.statusText, alertText(a))
	}
}

// passphrasePrompt submits f's draft, its key encrypted and no passphrase
// typed, and waits for the passphrase prompt.
func passphrasePrompt(t *testing.T, a *App, d *ConnectDialog, f *sshFixture) {
	t.Helper()
	submitDraft(d, f.draft)
	waitConnect(t, a, d)
	if !a.passphraseDialog().Visible() {
		t.Fatalf("no passphrase prompt: %q", a.statusText)
	}
	promptStatus(t, a)
}

func answerPassphrase(a *App, phrase string) {
	p := a.passphraseDialog()
	p.fPhrase.SetValue(phrase)
	p.OnButton(0)
	if p.fPhrase.Value() != "" {
		panic("the passphrase stayed in the prompt")
	}
}

// directRefused is a direct draft whose server hangs up at once: a new
// attempt that ends quickly without a prompt.
func directRefused(t *testing.T) config.Connection {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	host, p, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(p)
	return config.Connection{AuthMethod: config.AuthPassword, Host: host, Port: port,
		Database: pgmotest.DefaultDatabase, User: "pg", SSLMode: "disable"}
}

// The TOFU prompt names the endpoint and the key's SHA256 fingerprint; Yes
// pins the key and connects.
func TestTOFUPromptShowsEndpointAndFingerprint(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
	tofuPrompt(t, a, d, f)
	msg := a.confirmDialog().Message()
	for _, want := range []string{knownhosts.Normalize(f.addr), ssh.FingerprintSHA256(f.hostKey)} {
		if !strings.Contains(msg, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, msg)
		}
	}
	answerDelete(t, a, false)
	waitConnect(t, a, d)
	if len(a.connections) != 1 || !strings.HasPrefix(trustFile(t, "known_hosts"), "|1|") {
		t.Fatalf("connections %d, store %q, status %q", len(a.connections), trustFile(t, "known_hosts"), a.statusText)
	}
}

// Decline, the default, writes nothing and dials no database.
func TestTOFUDeclineWritesNothing(t *testing.T) {
	a, d := newConnectApp(t)
	f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
	tofuPrompt(t, a, d, f)
	answerConfirm(t, a, false)
	waitConnect(t, a, d)
	if hasTrustFile("known_hosts") || hasTrustFile("known_hosts.marker") {
		t.Error("the decline wrote to the trust store")
	}
	if len(a.connections) != 0 || f.srv.Counts().PGDials != 0 {
		t.Errorf("connections %d, counts %+v", len(a.connections), f.srv.Counts())
	}
}

// The evaluation raising the prompt adopts a store without marker; the
// Decline that follows writes no pin.
func TestTrustAdoptThenDecline(t *testing.T) {
	t.Run("ui", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
		store := knownhosts.Line([]string{"other.example"}, f.hostKey) + "\n"
		if err := os.MkdirAll(config.ConfigDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(config.ConfigDir(), "known_hosts"), []byte(store), 0o600); err != nil {
			t.Fatal(err)
		}
		tofuPrompt(t, a, d, f)
		if !hasTrustFile("known_hosts.marker") {
			t.Error("the adoption marker is missing")
		}
		answerConfirm(t, a, false)
		waitConnect(t, a, d)
		if got := trustFile(t, "known_hosts"); got != store {
			t.Errorf("the store changed: %q", got)
		}
	})
}

// A yes given after the prompt's attempt was closed or superseded pins
// nothing, uses no credential and dials nothing.
func TestPromptAnswerAfterOwnerEnds(t *testing.T) {
	const phrase = "key phrase"
	cases := []struct {
		name   string
		tofu   bool
		ending func(t *testing.T, a *App, d *ConnectDialog)
	}{
		{"tofu_closed", true, closeOwner},
		{"tofu_superseded", true, supersedeOwner},
		{"passphrase_closed", false, closeOwner},
		{"passphrase_superseded", false, supersedeOwner},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, d := newConnectApp(t)
			var f *sshFixture
			if c.tofu {
				f = newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
				tofuPrompt(t, a, d, f)
			} else {
				f = newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, phrase)
				passphrasePrompt(t, a, d, f)
			}
			store, counts := trustFile(t, "known_hosts"), f.srv.Counts()
			c.ending(t, a, d)
			if c.tofu {
				answerDelete(t, a, false)
			} else {
				answerPassphrase(a, phrase)
			}
			waitConnect(t, a, d)
			if got := trustFile(t, "known_hosts"); got != store {
				t.Errorf("the store changed: %q", got)
			}
			if got := f.srv.Counts(); !reflect.DeepEqual(got, counts) || len(a.connections) != 0 {
				t.Errorf("counts %+v -> %+v, connections %d", counts, got, len(a.connections))
			}
		})
	}
}

func closeOwner(_ *testing.T, _ *App, d *ConnectDialog) { d.Hide() }

func supersedeOwner(t *testing.T, a *App, d *ConnectDialog) {
	t.Helper()
	submitDraft(d, directRefused(t))
	waitConnect(t, a, d)
}

// A yes given while the owner is current, after the endpoint's trust
// changed under the prompt, pins nothing and dials nothing.
func TestPromptAnswerAfterTrustChange(t *testing.T) {
	t.Run("tofu", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, false, "")
		tofuPrompt(t, a, d, f)
		// Another pgMS process pins a different key for the endpoint.
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		other, _ := ssh.NewPublicKey(pub)
		store := knownhosts.Line([]string{knownhosts.Normalize(f.addr)}, other) + "\n"
		if err := os.WriteFile(filepath.Join(config.ConfigDir(), "known_hosts"), []byte(store), 0o600); err != nil {
			t.Fatal(err)
		}
		counts := f.srv.Counts()
		answerDelete(t, a, false)
		waitConnect(t, a, d)
		trustChanged(t, a, f, counts)
		if got := trustFile(t, "known_hosts"); got != store {
			t.Errorf("the store changed: %q", got)
		}
	})
	t.Run("passphrase", func(t *testing.T) {
		const phrase = "key phrase"
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, phrase)
		passphrasePrompt(t, a, d, f)
		// The pinned key is revoked in the user's store.
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		user := filepath.Join(home, ".ssh", "known_hosts")
		if err := os.MkdirAll(filepath.Dir(user), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(user, []byte("@revoked "+knownhosts.Line([]string{"*"}, f.hostKey)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		counts := f.srv.Counts()
		answerPassphrase(a, phrase)
		waitConnect(t, a, d)
		trustChanged(t, a, f, counts)
	})
}

func trustChanged(t *testing.T, a *App, f *sshFixture, counts sshtest.Counts) {
	t.Helper()
	if a.statusText != sshTrustChanged {
		t.Errorf("status %q", a.statusText)
	}
	if got := f.srv.Counts(); !reflect.DeepEqual(got, counts) || len(a.connections) != 0 {
		t.Errorf("counts %+v -> %+v, connections %d", counts, got, len(a.connections))
	}
}
