package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"

	"github.com/radix29/pgms/internal/cli/connect"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/safety"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/pgms/internal/sqltext"
)

// data.go is the data group and its reads: gossms's data.go over PostgreSQL.
// SQL Server's TOP is LIMIT, NEWID() is random(), COUNT_BIG(*) is count(*)
// and partition statistics are the planner's reltuples. data import, which
// writes, is data_import.go.

// The data commands' options.
const (
	optRows        = "rows"
	optColumns     = "columns"
	optWhere       = "where"
	optOrderBy     = "order-by"
	optApproximate = "approximate"
	optTopValues   = "top-values"
)

// defaultDataRows is data top's --rows default.
const defaultDataRows = 100

// dataKinds are the kinds whose rows the data commands read: what a
// SELECT reads, and Object Explorer's Select Top 1000 Rows offers.
var dataKinds = []string{kindTable, kindView, kindMaterializedView, kindForeignTable}

// dataObjectArg is the relation a data command reads.
var dataObjectArg = spec.Arg{Name: "object", Format: "schema.name", Required: true,
	Help: "The table, view, materialized view or foreign table: schema.name, or a name alone when one schema has it"}

func rowsOption(help string) spec.Option {
	return spec.Option{Name: optRows, Type: spec.TypeInt, Default: strconv.Itoa(defaultDataRows), Help: help}
}

func columnsOption(help string) spec.Option {
	return spec.Option{Name: optColumns, Type: spec.TypeString, Help: help}
}

func whereOption() spec.Option {
	return spec.Option{Name: optWhere, Type: spec.TypeString, Audit: spec.AuditHash,
		Help: "An SQL condition, without WHERE; it must leave the statement one SELECT"}
}

func orderByOption(help string) spec.Option {
	return spec.Option{Name: optOrderBy, Type: spec.TypeString, Help: help}
}

// DataCommands is the data group: its node and its commands.
func DataCommands(d Deps) []*spec.Command {
	return []*spec.Command{
		{
			Path:    []string{"data"},
			Summary: "Read a table's or view's rows, profile its columns, export and import them",
			Description: "data import loads a file into a table (class write). Every other command composes a SELECT over a table, view, materialized view or foreign table and runs " +
				"it as query run would, so cells are the grid's text, JSON types them, and --max-rows and --out-file " +
				"apply. --where and --order-by are SQL fragments spliced into that SELECT: the composed statement must " +
				"still be one read SELECT, or the call is BLOCKED (exit 7) before connecting — a ';', a second " +
				"statement, FOR UPDATE, nextval or a function that is not a built-in read cannot slip in. The role's " +
				"privileges remain the boundary: it needs SELECT on the object (or its columns), and row-level " +
				"security policies apply.",
			Class: spec.ClassRead,
		},
		{
			Path:    []string{"data", "top"},
			Summary: "Select the first rows of a table or view (Select Top N Rows)",
			Description: "SELECT … LIMIT --rows of the object, as Object Explorer's Select Top 1000 Rows, with every " +
				"column (*) unless --columns names some. --columns is a comma-separated list of column names, each " +
				"folded as PostgreSQL folds an identifier (unquoted lower-cased, \"Quoted\" kept) and checked " +
				"against the object's columns (exit 8 naming close matches), never spliced as written. Without " +
				"--order-by the order is whatever the server returns. A record — object, type, sql (the SELECT " +
				"sent) — then the rows; --max-rows still cuts what stdout shows, so --rows above it needs --max-rows " +
				"0 or --out-file.",
			Args: []spec.Arg{dataObjectArg},
			Options: append(ConnectOptions(),
				rowsOption("The rows to select: LIMIT n; 0 returns the columns alone"),
				columnsOption(`The columns to select, comma-separated, in that order: a,"Order Date"; default every column`),
				whereOption(),
				orderByOption("An SQL ORDER BY list, without ORDER BY: created_at DESC, id"),
				timeoutOption(),
			),
			Class: spec.ClassRead,
			Run:   d.dataTop,
			Examples: []string{
				"pgms data top -p dev sales.customer",
				"pgms data top -p dev sales.orders --rows 10 --order-by order_date -o json",
				"pgms data top -p dev sales.customer --columns customer_id,account_number --where territory_id=4",
			},
		},
		{
			Path:    []string{"data", "sample"},
			Summary: "Select random rows of a table or view",
			Description: "SELECT … ORDER BY random() LIMIT --rows of the object: a uniformly random sample, different " +
				"on every call. It is exact, not TABLESAMPLE's page sample, so it reads every row --where keeps (a " +
				"full scan of a large table) and sorts them; data top is the cheap look. --columns and --where are " +
				"data top's. A record — object, type, sql — then the rows.",
			Args: []spec.Arg{dataObjectArg},
			Options: append(ConnectOptions(),
				rowsOption("The rows to sample: LIMIT n; 0 returns the columns alone"),
				columnsOption(`The columns to select, comma-separated, in that order: a,"Order Date"; default every column`),
				whereOption(),
				timeoutOption(),
			),
			Class: spec.ClassRead,
			Run:   d.dataSample,
			Examples: []string{
				"pgms data sample -p dev sales.customer --rows 20",
				"pgms data sample -p dev sales.orders --where status=5 -o json",
			},
		},
		dataProfileCommand(d),
		{
			Path:    []string{"data", "count"},
			Summary: "Count a table's or view's rows, exactly or from the planner's estimate",
			Description: "SELECT count(*) of the object, with --where when given: exact, and it reads the table (or " +
				"the view's query). --approximate reads the planner's row estimate (pg_class.reltuples) instead, as " +
				"Object Explorer's row count does: no scan, and no --where; it is as of the last VACUUM, ANALYZE or " +
				"CREATE INDEX, NULL (with a warning) before the first, and a view or foreign table has none (exit " +
				"2). A record: object, type, rows, method (exact or approximate), and sql for an exact count.",
			Args: []spec.Arg{dataObjectArg},
			Options: append(ConnectOptions(),
				whereOption(),
				spec.Option{Name: optApproximate, Type: spec.TypeBool,
					Help: "Read the planner's row estimate: no scan, a table or materialized view only, no --where"},
				timeoutOption(),
			),
			Class: spec.ClassRead,
			Run:   d.dataCount,
			Examples: []string{
				"pgms data count -p dev sales.order_line",
				"pgms data count -p dev sales.order_line --approximate",
				"pgms data count -p dev sales.customer --where territory_id=4 -o json",
			},
		},
		dataExportCommand(d),
		dataImportCommand(d),
	}
}

// dataSource is a data command's resolved object on its open connection,
// and the query session its SELECTs run on once opened.
type dataSource struct {
	target *connect.Target
	conn   *db.ServerConn
	dbase  *pgmo.Database
	obj    *pgmo.SearchResult
	kind   string // one of dataKinds
	sess   Session
}

// name is the object as the composed SELECT names it: schema.name, each
// part quoted where it needs it.
func (s *dataSource) name() string { return pgsql.QualifiedName(s.obj.Schema, s.obj.Name) }

// fields is the record every data command starts with.
func (s *dataSource) fields() []output.Field {
	return []output.Field{{Key: "object", Value: s.name()}, {Key: "type", Value: s.kind}}
}

func (s *dataSource) close() {
	if s.sess != nil {
		s.sess.Close()
	}
	s.conn.Close()
}

// openDataSource connects, resolves inv's object argument in the
// connection's database (PostgreSQL has no USE) and checks it is one of
// dataKinds. Its sessions are read-only. The caller closes it.
func (d Deps) openDataSource(ctx context.Context, inv *spec.Invocation, res *output.Result) (*dataSource, error) {
	cfg, profile, _, err := d.profileCeiling(inv)
	if err != nil {
		return nil, err
	}
	t, sc, err := d.dial(ctx, inv, cfg, profile, true, res)
	if err != nil {
		return nil, err
	}
	s := &dataSource{target: t, conn: sc, dbase: sc.Server.DatabaseRef(sc.Server.CurrentDatabase())}
	if err := s.resolve(ctx, inv.Args[0]); err != nil {
		sc.Close()
		return nil, err
	}
	return s, nil
}

func (s *dataSource) resolve(ctx context.Context, arg string) error {
	n, err := parseObjectName(arg, s.dbase.Name)
	if err != nil {
		return err
	}
	if s.obj, err = resolveObjectOf(ctx, s.dbase, n, dataKinds, "table or view"); err == nil {
		s.kind = kindOf(s.obj.Type)
		return nil
	}
	if e, ok := errors.AsType[*output.Error](err); !ok || e.Code != output.CodeNotFound {
		return err
	}
	// Not a relation: say what it is, when it is one other object.
	other, oerr := resolveObject(ctx, s.dbase, n, "")
	if oerr != nil {
		return err
	}
	return usageError(fmt.Sprintf("%s is a %s, whose rows the data commands do not read", other.Identity,
		strings.ReplaceAll(kindOf(other.Type), "_", " ")),
		"Give a table, view, materialized view or foreign table.")
}

// columns is the object's columns, in attnum order.
func (s *dataSource) columns(ctx context.Context) ([]*pgmo.Column, error) {
	var cols []*pgmo.Column
	var err error
	switch s.kind {
	case kindTable:
		var t *pgmo.Table
		if t, err = s.dbase.TableByName(ctx, s.obj.Schema, s.obj.Name); err == nil {
			cols, err = t.Columns(ctx)
		}
	case kindView:
		var v *pgmo.View
		if v, err = s.dbase.ViewByName(ctx, s.obj.Schema, s.obj.Name); err == nil {
			cols, err = v.Columns(ctx)
		}
	case kindMaterializedView:
		var m *pgmo.MaterializedView
		if m, err = s.dbase.MaterializedViewByName(ctx, s.obj.Schema, s.obj.Name); err == nil {
			cols, err = m.Columns(ctx)
		}
	case kindForeignTable:
		var f *pgmo.ForeignTable
		if f, err = s.dbase.ForeignTableByName(ctx, s.obj.Schema, s.obj.Name); err == nil {
			cols, err = f.Columns(ctx)
		}
	}
	if err != nil {
		return nil, readError(err)
	}
	return cols, nil
}

// session is the query session the SELECTs run on, in the database the
// object was resolved in, opened on first use.
func (d Deps) session(ctx context.Context, s *dataSource) (Session, error) {
	if s.sess == nil {
		sess, err := d.OpenSession(ctx, s.conn, s.dbase.Name)
		if err != nil {
			return nil, connect.Classify(err, false, s.target)
		}
		s.sess = sess
	}
	return s.sess, nil
}

// fragments is a data command's --where and --order-by, checked.
type fragments struct {
	where, orderBy string
}

// readFragments reads --where and, for a command that has it, --order-by.
// Each must be something to splice: not blank, and closing every string,
// quoted name, dollar quote and block comment it opens — an open one would
// swallow the rest of the statement. A trailing -- comment is fine: a line
// break follows each fragment.
func readFragments(inv *spec.Invocation) (fragments, error) {
	var f fragments
	for _, o := range []struct {
		name string
		to   *string
	}{{optWhere, &f.where}, {optOrderBy, &f.orderBy}} {
		if !inv.Given[o.name] {
			continue
		}
		v := inv.Values[o.name].(string)
		if strings.TrimSpace(v) == "" {
			return f, usageError("--"+o.name+": empty", "")
		}
		if open := openToken(v); open != "" {
			return f, usageError(fmt.Sprintf("--%s: %s is not closed", o.name, open),
				"Close it inside the fragment: the fragment is spliced into a statement, and an open one would run into the rest.")
		}
		*o.to = v
	}
	return f, nil
}

// openToken names what s leaves open at its end — a string, a quoted name, a
// dollar quote, a block comment — or "". A line comment closes at the line
// break the fragment is followed by.
func openToken(s string) string {
	buf := []rune(s)
	st := sqltext.State{}
	for i := 0; i < len(buf); {
		var t sqltext.Token
		t, st = sqltext.Next(buf, i, len(buf), st)
		if t.Kind == sqltext.KindEnd {
			break
		}
		i = t.End
	}
	switch st.Mode {
	case sqltext.ModeString, sqltext.ModeEscapeString, sqltext.ModeBitString:
		return "a string literal"
	case sqltext.ModeQuotedIdent:
		return "a quoted name"
	case sqltext.ModeDollarString:
		return "a dollar quote"
	case sqltext.ModeBlockComment:
		return "a /* comment"
	}
	return ""
}

// compose is the clauses after FROM: WHERE (<where>\n) and ORDER BY
// <order-by>, each on its own line. A clause after them starts a new line,
// so a trailing -- comment ends there and cannot swallow what follows.
func (f fragments) compose() string {
	var b strings.Builder
	if f.where != "" {
		b.WriteString("\nWHERE (" + f.where + "\n)")
	}
	if f.orderBy != "" {
		b.WriteString("\nORDER BY " + f.orderBy)
	}
	return b.String()
}

// checkOneRead refuses stmt, a composed SELECT, unless it classifies as one
// read SELECT with no flag and no ';' outside a literal or comment: what a
// fragment spliced in can then add is a condition or an ordering, never
// another statement, a row lock or a call the classifier cannot see into.
// The answer is query run's refusal: BLOCKED, exit 7, with the record naming
// what was found.
func checkOneRead(stmt string) (*output.Result, error) {
	sc := safety.Classify(stmt)
	var why string
	switch {
	case hasSemicolon(stmt):
		why = "a ';' ends the SELECT early"
	case len(sc.Statements) != 1:
		why = fmt.Sprintf("it holds %d statements", len(sc.Statements))
	case sc.Class != spec.ClassRead || sc.Statements[0].Leader != "SELECT":
		why = "it is not a read"
		if r := sc.Statements[0].Reason; r != "" {
			why += ": " + r
		}
	case sc.Flags != 0:
		why = "it has " + strings.Join(sc.Flags.Names(), ", ")
	default:
		return nil, nil
	}
	descs := slicex.Map(sc.Statements, func(st safety.Statement) string { return st.Describe() })
	return &output.Result{Fields: []output.Field{
		{Key: "detectedClass", Value: string(sc.Class)},
		{Key: "statements", Value: strings.Join(descs, "; ")},
	}}, output.NewError(output.CodeBlocked,
		"--where and --order-by must leave the statement one SELECT: "+why,
		"Give a condition and an ORDER BY list alone; for anything more, use pgms query run.")
}

// hasSemicolon reports a ';' in s outside literals, quoted names and
// comments.
func hasSemicolon(s string) bool {
	buf := []rune(s)
	st := sqltext.State{}
	for i := 0; i < len(buf); {
		var t sqltext.Token
		t, st = sqltext.Next(buf, i, len(buf), st)
		if t.Kind == sqltext.KindEnd {
			return false
		}
		if t.Kind == sqltext.KindPunct && buf[t.Start] == ';' {
			return true
		}
		i = t.End
	}
	return false
}

// parseColumnList splits --columns into the column names it means, each
// folded as the server folds an identifier (pgsql.SplitIdentifiers): names
// or "quoted" names separated by commas. Anything else is a usage error;
// the names are matched against the object's columns, never spliced as
// written.
func parseColumnList(s string) ([]string, error) {
	names, err := pgsql.SplitIdentifiers(s, ',')
	if err != nil {
		return nil, usageError(fmt.Sprintf("--columns %q: %v", s, err),
			`List column names separated by commas; double-quote one holding a comma, a space or capitals: id,"Order Date".`)
	}
	return names, nil
}

// matchColumns maps each name to the object's column it names, exactly, in
// the order given (pgms matches names exactly: a typed name was folded
// first). A name twice is a usage error; one matching nothing is NOT_FOUND
// naming the columns whose names contain it, ASCII case ignored, or every
// column.
func matchColumns(names []string, cols []*pgmo.Column, object string) ([]*pgmo.Column, error) {
	out := make([]*pgmo.Column, 0, len(names))
	for _, n := range names {
		i := slices.IndexFunc(cols, func(c *pgmo.Column) bool { return c.Name == n })
		if i < 0 {
			return nil, columnNotFound(n, cols, object)
		}
		if slices.Contains(out, cols[i]) {
			return nil, usageError(fmt.Sprintf("--columns: %s is named twice", pgsql.QuoteIdent(n)), "")
		}
		out = append(out, cols[i])
	}
	return out, nil
}

func columnNotFound(name string, cols []*pgmo.Column, object string) *output.Error {
	var similar, all []string
	want := sqltext.LowerASCII(name)
	for _, c := range cols {
		all = append(all, pgsql.QuoteIdent(c.Name))
		if strings.Contains(sqltext.LowerASCII(c.Name), want) && len(similar) < maxSuggestions {
			similar = append(similar, pgsql.QuoteIdent(c.Name))
		}
	}
	hint := object + "'s columns: " + strings.Join(all, ", ") + "."
	if len(similar) > 0 {
		hint = "Did you mean " + strings.Join(similar, ", ") + "? Unquoted names fold to lower case."
	}
	return output.NewError(output.CodeNotFound, fmt.Sprintf("--columns: %s has no column %s", object, pgsql.QuoteIdent(name)), hint)
}

// selectList is the SELECT list: every column (*), or the columns named,
// each quoted where it needs it.
func selectList(cols []*pgmo.Column) string {
	if len(cols) == 0 {
		return "*"
	}
	q := slicex.Map(cols, func(c *pgmo.Column) string { return pgsql.QuoteIdent(c.Name) })
	return strings.Join(q, ", ")
}

// topStatement is data top's SELECT: the TUI's Select Top 1000 Rows
// (SELECT *\nFROM schema.name\nLIMIT 1000), with --rows, --columns and the
// fragments.
func topStatement(rows int, cols []*pgmo.Column, object string, f fragments) string {
	return "SELECT " + selectList(cols) + "\nFROM " + object + f.compose() + "\nLIMIT " + strconv.Itoa(rows)
}

// sampleStatement is data sample's SELECT: data top's ordered by random(),
// so LIMIT keeps a uniformly random n of the rows --where keeps.
func sampleStatement(rows int, cols []*pgmo.Column, object string, f fragments) string {
	f.orderBy = "random()"
	return topStatement(rows, cols, object, f)
}

// countStatement is data count's exact SELECT.
func countStatement(object string, f fragments) string {
	return "SELECT count(*) AS rows\nFROM " + object + f.compose()
}

// placeholderObject stands in for the object in the check that runs before
// connecting: one quoted identifier classifies as the resolved schema.name
// will.
const placeholderObject = `"object"`

func (d Deps) dataTop(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	return d.dataRows(ctx, inv, topStatement)
}

func (d Deps) dataSample(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	return d.dataRows(ctx, inv, sampleStatement)
}

// dataRows is data top and data sample: --rows read and checked, then
// selectRows.
func (d Deps) dataRows(ctx context.Context, inv *spec.Invocation,
	compose func(rows int, cols []*pgmo.Column, object string, f fragments) string) (*output.Result, error) {
	rows := inv.Values[optRows].(int)
	if rows < 0 {
		return nil, usageError(fmt.Sprintf("--rows: %d is negative", rows), "Give the rows to select, or 0 for the columns alone.")
	}
	return d.selectRows(ctx, inv, func(cols []*pgmo.Column, object string, f fragments) string {
		return compose(rows, cols, object, f)
	})
}

// selectRows is data top, sample and export's object form: --columns and the
// fragments read and checked, the object resolved, and compose's SELECT
// streamed to the command's sink.
func (d Deps) selectRows(ctx context.Context, inv *spec.Invocation,
	compose func(cols []*pgmo.Column, object string, f fragments) string) (*output.Result, error) {
	names, err := readColumnNames(inv)
	if err != nil {
		return nil, err
	}
	frag, err := readFragments(inv)
	if err != nil {
		return nil, err
	}
	timeout, err := readTimeout(inv)
	if err != nil {
		return nil, err
	}
	// Checked before connecting: a refused fragment never reaches the server.
	if res, err := checkOneRead(compose(nil, placeholderObject, frag)); err != nil {
		return res, err
	}

	res := &output.Result{}
	s, err := d.openDataSource(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer s.close()
	var cols []*pgmo.Column
	if names != nil {
		all, err := s.columns(ctx)
		if err != nil {
			return res, err
		}
		if cols, err = matchColumns(names, all, s.name()); err != nil {
			return res, err
		}
	}
	stmt := compose(cols, s.name(), frag)
	if r, err := checkOneRead(stmt); err != nil {
		return r, err
	}
	res.Fields = append(s.fields(), output.Field{Key: "sql", Value: stmt, Verbatim: true})
	err = d.runDataSelect(ctx, s, res, timeout, func(ctx context.Context, sess Session) *query.Result {
		return sess.ExecuteToSink(ctx, stmt, &rowSink{Sink: inv.Sink})
	})
	return res, err
}

// readColumnNames is --columns parsed, nil when it is not given.
func readColumnNames(inv *spec.Invocation) ([]string, error) {
	if !inv.Given[optColumns] {
		return nil, nil
	}
	return parseColumnList(inv.Values[optColumns].(string))
}

// runDataSelect runs a data command's SELECTs through exec on the session
// under --timeout, collecting their messages and errors into res.
func (d Deps) runDataSelect(ctx context.Context, s *dataSource, res *output.Result, timeout time.Duration,
	exec func(ctx context.Context, sess Session) *query.Result) error {
	sess, err := d.session(ctx, s)
	if err != nil {
		return err
	}
	rctx, cancel := withTimeout(ctx, timeout)
	defer cancel()
	qr := exec(rctx, sess)
	collect(res, qr, rctx.Err() != nil)
	for _, e := range res.Errors {
		if e.Code == output.CodePermissionDenied {
			// collect's hint is query run's, about a script.
			e.Hint = "Reading " + s.name() + " needs SELECT on it (or on the columns read) and USAGE on its schema."
		}
	}
	hintReadOnly(res, "The data commands' sessions are read-only, and reading "+s.name()+" tried to write: a function behind "+
		"a view, a policy, an operator or a cast does. If that is intended, run the SELECT with pgms query run --allow write.")
	if ctx.Err() == nil && errors.Is(rctx.Err(), context.DeadlineExceeded) {
		res.Errors = append([]*output.Error{timeoutError(timeout)}, res.Errors...)
	}
	return nil
}

// dropSelectTags drops qr's SELECT command tags: the answer is a record
// field or a set the command reshapes, so "SELECT 1" describes nothing it
// shows.
func dropSelectTags(qr *query.Result) {
	qr.Messages = slices.DeleteFunc(qr.Messages, func(m query.Message) bool {
		return strings.HasPrefix(m.Tag, "SELECT ")
	})
}

func (d Deps) dataCount(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	frag, err := readFragments(inv)
	if err != nil {
		return nil, err
	}
	approximate := inv.Values[optApproximate].(bool)
	if approximate && frag.where != "" {
		return nil, usageError("--approximate and --where both given",
			"The estimate counts every row; drop --approximate to count the rows --where keeps.")
	}
	timeout, err := readTimeout(inv)
	if err != nil {
		return nil, err
	}
	if res, err := checkOneRead(countStatement(placeholderObject, frag)); err != nil {
		return res, err
	}

	res := &output.Result{}
	s, err := d.openDataSource(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer s.close()
	res.Fields = s.fields()

	if approximate {
		return res, s.estimate(ctx, res)
	}

	stmt := countStatement(s.name(), frag)
	if r, err := checkOneRead(stmt); err != nil {
		return r, err
	}
	var qr *query.Result
	err = d.runDataSelect(ctx, s, res, timeout, func(ctx context.Context, sess Session) *query.Result {
		qr = sess.Execute(ctx, stmt)
		dropSelectTags(qr)
		return qr
	})
	if err != nil {
		return res, err
	}
	rows := output.Field{Key: "rows", Null: true}
	if qr != nil && len(res.Errors) == 0 && len(qr.Sets) == 1 && qr.Sets[0].Len() == 1 && len(qr.Sets[0].Rows[0]) == 1 {
		rows.Value, rows.Null = qr.Sets[0].Rows[0][0], false
	}
	res.Fields = append(res.Fields, rows,
		output.Field{Key: "method", Value: "exact"},
		output.Field{Key: "sql", Value: stmt, Verbatim: true})
	return res, nil
}

// estimate is data count --approximate: the planner's reltuples, which a
// table and a materialized view have. A view has no rows of its own and a
// foreign table's estimate is whatever its last ANALYZE fetched, which
// pgmo does not read.
func (s *dataSource) estimate(ctx context.Context, res *output.Result) error {
	var n int64
	switch s.kind {
	case kindTable:
		t, err := s.dbase.TableByName(ctx, s.obj.Schema, s.obj.Name)
		if err != nil {
			return readError(err)
		}
		n = t.RowEstimate
	case kindMaterializedView:
		m, err := s.dbase.MaterializedViewByName(ctx, s.obj.Schema, s.obj.Name)
		if err != nil {
			return readError(err)
		}
		n = m.RowEstimate
	default:
		return usageError(fmt.Sprintf("%s is a %s: it has no row estimate to count from", s.name(),
			strings.ReplaceAll(s.kind, "_", " ")), "Drop --approximate: an exact count runs its query.")
	}
	rows := output.Field{Key: "rows", Value: strconv.FormatInt(n, 10)}
	if n < 0 {
		rows = output.Field{Key: "rows", Null: true}
		res.Warnings = append(res.Warnings, s.name()+" has no row estimate yet: no VACUUM, ANALYZE or CREATE INDEX "+
			"has run on it (a partitioned table's only after ANALYZE of the table itself). Run ANALYZE, or drop --approximate.")
	}
	res.Fields = append(res.Fields, rows, output.Field{Key: "method", Value: "approximate"})
	return nil
}
