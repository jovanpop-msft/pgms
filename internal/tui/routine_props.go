package tui

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/widgets"
)

// routine_props.go is Function Properties and Procedure Properties (P8.5c).
// A function's: General (owner, language, arguments, result), Options (ALTER
// FUNCTION's volatility, STRICT, SECURITY DEFINER, LEAKPROOF, PARALLEL, COST,
// ROWS), Parameters (its SET clauses, the shared Parameters page), Definition
// (pg_get_functiondef, read-only), Privileges (EXECUTE) and Comment. A
// procedure's: General (with SECURITY DEFINER), Parameters, Definition,
// Privileges and Comment. gossms's stored procedure sheet is a read-only
// summary; the body is Script As's to rewrite (P10), as the name, schema and
// arguments are the tree's (P8.7).
//
// A node names its routine by schema, name and argument types (nodeData.Args,
// ArgumentTypeNames joined): the pages read the overload whose types match,
// and write through a Ref built from the types read.

// routineKey names one routine: an overload is told by its argument types.
type routineKey struct {
	sc                   *db.ServerConn
	dbName, schema, name string
	// args is the argument types as nodeData.Args holds them.
	args string
}

// node is the key of the routine's node, of type t.
func (k routineKey) node(t NodeType) nodeKey {
	return nodeData{Type: t, DBName: k.dbName, Schema: k.schema, Name: k.name, Args: k.args}.key()
}

// filter narrows a listing to the routine's schema and name.
func (k routineKey) filter() pgmo.ObjectFilter {
	return pgmo.ObjectFilter{
		Schema: []pgmo.TextCriterion{{Op: pgmo.TextEquals, Value: pgsql.QuoteIdent(k.schema)}},
		Name:   []pgmo.TextCriterion{{Op: pgmo.TextEquals, Value: pgsql.QuoteIdent(k.name)}},
	}
}

// matches reports whether r is the overload k names.
func (k routineKey) matches(r *pgmo.RoutineIdentity) bool {
	return strings.Join(r.ArgumentTypeNames, ", ") == k.args
}

// signature is the routine as a header names it.
func (k routineKey) signature() string {
	return pgsql.QualifiedName(k.schema, k.name) + "(" + k.args + ")"
}

func (k routineKey) notFound() error {
	return fmt.Errorf("%s: %w", k.signature(), pgmo.ErrNotFound)
}

// pickOverload is the routine of all (one schema and name's overloads) k
// names, by its argument types.
func pickOverload[T any](k routineKey, all []T, id func(T) *pgmo.RoutineIdentity, err error) (T, error) {
	var zero T
	if err != nil {
		return zero, err
	}
	for _, r := range all {
		if k.matches(id(r)) {
			return r, nil
		}
	}
	return zero, k.notFound()
}

func findFunction(ctx context.Context, k routineKey) (*pgmo.Function, error) {
	fns, err := k.sc.Server.DatabaseRef(k.dbName).Functions(ctx, k.filter())
	return pickOverload(k, fns, func(f *pgmo.Function) *pgmo.RoutineIdentity { return &f.RoutineIdentity }, err)
}

func findProcedure(ctx context.Context, k routineKey) (*pgmo.Procedure, error) {
	prs, err := k.sc.Server.DatabaseRef(k.dbName).Procedures(ctx, k.filter())
	return pickOverload(k, prs, func(p *pgmo.Procedure) *pgmo.RoutineIdentity { return &p.RoutineIdentity }, err)
}

func findAggregate(ctx context.Context, k routineKey) (*pgmo.Aggregate, error) {
	all, err := k.sc.Server.DatabaseRef(k.dbName).Aggregates(ctx, k.filter())
	return pickOverload(k, all, func(a *pgmo.Aggregate) *pgmo.RoutineIdentity { return &a.RoutineIdentity }, err)
}

// functionRef is the write handle of f as read.
func functionRef(k routineKey, f *pgmo.Function) *pgmo.Function {
	return k.sc.Server.DatabaseRef(k.dbName).FunctionRef(f.Schema, f.Name, f.ArgumentTypeNames)
}

func procedureRef(k routineKey, p *pgmo.Procedure) *pgmo.Procedure {
	return k.sc.Server.DatabaseRef(k.dbName).ProcedureRef(p.Schema, p.Name, p.SignatureArguments())
}

func functionPropPages(k routineKey) []propPage {
	return []propPage{
		pageFunctionGeneral(k),
		pageFunctionOptions(k),
		pageFunctionParameters(k),
		pageFunctionDefinition(k),
		pageFunctionPrivileges(k),
		pageFunctionComment(k),
	}
}

func procedurePropPages(k routineKey) []propPage {
	return []propPage{
		pageProcedureGeneral(k),
		pageProcedureParameters(k),
		pageProcedureDefinition(k),
		pageProcedurePrivileges(k),
		pageProcedureComment(k),
	}
}

// routineArgumentsText is a routine's arguments for its General page.
func routineArgumentsText(r *pgmo.RoutineIdentity) string {
	if r.IdentityArguments == "" {
		return "(none)"
	}
	return r.IdentityArguments
}

// routineHeadRows are the rows a function's and a procedure's General page
// open with.
func routineHeadRows(section string, r *pgmo.RoutineIdentity, owner propsheet.Row, language string) []propsheet.Row {
	return []propsheet.Row{
		propsheet.Section(section),
		propsheet.Static("Name", r.Name),
		propsheet.Static("Schema", r.Schema),
		propsheet.Static("OID", strconv.FormatUint(uint64(r.OID), 10)),
		owner,
		propsheet.Static("Language", language),
		propsheet.Static("Arguments", routineArgumentsText(r)),
	}
}

func pageFunctionGeneral(k routineKey) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			f, err := findFunction(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			roles, err := k.sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			owner, picker := ownerRow(f.Owner, roles, !f.IsSystem)
			rows := routineHeadRows("Function", &f.RoutineIdentity, owner, f.Language)
			kind := "Function"
			if f.Kind == pgmo.RoutineWindow {
				kind = "Window function"
			}
			rows = append(rows,
				propsheet.Static("Kind", kind),
				propsheet.Static("Returns", f.Result),
			)
			if f.ObjectFile != "" {
				rows = append(rows, propsheet.Static("Object file", f.ObjectFile))
			}
			if f.SupportFunction.Name != "" {
				rows = append(rows, propsheet.Static("Support function", f.SupportFunction.QualifiedName()))
			}
			rows = append(rows, propsheet.Static("SQL-standard body", boolStr(f.SQLStandardBody)))
			rows = append(rows, extensionRows(f.Origin)...)
			if f.SecurityDefiner {
				rows = append(rows, propsheet.Note("A SECURITY DEFINER function runs with its owner's privileges: changing the owner changes what it may do."))
			}
			form := propsheet.NewForm(rows...)
			if picker == nil {
				return form, nil, nil
			}
			ref := functionRef(k, f)
			apply := func(ctx context.Context) error {
				to, ok := picker.ChangedTo()
				if !ok {
					return nil
				}
				return ref.SetOwner(ctx, to)
			}
			return ownerGated(k.sc, form, apply, f.Owner)
		},
	}
}

// volatilities and parallelSafeties are the Options page's pickers' values,
// in the order they show.
var (
	volatilities     = []pgmo.Volatility{pgmo.VolatilityVolatile, pgmo.VolatilityStable, pgmo.VolatilityImmutable}
	parallelSafeties = []pgmo.ParallelSafety{pgmo.ParallelUnsafe, pgmo.ParallelRestricted, pgmo.ParallelSafe}
)

// enumSelect is a picker over values (their String), on current; a value
// pgMS does not know is added at the end so the row never misreports it.
func enumSelect[T interface {
	comparable
	String() string
}](label string, values []T, current T) (*propsheet.SelectRow, []T) {
	vals := append([]T{}, values...)
	sel := -1
	for i, v := range vals {
		if v == current {
			sel = i
		}
	}
	if sel < 0 {
		vals = append(vals, current)
		sel = len(vals) - 1
	}
	labels := slicex.Map(vals, func(v T) string { return v.String() })
	return propsheet.Select(label, labels, sel), vals
}

// positiveNumber validates a COST or ROWS row: a positive number.
func positiveNumber(r *propsheet.TextRow) {
	// A decimal: the kind filters keys (the validator still judges the value)
	// and right-aligns the row as Int rows are.
	r.SetInputKind(widgets.InputDecimal)
	r.SetValidate(func(v string) error {
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || !(n > 0) || math.IsInf(n, 0) {
			return fmt.Errorf("%s must be a positive number", strings.ToLower(r.Label()))
		}
		return nil
	})
}

// formatEstimate is a COST or ROWS as the rows show it.
func formatEstimate(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

// functionOptionRows are the Options page's editable rows.
type functionOptionRows struct {
	volatility, parallel  *propsheet.SelectRow
	volatilities          []pgmo.Volatility
	parallels             []pgmo.ParallelSafety
	strict, definer, leak *propsheet.CheckRow
	cost, rows            *propsheet.TextRow // rows nil for a function returning no set
}

// functionChanges is the ALTER FUNCTION the rows ask for; a row left as
// loaded stays out of it. The rows' validators have run.
func functionChanges(r functionOptionRows) pgmo.FunctionChanges {
	var c pgmo.FunctionChanges
	if r.volatility.Dirty() {
		c.Volatility = r.volatilities[r.volatility.Selected()]
	}
	if r.parallel.Dirty() {
		c.Parallel = r.parallels[r.parallel.Selected()]
	}
	if r.strict.Dirty() {
		c.Strict = new(r.strict.Checked())
	}
	if r.definer.Dirty() {
		c.SecurityDefiner = new(r.definer.Checked())
	}
	if r.leak.Dirty() {
		c.Leakproof = new(r.leak.Checked())
	}
	num := func(row *propsheet.TextRow) *float64 {
		if row == nil || !row.Dirty() {
			return nil
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(row.Value()), 64)
		if err != nil {
			return nil
		}
		return &n
	}
	c.Cost = num(r.cost)
	c.Rows = num(r.rows)
	return c
}

// leakproofRow is the Leakproof row over the function's flag: read-only while
// it is clear and the gate withholds LEAKPROOF (a superuser's alone), since
// the owner may clear it but not set it.
func leakproofRow(leakproof bool, f gate.Facts) *propsheet.CheckRow {
	row := propsheet.Check("Leakproof", leakproof)
	if !leakproof && !gate.RightsAllow(f, gate.Target{}, gate.LeakproofRights()...) {
		row.SetReadOnly(true)
	}
	return row
}

func pageFunctionOptions(k routineKey) propPage {
	return propPage{
		title: "Options",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			f, err := findFunction(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			var r functionOptionRows
			r.volatility, r.volatilities = enumSelect("Volatility", volatilities, f.Volatility)
			r.parallel, r.parallels = enumSelect("Parallel", parallelSafeties, f.Parallel)
			r.strict = propsheet.Check("Strict", f.Strict)
			r.definer = propsheet.Check("Security definer", f.SecurityDefiner)
			r.leak = leakproofRow(f.Leakproof, gate.FactsOf(k.sc))
			r.cost = propsheet.Text("Cost", formatEstimate(f.Cost), 16)
			positiveNumber(r.cost)
			rows := []propsheet.Row{
				propsheet.Section("Behaviour"),
				r.volatility,
				propsheet.Note("IMMUTABLE: the same arguments always give the same result; STABLE: within one statement; VOLATILE: anything may change it."),
				r.strict,
				propsheet.Note("A strict function returns NULL for a NULL argument without being called."),
				r.parallel,
				propsheet.Section("Security"),
				r.definer,
				propsheet.Note("A SECURITY DEFINER function runs with its owner's privileges: give it a search_path setting (Parameters) of trusted schemas."),
				r.leak,
				propsheet.Note("Only a superuser declares a function LEAKPROOF: it reveals nothing about its arguments but its result."),
				propsheet.Section("Planner estimates"),
				r.cost,
			}
			if f.ReturnsSet {
				r.rows = propsheet.Text("Rows", formatEstimate(f.Rows), 16)
				positiveNumber(r.rows)
				rows = append(rows, r.rows)
			}
			rows = append(rows, propsheet.Note("Cost is in cpu_operator_cost units, per row for a set-returning function; Rows is the rows it is expected to return."))
			ref := functionRef(k, f)
			apply := func(ctx context.Context) error { return ref.Alter(ctx, functionChanges(r)) }
			return ownerGated(k.sc, propsheet.NewForm(rows...), apply, f.Owner)
		},
	}
}

// routineSettingsNote is a routine's Parameters page's note.
const routineSettingsNote = "ALTER … SET: parameters set while the routine runs, put back when it returns. A list parameter " +
	"(search_path) takes its elements comma-separated, as SHOW prints them."

// routineParametersForm is a function's or procedure's Parameters page.
func routineParametersForm(settings []pgmo.ParameterSetting,
	set func(ctx context.Context, name string, values ...string) error,
	reset func(ctx context.Context, name string) error) (*propsheet.Form, propApply) {
	return parametersForm(paramsSpec{
		settings: map[string][]pgmo.ParameterSetting{"": settings},
		heading:  "Settings while it runs",
		set: func(ctx context.Context, _, name string, values ...string) error {
			return set(ctx, name, values...)
		},
		reset: func(ctx context.Context, _, name string) error { return reset(ctx, name) },
		note:  routineSettingsNote,
	})
}

func pageFunctionParameters(k routineKey) propPage {
	return propPage{
		title: "Parameters",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			f, err := findFunction(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			ref := functionRef(k, f)
			form, apply := routineParametersForm(f.Settings, ref.SetParameter, ref.ResetParameter)
			return ownerGated(k.sc, form, apply, f.Owner)
		},
	}
}

// routineDefinitionForm is a routine's Definition page over its body.
func routineDefinitionForm(body pgmo.RoutineBody) *propsheet.Form {
	return propsheet.NewForm(
		definitionRow("Definition", strings.TrimRight(body.Definition, "\n"), definitionEditorHeight+8),
		propsheet.Note("pg_get_functiondef's CREATE OR REPLACE, read-only here: Script As is where the body is rewritten."),
	)
}

func pageFunctionDefinition(k routineKey) propPage {
	return propPage{
		title: "Definition",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			f, err := findFunction(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			body, err := f.Body(ctx)
			if err != nil {
				return nil, nil, err
			}
			return routineDefinitionForm(body), nil, nil
		},
	}
}

// routinePrivilegesPage is a routine's Privileges page (EXECUTE).
func routinePrivilegesPage(k routineKey, kind pgmo.SecurableKind,
	read func(ctx context.Context) (owner string, grants []pgmo.PrivilegeGrant, aclDefault bool, sec pgmo.Securable, err error)) propPage {
	return propPage{
		title: "Privileges",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			owner, grants, aclDefault, sec, err := read(ctx)
			if err != nil {
				return nil, nil, err
			}
			roles, err := k.sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			d := k.sc.Server.DatabaseRef(k.dbName)
			f, apply := buildPrivilegesForm(roles, kind.Privileges(), grants, aclDefault,
				func(ctx context.Context, c pgmo.PrivilegeChange) error { return d.ApplyPrivileges(ctx, sec, c) })
			return privilegesGated(k.sc, f, apply, owner, grants)
		},
	}
}

func pageFunctionPrivileges(k routineKey) propPage {
	return routinePrivilegesPage(k, pgmo.SecurableFunction, func(ctx context.Context) (string, []pgmo.PrivilegeGrant, bool, pgmo.Securable, error) {
		f, err := findFunction(ctx, k)
		if err != nil {
			return "", nil, false, pgmo.Securable{}, err
		}
		return f.Owner, f.Privileges, f.PrivilegesDefault, functionRef(k, f).Securable(), nil
	})
}

func pageFunctionComment(k routineKey) propPage {
	return propPage{
		title: "Comment",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			f, err := findFunction(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			form, apply := commentForm(f.Comment, functionRef(k, f).SetComment)
			return ownerGated(k.sc, form, apply, f.Owner)
		},
	}
}

// ------------------------------------------------------------
// Procedures
// ------------------------------------------------------------

func pageProcedureGeneral(k routineKey) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			p, err := findProcedure(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			roles, err := k.sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			owner, picker := ownerRow(p.Owner, roles, !p.IsSystem)
			definer := propsheet.Check("Security definer", p.SecurityDefiner)
			rows := routineHeadRows("Procedure", &p.RoutineIdentity, owner, p.Language)
			if p.ObjectFile != "" {
				rows = append(rows, propsheet.Static("Object file", p.ObjectFile))
			}
			rows = append(rows, propsheet.Static("SQL-standard body", boolStr(p.SQLStandardBody)))
			rows = append(rows, extensionRows(p.Origin)...)
			rows = append(rows,
				propsheet.Section("Security"),
				definer,
				propsheet.Note("A SECURITY DEFINER procedure runs with its owner's privileges, and may not COMMIT or ROLLBACK."),
			)
			ref := procedureRef(k, p)
			apply := func(ctx context.Context) error {
				if picker != nil {
					if to, ok := picker.ChangedTo(); ok {
						if err := ref.SetOwner(ctx, to); err != nil {
							return err
						}
					}
				}
				if definer.Dirty() {
					return ref.Alter(ctx, pgmo.ProcedureChanges{SecurityDefiner: new(definer.Checked())})
				}
				return nil
			}
			return ownerGated(k.sc, propsheet.NewForm(rows...), apply, p.Owner)
		},
	}
}

func pageProcedureParameters(k routineKey) propPage {
	return propPage{
		title: "Parameters",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			p, err := findProcedure(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			ref := procedureRef(k, p)
			form, apply := routineParametersForm(p.Settings, ref.SetParameter, ref.ResetParameter)
			return ownerGated(k.sc, form, apply, p.Owner)
		},
	}
}

func pageProcedureDefinition(k routineKey) propPage {
	return propPage{
		title: "Definition",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			p, err := findProcedure(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			body, err := p.Body(ctx)
			if err != nil {
				return nil, nil, err
			}
			return routineDefinitionForm(body), nil, nil
		},
	}
}

func pageProcedurePrivileges(k routineKey) propPage {
	return routinePrivilegesPage(k, pgmo.SecurableProcedure, func(ctx context.Context) (string, []pgmo.PrivilegeGrant, bool, pgmo.Securable, error) {
		p, err := findProcedure(ctx, k)
		if err != nil {
			return "", nil, false, pgmo.Securable{}, err
		}
		return p.Owner, p.Privileges, p.PrivilegesDefault, procedureRef(k, p).Securable(), nil
	})
}

func pageProcedureComment(k routineKey) propPage {
	return propPage{
		title: "Comment",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			p, err := findProcedure(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			form, apply := commentForm(p.Comment, procedureRef(k, p).SetComment)
			return ownerGated(k.sc, form, apply, p.Owner)
		},
	}
}

// showFunctionPropertiesFor opens Function Properties.
func (a *App) showFunctionPropertiesFor(k routineKey) {
	a.propDialog().showReloadingRights(k.sc, k.dbName, "Function Properties", "Function: "+k.signature(), "Database: "+k.dbName,
		func() []propPage { return functionPropPages(k) },
		k.node(NodeFunction),
		NodeFunctions, NodeSystemFunctions)
}

// showProcedurePropertiesFor opens Procedure Properties.
func (a *App) showProcedurePropertiesFor(k routineKey) {
	a.propDialog().showReloadingRights(k.sc, k.dbName, "Procedure Properties", "Procedure: "+k.signature(), "Database: "+k.dbName,
		func() []propPage { return procedurePropPages(k) },
		k.node(NodeProcedure),
		NodeProcedures)
}
