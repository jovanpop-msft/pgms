package tui

import (
	"cmp"
	"context"
	"fmt"
	"hash/crc32"

	"github.com/radix29/gokit/fileutil"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/scripting"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
)

// scripting.go is Object Explorer's "Script <Noun> as ▸" cascade (gossms
// 1613e24866d7, scripting.go): which node types offer it, the menu labels,
// and the three destinations every verb can be sent to. What each family can
// be scripted at, and how, is internal/scripting's table, shared later with
// the command line; this file maps a NodeType onto one of its families and
// adapts the generators to a nodeData. A node type absent from
// scriptFamilies offers no Script item, which keeps a folder or a column out
// of the menu instead of an item that fails when clicked.
//
// Every generator runs on a background goroutine and takes a nodeData by
// value, not the *explorerNode, as objectOp's do: the UI goroutine writes
// node.data (see applyNodeFilter).
//
// Not gated: PostgreSQL's catalogs, and the definitions pgmo scripts from,
// are readable by every role, so there is no read right whose absence the
// cascade could foresee. A script is text; running it is the editor's
// business.

// scriptGen produces one object's script text.
type scriptGen func(ctx context.Context, sc *db.ServerConn, n nodeData) (string, error)

// scriptVerb is one row of the "Script <Noun> as ▸" submenu.
type scriptVerb struct {
	label string
	gen   scriptGen
}

// scriptFamily is a node type's scripting family and the noun its menu item
// names it by ("Script <noun> as").
type scriptFamily struct {
	family scripting.Family
	noun   string
}

// scriptFamilies maps each scriptable node type to its family. The verbs each
// offers, and why, are documented on internal/scripting's table. A column
// and a setting are absent: neither is an object a script creates.
var scriptFamilies = map[NodeType]scriptFamily{
	NodeDatabase: {scripting.Database, "Database"},

	NodeSchema:             {scripting.Schema, "Schema"},
	NodeTable:              {scripting.Table, "Table"},
	NodeView:               {scripting.View, "View"},
	NodeMaterializedView:   {scripting.MaterializedView, "Materialized View"},
	NodeForeignTable:       {scripting.ForeignTable, "Foreign Table"},
	NodeFunction:           {scripting.Function, "Function"},
	NodeProcedure:          {scripting.Procedure, "Procedure"},
	NodeAggregate:          {scripting.Aggregate, "Aggregate"},
	NodeSequence:           {scripting.Sequence, "Sequence"},
	NodeDataType:           {scripting.Type, "Type"},
	NodeDomain:             {scripting.Domain, "Domain"},
	NodeExtension:          {scripting.Extension, "Extension"},
	NodeEventTrigger:       {scripting.EventTrigger, "Event Trigger"},
	NodeForeignDataWrapper: {scripting.ForeignDataWrapper, "Foreign Data Wrapper"},
	NodeForeignServer:      {scripting.ForeignServer, "Foreign Server"},
	NodeUserMapping:        {scripting.UserMapping, "User Mapping"},

	// Login and group roles are one object to PostgreSQL.
	NodeLoginRole:  {scripting.Role, "Role"},
	NodeGroupRole:  {scripting.Role, "Role"},
	NodeTablespace: {scripting.Tablespace, "Tablespace"},

	NodeConstraint: {scripting.Constraint, "Constraint"},
	NodeIndex:      {scripting.Index, "Index"},
	NodeTrigger:    {scripting.Trigger, "Trigger"},
	NodePolicy:     {scripting.Policy, "Policy"},
	NodeRule:       {scripting.Rule, "Rule"},
	NodeStatistic:  {scripting.Statistic, "Statistics"},
}

// scriptVerbLabels is each verb's submenu label: SSMS's wording, and
// PostgreSQL's maintenance statements in the same form. ALTER is CREATE OR
// REPLACE (scripting.Alter).
var scriptVerbLabels = map[scripting.Verb]string{
	scripting.Create:        "CREATE To",
	scripting.Alter:         "ALTER To",
	scripting.Drop:          "DROP To",
	scripting.DropAndCreate: "DROP And CREATE To",
	scripting.Select:        "SELECT To",
	scripting.Insert:        "INSERT To",
	scripting.Update:        "UPDATE To",
	scripting.Delete:        "DELETE To",
	scripting.Execute:       "EXECUTE To",
	scripting.Refresh:       "REFRESH To",
	scripting.Vacuum:        "VACUUM To",
	scripting.Analyze:       "ANALYZE To",
	scripting.Reindex:       "REINDEX To",
	scripting.Cluster:       "CLUSTER To",
}

// scriptVerbFor is family f's verb v as a submenu row.
func scriptVerbFor(f scripting.Family, v scripting.Verb) scriptVerb {
	gen := scripting.For(f, v)
	return scriptVerb{scriptVerbLabels[v], func(ctx context.Context, sc *db.ServerConn, n nodeData) (string, error) {
		return gen(ctx, sc.Server, scriptTarget(n))
	}}
}

// scriptTarget is the object a node names, as internal/scripting addresses
// it. A cluster-wide object (a role, a tablespace) has no database; a
// database's own target is its name.
func scriptTarget(n nodeData) scripting.Target {
	t := scripting.Target{DBName: n.DBName, Schema: n.Schema, Name: n.Name, TableName: n.Table, Args: n.ArgTypes}
	switch n.Type {
	case NodeDatabase:
		t.DBName = n.Name
	case NodeLoginRole, NodeGroupRole, NodeTablespace:
		t.DBName = ""
	}
	return t
}

// scriptMenuItems is the "Script <Noun> as ▸" cascade for a node (and, for a
// database, Generate Scripts...), or nil when
// its type has nothing to script. Spliced into every node's menu by
// contextMenuItemsForNode, so no per-type branch mentions scripting. A
// system object is offered its SELECT or CALL template alone, and nothing
// when its family has neither (scripting.OfferedVerbs).
func (a *App) scriptMenuItems(node *explorerNode) []controls.MenuItem {
	f, ok := scriptFamilies[node.data.Type]
	if !ok {
		return nil
	}
	vs := scripting.OfferedVerbs(f.family, node.data.System)
	if len(vs) == 0 {
		return nil
	}
	sc := resolveConn(node)
	verbs := make([]controls.MenuItem, 0, len(vs))
	for _, v := range vs {
		sv := scriptVerbFor(f.family, v)
		if why := node.data.NoCall; why != "" && v == scripting.Select {
			verbs = append(verbs, controls.MenuItem{Label: sv.label, Note: why, Enabled: func() bool { return false }})
			continue
		}
		verbs = append(verbs, controls.MenuItem{Label: sv.label, Sub: a.scriptDestinations(sc, node.data, sv)})
	}
	items := []controls.MenuItem{{Label: "Script " + f.noun + " as", Sub: verbs}}
	if why := node.data.NoScript; why != "" {
		return []controls.MenuItem{{Label: items[0].Label, Note: why, Enabled: func() bool { return false }}}
	}
	if node.data.Type == NodeDatabase {
		// Under Script Database as, as gossms's database menu offers it:
		// reads the catalog and opens a script, so it is not gated either.
		dbName := node.data.Name
		items = append(items, controls.MenuItem{Label: "Generate Scripts...",
			Action: func() { a.showGenerateScriptsFor(sc, dbName) }})
	}
	return items
}

// scriptDestinations is the third cascade level: where the generated script
// goes. Each generates first and only then commits to the destination, so a
// failure reports itself without having prompted for a file or overwritten
// the clipboard.
//
// The text carries no database context (PostgreSQL has no USE): the query
// window opens on the object's database, the database itself's window on
// the connection's own, since CREATE DATABASE runs from another one.
func (a *App) scriptDestinations(sc *db.ServerConn, n nodeData, v scriptVerb) []controls.MenuItem {
	dbName := n.DBName
	if n.Type == NodeDatabase {
		dbName = ""
	}
	return []controls.MenuItem{
		{Label: "New Query Editor Window", Action: func() {
			a.generateScript(sc, n, v, func(text string) { a.openQueryWithText(sc, dbName, text) })
		}},
		{Label: "File...", Action: func() {
			a.generateScript(sc, n, v, func(text string) { a.saveScriptAs(n, text) })
		}},
		{Label: "Clipboard", Action: func() {
			a.generateScript(sc, n, v, func(text string) { a.copyWithStatus(text) })
		}},
	}
}

// generateScript runs one verb's generator in the background and hands the
// text to then on the UI goroutine.
func (a *App) generateScript(sc *db.ServerConn, n nodeData, v scriptVerb, then func(string)) {
	if !a.requireConn(sc) {
		return
	}
	a.setStatus("Scripting " + cmp.Or(n.Name, scriptFamilies[n.Type].noun) + "...")
	// safegoRepair, not safego: the status line is latched to "Scripting..."
	// before the goroutine starts and only the posted callback clears it, so a
	// panic would leave the app claiming to still be working.
	a.safegoRepair("scripting an object", func() { a.setStatus("") }, func() {
		ctx, cancel := context.WithTimeout(sc.Server.Context(), childFetchTimeout)
		defer cancel()
		text, err := v.gen(ctx, sc, n)
		a.postAndWake(func() {
			if err != nil {
				a.setStatus(fmt.Sprintf("Script error: %v", err))
				return
			}
			a.setStatus("")
			then(text)
		})
	})
}

// saveScriptAs prompts for a path and writes the generated script to it.
// LF-separated UTF-8, the shape a pgMS-generated script has; there is no
// source file whose encoding could be preserved (see writeQueryFile).
func (a *App) saveScriptAs(n nodeData, text string) {
	a.fileDialog().ShowSave("Script To File", scriptFileName(n), func(path string) {
		if err := fileutil.WriteAtomic(path, []byte(text), 0o644); err != nil {
			a.setStatus(fmt.Sprintf("Save failed: %v", err))
			return
		}
		a.setStatus("Saved to " + path)
	})
}

// scriptFileName is the name the save prompt starts on: the object's, as
// SSMS proposes one — schema-qualified where it has a schema, a relation's
// part after its relation's name, a routine's with its argument types, which
// alone tell overloads apart: a list too long for the name ends in a hash of
// it.
func scriptFileName(n nodeData) string {
	name := core.SafeFileName(n.Name)
	switch {
	case n.Type == NodeUserMapping:
		name = core.SafeFileName(cmp.Or(n.Name, "PUBLIC"))
	case n.Args != "":
		full := n.Name + "(" + n.Args + ")"
		if name = core.SafeFileName(full); len(name) < len(full) { // cut short
			name += fmt.Sprintf("~%08x", crc32.ChecksumIEEE([]byte(n.Args)))
		}
	}
	if n.Table != "" && n.Type != NodeStatistic {
		name = core.SafeFileName(n.Table) + "." + name
	}
	if n.Schema != "" {
		name = core.SafeFileName(n.Schema) + "." + name
	}
	return name + ".sql"
}
