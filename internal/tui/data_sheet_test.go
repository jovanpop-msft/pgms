package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/export"
	"github.com/radix29/gokit/fileutil"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/dataload"
	dbconn "github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/propsheet"
)

func TestDataMenuItems(t *testing.T) {
	a := newTestApp()
	sc := unprobed(t)
	for typ, want := range map[NodeType][]string{
		NodeTables:           {"Import File to New Table..."},
		NodeTable:            {"Import Data...", "Export Data", "Copy Table To..."},
		NodeView:             {"Export Data"},
		NodeMaterializedView: {"Export Data"},
		NodeForeignTable:     {"Export Data"},
		NodeSequence:         nil,
	} {
		if got := menuLabels(a.dataMenuItems(opNode(sc, typ, "app", "x"))); !slices.Equal(got, want) {
			t.Errorf("%v: %v, want %v", typ, got, want)
		}
	}
	system := opNode(sc, NodeTable, "pg_catalog", "pg_class")
	system.data.System = true
	if it := a.dataMenuItems(system)[0]; it.Enabled() || it.Note == "" {
		t.Error("Import Data offered on a system table")
	}
	group := opNode(sc, NodeSchemaGroup, "app", "app")
	for of, n := range map[NodeType]int{NodeTables: 1, NodeViews: 0} {
		if group.data.GroupOf = of; len(a.dataMenuItems(group)) != n {
			t.Errorf("a schema group of %v: %v", of, menuLabels(a.dataMenuItems(group)))
		}
	}
}

// openImport is Import Data on file text (name its file's) built over cols, or
// for a new table in public or app when cols is nil.
func openImport(t *testing.T, name, text string, cols []*pgmo.Column, used ...pgmo.UsedName) *ImportDataDialog {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	d := newTestApp().importDataDialog()
	d.path, d.dbName, d.schema = path, pgmotest.DefaultDatabase, "app"
	d.format, _ = dataload.FormatOf(path)
	pf := &importPrefetch{importSample: readImportSample(path, d.format, dataload.Options{}), cols: cols}
	if cols != nil {
		d.table = pgmo.ObjectName{Schema: "app", Name: "T"}
	} else {
		pf.inSchemaPrefetch = inSchema(used...)
	}
	buildNew(&d.newObjectDialog, unprobed(t), pf)
	d.prefetch = pf
	return d
}

// jobScript is what Script Changes shows for d, or preflight's refusal.
func jobScript[P any](t *testing.T, d *dataSheet[P]) (string, error) {
	t.Helper()
	for _, f := range d.forms {
		f.Commit()
	}
	if err := d.preflight(); err != nil {
		return "", err
	}
	ctx, script := pgmo.WithScript(t.Context())
	tail, err := d.job.script(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return script.String() + tail, nil
}

func selectGridRow(f *propsheet.Form, row int) {
	g := f.Grids()[0]
	g.SetSelectedRow(row)
	if g.OnSelectRow != nil {
		g.OnSelectRow(row)
	}
}

// A new table takes the file's names, exact, and the guessed types, edited on
// Columns.
func TestImportNewTable(t *testing.T) {
	d := openImport(t, "My sales-2026.csv", "Id,at,zip\n1,2026-01-02,01234\n", nil)
	cols := d.forms[importColumnsPage]
	check(t, cols, "Primary key")
	selectGridRow(cols, 1)
	text(t, cols, "Name", "Sold At")
	if _, err := jobScript(t, &d.dataSheet); err != nil {
		t.Fatal(err)
	}
	text(t, cols, "Name", `"Sold At"`)
	got, err := jobScript(t, &d.dataSheet)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"CREATE TABLE app.my_sales_2026 (", `"Id" integer`, `"Sold At" date`, "zip text", `PRIMARY KEY ("Id")`,
		`-- \copy app.my_sales_2026 ("Id", "Sold At", zip) FROM '`, "FORMAT csv, HEADER true"} {
		if !strings.Contains(got, want) {
			t.Errorf("the script has no %s:\n%s", want, got)
		}
	}
	// A column left out: \copy could not read the file, so it is not claimed.
	selectGridRow(cols, 2)
	formRow[*propsheet.CheckRow](t, cols, "Load").Edit(false)
	got, err = jobScript(t, &d.dataSheet)
	if err != nil || strings.Contains(got, `\copy`) || strings.Contains(got, "zip") {
		t.Errorf("without zip: %v\n%s", err, got)
	}
}

// A type left as guessed is checked against the rows past the sample; one typed,
// or named by the file, is not.
func TestImportNewTableChecksGuessedTypes(t *testing.T) {
	guess := func(d *ImportDataDialog) string {
		t.Helper()
		plan, _, err := newTablePlan(d.items)
		if err != nil {
			t.Fatal(err)
		}
		return plan.Columns[0].Guess
	}
	d := openImport(t, "f.csv", "a,b\n1e300,x\n", nil)
	if got := guess(d); got != "double precision" {
		t.Errorf("as guessed: %q", got)
	}
	cols := d.forms[importColumnsPage]
	selectGridRow(cols, 0)
	text(t, cols, "Data type", "float8")
	if got := guess(d); got != "" {
		t.Errorf("a typed type: %q", got)
	}
	d = openImport(t, "f.jsonl", `{"_resultSet":{"columns":[{"name":"a","key":"a","type":"date"}]}}
{"a":"2026-01-02"}
`, nil)
	if got := guess(d); got != "" {
		t.Errorf("the file's own type: %q", got)
	}
}

// The \copy a script gives reads money as pgMS does, and says so only then.
func TestImportScriptSetsMoney(t *testing.T) {
	const setting = "-- SET lc_monetary = 'C';\n-- \\copy "
	d := openImport(t, "t.csv", "a,b\n1,2\n", nil)
	if got, err := jobScript(t, &d.dataSheet); err != nil || strings.Contains(got, "lc_monetary") {
		t.Errorf("without money: %v\n%s", err, got)
	}
	text(t, d.forms[importColumnsPage], "Data type", "Money")
	if got, err := jobScript(t, &d.dataSheet); err != nil || !strings.Contains(got, setting) {
		t.Errorf("a new money column: %v\n%s", err, got)
	}

	// An existing column may hold it through a domain.
	d = openImport(t, "t.csv", "a,b\n1,2\n", []*pgmo.Column{{Name: "a", Type: "app.amount"}, {Name: "b", Type: "integer"}})
	d.prefetch.money = map[string]bool{"a": true}
	if got, err := jobScript(t, &d.dataSheet); err != nil || !strings.Contains(got, setting) {
		t.Errorf("a domain over money: %v\n%s", err, got)
	}
}

// A header cell may hold a line break, which would end the comment the COPY is
// in and leave the rest of the name to run.
func TestLoadScriptCommentsHoldLineBreaks(t *testing.T) {
	for _, name := range []string{"t.csv", "t.jsonl"} {
		spec := dataload.LoadSpec{Path: "/tmp/a\nb/" + name, Schema: "app", Table: "T\nu", Plan: &dataload.Plan{}}
		spec.Format, _ = dataload.FormatOf(name)
		spec.Plan.Add("f", &pgmo.Column{Name: "a\r\nDROP TABLE x; --"}, "")
		scripts := []string{copyCommand(spec, true),
			copyTableNote(pgmo.ObjectName{Schema: "s", Name: "a\nb"}, "d\ne", pgmo.ObjectName{Schema: "app", Name: "T\nu"})}
		for _, script := range scripts {
			for line := range strings.Lines(script) {
				if !strings.HasPrefix(line, "--") || strings.Contains(line, "\r") {
					t.Errorf("%q is outside the comment in\n%s", line, script)
				}
			}
		}
	}
}

// A name with a line break, as a spreadsheet's wrapped heading has, stays inside
// the comment that says how the rows are sent: psql's \copy, one line, cannot
// name it.
func TestDataScriptsKeepLineBreaksInComments(t *testing.T) {
	inComments := func(what, got string) {
		t.Helper()
		_, tail, ok := strings.Cut(got, "-- Then")
		if !ok {
			t.Fatalf("%s: no comment on the rows:\n%s", what, got)
		}
		for line := range strings.FieldsFuncSeq("-- Then"+tail, func(r rune) bool { return r == '\n' || r == '\r' }) {
			if !strings.HasPrefix(line, "--") {
				t.Errorf("%s: %q is outside the comment:\n%s", what, line, got)
			}
		}
		if strings.Contains(tail, `\copy`) {
			t.Errorf("%s: \\copy of a name with a line break:\n%s", what, got)
		}
	}
	for _, br := range []string{"\n", "\r"} {
		for _, name := range []string{"t.csv", "t" + br + "u.csv"} {
			heading := "Unit" + br + "price"
			if name != "t.csv" {
				heading = "price"
			}
			got, err := jobScript(t, &openImport(t, name, "id,\""+heading+"\"\n1,2\n", nil).dataSheet)
			if err != nil {
				t.Fatal(err)
			}
			inComments("import "+name, got)
		}

		d := newTestApp().copyTableDialog()
		d.sc, d.dbName = unprobed(t), "d"+br+"b"
		d.setJob(d.sc, "to", dataload.CopySpec{Source: pgmo.ObjectName{Schema: "app", Name: "a" + br + "b"},
			Target: pgmo.ObjectName{Schema: "app", Name: "c" + br + "d"}})
		got, err := d.job.script(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		inComments("copy", got)
	}
}

func TestImportNewTableRefuses(t *testing.T) {
	d := openImport(t, "t.csv", "a,b\n1,2\n", nil, pgmo.UsedName{Schema: "app", Name: "t"})
	if _, err := jobScript(t, &d.dataSheet); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a name taken: %v", err)
	}
	text(t, d.forms[importGeneralPage], "Name", "t2")
	cols := d.forms[importColumnsPage]
	for _, c := range []struct{ label, value, want string }{
		{"Name", "b", "already exists in the table"}, {"Name", "", "name is required"}, {"Data type", " ", "no data type"},
	} {
		row := formRow[*propsheet.TextRow](t, cols, c.label)
		old := row.Value()
		row.Edit(c.value)
		_, err := jobScript(t, &d.dataSheet)
		pe, ok := errors.AsType[*pageError](err)
		if !ok || pe.page != importColumnsPage || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %q: %v, want %q on Columns", c.label, c.value, err, c.want)
		}
		row.Edit(old)
	}
}

// File columns find theirs by exact name first, then by one differing in case
// alone; a generated column is never one.
func TestImportIntoExistingTable(t *testing.T) {
	cols := []*pgmo.Column{{Name: "id", Type: "integer"}, {Name: "ID", Type: "integer"}, {Name: "Note", Type: "text"},
		{Name: "g", Type: "integer", Generated: pgmo.GeneratedStored}}
	d := openImport(t, "t.tsv", "note\tID\tg\n\t1\t2\n", cols)
	got := []*pgmo.Column{d.items[0].into, d.items[1].into, d.items[2].into}
	if !slices.Equal(got, []*pgmo.Column{cols[2], cols[1], nil}) {
		t.Fatalf("matched %v", got)
	}
	script, err := jobScript(t, &d.dataSheet)
	if err != nil || strings.Contains(script, "TRUNCATE") || !strings.Contains(script, `COPY app."T" ("Note", "ID") FROM STDIN`) || d.job.confirm != "" {
		t.Errorf("%v, confirm %q\n%s", err, d.job.confirm, script)
	}
	check(t, d.forms[importGeneralPage], "Truncate the table first")
	if script, _ = jobScript(t, &d.dataSheet); !strings.Contains(script, `TRUNCATE TABLE app."T"`) || d.job.confirm == "" {
		t.Errorf("truncating: confirm %q\n%s", d.job.confirm, script)
	}
	// Two file columns into one, then none at all.
	page := d.forms[importColumnsPage]
	selectGridRow(page, 0)
	pick(t, page, "Loads into", 2)
	if _, err := jobScript(t, &d.dataSheet); err == nil || !strings.Contains(err.Error(), "both load into") {
		t.Errorf("two into one: %v", err)
	}
	for row := range 2 {
		selectGridRow(page, row)
		pick(t, page, "Loads into", 0)
	}
	if _, err := jobScript(t, &d.dataSheet); !errors.Is(err, errNoColumns) {
		t.Errorf("nothing loaded: %v", err)
	}
}

// OK runs the job once: a failure keeps the sheet open to try again, a success
// closes it, reloads and says what was loaded; a TRUNCATE asks first.
func TestDataSheetRuns(t *testing.T) {
	d := openImport(t, "t.csv", "id\n1\n", []*pgmo.Column{{Name: "id", Type: "integer"}})
	a := d.app
	d.ctx, d.cancel = context.WithCancel(t.Context())
	d.SetPages(d.pages)
	d.Show()
	runs, reloads, fail := 0, 0, errors.New("line 2: refused")
	build := d.preflight
	d.preflight = func() error {
		err := build()
		d.job.run = func(context.Context, func(int64)) (string, error) { runs++; return "1 row(s) loaded.", fail }
		d.job.after = func() { reloads++ }
		return err
	}
	d.OnOK()
	createRuns(t, a, d)
	if !d.Visible() || d.Message() != "Nothing was loaded: line 2: refused" || reloads != 0 {
		t.Fatalf("after a failure: visible %v, %q, %d reloads", d.Visible(), d.Message(), reloads)
	}
	fail = nil
	check(t, d.forms[importGeneralPage], "Truncate the table first")
	d.OnApply()
	if d.Applying() || !a.confirmDialog().Visible() {
		t.Fatal("a TRUNCATE ran unasked")
	}
	answerConfirm(t, a, false) // opens on No
	if runs != 1 {
		t.Fatal("No ran it")
	}
	d.OnApply()
	answerDelete(t, a, false)
	createRuns(t, a, d)
	if runs != 2 || reloads != 1 || !d.Visible() || a.statusText != "1 row(s) loaded." {
		t.Errorf("%d runs, %d reloads, status %q", runs, reloads, a.statusText)
	}
	d.OnApply()
	if runs != 2 || !strings.Contains(d.Message(), "already loaded") {
		t.Errorf("a second Apply: %d runs, %q", runs, d.Message())
	}
	d.OnOK()
	if d.Visible() {
		t.Error("OK after Apply left the sheet open")
	}
}

func openCopy(t *testing.T, conns ...*dbconn.ServerConn) *CopyTableDialog {
	t.Helper()
	d := newTestApp().copyTableDialog()
	d.dbName, d.source, d.conns, d.databasesOf = "shop", pgmo.ObjectName{Schema: "app", Name: "T"}, conns, conns[0]
	buildNew(&d.newObjectDialog, conns[0], &copyPrefetch{databases: []string{"other", "shop"}})
	return d
}

func TestCopyTableRefuses(t *testing.T) {
	d := openCopy(t, unprobed(t))
	f := d.forms[0]
	if err := d.preflight(); err == nil || !strings.Contains(err.Error(), "same table") {
		t.Errorf("onto itself: %v", err)
	}
	formRow[*propsheet.RadioRow](t, f, "Rows go into").Edit(copyToExisting)
	check(t, f, "Truncate the table first")
	if err := d.preflight(); err == nil || !strings.Contains(err.Error(), "same table") {
		t.Errorf("truncating itself: %v", err)
	}
	pick(t, f, "Database", 0)
	if err := d.preflight(); err != nil || !strings.Contains(d.job.confirm, `app."T" in database other`) || d.job.database != "other" {
		t.Errorf("another database: %v, confirm %q", err, d.job.confirm)
	}
	d.databasesOf = nil
	if err := d.preflight(); err == nil || !strings.Contains(err.Error(), "not read yet") {
		t.Errorf("with the databases unread: %v", err)
	}
}

// Another server's databases replace the list, the one chosen kept by name;
// a read that fails is no list, and going back reads the first server's again.
func TestCopyTableListsTheServersDatabases(t *testing.T) {
	from, f1 := opFake(t)
	to, f2 := opFake(t)
	f1.On("FROM pg_catalog.pg_database d", rowsOf(databaseTypes, databaseRow("a", false, true, -1), databaseRow("closed", false, false, -1),
		databaseRow("shop", false, true, -1)))
	f2.On("FROM pg_catalog.pg_database d", func(pgmotest.Query) pgmotest.Result { return pgmotest.Result{Err: errors.New("boom")} })
	d := openCopy(t, from, to)
	d.ctx = t.Context()
	server, database := formRow[*propsheet.SelectRow](t, d.forms[0], "Server"), formRow[*propsheet.SelectRow](t, d.forms[0], "Database")
	if l := server.Items(); l[0] == l[1] {
		t.Fatalf("two connections share the label %q", l[0])
	}
	database.Edit(1)
	server.Edit(1)
	drainUntil(t, d.app, func() bool { return strings.Contains(d.Message(), "boom") }, "the refusal")
	if d.databasesOf != nil || len(database.Items()) != 0 {
		t.Errorf("a failed read left the list %v", database.Items())
	}
	server.Edit(0)
	drainUntil(t, d.app, func() bool { return d.databasesOf == from }, "the source's list")
	if !slices.Equal(database.Items(), []string{"a", "shop"}) {
		t.Errorf("databases %v", database.Items())
	}
}

// Changed options read the file again and rebuild Columns; a file that does not
// read leaves General to choose others, and nothing loads until it does.
func TestImportFileOptions(t *testing.T) {
	cols := []*pgmo.Column{{Name: "id", Type: "integer"}, {Name: "g", Type: "integer", Generated: pgmo.GeneratedStored}, {Name: "name", Type: "text"}}
	d := openImport(t, "t.csv", "1;Jos\xe9\n2;x\n", cols)
	d.ctx, d.cancel = context.WithCancel(t.Context())
	d.SetPages(d.pages)
	d.Show()
	general := d.forms[importGeneralPage]
	if _, err := jobScript(t, &d.dataSheet); !errors.Is(err, dataload.ErrEncoding) {
		t.Fatalf("a Latin 1 file read as UTF-8: %v", err)
	}
	reread := func() {
		t.Helper()
		if _, err := jobScript(t, &d.dataSheet); err == nil || !strings.Contains(err.Error(), "still being read") {
			t.Errorf("while the file is read: %v", err)
		}
		drainUntil(t, d.app, func() bool { return !d.reading }, "the file")
	}
	pick(t, general, "Delimiter", 1)
	formRow[*propsheet.CheckRow](t, general, "First row names the columns").Edit(false)
	pick(t, general, "Encoding", 1+slices.Index(dataload.EncodingNames(), "windows-1252"))
	reread()
	if d.items[0].into != cols[0] || d.items[1].into != cols[2] || d.sample.Rows[0][1] != "Jos\u00e9" {
		t.Errorf("matched %v, %v, rows %q", d.items[0].into, d.items[1].into, d.sample.Rows)
	}
	got, err := jobScript(t, &d.dataSheet)
	if want := "WITH (FORMAT csv, HEADER false, DELIMITER ';', ENCODING 'WIN1252')"; err != nil || !strings.Contains(got, want) {
		t.Errorf("%v\n%s\nwant %s", err, got, want)
	}
	// No server encoding reads it: \copy is not claimed.
	pick(t, general, "Encoding", 1+slices.Index(dataload.EncodingNames(), "ibm850"))
	reread()
	if got, err = jobScript(t, &d.dataSheet); err != nil || strings.Contains(got, `\copy`) {
		t.Errorf("%v\n%s", err, got)
	}
}

// The sheet's SELECT: the columns ticked, and a condition that cannot end it.
func TestExportDataDialog(t *testing.T) {
	d := newTestApp().exportDataDialog()
	d.source = nodeData{Type: NodeTable, Schema: "app", Name: "T", DBName: pgmotest.DefaultDatabase}
	buildNew(&d.newObjectDialog, unprobed(t), &exportPrefetch{cols: []*pgmo.Column{{Name: "id"}, {Name: "Order Date"}, {Name: "x"}}})
	d.prefetch = &exportPrefetch{}
	want := func(sql string) {
		t.Helper()
		if err := d.preflight(); err != nil || d.text != sql {
			t.Errorf("%v\n%s\nwant\n%s", err, d.text, sql)
		}
	}
	want("SELECT *\nFROM app.\"T\"")
	general, columns := d.forms[exportGeneralPage], d.forms[exportColumnsPage]
	var grid *propsheet.ToggleGridRow
	for _, r := range columns.Rows() {
		if g, ok := r.(*propsheet.ToggleGridRow); ok {
			grid = g
		}
	}
	grid.Toggle(2, 0)
	text(t, general, "WHERE", "id > 1 -- recent")
	text(t, general, "ORDER BY", "id DESC")
	pick(t, general, "Format", len(exportDataFormats)-1)
	want("SELECT id, \"Order Date\"\nFROM app.\"T\"\nWHERE (id > 1 -- recent\n)\nORDER BY id DESC")
	if !d.format.jsonl {
		t.Errorf("format %+v", d.format)
	}
	for bad, part := range map[string]string{"x = 'a": "string literal is not closed", "true; DELETE FROM t": "';'"} {
		text(t, general, "WHERE", bad)
		if err := d.preflight(); err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	text(t, general, "WHERE", "")
	grid.Toggle(0, 0)
	grid.Toggle(1, 0)
	if pe, ok := errors.AsType[*pageError](d.preflight()); !ok || pe.page != exportColumnsPage {
		t.Error("no column ticked was accepted")
	}
}

// The .jsonl Export Data writes is one Import Data reads, whatever the file is
// called; a failed export leaves what was there.
func TestExportJSONLReadsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.data")
	write := func(failed bool) {
		t.Helper()
		f, err := newExportFile(path, "shop", exportDataFormat{jsonl: true}, true, func(int64) {})
		if err != nil {
			t.Fatal(err)
		}
		for _, err := range []error{f.BeginSet([]string{"id", "s"}, []uint32{23, 25}), f.Row([]string{"-1", "=x"}, []bool{false, false}),
			f.Row([]string{"2", ""}, []bool{false, true}), f.EndSet(2), f.finish(failed)} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	write(true)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a failed export wrote the file: %v", err)
	}
	write(false)
	s, err := dataload.ReadSample(path, dataload.JSONL, dataload.Options{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if s.Count != 2 || !slices.Equal(s.Types, []string{"int4", "text"}) || s.Rows[0][1] != "=x" || !s.Nulls[1][1] {
		t.Errorf("read back %+v", s)
	}
}

// The sink writes each format, commits nothing itself and reports the rows.
func TestExportSink(t *testing.T) {
	for f, want := range map[export.Format]string{
		export.FormatCSV:  "id,s\n-1,'=x\n2,\n",
		export.FormatTSV:  "id\ts\n-1\t'=x\n2\t\n",
		export.FormatJSON: "[\n{\"id\":-1,\"s\":\"=x\"},\n{\"id\":2,\"s\":null}\n]\n",
	} {
		path := filepath.Join(t.TempDir(), "out")
		st, err := fileutil.CreateStream(path, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		var sink query.RowSink = &exportSink{st: st, format: f, neutralize: true, progress: func(int64) {}}
		for _, err := range []error{sink.BeginSet([]string{"id", "s"}, []uint32{23, 25}), sink.Row([]string{"-1", "=x"}, []bool{false, false}),
			sink.Row([]string{"2", ""}, []bool{false, true}), sink.EndSet(2), st.Commit()} {
			if err != nil {
				t.Fatal(err)
			}
		}
		if b, _ := os.ReadFile(path); string(b) != want {
			t.Errorf("%v:\n%s\nwant\n%s", f, b, want)
		}
	}
}
