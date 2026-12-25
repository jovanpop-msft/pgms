package scripting

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
)

// Family is one kind of object Script As covers.
type Family int

// The families, in the order Object Explorer lists them: the server's
// databases, a database's folders, the cluster-wide roles and tablespaces,
// then a relation's parts.
const (
	Database Family = iota + 1

	Schema
	Table
	View
	MaterializedView
	ForeignTable
	Function
	Procedure
	Aggregate
	Sequence
	Type
	Domain
	Extension
	EventTrigger
	ForeignDataWrapper
	ForeignServer
	UserMapping

	Role
	Tablespace

	Constraint
	Index
	Trigger
	Policy
	Rule
	Statistic
)

// lastFamily is the last Family, for the tests' sweeps.
const lastFamily = Statistic

// Verb is what a script does with its object: one of pgmo's DDL verbs, a
// row-level or call template, or a maintenance statement.
type Verb int

// The verbs, in the order a family offers them: SSMS's CREATE, ALTER, DROP,
// DROP And CREATE, then the templates, then PostgreSQL's maintenance
// statements, which replace SSMS's Rebuild, Reorganize and Update Statistics.
const (
	Create Verb = iota + 1
	// Alter is CREATE OR REPLACE: offered only by the families PostgreSQL
	// restates whole that way (pgmo's ScriptAlter); for any other the
	// statement would be the CREATE again.
	Alter
	Drop
	DropAndCreate

	Select
	Insert
	Update
	Delete
	// Execute is SSMS's EXECUTE To: a procedure's CALL.
	Execute

	Refresh
	Vacuum
	Analyze
	Reindex
	Cluster
)

// Target names the object to script.
//
// The relation-scoped families (constraint, index, trigger, policy, rule)
// name their table, view, materialized view or foreign table in TableName,
// in Schema; Schema/Name point at the part itself. A database-scoped family
// with no schema (an extension, an event trigger, a foreign-data wrapper)
// leaves Schema empty, and a cluster-wide one (a role, a tablespace) DBName
// too. A database's own target is DBName alone. A user mapping has no name:
// Name is its role, "" for PUBLIC, and TableName its foreign server.
type Target struct {
	DBName    string
	Schema    string
	Name      string
	TableName string
	// Args is a routine's input argument types (pgmo's
	// RoutineIdentity.ArgumentTypes): which overload a function, procedure
	// or aggregate is. Nil when the name is not overloaded.
	Args []pgmo.OID
}

// Generator produces one object's script text.
type Generator func(ctx context.Context, srv *pgmo.Server, t Target) (string, error)

// verbGen is one verb a family offers and how it is generated.
type verbGen struct {
	verb Verb
	gen  Generator
}

// Verbs is the verbs f offers, in the Verb order. Nil when f has nothing to
// script.
func Verbs(f Family) []Verb {
	vs := families[f]
	if vs == nil {
		return nil
	}
	return slicex.Map(vs, func(v verbGen) Verb { return v.verb })
}

// For is f's generator for v, or nil when f does not offer v.
func For(f Family, v Verb) Generator {
	for _, vg := range families[f] {
		if vg.verb == v {
			return vg.gen
		}
	}
	return nil
}

// ErrNotOffered is returned by Script for a verb the family does not offer.
var ErrNotOffered = errors.New("not offered for this object family")

// Script generates t's script at v.
func Script(ctx context.Context, srv *pgmo.Server, f Family, v Verb, t Target) (string, error) {
	gen := For(f, v)
	if gen == nil {
		return "", fmt.Errorf("script verb %d: %w", v, ErrNotOffered)
	}
	return gen(ctx, srv, t)
}

// systemVerbs are the verbs a system object is offered: the templates that
// read it or call it. pgmo can read a system view's or function's
// definition, unlike gosmo a system module's, but initdb created the
// object, so a CREATE or DROP of it is a script no one runs; SELECT To
// pg_catalog.pg_stat_activity is a query one writes every day. A system
// catalog is written to by the server alone, so its INSERT, UPDATE and
// DELETE templates are left out too.
var systemVerbs = []Verb{Select, Execute}

// OfferedVerbs is Verbs(f) for an object that is or is not a system object
// (pgmo's Origin.IsSystem: in pg_catalog or information_schema, or a
// built-in role or tablespace). A system database — template0, template1,
// postgres — is the exception: its CREATE is a database's like any other.
func OfferedVerbs(f Family, isSystem bool) []Verb {
	vs := Verbs(f)
	if !isSystem || f == Database {
		return vs
	}
	return slices.DeleteFunc(vs, func(v Verb) bool { return !slices.Contains(systemVerbs, v) })
}

// Offered reports whether an object of family f is scripted at all.
func Offered(f Family, isSystem bool) bool {
	return len(OfferedVerbs(f, isSystem)) > 0
}

// Collect runs one pgmo write under pgmo.WithScript and returns the
// statements it would have executed.
func Collect(ctx context.Context, write func(context.Context) error) (string, error) {
	scriptCtx, script := pgmo.WithScript(ctx)
	if err := write(scriptCtx); err != nil {
		return "", err
	}
	return script.String(), nil
}

// Indexed is a table or a materialized view: what an index's maintenance
// statements name.
type Indexed interface {
	ReindexIndex(ctx context.Context, name string, opts pgmo.ReindexOptions) error
	Cluster(ctx context.Context, opts pgmo.ClusterOptions) error
}

// FindIndexed resolves dbName/schema/name to the *pgmo.Table or
// *pgmo.MaterializedView an index is on. Relations share one namespace, so
// a name that is no table is read as a materialized view: one read for a
// table, two for a materialized view.
func FindIndexed(ctx context.Context, srv *pgmo.Server, dbName, schema, name string) (Indexed, error) {
	d := srv.DatabaseRef(dbName)
	t, err := d.TableByName(ctx, schema, name)
	if err == nil {
		return t, nil
	}
	if !errors.Is(err, pgmo.ErrNotFound) {
		return nil, err
	}
	m, err := d.MaterializedViewByName(ctx, schema, name)
	if errors.Is(err, pgmo.ErrNotFound) {
		return nil, fmt.Errorf("no table or materialized view %s in %q: %w", pgsql.QualifiedName(schema, name), dbName, err)
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

// scriptFn is a Scripter method bound to the object being scripted: the
// part of a DDL verb that differs per object family.
type scriptFn func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error)

// serverScriptFn is scriptFn for the cluster-wide objects, which a
// ServerScripter scripts.
type serverScriptFn func(s *pgmo.ServerScripter, ctx context.Context, t Target) (string, error)

var (
	scriptDB scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptDatabase(ctx)
	}
	scriptSchema scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptSchema(ctx, t.Name)
	}
	scriptTable scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptTable(ctx, t.Schema, t.Name)
	}
	scriptView scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptView(ctx, t.Schema, t.Name)
	}
	scriptMatView scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptMaterializedView(ctx, t.Schema, t.Name)
	}
	scriptForeignTable scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptForeignTable(ctx, t.Schema, t.Name)
	}
	scriptFunc scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptFunction(ctx, t.Schema, t.Name, t.Args)
	}
	scriptProc scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptProcedure(ctx, t.Schema, t.Name, t.Args)
	}
	scriptAggregate scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptAggregate(ctx, t.Schema, t.Name, t.Args)
	}
	scriptSeq scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptSequence(ctx, t.Schema, t.Name)
	}
	scriptType scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptType(ctx, t.Schema, t.Name)
	}
	scriptDomain scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptDomain(ctx, t.Schema, t.Name)
	}
	scriptExtension scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptExtension(ctx, t.Name)
	}
	scriptEventTrigger scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptEventTrigger(ctx, t.Name)
	}
	scriptFDW scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptForeignDataWrapper(ctx, t.Name)
	}
	scriptForeignServer scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptForeignServer(ctx, t.Name)
	}
	scriptUserMapping scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptUserMapping(ctx, t.TableName, t.Name)
	}

	scriptConstraint scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptConstraint(ctx, t.Schema, t.TableName, t.Name)
	}
	scriptIndex scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptIndex(ctx, t.Schema, t.TableName, t.Name)
	}
	scriptTrigger scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptTrigger(ctx, t.Schema, t.TableName, t.Name)
	}
	scriptPolicy scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptPolicy(ctx, t.Schema, t.TableName, t.Name)
	}
	scriptRule scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptRule(ctx, t.Schema, t.TableName, t.Name)
	}
	// An extended statistics object is schema-scoped by its own name, which
	// may be another schema than its table's: Object Explorer lists it under
	// the table, but it is scripted without one.
	scriptStatistic scriptFn = func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptStatisticsObject(ctx, t.Schema, t.Name)
	}

	scriptRole serverScriptFn = func(s *pgmo.ServerScripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptRole(ctx, t.Name)
	}
	scriptTablespace serverScriptFn = func(s *pgmo.ServerScripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptTablespace(ctx, t.Name)
	}
)

// families is the per-family table, each family's verbs in the Verb order.
var families = map[Family][]verbGen{
	// A database has no ALTER that restates it. Its CREATE notes that it
	// runs outside a transaction block, on another database's session
	// (pgmo's ScriptDatabase).
	Database: {
		{Create, ddl(pgmo.ScriptCreate, scriptDB)},
		{Drop, ddl(pgmo.ScriptDrop, scriptDB)},
		{DropAndCreate, ddl(pgmo.ScriptDropAndCreate, scriptDB)},
	},

	Schema: ddlVerbs(scriptSchema, false),
	Table: slices.Concat(ddlVerbs(scriptTable, false), rowVerbs,
		[]verbGen{vacuumVerb(tableHandle), analyzeVerb(tableHandle), reindexVerb(tableHandle)}),
	View: slices.Concat(ddlVerbs(scriptView, true), rowVerbs),
	// A materialized view's rows are its query's: SELECT alone, and REFRESH
	// to write them.
	MaterializedView: slices.Concat(ddlVerbs(scriptMatView, false), []verbGen{selectVerb,
		{Refresh, maintenance(matViewHandle, func(ctx context.Context, m *pgmo.MaterializedView) error {
			return m.Refresh(ctx, pgmo.RefreshMaterializedViewOptions{})
		})},
		vacuumVerb(matViewHandle), analyzeVerb(matViewHandle), reindexVerb(matViewHandle)}),
	ForeignTable: slices.Concat(ddlVerbs(scriptForeignTable, false), rowVerbs),
	Function: append(ddlVerbs(scriptFunc, true),
		verbGen{Select, dml(func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
			return s.ScriptFunctionCall(ctx, t.Schema, t.Name, t.Args)
		})}),
	Procedure: append(ddlVerbs(scriptProc, true),
		verbGen{Execute, dml(func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
			return s.ScriptExecute(ctx, t.Schema, t.Name, t.Args)
		})}),
	Aggregate:          ddlVerbs(scriptAggregate, true),
	Sequence:           ddlVerbs(scriptSeq, false),
	Type:               ddlVerbs(scriptType, false),
	Domain:             ddlVerbs(scriptDomain, false),
	Extension:          ddlVerbs(scriptExtension, false),
	EventTrigger:       ddlVerbs(scriptEventTrigger, false),
	ForeignDataWrapper: ddlVerbs(scriptFDW, false),
	ForeignServer:      ddlVerbs(scriptForeignServer, false),
	// A password option is written as pgmo's placeholder, which does not
	// parse until replaced: a secret is never scripted.
	UserMapping: ddlVerbs(scriptUserMapping, false),

	// A role's password is never readable, so never scripted: pgmo's
	// script says so in a note for a role that can log in.
	Role:       serverDDLVerbs(scriptRole),
	Tablespace: serverDDLVerbs(scriptTablespace),

	Constraint: ddlVerbs(scriptConstraint, false),
	// REINDEX and CLUSTER … USING are an index's maintenance, as SSMS's
	// Rebuild is; VACUUM and ANALYZE work on its table.
	Index: append(ddlVerbs(scriptIndex, false),
		verbGen{Reindex, indexMaintenance(func(ctx context.Context, o Indexed, name string) error {
			return o.ReindexIndex(ctx, name, pgmo.ReindexOptions{})
		})},
		verbGen{Cluster, indexMaintenance(func(ctx context.Context, o Indexed, name string) error {
			return o.Cluster(ctx, pgmo.ClusterOptions{Index: name})
		})}),
	// A constraint trigger has no OR REPLACE: pgmo writes its CREATE under
	// ALTER.
	Trigger:   ddlVerbs(scriptTrigger, true),
	Policy:    ddlVerbs(scriptPolicy, false),
	Rule:      ddlVerbs(scriptRule, true),
	Statistic: ddlVerbs(scriptStatistic, false),
}

// maintained is what a relation's maintenance statements are written
// through: a *pgmo.Table or a *pgmo.MaterializedView.
type maintained interface {
	Vacuum(context.Context, pgmo.VacuumOptions) error
	Analyze(context.Context, pgmo.AnalyzeOptions) error
	Reindex(context.Context, pgmo.ReindexOptions) error
}

// tableHandle and matViewHandle read the relation a maintenance verb is
// written for, so a script names only one that exists, as a DDL verb's
// does.
func tableHandle(ctx context.Context, srv *pgmo.Server, t Target) (*pgmo.Table, error) {
	return srv.DatabaseRef(t.DBName).TableByName(ctx, t.Schema, t.Name)
}

func matViewHandle(ctx context.Context, srv *pgmo.Server, t Target) (*pgmo.MaterializedView, error) {
	return srv.DatabaseRef(t.DBName).MaterializedViewByName(ctx, t.Schema, t.Name)
}

// The maintenance verbs are scripted in their plain form — VACUUM, ANALYZE,
// REINDEX TABLE, REFRESH MATERIALIZED VIEW without options — for the person
// to add the options they want; the Maintenance menu (P10.4) runs them
// with its own.
func vacuumVerb[T maintained](handle func(context.Context, *pgmo.Server, Target) (T, error)) verbGen {
	return verbGen{Vacuum, maintenance(handle, func(ctx context.Context, r T) error { return r.Vacuum(ctx, pgmo.VacuumOptions{}) })}
}

func analyzeVerb[T maintained](handle func(context.Context, *pgmo.Server, Target) (T, error)) verbGen {
	return verbGen{Analyze, maintenance(handle, func(ctx context.Context, r T) error { return r.Analyze(ctx, pgmo.AnalyzeOptions{}) })}
}

func reindexVerb[T maintained](handle func(context.Context, *pgmo.Server, Target) (T, error)) verbGen {
	return verbGen{Reindex, maintenance(handle, func(ctx context.Context, r T) error { return r.Reindex(ctx, pgmo.ReindexOptions{}) })}
}

// maintenance binds one of pgmo's maintenance methods as a script
// generator. The statement is pgmo's own, collected rather than executed,
// so the script read is what pgms would run; a second copy here would
// drift.
func maintenance[T any](handle func(context.Context, *pgmo.Server, Target) (T, error), f func(context.Context, T) error) Generator {
	return func(ctx context.Context, srv *pgmo.Server, t Target) (string, error) {
		r, err := handle(ctx, srv, t)
		if err != nil {
			return "", err
		}
		return Collect(ctx, func(ctx context.Context) error { return f(ctx, r) })
	}
}

// indexMaintenance is maintenance for an index, written through the table
// or materialized view it is on (TableName).
func indexMaintenance(f func(ctx context.Context, o Indexed, name string) error) Generator {
	return func(ctx context.Context, srv *pgmo.Server, t Target) (string, error) {
		o, err := FindIndexed(ctx, srv, t.DBName, t.Schema, t.TableName)
		if err != nil {
			return "", err
		}
		return Collect(ctx, func(ctx context.Context) error { return f(ctx, o, t.Name) })
	}
}

// selectVerb is the SELECT template of a relation.
var selectVerb = verbGen{Select, dml(func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
	return s.ScriptSelect(ctx, t.Schema, t.Name)
})}

// rowVerbs are the four row-level templates a table, view or foreign table
// offers.
var rowVerbs = []verbGen{
	selectVerb,
	{Insert, dml(func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptInsert(ctx, t.Schema, t.Name)
	})},
	{Update, dml(func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptUpdate(ctx, t.Schema, t.Name)
	})},
	{Delete, dml(func(s *pgmo.Scripter, ctx context.Context, t Target) (string, error) {
		return s.ScriptDelete(ctx, t.Schema, t.Name)
	})},
}

// ddlVerbs is the standard DDL set one Scripter method covers, with ALTER
// included only for the families PostgreSQL restates with CREATE OR
// REPLACE.
func ddlVerbs(f scriptFn, alter bool) []verbGen {
	verbs := []verbGen{{Create, ddl(pgmo.ScriptCreate, f)}}
	if alter {
		verbs = append(verbs, verbGen{Alter, ddl(pgmo.ScriptAlter, f)})
	}
	return append(verbs,
		verbGen{Drop, ddl(pgmo.ScriptDrop, f)},
		verbGen{DropAndCreate, ddl(pgmo.ScriptDropAndCreate, f)})
}

// serverDDLVerbs is ddlVerbs for a cluster-wide object, which has no ALTER
// restating it.
func serverDDLVerbs(f serverScriptFn) []verbGen {
	return []verbGen{
		{Create, serverDDL(pgmo.ScriptCreate, f)},
		{Drop, serverDDL(pgmo.ScriptDrop, f)},
		{DropAndCreate, serverDDL(pgmo.ScriptDropAndCreate, f)},
	}
}

// ddl binds a Scripter method to one verb, with pgmo's Script As options.
//
// The script carries no database context: PostgreSQL has no USE, a session
// is bound to its database, so the caller runs it on the target's database
// (Script As ▸ New Query Window opens the window there).
func ddl(v pgmo.ScriptVerb, f scriptFn) Generator {
	return func(ctx context.Context, srv *pgmo.Server, t Target) (string, error) {
		opts := pgmo.DefaultScriptOptions()
		opts.Verb = v
		return f(pgmo.NewScripter(srv.DatabaseRef(t.DBName), opts), ctx, t)
	}
}

// dml binds one of the templates, which have no verb of their own.
func dml(f scriptFn) Generator { return ddl(pgmo.ScriptCreate, f) }

// serverDDL is ddl for a ServerScripter.
func serverDDL(v pgmo.ScriptVerb, f serverScriptFn) Generator {
	return func(ctx context.Context, srv *pgmo.Server, t Target) (string, error) {
		opts := pgmo.DefaultScriptOptions()
		opts.Verb = v
		return f(pgmo.NewServerScripter(srv, opts), ctx, t)
	}
}

// DatabaseObjectsResult is what DatabaseObjects returns.
type DatabaseObjectsResult struct {
	// Text is the script: a header naming what is not scripted, pgmo's
	// preamble (the session settings it assumes), the warnings as comments,
	// then the objects in creation order.
	Text string
	// Objects counts the objects scripted: not the entries that restate a
	// part of another (a base type's shell, a view's dummy, a sequence's
	// OWNED BY, a detached default, the default and system privileges), nor those
	// that could only be a comment, which Notes lists.
	Objects int
	Notes   []string
	// Warnings is pgmo's DatabaseObjectScript.Warnings — each dependency
	// loop the order had to break — also in Text's header.
	Warnings []string
}

// DatabaseObjectsOptions are what DatabaseObjects scripts.
type DatabaseObjectsOptions struct {
	// IncludePermissions adds each object's privileges and the database's
	// default privileges.
	IncludePermissions bool
	// Groups limits the script to these ObjectGroups labels; nil is every
	// group. An empty, non-nil list is refused: it would script nothing.
	Groups []string
	// Progress, if not nil, is ObjectScriptOptions.Progress: called on the
	// caller's goroutine, it counts every entry the script holds, the noted
	// and partial ones included.
	Progress func(done, total int)
}

// DatabaseObjects scripts the user objects of dbName as one script that
// replays into an empty database (pgmo's ScriptDatabaseObjectList): every
// one, or those of o.Groups, which still take their place in the order of
// the whole.
func DatabaseObjects(ctx context.Context, srv *pgmo.Server, dbName string, o DatabaseObjectsOptions) (*DatabaseObjectsResult, error) {
	if o.Groups != nil && len(o.Groups) == 0 {
		return nil, errors.New("no kind of object chosen to script")
	}
	kinds, err := groupKinds(o.Groups)
	if err != nil {
		return nil, err
	}
	opts := pgmo.DefaultScriptOptions()
	opts.IncludePrivileges = o.IncludePermissions
	s := pgmo.NewScripter(srv.DatabaseRef(dbName), opts)
	r, err := s.ScriptDatabaseObjectList(ctx, pgmo.ObjectScriptOptions{Kinds: kinds, Progress: o.Progress})
	if err != nil {
		return nil, err
	}
	res := &DatabaseObjectsResult{Text: DatabaseObjectsHeader + subsetHeader(o.Groups) + r.String(), Warnings: r.Warnings}
	res.Objects, res.Notes = countScripted(r.Objects)
	return res, nil
}

// StatusSuffix is the status-message tail for r's notes and warnings
// (" (2 not scripted: function app.f(integer): …; 1 warning: see the script
// header)"), or "" when there are neither.
func (r *DatabaseObjectsResult) StatusSuffix() string {
	var parts []string
	if len(r.Notes) > 0 {
		parts = append(parts, fmt.Sprintf("%d not scripted: %s", len(r.Notes), r.Notes[0]))
	}
	if n := len(r.Warnings); n > 0 {
		w := "warnings"
		if n == 1 {
			w = "warning"
		}
		parts = append(parts, fmt.Sprintf("%d %s: see the script header", n, w))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

// partialKinds are the entries that restate a part of another object
// rather than script one of their own.
var partialKinds = []pgmo.ScriptedKind{
	pgmo.ScriptedShellType,
	pgmo.ScriptedDummyView,
	pgmo.ScriptedSequenceOwnedBy,
	pgmo.ScriptedDefault,
	pgmo.ScriptedOperatorFamilyMembers,
	pgmo.ScriptedDefaultPrivileges,
	pgmo.ScriptedSystemPrivileges,
}

// countScripted is DatabaseObjects' objects and notes: counting every entry
// would overstate "Scripted N objects" (gossms's countScripted).
func countScripted(objs []pgmo.ScriptedObject) (objects int, notes []string) {
	for _, o := range objs {
		switch {
		case o.Note != "":
			notes = append(notes, o.Label+": "+o.Note)
		case !slices.Contains(partialKinds, o.Kind):
			objects++
		}
	}
	return objects, notes
}

// DatabaseObjectsHeader states what a database-objects script leaves out,
// so a reader of the file does not take it for a complete copy. It is run
// connected to the new database: PostgreSQL has no USE.
const DatabaseObjectsHeader = "-- Not scripted: data, the database itself, roles and tablespaces,\n" +
	"-- system objects, extension members (CREATE EXTENSION makes them) and\n" +
	"-- sequences' current values. Run it connected to the database to fill.\n"
