package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/dump"
	"github.com/radix29/tuikit/dialogs"
)

// browseFile opens the file dialog on this machine's filesystem —
// pg_restore reads the archive where it runs, unlike SQL Server's RESTORE,
// which gossms browses the server for. A directory-format dump is picked by
// its toc.dat (dump.ArchivePath): the dialog chooses files.
func (d *RestoreDialog) browseFile() {
	start := strings.TrimSpace(d.fFile.Value())
	if start == "" {
		start, _ = os.UserHomeDir()
		start += string(filepath.Separator)
	}
	d.app.fileDialog().ShowOpen("Select Backup (a folder's toc.dat for the directory format)", start,
		func(path string) {
			d.fFile.SetValue(dump.ArchivePath(path))
			d.syncForm()
		})
}

// pickFromHistory opens the local backup history's archives (P13.6), in
// place of gossms's Backup History source: Restore... puts the one picked in
// the form, an unedited target following its database.
func (d *RestoreDialog) pickFromHistory() {
	d.app.backupHistoryDialog().show("Restore from Backup History", restorableBackups(), config.Cluster{}, historyDBServer,
		func(r config.BackupRecord) {
			if d.Visible() && d.mode == restoreModeForm {
				d.useArchive(r.Path, r.Database)
			}
		})
}

// useArchive names path in the file field and, unless the user typed their
// own target, makes dbName ("" to leave it) the target.
func (d *RestoreDialog) useArchive(path, dbName string) {
	d.fFile.SetValue(dump.ArchivePath(path))
	if dbName != "" {
		d.autoFillTarget(dbName)
	}
	d.syncForm()
}

// targetName is the database the form restores into: the field's name as
// filled from the catalog or an archive, as is; one the user typed folded
// as the server folds an identifier (pgsql.FoldIdent: Sales is sales,
// "Sales" keeps its case).
func (d *RestoreDialog) targetName() string {
	v := strings.TrimSpace(d.fTarget.Value())
	if v == d.lastAutoTarget {
		return v
	}
	return pgsql.FoldIdent(v)
}

// currentOptions assembles dump.RestoreOptions from the form; an error names
// the field that cannot be read.
func (d *RestoreDialog) currentOptions() (dump.RestoreOptions, error) {
	o := dump.RestoreOptions{
		Path:              dump.ArchivePath(d.fFile.Value()),
		Create:            d.cbCreate.Checked(),
		Clean:             d.cbClean.Checked(),
		IfExists:          d.cbIfExists.Checked(),
		SingleTransaction: d.cbSingleTx.Checked(),
		NoOwner:           d.cbNoOwner.Checked(),
		NoPrivileges:      d.cbNoPriv.Checked(),
		Contents:          d.contents(),
		DisableTriggers:   d.cbNoTrig.Checked(),
		NoComments:        d.cbNoComm.Checked(),
		NoTablespaces:     d.cbNoTblspc.Checked(),
	}
	if role := strings.TrimSpace(d.fRole.Value()); role != "" {
		o.Role = pgsql.FoldIdent(role)
	}
	if o.Path == "" {
		return o, errors.New("select a backup file")
	}
	jobs := strings.TrimSpace(d.fJobs.Value())
	n, err := strconv.Atoi(jobs)
	switch {
	case jobs == "":
		n = 1
	case err != nil || n < 1 || n > 128:
		return o, errors.New("jobs is a number from 1 to 128")
	}
	o.Jobs = n
	if !o.Create && d.targetName() == "" {
		return o, errors.New("a target database is required")
	}
	if d.pgRestore == nil {
		msg, _ := d.restingStatus()
		return o, errors.New(msg)
	}
	return o, nil
}

// validate checks the form without running anything and shows the
// pg_restore command line — gossms's Script, which shows the RESTORE
// statement. The password is not in it: the run hands it over in a file of
// its own. With --create the database connected to is Start's choice
// (restoreMaintenanceDB); postgres is shown.
func (d *RestoreDialog) validate() {
	o, err := d.currentOptions()
	if err != nil {
		d.setStatusMsg(err.Error(), true)
		return
	}
	co, err := d.sc.Options(db.RoleExplorer)
	if err != nil {
		d.setStatusMsg(err.Error(), true)
		return
	}
	connect := d.targetName()
	if o.Create {
		connect = "postgres"
	}
	cl, err := d.pgRestore.RestoreCommandLine(co, connect, o)
	if err != nil {
		d.setStatusMsg(err.Error(), true)
		return
	}
	d.setStatusMsg(backupValidPrefix+cl, false)
}

// analyze reads the archive with pg_restore --list in the background and
// switches to its view (gossms's Analyze and Backup Information); an
// unedited target follows the archive's database.
func (d *RestoreDialog) analyze() {
	path := dump.ArchivePath(d.fFile.Value())
	if path == "" {
		d.setStatusMsg("Select a backup file first.", true)
		return
	}
	if d.pgRestore == nil {
		d.setStatusMsg(d.restingStatus())
		d.statusErr = true
		return
	}
	d.setStatusMsg("Reading the backup...", false)
	app, c, list := d.app, d.pgRestore, d.listArchive
	ctx, seq := d.infoRun.BeginTimeout(d.sc.Server.Context(), childFetchTimeout)
	app.safego("reading the backup", func() {
		a, err := list(ctx, c, path)
		app.postAndWake(func() {
			if !d.infoRun.Done(seq) || !d.Visible() || d.mode != restoreModeForm {
				return
			}
			if err != nil {
				d.setStatusMsg(err.Error(), true)
				return
			}
			d.archive = a
			d.autoFillTarget(a.Database)
			d.applyRules()
			d.setStatusMsg(d.restingStatus())
			d.setMode(restoreModeInspect)
			d.SetTitle("Backup Information")
		})
	})
}

// backToForm returns from the inspect view to the option form.
func (d *RestoreDialog) backToForm() {
	d.setMode(restoreModeForm)
	d.SetTitle("Restore Database")
	d.syncForm()
}

// restorePlan is a restore Start has checked: what pg_restore is given,
// where it connects, and what pgMS does around it.
type restorePlan struct {
	o dump.RestoreOptions
	// target is the database restored into: the form's, or with --create
	// the archive's own; connect is where pg_restore connects (target, or
	// restoreMaintenanceDB's choice with --create).
	target, connect string
	// exists is whether target is there already; createFirst has pgMS
	// create it (no --create, and missing); release closes pgMS's own idle
	// connections to it before pg_restore drops it (--create --clean).
	exists, createFirst, release bool
	// entries is the archive's entry count, what the progress counts to; 0 for
	// a part of it, whose count the archive's list does not tell.
	entries int
	source  string
}

// planRestore checks o against the archive and the server's databases
// (names) and decides the restore: pg_restore's refusals said before it
// runs, and what --create needs. current is the database pgMS's own
// connection is on, which pg_restore cannot drop; target is the form's,
// unused with --create.
func planRestore(o dump.RestoreOptions, a *dump.Archive, names []string, current, target string) (restorePlan, error) {
	p := restorePlan{o: o, source: a.Path}
	if o.Contents == dump.ContentsAll {
		p.entries = len(a.Entries)
	}
	if o.Jobs > 1 && a.Format == dump.FormatTar {
		return p, errors.New("parallel jobs need the custom or directory format; this is a tar archive")
	}
	if !o.Create {
		p.target, p.connect = target, target
		p.exists = slices.Contains(names, target)
		p.createFirst = !p.exists
		if p.createFirst && o.Contents.NeedsTables() {
			return p, fmt.Errorf("database %q does not exist: these contents are restored into tables that are there already", target)
		}
		return p, nil
	}
	p.target = a.Database
	p.exists = slices.Contains(names, p.target)
	switch {
	case p.exists && !o.Clean:
		return p, fmt.Errorf("database %q already exists: --create makes it anew — tick --clean to drop it "+
			"first, or untick --create to restore into it", p.target)
	case p.exists && p.target == current:
		return p, fmt.Errorf("pgMS's connection is to %q, so it cannot be dropped and recreated: "+
			"connect to another database of the server first", p.target)
	}
	p.connect = restoreMaintenanceDB(names, p.target)
	p.release = p.exists
	return p, nil
}

// restoreMaintenanceDB is where pg_restore --create connects first: the
// postgres database, else template1 — never the database it creates.
func restoreMaintenanceDB(names []string, target string) string {
	if target != "postgres" && slices.Contains(names, "postgres") {
		return "postgres"
	}
	return "template1"
}

// startRestore checks the form, reads the archive and the server's
// databases in the background, then asks before touching an existing
// database or creating a missing one, and runs the restore.
func (d *RestoreDialog) startRestore() {
	if d.sc.Opts.SSH != nil {
		d.setStatusMsg(db.ErrToolsDirectOnly.Error(), true)
		return
	}
	o, err := d.currentOptions()
	if err != nil {
		d.setStatusMsg(err.Error(), true)
		return
	}
	target := d.targetName()
	d.setStatusMsg("Checking the backup and the target database...", false)
	app, sc, c, list := d.app, d.sc, d.pgRestore, d.listArchive
	ctx, seq := d.checkRun.BeginTimeout(sc.Server.Context(), childFetchTimeout)
	app.safego("preparing the restore", func() {
		a, err := list(ctx, c, o.Path)
		var dbs []*pgmo.Database
		if err == nil {
			dbs, err = sc.Server.Databases(ctx, pgmo.ObjectFilter{})
		}
		app.postAndWake(func() {
			if !d.checkRun.Done(seq) || !d.Visible() || d.mode == restoreModeProgress {
				return
			}
			if err != nil {
				d.backToFormWith(err.Error())
				return
			}
			d.archive = a
			names := slicex.Map(dbs, func(x *pgmo.Database) string { return x.Name })
			p, err := planRestore(o, a, names, sc.Server.CurrentDatabase(), target)
			if err != nil {
				d.backToFormWith(err.Error())
				return
			}
			d.setStatusMsg(d.restingStatus())
			d.confirmRestore(p)
		})
	})
}

// backToFormWith shows msg as an error on the form, from whichever view
// Start was pressed in.
func (d *RestoreDialog) backToFormWith(msg string) {
	if d.mode != restoreModeForm {
		d.backToForm()
	}
	d.setStatusMsg(msg, true)
}

// confirmRestore asks before the restore: an existing database behind
// retyping its first four characters (gossms's confirmOverwrite), a missing
// one with a Yes/No to create it. --create of a database that is not there
// asks nothing: it is what was ticked.
func (d *RestoreDialog) confirmRestore(p restorePlan) {
	proceed := func() {
		if d.Visible() && d.mode != restoreModeProgress {
			d.beginRestore(p)
		}
	}
	switch {
	case p.exists:
		msg := fmt.Sprintf("Database %q already exists. ", p.target)
		switch {
		case p.o.Create:
			msg += "It is dropped and created anew from the backup."
		case p.o.Clean:
			msg += "The backup's objects are dropped in it and recreated."
		case p.o.Contents.NeedsTables():
			msg += "The backup's " + strings.ToLower(backupContentsLabel(p.o.Contents)) + " is added to its tables."
		default:
			msg += "The backup's objects are added to it; one it already has fails (no --clean)."
		}
		prefix := p.target
		if r := []rune(prefix); len(r) > 4 {
			prefix = string(r[:4])
		}
		d.app.confirmTypedDialog().ShowTypedConfirm("Confirm Restore", msg, prefix, func(ok bool) {
			if ok {
				proceed()
			}
		})
	case p.createFirst:
		d.app.confirmDialog().ShowConfirm("Create Database",
			fmt.Sprintf("Database %q does not exist. Create it (from template0) and restore into it?", p.target),
			func(ok bool) {
				if ok {
					proceed()
				}
			})
	default:
		proceed()
	}
}

// beginRestore switches to the progress view and runs the plan as a
// Background Task: the database created or released first when the plan
// says so, then pg_restore, its --verbose lines the task's message and its
// entries restored, out of the archive's, the percentage.
func (d *RestoreDialog) beginRestore(p restorePlan) {
	a, sc, c, run, create := d.app, d.sc, d.pgRestore, d.runRestore, d.createDatabase
	if !a.requireConn(sc) {
		return
	}
	// Parented on the connection, so a disconnect cancels it.
	task, ctx := a.tasks.Start(sc.Server.Context(), "Restore "+p.target)
	task.Progress, task.Message = -1, "Starting "+c.String()+"..."
	var result *dump.RestoreResult // read and set on the UI goroutine
	d.showProgress(task, p.target, p.source, func() string { return restoreDoneMessage(result) })

	a.safegoRepair("the restore", a.backupRepair(task), func() {
		var res *dump.RestoreResult
		var err error
		switch {
		case p.createFirst:
			a.tasks.Progress(task, -1, fmt.Sprintf("Creating database %q...", p.target))
			err = create(ctx, sc, p.target)
		case p.release:
			sc.Server.ReleaseDatabase(ctx, p.target)
		}
		if err == nil {
			var pct atomic.Int64
			pct.Store(-1)
			prog := &throttledProgress{post: func(msg string) { a.tasks.Progress(task, int(pct.Load()), msg) }}
			steps := 0
			p.o.Progress = func(line string) {
				if dump.RestoreStep(line) {
					steps++
					if p.entries > 0 {
						pct.Store(int64(min(steps*100/p.entries, 99)))
					}
				}
				prog.report(line)
			}
			res, err = run(ctx, c, sc, p.connect, p.o)
			prog.stop()
		}
		a.postAndWake(func() {
			result = res
			if p.createFirst || p.o.Create {
				// A database created, kept even when the restore then failed.
				a.explorer.ReloadFolders(sc, folderOf("", NodeDatabases, NodeTemplateDatabases))
			}
			a.tasks.Finish(task, err)
		})
	})
}

// showProgress replaces the form or the inspect view with task's progress
// view until the dialog is hidden; done words its success.
func (d *RestoreDialog) showProgress(task *Task, target, source string, done func() string) {
	d.abandonLoads() // an Analyze still reading has no view to come back to
	d.mode = restoreModeProgress
	d.SetTitle("Restore Database - Progress")
	d.ShowTaskProgress(dialogs.NewTaskProgress(task, dialogs.TaskProgressView{
		Header:  []string{"Database : " + target, "Source   : " + source},
		Message: taskProgressMessage("Restore", done),
	}, restoreCancelLabel))
}

// restoreDoneMessage is a finished restore's success message, with
// pg_restore's warnings when it gave any.
func restoreDoneMessage(r *dump.RestoreResult) string {
	msg := "Restore completed successfully."
	if r != nil {
		msg += warningsNote(r.Warnings)
	}
	return msg
}
