package tui

// The Connect dialog's SSH Tunnel page: its rows, the draft it edits and
// the submit that saves, authorizes and dials it (contracts/tui-ssh-page.md).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/widgets"
)

const (
	sshTLSWarning     = "SSL Mode is below verify-full: the database server's identity is not verified"
	sshConnStrNote    = "PostgreSQL only — copying this string does not include the SSH tunnel"
	sshNoAgentNote    = "SSH agent authentication is not offered on Windows: use a key file or a password"
	sshTrustChanged   = "The SSH host's trust changed while the prompt was open: nothing was saved; connect again"
	sshNotAuthorized  = "Route not authorized: this saved SSH route no longer matches its authorization"
	sshUnsupportedRec = "This SSH profile uses agent authentication, which pgMS does not support on Windows"
	sshInvalidRec     = "This SSH profile is unreadable: it can only be deleted"
	sshPromptRefused  = "Not connected: the SSH prompt was declined"
)

// connectBtnReauthorize is Re-authorize, beside Profile... for an SSH row.
const connectBtnReauthorize widgets.ButtonID = "reauthorize"

// agentOffered is whether agent authentication is offered: not on Windows.
// A var, so the refusal is tested on every OS.
var agentOffered = runtime.GOOS != "windows"

// sshAuthMethods are the Authentication choices: no agent on Windows.
func sshAuthMethods() []config.SSHAuth {
	if !agentOffered {
		return []config.SSHAuth{config.SSHAuthKey, config.SSHAuthPassword}
	}
	return []config.SSHAuth{config.SSHAuthAgent, config.SSHAuthKey, config.SSHAuthPassword}
}

func sshAuthLabel(a config.SSHAuth) string {
	switch a {
	case config.SSHAuthAgent:
		return "Agent"
	case config.SSHAuthKey:
		return "Key file"
	}
	return "Password"
}

// initSSHPage builds the SSH Tunnel page and the notes it shows on the other
// two pages.
func (d *ConnectDialog) initSSHPage(label func(string) string) {
	d.cbSSH = widgets.NewCheckBox("Use SSH tunnel")
	d.fSSHHost = widgets.NewInputField(label("SSH Host"), connectValueWidth, false)
	d.fSSHPort = widgets.NewInputField(label("SSH Port (22)"), connectValueWidth, false)
	d.fSSHUser = widgets.NewInputField(label("SSH User"), connectValueWidth, false)
	d.ddSSHAuth = widgets.NewDropDown(label("Authentication"), nil, connectValueWidth)
	d.sshAuthChoice = widgets.BindDropDown(d.ddSSHAuth, sshAuthMethods(), sshAuthLabel)
	d.sshAuthChoice.Select(config.SSHAuthKey)
	d.fKeyFile = widgets.NewInputField(label("Key File"), connectValueWidth, false)
	d.btnKeyFile = widgets.NewButton("Browse", d.browseKeyFile)
	d.keyFileRow = pathRow(d.fKeyFile, d.btnKeyFile)
	d.fPassphrase = widgets.NewInputField(label("Passphrase"), connectValueWidth, true)
	d.cbRememberPhrase = widgets.NewCheckBox("Remember Passphrase")
	d.fSSHPassword = widgets.NewInputField(label("SSH Password"), connectValueWidth, true)
	d.cbRememberSSHPass = widgets.NewCheckBox("Remember SSH Password")
	d.sshNote = propsheet.DynamicNote("")
	d.sshTLSWarn = propsheet.Hint()
	d.connStrNote = propsheet.DynamicNote("")
	d.sshPage = propsheet.NewForm()
	d.sshPend = map[string]*sshPending{}
	d.unticked = map[*widgets.CheckBox]bool{}
	for _, cb := range []*widgets.CheckBox{d.cbRememberPhrase, d.cbRememberSSHPass} {
		cb.OnChange = func(v bool) { d.unticked[cb] = !v }
	}
	d.cbSSH.OnChange = func(bool) { d.sshToggled() }
	for _, f := range []*widgets.InputField{d.fSSHHost, d.fSSHPort, d.fSSHUser, d.fKeyFile} {
		// A secret typed for one route never goes to another.
		f.OnChange = func(string) { d.sshRouteEdited() }
	}
	d.syncSSHRows()
}

// sshOn reports whether the form is an SSH draft; false while the dialog is
// built.
func (d *ConnectDialog) sshOn() bool { return d.cbSSH != nil && d.cbSSH.Checked() && !d.usingEntra() }

func (d *ConnectDialog) sshAuth() config.SSHAuth {
	a, _ := d.sshAuthChoice.Selected()
	return a
}

// sshToggled starts a new draft either way: ticked, one defaulting to
// verify-full with no service; unticked, a direct entry with its SSL Mode
// from before the tick and the service list back.
func (d *ConnectDialog) sshToggled() {
	d.dropFilled()
	d.sshRec = nil
	d.endReauthOwner("")
	if d.cbSSH.Checked() {
		d.directSSL = d.sslMode()
		d.setSSLMode(pgmo.SSLModeVerifyFull)
	} else {
		d.setSSLMode(d.directSSL)
	}
	d.setService("")
	d.syncSSHRows()
	d.rebuildRows()
	d.refreshConnStr()
}

// sshTLSWeak reports whether the draft's own SSL Mode leaves the database
// server unverified; it reads no service file or environment.
func (d *ConnectDialog) sshTLSWeak() bool {
	return d.sshOn() && d.sslMode() != pgmo.SSLModeVerifyFull
}

// syncSSHRows shows the rows the method uses; a hidden row holds no secret.
func (d *ConnectDialog) syncSSHRows() {
	rows := []propsheet.Row{d.fieldRow(d.cbSSH)}
	auth := d.sshAuth()
	// An unsupported saved method is shown locked, never as another one.
	locked := d.sshLocked()
	for _, w := range []interface{ SetEnabled(bool) }{d.cbSSH, d.fSSHHost, d.fSSHPort, d.fSSHUser,
		d.ddAuth, d.fHost, d.fPort, d.fUser, d.ddSSLMode, d.fRootCert} {
		w.SetEnabled(!locked)
	}
	d.fExtraProps.SetReadOnly(locked)
	d.fConnStr.SetReadOnly(locked)
	var keep config.SSHAuth
	if d.cbSSH.Checked() {
		for _, f := range []propsheet.Field{d.fSSHHost, d.fSSHPort, d.fSSHUser} {
			rows = append(rows, d.fieldRow(f))
		}
		if !locked {
			keep = auth
			rows = append(rows, d.fieldRow(d.ddSSHAuth))
			switch auth {
			case config.SSHAuthKey:
				rows = append(rows, d.keyFileRow, d.fieldRow(d.fPassphrase), d.fieldRow(d.cbRememberPhrase))
			case config.SSHAuthPassword:
				rows = append(rows, d.fieldRow(d.fSSHPassword), d.fieldRow(d.cbRememberSSHPass))
			}
		}
	}
	d.clearSSHSecrets(keep)
	d.sshRowsAuth = auth
	d.syncSSHNote()
	rows = append(rows, d.sshNote)
	if d.tabs != nil && !d.entraPages {
		d.tabs.CancelPageInput(connectTabSSH)
	}
	d.sshPage.SetRows(rows...)
	if g := d.ButtonGroup(); g != nil {
		g.SetActions(d.buttonActions())
	}
}

// syncSSHNote names the saved record's refusal while the form holds its
// route, else the platform's note.
func (d *ConnectDialog) syncSSHNote() {
	var state config.SSHState
	if d.sshRec != nil {
		o, _ := d.currentOptions()
		state = o.SSHState
	}
	note := ""
	switch {
	case d.sshUnsupported():
		note = sshUnsupportedRec
	case state == config.SSHStateInvalid:
		if err := config.ValidateSSH(d.sshRec); err != nil {
			note = err.Error()
		} else {
			note = sshInvalidRec
		}
	case state == config.SSHStateNotAuthorized:
		note = sshNotAuthorized
	case d.cbSSH.Checked() && !agentOffered:
		note = sshNoAgentNote
	}
	d.sshNote.SetText(note)
}

// sshUnsupported reports whether the form holds a saved record whose
// method this platform does not offer.
func (d *ConnectDialog) sshUnsupported() bool {
	return d.sshRec != nil && d.sshRec.SSH != nil && !slices.Contains(sshAuthMethods(), d.sshRec.SSH.Auth)
}

// sshLocked reports whether the form holds a saved record it can neither
// connect nor edit: its method unsupported, its settings invalid or its
// route not authorized. New and Delete via History are what is left.
func (d *ConnectDialog) sshLocked() bool {
	r := d.sshRec
	return d.sshUnsupported() || r != nil && (r.SSHState == config.SSHStateInvalid || r.SSHState == config.SSHStateNotAuthorized)
}

// clearSSHSecrets empties the SSH secrets and their Remember boxes, all but
// keep's ("": both).
func (d *ConnectDialog) clearSSHSecrets(keep config.SSHAuth) {
	if keep != config.SSHAuthKey {
		d.fPassphrase.SetValue("")
		d.cbRememberPhrase.SetChecked(false)
	}
	if keep != config.SSHAuthPassword {
		d.fSSHPassword.SetValue("")
		d.cbRememberSSHPass.SetChecked(false)
	}
}

// sshRouteEdited drops the SSH secrets typed for the old route.
func (d *ConnectDialog) sshRouteEdited() {
	d.dropFilled()
	d.clearSSHSecrets("")
	d.refreshConnStr()
}

// tickSSHKept ticks a picked record's Remember boxes as it keeps its
// secrets, a pending draft's included, and fills their fields.
func (d *ConnectDialog) tickSSHKept() {
	d.sshFilled = sshFilled{}
	r := d.sshRec
	if r == nil || r.RecordID == "" || d.app == nil || d.app.cfg == nil {
		return
	}
	db, ssh := d.sshKept(r.RecordID)
	d.cbRemember.SetChecked(db)
	d.cbRememberPhrase.SetChecked(ssh && r.SSH.Auth == config.SSHAuthKey)
	d.cbRememberSSHPass.SetChecked(ssh && r.SSH.Auth == config.SSHAuthPassword)
	d.fillSSHSecrets(sshNormalized(*r))
}

// sshFilled is what a pick filled the secret fields with from record id's
// seals: Connect treats an unchanged one as the saved secret, not a typed
// one, and never sends it on another route.
type sshFilled struct{ id, db, ssh string }

// fillSSHSecrets shows a picked record's saved secrets in their fields, as
// a direct profile shows its password; the seals open only for the route
// they were authorized for.
func (d *ConnectDialog) fillSSHSecrets(r config.Connection) {
	if r.SSHState != config.SSHStateValid {
		return
	}
	seals, p := d.sshSealsOf(r.RecordID)
	var dbh, sshh *config.SecretHolder
	if p != nil {
		dbh, sshh = p.db, p.ssh
	} else {
		key, err := configKey()
		if err != nil {
			return
		}
		var st config.SSHState
		dbh, sshh, st = config.OpenCredentials(key, &r, seals)
		for _, h := range []*config.SecretHolder{dbh, sshh} {
			if h != nil {
				defer h.Drop()
			}
		}
		if st != config.SSHStateValid && st != config.SSHStateNoSecretSaved {
			return
		}
	}
	f := sshFilled{id: r.RecordID}
	if dbh != nil {
		f.db = string(dbh.Value())
		d.fPassword.SetValue(f.db)
	}
	if sshh != nil {
		f.ssh = string(sshh.Value())
		d.sshSecretField(r.SSH.Auth).SetValue(f.ssh)
	}
	d.sshFilled = f
}

// sshSecretField is the field auth's SSH secret is typed in.
func (d *ConnectDialog) sshSecretField(auth config.SSHAuth) *widgets.InputField {
	if auth == config.SSHAuthKey {
		return d.fPassphrase
	}
	return d.fSSHPassword
}

// dropFilled empties the fields still holding a pick's saved secrets: a
// route edit or leaving SSH must not carry them to another server.
func (d *ConnectDialog) dropFilled() {
	f := d.sshFilled
	d.sshFilled = sshFilled{}
	if f.db != "" && d.fPassword.Value() == f.db {
		d.fPassword.SetValue("")
	}
	if f.ssh != "" {
		for _, fl := range []*widgets.InputField{d.fPassphrase, d.fSSHPassword} {
			if fl.Value() == f.ssh {
				fl.SetValue("")
			}
		}
	}
}

// sshPending is a draft this dialog saved whose save is not adopted (for
// good if it fails): its route stays authorized, the secrets it remembers
// held in memory.
type sshPending struct{ db, ssh *config.SecretHolder }

// sshSealsOf is record id's seals, and its pending draft if it is one.
func (d *ConnectDialog) sshSealsOf(id string) (config.SSHSeals, *sshPending) {
	d.prunePending()
	seals, _ := d.app.cfg.SSHSealsOf(id)
	return seals, d.sshPend[id]
}

// prunePending drops the pending drafts adopted (route_auth sealed) or
// deleted since.
func (d *ConnectDialog) prunePending() {
	for id := range d.sshPend {
		if s, ok := d.app.cfg.SSHSealsOf(id); !ok || s.RouteAuth != "" {
			delete(d.sshPend, id)
		}
	}
}

// sshKept reports whether record id keeps a database password and an SSH
// secret.
func (d *ConnectDialog) sshKept(id string) (db, ssh bool) {
	seals, p := d.sshSealsOf(id)
	if p != nil {
		return p.db != nil, p.ssh != nil
	}
	return seals.Password != "", seals.SSHSecret != ""
}

// kept is h when a save seals it (remembered, not empty), else nil.
func kept(h *config.SecretHolder) *config.SecretHolder {
	if h == nil || !h.Remember() || len(h.Value()) == 0 {
		return nil
	}
	return h
}

// browseKeyFile opens the file dialog on this machine's filesystem, where
// the key is read.
func (d *ConnectDialog) browseKeyFile() {
	start := strings.TrimSpace(d.fKeyFile.Value())
	if start == "" {
		start, _ = os.UserHomeDir()
		start += string(filepath.Separator)
	}
	d.app.fileDialog().ShowOpen("Select Key File", start, func(path string) {
		if path != d.fKeyFile.Value() {
			d.fKeyFile.SetValue(path)
			d.sshRouteEdited()
		}
	})
}

// preFillSSH loads c's SSH half, no secret typed for another kept; a saved
// record's state comes from its route_auth seal alone (PreFill ticks its
// Remember boxes and fills the secrets: tickSSHKept).
func (d *ConnectDialog) preFillSSH(c *config.Connection) {
	next := ""
	if c.SSH != nil {
		next = c.RecordID
	}
	d.endReauthOwner(next)
	d.sshRec = nil
	d.directSSL = "" // an untick restores the direct default
	d.clearSSHSecrets("")
	clear(d.unticked)
	d.cbSSH.SetChecked(c.SSH != nil)
	d.fSSHHost.SetValue("")
	d.fSSHPort.SetValue("")
	d.fSSHUser.SetValue("")
	d.fKeyFile.SetValue("")
	d.sshAuthChoice.Select(config.SSHAuthKey)
	if c.SSH != nil {
		rec := *c
		d.sshRec = &rec
		d.fSSHHost.SetValue(c.SSH.Host)
		if c.SSH.Port != 0 {
			d.fSSHPort.SetValue(strconv.Itoa(c.SSH.Port))
		}
		d.fSSHUser.SetValue(c.SSH.User)
		d.fKeyFile.SetValue(c.SSH.KeyFile)
		d.sshAuthChoice.Select(c.SSH.Auth)
		if d.app != nil && d.app.cfg != nil && rec.RecordID != "" && rec.SSHState == "" {
			rec.SSHState = config.SSHStateNotAuthorized
			if seals, p := d.sshSealsOf(rec.RecordID); p != nil {
				rec.SSHState = config.SSHStateValid
			} else if key, err := configKey(); err == nil {
				rec.SSHState = config.AuthorizeRoute(key, &rec, seals)
			}
		}
	}
	d.syncSSHRows()
}

// configKey reads the key the profile seals are made with.
func configKey() ([]byte, error) {
	p, err := config.OpenPrivateDir(config.ConfigDir())
	if err != nil {
		return nil, err
	}
	defer p.Close()
	return p.ReadKey()
}

// sshOptions completes c with the SSH half. The saved record's id, state
// and names carry over only while the route is the one it authorized:
// editing a route field starts a new draft.
func (d *ConnectDialog) sshOptions(c *config.Connection) error {
	port := 0
	if s := strings.TrimSpace(d.fSSHPort.Value()); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("the SSH port %q must be a number from 1 to 65535", s)
		}
		port = n
	}
	c.SSH = &config.SSHSettings{
		Host: strings.TrimSpace(d.fSSHHost.Value()), Port: port, User: strings.TrimSpace(d.fSSHUser.Value()),
		Auth: d.sshAuth(),
	}
	if d.sshUnsupported() {
		c.SSH.Auth = d.sshRec.SSH.Auth
	}
	if c.SSH.Auth == config.SSHAuthKey {
		c.SSH.KeyFile = strings.TrimSpace(d.fKeyFile.Value())
	}
	if r := d.sshRec; r != nil && sameRoute(*c, *r) {
		c.RecordID, c.SSHState, c.Name, c.Profile, c.MaxAllow = r.RecordID, r.SSHState, r.Name, r.Profile, r.MaxAllow
	}
	return nil
}

// sshNormalized is a normalized copy of c, its SSH settings its own.
func sshNormalized(c config.Connection) config.Connection {
	if c.SSH != nil {
		s := *c.SSH
		c.SSH = &s
	}
	config.NormalizeSSH(&c)
	return c
}

func sameRoute(a, b config.Connection) bool {
	a, b = sshNormalized(a), sshNormalized(b)
	return config.RouteOf(&a) == config.RouteOf(&b)
}

// sshEndpoint is the SSH host:port the preview names, 22 for a blank port.
func sshEndpoint(c config.Connection) string {
	c = sshNormalized(c)
	return net.JoinHostPort(c.SSH.Host, strconv.Itoa(c.SSH.Port))
}

// sshPreview is the Connection String page in SSH mode: the PostgreSQL
// half of an authorized route, 5432 for a blank port, else nothing; the
// note names the tunnel. No credential source is read.
func (d *ConnectDialog) sshPreview(opts config.Connection, portErr error) string {
	d.connStrNote.SetText(sshConnStrNote + " (" + sshEndpoint(opts) + ")")
	if portErr != nil {
		return "Cannot build a connection string: " + portErr.Error()
	}
	if opts.RecordID == "" || opts.SSHState != config.SSHStateValid {
		return ""
	}
	pg := sshNormalized(opts)
	pg.SSH, pg.Password = nil, ""
	s, err := db.BuildConnectionString(pg)
	if err != nil {
		return "Cannot build a connection string: " + err.Error()
	}
	return s
}

// sshSubmit is one SSH connect: what the dial is given and what a success
// saves.
type sshSubmit struct {
	opts            config.Connection
	secrets         db.SSHSecrets
	dbSave, sshSave *config.SecretHolder // a saved record's Remember boxes
	fields          bool                 // a saved record's database changed
	fresh           bool                 // a draft, saved with dbSave and sshSave on success
	remember        *config.SecretHolder // a prompt's Remember, set on success
	stamp           string               // the trust stores when a prompt was raised
}

// rememberEdit is h when a success must apply its Remember box: a secret
// typed and ticked, or the box unticked by the user; nil leaves the seal as
// it is.
func rememberEdit(h *config.SecretHolder, unticked bool) *config.SecretHolder {
	if h != nil && (h.Remember() && len(h.Value()) > 0 || !h.Remember() && unticked) {
		return h
	}
	return nil
}

// submitSSH validates a fresh draft (authorizing it), opens a
// saved record's credentials, then dials. Every refusal here precedes any
// service-file read or dial.
func (d *ConnectDialog) submitSSH(opts config.Connection) {
	if d.connecting {
		return
	}
	c := sshNormalized(opts)
	if !slices.Contains(sshAuthMethods(), c.SSH.Auth) {
		d.app.setStatus("Cannot connect: " + sshUnsupportedRec)
		return
	}
	if err := config.ValidateSSH(&c); err != nil {
		d.app.alertDialog().ShowAlert("Connect", "Cannot connect: "+err.Error())
		return
	}
	dbPass := config.NewSecret(config.SecretDBPassword, []byte(c.Password), d.cbRemember.Checked())
	var sshSecret *config.SecretHolder
	var untickedSSH bool
	switch c.SSH.Auth {
	case config.SSHAuthKey:
		sshSecret = config.NewSecret(config.SecretSSHPassphrase, []byte(d.fPassphrase.Value()), d.cbRememberPhrase.Checked())
		untickedSSH = d.unticked[d.cbRememberPhrase]
	case config.SSHAuthPassword:
		sshSecret = config.NewSecret(config.SecretSSHPassword, []byte(d.fSSHPassword.Value()), d.cbRememberSSHPass.Checked())
		untickedSSH = d.unticked[d.cbRememberSSHPass]
	}
	if c.SSHState != "" && c.SSHState != config.SSHStateValid {
		d.app.setStatus("Cannot connect: " + cmp.Or(d.sshNote.Text(), sshNotAuthorized))
		return
	}
	// A pick's saved secret left as filled is the saved one, not typed:
	// never re-saved, and never sent on a route it was not sealed for.
	if f := d.sshFilled; f.id != "" {
		if f.db != "" && c.Password == f.db {
			c.Password = ""
			dbPass = config.NewSecret(config.SecretDBPassword, nil, dbPass.Remember())
		}
		if sshSecret != nil && f.ssh != "" && string(sshSecret.Value()) == f.ssh {
			sshSecret = config.NewSecret(sshSecret.Kind(), nil, sshSecret.Remember())
		}
		if c.RecordID != f.id {
			d.dropFilled()
		}
	}
	s := &sshSubmit{}
	if c.RecordID == "" {
		// Authorized for this attempt only: saved on its success (sshDone).
		rec, err := d.app.cfg.DraftSSH(c, dbPass, sshSecret)
		if err != nil {
			d.app.alertDialog().ShowAlert("Connect", "Cannot connect: "+err.Error())
			return
		}
		c.RecordID, c.Name, c.SSHState = rec.RecordID, rec.Name, config.SSHStateValid
		s.fresh, s.dbSave, s.sshSave = true, dbPass, sshSecret
	} else {
		seals, p := d.sshSealsOf(c.RecordID)
		var savedDB, savedSSH *config.SecretHolder
		if p != nil {
			savedDB, savedSSH = p.db, p.ssh
		} else {
			key, err := configKey()
			if err != nil {
				d.app.setStatus("Cannot connect: the profile key does not open: " + err.Error())
				return
			}
			var st config.SSHState
			savedDB, savedSSH, st = config.OpenCredentials(key, &c, seals)
			if st != config.SSHStateValid && st != config.SSHStateNoSecretSaved {
				d.app.setStatus("Cannot connect: the saved credentials do not open (" + string(st) + ")")
				return
			}
		}
		s.dbSave, s.sshSave = rememberEdit(dbPass, d.unticked[d.cbRemember]), rememberEdit(sshSecret, untickedSSH)
		s.fields = c.Database != d.sshRec.Database
		if c.Password == "" && savedDB != nil {
			dbPass = savedDB
		}
		if sshSecret != nil && len(sshSecret.Value()) == 0 && savedSSH != nil {
			sshSecret = savedSSH
		}
		if c.SSH.Auth == config.SSHAuthPassword && len(sshSecret.Value()) == 0 {
			d.app.setStatus("Cannot connect: type the SSH password; none is saved")
			return
		}
	}
	c.Password = string(dbPass.Value())
	s.opts = c
	if sshSecret != nil && len(sshSecret.Value()) > 0 {
		if c.SSH.Auth == config.SSHAuthKey {
			s.secrets.Passphrase = sshSecret.Value
		} else {
			s.secrets.Password = sshSecret.Value
		}
	}
	d.startConnectWith(c, s, d.sshDial(s, nil))
	// After the connect's own status, so the warning is the one showing; on
	// the effective TLS, none for one the worker refuses undialled.
	eff, err := config.EffectiveSSHTLS(config.SnapshotOf(&c), "", config.OSTLSHost())
	if d.connecting && err == nil && eff.Mode != string(pgmo.SSLModeVerifyFull) && d.tabs.ActiveIndex() != connectTabProperties {
		d.app.setStatus("Warning: " + sshTLSWarning)
	}
}

// sshDial is s's dial for role, run in the worker. before, when set, is a
// prompt's answer applied first: on a trust stamp other than the one the
// prompt showed it writes nothing and nothing is dialled.
func (d *ConnectDialog) sshDial(s *sshSubmit, before func(context.Context) error) func(context.Context, db.Role) (*db.ServerConn, error) {
	return func(ctx context.Context, role db.Role) (*db.ServerConn, error) {
		if before != nil {
			if db.TrustStamp() != s.stamp {
				return nil, errSSHTrustChanged
			}
			if err := before(ctx); err != nil {
				return nil, err
			}
		}
		sc, err := db.ConnectSSH(ctx, s.opts, role, s.secrets)
		if sshNeedsInput(err) {
			s.stamp = db.TrustStamp()
		}
		return sc, err
	}
}

var errSSHTrustChanged = errors.New("ssh: the trust stores changed under a prompt")

// sshNeedsInput reports whether err asks the user: an unknown host key or
// a key's passphrase.
func sshNeedsInput(err error) bool {
	se, ok := errors.AsType[*db.SSHError](err)
	if !ok {
		return false
	}
	_, unknown := se.UnknownHostKey()
	return unknown || se.NeedsPassphrase()
}

// sshStatusOnly is the status-line text of an SSH result the Connect dialog
// handles itself (a prompt, a refusal before any dial), shown instead of
// the connection error alert.
func sshStatusOnly(err error) (string, bool) {
	switch cause := db.SSHCause(err); {
	case errors.Is(err, errSSHTrustChanged):
		return sshTrustChanged, true
	case sshNeedsInput(err):
		return "Waiting for your answer to the SSH prompt", true
	case errors.As(cause, new(*config.SSHTLSConflictError)):
		return "Cannot connect: " + cause.Error(), true
	case errors.Is(cause, config.ErrServiceStub):
		return "Cannot connect: pgMS could not prepare its copy of the service file " + config.ServiceFile(), true
	}
	return "", false
}

// sshDone is the dialog's handling of an SSH attempt's outcome while it is
// still current: a prompt, the TLS conflict on SSL Mode, a draft or the
// Remember boxes and a changed database saved.
func (d *ConnectDialog) sshDone(s *sshSubmit, err error) {
	ssh := cmp.Or(s.remember, s.sshSave)
	if err == nil && s.fresh {
		if rec, err := d.app.cfg.AddSSH(s.opts, s.dbSave, ssh); err != nil {
			d.sshSaveDone(err)
		} else {
			rec.SSHState = config.SSHStateValid
			d.sshRec = &rec
			d.sshPend[rec.RecordID] = &sshPending{kept(s.dbSave), kept(ssh)}
			d.app.saveConfig(d.sshSaveDone)
		}
		return
	}
	if err == nil {
		id, saved := s.opts.RecordID, false
		for _, h := range []*config.SecretHolder{s.dbSave, ssh} {
			if h != nil && d.app.cfg.SetSSHSecret(id, h) == nil {
				saved = true
			}
		}
		if s.fields && d.app.cfg.SetSSHFields(id, s.opts.Name, s.opts.Database) == nil {
			saved = true
			if r := d.sshRec; r != nil && r.RecordID == id {
				gen := r.Name == r.GeneratedName()
				r.Database = s.opts.Database
				if gen {
					r.Name = r.GeneratedName()
				}
			}
		}
		if p := d.sshPend[id]; p != nil {
			if s.dbSave != nil {
				p.db = kept(s.dbSave)
			}
			if ssh != nil {
				p.ssh = kept(ssh)
			}
		}
		if saved {
			d.app.saveConfig(d.sshSaveDone)
		}
		return
	}
	if se, ok := errors.AsType[*db.SSHError](err); ok {
		if offer, ok := se.UnknownHostKey(); ok {
			d.showTOFUPrompt(s, offer, err)
			return
		}
		if se.NeedsPassphrase() {
			d.showPassphrasePrompt(s, err)
			return
		}
	}
	if cause := db.SSHCause(err); errors.As(cause, new(*config.SSHTLSConflictError)) {
		d.sshTLSWarn.SetError(cause.Error())
		d.focusWidget(d.ddSSLMode)
	}
}

// sshSaveDone is an SSH profile save's done callback: a failure is logged
// and shown on the status line.
func (d *ConnectDialog) sshSaveDone(err error) {
	d.prunePending()
	if err != nil {
		d.app.logSaveError(err)
		d.app.setStatus("The SSH profile could not be saved: " + err.Error())
	}
}

// logSaveError is a config save's done callback that only logs a failure.
func (a *App) logSaveError(err error) {
	if err != nil {
		a.logStatus("save config: %v", err)
	}
}
