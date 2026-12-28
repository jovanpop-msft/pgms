package tui

import (
	"slices"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/controls/editor"
)

// completion_ddl.go is what the statements that define, alter, drop and grant
// take: the objects of the kind named, a table's columns, types, a routine's
// argument types. sqlparse.DDLAt tells which. A table's constraints are also what
// an INSERT's ON CONFLICT ON CONSTRAINT takes.

// ddlItems is the answer for a position d of a DDL statement.
func (c *sqlCompletion) ddlItems(pos *completionPosition, inv *completionInventory, d sqlparse.DDL) []editor.CompletionItem {
	cur := pos.cur
	var items []editor.CompletionItem
	if !cur.MemberAccess {
		items = c.keywordItems(ddlKeywords(inv, d.Keywords), cur.Prefix, false)
	}
	if d.Place == sqlparse.DDLNothing {
		return items
	}
	if d.Place == sqlparse.DDLObject && d.Kinds&bareNameKinds != 0 {
		names, ready := c.bareNameItems(pos, inv, d)
		if !ready {
			return []editor.CompletionItem{loadingCompletionItem}
		}
		return append(items, names...)
	}
	if !inv.ready() {
		return c.loadingItems(inv)
	}
	path := c.searchPath(inv)
	switch d.Place {
	case sqlparse.DDLObject:
		if kind := d.Kinds & (sqlparse.DDLIndex | sqlparse.DDLTrigger); kind != 0 {
			names, ready := c.names(inv, kind)
			if !ready {
				return []editor.CompletionItem{loadingCompletionItem}
			}
			if kind == sqlparse.DDLTrigger {
				return append(items, c.triggerItems(pos, inv, path, d, names)...)
			}
			if d.Table != nil {
				return append(items, c.tableIndexItems(pos, inv, path, d, names)...)
			}
		}
		return append(items, c.ddlObjectItems(pos, inv, path, d)...)
	case sqlparse.DDLRelationColumn:
		return append(items, c.relationColumnItems(pos, inv, path, d)...)
	case sqlparse.DDLType:
		items = append(items, c.typePlaceItems(pos, inv, path)...)
		if d.RowTypes {
			items = append(items, c.ddlObjectItems(pos, inv, path, d.RowTypeObjects())...)
		}
		return items
	case sqlparse.DDLSignature:
		if cur.MemberAccess {
			return c.typePlaceItems(pos, inv, path)
		}
		if d.First {
			items = c.signatureItems(pos, inv, path, d)
		}
		if !d.First || cur.Prefix != "" {
			items = append(items, c.typePlaceItems(pos, inv, path)...)
		}
		return items
	case sqlparse.DDLColumn:
		if cur.MemberAccess {
			return nil
		}
		return append(items, sortItems(c.columnItems(ddlColumns(inv, path, d), cur.Prefix, false))...)
	case sqlparse.DDLExpression:
		return append(items, c.ddlExpressionItems(pos, inv, path, d)...)
	case sqlparse.DDLConstraint:
		table := d.Table
		if table == nil {
			table = sqlparse.OnTable(pos.after)
		}
		return append(items, c.constraintItems(pos, inv, path, table, d.Constraints)...)
	}
	return items
}

// ddlColumns is the columns d is about: its table's, or those a CREATE TABLE
// has so far.
func ddlColumns(inv *completionInventory, path []string, d sqlparse.DDL) []resolvedRef {
	if d.Table == nil {
		ref := resolvedRef{}
		for _, name := range d.Columns {
			ref.cols = append(ref.cols, completionColumn{name: name})
		}
		return []resolvedRef{ref}
	}
	if rel := inv.relation(path, d.Table.Schema, d.Table.Name); rel != nil {
		return []resolvedRef{{name: rel.Name, cols: catalogColumns(rel.Columns)}}
	}
	return nil
}

// constraintItems is the constraints of table that use takes.
func (c *sqlCompletion) constraintItems(pos *completionPosition, inv *completionInventory, path []string, table *sqlparse.FromRef, use sqlparse.ConstraintUse) []editor.CompletionItem {
	if pos.cur.MemberAccess || table == nil {
		return nil
	}
	rel := inv.relation(path, table.Schema, table.Name)
	if rel == nil {
		return nil
	}
	pl := strings.ToLower(pos.cur.Prefix)
	var items []editor.CompletionItem
	for _, con := range inv.constraints[pgmo.ObjectName{Schema: rel.Schema, Name: rel.Name}] {
		if !takesConstraint(use, con) {
			continue
		}
		if ok, partial := nameMatch(con.Name, pl); ok {
			items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(con.Name), Label: con.Name,
				Detail: constraintKindDetail(con.Kind), Icon: c.icon(NodeConstraint), Partial: partial})
		}
	}
	return sortItems(items)
}

// takesConstraint reports whether the server lets a statement of that use name
// con (checked on pg15 and pg18). A partition's copy of a key, an inherited
// constraint too, may be renamed.
func takesConstraint(use sqlparse.ConstraintUse, con pgmo.CatalogConstraint) bool {
	kind := con.Kind
	switch use {
	case sqlparse.ConstraintDrop:
		return !con.Inherited
	case sqlparse.ConstraintRename:
		return !con.Inherited || kind != pgmo.ConstraintCheck && kind != pgmo.ConstraintNotNull
	case sqlparse.ConstraintValidate:
		return kind == pgmo.ConstraintCheck || kind == pgmo.ConstraintForeignKey || kind == pgmo.ConstraintNotNull
	case sqlparse.ConstraintAlter:
		return !con.Inherited && (kind == pgmo.ConstraintForeignKey || kind == pgmo.ConstraintNotNull)
	case sqlparse.ConstraintConflict:
		return !con.Deferrable && (kind == pgmo.ConstraintPrimaryKey || kind == pgmo.ConstraintUnique || kind == pgmo.ConstraintExclusion)
	}
	return true
}

// constraintKindDetail is a constraint's popup detail: "primary key", "check
// constraint".
func constraintKindDetail(kind pgmo.ConstraintKind) string {
	switch kind {
	case pgmo.ConstraintPrimaryKey:
		return "primary key"
	case pgmo.ConstraintExclusion:
		return "exclusion constraint"
	}
	return strings.ToLower(kind.String()) + " constraint"
}

// ddlExpressionItems is an expression over d's columns: a CHECK's, an index's,
// a DEFAULT's, which has none.
func (c *sqlCompletion) ddlExpressionItems(pos *completionPosition, inv *completionInventory, path []string, d sqlparse.DDL) []editor.CompletionItem {
	cur := pos.cur
	refs := ddlColumns(inv, path, d)
	if cur.MemberAccess {
		if len(cur.Chain) != 1 {
			return nil
		}
		if len(refs) > 0 && refs[0].name == cur.Chain[0] {
			return sortItems(c.columnItems(refs, cur.Prefix, false))
		}
		if cur.Prefix == "" || !inv.schemas[cur.Chain[0]] {
			return nil
		}
		return sortItems(nil, c.routineItems(inv, path, cur.Chain[0], cur.Prefix, pos.next, pos.inQuote)...)
	}
	names := c.columnItems(refs, cur.Prefix, false)
	var routines []editor.CompletionItem
	if cur.Prefix != "" {
		routines = c.routineItems(inv, path, "", cur.Prefix, pos.next, pos.inQuote)
		names = append(names, c.schemaItems(inv, cur.Prefix)...)
	}
	names = append(c.keywordItems(valueKeywords, cur.Prefix, false), sortItems(names, routines...)...)
	if call, ok := sqlparse.CallAt(pos.before, pos.after); ok {
		args, only := c.argumentItems(inv, path, call, cur.Prefix, pos.inQuote)
		if only {
			return args
		}
		return mergeArgumentItems(args, names)
	}
	return names
}

// typePlaceItems is the types where one is named, a schema's after its dot.
func (c *sqlCompletion) typePlaceItems(pos *completionPosition, inv *completionInventory, path []string) []editor.CompletionItem {
	schema := ""
	if pos.cur.MemberAccess {
		if len(pos.cur.Chain) != 1 {
			return nil
		}
		schema = pos.cur.Chain[0]
	}
	return c.typeItems(inv, path, schema, pos.cur.Prefix, pos.inQuote)
}

// relationColumnItems is COMMENT ON COLUMN's: relations, and after one's dot its
// columns, beside a schema's relations when both have the name.
func (c *sqlCompletion) relationColumnItems(pos *completionPosition, inv *completionInventory, path []string, d sqlparse.DDL) []editor.CompletionItem {
	chain := pos.cur.Chain
	var rel *pgmo.CatalogRelation
	switch {
	case !pos.cur.MemberAccess:
		return c.ddlObjectItems(pos, inv, path, d)
	case len(chain) == 1:
		rel = inv.relation(path, "", chain[0])
	case len(chain) == 2:
		rel = inv.relation(path, chain[0], chain[1])
	}
	var items []editor.CompletionItem
	if rel != nil {
		items = c.columnItems([]resolvedRef{{cols: catalogColumns(rel.Columns)}}, pos.cur.Prefix, false)
	}
	if len(chain) == 1 {
		items = append(items, c.ddlObjectItems(pos, inv, path, d)...)
	}
	return sortItems(items)
}

// relationKinds are sqlparse's kinds of the catalog's.
var relationKinds = map[string]sqlparse.DDLKind{
	"table": sqlparse.DDLTable, "partitioned table": sqlparse.DDLPartitioned, "view": sqlparse.DDLView,
	"materialized view": sqlparse.DDLMaterializedView, "foreign table": sqlparse.DDLForeignTable,
}

// routineOf reports whether r is one of kinds.
func routineOf(r *pgmo.CatalogRoutine, kinds sqlparse.DDLKind) bool {
	switch r.Kind {
	case "procedure":
		return kinds&sqlparse.DDLProcedure != 0
	case "aggregate":
		return kinds&sqlparse.DDLAggregate != 0
	}
	return kinds&sqlparse.DDLFunction != 0 ||
		kinds&sqlparse.DDLTriggerFunction != 0 && r.Returns == "trigger" && len(r.Arguments) == 0
}

// ddlObjectItems is the objects of d's kinds, in the typed schema or those a
// bare name finds, the user's others schema-qualified. The server's own are left
// out where they cannot be meant, but after their schema's name.
func (c *sqlCompletion) ddlObjectItems(pos *completionPosition, inv *completionInventory, path []string, d sqlparse.DDL) []editor.CompletionItem {
	prefix, schema := pos.cur.Prefix, ""
	if pos.cur.MemberAccess {
		if len(pos.cur.Chain) != 1 || !inv.schemas[pos.cur.Chain[0]] || d.Kinds == sqlparse.DDLSchema {
			return nil
		}
		schema = pos.cur.Chain[0]
	}
	pl := strings.ToLower(prefix)
	offered := func(s string) bool { return schema != "" || d.System || !pgmo.IsSystemSchema(s) }

	var items []editor.CompletionItem
	for i := range inv.catalog.Relations {
		r := &inv.catalog.Relations[i]
		if relationKinds[r.Kind]&d.Kinds == 0 || !offered(r.Schema) {
			continue
		}
		items = c.appendObject(items, objectName{schema, r.Schema, r.Name}, inv.relationVisible(path, r), pl, r.Kind, relationNodeType(r.Kind))
	}
	if d.Kinds&(sqlparse.DDLDataType|sqlparse.DDLDomain) != 0 {
		for i := range inv.catalog.Types {
			t := &inv.catalog.Types[i]
			kind, detail := sqlparse.DDLDataType, "type"
			if t.Domain {
				kind, detail = sqlparse.DDLDomain, "domain"
			}
			if d.Kinds&kind != 0 && offered(t.Schema) {
				items = c.appendObject(items, objectName{schema, t.Schema, t.Name}, inv.typeVisible(path, t), pl, detail, NodeDataType)
			}
		}
	}
	items = append(items, c.sequenceAndIndexItems(inv, path, schema, pl, d, offered)...)
	// A schema is the object, or what qualifies one.
	if schema == "" {
		for _, it := range c.schemaItems(inv, prefix) {
			if offered(it.Label) && (prefix != "" || d.Kinds&sqlparse.DDLSchema != 0) {
				items = append(items, it)
			}
		}
	}
	var routines []editor.CompletionItem
	const callable = sqlparse.DDLFunction | sqlparse.DDLProcedure | sqlparse.DDLAggregate | sqlparse.DDLTriggerFunction
	if d.Kinds&callable != 0 {
		routines = c.ddlRoutineItems(pos, inv, path, schema, d, offered)
	}
	return sortItems(items, routines...)
}

// objectName is an object's name, asked for in the schema typed ("" for none).
type objectName struct{ typed, schema, name string }

// appendObject adds the object when it matches pl (lower case): its bare name
// when visible or after its schema, qualified otherwise, a system one never.
func (c *sqlCompletion) appendObject(items []editor.CompletionItem, n objectName, visible bool, pl, detail string, node NodeType) []editor.CompletionItem {
	ok, partial := nameMatch(n.name, pl)
	if !ok || n.typed != "" && n.typed != n.schema {
		return items
	}
	it := editor.CompletionItem{Text: pgsql.QuoteIdent(n.name), Label: n.name, Detail: detail, Icon: c.icon(node), Partial: partial}
	if n.typed == "" && !visible {
		if pgmo.IsSystemSchema(n.schema) {
			return items
		}
		it.Text, it.Label = pgsql.QualifiedName(n.schema, n.name), n.schema+"."+n.name
	}
	return append(items, it)
}

// ddlRoutineItems is the routines of d's kinds matching what is typed. One the
// name alone does not tell from the others is written with its argument types,
// an aggregate always unless d takes functions too: the server requires them.
func (c *sqlCompletion) ddlRoutineItems(pos *completionPosition, inv *completionInventory, path []string, schema string, d sqlparse.DDL, offered func(string) bool) []editor.CompletionItem {
	pl := strings.ToLower(pos.cur.Prefix)
	trigger := d.Kinds&sqlparse.DDLTriggerFunction != 0
	// Where the server looks a function up by its name alone it counts the
	// aggregates too (checked on pg15, pg18 and pg19).
	counted := d.Kinds
	if counted&sqlparse.DDLFunction != 0 {
		counted |= sqlparse.DDLAggregate
	}
	var items []editor.CompletionItem
	for i := range inv.catalog.Routines {
		r := &inv.catalog.Routines[i]
		if !routineOf(r, d.Kinds) || !offered(r.Schema) {
			continue
		}
		if ok, _ := nameMatch(r.Name, pl); !ok {
			continue
		}
		visible := inv.routineVisible(path, r)
		n := len(items)
		items = c.appendObject(items, objectName{schema, r.Schema, r.Name}, visible, pl, routineDetail(r), NodeFunction)
		if len(items) == n {
			continue
		}
		it := &items[n]
		if r.Kind == "procedure" {
			it.Icon = c.icon(NodeProcedure)
		}
		same := path
		if schema != "" || !visible {
			same = []string{r.Schema}
		}
		switch {
		case pos.next == '(':
			it.Detail = r.Kind // one row for them all
		case trigger:
			it.Text += "()"
		case d.Kinds == sqlparse.DDLAggregate, len(inv.named(same, r.Name, counted)) > 1:
			sig := signature(r, d.Kinds)
			it.Text += "(" + sig + ")"
			it.Label += "(" + sig + ")"
		}
	}
	return items
}

// signatureItems is the argument lists of the routines called d.Table, right
// after the '('.
func (c *sqlCompletion) signatureItems(pos *completionPosition, inv *completionInventory, path []string, d sqlparse.DDL) []editor.CompletionItem {
	if pos.inQuote {
		return nil
	}
	if d.Table.Schema != "" {
		path = []string{d.Table.Schema}
	}
	var items []editor.CompletionItem
	for _, r := range inv.named(path, d.Table.Name, d.Kinds) {
		sig := signature(r, d.Kinds)
		if !strings.HasPrefix(strings.ToLower(sig), strings.ToLower(pos.cur.Prefix)) {
			continue
		}
		it := editor.CompletionItem{Text: sig, Label: sig, Detail: routineDetail(r), Icon: c.icon(NodeFunction)}
		if sig == "" {
			it.Label = "no arguments"
		}
		if pos.next != ')' {
			it.Text += ")"
		}
		if it.Text != "" {
			items = append(items, it)
		}
	}
	return items
}

// signature is the argument types that name r in a DROP, ALTER or GRANT. A
// procedure's OUT ones are part of it, marked: without the word the server may
// read another overload's. An aggregate of no arguments is (*) after AGGREGATE,
// () after FUNCTION and ROUTINE, which refuse the other.
func signature(r *pgmo.CatalogRoutine, kinds sqlparse.DDLKind) string {
	var types []string
	for _, a := range r.Arguments {
		switch {
		case a.Mode == pgmo.ArgumentOut && r.Kind == "procedure":
			types = append(types, "OUT "+a.Type)
		case a.Mode.IsInput():
			types = append(types, a.Type)
		}
	}
	if len(types) == 0 && kinds == sqlparse.DDLAggregate {
		return "*"
	}
	return strings.Join(types, ", ")
}

// named is the routines of kinds called name that path's schemas have, those an
// earlier schema hides left out.
func (inv *completionInventory) named(path []string, name string, kinds sqlparse.DDLKind) []*pgmo.CatalogRoutine {
	var out []*pgmo.CatalogRoutine
	for _, s := range path {
		for _, r := range inv.routines[s][name] {
			if routineOf(r, kinds) && !slices.ContainsFunc(out, func(o *pgmo.CatalogRoutine) bool { return sameInputs(o, r) }) {
				out = append(out, r)
			}
		}
	}
	return out
}

// routineVisible reports whether r's name and argument types find r through
// path.
func (inv *completionInventory) routineVisible(path []string, r *pgmo.CatalogRoutine) bool {
	for _, s := range path {
		for _, o := range inv.routines[s][r.Name] {
			if o == r {
				return true
			}
			if sameInputs(o, r) {
				return false
			}
		}
	}
	return false
}

// sameInputs reports whether a and b take the same types: of two such on the
// path only the first is found.
func sameInputs(a, b *pgmo.CatalogRoutine) bool {
	inputs := func(r *pgmo.CatalogRoutine) []string {
		var types []string
		for _, arg := range r.Arguments {
			if arg.Mode.IsInput() {
				types = append(types, arg.Type)
			}
		}
		return types
	}
	return slices.Equal(inputs(a), inputs(b))
}

// typeVisible reports whether a bare name finds t through path.
func (inv *completionInventory) typeVisible(path []string, t *pgmo.CatalogType) bool {
	for _, s := range path {
		if o := inv.types[s][t.Name]; o != nil {
			return o == t
		}
	}
	return false
}
