package tui

import (
	"cmp"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// reauthorize is Re-authorize route…: a confirmation showing the whole
// route the record will be bound to and the endpoint's host-key trust; a
// yes replaces the record (config.ReauthJob) only while this
// dialog still shows it, the record is unchanged and the trust is the one
// shown. The trust read and the write each take a lock for up to 5 s, so
// they run off the UI goroutine, no config save starting meanwhile. The
// SSH secret is not re-entered: its rows are hidden while locked. One runs at
// a time, from the press to the write's end (reauthBusy).
func (d *ConnectDialog) reauthorize() {
	a, r := d.app, d.sshRec
	if r == nil || a == nil || a.cfg == nil {
		return
	}
	if d.reauthBusy {
		a.setStatus("Re-authorize is already running")
		return
	}

	id := r.RecordID
	snap, ok := a.cfg.SSHSnapshot(id)
	intent, err := d.currentOptions()
	if !ok || err != nil || intent.SSH == nil {
		a.setStatus("Cannot re-authorize: the profile is gone or cannot be edited")
		return
	}
	c := sshNormalized(intent)
	dbH := config.NewSecret(config.SecretDBPassword, []byte(c.Password), d.cbRemember.Checked())
	c.Password = ""
	owns := func() bool { return d.Visible() && d.sshRec != nil && d.sshRec.RecordID == id }
	d.reauthBusy = true
	a.safegoRepair("re-authorize trust", func() { d.reauthBusy = false }, func() {
		trust, err := db.TrustDecision(c.SSH.Host, c.SSH.Port)
		a.postAndWake(func() {
			d.reauthBusy = false
			a.modals.Sync()
			switch {
			case !owns():
				a.setStatus("Not re-authorized: the dialog closed or another profile was picked")
			case err != nil:
				a.setStatus("Cannot re-authorize: " + err.Error())
			case a.modals.Top() != Dialog(d): // a confirmation or another dialog opened meanwhile
				a.setStatus("Not re-authorized: another dialog is open; press Re-authorize route… again")
			default:
				d.reauthBusy = true
				a.confirmDialog().ShowConfirmDefaultNo("Re-authorize Route", reauthorizeMessage(c, kept(dbH) != nil, trust), func(yes bool) {
					d.reauthBusy = false
					if yes {
						d.reauthorizeRun(snap, c, dbH, trust, owns)
					}
				})
			}
		})
	})
}

// reauthorizeRun writes a confirmed Re-authorize in the background and
// applies it to the dialog if it still shows the record.
func (d *ConnectDialog) reauthorizeRun(snap config.SSHRecordSnapshot, c config.Connection, dbH *config.SecretHolder, trust string, owns func() bool) {
	a := d.app
	if !owns() {
		a.setStatus("Not re-authorized: the dialog closed or another profile was picked")
		return
	}
	id := d.sshRec.RecordID
	ended := new(atomic.Bool)
	j, err := a.cfg.BeginReauthorize(snap, c, dbH, nil, func() error {
		if ended.Load() {
			return errReauthOwnerEnded
		}
		return db.CheckTrustDecision(c.SSH.Host, c.SSH.Port, trust)
	})
	if err != nil {
		a.setStatus("Not re-authorized: " + err.Error())
		return
	}
	ran := make(chan struct{})
	a.saves.reauth, a.saves.reauthRan, d.reauthBusy = j, ran, true
	d.reauthEnded, d.reauthID = ended, id
	a.setStatus("Re-authorizing…")
	done := false
	finish := func(panicked bool) {
		if done {
			return
		}
		done = true
		rec, err := a.cfg.EndReauthorize(j)
		a.saves.reauth, a.saves.reauthRan, d.reauthBusy = nil, nil, false
		d.reauthEnded = nil
		if a.saves.job == nil && len(a.saves.waiting) > 0 {
			a.startConfigSave()
		}
		switch {
		case panicked:
			a.setStatus("Not re-authorized: internal error (see the log)")
		case err != nil:
			a.setStatus("Not re-authorized: " + err.Error())
		default:
			a.setStatus("Route re-authorized")
		}
		if !d.Visible() {
			return
		}
		mine := owns()
		d.reloadHistory()
		d.refreshConnectionTitles()
		if !mine || panicked || err != nil && !errors.Is(err, config.ErrProfileChanged) {
			d.syncHistorySelection()
			return
		}
		i := historyIndexOf(d, rec.RecordID)
		if err != nil {
			// The form shows what the file now holds, or nothing.
			if i = historyIndexOf(d, id); i < 0 {
				d.resetForm()
				return
			}
		}
		if i >= 0 {
			pw := d.fPassword.Value()
			d.history.SetSelected(i)
			d.applyHistory(i)
			d.fPassword.SetValue(pw)
		}
	}
	savesInFlight.Add(1)
	a.safegoRepair("re-authorize", func() { finish(true) }, func() {
		defer savesInFlight.Done()
		defer close(ran)
		j.Run()
		a.postAndWake(func() { finish(false) })
	})
}

// errReauthOwnerEnded refuses a Re-authorize write whose dialog closed or
// moved to another record while it waited for the lock.
var errReauthOwnerEnded = errors.New("the dialog closed or another profile was picked")

// endReauthOwner ends a running Re-authorize write's owner unless the dialog
// goes on showing its record: next is the record shown from now on, "" for
// none. The worker reads the flag under the file lock, never owns().
func (d *ConnectDialog) endReauthOwner(next string) {
	if d.reauthEnded != nil && next != d.reauthID {
		d.reauthEnded.Store(true)
		d.reauthEnded = nil
	}
}

// historyIndexOf is the History row of record id, -1 if none.
func historyIndexOf(d *ConnectDialog, id string) int {
	return slices.IndexFunc(d.historyConns, func(h config.Connection) bool { return h.RecordID == id })
}

// reauthorizeMessage is the confirmation: every field the route binds, the
// database as context, the secrets kept and the host-key trust.
func reauthorizeMessage(c config.Connection, keepDB bool, trust string) string {
	var b strings.Builder
	b.WriteString("Bind this profile to the route below? It is saved as a new profile; the old one is removed.\n\n")
	b.WriteString("SSH: " + quoted(c.SSH.User) + "@" + quoted(net.JoinHostPort(c.SSH.Host, strconv.Itoa(c.SSH.Port))))
	if c.SSH.Auth == config.SSHAuthKey {
		b.WriteString(", key file " + quoted(c.SSH.KeyFile))
	} else {
		b.WriteString(", " + string(c.SSH.Auth))
	}
	b.WriteString("\nDatabase server: " + quoted(c.User) + "@" + quoted(net.JoinHostPort(c.Host, strconv.Itoa(c.Port))))
	b.WriteString("\nSSL Mode: " + string(c.SSLMode) + ", root certificate: " + cmp.Or(quoted(c.SSLRootCert), "none"))
	b.WriteString("\nCustom Properties: " + cmp.Or(quoted(propertiesText(c.ExtraProperties)), "none"))
	b.WriteString("\nDatabase (context, not bound): " + cmp.Or(quoted(c.Database), "default"))
	remember := "nothing"
	if keepDB {
		remember = "database password"
	}
	b.WriteString("\nRemember: " + remember)
	b.WriteString("\nHost key: " + cmp.Or(trust, "not yet trusted; confirmed on first connect"))
	return b.String()
}

// quoted is s, quoted when it holds a control character: a tampered value
// cannot forge a line of the confirmation.
func quoted(s string) string {
	if strings.ContainsFunc(s, unicode.IsControl) {
		return strconv.Quote(s)
	}
	return s
}

// propertiesText is extra's keys and values sorted by key, as typed when
// they do not parse.
func propertiesText(extra string) string {
	m, err := db.ParseExtraProperties(extra)
	if err != nil {
		return extra
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for i, k := range keys {
		keys[i] = k + "=" + m[k]
	}
	return strings.Join(keys, " ")
}
