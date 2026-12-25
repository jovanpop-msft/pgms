package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/pgms/internal/tui/sqledit"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/theme"
)

// new_routine_dialog.go is New Function and New Procedure (P8.7c, a
// database's Functions or Procedures folder, or a schema group in one):
// General (name, schema, language, a function's result), Arguments,
// Definition (the body), a function's Options, Parameters (SET while it
// runs) — one CREATE — then Privileges and Comment. The body is written
// dollar-quoted as typed (pgsql.QuoteDollar). The language needs USAGE on it
// (gate.LanguageUsageRights), which an untrusted one grants only a
// superuser: read from its ACL, refused at OK.

// nroutinePrefetch is everything New Function and New Procedure read.
type nroutinePrefetch struct {
	inSchemaPrefetch
	// languages are the database's, by name; an untrusted one is listed, and
	// refused to a role without USAGE on it.
	languages []*pgmo.Language
}

func fetchNewRoutinePrefetch(ctx context.Context, sc *db.ServerConn, at fetchScope) (*nroutinePrefetch, error) {
	base, err := fetchInSchema(ctx, sc, at.database)
	if err != nil {
		return nil, err
	}
	langs, err := sc.Server.DatabaseRef(at.database).Languages(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return nil, err
	}
	return &nroutinePrefetch{inSchemaPrefetch: base, languages: langs}, nil
}

// languageRow is the Language picker, at plpgsql when there, else sql.
func languageRow(langs []*pgmo.Language) *propsheet.SelectRow {
	names := slicex.Map(langs, func(l *pgmo.Language) string { return l.Name })
	return propsheet.Select("Language", names, slicex.IndexOr(names, "plpgsql", slicex.IndexOr(names, "sql", 0)))
}

// languageRefusal is why the connected role may not write a routine in
// language name, "" when it may (or the probe does not know).
func languageRefusal(sc *db.ServerConn, langs []*pgmo.Language, name string) string {
	i := slices.IndexFunc(langs, func(l *pgmo.Language) bool { return l.Name == name })
	if i < 0 {
		return "pick the routine's language"
	}
	f := gate.FactsOf(sc)
	// Asked first: an untrusted language's ACL may name its owner alone, a
	// role the probe may not know (and so counts as held).
	if !langs[i].Trusted && !gate.RightsAllow(f, gate.Target{}, gate.Superuser) {
		return fmt.Sprintf("language %s is untrusted: only a superuser writes routines in it", pgsql.QuoteIdent(name))
	}
	t := gate.Target{Owner: langs[i].Owner, Grants: langs[i].Privileges}
	if gate.RightsAllow(f, t, gate.LanguageUsageRights()...) {
		return ""
	}
	return fmt.Sprintf("writing a routine in language %s requires %s", pgsql.QuoteIdent(name),
		strings.TrimPrefix(gate.RequiresText(f, t, gate.LanguageUsageRights()...), "Requires "))
}

// nargItem is one argument of the Arguments page.
type nargItem struct {
	name, dataType, def string
	mode                pgmo.ArgumentMode
}

// argumentModes are the Mode picker's values: a procedure's leave out
// TABLE, a function's RETURNS TABLE column.
func argumentModes(function bool) []pgmo.ArgumentMode {
	modes := []pgmo.ArgumentMode{pgmo.ArgumentIn, pgmo.ArgumentOut, pgmo.ArgumentInOut, pgmo.ArgumentVariadic}
	if function {
		modes = append(modes, pgmo.ArgumentTable)
	}
	return modes
}

// argumentsPage builds the Arguments page.
func argumentsPage(function bool) (*itemList[nargItem], *propsheet.Form) {
	var l *itemList[nargItem]
	modes := argumentModes(function)
	labels := slicex.Map(modes, func(m pgmo.ArgumentMode) string { return m.String() })
	mode := propsheet.Select("Mode", labels, 0)
	dataType := propsheet.Text("Data type", "", 30)
	def := propsheet.Text("Default", "", 40)
	note := "Arguments in order. Type the data type as SQL writes it (integer, text[], app.mood). " +
		"A default is an input's alone, and every input after one needs one too. VARIADIC is the last input, an array."
	if function {
		note += " TABLE makes a column of RETURNS TABLE (…): leave the result type blank then."
	}
	l, f := newItemList(itemListSpec[nargItem]{
		noun:    "argument",
		headers: []string{"Argument", "Mode", "Data type", "Default"},
		cells: func(a *nargItem) []string {
			return []string{a.name, a.mode.String(), a.dataType, a.def}
		},
		newItem: func(name string) (*nargItem, error) {
			name = pgsql.FoldIdent(name)
			if err := uniqueItemName("argument", name, l.items, func(a *nargItem) string { return a.name }); err != nil {
				return nil, err
			}
			return &nargItem{name: name, mode: pgmo.ArgumentIn}, nil
		},
		detail: []propsheet.Row{mode, dataType, def},
		show: func(a *nargItem) {
			mode.SetSelected(slices.Index(modes, a.mode))
			dataType.SetValue(a.dataType)
			def.SetValue(a.def)
		},
		commit: func(a *nargItem) {
			a.mode = modes[max(mode.Selected(), 0)]
			a.dataType, a.def = dataType.Value(), def.Value()
		},
		blank: func() {
			dataType.SetValue("")
			def.SetValue("")
		},
		heading:       "Arguments",
		detailHeading: "Selected argument",
		ordered:       true,
		note:          note,
	})
	return l, f
}

// routineArguments are the page's arguments as CREATE takes them and the
// input types the routine's signature is made of, or why one cannot be
// written.
func routineArguments(items []*nargItem) ([]pgmo.RoutineArgumentSpec, []string, error) {
	var args []pgmo.RoutineArgumentSpec
	var inputs []string
	for _, a := range items {
		spec := pgmo.RoutineArgumentSpec{Mode: a.mode, Name: a.name, Type: strings.TrimSpace(a.dataType), Default: strings.TrimSpace(a.def)}
		switch {
		case spec.Type == "":
			return nil, nil, fmt.Errorf("argument %s has no data type", a.name)
		case spec.Default != "" && !a.mode.IsInput():
			return nil, nil, fmt.Errorf("argument %s: an %s argument takes no default", a.name, a.mode)
		}
		if a.mode.IsInput() {
			inputs = append(inputs, spec.Type)
		}
		args = append(args, spec)
	}
	return args, inputs, nil
}

// completeBody gives the body's editor IntelliSense: args are the Arguments
// page's, returns a function's result type as typed, nil for a procedure.
func (d *dbFolderDialog[P]) completeBody(r nroutineRows, args *itemList[nargItem], returns func() string) {
	d.completeIn(r.body, r.language.Value).routine = func() sqlparse.PLRoutine { return bodyRoutine(args, returns) }
}

func bodyRoutine(args *itemList[nargItem], returns func() string) sqlparse.PLRoutine {
	args.list.Commit() // the selected argument's rows may hold an edit
	var routine sqlparse.PLRoutine
	for _, a := range args.items {
		routine.AddParameter(a.name, a.dataType)
	}
	if returns != nil {
		routine.SetReturns(returns())
	}
	return routine
}

// bodyNote is the Definition page's note.
const bodyNote = "The routine's body, as the language takes it: BEGIN … END; for plpgsql, the statements for sql. " +
	"It is written dollar-quoted, so type no quoting around it."

// nroutineRows are the rows both dialogs share.
type nroutineRows struct {
	inSchemaRows
	language *propsheet.SelectRow
	body     *propsheet.EditorRow
	definer  *propsheet.CheckRow
}

// newRoutineRows are the shared rows over pf, starting at schema.
func newRoutineRows(pf *nroutinePrefetch, schema string) nroutineRows {
	r := nroutineRows{inSchemaRows: newInSchemaRows(pf.schemas, schema), language: languageRow(pf.languages),
		body: queryEditorRow("Body"), definer: propsheet.Check("Security definer", false)}
	r.body.Editor().SetHighlighter(sqledit.BodyHighlighter(theme.Active(), r.language.Value))
	pairs := func(string) { r.body.Editor().SetPairFinder(sqledit.BodyPairAt(r.language.Value)) }
	pairs("")
	r.language.SetOnChange(pairs) // the editor keeps the last language's answer
	return r
}

// checkRoutine is preflight's part common to both: the name and schema (no
// taken check: overloads share a name; the server refuses the same input
// types), the language, the body.
func (r nroutineRows) checkRoutine(sc *db.ServerConn, what string, pf *nroutinePrefetch) (schema, name, body string, err error) {
	if schema, name, err = r.check(sc, what, pf.schemas, nil); err != nil {
		return "", "", "", err
	}
	if why := languageRefusal(sc, pf.languages, r.language.Value()); why != "" {
		return "", "", "", errors.New(why)
	}
	body = r.body.Value()
	if strings.TrimSpace(body) == "" {
		return "", "", "", onPage(2, errors.New("the body is empty: type it on the Definition page"))
	}
	return schema, name, body, nil
}

// routineSettingsNoteNew is the Parameters page's note.
const routineSettingsNoteNew = "SET clauses: parameters set while the routine runs, put back when it returns. " +
	"A list parameter (search_path) takes its elements comma-separated, as SHOW prints them. " +
	"A SECURITY DEFINER routine should set search_path to trusted schemas."

// NewFunctionDialog is the New Function dialog.
type NewFunctionDialog struct {
	dbFolderDialog[nroutinePrefetch]
}

// NewNewFunctionDialog creates the dialog and wires its callbacks.
func NewNewFunctionDialog(app *App) *NewFunctionDialog {
	d := &NewFunctionDialog{}
	d.initInFolder(app, newObjectConfig[nroutinePrefetch]{
		title: "New Function",
		noun:  "Function",
		pages: []string{"General", "Arguments", "Definition", "Options", "Parameters", "Privileges", "Comment"},
		fetch: fetchNewRoutinePrefetch,
		build: d.build,
	})
	return d
}

// estimate reads a COST or ROWS row: nil when blank (the server's).
func estimate(row *propsheet.TextRow) (*float64, error) {
	if strings.TrimSpace(row.Value()) == "" {
		return nil, nil
	}
	if err := row.Validate(); err != nil {
		return nil, err
	}
	n, _ := strconv.ParseFloat(strings.TrimSpace(row.Value()), 64)
	return &n, nil
}

func (d *NewFunctionDialog) build(pf *nroutinePrefetch) {
	sc, dbName := d.sc, d.dbName
	r := newRoutineRows(pf, d.schema)
	returns := propsheet.Text("Returns", "", 30)
	setof := propsheet.Check("Returns a set (SETOF)", false)
	d.forms[0] = propsheet.NewForm(
		propsheet.Section("Function"),
		r.name,
		r.schema,
		propsheet.Static("Database", dbName),
		r.language,
		propsheet.Note(newNameNote),
		propsheet.Section("Result"),
		returns,
		setof,
		propsheet.Note("The result type as SQL writes it (integer, void, trigger, event_trigger). Blank with TABLE arguments "+
			"is RETURNS TABLE (…); blank with OUT arguments lets the server work it out."),
	)
	args, argForm := argumentsPage(true)
	d.completeBody(r, args, returns.Value)
	d.forms[1] = argForm
	d.forms[2] = propsheet.NewForm(r.body, propsheet.Note(bodyNote))
	volatility := propsheet.Select("Volatility", []string{"(default: VOLATILE)", "VOLATILE", "STABLE", "IMMUTABLE"}, 0)
	parallel := propsheet.Select("Parallel", []string{"(default: UNSAFE)", "UNSAFE", "RESTRICTED", "SAFE"}, 0)
	strict := propsheet.Check("Strict", false)
	leak := leakproofRow(false, gate.FactsOf(sc))
	cost := propsheet.Text("Cost", "", 12)
	positiveNumber(cost)
	rows := propsheet.Text("Rows", "", 12)
	positiveNumber(rows)
	d.forms[3] = propsheet.NewForm(
		propsheet.Section("Behaviour"),
		volatility,
		strict,
		parallel,
		propsheet.Section("Security"),
		r.definer,
		leak,
		propsheet.Section("Planner estimates"),
		cost,
		rows,
		propsheet.Note("Strict returns NULL for a NULL argument without calling the function. Leakproof is a superuser's to declare. "+
			"Blank estimates are the server's: COST 100 (1 for C and internal), ROWS 1000 for a set."),
	)
	var settings func() []pgmo.ParameterSetting
	d.forms[4], settings = newParametersForm("Settings while it runs", routineSettingsNoteNew)

	var req pgmo.CreateFunctionRequest
	var inputs []string
	d.objectName = r.qualified
	d.preflight = func() error {
		schema, name, body, err := r.checkRoutine(sc, "function", pf)
		if err != nil {
			return err
		}
		req = pgmo.CreateFunctionRequest{Schema: schema, Name: name, Language: r.language.Value(), Body: body,
			Returns: strings.TrimSpace(returns.Value()), ReturnsSet: setof.Checked(),
			Volatility: []pgmo.Volatility{"", pgmo.VolatilityVolatile, pgmo.VolatilityStable, pgmo.VolatilityImmutable}[max(volatility.Selected(), 0)],
			Parallel:   []pgmo.ParallelSafety{"", pgmo.ParallelUnsafe, pgmo.ParallelRestricted, pgmo.ParallelSafe}[max(parallel.Selected(), 0)],
			Strict:     strict.Checked(), SecurityDefiner: r.definer.Checked(), Leakproof: leak.Checked(),
			Settings: settings()}
		if req.Arguments, inputs, err = routineArguments(args.items); err != nil {
			return onPage(1, err)
		}
		table := slices.ContainsFunc(req.Arguments, func(a pgmo.RoutineArgumentSpec) bool { return a.Mode == pgmo.ArgumentTable })
		out := slices.ContainsFunc(req.Arguments, func(a pgmo.RoutineArgumentSpec) bool {
			return a.Mode == pgmo.ArgumentOut || a.Mode == pgmo.ArgumentInOut
		})
		switch {
		case table && (req.Returns != "" || req.ReturnsSet):
			return errors.New("TABLE arguments make the result: leave Returns blank and Returns a set unticked")
		case !table && !out && req.Returns == "":
			return errors.New("type the result type in Returns (void for none)")
		case req.ReturnsSet && req.Returns == "":
			return errors.New("type the result type in Returns: a set needs one")
		}
		if req.Cost, err = estimate(cost); err != nil {
			return onPage(3, err)
		}
		if req.Rows, err = estimate(rows); err != nil {
			return onPage(3, err)
		}
		if req.Rows != nil && !req.ReturnsSet && !table {
			return onPage(3, errors.New("a rows estimate is a set-returning function's: tick Returns a set, or clear Rows"))
		}
		return nil
	}
	ref := func() *pgmo.Function { return sc.Server.DatabaseRef(dbName).FunctionRef(req.Schema, req.Name, inputs) }
	d.applyFns[0] = func(ctx context.Context) error {
		_, err := sc.Server.DatabaseRef(dbName).CreateFunction(ctx, req)
		return err
	}
	d.forms[5], d.applyFns[5] = newPrivilegesForm(pf.roles, pgmo.SecurableFunction,
		func(ctx context.Context, c pgmo.PrivilegeChange) error {
			return sc.Server.DatabaseRef(dbName).ApplyPrivileges(ctx, ref().Securable(), c)
		})
	d.forms[6], d.applyFns[6] = newCommentForm(func(ctx context.Context, text string) error {
		return ref().SetComment(ctx, text)
	})
}

// NewProcedureDialog is the New Procedure dialog.
type NewProcedureDialog struct {
	dbFolderDialog[nroutinePrefetch]
}

// NewNewProcedureDialog creates the dialog and wires its callbacks.
func NewNewProcedureDialog(app *App) *NewProcedureDialog {
	d := &NewProcedureDialog{}
	d.initInFolder(app, newObjectConfig[nroutinePrefetch]{
		title: "New Procedure",
		noun:  "Procedure",
		pages: []string{"General", "Arguments", "Definition", "Parameters", "Privileges", "Comment"},
		fetch: fetchNewRoutinePrefetch,
		build: d.build,
	})
	return d
}

func (d *NewProcedureDialog) build(pf *nroutinePrefetch) {
	sc, dbName := d.sc, d.dbName
	r := newRoutineRows(pf, d.schema)
	d.forms[0] = propsheet.NewForm(
		propsheet.Section("Procedure"),
		r.name,
		r.schema,
		propsheet.Static("Database", dbName),
		r.language,
		r.definer,
		propsheet.Note(newNameNote+" A security definer procedure runs with its owner's privileges, and cannot COMMIT."),
	)
	args, argForm := argumentsPage(false)
	d.completeBody(r, args, nil)
	d.forms[1] = argForm
	d.forms[2] = propsheet.NewForm(r.body, propsheet.Note(bodyNote))
	var settings func() []pgmo.ParameterSetting
	d.forms[3], settings = newParametersForm("Settings while it runs",
		routineSettingsNoteNew+" A procedure with a SET clause cannot COMMIT.")

	var req pgmo.CreateProcedureRequest
	d.objectName = r.qualified
	d.preflight = func() error {
		schema, name, body, err := r.checkRoutine(sc, "procedure", pf)
		if err != nil {
			return err
		}
		req = pgmo.CreateProcedureRequest{Schema: schema, Name: name, Language: r.language.Value(), Body: body,
			SecurityDefiner: r.definer.Checked(), Settings: settings()}
		req.Arguments, _, err = routineArguments(args.items)
		return onPage(1, err)
	}
	ref := func() *pgmo.Procedure {
		// With their modes, as an overload may take an OUT argument's type as an
		// input (pgmo's SignatureArguments).
		signature := slicex.Map(req.Arguments, func(a pgmo.RoutineArgumentSpec) string { return a.Mode.String() + " " + a.Type })
		return sc.Server.DatabaseRef(dbName).ProcedureRef(req.Schema, req.Name, signature)
	}
	d.applyFns[0] = func(ctx context.Context) error {
		_, err := sc.Server.DatabaseRef(dbName).CreateProcedure(ctx, req)
		return err
	}
	d.forms[4], d.applyFns[4] = newPrivilegesForm(pf.roles, pgmo.SecurableProcedure,
		func(ctx context.Context, c pgmo.PrivilegeChange) error {
			return sc.Server.DatabaseRef(dbName).ApplyPrivileges(ctx, ref().Securable(), c)
		})
	d.forms[5], d.applyFns[5] = newCommentForm(func(ctx context.Context, text string) error {
		return ref().SetComment(ctx, text)
	})
}

// showNewFunctionDialog is the Functions folder's (or a schema group's) New
// Function....
func (a *App) showNewFunctionDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newFunctionDialog().show(sc, node)
}

// showNewProcedureDialog is the Procedures folder's (or a schema group's)
// New Procedure....
func (a *App) showNewProcedureDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newProcedureDialog().show(sc, node)
}
