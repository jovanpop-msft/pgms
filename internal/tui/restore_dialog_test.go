package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/dump"
	"github.com/radix29/tuikit/theme"
)

// Restore Database (P13.4, gossms restore_dialog.go over pg_restore): the
// menu items, the form's rules, Validate, Analyze, the plan Start makes,
// its prompts and the progress view.

// restoreRun is one run the fixture's fake pg_restore was given.
type restoreRun struct {
	connect string
	o       dump.RestoreOptions
}

// restoreFixture is a dialog on a fake server of version v holding the
// databases "app" and "postgres" (and the fake's own), pg_restore 18 found,
// an archive of "app" (custom format, four entries) in a temporary folder;
// runs records each run, created each database the dialog created.
type restoreFixture struct {
	a       *App
	d       *RestoreDialog
	archive string
	runs    []restoreRun
	created []string
}

func newRestoreFixture(t *testing.T, v pgmo.ServerVersion, dbName string) *restoreFixture {
	t.Helper()
	f := pgmotest.New(t)
	f.Version = v
	f.On("FROM pg_catalog.pg_database d", rowsOf(databaseTypes,
		databaseRow("app", false, true, -1),
		databaseRow("postgres", false, true, -1),
		databaseRow(pgmotest.DefaultDatabase, false, true, -1)))
	sc := &db.ServerConn{Server: f.Server()}
	sc.Opts.Password = "s3cret"
	fx := &restoreFixture{a: newTestApp()}
	fx.archive = filepath.Join(t.TempDir(), "app.dump")
	os.WriteFile(fx.archive, []byte("PGDMP"), 0o600)
	d := NewRestoreDialog(fx.a)
	fx.d = d
	d.findPgRestore = func(context.Context, string) (*dump.Client, error) {
		return &dump.Client{Tool: dump.PgRestore, Path: "/fake/pg_restore", Major: 18, Version: "18.7"}, nil
	}
	d.listArchive = func(_ context.Context, _ *dump.Client, path string) (*dump.Archive, error) {
		format := dump.FormatCustom
		if strings.HasSuffix(path, ".tar") {
			format = dump.FormatTar
		}
		return &dump.Archive{Path: path, Format: format, Database: "app", ServerVersion: "18.7", ServerMajor: 18,
			DumpedBy: "18.7", Compression: "gzip", Entries: []dump.TOCEntry{
				{ID: 1, Kind: "TABLE"}, {ID: 2, Kind: "TABLE DATA"}, {ID: 3, Kind: "INDEX"}, {ID: 4, Kind: "TABLE"}}}, nil
	}
	d.runRestore = func(_ context.Context, _ *dump.Client, _ *db.ServerConn, connect string, o dump.RestoreOptions) (*dump.RestoreResult, error) {
		fx.runs = append(fx.runs, restoreRun{connect, o})
		o.Progress(`creating TABLE "public.t"`)
		o.Progress(`processing data for table "public.t"`)
		return &dump.RestoreResult{Warnings: []string{"a warning"}}, nil
	}
	d.createDatabase = func(_ context.Context, _ *db.ServerConn, name string) error {
		fx.created = append(fx.created, name)
		return nil
	}
	d.show(sc, dbName)
	drainUntil(t, fx.a, func() bool { return d.pgRestore != nil || d.toolErr != nil }, "the pg_restore search")
	d.fFile.SetValue(fx.archive)
	return fx
}

// The database menu and the Databases folder offer Restore Database...,
// ungated, after Back Up Database...
func TestMenusOfferRestoreDatabase(t *testing.T) {
	sc, _ := opFake(t)
	a := newTestApp()
	for _, node := range []*explorerNode{
		{label: "appdb", data: nodeData{Type: NodeDatabase, DBName: "appdb", Name: "appdb", conn: sc}},
		{label: "Databases", data: nodeData{Type: NodeDatabases, conn: sc}},
	} {
		items := a.contextMenuItemsForNode(node)
		labels := menuLabels(items)
		i := slices.Index(labels, "Restore Database...")
		if i < 0 || labels[i-1] != "Back Up Database..." || items[i].Enabled != nil {
			t.Errorf("%v: menu = %v", node.data.Type, labels)
		}
	}
}

// An Entra connection has no password pg_restore could be given.
func TestRestoreRefusesEntra(t *testing.T) {
	sc, _ := opFake(t)
	sc.Opts.AuthMethod = config.AuthEntraMFA
	a := newTestApp()
	a.showRestoreDialog(sc, "appdb")
	if d, ok := builtDialog[*RestoreDialog](a); ok && d.Visible() {
		t.Fatal("the dialog opened on an Entra connection")
	}
	if _, err := runRestore(context.Background(), nil, &db.ServerConn{Opts: sc.Opts}, "x", dump.RestoreOptions{}); err == nil ||
		err.Error() != entraUnsupportedMessage {
		t.Errorf("runRestore: %v", err)
	}
}

// The form greys what pg_restore refuses: --if-exists without --clean, one
// transaction with --create, jobs inside one transaction; --create shows
// the archive's database in the target field, greyed, and gives the typed
// one back after.
func TestRestoreFormRules(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "app")
	d := fx.d
	if d.fTarget.Value() != "app" || !strings.HasPrefix(d.status, "Ready: pg_restore 18.7") {
		t.Fatalf("target %q, status %q", d.fTarget.Value(), d.status)
	}
	tick := func(cb interface{ SetChecked(bool) }, v bool) { cb.SetChecked(v); d.syncForm() }
	if d.cbIfExists.Enabled() {
		t.Error("--if-exists without --clean")
	}
	tick(d.cbClean, true)
	tick(d.cbIfExists, true)
	tick(d.cbClean, false)
	if d.cbIfExists.Enabled() || d.cbIfExists.Checked() {
		t.Error("--if-exists kept after --clean was unticked")
	}
	d.fJobs.SetValue("4")
	tick(d.cbSingleTx, true)
	if d.fJobs.Enabled() || d.fJobs.Value() != "1" {
		t.Errorf("jobs %q in one transaction", d.fJobs.Value())
	}
	d.fTarget.SetValue("mine")
	tick(d.cbCreate, true)
	if d.cbSingleTx.Enabled() || d.cbSingleTx.Checked() || d.fTarget.Enabled() || d.fTarget.Value() != "" {
		t.Errorf("--create: single tx %v/%v, target %v %q", d.cbSingleTx.Enabled(), d.cbSingleTx.Checked(),
			d.fTarget.Enabled(), d.fTarget.Value())
	}
	d.archive = &dump.Archive{Path: fx.archive, Database: "app"}
	d.syncForm()
	if d.fTarget.Value() != "app" {
		t.Errorf("--create target %q, want the archive's", d.fTarget.Value())
	}
	tick(d.cbCreate, false)
	if !d.fTarget.Enabled() || d.fTarget.Value() != "mine" {
		t.Errorf("typed target not given back: %q", d.fTarget.Value())
	}

	// Data alone needs the tables: nothing dropped or created, triggers off.
	d.cbNoTrig.SetChecked(true)
	tick(d.cbClean, true)
	if d.cbNoTrig.Enabled() || d.cbNoTrig.Checked() {
		t.Error("triggers disabled with definitions restored")
	}
	d.contentsChoice.Select(dump.ContentsData)
	d.syncForm()
	if d.cbClean.Enabled() || d.cbClean.Checked() || d.cbCreate.Enabled() || !d.cbNoTrig.Enabled() {
		t.Error("data only: --clean or --create offered, or triggers not")
	}
	d.cbNoTrig.SetChecked(true)
	d.fRole.SetValue("App_Owner")
	d.validate()
	if !strings.Contains(d.status, " --data-only --disable-triggers --role=app_owner ") {
		t.Errorf("data only: %q", d.status)
	}

	// pg_restore 18 cannot hold one transaction on a server before 17.
	fx = newRestoreFixture(t, pgmo.PostgreSQL16, "app")
	if fx.d.cbSingleTx.Enabled() {
		t.Error("single transaction offered with pg_restore 18 on a 16 server")
	}
}

// Validate shows the command line without the password: into the target,
// or with --create connecting to postgres.
func TestRestoreValidateShowsTheCommand(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "app")
	d := fx.d
	d.cbNoOwner.SetChecked(true)
	d.validate()
	if d.statusErr || !strings.HasPrefix(d.status, backupValidPrefix+"/fake/pg_restore "+shellQuoted("--dbname=")) ||
		!strings.Contains(d.status, "dbname=app") || !strings.Contains(d.status, "--no-owner --verbose ") ||
		!strings.Contains(d.status, fx.archive) ||

		strings.Contains(d.status, "s3cret") {
		t.Errorf("status %q", d.status)
	}
	d.cbCreate.SetChecked(true)
	d.syncForm()
	d.validate()
	if !strings.Contains(d.status, "dbname=postgres") || !strings.Contains(d.status, "--create") {
		t.Errorf("--create: %q", d.status)
	}
	d.cbCreate.SetChecked(false)
	d.syncForm()
	d.fTarget.SetValue("")
	d.validate()
	if !d.statusErr || !strings.Contains(d.status, "target database") || len(fx.runs) != 0 {
		t.Errorf("no target: %q", d.status)
	}
}

// A typed target is folded as the server folds an identifier; one the
// dialog filled in is used as is.
func TestRestoreTargetName(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "MixedCase")
	d := fx.d
	for _, tc := range []struct{ typed, want string }{
		{"MixedCase", "MixedCase"}, {"Sales", "sales"}, {`"Sales"`, "Sales"}, {" app ", "app"},
	} {
		d.fTarget.SetValue(tc.typed)
		if got := d.targetName(); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.typed, got, tc.want)
		}
	}
}

// Analyze lists the archive into Backup Information; an unedited target
// follows the archive's database, a typed one stays; Back returns.
func TestRestoreAnalyze(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "")
	d := fx.d
	d.HandleKey(key(tcell.KeyEnter)) // Enter from a field presses Analyze
	drainUntil(t, fx.a, func() bool { return d.mode == restoreModeInspect }, "the archive's listing")
	if d.fTarget.Value() != "app" || d.archive == nil || len(d.archive.Kinds()) != 3 {
		t.Errorf("target %q, archive %+v", d.fTarget.Value(), d.archive)
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", tcell.ModNone))
	if d.mode != restoreModeForm {
		t.Fatal("Escape did not go back to the form")
	}
	d.fTarget.SetValue("mine")
	d.analyze()
	drainUntil(t, fx.a, func() bool { return d.mode == restoreModeInspect }, "the archive's listing")
	if d.fTarget.Value() != "mine" {
		t.Errorf("typed target replaced: %q", d.fTarget.Value())
	}

	// A listing that fails says why on the form.
	d.backToForm()
	d.listArchive = func(context.Context, *dump.Client, string) (*dump.Archive, error) {
		return nil, errors.New("x.sql is a plain SQL script")
	}
	d.analyze()
	drainUntil(t, fx.a, func() bool { return d.statusErr }, "the failed listing")
	if d.mode != restoreModeForm || !strings.Contains(d.status, "plain SQL") {
		t.Errorf("mode %d, status %q", d.mode, d.status)
	}
}

func TestPlanRestore(t *testing.T) {
	a := &dump.Archive{Path: "/b/app.dump", Format: dump.FormatCustom, Database: "app",
		Entries: make([]dump.TOCEntry, 7)}
	names := []string{"app", "postgres", "radu"}
	for _, tc := range []struct {
		name    string
		o       dump.RestoreOptions
		archive *dump.Archive
		current string
		target  string
		want    restorePlan
		err     string
	}{
		{name: "into an existing database", target: "radu",
			want: restorePlan{target: "radu", connect: "radu", exists: true}},
		{name: "into a missing one", target: "new",
			want: restorePlan{target: "new", connect: "new", createFirst: true}},
		{name: "data into a missing one", o: dump.RestoreOptions{Contents: dump.ContentsData}, target: "new", err: "does not exist"},
		{name: "--create of a missing one", o: dump.RestoreOptions{Create: true},
			archive: &dump.Archive{Database: "gone", Path: "/b/gone.dump"},
			want:    restorePlan{target: "gone", connect: "postgres"}},
		{name: "--create --clean of an existing one", o: dump.RestoreOptions{Create: true, Clean: true}, current: "radu",
			want: restorePlan{target: "app", connect: "postgres", exists: true, release: true}},
		{name: "--create without --clean of an existing one", o: dump.RestoreOptions{Create: true},
			err: "already exists"},
		{name: "--create --clean of pgMS's own", o: dump.RestoreOptions{Create: true, Clean: true}, current: "app",
			err: "pgMS's connection is to"},
		{name: "tar in parallel", o: dump.RestoreOptions{Jobs: 2}, target: "radu",
			archive: &dump.Archive{Format: dump.FormatTar}, err: "tar archive"},
	} {
		arch := a
		if tc.archive != nil {
			arch = tc.archive
		}
		p, err := planRestore(tc.o, arch, names, tc.current, tc.target)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if p.target != tc.want.target || p.connect != tc.want.connect || p.exists != tc.want.exists ||
			p.createFirst != tc.want.createFirst || p.release != tc.want.release || p.source != arch.Path ||
			p.entries != len(arch.Entries) {
			t.Errorf("%s: %+v", tc.name, p)
		}
	}
	if got := restoreMaintenanceDB([]string{"postgres"}, "postgres"); got != "template1" {
		t.Errorf("--create of postgres connects to %q", got)
	}
	if got := restoreMaintenanceDB([]string{"radu"}, "app"); got != "template1" {
		t.Errorf("no postgres: %q", got)
	}
}

// Start into an existing database asks for its name typed; the run gets the
// form's options, a percentage over the archive's entries, and the
// warnings on success. Close hides the dialog.
func TestRestoreStartIntoAnExistingDatabase(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "app")
	d, a := fx.d, fx.a
	d.cbClean.SetChecked(true)
	d.syncForm()
	d.cbIfExists.SetChecked(true)
	d.fJobs.SetValue("3")
	d.startRestore()
	tc := a.confirmTypedDialog()
	drainUntil(t, a, func() bool { return tc.Visible() }, "the overwrite prompt")
	if len(fx.runs) != 0 || d.mode != restoreModeForm {
		t.Fatal("ran before the prompt was answered")
	}
	tc.Hide()
	tc.OnConfirm(true)
	if d.mode != restoreModeProgress {
		t.Fatalf("not in progress: %q", d.status)
	}
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the restore")
	if len(fx.runs) != 1 || len(fx.created) != 0 {
		t.Fatalf("runs %+v, created %v", fx.runs, fx.created)
	}
	r := fx.runs[0]
	if r.connect != "app" || !r.o.Clean || !r.o.IfExists || r.o.Jobs != 3 || r.o.Path != fx.archive {
		t.Errorf("run %+v", r)
	}
	// Two of the archive's four entries: the first line posts at once (25%),
	// the second is held back by the throttle.
	if lastTask(a).Err != nil || lastTask(a).Progress != 25 && lastTask(a).Progress != 50 {
		t.Errorf("task %+v", lastTask(a))
	}
	msg, style := progressMessage(t, d)
	if style != theme.StyleDialog() || msg != "Restore completed successfully. 1 warning(s): a warning" {
		t.Errorf("done message %q", msg)
	}
	d.HandleKey(key(tcell.KeyEnter))
	if d.Visible() {
		t.Error("Close left the dialog open")
	}
}

// A missing target is created, after a Yes, before pg_restore runs into
// it; a No runs nothing.
func TestRestoreCreatesAMissingTarget(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "")
	d, a := fx.d, fx.a
	d.fTarget.SetValue("Fresh")
	answer := func(key tcell.Key) {
		t.Helper()
		d.startRestore()
		cd := a.confirmDialog()
		drainUntil(t, a, func() bool { return cd.Visible() }, "the create prompt")
		if !strings.Contains(cd.Message(), `"fresh" does not exist`) {
			t.Fatalf("prompt %q", cd.Message())
		}
		if key == tcell.KeyTab {
			cd.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		}
		cd.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	}
	answer(tcell.KeyTab) // No
	if d.mode != restoreModeForm || len(fx.created) != 0 {
		t.Fatalf("No: mode %d, created %v", d.mode, fx.created)
	}
	answer(tcell.KeyEnter) // Yes
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the restore")
	if !slices.Equal(fx.created, []string{"fresh"}) || len(fx.runs) != 1 || fx.runs[0].connect != "fresh" {
		t.Errorf("created %v, runs %+v", fx.created, fx.runs)
	}

	// A creation that fails is the task's failure; pg_restore never runs.
	fx = newRestoreFixture(t, pgmo.PostgreSQL18, "")
	fx.d.createDatabase = func(context.Context, *db.ServerConn, string) error { return errors.New("permission denied") }
	fx.d.fTarget.SetValue("other")
	d, a = fx.d, fx.a
	d.startRestore()
	drainUntil(t, a, func() bool { return a.confirmDialog().Visible() }, "the create prompt")
	a.confirmDialog().HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the restore")
	if lastTask(a).Err == nil || len(fx.runs) != 0 {
		t.Errorf("err %v, runs %d", lastTask(a).Err, len(fx.runs))
	}
}

// --create runs at once on a missing database, connected to postgres; a
// plan refused says why on the form, from the inspect view too.
func TestRestoreCreateAndRefusals(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "")
	d, a := fx.d, fx.a
	d.listArchive = func(_ context.Context, _ *dump.Client, path string) (*dump.Archive, error) {
		return &dump.Archive{Path: path, Format: dump.FormatTar, Database: "gone"}, nil
	}
	d.cbCreate.SetChecked(true)
	d.syncForm()
	d.startRestore()
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the restore")
	if len(fx.runs) != 1 || fx.runs[0].connect != "postgres" || !fx.runs[0].o.Create || lastTask(a).Label != "Restore gone" {
		t.Errorf("runs %+v, task %q", fx.runs, lastTask(a).Label)
	}

	fx = newRestoreFixture(t, pgmo.PostgreSQL18, "app")
	d, a = fx.d, fx.a
	d.archive = &dump.Archive{Path: fx.archive}
	d.setMode(restoreModeInspect)
	d.cbCreate.SetChecked(true)      // "app" exists, and no --clean
	d.HandleKey(key(tcell.KeyEnter)) // Restore
	drainUntil(t, a, func() bool { return d.statusErr }, "the refusal")
	if d.mode != restoreModeForm || !strings.Contains(d.status, "already exists") || len(fx.runs) != 0 {
		t.Errorf("mode %d, status %q", d.mode, d.status)
	}
}

// A failed run's error is the progress view's message; Cancel Restore
// cancels the run's context.
func TestRestoreFailureAndCancel(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "")
	d, a := fx.d, fx.a
	d.fTarget.SetValue("app")
	d.cbCreate.SetChecked(true)
	d.cbClean.SetChecked(true)
	d.syncForm()
	d.listArchive = func(_ context.Context, _ *dump.Client, path string) (*dump.Archive, error) {
		return &dump.Archive{Path: path, Database: "gone"}, nil
	}
	d.runRestore = func(context.Context, *dump.Client, *db.ServerConn, string, dump.RestoreOptions) (*dump.RestoreResult, error) {
		return nil, errors.New("pg_restore 18.7: 2 error(s) ignored on restore, the rest restored; the first: x")
	}
	d.startRestore()
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the failed restore")
	if msg, style := progressMessage(t, d); style != theme.StyleDialogError() ||
		!strings.HasPrefix(msg, "Failed: pg_restore 18.7: 2 error(s) ignored") {
		t.Errorf("message %q", msg)
	}

	fx = newRestoreFixture(t, pgmo.PostgreSQL18, "")
	d, a = fx.d, fx.a
	d.cbCreate.SetChecked(true)
	d.syncForm()
	d.listArchive = func(_ context.Context, _ *dump.Client, path string) (*dump.Archive, error) {
		return &dump.Archive{Path: path, Database: "gone"}, nil
	}
	started := make(chan struct{})
	d.runRestore = func(ctx context.Context, _ *dump.Client, _ *db.ServerConn, _ string, _ dump.RestoreOptions) (*dump.RestoreResult, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	d.startRestore()
	drainUntil(t, a, func() bool { return lastTask(a) != nil }, "the restore's start")
	<-started
	if got := d.ButtonGroup().Labels(); !slices.Equal(got, []string{"Hide", "Cancel Restore"}) {
		t.Errorf("buttons %v", got)
	}
	d.HandleKey(key(tcell.KeyRight))
	d.HandleKey(key(tcell.KeyEnter))
	drainUntil(t, a, func() bool { return lastTaskDone(a) }, "the cancelled restore")
	if !lastTask(a).Cancelled {
		t.Error("not cancelled")
	}
}

// An Analyze still reading when the restore starts is abandoned: its result
// neither replaces the progress view nor changes the form behind it.
func TestRestoreProgressSurvivesQueuedAnalyze(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "app")
	d, a := fx.d, fx.a
	stopped := make(chan struct{})
	d.listArchive = func(ctx context.Context, _ *dump.Client, path string) (*dump.Archive, error) {
		<-ctx.Done()
		close(stopped)
		return &dump.Archive{Path: path, Database: "late"}, nil
	}
	d.analyze()
	task, _ := a.tasks.Start(t.Context(), "Restore app")
	d.showProgress(task, "app", fx.archive, nil)
	select {
	case <-stopped:
	case <-time.After(uiTimeout):
		t.Fatal("the restore's start left Analyze reading")
	}
	for deadline := time.Now().Add(uiTimeout); !a.hasPending(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Analyze posted no result")
		}
	}
	a.drainPending()
	wantOnScreen(t, showOn(d, 80, 24), "Restore Database - Progress", "[ Cancel Restore ]")
	if d.archive != nil {
		t.Error("the abandoned Analyze set the archive")
	}
	task.Cancel()
}
