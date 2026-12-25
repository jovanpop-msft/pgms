package tui

import (
	"context"
	"errors"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/sqledit"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/theme"
)

// new_view_dialog.go is New View and New Materialized View (P8.7c, a
// database's Views or Materialized Views folder, or a schema group in one):
// General (name, schema, column names, and a view's check option and
// security options or a materialized view's WITH NO DATA), Definition (the
// query), a materialized view's Storage — one CREATE — then Privileges and
// Comment. The query is SQL as typed, written as given.

// queryEditorHeight is a Definition page's editor height, its label's line
// included.
const queryEditorHeight = 16

// queryEditorRow is a New dialog's editable SQL text: a view's query, a
// routine's body.
func queryEditorRow(label string) *propsheet.EditorRow {
	ed := editor.NewEditor(sqledit.Highlighter(theme.Active()))
	ed.SetIndentRule(sqledit.IndentRule(ed))
	sqledit.Configure(ed)
	ed.SetPairFinder(sqledit.PairAt)
	ed.SetGutterVisible(false)
	return propsheet.NewEditorRow(label, ed, queryEditorHeight)
}

// completeIn gives row's editor IntelliSense over the dialog's database
// (P9.3): the names a view's query or a routine's body reads. language names a
// body's language on each call, and is nil for a query.
func (d *dbFolderDialog[P]) completeIn(row *propsheet.EditorRow, language func() string) *sqlCompletion {
	sc, dbName := d.sc, d.dbName
	c := d.app.installCompletion(row.Editor(), func() (*db.ServerConn, string) { return sc, dbName })
	c.language = language
	return c
}

// queryText is a query row's text, trailing semicolons and white space
// dropped (the CREATE ends where the query does), or why it is refused.
func queryText(row *propsheet.EditorRow) (string, error) {
	q := strings.TrimRight(strings.TrimSpace(row.Value()), "; \t\r\n")
	if q == "" {
		return "", errors.New("the query is empty: type it on the Definition page")
	}
	return q, nil
}

// nviewPrefetch is everything New View and New Materialized View read.
type nviewPrefetch struct {
	inSchemaPrefetch
	// tablespaces are a materialized view's Storage picker's, nil for a view.
	tablespaces []string
}

func fetchNewViewPrefetch(ctx context.Context, sc *db.ServerConn, at fetchScope) (*nviewPrefetch, error) {
	base, err := fetchInSchema(ctx, sc, at.database)
	if err != nil {
		return nil, err
	}
	return &nviewPrefetch{inSchemaPrefetch: base}, nil
}

func fetchNewMatviewPrefetch(ctx context.Context, sc *db.ServerConn, at fetchScope) (*nviewPrefetch, error) {
	pf, err := fetchNewViewPrefetch(ctx, sc, at)
	if err != nil {
		return nil, err
	}
	if pf.tablespaces, err = tablespaceNames(ctx, sc); err != nil {
		return nil, err
	}
	return pf, nil
}

// NewViewDialog is the New View dialog.
type NewViewDialog struct {
	dbFolderDialog[nviewPrefetch]
}

// NewNewViewDialog creates the dialog and wires its callbacks.
func NewNewViewDialog(app *App) *NewViewDialog {
	d := &NewViewDialog{}
	d.initInFolder(app, newObjectConfig[nviewPrefetch]{
		title: "New View",
		noun:  "View",
		pages: []string{"General", "Definition", "Privileges", "Comment"},
		fetch: fetchNewViewPrefetch,
		build: d.build,
	})
	return d
}

// viewOption is a security option's tick as CREATE VIEW's WITH takes it:
// unticked is left out (the server's off).
func viewOption(row *propsheet.CheckRow) *bool {
	if row.Checked() {
		return new(true)
	}
	return nil
}

func (d *NewViewDialog) build(pf *nviewPrefetch) {
	sc, dbName := d.sc, d.dbName
	r := newInSchemaRows(pf.schemas, d.schema)
	columns := propsheet.Text("Column names", "", 40)
	check := propsheet.Select("Check option", checkOptionLabels(), 0)
	barrier := propsheet.Check("Security barrier", false)
	invoker := propsheet.Check("Security invoker", false)
	query := queryEditorRow("Query")
	d.completeIn(query, nil)
	d.forms[0] = propsheet.NewForm(
		propsheet.Section("View"),
		r.name,
		r.schema,
		propsheet.Static("Database", dbName),
		columns,
		propsheet.Note(newNameNote+" Column names, comma-separated, rename the query's columns; blank keeps them."),
		propsheet.Section("Options"),
		check,
		barrier,
		invoker,
		propsheet.Note("A check option makes an insert or update through the view produce a row it shows. "+
			"A security barrier keeps a caller's leaky function from seeing rows the view filters out; "+
			"a security invoker view checks the caller's privileges on what it reads, not its owner's."),
	)
	d.forms[1] = propsheet.NewForm(query,
		propsheet.Note("The view's SELECT (or VALUES). Names in it resolve through the search_path once, when the view is created."))

	var req pgmo.CreateViewRequest
	d.objectName = r.qualified
	d.preflight = func() error {
		schema, name, err := r.check(sc, "view", pf.schemas, pf.used.relationTaken)
		if err != nil {
			return err
		}
		cols, err := identifierList("Column names", columns.Value())
		if err != nil {
			return err
		}
		q, err := queryText(query)
		if err != nil {
			return onPage(1, err)
		}
		req = pgmo.CreateViewRequest{Schema: schema, Name: name, Query: q, Columns: cols,
			CheckOption:     checkOptions[max(check.Selected(), 0)],
			SecurityBarrier: viewOption(barrier), SecurityInvoker: viewOption(invoker)}
		return nil
	}
	ref := func() *pgmo.View { return sc.Server.DatabaseRef(dbName).ViewRef(req.Schema, req.Name) }
	d.applyFns[0] = func(ctx context.Context) error {
		_, err := sc.Server.DatabaseRef(dbName).CreateView(ctx, req)
		return err
	}
	d.forms[2], d.applyFns[2] = newRelationPrivilegesForm(sc, pf.roles,
		func(ctx context.Context, c pgmo.PrivilegeChange) error {
			return sc.Server.DatabaseRef(dbName).ApplyPrivileges(ctx, ref().Securable(), c)
		})
	d.forms[3], d.applyFns[3] = newCommentForm(func(ctx context.Context, text string) error {
		return ref().SetComment(ctx, text)
	})
}

// NewMatviewDialog is the New Materialized View dialog.
type NewMatviewDialog struct {
	dbFolderDialog[nviewPrefetch]
}

// NewNewMatviewDialog creates the dialog and wires its callbacks.
func NewNewMatviewDialog(app *App) *NewMatviewDialog {
	d := &NewMatviewDialog{}
	d.initInFolder(app, newObjectConfig[nviewPrefetch]{
		title: "New Materialized View",
		noun:  "Materialized view",
		pages: []string{"General", "Definition", "Storage", "Privileges", "Comment"},
		fetch: fetchNewMatviewPrefetch,
		build: d.build,
	})
	return d
}

func (d *NewMatviewDialog) build(pf *nviewPrefetch) {
	sc, dbName := d.sc, d.dbName
	r := newInSchemaRows(pf.schemas, d.schema)
	columns := propsheet.Text("Column names", "", 40)
	noData := propsheet.Check("With no data", false)
	query := queryEditorRow("Query")
	d.completeIn(query, nil)
	d.forms[0] = propsheet.NewForm(
		propsheet.Section("Materialized view"),
		r.name,
		r.schema,
		propsheet.Static("Database", dbName),
		columns,
		propsheet.Note(newNameNote+" Column names, comma-separated, rename the query's columns; blank keeps them."),
		propsheet.Section("Population"),
		noData,
		propsheet.Note("Unticked, the query runs now and fills it. With no data it is created empty and cannot be read until refreshed."),
	)
	d.forms[1] = propsheet.NewForm(query,
		propsheet.Note("The materialized view's query. Names in it resolve through the search_path once, when it is created."))
	ts := propsheet.Select("Tablespace", append([]string{"(database default)"}, pf.tablespaces...), 0)
	var options func() []pgmo.ParameterSetting
	d.forms[2], options = newParametersForm("Storage parameters",
		"WITH (…): fillfactor, autovacuum_enabled… as CREATE MATERIALIZED VIEW takes them.",
		propsheet.Section("Location"), ts)

	var req pgmo.CreateMaterializedViewRequest
	d.objectName = r.qualified
	d.preflight = func() error {
		schema, name, err := r.check(sc, "materialized view", pf.schemas, pf.used.relationTaken)
		if err != nil {
			return err
		}
		cols, err := identifierList("Column names", columns.Value())
		if err != nil {
			return err
		}
		q, err := queryText(query)
		if err != nil {
			return onPage(1, err)
		}
		req = pgmo.CreateMaterializedViewRequest{Schema: schema, Name: name, Query: q, Columns: cols,
			NoData: noData.Checked(), Options: options()}
		if ts.Selected() > 0 {
			req.Tablespace = ts.Value()
		}
		return nil
	}
	ref := func() *pgmo.MaterializedView {
		return sc.Server.DatabaseRef(dbName).MaterializedViewRef(req.Schema, req.Name)
	}
	d.applyFns[0] = func(ctx context.Context) error {
		_, err := sc.Server.DatabaseRef(dbName).CreateMaterializedView(ctx, req)
		return err
	}
	d.forms[3], d.applyFns[3] = newRelationPrivilegesForm(sc, pf.roles,
		func(ctx context.Context, c pgmo.PrivilegeChange) error {
			return sc.Server.DatabaseRef(dbName).ApplyPrivileges(ctx, ref().Securable(), c)
		})
	d.forms[4], d.applyFns[4] = newCommentForm(func(ctx context.Context, text string) error {
		return ref().SetComment(ctx, text)
	})
}

// showNewViewDialog is the Views folder's (or a schema group's) New
// View....
func (a *App) showNewViewDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newViewDialog().show(sc, node)
}

// showNewMatviewDialog is the Materialized Views folder's (or a schema
// group's) New Materialized View....
func (a *App) showNewMatviewDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newMatviewDialog().show(sc, node)
}
