package cmd

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/fileutil"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/scripting"
)

// script.go is the script group: gossms's script.go over pgms's
// internal/scripting table, the one Object Explorer's Script As reads. Two
// things differ: a script carries no USE (PostgreSQL has none), and the
// verbs are PostgreSQL's — ALTER is CREATE OR REPLACE where PostgreSQL has
// it, and the maintenance statements (REFRESH, VACUUM, ANALYZE, REINDEX)
// stand where SSMS's Rebuild and Update Statistics did.

// The script commands' options.
const (
	optAs         = "as"
	optScriptFile = "script-file"
	optObjects    = "objects"
	optInclPerms  = "include-permissions"
)

// scriptVerbs is --as's values, in the Verb order, and the verb each names.
var scriptVerbs = []struct {
	name string
	verb scripting.Verb
}{
	{"create", scripting.Create},
	{"alter", scripting.Alter},
	{"drop", scripting.Drop},
	{"drop-and-create", scripting.DropAndCreate},
	{"select", scripting.Select},
	{"insert", scripting.Insert},
	{"update", scripting.Update},
	{"delete", scripting.Delete},
	{"execute", scripting.Execute},
	{"refresh", scripting.Refresh},
	{"vacuum", scripting.Vacuum},
	{"analyze", scripting.Analyze},
	{"reindex", scripting.Reindex},
	{"cluster", scripting.Cluster},
}

// scriptVerbNames is the --as names of vs, in vs's order.
func scriptVerbNames(vs []scripting.Verb) []string {
	var out []string
	for _, v := range vs {
		for _, sv := range scriptVerbs {
			if sv.verb == v {
				out = append(out, sv.name)
			}
		}
	}
	return out
}

// scriptVerbNamed is the verb --as name names.
func scriptVerbNamed(name string) scripting.Verb {
	for _, sv := range scriptVerbs {
		if sv.name == name {
			return sv.verb
		}
	}
	return 0
}

// scriptDBVerbs is script db's --as: the verbs Script Database As offers.
var scriptDBVerbs = scriptVerbNames(scripting.Verbs(scripting.Database))

// objectFamilies maps the kinds object commands resolve (pgmo's search) to
// their Script As family. A schema is not resolved by name there; a
// constraint, index, policy, rule or statistics object is not searched,
// and its table's CREATE carries it.
var objectFamilies = map[string]scripting.Family{
	kindTable:            scripting.Table,
	kindView:             scripting.View,
	kindMaterializedView: scripting.MaterializedView,
	kindForeignTable:     scripting.ForeignTable,
	kindSequence:         scripting.Sequence,
	kindFunction:         scripting.Function,
	kindProcedure:        scripting.Procedure,
	kindAggregate:        scripting.Aggregate,
	kindTrigger:          scripting.Trigger,
	kindType:             scripting.Type,
	kindDomain:           scripting.Domain,
}

// scriptVerbsAll is every verb a family script object covers offers, in
// the Verb order: --as's enum.
func scriptVerbsAll() []scripting.Verb {
	var out []scripting.Verb
	for _, sv := range scriptVerbs {
		for _, f := range objectFamilies {
			if scripting.For(f, sv.verb) != nil {
				out = append(out, sv.verb)
				break
			}
		}
	}
	return out
}

// ScriptCommands is the script group: its node and its commands.
func ScriptCommands(d Deps) []*spec.Command {
	scriptFile := spec.Option{Name: optScriptFile, Type: spec.TypeString,
		Help: "Also write the script to this file (UTF-8, LF), as Script As ▸ File... does; --force replaces one"}
	return []*spec.Command{
		{
			Path:    []string{"script"},
			Summary: "Generate SQL scripts, as Object Explorer's Script As does",
			Description: "The script is generated, never run: each command reads the catalog and answers the text " +
				"Script As would put in a query window, with its default options (schema-qualified names, owner, " +
				"comments and privileges). A script carries no database context — PostgreSQL has no USE — so it " +
				"runs on the database it was read from. script db --objects scripts a whole database's objects in " +
				"dependency order.",
			Class: spec.ClassRead,
		},
		{
			Path: []string{"script", "object"},
			Summary: "Script a table, view, materialized view, foreign table, sequence, function, procedure, " +
				"aggregate, trigger, type or domain as CREATE, ALTER, DROP, a DML template or a maintenance statement",
			Description: "The object's Script As text, the same the TUI's Script <Object> as ▸ … ▸ File... writes, " +
				"read in the connection's database (-d). --as picks the verb; each kind offers only what Object " +
				"Explorer does — every kind create, drop and drop-and-create; alter (CREATE OR REPLACE) a view, " +
				"function, procedure, aggregate or trigger; select, insert, update and delete a table, view or " +
				"foreign table; select a materialized view or function; execute (CALL) a procedure; refresh a " +
				"materialized view; vacuum, analyze and reindex a table or materialized view. A verb the kind lacks " +
				"is exit 2, naming the kind's verbs. A system object (pg_catalog, information_schema) offers its " +
				"select or execute template alone. A record — object, type, verb — and the script: text prints it " +
				"under an === SCRIPT (n lines) === marker, line breaks kept, and --max-col-width does not cut it; " +
				"JSON gives it as one string. A constraint, index, policy or rule is not named alone: its table's " +
				"CREATE carries it. --script-file writes the script as File... does.",
			Args: []spec.Arg{{Name: "object", Help: "The object: schema.name, or a name alone when one schema has it; " +
				"a routine's overload as name(int, text), a trigger as trg ON schema.table",
				Format: "schema.name", Required: true}},
			Options: append(ConnectOptions(),
				spec.Option{Name: optAs, Type: spec.TypeEnum, Enum: scriptVerbNames(scriptVerbsAll()), Default: "create",
					Help: "The verb: what the script does with the object"},
				spec.Option{Name: optType, Type: spec.TypeEnum, Enum: objectFamilyKinds(),
					Help: "The object's kind, when the name is ambiguous"},
				scriptFile,
			),
			Class: spec.ClassRead,
			Run:   d.scriptObject,
			Examples: []string{
				"pgms script object -p dev sales.orders",
				"pgms script object -p dev sales.order_total --as alter -o json",
				"pgms script object -p dev sales.v_orders --as drop-and-create --script-file v_orders.sql",
			},
		},
		{
			Path:    []string{"script", "db"},
			Summary: "Script a database as CREATE, DROP or DROP And CREATE, or the objects in it",
			Description: "The database's own Script Database As text — encoding, locale, tablespace, options, " +
				"owner, comment, privileges — not the objects in it. CREATE DATABASE and DROP DATABASE run outside " +
				"a transaction block, from a session on another database: the script says so. A record — database, " +
				"verb — and the script, as for script object; --script-file writes it as Script Database As ▸ " +
				"File... does. --objects scripts instead every user object in an order a replay into an empty " +
				"database accepts (Generate Scripts): schemas, extensions, types and functions before the tables " +
				"using them, tables before their foreign keys, views by dependency, triggers, policies and event " +
				"triggers last; --include-permissions adds every object's GRANTs and the database's default " +
				"privileges. The header lists what is not scripted (data, the database itself, roles and " +
				"tablespaces, system and extension member objects) and the warnings (each dependency loop broken), " +
				"which are also the result's warnings; an object that can only be a comment is listed in the " +
				"record as notes.",
			Args: []spec.Arg{{Name: "name", Help: "The database, matched exactly", Required: true}},
			Options: append(ConnectOptions(),
				spec.Option{Name: optAs, Type: spec.TypeEnum, Enum: scriptDBVerbs, Default: "create",
					Help: "The verb: what the script does with the database"},
				spec.Option{Name: optObjects, Type: spec.TypeBool,
					Help: "Script the objects in the database, in dependency order, instead of the database itself (--as create only)"},
				spec.Option{Name: optInclPerms, Type: spec.TypeBool,
					Help: "With --objects: also every object's GRANTs and the database's default privileges"},
				scriptFile,
			),
			Class: spec.ClassRead,
			Run:   d.scriptDB,
			Examples: []string{
				"pgms script db -p dev sales",
				"pgms script db -p dev sales --as drop-and-create --script-file sales.sql",
				"pgms script db -p dev sales --objects --include-permissions --script-file sales-objects.sql",
			},
		},
	}
}

// objectFamilyKinds is script object's --type: the kinds it scripts, in
// object list's order.
func objectFamilyKinds() []string {
	var out []string
	for _, k := range objectKinds {
		if _, ok := objectFamilies[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

func (d Deps) scriptObject(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	file, err := writableFile(inv, optScriptFile)
	if err != nil {
		return nil, err
	}
	verbName := inv.Values[optAs].(string)
	res := &output.Result{}
	dbase, o, done, err := d.lookupObject(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer done()

	kind := kindOf(o.Type)
	f, ok := objectFamilies[kind]
	if !ok {
		return res, usageError(fmt.Sprintf("%s is a %s, which script object does not script", o.Identity, o.Type),
			"script object covers "+strings.Join(objectFamilyKinds(), ", ")+".")
	}
	noun := o.Type
	if o.IsSystem {
		noun = "system " + noun
	}
	offered := scripting.OfferedVerbs(f, o.IsSystem)
	if len(offered) == 0 {
		return res, usageError(fmt.Sprintf("%s is a %s: it is not scripted", o.Identity, noun),
			"initdb created it, so a CREATE or DROP of it is a script no one runs; pgms object describe shows it.")
	}
	v := scriptVerbNamed(verbName)
	if !slices.Contains(offered, v) {
		hint := ""
		if o.IsSystem {
			hint = "initdb created it: only the template that reads or calls it is scripted, never its CREATE or DROP."
		}
		return res, usageError(fmt.Sprintf("--as %s: %s %s offers %s", verbName, article(noun), noun,
			strings.Join(scriptVerbNames(offered), ", ")), hint)
	}
	t := scripting.Target{DBName: dbase.Name, Schema: o.Schema, Name: o.Name, TableName: o.Table}
	if t.Args, err = routineArgs(ctx, dbase, o); err != nil {
		return res, readError(err)
	}
	text, err := scripting.Script(ctx, dbase.Server(), f, v, t)
	if err != nil {
		return res, readError(err)
	}
	res.Fields = []output.Field{
		{Key: "object", Value: o.Identity},
		{Key: "type", Value: kind},
		{Key: "verb", Value: verbName},
		{Key: "script", Value: text, Verbatim: true},
	}
	writeScriptFile(res, file, text)
	return res, nil
}

// routineArgs is o's input argument types when o is a function, procedure
// or aggregate — the overload its OID names, never nil — and nil for any
// other kind.
func routineArgs(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult) ([]pgmo.OID, error) {
	var id pgmo.RoutineIdentity
	switch kindOf(o.Type) {
	case kindFunction:
		r, err := findRoutine(ctx, o, dbase.Functions, func(f *pgmo.Function) pgmo.OID { return f.OID })
		if err != nil {
			return nil, err
		}
		id = r.RoutineIdentity
	case kindProcedure:
		r, err := findRoutine(ctx, o, dbase.Procedures, func(p *pgmo.Procedure) pgmo.OID { return p.OID })
		if err != nil {
			return nil, err
		}
		id = r.RoutineIdentity
	case kindAggregate:
		r, err := findRoutine(ctx, o, dbase.Aggregates, func(a *pgmo.Aggregate) pgmo.OID { return a.OID })
		if err != nil {
			return nil, err
		}
		id = r.RoutineIdentity
	default:
		return nil, nil
	}
	if id.ArgumentTypes == nil {
		// Nil asks pgmo for the name's only overload; empty is f().
		return []pgmo.OID{}, nil
	}
	return id.ArgumentTypes, nil
}

// article is "a" or "an" before noun.
func article(noun string) string {
	if noun != "" && strings.ContainsRune("aeiou", rune(noun[0])) {
		return "an"
	}
	return "a"
}

func (d Deps) scriptDB(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	file, err := writableFile(inv, optScriptFile)
	if err != nil {
		return nil, err
	}
	verbName := inv.Values[optAs].(string)
	objects, _ := inv.Values[optObjects].(bool)
	perms, _ := inv.Values[optInclPerms].(bool)
	switch {
	case perms && !objects:
		return nil, usageError("--include-permissions needs --objects", "Add --objects to script the database's objects with their privileges.")
	case objects && inv.Given[optAs] && verbName != "create":
		return nil, usageError("--objects scripts CREATE only; --as "+verbName+" is not offered with it", "")
	}
	res := &output.Result{}
	sc, err := d.connectServer(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	dbase, err := namedDatabase(ctx, sc.Server, inv.Args[0], res)
	if err != nil {
		return res, err
	}
	if objects {
		r, err := scripting.DatabaseObjects(ctx, sc.Server, dbase.Name,
			scripting.DatabaseObjectsOptions{IncludePermissions: perms})
		if err != nil {
			return res, readError(err)
		}
		res.Fields = []output.Field{
			{Key: "database", Value: dbase.Name},
			{Key: "verb", Value: "create"},
			{Key: "objects", Value: strconv.Itoa(r.Objects)},
		}
		if len(r.Notes) > 0 {
			res.Fields = append(res.Fields, output.Field{Key: "notes", Value: strings.Join(r.Notes, "; ")})
		}
		// Also the script's header comments; the envelope's warnings let a
		// reader of the record see a loop was broken without parsing it.
		res.Warnings = append(res.Warnings, r.Warnings...)
		res.Fields = append(res.Fields, output.Field{Key: "script", Value: r.Text, Verbatim: true})
		writeScriptFile(res, file, r.Text)
		return res, nil
	}
	text, err := scripting.Script(ctx, sc.Server, scripting.Database, scriptVerbNamed(verbName),
		scripting.Target{DBName: dbase.Name})
	if err != nil {
		return res, readError(err)
	}
	res.Fields = []output.Field{
		{Key: "database", Value: dbase.Name},
		{Key: "verb", Value: verbName},
		{Key: "script", Value: text, Verbatim: true},
	}
	writeScriptFile(res, file, text)
	return res, nil
}

// writeScriptFile writes text to file, when given, as the TUI's Script As ▸
// File... does: the text as it is, UTF-8 with LF line ends, replaced
// atomically. A failure is an error of the result, the script still
// answered.
func writeScriptFile(res *output.Result, file, text string) {
	if file == "" {
		return
	}
	if err := fileutil.WriteAtomic(file, []byte(text), 0o644); err != nil {
		res.Errors = append(res.Errors, output.NewError(output.CodeGeneralError,
			fmt.Sprintf("writing --script-file %s: %v", file, err), ""))
		return
	}
	res.Fields = append(res.Fields, output.Field{Key: "scriptFile", Value: file})
}
