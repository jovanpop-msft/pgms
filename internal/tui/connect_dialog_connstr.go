package tui

// The Connect dialog's Connection String page: the editable string, parsed
// back into the fields when it is left, and its right-click menu.

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
)

// refreshConnStr rebuilds the Connection String tab from the fields — the
// real password never written (db.BuildConnectionString masks it) — and
// the password note. A setting Connect would refuse shows as that error.
// Text typed into the editor and not yet applied is left alone, as is
// unchanged text: SetText resets the cursor and selection, which would wipe
// a mouse selection on every click.
func (d *ConnectDialog) refreshConnStr() {
	if d.usingEntra() {
		d.passwordNote.SetText("")
		d.connStrBuilt = ""
		d.fConnStr.SetText("")
		return
	}
	opts, portErr := d.currentOptions()
	if d.sshOn() {
		// No credential source is read for an SSH draft.
		d.passwordNote.SetText("")
		d.syncSSHNote()
		if !d.connStrEdited() {
			d.connStrBuilt = d.sshPreview(opts, portErr)
			if d.fConnStr.Text() != d.connStrBuilt {
				d.fConnStr.SetText(d.connStrBuilt)
			}
		}
		return
	}
	d.connStrNote.SetText("")
	note := ""
	if src := db.PasswordSource(opts); src != "" && portErr == nil {
		note = "No password typed: " + src + " supplies one"
	}
	d.passwordNote.SetText(note)
	if d.connStrEdited() {
		return
	}
	s, err := db.BuildConnectionString(opts)
	switch {
	case portErr != nil:
		s = "Cannot build a connection string: " + portErr.Error()
	case err != nil:
		s = "Cannot build a connection string: " + err.Error()
	}
	d.connStrBuilt = s
	if d.fConnStr.Text() != s {
		d.fConnStr.SetText(s)
	}
}

// connStrEdited reports whether the Connection String editor holds text the
// fields did not build: typed, and not yet applied.
func (d *ConnectDialog) connStrEdited() bool {
	return d.fConnStr.Text() != d.connStrBuilt
}

// setConnStrErr records why the typed string did not parse ("" for none),
// shown under the editor.
func (d *ConnectDialog) setConnStrErr(msg string) {
	d.connStrErr = msg
	if msg == "" {
		d.connStrHint.Clear()
	} else {
		d.connStrHint.SetError(msg)
	}
}

// applyConnStr parses text typed into the Connection String tab into the
// fields (applyConnString), reporting whether the editor may be left: true
// for text that parsed, or that was not edited. A failure keeps the text
// and shows why under it.
func (d *ConnectDialog) applyConnStr() bool {
	if d.usingEntra() {
		return true
	}
	if !d.connStrEdited() {
		return true
	}
	if err := d.applyConnString(d.fConnStr.Text()); err != nil {
		d.setConnStrErr(err.Error())
		return false
	}
	d.setConnStrErr("")
	// Applied: no longer typed text, so refreshConnStr rewrites it in the
	// fields' own form.
	d.connStrBuilt = d.fConnStr.Text()
	d.refreshConnStr()
	return true
}

// applyConnString fills the form from a libpq connection string,
// keyword/value or URI. A parameter the string leaves out clears its field,
// since the string is the whole connection; the password as
// pgmo.MaskedPassword keeps the password the form holds. Runtime parameters
// replace Custom Properties. A parameter the dialog has no field for
// (application_name, which pgMS sets, sslcert, target_session_attrs, …) is
// refused rather than dropped, so the form never dials something other than
// the text says.
func (d *ConnectDialog) applyConnString(s string) error {
	if d.usingEntra() {
		return fmt.Errorf("%s", entraUnsupportedMessage)
	}
	if d.sshOn() {
		keys, err := pgmo.ConnectionStringKeys(strings.TrimSpace(s))
		if err != nil {
			return err
		}
		if slices.Contains(keys, "service") {
			return fmt.Errorf("an SSH route takes no service")
		}
	}
	o, err := pgmo.ParseConnectionString(strings.TrimSpace(s))
	if err != nil {
		return err
	}
	var unsupported []string
	if o.ApplicationName != "" {
		unsupported = append(unsupported, "application_name")
	}
	if o.ConnectTimeout != 0 {
		unsupported = append(unsupported, "connect_timeout")
	}
	if o.TargetSessionAttrs != "" {
		unsupported = append(unsupported, "target_session_attrs")
	}
	if o.SSLCert != "" {
		unsupported = append(unsupported, "sslcert", "sslkey")
	}
	// What no field holds stays in ConnString as keyword/value text; hosts on
	// different ports leave host and port both there.
	for kw := range strings.FieldsSeq(o.ConnString) {
		switch k, _, _ := strings.Cut(kw, "="); k {
		case "host":
		case "port":
			unsupported = append(unsupported, "a different port per host")
		default:
			unsupported = append(unsupported, k)
		}
	}
	if len(unsupported) > 0 {
		return fmt.Errorf("the dialog has no field for %s", strings.Join(unsupported, ", "))
	}
	d.fHost.SetValue(o.Host)
	d.fPort.SetValue("")
	if o.Port != 0 {
		d.fPort.SetValue(strconv.Itoa(o.Port))
	}
	d.fDatabase.SetValue(o.Database)
	d.fUser.SetValue(o.User)
	if o.Password != pgmo.MaskedPassword {
		d.fPassword.SetValue(o.Password)
	}
	d.setSSLMode(o.SSLMode)
	d.fRootCert.SetValue(o.SSLRootCert)
	d.setService(o.Service)
	props := slicex.Map(slices.Sorted(maps.Keys(o.Params)), func(k string) string { return k + "=" + o.Params[k] })
	d.fExtraProps.SetText(strings.Join(props, "\n"))
	for _, f := range d.inputFields() {
		f.ShowFromStart()
	}
	return nil
}

// showConnStrMenu is the Connection String editor's right-click menu: the
// text-field items plus Copy Connection String (the masked text). The editor
// is focused by then (HandleMouse), so the items reach it through the app's
// clipboard target like Ctrl+C and Ctrl+A.
func (d *ConnectDialog) showConnStrMenu(x, y int) {
	if d.usingEntra() {
		d.app.setStatus(entraUnsupportedMessage)
		return
	}
	a := d.app
	ed := d.fConnStr
	a.contextMenu.Show(x, y, []controls.MenuItem{
		{Label: "Cut", Shortcut: "Ctrl+X", Action: a.cutSelection, Enabled: ed.HasSelection},
		{Label: "Copy", Shortcut: "Ctrl+C", Action: a.copySelection, Enabled: ed.HasSelection},
		{Label: "Paste", Shortcut: "Ctrl+V", Action: a.pasteFromClipboard},
		{Label: "Copy Connection String", Action: func() { a.copyWithStatus(ed.Text()) },
			Enabled: func() bool { return ed.Text() != "" }},
		{Divider: true},
		{Label: "Select All", Shortcut: "Ctrl+A", Action: a.selectAllInTarget,
			Enabled: func() bool { return ed.Text() != "" }},
	})
	a.contextMenu.MarkContext()
}
