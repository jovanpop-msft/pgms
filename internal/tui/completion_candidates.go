package tui

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/controls/editor"
)

// completion_candidates.go builds the popup's rows from the inventory:
// relations, schemas, routines, types, columns, references. Every inserted
// name goes through pgsql.QuoteIdent, so a name that needs quotes ("Order
// Lines", a mixed-case or keyword name) is inserted quoted and one that does
// not bare, unless the user typed the '"' (finishItems). A typed prefix matches case-insensitively anywhere in a name: at
// its start a full match, elsewhere a Partial one, sorted after.

// nameMatch reports whether name holds the typed prefix (lower-cased in pl),
// and whether only past its start (a Partial match). An empty pl matches all.
func nameMatch(name, pl string) (ok, partial bool) {
	i, ascii := indexLowerASCII(name, pl)
	if !ascii {
		i = strings.Index(strings.ToLower(name), pl)
	}
	return i >= 0, i > 0
}

// indexLowerASCII is strings.Index(strings.ToLower(name), pl) for an ASCII
// name, without building the lowered copy (gossms's, measured on a 50k-object
// catalog). ascii is false for a name holding any other byte.
func indexLowerASCII(name, pl string) (i int, ascii bool) {
	for k := range len(name) {
		if name[k] >= utf8.RuneSelf {
			return -1, false
		}
	}
	n := len(pl)
	for i = 0; i+n <= len(name); i++ {
		j := 0
		for ; j < n; j++ {
			c := name[i+j]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != pl[j] {
				break
			}
		}
		if j == n {
			return i, true
		}
	}
	return -1, true
}

// item details, which sortItems groups by.
const (
	detailSchema    = "schema"
	detailCTE       = "CTE"
	detailAlias     = "alias" // a select list's
	detailReference = "reference"
	detailKeyword   = "keyword"
	detailCondition = "condition" // a PL/pgSQL exception's
	detailValue     = "value"     // a configuration parameter's
	detailVariable  = "variable"  // its type after a colon
	detailParameter = "parameter" // its type after a colon
)

func (c *sqlCompletion) icon(t NodeType) rune { return objectIcon(t, c.app.cfg.IconStyle) }

// relationNodeType is the Object Explorer type a catalog relation kind draws
// as.
func relationNodeType(kind string) NodeType {
	switch kind {
	case "view":
		return NodeView
	case "materialized view":
		return NodeMaterializedView
	case "foreign table":
		return NodeForeignTable
	}
	return NodeTable
}

// relationItems is what a relation position offers: the visible CTEs, every
// relation a bare name finds through path, relations in the other user
// schemas inserted schema-qualified, and schemas. withRoutines adds the
// set-returning functions a FROM item can call.
func (c *sqlCompletion) relationItems(inv *completionInventory, path []string, ctes []sqlparse.CTE, prefix string, withRoutines bool) []editor.CompletionItem {
	pl := strings.ToLower(prefix)
	var items []editor.CompletionItem
	seen := map[string]bool{}
	for _, cte := range ctes {
		if seen[cte.Name] {
			continue
		}
		seen[cte.Name] = true
		if ok, partial := nameMatch(cte.Name, pl); ok {
			items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(cte.Name), Label: cte.Name, Detail: detailCTE,
				Icon: c.icon(NodeView), Partial: partial})
		}
	}
	for i := range inv.catalog.Relations {
		r := &inv.catalog.Relations[i]
		ok, partial := nameMatch(r.Name, pl)
		if !ok {
			continue
		}
		visible := inv.relationVisible(path, r)
		switch {
		case visible && !seen[r.Name]:
			items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(r.Name), Label: r.Name, Detail: r.Kind,
				Icon: c.icon(relationNodeType(r.Kind)), Partial: partial})
		case !pgmo.IsSystemSchema(r.Schema):
			// Shadowed, or in a schema off the path: only the qualified name
			// reaches it.
			label := r.Schema + "." + r.Name
			items = append(items, editor.CompletionItem{Text: pgsql.QualifiedName(r.Schema, r.Name), Label: label, Detail: r.Kind,
				Icon: c.icon(relationNodeType(r.Kind)), Partial: partial})
		}
	}
	if withRoutines && prefix != "" {
		items = append(items, c.sourceRoutineItems(inv, path, "", prefix)...)
	}
	items = append(items, c.schemaItems(inv, prefix)...)
	return items
}

// schemaRelationItems is schema's relations, after "schema.".
func (c *sqlCompletion) schemaRelationItems(inv *completionInventory, schema, prefix string) []editor.CompletionItem {
	pl := strings.ToLower(prefix)
	var items []editor.CompletionItem
	for _, r := range inv.relations[schema] {
		if ok, partial := nameMatch(r.Name, pl); ok {
			items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(r.Name), Label: r.Name, Detail: r.Kind,
				Icon: c.icon(relationNodeType(r.Kind)), Partial: partial})
		}
	}
	return items
}

// schemaItems is the schemas matching prefix, the TOAST and temporary ones
// already left out of the catalog.
func (c *sqlCompletion) schemaItems(inv *completionInventory, prefix string) []editor.CompletionItem {
	pl := strings.ToLower(prefix)
	var items []editor.CompletionItem
	for _, s := range inv.catalog.Schemas {
		if ok, partial := nameMatch(s, pl); ok {
			items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(s), Label: s, Detail: detailSchema,
				Icon: c.icon(NodeSchema), Partial: partial})
		}
	}
	return items
}

// routineItems is the functions, aggregates and window functions matching
// prefix: in schema, or (schema "") those a bare name finds through path,
// one row per name whatever its overloads. A call inserts "name()" with the
// cursor inside, or the bare name when next is already a '('; quoted is a name
// after a typed '"'.
func (c *sqlCompletion) routineItems(inv *completionInventory, path []string, schema, prefix string, next rune, quoted bool) []editor.CompletionItem {
	return c.routineItemsWhere(inv, path, schema, prefix, next, quoted, func(r *pgmo.CatalogRoutine) bool {
		return r.Kind != "procedure" && !internalResult[r.Returns]
	})
}

// sourceRoutineItems is the functions a FROM item can call usefully: those
// returning a set or a row (a scalar is legal there, but no one's intent).
func (c *sqlCompletion) sourceRoutineItems(inv *completionInventory, path []string, schema, prefix string) []editor.CompletionItem {
	return c.routineItemsWhere(inv, path, schema, prefix, 0, false, func(r *pgmo.CatalogRoutine) bool {
		return r.Kind == "function" && (r.ReturnsSet || len(r.Columns) > 0) && !internalResult[r.Returns]
	})
}

// internalResult are the pseudo-types a routine returns when it is the
// server's machinery (a handler, a support function, a trigger), never
// called from a query.
var internalResult = map[string]bool{
	"internal": true, "trigger": true, "event_trigger": true, "language_handler": true,
	"fdw_handler": true, "index_am_handler": true, "table_am_handler": true, "tsm_handler": true,
}

// routineItemsWhere is routineItems over the routines keep accepts: one row
// per name, the first overload keep accepts deciding its detail.
func (c *sqlCompletion) routineItemsWhere(inv *completionInventory, path []string, schema, prefix string, next rune, quoted bool, keep func(*pgmo.CatalogRoutine) bool) []editor.CompletionItem {
	pl := strings.ToLower(prefix)
	var items []editor.CompletionItem
	add := func(name string, overloads []*pgmo.CatalogRoutine) {
		i := slices.IndexFunc(overloads, keep)
		if i < 0 {
			return
		}
		r := overloads[i]
		ok, partial := nameMatch(name, pl)
		if !ok {
			return
		}
		node := NodeFunction
		if r.Kind == "procedure" {
			node = NodeProcedure
		}
		it := editor.CompletionItem{Text: routineCallName(r), Label: name, Detail: routineDetail(r),
			Icon: c.icon(node), Partial: partial}
		if next != '(' && (quoted || r.Kind == "procedure" || !sqlValueFunctions[r.Name]) {
			it.Text += "()"
			it.CursorOffset = -1
		}
		items = append(items, it)
	}
	if schema != "" {
		for name, overloads := range inv.routines[schema] {
			add(name, overloads)
		}
		return items
	}
	seen := map[string]bool{}
	for _, s := range path {
		for name, overloads := range inv.routines[s] {
			if !seen[name] {
				seen[name] = true
				add(name, overloads)
			}
		}
	}
	return items
}

// routineCallName is how a call names r. A built-in named by a keyword
// (left, substring, extract, current_user …) has grammar of its own and is
// written bare, as people do: quoting it would call the same function, but
// read oddly. Every other name goes through QuoteIdent.
func routineCallName(r *pgmo.CatalogRoutine) string {
	if r.Schema == "pg_catalog" && strings.Trim(r.Name, "abcdefghijklmnopqrstuvwxyz_") == "" {
		return r.Name
	}
	return pgsql.QuoteIdent(r.Name)
}

// sqlValueFunctions are the SQL-standard functions called without
// parentheses: "current_user()" is a syntax error (checked on pg15 and
// pg18). current_schema takes either form; the bare one is the usual. Quoted,
// each is an ordinary function that needs them: "current_user" is a column.
var sqlValueFunctions = map[string]bool{
	"current_user": true, "session_user": true, "system_user": true, "current_role": true,
	"user": true, "current_catalog": true, "current_schema": true,
}

// routineDetail is a routine's popup detail: its kind and what it returns.
func routineDetail(r *pgmo.CatalogRoutine) string {
	switch {
	case r.Kind != "function":
		return r.Kind
	case r.ReturnsSet:
		return "setof " + r.Returns
	}
	return r.Returns
}

// typeItems is the types a cast or column definition can name: those a bare
// name finds through path, or schema's after "schema.". After a typed '"'
// (quoted) the grammar's own spellings are left out: "integer" is no type.
func (c *sqlCompletion) typeItems(inv *completionInventory, path []string, schema, prefix string, quoted bool) []editor.CompletionItem {
	pl := strings.ToLower(prefix)
	var items []editor.CompletionItem
	seen := map[string]bool{}
	if schema != "" {
		path, quoted = []string{schema}, true // the grammar's spellings take no schema
	}
	for _, s := range path {
		for name, t := range inv.types[s] {
			if seen[name] {
				continue
			}
			seen[name] = true
			if ok, partial := nameMatch(name, pl); ok {
				detail := "type"
				if t.Domain {
					detail = "domain"
				}
				items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(name), Label: name, Detail: detail,
					Icon: c.icon(NodeDataType), Partial: partial})
			}
		}
	}
	// The SQL-standard spellings the server's grammar takes in place of the
	// catalog's internal names (integer for int4, varchar for character
	// varying …): what people type.
	for _, name := range sqlTypeNames {
		if quoted {
			break
		}
		if ok, partial := nameMatch(name, pl); ok && !seen[name] {
			items = append(items, editor.CompletionItem{Text: name, Label: name, Detail: "type",
				Icon: c.icon(NodeDataType), Partial: partial})
		}
	}
	return sortItems(items)
}

// sqlTypeNames are the type names the grammar spells as keywords rather than
// catalog names (gram.y's SimpleTypename), as format_type prints them.
var sqlTypeNames = []string{
	"bigint", "bit varying", "boolean", "character", "character varying", "date", "decimal",
	"double precision", "integer", "interval", "numeric", "real", "smallint",
	"time", "time with time zone", "timestamp", "timestamp with time zone", "varchar",
}

// completionColumn is one column a reference offers.
type completionColumn struct {
	name, typ string
	notNull   bool
	// guess reports a name the server may not give the column. unread is a
	// column standing for any number that could not be read; its name is "" or
	// one an alias's or CTE's list gave it.
	guess, unread bool
	// noStar is a column a "*" leaves out where it is read (Query.StarAdds).
	noStar bool
}

// catalogColumns converts a relation's catalog columns.
func catalogColumns(cols []pgmo.CatalogColumn) []completionColumn {
	return slicex.Map(cols, func(col pgmo.CatalogColumn) completionColumn {
		return completionColumn{name: col.Name, typ: col.Type, notNull: col.NotNull}
	})
}

// completionColumnDetail is a column's popup detail: its type, "not null" when it is,
// and with several references in scope the reference it comes from.
func completionColumnDetail(col completionColumn, ref string) string {
	d := col.typ
	if d == "" {
		d = "column"
	}
	if col.notNull {
		d += ", not null"
	}
	if ref != "" {
		d = ref + ": " + d
	}
	return d
}

// columnItems is the columns of refs matching prefix. With several refs a
// column two of them share is offered once per reference, each detail naming
// its reference (withRef).
func (c *sqlCompletion) columnItems(refs []resolvedRef, prefix string, withRef bool) []editor.CompletionItem {
	pl := strings.ToLower(prefix)
	var items []editor.CompletionItem
	for _, r := range refs {
		ref := ""
		if withRef {
			ref = r.name
		}
		for _, col := range r.cols {
			if col.name == "" {
				continue
			}
			if ok, partial := nameMatch(col.name, pl); ok {
				items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(col.name), Label: col.name,
					Detail: completionColumnDetail(col, ref), Icon: c.icon(NodeColumn), Partial: partial})
			}
		}
	}
	return items
}

// refItems is the references (aliases, relation names) in scope matching
// prefix: what "alias." starts with.
func (c *sqlCompletion) refItems(refs []resolvedRef, prefix string) []editor.CompletionItem {
	pl := strings.ToLower(prefix)
	var items []editor.CompletionItem
	for _, r := range refs {
		if r.name == "" {
			continue
		}
		if ok, partial := nameMatch(r.name, pl); ok {
			items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(r.name), Label: r.name, Detail: detailReference,
				Icon: c.icon(NodeTable), Partial: partial})
		}
	}
	return items
}

// sortItems orders a popup of items and routines: full matches before partial
// ones, then columns, a PL/pgSQL body's variables, references, relations and CTEs, routines and types,
// schemas; by label within each. Duplicate rows (the same text and detail)
// are dropped.
//
// routines come apart because nothing in the row tells one from a column when
// it inserts no parentheses (a '(' already follows, or current_user): its
// detail is a type name too, and "su|(x)" then led with sum_all, not sum.
func sortItems(items []editor.CompletionItem, routines ...editor.CompletionItem) []editor.CompletionItem {
	const routineGroup = 6
	group := func(it *editor.CompletionItem) int {
		switch {
		case it.Placeholder:
			return 9
		case it.Detail == detailKeyword:
			return 0
		case strings.HasPrefix(it.Detail, detailVariable), strings.HasPrefix(it.Detail, detailParameter):
			return 2
		case it.Detail == detailReference:
			return 3
		case it.Detail == detailCTE, it.Detail == "table", it.Detail == "partitioned table", it.Detail == "view",
			it.Detail == "materialized view", it.Detail == "foreign table":
			if strings.Contains(it.Label, ".") {
				return 5
			}
			return 4
		case it.Detail == detailSchema:
			return 7
		case it.CursorOffset != 0 || it.Detail == "type" || it.Detail == "domain" || strings.HasSuffix(it.Detail, "function") ||
			it.Detail == "aggregate":
			return routineGroup
		}
		return 1 // columns
	}
	// The keys are sorted, not the items: an item is large to swap, and a
	// label lowered in the comparison is lowered some 2·log n times.
	type ranked struct {
		label   string // lowered
		at      int    // in all, which breaks ties: stable without SortStableFunc's cost
		group   int
		partial bool
	}
	all := slices.Concat(items, routines)
	keys := make([]ranked, len(all))
	for i := range all {
		it := &all[i]
		k := ranked{label: strings.ToLower(it.Label), at: i, group: routineGroup, partial: it.Partial}
		if i < len(items) {
			k.group = group(it)
		}
		keys[i] = k
	}
	slices.SortFunc(keys, func(a, b ranked) int {
		if a.partial != b.partial {
			return boolRank(a.partial) - boolRank(b.partial)
		}
		if a.group != b.group {
			return a.group - b.group
		}
		if c := strings.Compare(a.label, b.label); c != 0 {
			return c
		}
		return a.at - b.at
	})
	sorted := slicex.Map(keys, func(k ranked) editor.CompletionItem { return all[k.at] })
	return slices.CompactFunc(sorted, func(a, b editor.CompletionItem) bool {
		return a.Text == b.Text && a.Detail == b.Detail && a.Label == b.Label
	})
}

// softenExactMatches marks Soft every name the typed span already spells:
// committing it would change nothing, so Enter after a name typed in full
// ("FROM orders⏎") breaks the line rather than swallow the key, as does a
// bare name the candidate would only qualify. Keywords stay
// as they are: a fully typed one still commits, upper-cased, with its space.
func softenExactMatches(items []editor.CompletionItem, pos *completionPosition) {
	typed := string(pos.buf[pos.cur.ReplaceFrom:min(pos.upTo+pos.replaceAfter, len(pos.buf))])
	if typed == "" {
		return
	}
	folded := pgsql.FoldIdent(typed)
	for i := range items {
		it := &items[i]
		if it.Detail == detailKeyword || it.Placeholder || it.CursorOffset != 0 {
			continue
		}
		if it.Text == typed || folded == pgsql.FoldIdent(it.Text) || qualifiesTyped(folded, it.Text) {
			it.Soft = true
		}
	}
}

// qualifiesTyped reports whether text is the typed name with a qualifier added
// in front ("sales.leads" for "leads"), folded being that name as FoldIdent
// gives it: a relation off the search_path inserts its schema-qualified name,
// and a name typed in full still must not swallow Enter just because the commit
// would add the schema (gossms fa9d965). text's own last part is compared, as a
// quoted name is longer than its folded form.
func qualifiesTyped(folded, text string) bool {
	dot, quoted := -1, false
	for i := range len(text) {
		switch text[i] {
		case '"':
			quoted = !quoted
		case '.':
			if !quoted {
				dot = i
			}
		}
	}
	return dot > 0 && folded == pgsql.FoldIdent(text[dot+1:])
}
