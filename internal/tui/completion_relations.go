package tui

import (
	"fmt"
	"slices"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/tui/sqlparse"
)

// completion_relations.go resolves a statement's references to the columns
// they offer: a relation through the search_path (or its schema), a CTE by
// name ahead of any relation (PostgreSQL's order: a WITH name hides a table),
// a derived table or CTE body from its select list, a function in FROM from
// its result columns, and an alias's column list over any of them.

// maxRelationDepth caps how deep a CTE or derived table's columns are
// followed through others, so a recursive CTE (or a cycle typed by mistake)
// ends.
const maxRelationDepth = 8

// resolvedRef is one reference in scope: the name it is reached by and its
// columns.
type resolvedRef struct {
	name string
	cols []completionColumn
}

// resolver resolves references against one query level's visible CTEs.
type resolver struct {
	inv  *completionInventory
	path []string
	ctes []sqlparse.CTE
}

// scopeRefs resolves refs, each to its name and columns.
func (r resolver) scopeRefs(refs []sqlparse.FromRef) []resolvedRef {
	out := make([]resolvedRef, 0, len(refs))
	for _, ref := range refs {
		name := ref.RefName()
		if name == "" && ref.Derived == nil && !ref.Call {
			continue
		}
		out = append(out, resolvedRef{name: name, cols: r.refColumns(ref, 0)})
	}
	return out
}

// sharedColumns is the columns both sides of a join have, each once: what its
// USING list can name.
func (r resolver) sharedColumns(sides *sqlparse.JoinSides) []completionColumn {
	right := map[string]bool{}
	for _, ref := range r.scopeRefs(sides.Right) {
		for _, col := range ref.cols {
			right[col.name] = true
		}
	}
	var cols []completionColumn
	for _, ref := range r.scopeRefs(sides.Left) {
		for _, col := range ref.cols {
			if right[col.name] {
				right[col.name] = false // offered
				cols = append(cols, col)
			}
		}
	}
	return cols
}

// unreadColumns is the columns of what cannot be resolved.
func unreadColumns() []completionColumn { return []completionColumn{{unread: true}} }

// refColumns is the columns ref offers, renamed by its alias list.
func (r resolver) refColumns(ref sqlparse.FromRef, depth int) []completionColumn {
	if depth >= maxRelationDepth {
		return unreadColumns()
	}
	var cols []completionColumn
	switch {
	case ref.Derived != nil:
		cols = r.queryColumns(ref.Derived, r.ctes, depth+1)
	case ref.Call:
		routines := r.inv.routine(r.path, ref.Schema, ref.Name)
		if len(routines) > 0 {
			if rc := routines[0].Columns; len(rc) > 0 {
				cols = make([]completionColumn, len(rc))
				for i, col := range rc {
					cols[i] = completionColumn{name: col.Name, typ: col.Type}
				}
			} else if routines[0].Returns != "record" {
				// A scalar function in FROM is one column, named after the alias
				// (set below) or the function.
				cols = []completionColumn{{name: ref.Name, typ: routines[0].Returns}}
			}
			if len(cols) > 0 {
				cols[0].unread = polymorphicRow[routines[0].Returns] || !sameColumns(routines)
			}
		}
		if len(cols) == 0 && (len(routines) == 0 || len(ref.ColumnAliases) == 0) {
			cols = unreadColumns() // ROWS FROM, no function found, a record of no declared columns
		}
		if ref.Alias != "" && len(cols) == 1 && len(ref.ColumnAliases) == 0 && cols[0].name == ref.Name {
			cols[0].name = ref.Alias
		}
		if ref.Ordinality {
			cols = append(cols, completionColumn{name: "ordinality", typ: "bigint", notNull: true})
		}
	case ref.Schema == "" && !ref.IsTarget:
		if cte, ok := r.cte(ref.Name); ok {
			// The body resolves against every visible CTE, itself included (WITH
			// RECURSIVE); maxRelationDepth ends a self-reference.
			cols = r.cteColumns(cte, depth+1)
			break
		}
		fallthrough
	default:
		if rel := r.inv.relation(r.path, ref.Schema, ref.Name); rel != nil {
			cols = catalogColumns(rel.Columns)
		} else {
			cols = unreadColumns()
		}
	}
	return renameColumns(cols, ref.ColumnAliases)
}

// polymorphicRow are the result types that are a row of columns when the
// call's argument is one: jsonb_populate_record(NULL::orders, …).
var polymorphicRow = map[string]bool{"anyelement": true, "anynonarray": true, "anycompatible": true, "anycompatiblenonarray": true}

// sameColumns reports whether every overload yields columns of the same names,
// so that whichever the server picks they are known.
func sameColumns(routines []*pgmo.CatalogRoutine) bool {
	return !slices.ContainsFunc(routines[1:], func(o *pgmo.CatalogRoutine) bool {
		return (o.Returns == "record") != (routines[0].Returns == "record") ||
			!slices.EqualFunc(o.Columns, routines[0].Columns, func(a, b pgmo.CatalogColumn) bool { return a.Name == b.Name })
	})
}

// cte finds the visible CTE called name, innermost first.
func (r resolver) cte(name string) (sqlparse.CTE, bool) {
	for _, c := range r.ctes {
		if c.Name == name {
			return c, true
		}
	}
	return sqlparse.CTE{}, false
}

// cteColumns is a CTE's columns: its body's, renamed by its column list.
func (r resolver) cteColumns(cte sqlparse.CTE, depth int) []completionColumn {
	var cols []completionColumn
	if cte.Body != nil {
		cols = r.queryColumns(cte.Body, r.ctes, depth)
	}
	if len(cte.Columns) > 0 && len(cols) < len(cte.Columns) {
		// The list names columns the body's shape could not be read for.
		for len(cols) < len(cte.Columns) {
			cols = append(cols, completionColumn{unread: true})
		}
	}
	cols = renameColumns(cols, cte.Columns)
	for _, a := range cte.Added {
		cols = append(cols, completionColumn{name: a.Name, typ: a.Type, noStar: true})
	}
	return cols
}

// starRefColumns is refColumns with noStar as it stands for ref in q's From.
func (r resolver) starRefColumns(q *sqlparse.Query, ref sqlparse.FromRef, depth int) []completionColumn {
	cols := r.refColumns(ref, depth)
	if ref.Schema == "" && ref.Derived == nil && !ref.Call && q.StarAdds(ref.Name) {
		cols = slices.Clone(cols)
		for i := range cols {
			cols[i].noStar = false
		}
	}
	return cols
}

// inStar is the columns of cols a "*" yields.
func inStar(cols []completionColumn) []completionColumn {
	return slices.DeleteFunc(slices.Clone(cols), func(col completionColumn) bool { return col.noStar })
}

// queryColumns is what q yields: its select list (or RETURNING list), with a
// star expanded over its references, a named column typed from the
// reference it comes from, a VALUES list's column1, column2 ….
func (r resolver) queryColumns(q *sqlparse.Query, ctes []sqlparse.CTE, depth int) []completionColumn {
	if depth >= maxRelationDepth || q == nil {
		return unreadColumns()
	}
	if q.Values {
		cols := make([]completionColumn, q.ValuesWidth)
		for i := range cols {
			cols[i].name = fmt.Sprintf("column%d", i+1)
		}
		return cols
	}
	inner := resolver{inv: r.inv, path: r.path, ctes: append(append([]sqlparse.CTE{}, q.CTEs...), ctes...)}
	refs := slicex.Map(q.From, func(ref sqlparse.FromRef) resolvedRef {
		return resolvedRef{name: ref.RefName(), cols: inner.starRefColumns(q, ref, depth+1)}
	})
	var cols []completionColumn
	for _, it := range q.Select {
		switch {
		case it.Star && len(it.StarQual) == 0:
			for _, col := range starColumns(q, refs) {
				cols = append(cols, col.completionColumn)
			}
		case it.Star:
			i := slices.IndexFunc(refs, func(ref resolvedRef) bool { return ref.name == it.StarQual[len(it.StarQual)-1] })
			if i < 0 { // a correlated parent's, or a composite column
				cols = append(cols, unreadColumns()...)
				continue
			}
			cols = append(cols, inStar(refs[i].cols)...)
		default:
			col := completionColumn{name: it.OutputName(), guess: it.Guess}
			if it.Name != "" {
				col.typ = columnType(refs, it.Qualifier, it.Name)
			}
			cols = append(cols, col)
		}
	}
	return cols
}

// columnType is the type of column name in refs (in the one called
// qualifier, when given), or "" when no reference has it.
func columnType(refs []resolvedRef, qualifier, name string) string {
	for _, ref := range refs {
		if qualifier != "" && ref.name != qualifier {
			continue
		}
		for _, col := range ref.cols {
			if col.name == name {
				return col.typ
			}
		}
	}
	return ""
}

// renameColumns applies an alias column list: the first len(names) columns
// take its names, the rest keep theirs.
func renameColumns(cols []completionColumn, names []string) []completionColumn {
	if len(names) == 0 {
		return cols
	}
	out := append([]completionColumn{}, cols...)
	for i, n := range names {
		if i < len(out) {
			out[i].name, out[i].guess = n, false
		} else {
			out = append(out, completionColumn{name: n})
		}
	}
	return out
}

// schemaOf is the schema an unqualified relation reference resolves to, or
// "" for a CTE, a derived table or a name nothing finds.
func (r resolver) schemaOf(ref sqlparse.FromRef) string {
	if ref.Schema != "" {
		return ref.Schema
	}
	if _, ok := r.cte(ref.Name); ok && !ref.IsTarget || ref.Derived != nil {
		return ""
	}
	if rel := r.inv.relation(r.path, "", ref.Name); rel != nil {
		return rel.Schema
	}
	return ""
}
