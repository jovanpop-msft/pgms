package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/dump"
	"github.com/radix29/tuikit/theme"
)

// Back Up Database (P13.3, gossms backup_dialog.go over pg_dump): the menu
// items, the form's rules, Validate, Start and the progress view.

// scratchBackupHistory points the process-wide backup history at an empty
// file of the test's own for its duration.
func scratchBackupHistory(t *testing.T) *config.BackupHistory {
	t.Helper()
	prev := config.Backups()
	h := config.LoadBackupHistoryFrom(filepath.Join(t.TempDir(), "backup_history.json"))
	config.UseBackupHistory(h)
	t.Cleanup(func() { config.UseBackupHistory(prev) })
	return h
}

// backupFixture is a dialog on a fake connection with pg_dump found (or
// not, by findErr), generating destinations in a temporary folder at a
// fixed time; runs records each run's options and returns res, err.
func backupFixture(t *testing.T, findErr error) (*App, *BackupDialog, *[]dump.DumpOptions) {
	t.Helper()
	sc, f := opFake(t)
	sc.Opts.Password = "s3cret"
	f.On("FROM pg_catalog.pg_database d", rowsOf(databaseTypes,
		databaseRow("app", false, true, -1),
		databaseRow("closed", false, false, -1),
		databaseRow("half_dropped", false, true, -2),
		databaseRow(pgmotest.DefaultDatabase, false, true, -1),
		databaseRow("template0", true, false, -1),
		databaseRow("template1", true, true, -1)))
	scratchBackupHistory(t)
	a := newTestApp()
	d := NewBackupDialog(a)
	d.lastDir = t.TempDir()
	d.now = func() time.Time { return time.Date(2026, 12, 13, 21, 0, 5, 0, time.UTC) }
	d.findPgDump = func(context.Context, string) (*dump.Client, error) {
		if findErr != nil {
			return nil, findErr
		}
		return &dump.Client{Tool: dump.PgDump, Path: "/fake/pg_dump", Major: 99, Version: "99.1"}, nil
	}
	d.checkPatterns = func(context.Context, *dump.Client, *db.ServerConn, string, dump.DumpOptions) ([]string, error) {
		return nil, nil
	}
	var runs []dump.DumpOptions
	d.runDump = func(_ context.Context, _ *dump.Client, _ *db.ServerConn, _ string, o dump.DumpOptions) (*dump.DumpResult, error) {
		runs = append(runs, o)
		o.Progress(`dumping contents of table "public.t"`)
		return &dump.DumpResult{Bytes: 2048, Warnings: []string{"circular foreign keys"}}, nil
	}
	d.show(sc, pgmotest.DefaultDatabase)
	drainUntil(t, a, func() bool {
		return (d.pgDump != nil || d.toolErr != nil) && len(d.ddDatabase.Items()) > 1
	}, "the pg_dump search and the database list")
	return a, d, &runs
}

// The database menu and the Databases folder offer Back Up Database...,
// ungated: pg_dump reports what the role cannot read.
func TestMenusOfferBackUpDatabase(t *testing.T) {
	sc, _ := opFake(t)
	a := newTestApp()
	for _, node := range []*explorerNode{
		{label: "appdb", data: nodeData{Type: NodeDatabase, DBName: "appdb", Name: "appdb", conn: sc}},
		{label: "Databases", data: nodeData{Type: NodeDatabases, conn: sc}},
	} {
		items := a.contextMenuItemsForNode(node)
		i := slices.Index(menuLabels(items), "Back Up Database...")
		if i < 0 {
			t.Errorf("%v: menu = %v", node.data.Type, menuLabels(items))
			continue
		}
		if items[i].Enabled != nil {
			t.Errorf("%v: Back Up Database... is gated", node.data.Type)
		}
	}
}

// An Entra connection has no password pg_dump could be given: refused
// before the dialog opens.
func TestBackupRefusesEntra(t *testing.T) {
	sc, _ := opFake(t)
	sc.Opts.AuthMethod = config.AuthEntraMFA
	a := newTestApp()
	a.showBackupDialog(sc, "appdb")
	if d, ok := builtDialog[*BackupDialog](a); ok && d.Visible() {
		t.Fatal("the dialog opened on an Entra connection")
	}
	if _, err := runDump(context.Background(), nil, &db.ServerConn{Opts: sc.Opts}, "x", dump.DumpOptions{}); err == nil ||
		err.Error() != entraUnsupportedMessage {
		t.Errorf("runDump: %v", err)
	}
}

// The defaults, and the format's rules: Jobs for the directory format alone,
// no compression for tar, the generated name following the format and a
// plain script's compression until the user sets one.
func TestBackupFormRules(t *testing.T) {
	_, d, _ := backupFixture(t, nil)
	// Every database a session can open, the one the dialog opened on kept
	// selected; not template0 or one closed to connections or half-dropped.
	if got := d.ddDatabase.Items(); !slices.Equal(got, []string{"app", pgmotest.DefaultDatabase, "template1"}) ||
		d.ddDatabase.Value() != pgmotest.DefaultDatabase {
		t.Errorf("databases %v, selected %q", got, d.ddDatabase.Value())
	}
	if !strings.HasPrefix(d.status, "Ready: pg_dump 99.1") || d.statusErr {
		t.Errorf("status %q", d.status)
	}
	base := filepath.Join(d.lastDir, pgmotest.DefaultDatabase+"_20261213_210005")
	if d.fDest.Value() != base+".dump" || d.fJobs.Enabled() || !d.ddCompress.Enabled() {
		t.Fatalf("defaults: dest %q, jobs %v, compression %v", d.fDest.Value(), d.fJobs.Enabled(), d.ddCompress.Enabled())
	}
	format := func(f dump.Format) { d.formatChoice.Select(f); d.syncForm() }
	compress := func(c string) { d.compressChoice.Select(c); d.syncForm() }

	format(dump.FormatDirectory)
	if d.fDest.Value() != base || !d.fJobs.Enabled() {
		t.Errorf("directory: dest %q, jobs %v", d.fDest.Value(), d.fJobs.Enabled())
	}
	compress(dump.CompressGzip)
	format(dump.FormatTar)
	if d.fDest.Value() != base+".tar" || d.fJobs.Enabled() || d.ddCompress.Enabled() || d.compression() != dump.CompressDefault {
		t.Errorf("tar: dest %q, jobs %v, compression %v/%q", d.fDest.Value(), d.fJobs.Enabled(),
			d.ddCompress.Enabled(), d.compression())
	}
	format(dump.FormatPlain)
	compress(dump.CompressZstd)
	if d.fDest.Value() != base+".sql.zst" {
		t.Errorf("plain zstd: dest %q", d.fDest.Value())
	}

	// What only a plain script holds, reaching pg_dump; gone with the format.
	d.cbNoOwner.SetChecked(true)
	d.cbCreate.SetChecked(true)
	d.cbClean.SetChecked(true)
	d.syncForm()
	d.cbIfExists.SetChecked(true)
	d.fExData.SetValue("log*")
	d.validate()
	if !strings.Contains(d.status, " --create --clean --if-exists --no-owner ") || !strings.Contains(d.status, "--exclude-table-data=") {
		t.Errorf("plain switches: %q", d.status)
	}
	d.contentsChoice.Select(dump.ContentsData)
	d.syncForm()
	if d.cbClean.Enabled() || d.cbIfExists.Checked() || !d.cbNoOwner.Checked() {
		t.Error("--clean offered for data only")
	}
	d.contentsChoice.Select(dump.ContentsAll)
	format(dump.FormatCustom)
	if d.cbNoOwner.Enabled() || d.cbNoOwner.Checked() || d.cbCreate.Checked() || d.cbClean.Enabled() || !d.cbNoPriv.Enabled() {
		t.Error("a plain script's switches kept for an archive")
	}

	// A destination the user typed survives a change of format.
	d.fDest.SetValue("/elsewhere/mine.sql")
	format(dump.FormatCustom)
	if d.fDest.Value() != "/elsewhere/mine.sql" {
		t.Errorf("typed destination replaced: %q", d.fDest.Value())
	}
}

// shellQuoted is the start of an argument Validate quotes, for this platform's
// shell.
func shellQuoted(arg string) string {
	if runtime.GOOS == "windows" {
		return `"` + arg
	}
	return "'" + arg
}

// Validate shows the command line the run would use, without the password.
func TestBackupValidateShowsTheCommand(t *testing.T) {
	_, d, runs := backupFixture(t, nil)
	d.fSchemas.SetValue(`public, "My,Schema"`)
	d.validate()
	if d.statusErr || !strings.HasPrefix(d.status, backupValidPrefix+"/fake/pg_dump "+shellQuoted("--dbname=")) {
		t.Fatalf("status %q", d.status)
	}
	schema := `'--schema="My,Schema"'`
	if runtime.GOOS == "windows" {
		schema = `^"--schema=\^"My,Schema\^"^"`
	}
	for _, want := range []string{"--format=custom", "--schema=public", schema, "--verbose"} {
		if !strings.Contains(d.status, want) {
			t.Errorf("missing %s: %s", want, d.status)
		}
	}
	if strings.Contains(d.status, "s3cret") || len(*runs) != 0 || d.mode != backupModeForm {
		t.Errorf("Validate showed the password or ran: %q", d.status)
	}

	command := strings.TrimPrefix(d.status, backupValidPrefix)
	copies := make(chan string, 1)
	saved := clipboardWriter
	clipboardWriter = func(text string) bool { copies <- text; return true }
	t.Cleanup(func() { clipboardWriter = saved })
	copyValidated(d.app, d.validate, &d.status, &d.statusErr)
	if got := <-copies; got != command || !strings.Contains(d.status, "copied") {
		t.Errorf("Copy copied %q, status %q; want %q", got, d.status, command)
	}

	d.formatChoice.Select(dump.FormatDirectory)
	d.syncForm()
	d.fJobs.SetValue("0")
	d.validate()
	if !d.statusErr || !strings.Contains(d.status, "jobs") {
		t.Errorf("jobs 0: %q", d.status)
	}
}

// Start runs the options of the form as a Background Task in the progress
// view: the task's message from pg_dump's lines, the result's size and
// warnings when it finishes; Close then hides the dialog.
func TestBackupStartRunsATask(t *testing.T) {
	a, d, runs := backupFixture(t, nil)
	d.formatChoice.Select(dump.FormatDirectory)
	d.syncForm()
	d.fJobs.SetValue("4")
	d.contentsChoice.Select(dump.ContentsSchema)
	d.fExTables.SetValue("*.log_*, audit.big")
	d.startBackup()
	drainUntil(t, a, func() bool { return d.status != backupCheckingStatus }, "the exclude patterns' check")
	if d.mode != backupModeProgress || lastTask(a) == nil {
		t.Fatalf("not in progress: %q", d.status)
	}
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the backup")
	if len(*runs) != 1 {
		t.Fatalf("%d runs", len(*runs))
	}
	o := (*runs)[0]
	if o.Format != dump.FormatDirectory || o.Jobs != 4 || o.Contents != dump.ContentsSchema ||
		!slices.Equal(o.ExcludeTables, []string{"*.log_*", "audit.big"}) || o.Path != d.fDest.Value() {
		t.Errorf("options %+v", o)
	}
	// The run is in the local history (P13.6), saved.
	got := config.Backups().All()
	if len(got) != 1 {
		t.Fatalf("history %+v, want the one backup", got)
	}
	r := got[0]
	if r.Kind != config.BackupKindDatabase || r.Database != pgmotest.DefaultDatabase || r.Format != "directory" ||
		r.Contents != "schema only" || r.Path != o.Path || r.Bytes != 2048 || r.Client != "pg_dump 99.1" ||
		r.Server == "" || r.Started.IsZero() || r.Finished.Before(r.Started) {
		t.Errorf("history record %+v", r)
	}
	msg, style := progressMessage(t, d)
	if style != theme.StyleDialog() || msg != "Backup completed successfully: 2.0 KB written. 1 warning(s): circular foreign keys" {
		t.Errorf("done message %q", msg)
	}
	if got := d.ButtonGroup().Labels(); !slices.Equal(got, []string{"Close"}) {
		t.Errorf("buttons %v", got)
	}
	d.HandleKey(key(tcell.KeyEnter))
	if d.Visible() {
		t.Error("Close left the dialog open")
	}
}

// A failed run's error is the progress view's message; Cancel Backup
// cancels the run's context.
func TestBackupFailureAndCancel(t *testing.T) {
	a, d, _ := backupFixture(t, nil)
	d.runDump = func(ctx context.Context, _ *dump.Client, _ *db.ServerConn, _ string, _ dump.DumpOptions) (*dump.DumpResult, error) {
		return nil, errors.New("pg_dump 99.1: no matching schemas were found")
	}
	d.startBackup()
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the failed backup")
	if msg, style := progressMessage(t, d); style != theme.StyleDialogError() ||
		msg != "Failed: pg_dump 99.1: no matching schemas were found" {
		t.Errorf("message %q", msg)
	}

	_, d, _ = backupFixture(t, nil)
	a = d.app
	started := make(chan struct{})
	d.runDump = func(ctx context.Context, _ *dump.Client, _ *db.ServerConn, _ string, _ dump.DumpOptions) (*dump.DumpResult, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	d.startBackup()
	<-started
	if got := d.ButtonGroup().Labels(); !slices.Equal(got, []string{"Hide", "Cancel Backup"}) {
		t.Errorf("buttons %v", got)
	}
	d.HandleKey(key(tcell.KeyRight))
	d.HandleKey(key(tcell.KeyEnter))
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the cancelled backup")
	if !lastTask(a).Cancelled {
		t.Error("not cancelled")
	}
	if got := config.Backups().All(); len(got) != 0 {
		t.Errorf("a failed and a cancelled backup are in the history: %+v", got)
	}
}

// A generated destination goes in this session's last folder, else the
// history's newest backup of the dialog's kind, else the home directory.
func TestBackupDirFallsBackToTheHistory(t *testing.T) {
	h := scratchBackupHistory(t)
	home, _ := os.UserHomeDir()
	if got := backupDir("", config.BackupKindDatabase); got != home {
		t.Errorf("no history: %q, want the home directory %q", got, home)
	}
	h.Record(config.BackupRecord{Server: "s:5432", Kind: config.BackupKindDatabase, Format: "custom",
		Path: filepath.Join("/dumps", "a.dump")})
	h.Record(config.BackupRecord{Server: "s:5432", Kind: config.BackupKindGlobals, Format: "plain",
		Path: filepath.Join("/globals", "g.sql")})
	if got := backupDir("", config.BackupKindDatabase); got != filepath.FromSlash("/dumps") {
		t.Errorf("database: %q, want the last dump's folder", got)
	}
	if got := backupDir("", config.BackupKindGlobals); got != filepath.FromSlash("/globals") {
		t.Errorf("globals: %q, want the last globals script's folder", got)
	}
	if got := backupDir("/session", config.BackupKindDatabase); got != "/session" {
		t.Errorf("session: %q, want this session's folder first", got)
	}
}

// Start checks the destination first: a non-empty folder for the directory
// format is refused, an existing file asks before it is replaced, and one
// the file dialog already confirmed is not asked about again.
func TestBackupDestinationChecks(t *testing.T) {
	a, d, runs := backupFixture(t, nil)
	full := filepath.Join(d.lastDir, "full")
	os.Mkdir(full, 0o700)
	os.WriteFile(filepath.Join(full, "toc.dat"), nil, 0o600)
	d.formatChoice.Select(dump.FormatDirectory)
	d.syncForm()
	d.fDest.SetValue(full)
	d.startBackup()
	if !d.statusErr || !strings.Contains(d.status, "not empty") || d.mode != backupModeForm {
		t.Errorf("non-empty folder: %q", d.status)
	}

	file := filepath.Join(d.lastDir, "old.dump")
	os.WriteFile(file, []byte("old"), 0o600)
	d.formatChoice.Select(dump.FormatCustom)
	d.syncForm()
	d.fDest.SetValue(file)
	d.startBackup()
	if !a.confirmDialog().Visible() || d.mode != backupModeForm || len(*runs) != 0 {
		t.Fatal("an existing file was not asked about")
	}
	a.confirmDialog().Hide()

	d.confirmedDest = file
	d.startBackup()
	if d.mode != backupModeProgress {
		t.Errorf("a confirmed file was asked about again: %q", d.status)
	}
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the backup")
}

// An exclude pattern that matches nothing is asked about before the backup
// starts, No the default; Yes goes on to the overwrite question. A failed
// check, and a form changed during it, start nothing.
func TestBackupAsksAboutUnmatchedExcludes(t *testing.T) {
	a, d, runs := backupFixture(t, nil)
	const missing = "No table matches the exclude pattern lgo_*."
	unmatched, checkErr := []string{missing}, error(nil)
	checked := ""
	d.checkPatterns = func(_ context.Context, _ *dump.Client, _ *db.ServerConn, dbName string, o dump.DumpOptions) ([]string, error) {
		checked = dbName + " " + strings.Join(o.ExcludeTableData, "|")
		return unmatched, checkErr
	}
	start := func() {
		t.Helper()
		d.startBackup()
		if d.status != backupCheckingStatus || d.mode != backupModeForm {
			t.Fatalf("not checking: %q", d.status)
		}
	}
	settle := func() {
		t.Helper()
		drainUntil(t, a, func() bool { return d.status != backupCheckingStatus }, "the check")
	}
	file := filepath.Join(d.lastDir, "old.dump")
	os.WriteFile(file, []byte("old"), 0o600)
	d.fDest.SetValue(file)
	d.fExData.SetValue("lgo_*")

	start()
	settle()
	if q := a.confirmDialog(); !q.Visible() || q.Message() != missing+"\nBack up anyway?" || checked != pgmotest.DefaultDatabase+" lgo_*" {
		t.Fatalf("asked %q, checked %q", q.Message(), checked)
	}
	a.confirmDialog().HandleKey(key(tcell.KeyEnter))
	if d.mode != backupModeForm || !d.statusErr || d.status != missing || a.confirmDialog().Visible() {
		t.Errorf("No: mode %d, status %q", d.mode, d.status)
	}

	start()
	settle()
	a.confirmDialog().HandleKey(key(tcell.KeyLeft))
	a.confirmDialog().HandleKey(key(tcell.KeyEnter))
	if q := a.confirmDialog(); !q.Visible() || !strings.Contains(q.Message(), "already exists") {
		t.Fatalf("Yes did not go on to the overwrite question: %q", q.Message())
	}
	a.confirmDialog().Hide()

	start()
	d.fExData.SetValue("log_*")
	settle()
	if !d.statusErr || !strings.Contains(d.status, "form changed") || a.confirmDialog().Visible() {
		t.Errorf("changed form: %q", d.status)
	}

	checkErr = errors.New("connection refused")
	start()
	settle()
	if !d.statusErr || !strings.Contains(d.status, "connection refused") || a.confirmDialog().Visible() {
		t.Errorf("failed check: %q", d.status)
	}

	// Hidden during the check: its answer, posted or not, asks nothing.
	checkErr = nil
	start()
	d.Hide()
	for range 20 {
		time.Sleep(time.Millisecond)
		a.drainPending()
	}
	if a.confirmDialog().Visible() || len(*runs) != 0 {
		t.Errorf("%d runs", len(*runs))
	}
}

// With no usable pg_dump the status says why, and Start says it again
// rather than running.
func TestBackupWithoutAClient(t *testing.T) {
	_, d, runs := backupFixture(t, errors.New("pg_dump was not found on PATH"))
	if !d.statusErr || d.status != "pg_dump was not found on PATH" {
		t.Errorf("status %q", d.status)
	}
	d.startBackup()
	if d.mode != backupModeForm || len(*runs) != 0 || !strings.Contains(d.status, "not found") {
		t.Errorf("started without a client: %q", d.status)
	}
}

// Progress lines are posted at most once per progressThrottle, the first at
// once and the latest when the interval ends — never dropped while pg_dump
// is quiet — and nothing after stop.
func TestThrottledProgressKeepsTheLatest(t *testing.T) {
	posts := make(chan string, 10)
	p := &throttledProgress{post: func(m string) { posts <- m }}
	p.report("a")
	p.report("b")
	p.report("c")
	if got := <-posts; got != "a" {
		t.Fatalf("first post %q", got)
	}
	select {
	case got := <-posts:
		if got != "c" {
			t.Errorf("trailing post %q, want the latest", got)
		}
	case <-time.After(uiTimeout):
		t.Fatal("the latest line was never posted")
	}
	if len(posts) != 0 {
		t.Errorf("%d extra posts", len(posts))
	}
	p.report("d")
	p.stop()
	time.Sleep(2 * progressThrottle)
	for len(posts) > 0 {
		if got := <-posts; got != "d" {
			t.Errorf("posted after stop: %q", got)
		}
	}
	p.report("e")
	time.Sleep(2 * progressThrottle)
	if len(posts) != 0 {
		t.Errorf("posted after stop: %q", <-posts)
	}
}
