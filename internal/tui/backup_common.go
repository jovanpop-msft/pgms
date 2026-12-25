package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/dump"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/widgets"
)

// backup_common.go holds what the Backup (backup_dialog.go) and Restore
// (restore_dialog.go) dialogs share (gossms 1613e24866d7, backup_common.go):
// the form's rows and status line, the progress view's wording (the view is
// FormDialog.ShowTaskProgress's), and the throttle on a client tool's progress
// lines; and the local backup history (P13.6) they write and read.

// formStatus is a form's status line (FormDialog.StatusFrame), which the
// dialog wraps into its StatusRows. pg_dump's and libpq's errors run long
// ("connection to server at … failed: … Is the server running on that host and
// accepting TCP/IP connections?"), and so does Validate's command line: on one
// clipped line, the part saying what went wrong is cut off.
func formStatus(text string, isErr bool) widgets.StateFrame {
	frame := widgets.StateFrame{Text: text}
	if isErr {
		frame.Severity = widgets.StateError
	}
	return frame
}

// serverRow is a form's first line: the connection, clipped rather than
// wrapped, so a long host name does not push the form into scrolling.
func serverRow(sc *db.ServerConn) *styledLinesRow {
	return &styledLinesRow{lines: [][]textSpan{{
		{style: theme.StyleDialog, text: backupLabel("Server:") + sc.Label()},
	}}}
}

// fieldRows borrows each field as a form row of its own.
func fieldRows(fields ...propsheet.Field) []propsheet.Row {
	return slicex.Map(fields, func(f propsheet.Field) propsheet.Row { return propsheet.NewFieldRow(f) })
}

// pathRow is a path field taking the width its buttons leave.
func pathRow(path *widgets.InputField, buttons ...*widgets.Button) propsheet.Row {
	cols := []propsheet.FormColumn{{MinWidth: 20, Rows: fieldRows(path)}}
	for _, b := range buttons {
		cols = append(cols, propsheet.FormColumn{Width: b.Width(), Rows: fieldRows(b)})
	}
	return propsheet.Columns(cols...)
}

// besideRow puts fields on one line, each gap columns after the one before.
func besideRow(left propsheet.Field, gap int, right ...propsheet.Field) propsheet.Row {
	fields := append([]propsheet.Field{left}, right...)
	cols := make([]propsheet.FormColumn, len(fields))
	for i, f := range fields {
		cols[i] = propsheet.FormColumn{Width: f.Bounds().W, Rows: fieldRows(f)}
		if i < len(fields)-1 {
			cols[i].Width += gap - 1 // Columns leaves one column between them itself
		}
	}
	return propsheet.Columns(cols...)
}

// allowTick greys cb, unticked, unless ok.
func allowTick(cb *widgets.CheckBox, ok bool) {
	if !ok {
		cb.SetChecked(false)
	}
	cb.SetEnabled(ok)
}

// taskProgressMessage is the progress views' wording
// (dialogs.TaskProgressView.Message): the operation's name in it, and done,
// when set, the success message in place of "<verb> completed
// successfully.".
func taskProgressMessage(verb string, done func() string) func(*Task) (string, bool) {
	return func(t *Task) (string, bool) {
		switch {
		case t.Done && t.Cancelled:
			return verb + " cancelled.", true
		case t.Done && t.Err != nil:
			return "Failed: " + t.Err.Error(), true
		case t.Done && done != nil:
			return done(), false
		case t.Done:
			return verb + " completed successfully.", false
		case t.Message == "":
			return "Starting " + strings.ToLower(verb) + "...", false
		}
		return t.Message, false
	}
}

// dumpDoneMessage is a finished dump's success message: the size written, and
// the tool's warnings when it gave any.
func dumpDoneMessage(r *dump.DumpResult) string {
	if r == nil {
		return "Backup completed successfully."
	}
	return fmt.Sprintf("Backup completed successfully: %s written.", core.FormatBytes(r.Bytes)) +
		warningsNote(r.Warnings)
}

// warningsNote is the tail of a success message counting the tool's warnings;
// "" without any.
func warningsNote(warnings []string) string {
	if len(warnings) == 0 {
		return ""
	}
	return fmt.Sprintf(" %d warning(s): %s", len(warnings), strings.Join(warnings, " "))
}

// progressThrottle is the least time between two of a run's progress
// posts: pg_dump and pg_restore write a verbose line per object, thousands
// on a large database, and each post is a redraw.
const progressThrottle = 100 * time.Millisecond

// throttledProgress posts a run's progress lines at most once per
// progressThrottle — the tool writes one per object, thousands on a large
// database, and each post is a redraw — but never drops the latest: a line
// held back is posted when the interval ends, so a tool gone quiet (waiting
// on a lock) shows what it is waiting at. Safe from any goroutine.
type throttledProgress struct {
	post func(msg string)

	mu      sync.Mutex
	last    time.Time // when the last post went
	msg     string    // the latest line
	pending bool      // a post of msg is scheduled
	stopped bool      // the run is over: nothing more is posted
}

// report takes the run's latest line.
func (p *throttledProgress) report(msg string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.msg = msg
	if p.pending || p.stopped {
		return
	}
	wait := progressThrottle - time.Since(p.last)
	if wait <= 0 {
		p.last = time.Now()
		p.post(msg)
		return
	}
	p.pending = true
	time.AfterFunc(wait, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.pending = false
		if !p.stopped {
			p.last = time.Now()
			p.post(p.msg)
		}
	})
}

// stop ends the posts once the run has returned: its finish says the rest.
func (p *throttledProgress) stop() {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
}

// recordBackup adds a backup that succeeded to the local history
// (config.Backups, beside config.json) and saves it: PostgreSQL keeps none of
// pg_dump's runs. Called on the run's goroutine, off the UI's; a failure to
// save is logged, the backup itself being done.
func (a *App) recordBackup(r config.BackupRecord) {
	if abs, err := filepath.Abs(r.Path); err == nil {
		r.Path = abs
	}
	h := config.Backups()
	err := h.Record(r)
	if err == nil {
		err = h.Save()
	}
	if err != nil {
		a.logStatus("backup history: %v", err)
	}
}

// backupDir is the folder a generated destination goes in: the session's
// last backup started of the dialog's kind, else the history's newest of
// that kind, else the home directory.
func backupDir(sessionDir, kind string) string {
	if sessionDir != "" {
		return sessionDir
	}
	if dir := config.Backups().LastDir(kind); dir != "" {
		return dir
	}
	dir, _ := os.UserHomeDir()
	return dir
}
