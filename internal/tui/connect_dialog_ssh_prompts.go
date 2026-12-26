package tui

// The Connect dialog's SSH prompts: an unknown host key (TOFU) and a key's
// passphrase. Each answers a finished attempt and starts a fresh one, only
// while that attempt's dialog still owns the prompt and the trust stores are
// as the prompt showed them (contracts/tui-ssh-page.md § Prompts).

import (
	"context"
	"fmt"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/widgets"
)

// sshPrompt is a prompt the Connect dialog holds for the attempt that failed
// with err; the dialog's d.sshPrompt is cleared when its owner closes or a
// new attempt starts.
type sshPrompt struct{ err error }

// tofuMessage is the TOFU confirmation's text.
func tofuMessage(o *db.HostKeyOffer) string {
	return fmt.Sprintf("The SSH host %s is not known.\n\nKey type:    %s\nFingerprint: %s\n\n"+
		"Compare this fingerprint with one obtained through a trusted channel "+
		"(for example ssh-keygen -lf on the bastion) before accepting.\n\nTrust this host key and connect?",
		o.Token, o.Type, o.Fingerprint)
}

// showTOFUPrompt asks whether to trust offer, defaulting to Decline; a yes
// pins it, then connects presenting it.
func (d *ConnectDialog) showTOFUPrompt(s *sshSubmit, offer *db.HostKeyOffer, err error) {
	p := &sshPrompt{err}
	d.sshPrompt = p
	d.app.confirmDialog().ShowConfirmDefaultNo("Unknown SSH Host Key", tofuMessage(offer), func(yes bool) {
		if d.sshPrompt != p {
			return
		}
		d.sshPrompt = nil
		if !yes {
			d.app.setStatus(sshPromptRefused)
			return
		}
		host, port := s.opts.SSH.Host, s.opts.SSH.Port
		s.secrets.Trusted = offer
		d.startConnectWith(s.opts, s, d.sshDial(s, func(ctx context.Context) error {
			return db.TrustHostKey(ctx, host, port, offer)
		}))
	})
}

// showPassphrasePrompt asks for the key file's passphrase.
func (d *ConnectDialog) showPassphrasePrompt(s *sshSubmit, err error) {
	p := &sshPrompt{err}
	d.sshPrompt = p
	d.app.passphraseDialog().Ask(s.opts.SSH.KeyFile, func(phrase []byte, remember, ok bool) {
		if d.sshPrompt != p {
			return
		}
		d.sshPrompt = nil
		if !ok {
			d.app.setStatus(sshPromptRefused)
			return
		}
		s.secrets.Passphrase = func() []byte { return phrase }
		s.remember = nil
		if remember {
			s.remember = config.NewSecret(config.SecretSSHPassphrase, phrase, true)
		}
		d.startConnectWith(s.opts, s, d.sshDial(s, func(context.Context) error { return nil }))
	})
}

// PassphraseDialog is the masked passphrase prompt: the key file, the
// passphrase and its Remember box.
type PassphraseDialog struct {
	*propsheet.FormDialog

	keyFile    *propsheet.NoteRow
	fPhrase    *widgets.InputField
	cbRemember *widgets.CheckBox
	onAnswer   func(phrase []byte, remember, ok bool)
}

func (a *App) passphraseDialog() *PassphraseDialog { return dialogOf(a, appless(NewPassphraseDialog)) }

// NewPassphraseDialog creates the dialog.
func NewPassphraseDialog() *PassphraseDialog {
	d := &PassphraseDialog{keyFile: propsheet.DynamicNote("")}
	d.fPhrase = widgets.NewInputField(core.PadRight("Passphrase", 12), 40, true)
	d.cbRemember = widgets.NewCheckBox("Remember passphrase")
	form := propsheet.NewForm(d.keyFile, propsheet.Note(""),
		propsheet.NewFieldRow(d.fPhrase), propsheet.NewFieldRow(d.cbRemember))
	d.FormDialog = propsheet.NewFormDialog("SSH Key Passphrase", 60, 10, form, []string{"OK", "Cancel"})
	d.OnButton = func(btn int) {
		answer, phrase, remember := d.onAnswer, []byte(d.fPhrase.Value()), d.cbRemember.Checked()
		d.onAnswer = nil
		d.fPhrase.SetValue("")
		d.Hide()
		if answer != nil {
			answer(phrase, remember, btn == 0)
		}
	}
	d.OnCancel = func() {
		answer := d.onAnswer
		d.onAnswer = nil
		d.fPhrase.SetValue("")
		d.Hide()
		if answer != nil {
			answer(nil, false, false)
		}
	}
	return d
}

// Ask shows the prompt for keyFile; answer runs on OK, and on Cancel with
// ok false.
func (d *PassphraseDialog) Ask(keyFile string, answer func(phrase []byte, remember, ok bool)) {
	d.keyFile.SetText("The key file " + keyFile + " is encrypted.")
	d.onAnswer = answer
	d.fPhrase.SetValue("")
	d.cbRemember.SetChecked(false)
	d.Show()
}
