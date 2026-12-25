package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/dump"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/dialogs"
	"github.com/radix29/tuikit/loop"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/widgets"
)

// BackupDialog is Back Up Database (Object Explorer, a database or the
// Databases folder): gossms's dialog (1613e24866d7, backup_dialog.go) — an
// option form, then an in-place progress view of the backup run as a
// Background Task, whose Hide leaves it running — over the local pg_dump
// (internal/dump, P13.3) instead of a server-side BACKUP. What PostgreSQL
// changes: the destination is on this machine, not the server; the backup
// type is pg_dump's format and contents; there is no verify, checksum or
// copy-only; and a dump can be limited to schemas and tables.
//
// The form is a propsheet.FormDialog's (gossms daa66e5), its choices typed
// (ff03fe5); the progress view replaces it in place.
type BackupDialog struct {
	*propsheet.FormDialog
	app *App
	sc  *db.ServerConn

	mode int

	ddDatabase *widgets.DropDown
	ddFormat   *widgets.DropDown
	fJobs      *widgets.InputField
	ddContents *widgets.DropDown
	ddCompress *widgets.DropDown
	fDest      *widgets.InputField
	btnBrowse  *widgets.Button
	fSchemas   *widgets.InputField
	fExSchemas *widgets.InputField
	fTables    *widgets.InputField
	fExTables  *widgets.InputField
	fExData    *widgets.InputField
	cbNoOwner  *widgets.CheckBox
	cbNoPriv   *widgets.CheckBox
	cbCreate   *widgets.CheckBox
	cbClean    *widgets.CheckBox
	cbIfExists *widgets.CheckBox

	databaseChoice *widgets.DropDownBinding[string]
	formatChoice   *widgets.DropDownBinding[dump.Format]
	contentsChoice *widgets.DropDownBinding[dump.Contents]
	compressChoice *widgets.DropDownBinding[string] // a dump.Compress value

	status    string
	statusErr bool

	// lastAutoDest is the destination the dialog last generated; a change of
	// database, format or compression regenerates the field only while it
	// still holds that (the user has not typed or browsed one). prevDB,
	// prevFormat and prevCompress detect those changes.
	lastAutoDest string
	prevDB       string
	prevFormat   dump.Format
	prevCompress string
	// confirmedDest is a destination whose overwrite the file dialog has
	// already confirmed, so Start Backup does not ask twice.
	confirmedDest string
	// lastDir is the folder of the last backup started this session, where
	// the next generated destination goes (backupDir).
	lastDir string

	// encodings are the listed databases' own, by name (DumpOptions.Encoding).
	encodings map[string]string

	// dbListRun is the Database dropdown's fetch and toolRun the search for
	// pg_dump; both superseded by each showing and abandoned by Hide.
	dbListRun latest
	toolRun   latest
	// checkRun is Start Backup's check of the exclude patterns.
	checkRun latest
	// pgDump is the client found, nil while looking or when none can dump
	// the server; toolErr says why not, nil while looking.
	pgDump  *dump.Client
	toolErr error

	// findPgDump, checkPatterns and runDump are the search, the check of the
	// exclude patterns and the run: findPgDump, unmatchedExcludes and runDump,
	// fakes in tests.
	findPgDump    func(ctx context.Context, dir string) (*dump.Client, error)
	checkPatterns func(ctx context.Context, c *dump.Client, sc *db.ServerConn, dbName string, o dump.DumpOptions) ([]string, error)
	runDump       func(ctx context.Context, c *dump.Client, sc *db.ServerConn, dbName string, o dump.DumpOptions) (*dump.DumpResult, error)

	// now stamps the generated destination; nil is time.Now.
	now func() time.Time
}

// BackupDialog modes: the option form, then the progress view once the
// backup is running.
const (
	backupModeForm = iota
	backupModeProgress
)

// The dialog's geometry: 24 rows fit an 80×24 terminal, the form's 15 and
// backupStatusRows of status exactly.
const (
	backupDialogW    = 76
	backupDialogH    = 24
	backupStatusRows = 3
	backupDDWidth    = 26
	backupLabelW     = 18 // "Exclude schemas: ", the longest label, and a space
	backupJobsWidth  = 3
)

// backupPatternNote is the line under the schema and table fields.
const backupPatternNote = `Comma-separated pg_dump patterns: * and ? match, "Quoted" keeps case.`

// The dropdowns' choices, in the order listed.
var (
	backupFormats  = []dump.Format{dump.FormatCustom, dump.FormatDirectory, dump.FormatTar, dump.FormatPlain}
	backupContents = []dump.Contents{dump.ContentsAll, dump.ContentsSchema, dump.ContentsData,
		dump.ContentsPreData, dump.ContentsPostData}
	backupCompressions = []string{dump.CompressDefault, dump.CompressNone, dump.CompressGzip,
		dump.CompressLZ4, dump.CompressZstd}
)

func backupFormatLabel(f dump.Format) string {
	switch f {
	case dump.FormatDirectory:
		return "Directory (pg_restore)"
	case dump.FormatTar:
		return "Tar (pg_restore)"
	case dump.FormatPlain:
		return "Plain SQL (psql)"
	default:
		return "Custom (pg_restore)"
	}
}

func backupContentsLabel(c dump.Contents) string {
	switch c {
	case dump.ContentsSchema:
		return "Schema only"
	case dump.ContentsData:
		return "Data only"
	case dump.ContentsPreData:
		return "Pre-data section"
	case dump.ContentsPostData:
		return "Post-data section"
	default:
		return "Schema and data"
	}
}

func backupCompressionLabel(value string) string {
	switch value {
	case dump.CompressDefault:
		return "Default"
	case dump.CompressNone:
		return "None"
	default:
		return value
	}
}

// backupLabel pads a control label to the shared label column.
func backupLabel(s string) string {
	return s + strings.Repeat(" ", max(backupLabelW-core.DisplayWidth(s), 0))
}

// NewBackupDialog creates the dialog; its widgets are built per show.
func NewBackupDialog(app *App) *BackupDialog {
	d := &BackupDialog{app: app, findPgDump: findPgDump, checkPatterns: unmatchedExcludes, runDump: runDump}
	d.FormDialog = propsheet.NewFormDialog("Back Up Database", backupDialogW, backupDialogH, propsheet.NewForm(), nil)
	d.StatusRows = backupStatusRows
	d.StatusFrame = func() widgets.StateFrame { return formStatus(d.status, d.statusErr) }
	d.OnCancel = d.Hide
	d.setFormButtons()
	return d
}

// setFormButtons puts the form's buttons in the footer. Start Backup is Enter's from a field.
func (d *BackupDialog) setFormButtons() {
	group := widgets.NewButtonGroup([]widgets.ButtonAction{
		{ID: "start", Label: "Start Backup", Run: d.startBackup},
		{ID: "validate", Label: "Validate", Run: d.validate},
		{ID: "copy", Label: "Copy", Run: func() { copyValidated(d.app, d.validate, &d.status, &d.statusErr) }},
		{ID: "cancel", Label: "Cancel", Run: d.Hide},
	})
	group.SetOptions(dialogs.ModalButtonOptions("start", d.Hide, d.FocusForm))
	d.SetButtonGroup(group)
}

// showBackupDialog opens Back Up Database on sc, with dbName selected ("" from
// the Databases folder: the list's first).
func (a *App) showBackupDialog(sc *db.ServerConn, dbName string) {
	if sc != nil && sc.IsEntra() {
		// pg_dump would need the Entra token as its password.
		a.setStatus(entraUnsupportedMessage)
		return
	}
	if !a.requireConn(sc) {
		return
	}
	a.backupDialog().show(sc, dbName)
}

// show resets the dialog to a fresh form for sc and dbName and displays it.
// The database list and the pg_dump client arrive asynchronously.
func (d *BackupDialog) show(sc *db.ServerConn, dbName string) {
	d.sc = sc
	d.mode = backupModeForm
	d.setFormButtons()
	d.pgDump, d.toolErr = nil, nil
	d.confirmedDest = ""
	d.encodings = nil
	d.SetTitle("Back Up Database")

	var items []string
	if dbName != "" {
		items = []string{dbName}
	}
	d.ddDatabase = widgets.NewDropDown(backupLabel("Database:"), nil, 40)
	d.databaseChoice = widgets.BindDropDown(d.ddDatabase, items, nil)
	d.ddFormat = widgets.NewDropDown(backupLabel("Format:"), nil, backupDDWidth)
	d.formatChoice = widgets.BindDropDown(d.ddFormat, backupFormats, backupFormatLabel)
	d.fJobs = widgets.NewInputField("Jobs: ", backupJobsWidth, false)
	d.fJobs.SetInputKind(widgets.InputDigits)
	d.fJobs.SetValue("1")
	d.ddContents = widgets.NewDropDown(backupLabel("Contents:"), nil, backupDDWidth)
	d.contentsChoice = widgets.BindDropDown(d.ddContents, backupContents, backupContentsLabel)
	d.ddCompress = widgets.NewDropDown(backupLabel("Compression:"), nil, backupDDWidth)
	d.compressChoice = widgets.BindDropDown(d.ddCompress, backupCompressions, backupCompressionLabel)
	d.btnBrowse = widgets.NewButton("Browse", d.browseDest)
	// The form narrows a path or pattern field to the width it has.
	d.fDest = widgets.NewInputField("", backupDialogW, false)
	pattern := func(label string) *widgets.InputField {
		return widgets.NewInputField(backupLabel(label), backupDialogW, false)
	}
	d.fSchemas = pattern("Include schemas:")
	d.fExSchemas = pattern("Exclude schemas:")
	d.fTables = pattern("Include tables:")
	d.fExTables = pattern("Exclude tables:")
	d.fExData = pattern("Exclude data of:")
	d.cbNoOwner = widgets.NewCheckBox("No owner (--no-owner)")
	d.cbNoPriv = widgets.NewCheckBox("No privileges (--no-privileges)")
	d.cbCreate = widgets.NewCheckBox("Create (--create)")
	d.cbClean = widgets.NewCheckBox("Clean (--clean)")
	d.cbIfExists = widgets.NewCheckBox("If exists (--if-exists)")

	d.prevDB, d.prevFormat, d.prevCompress = d.ddDatabase.Value(), d.format(), d.compression()
	d.lastAutoDest = d.autoDest()
	d.fDest.SetValue(d.lastAutoDest)
	d.applyFormatRules()
	d.setStatusMsg("Looking for pg_dump...", false)

	d.setFormRows()
	d.FormDialog.Show()
	d.loadDatabases()
	d.loadClient()
}

func (d *BackupDialog) setFormRows() {
	rows := []propsheet.Row{
		serverRow(d.sc),
		propsheet.NewFieldRow(d.ddDatabase),
		besideRow(d.ddFormat, 2, d.fJobs),
		propsheet.NewFieldRow(d.ddContents),
		propsheet.NewFieldRow(d.ddCompress),
		propsheet.Note("Destination (on this machine):"),
		pathRow(d.fDest, d.btnBrowse),
	}
	rows = append(rows, fieldRows(d.fSchemas, d.fExSchemas, d.fTables, d.fExTables, d.fExData)...)
	d.Form.SetRows(append(rows, propsheet.Note(backupPatternNote),
		besideRow(d.cbNoOwner, 2, d.cbNoPriv),
		besideRow(d.cbCreate, 2, d.cbClean, d.cbIfExists))...)
}

// format, contents and compression are the choices made.
func (d *BackupDialog) format() dump.Format {
	f, _ := d.formatChoice.Selected()
	return f
}

func (d *BackupDialog) contents() dump.Contents {
	c, _ := d.contentsChoice.Selected()
	return c
}

func (d *BackupDialog) compression() string {
	c, _ := d.compressChoice.Selected()
	return c
}

// Hide closes the dialog and abandons its loads. A running backup is a Task,
// not a load, and carries on.
func (d *BackupDialog) Hide() {
	d.dbListRun.Abandon()
	d.toolRun.Abandon()
	d.checkRun.Abandon()
	d.FormDialog.Hide()
}

func (d *BackupDialog) setStatusMsg(msg string, isErr bool) {
	d.status, d.statusErr = msg, isErr
}

// restingStatus is the status line when nothing has gone wrong: the client
// the backup will run, or why there is none.
func (d *BackupDialog) restingStatus() (string, bool) {
	switch {
	case d.toolErr != nil:
		return d.toolErr.Error(), true
	case d.pgDump == nil:
		return "Looking for pg_dump...", false
	}
	return "Ready: " + d.pgDump.String() + " (" + d.pgDump.Path + ")", false
}

// refreshRestingStatus re-renders the resting status after a change. An
// error or Validate's command line is left alone: the user asked for it.
func (d *BackupDialog) refreshRestingStatus() {
	if !d.statusErr && !strings.HasPrefix(d.status, backupValidPrefix) {
		d.setStatusMsg(d.restingStatus())
	}
}

// autoDest is the destination generated for the current choices:
// "<db>_<yyyymmdd_hhmmss>" in the last backup's folder (backupDir: this
// session's, the history's, else the home directory), with the format's extension — and, for a compressed plain
// script, the compression's.
func (d *BackupDialog) autoDest() string {
	dbName := d.ddDatabase.Value()
	if dbName == "" {
		return ""
	}
	now := time.Now
	if d.now != nil {
		now = d.now
	}
	format := d.format()
	name := core.SafeFileName(dbName) + "_" + now().Format("20060102_150405") + format.Ext()
	if format == dump.FormatPlain {
		switch d.compression() {
		case dump.CompressGzip:
			name += ".gz"
		case dump.CompressLZ4:
			name += ".lz4"
		case dump.CompressZstd:
			name += ".zst"
		}
	}
	return filepath.Join(backupDir(d.lastDir, config.BackupKindDatabase), name)
}

// applyFormatRules greys what the format cannot take: Jobs outside the
// directory format (pg_dump runs in parallel there alone), Compression for
// tar (never compressed; the selection falls back to Default), and what only a
// plain script holds: an archive's ownership, drops and CREATE DATABASE are
// chosen when it is restored. --clean needs definitions, --if-exists --clean.
func (d *BackupDialog) applyFormatRules() {
	format := d.format()
	d.fJobs.SetEnabled(format == dump.FormatDirectory)
	tar := format == dump.FormatTar
	if tar {
		d.compressChoice.Select(dump.CompressDefault)
	}
	d.ddCompress.SetEnabled(!tar)
	plain := format == dump.FormatPlain
	allowTick(d.cbNoOwner, plain)
	allowTick(d.cbCreate, plain)
	allowTick(d.cbClean, plain && d.contents() != dump.ContentsData)
	allowTick(d.cbIfExists, d.cbClean.Checked())
}

// syncForm follows every input: the format's rules, then the destination
// regenerated after a change of database, format or compression unless the
// user has set it themselves.
func (d *BackupDialog) syncForm() {
	if d.mode != backupModeForm {
		return
	}
	d.applyFormatRules()
	db, format, comp := d.ddDatabase.Value(), d.format(), d.compression()
	if db != d.prevDB || format != d.prevFormat || comp != d.prevCompress {
		d.prevDB, d.prevFormat, d.prevCompress = db, format, comp
		if strings.TrimSpace(d.fDest.Value()) == "" || d.fDest.Value() == d.lastAutoDest {
			d.lastAutoDest = d.autoDest()
			d.fDest.SetValue(d.lastAutoDest)
		}
		d.refreshRestingStatus()
	}
}

// backupDatabases is the Database dropdown's list: every database a session
// can be opened on — not template0, nor one closed to connections, nor one a
// failed DROP DATABASE left invalid (IsInvalid), which pg_dump cannot
// reach.
func backupDatabases(dbs []*pgmo.Database) []string {
	var names []string
	for _, x := range dbs {
		if x.AllowConnections && !x.IsInvalid() {
			names = append(names, x.Name)
		}
	}
	return names
}

// loadDatabases fetches the database list in the background and swaps it into
// the Database dropdown, keeping the selection — at the front when the list
// lacks it, rather than silently retargeting the dialog (gossms's rule).
func (d *BackupDialog) loadDatabases() {
	app, sc := d.app, d.sc
	ctx, seq := d.dbListRun.BeginTimeout(sc.Server.Context(), childFetchTimeout)
	app.safego("loading the backup database list", func() {
		dbs, err := sc.Server.Databases(ctx, pgmo.ObjectFilter{})
		app.postAndWake(func() {
			if !d.dbListRun.Done(seq) || !d.Visible() || d.mode != backupModeForm {
				return
			}
			if err != nil {
				d.setStatusMsg(fmt.Sprintf("Load databases: %v", err), true)
				return
			}
			d.encodings = map[string]string{}
			for _, x := range dbs {
				d.encodings[x.Name] = x.Encoding
			}
			d.setDatabaseItems(backupDatabases(dbs))
		})
	})
}

// setDatabaseItems replaces the Database dropdown's entries, keeping the
// selection.
func (d *BackupDialog) setDatabaseItems(names []string) {
	cur := d.ddDatabase.Value()
	if cur != "" && !slices.Contains(names, cur) {
		names = append([]string{cur}, names...)
	}
	d.databaseChoice.SetValues(names)
	d.databaseChoice.Select(cur)
	d.syncForm()
}

// loadClient looks for pg_dump off the UI goroutine (Options' client tools
// directory, else PATH and the usual install directories) and checks it can
// dump the server.
func (d *BackupDialog) loadClient() {
	app, find, server, dir := d.app, d.findPgDump, d.sc.Server.Version(), d.app.cfg.ClientToolsDir
	ctx, tok := d.toolRun.BeginTimeout(context.Background(), genScriptsProbeTimeout)
	app.safego("looking for pg_dump", func() {
		c, err := find(ctx, dir)
		if err == nil {
			err = c.CheckServer(server)
		}
		app.postAndWake(func() {
			if !d.toolRun.Done(tok) || !d.Visible() || d.mode != backupModeForm {
				return
			}
			if err != nil {
				d.pgDump, d.toolErr = nil, err
			} else {
				d.pgDump, d.toolErr = c, nil
			}
			if d.isLookingStatus() {
				d.setStatusMsg(d.restingStatus())
			}
		})
	})
}

// isLookingStatus reports whether the status line still says the search is
// on, which its result replaces.
func (d *BackupDialog) isLookingStatus() bool {
	return !d.statusErr && d.status == "Looking for pg_dump..."
}

// runDump is the backup's run, on the connection's own options.
func runDump(ctx context.Context, c *dump.Client, sc *db.ServerConn, dbName string, o dump.DumpOptions) (*dump.DumpResult, error) {
	if sc.IsEntra() {
		return nil, errors.New(entraUnsupportedMessage)
	}
	co, err := sc.Options(db.RoleExplorer)
	if err != nil {
		return nil, err
	}
	return c.Dump(ctx, co, sc.Server.Version(), dbName, o)
}

// unmatchedExcludes is the exclude patterns' check, on the options runDump
// connects with.
func unmatchedExcludes(ctx context.Context, c *dump.Client, sc *db.ServerConn, dbName string, o dump.DumpOptions) ([]string, error) {
	co, err := sc.Options(db.RoleExplorer)
	if err != nil {
		return nil, err
	}
	return c.UnmatchedExcludes(ctx, co, dbName, o)
}

// backupRepair finishes a task whose run panicked (safegoRepair): only
// tasks.Finish ends it, and one left running is counted for the session.
func (a *App) backupRepair(task *Task) func() {
	return func() { a.tasks.Finish(task, loop.ErrTaskPanicked) }
}
