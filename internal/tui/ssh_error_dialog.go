package tui

// The SSH Connection Error dialog (contracts/tui-ssh-page.md § SSH
// connection error dialog): an interactive SSH connect failure's local
// text, its attempt id and typed details, and Save diagnostics…, which
// writes the report frozen when the error was published.

import (
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/dialogs"
)

const (
	saveDiagnosticsLabel = "Save diagnostics…"
	sshErrorW            = 78
)

// SSHErrorDialog shows one *db.SSHError and pins its report for as long as
// it shows it.
type SSHErrorDialog struct {
	dialogs.MessageDialog
	app     *App
	attempt string
	report  []string
	write   func(path string, data []byte, replace bool) error // config.WriteUserFile
}

// NewSSHErrorDialog creates the dialog.
func NewSSHErrorDialog(app *App) *SSHErrorDialog {
	d := &SSHErrorDialog{app: app, write: config.WriteUserFile}
	d.InitMessage(dialogs.MessageDialogSpec{
		Title: "SSH Connection Error", W: sshErrorW, H: 18,
		OnButton: func(i int) { d.activate(d.Buttons()[i]) },
	})
	return d
}

// ShowError opens the dialog for se, a failed connect to target. A
// provisional error shows its fixed text only.
func (d *SSHErrorDialog) ShowError(target string, se *db.SSHError) {
	d.attempt, d.report = se.AttemptID, se.Report()
	lines := []dialogs.MessageLine{{Text: "Could not connect to " + target + ":", Wrap: true}, {Text: db.ErrText(db.RouteSSH, se), Wrap: true}}
	buttons := []string{"OK"}
	if se.Final() {
		lines = append(lines, dialogs.MessageLine{}, dialogs.MessageLine{Text: "Attempt " + se.AttemptID})
		detail := func(k, v string) {
			if v != "" && !strings.ContainsFunc(v, unicode.IsControl) {
				lines = append(lines, dialogs.MessageLine{Text: k + ": " + v, Indent: 2, Wrap: true})
			}
		}
		detail("phase", string(se.Phase))
		for _, f := range se.Fields {
			detail(f.Key, f.Value)
		}
		if se.Store != "" {
			where := se.StorePath
			if se.StoreLine > 0 {
				where += ":" + strconv.Itoa(se.StoreLine)
			}
			detail("store", se.Store+" "+where)
		}
		buttons = append(buttons, saveDiagnosticsLabel)
	}
	// The text rows are H-6, each W-4-Indent wide (MessageDialog.Draw).
	rows := 0
	for _, l := range lines {
		rows += max(1, len(core.WrapText(l.Text, sshErrorW-4-l.Indent)))
	}
	d.SetSize(sshErrorW, rows+6)
	d.SetLines(lines)
	d.SetButtons(buttons, 0)
	d.Show()
}

func (a *App) sshErrorDialog() *SSHErrorDialog { return dialogOf(a, NewSSHErrorDialog) }

func (d *SSHErrorDialog) activate(label string) {
	if label != saveDiagnosticsLabel {
		d.Hide()
		return
	}
	a, report, write := d.app, d.report, d.write
	a.fileDialog().ShowSave("Save Diagnostics", "pgms-ssh-"+d.attempt+".txt", func(path string) {
		// The file dialog chooses an existing path only after its overwrite
		// prompt was confirmed; a file appearing after that is refused by
		// the exclusive create.
		_, statErr := os.Lstat(path)
		replace := statErr == nil
		data := []byte(strings.Join(report, "\n") + "\n")
		a.safego("saving SSH diagnostics", func() {
			err := write(path, data, replace)
			a.postAndWake(func() {
				if err != nil {
					a.setStatus("Could not save SSH diagnostics: " + err.Error())
					return
				}
				a.setStatus("Saved SSH diagnostics to " + path)
			})
		})
	})
}
