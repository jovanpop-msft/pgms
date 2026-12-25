package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/gokit/textenc"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"

	"github.com/radix29/pgms/internal/cli/connect"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
)

// data_import.go is data import: gossms's data_import.go over COPY. The
// server parses every value as its column's type, so there are no cell
// parsers, and COPY has no switches for constraints, triggers or table
// locks. TRUNCATE is transactional, so --truncate-first and the load are one
// transaction.

// data import's options.
const (
	optInFile        = "in-file"
	optInFormat      = "in-format"
	optTruncateFirst = "truncate-first"
)

func dataImportCommand(d Deps) *spec.Command {
	return &spec.Command{
		Path:    []string{"data", "import"},
		Summary: "Load a .csv, .tsv or .jsonl file into a table (COPY)",
		Description: "Streams --in-file into the table through COPY FROM STDIN, the way psql's \\copy loads. The file " +
			"is what data export writes: .csv or .tsv with a header row (NULL an empty field, the empty string \"\"; " +
			"a byte order mark is ignored), or pgms's .jsonl (a _resultSet line, one object per row, a _summary " +
			"line); one that a limit such as --max-rows cut, or that a failed command wrote, is exit 2; one result set per file. --in-format names the format for stdin (--in-file -) or another " +
			"extension. File columns are matched to the table's by name, exactly; a name the table lacks is exit 2. " +
			"The table's columns missing from the file take their defaults; generated columns in the file are skipped " +
			"with a warning, so an export loads back; an identity column in the file keeps the file's values, GENERATED " +
			"ALWAYS too, and its sequence is not advanced. The server parses each value as its column's type; one it " +
			"refuses is exit 2 naming the line and column. The load is one statement, all or nothing: on any failure " +
			"the table is as it was. CHECK and FOREIGN KEY constraints are checked and triggers fire, as for any " +
			"insert. Needs --allow write and INSERT on the columns loaded (exit 9 without). --truncate-first empties " +
			"the table first (TRUNCATE TABLE) in the load's transaction, so a load that fails keeps the old rows: it " +
			"is ddl, needs TRUNCATE on the table, and needs --confirm with the table as given. A table another " +
			"table's foreign key references cannot be truncated. --dry-run reads the whole file and loads nothing; " +
			"values are checked by the server only when they are loaded. A record — object, type, inFile, format, " +
			"truncateFirst, rows, dryRun (and sql, on a dry run) — and set columns: each file column and the table " +
			"column it loads (action load or skipped), then the table's columns left to their defaults (action default).",
		Args: []spec.Arg{{Name: "table", Help: "The table to load: schema.name, or a name alone when one schema has it",
			Format: "schema.name", Required: true}},
		Options: slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{
			{Name: optInFile, Type: spec.TypeString, Help: "The file to load: .csv, .tsv or .jsonl; - reads stdin (with --in-format)"},
			{Name: optInFormat, Type: spec.TypeEnum, Enum: importFormats,
				Help: "The file's format when its extension does not name one, or for stdin"},
			{Name: optTruncateFirst, Type: spec.TypeBool,
				Help: "TRUNCATE TABLE before loading, in the same transaction: ddl, needs TRUNCATE on the table and --confirm"},
			{Name: optConfirm, Type: spec.TypeString, Help: "The table, as given: accepts --truncate-first"},
			{Name: optTimeout, Type: spec.TypeInt, Default: strconv.Itoa(defaultTimeout),
				Help: "Seconds the load may take; 0 is no limit"},
		}),
		Class: spec.ClassWrite,
		Run:   d.dataImport,
		Examples: []string{
			"pgms data import -p dev sales.customer --in-file customers.csv --allow write --dry-run",
			"pgms data import -p dev sales.customer --in-file customers.jsonl --allow write",
			"pgms data import -p dev sales.customer --in-file customers.csv --truncate-first --confirm sales.customer --allow ddl",
		},
	}
}

// importInput is --in-file and its format.
type importInput struct {
	path   string // "-" is stdin
	format importFormat
}

// readImportInput checks --in-file and settles its format: --in-format, or
// the extension.
func readImportInput(inv *spec.Invocation) (importInput, error) {
	if !inv.Given[optInFile] {
		return importInput{}, usageError("data import needs --in-file",
			"Name the file to load (.csv, .tsv or .jsonl), or - for stdin with --in-format.")
	}
	in := importInput{path: inv.Values[optInFile].(string)}
	if in.path == "" {
		return in, usageError("--in-file: empty path", "")
	}
	if inv.Given[optInFormat] {
		in.format = importFormat(inv.Values[optInFormat].(string))
		return in, nil
	}
	if in.path == "-" {
		return in, usageError("--in-file -: stdin has no extension to name its format", "Add --in-format csv, tsv or jsonl.")
	}
	switch ext := strings.ToLower(filepath.Ext(in.path)); ext {
	case ".csv", ".tsv", ".jsonl":
		in.format = importFormat(ext[1:])
	case ".json":
		return in, usageError("--in-file "+in.path+": .json is not imported",
			"Export to .jsonl instead — the same rows, one per line, which a load streams.")
	default:
		return in, usageError("--in-file "+in.path+": the extension names no format",
			"Use .csv, .tsv or .jsonl, or add --in-format.")
	}
	return in, nil
}

// openImportFile opens in and reads its header. The caller closes the
// returned closer.
func openImportFile(inv *spec.Invocation, in importInput) (importFile, io.Closer, error) {
	var r io.Reader
	closer := io.NopCloser(nil)
	if in.path == "-" {
		if inv.Stdin == nil {
			return nil, closer, usageError("--in-file -: no stdin to read", "")
		}
		r = inv.Stdin
	} else {
		f, err := os.Open(in.path)
		if err != nil {
			return nil, closer, usageError(fmt.Sprintf("--in-file %s: %v", in.path, errors.Unwrap(err)), "")
		}
		if fi, err := f.Stat(); err == nil && fi.IsDir() {
			f.Close()
			return nil, closer, usageError("--in-file "+in.path+": is a directory", "")
		}
		r, closer = f, f
	}
	r = textenc.SkipUTF8BOM(r)
	var file importFile
	var err error
	switch in.format {
	case importCSV:
		file, err = newCSVImport(r, ',')
	case importTSV:
		file, err = newCSVImport(r, '\t')
	default:
		file, err = newJSONLImport(r)
	}
	if err != nil {
		closer.Close()
		return nil, io.NopCloser(nil), importFileError(in, err)
	}
	return file, closer, nil
}

// importFileError is a failure reading the file: USAGE_ERROR naming where.
func importFileError(in importInput, err error) *output.Error {
	if ie, ok := errors.AsType[*importError](err); ok {
		return usageError(fmt.Sprintf("--in-file %s: %v", in.path, ie), "")
	}
	return usageError(fmt.Sprintf("--in-file %s: %v", in.path, err), "")
}

// readTruncate is --truncate-first and its --confirm, checked before
// connecting: TRUNCATE removes every row, so --confirm must repeat the table
// exactly as given (BLOCKED otherwise).
func readTruncate(inv *spec.Invocation) (bool, error) {
	truncate := inv.Values[optTruncateFirst].(bool)
	confirm, _ := inv.Values[optConfirm].(string)
	if !truncate {
		if inv.Given[optConfirm] {
			return false, usageError("--confirm accepts --truncate-first, which was not given", "")
		}
		return false, nil
	}
	table := inv.Args[0]
	if confirm != table {
		msg := "--truncate-first removes every row of " + table + " before the load"
		if inv.Given[optConfirm] {
			msg += fmt.Sprintf("; --confirm %q is not the table as given", confirm)
		}
		// Logged as the ddl gateClass would have checked.
		inv.Audit.Class = spec.ClassDDL
		return false, output.NewError(output.CodeBlocked, msg, "Add --confirm "+table+" to accept it.")
	}
	return true, nil
}

// importColumn is one file column and what the load does with it.
type importColumn struct {
	file string
	col  *pgmo.Column // the table's column it names
	skip string       // why it is not loaded: "generated"
}

// importPlan is the file's columns mapped onto the table's.
type importPlan struct {
	cols     []importColumn // in file order
	load     []int          // the file columns loaded, in load order
	defaults []*pgmo.Column // the table's columns the file does not name
}

// loadColumns is the destination columns of the load, in load order.
func (p *importPlan) loadColumns() []string {
	return slicex.Map(p.load, func(fi int) string { return p.cols[fi].col.Name })
}

// planImport maps the file's columns onto object's (cols). A file column the
// table lacks, or two naming one column, is USAGE_ERROR.
func planImport(fileCols []string, cols []*pgmo.Column, object string) (*importPlan, error) {
	p := &importPlan{}
	named := map[*pgmo.Column]bool{}
	for _, name := range fileCols {
		i := slices.IndexFunc(cols, func(c *pgmo.Column) bool { return c.Name == name })
		if i < 0 {
			e := columnNotFound(name, cols, object)
			return nil, usageError(fmt.Sprintf("the file's column %s is not a column of %s", pgsql.QuoteIdent(name), object),
				e.Hint+" Remove the column from the file, or rename it.")
		}
		c := cols[i]
		if named[c] {
			return nil, usageError(fmt.Sprintf("the file names column %s twice", pgsql.QuoteIdent(name)), "")
		}
		named[c] = true
		ic := importColumn{file: name, col: c}
		if c.Generated != pgmo.GeneratedNone {
			ic.skip = "generated"
		} else {
			p.load = append(p.load, len(p.cols))
		}
		p.cols = append(p.cols, ic)
	}
	if len(p.load) == 0 {
		return nil, usageError("no column of the file can be loaded: each is one the server generates", "")
	}
	for _, c := range cols {
		if !named[c] {
			p.defaults = append(p.defaults, c)
		}
	}
	return p, nil
}

// mappingSet is set columns: the file's columns and what each loads into,
// then the table's columns left to their defaults.
func (p *importPlan) mappingSet() output.Set {
	set := output.Set{Name: "columns", Columns: []output.Column{
		{Name: "file_column", Nullable: true}, {Name: "column"}, {Name: "type"}, {Name: "action"},
	}}
	str := func(s string) *string { return &s }
	for _, ic := range p.cols {
		action := "load"
		if ic.skip != "" {
			action = "skipped (" + ic.skip + ")"
		}
		set.Rows = append(set.Rows, []*string{str(ic.file), str(ic.col.Name), str(ic.col.Type), str(action)})
	}
	for _, c := range p.defaults {
		set.Rows = append(set.Rows, []*string{nil, str(c.Name), str(c.Type), str("default")})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// warnings are what the plan makes of the file that the caller may not
// expect: columns left out, and identity columns taking the file's values.
func (p *importPlan) warnings() []string {
	var skipped, identity []string
	for _, ic := range p.cols {
		switch {
		case ic.skip != "":
			skipped = append(skipped, pgsql.QuoteIdent(ic.file)+" ("+ic.skip+")")
		case ic.col.Identity != pgmo.IdentityNone:
			identity = append(identity, pgsql.QuoteIdent(ic.col.Name))
		}
	}
	var out []string
	if len(skipped) > 0 {
		out = append(out, "Not loaded — the server writes these columns itself, so the file's values are ignored: "+
			strings.Join(skipped, ", ")+".")
	}
	if len(identity) > 0 {
		out = append(out, "Identity column "+strings.Join(identity, ", ")+" takes the file's values, and its sequence "+
			"is not advanced: a later insert can collide with a loaded value until the sequence is restarted past it.")
	}
	return out
}

// importRows is the load's rows as data import reads them: each file row's
// loaded cells. count is the rows yielded so far, and emptyCells the empty
// strings read (a one-column CSV cannot tell them from NULL). lines maps a
// row's number back to its file line.
type importRows struct {
	count, emptyCells int64
	lines             rowLines
}

func (r *importRows) rows(p *importPlan, file importFile) iter.Seq2[[]any, error] {
	return func(yield func([]any, error) bool) {
		for {
			cells, isNull, line, err := file.Next()
			if err == io.EOF {
				return
			}
			if err != nil {
				yield(nil, err)
				return
			}
			vals := make([]any, len(p.load))
			for i, fi := range p.load {
				if isNull[fi] {
					continue
				}
				if cells[fi] == "" {
					r.emptyCells++
				}
				vals[i] = cells[fi]
			}
			r.count++
			r.lines.add(r.count, int64(line))
			if !yield(vals, nil) {
				return
			}
		}
	}
}

// rowLines maps a row number to the file line it began on, keeping one entry
// for each place the difference between the two changes: a quoted value
// holding line breaks, or a blank line.
type rowLines []struct{ row, delta int64 }

func (l *rowLines) add(row, line int64) {
	if n := len(*l); n == 0 || (*l)[n-1].delta != line-row {
		*l = append(*l, struct{ row, delta int64 }{row, line - row})
	}
}

func (l rowLines) line(row int64) int64 {
	i := sort.Search(len(l), func(i int) bool { return l[i].row > row })
	if i == 0 {
		return row
	}
	return row + l[i-1].delta
}

// jsonColumns marks the json and jsonb columns of cols, and those of a
// domain over one: the export writes their cells as JSON too.
func jsonColumns(cols []pgmo.CopyColumn) []bool {
	return slicex.Map(cols, func(c pgmo.CopyColumn) bool {
		return c.BaseTypeOID == pgtype.JSONOID || c.BaseTypeOID == pgtype.JSONBOID
	})
}

func (d Deps) dataImport(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	in, err := readImportInput(inv)
	if err != nil {
		return nil, err
	}
	if in.path == "-" && inv.Values[connect.OptPasswordStdin].(bool) {
		return nil, usageError("--in-file - and --password-stdin both read stdin",
			"Pass the password another way (--password-env), or load from a file.")
	}
	truncate, err := readTruncate(inv)
	if err != nil {
		return nil, d.confirmRefusal(inv, err)
	}
	timeout, err := readTimeout(inv)
	if err != nil {
		return nil, err
	}
	class := spec.ClassWrite
	if truncate {
		class = spec.ClassDDL
	}
	res := &output.Result{}
	cfg, profile, err := d.gateClass(inv, res, class)
	if err != nil {
		return res, err
	}
	// The header is read before connecting: a file that is not one to load
	// never costs a connection.
	file, closer, err := openImportFile(inv, in)
	if err != nil {
		return res, err
	}
	defer closer.Close()

	t, sc, err := d.dial(ctx, inv, cfg, profile, false, res)
	if err != nil {
		return res, err
	}
	s := &dataSource{target: t, conn: sc, dbase: sc.Server.DatabaseRef(sc.Server.CurrentDatabase())}
	defer s.close()
	if err := s.resolve(ctx, inv.Args[0]); err != nil {
		return res, err
	}
	if s.kind != kindTable {
		return res, usageError(fmt.Sprintf("%s is a %s: data import loads a table", s.name(),
			strings.ReplaceAll(s.kind, "_", " ")), "Name the table behind it.")
	}
	table, err := s.dbase.TableByName(ctx, s.obj.Schema, s.obj.Name)
	if err != nil {
		return res, readError(err)
	}
	cols, err := table.Columns(ctx)
	if err != nil {
		return res, readError(err)
	}
	plan, err := planImport(file.Columns(), cols, s.name())
	if err != nil {
		return res, err
	}
	if j, ok := file.(*jsonlImport); ok {
		names := slicex.Map(plan.cols, func(ic importColumn) string { return ic.col.Name })
		cc, err := s.dbase.CopyColumns(ctx, pgmo.CopyTarget{Schema: s.obj.Schema, Table: s.obj.Name, Columns: names})
		if err != nil {
			return res, readError(err)
		}
		j.jsonCols = jsonColumns(cc)
	}
	res.Warnings = append(res.Warnings, plan.warnings()...)
	res.Sets = []output.Set{plan.mappingSet()}
	format := in.format
	dry := dryRun(inv)
	rowsField := output.Field{Key: "rows", Value: "0"}
	res.Fields = append(s.fields(),
		output.Field{Key: "inFile", Value: in.path},
		output.Field{Key: "format", Value: string(format)},
		output.Field{Key: "truncateFirst", Value: strconv.FormatBool(truncate)})
	finish := func() {
		res.Fields = append(res.Fields, rowsField, output.Field{Key: "dryRun", Value: strconv.FormatBool(dry)})
	}

	read := &importRows{}
	rows := read.rows(plan, file)
	warnFile := func() {
		if j, ok := file.(*jsonlImport); ok && !j.done {
			res.Warnings = append(res.Warnings, "The file has no _summary line, which pgms writes last: "+
				"if pgms wrote it, it was cut short and rows are missing.")
		}
		if len(file.Columns()) == 1 && format != importJSONL && read.emptyCells > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("A one-column %s file writes a NULL as \"\", the same as "+
				"an empty string: its %d \"\" cells were read as empty strings, none as NULL. Export to .jsonl to keep NULLs.",
				format, read.emptyCells))
		}
	}
	truncateTable := func(ctx context.Context) error { return table.Truncate(ctx, pgmo.TruncateOptions{}) }
	target := pgmo.CopyTarget{Schema: s.obj.Schema, Table: s.obj.Name, Columns: plan.loadColumns()}

	if dry {
		var sql string
		if truncate {
			sctx, script := pgmo.WithScript(ctx)
			if err := truncateTable(sctx); err != nil {
				finish()
				return res, writeError(err)
			}
			sql = script.String()
		}
		for _, err := range rows {
			if err != nil {
				finish()
				return res, importLoadError(in, err, read.lines, s.name())
			}
		}
		rowsField.Value = strconv.FormatInt(read.count, 10)
		finish()
		// pgmo scripts no COPY: its rows are a data stream. This is the
		// statement it sends.
		quoted := slicex.Map(target.Columns, pgsql.QuoteIdent)
		sql += "COPY " + s.name() + " (" + strings.Join(quoted, ", ") + ") FROM STDIN;\n"
		res.Fields = append(res.Fields, output.Field{Key: "sql", Value: sql, Verbatim: true})
		warnFile()
		return res, nil
	}

	rctx, cancel := withTimeout(ctx, timeout)
	defer cancel()
	var n int64
	load := func(ctx context.Context) error {
		if truncate {
			if err := truncateTable(ctx); err != nil {
				return err
			}
		}
		var err error
		n, err = s.dbase.CopyFrom(ctx, target, rows)
		return err
	}
	if truncate {
		err = s.conn.Server.InTransaction(rctx, load)
	} else {
		err = load(rctx)
	}
	if err != nil {
		finish()
		if ctx.Err() == nil && errors.Is(rctx.Err(), context.DeadlineExceeded) {
			return res, loadTimeoutError(timeout)
		}
		return res, importLoadError(in, err, read.lines, s.name())
	}
	rowsField.Value = strconv.FormatInt(n, 10)
	finish()
	warnFile()
	return res, nil
}

// copyContext is the server's CONTEXT for a value COPY could not take: the
// row and, when it is one value's fault, the column.
var copyContext = regexp.MustCompile(`(?m)^COPY .*, line (\d+)(?:, column ([^:\n]+))?`)

// dataException is SQLSTATE class 22: a value its column's type refuses.
const dataException = "22"

const nothingLoaded = "Nothing was loaded: the load is all or nothing."

// importLoadError is a failed load's answer. A file or value fault is
// USAGE_ERROR naming the file's line and column; any other server error maps
// as a write's, its hint naming the line when the server named the row.
// Nothing was loaded, or truncated, either way.
func importLoadError(in importInput, err error, lines rowLines, table string) *output.Error {
	fix := "Fix the file and run again. " + nothingLoaded
	fault := func(e *importError) *output.Error {
		return usageError(fmt.Sprintf("--in-file %s: %v", in.path, e), fix)
	}
	if ie, ok := errors.AsType[*importError](err); ok {
		return fault(ie)
	}
	if ve, ok := errors.AsType[*pgmo.CopyValueError](err); ok {
		return fault(&importError{line: int(lines.line(ve.Row)), column: pgsql.QuoteIdent(ve.Column), err: errors.New(ve.Reason)})
	}
	var at *importError
	if pe, ok := pgmo.AsPgError(err); ok {
		if m := copyContext.FindStringSubmatch(pe.Where); m != nil {
			row, _ := strconv.ParseInt(m[1], 10, 64)
			at = &importError{line: int(lines.line(row)), column: m[2], err: errors.New(pe.Message)}
		}
		if at != nil && strings.HasPrefix(pe.Code, dataException) {
			return fault(at)
		}
	}
	e := writeError(err)
	hint := nothingLoaded
	switch {
	case e.Code == output.CodePermissionDenied:
		e.Hint = "A load needs INSERT on the columns loaded, and --truncate-first TRUNCATE on " + table + "."
	case at != nil:
		hint = fmt.Sprintf("The row is at line %d of the file. %s", at.line, hint)
	}
	e.Hint = strings.TrimSpace(e.Hint + " " + hint)
	return e
}

func loadTimeoutError(d time.Duration) *output.Error {
	return output.NewError(output.CodeTimeout,
		fmt.Sprintf("the load ran longer than --timeout %d s and was cancelled; nothing was loaded", int(d/time.Second)),
		"Raise --timeout (0 is no limit).")
}
