package tui

import (
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/controls/editor"
)

// completion_expand.go writes out the columns a list stands for: a "*" or "o.*"
// right before the cursor, and an INSERT's column list still empty. All of them
// or nothing: a relation that cannot be resolved, or a name the server would
// call ambiguous, offers no expansion. The rules were checked on pg15 and pg18.

const labelAllColumns = "all columns"

// allColumnsItem inserts names. It is Soft: a popup left open while the "*" was
// typed must not take the Enter after it.
func (c *sqlCompletion) allColumnsItem(names []string) editor.CompletionItem {
	detail := "1 column"
	if len(names) != 1 {
		detail = strconv.Itoa(len(names)) + " columns"
	}
	return editor.CompletionItem{Text: strings.Join(names, ", "), Label: labelAllColumns, Detail: detail, Icon: c.icon(NodeColumn), Soft: true}
}

// starItems is the columns pos.star stands for, or nothing.
func (c *sqlCompletion) starItems(pos *completionPosition, inv *completionInventory, path []string) []editor.CompletionItem {
	if pos.scope.Query == nil {
		return nil
	}
	var names []string
	if len(pos.star.Qualifier) == 0 {
		names = bareStarNames(resolver{inv: inv, path: path, ctes: pos.scope.CTEs}, pos.scope.Query)
	} else {
		names = qualifiedStarNames(pos, inv, path)
	}
	if len(names) == 0 {
		return nil
	}
	return []editor.CompletionItem{c.allColumnsItem(names)}
}

// starColumn is one column of a query's "*": of its From's item ref, or, ref
// being mergedColumn, the one a join's USING makes of two.
type starColumn struct {
	completionColumn
	ref int
}

const mergedColumn = -1

// starColumns is what "*" yields in q, in the server's order; refs are q's From,
// resolved. A join's USING columns come once, ahead of the rest of its sides.
func starColumns(q *sqlparse.Query, refs []resolvedRef) []starColumn {
	groups := make([][]starColumn, len(refs))
	for i, ref := range refs {
		for _, col := range inStar(ref.cols) {
			groups[i] = append(groups[i], starColumn{col, i})
		}
		if len(ref.cols) == 0 {
			groups[i] = []starColumn{{completionColumn{unread: true}, i}}
		}
	}
	for _, j := range q.MergedJoins() {
		left, right := slices.Concat(groups[j.Left:j.Right]...), slices.Concat(groups[j.Right:j.End]...)
		var merged []starColumn
		for _, name := range j.Columns {
			called := func(col starColumn) bool { return col.name == name }
			l, r := slices.IndexFunc(left, called), slices.IndexFunc(right, called)
			if l < 0 || r < 0 {
				merged = append(merged, starColumn{completionColumn{name: name, unread: true}, mergedColumn})
				continue
			}
			merged = append(merged, starColumn{left[l].completionColumn, mergedColumn})
			left, right = slices.Delete(left, l, l+1), slices.Delete(right, r, r+1)
		}
		clear(groups[j.Left:j.End])
		groups[j.Left] = slices.Concat(merged, left, right)
	}
	if q.Merge && q.Target >= 0 {
		groups = slices.Concat(groups[:q.Target], groups[q.Target+1:], groups[q.Target:q.Target+1])
	}
	out := slices.Concat(groups...)
	if q.StarUnread {
		out = append(out, starColumn{completionColumn{unread: true}, mergedColumn})
	}
	return out
}

// known reports whether col is one column of a name the server gives it too.
func (col completionColumn) known() bool { return col.name != "" && !col.guess && !col.unread }

// bareStarNames is the columns "*" yields in q as its select list can name
// them, each by its relation when q reads several; nil when one cannot be.
func bareStarNames(r resolver, q *sqlparse.Query) []string {
	refs := make([]resolvedRef, len(q.From))
	uses := map[string]int{}
	for i, ref := range q.From {
		refs[i] = resolvedRef{name: ref.RefName(), cols: r.starRefColumns(q, ref, 0)}
		uses[refs[i].name]++
	}
	cols := starColumns(q, refs)
	count := map[string]int{}
	for _, col := range cols {
		count[col.name]++
	}
	var names []string
	for _, col := range cols {
		if !col.known() {
			return nil
		}
		name := pgsql.QuoteIdent(col.name)
		if len(refs) == 1 || col.ref == mergedColumn {
			if count[col.name] > 1 {
				return nil
			}
		} else {
			ref := refs[col.ref].name
			if ref == "" || uses[ref] > 1 {
				return nil
			}
			name = pgsql.QuoteIdent(ref) + "." + name
		}
		if slices.Contains(names, name) {
			return nil
		}
		names = append(names, name)
	}
	return names
}

// qualifiedStarNames is the columns of the relation pos.star's qualifier names,
// the qualifier repeated as typed; the first has it already.
func qualifiedStarNames(pos *completionPosition, inv *completionInventory, path []string) []string {
	var cols []completionColumn
	parts := pos.star.Qualifier
	for _, s := range append([]sqlparse.Scope{pos.scope}, pos.scope.Outer...) {
		r := resolver{inv: inv, path: path, ctes: s.CTEs}
		var found []sqlparse.FromRef
		for _, ref := range s.Refs {
			switch {
			case len(parts) == 1 && ref.RefName() == parts[0].Text,
				len(parts) == 2 && ref.Alias == "" && !ref.Call && ref.Name == parts[1].Text && r.schemaOf(ref) == parts[0].Text:
				found = append(found, ref)
			}
		}
		if len(found) > 1 {
			return nil
		}
		if len(found) == 1 {
			cols = inStar(r.starRefColumns(s.Query, found[0], 0))
			break
		}
	}
	var qualifier strings.Builder
	for _, p := range parts {
		qualifier.WriteString(string(pos.buf[p.Start:p.End]))
		qualifier.WriteString(".")
	}
	var names []string
	for _, col := range cols {
		name := pgsql.QuoteIdent(col.name)
		if len(names) > 0 {
			name = qualifier.String() + name
		}
		if !col.known() || slices.ContainsFunc(cols[:len(names)], func(o completionColumn) bool { return o.name == col.name }) {
			return nil
		}
		names = append(names, name)
	}
	return names
}

// insertListItems is the columns an INSERT gives values to, where its column
// list is still empty: those of a table the server fills in itself, identity
// and generated ones, are left out. A view does not say which those are.
func (c *sqlCompletion) insertListItems(pos *completionPosition, inv *completionInventory, path []string) []editor.CompletionItem {
	n := len(pos.before)
	if !pos.scope.InsertColumns || pos.cur.Prefix != "" || pos.inQuote || n == 0 || pos.before[n-1].Kind != sqlparse.TokenParenOpen ||
		len(pos.after) > 0 && pos.after[0].Kind != sqlparse.TokenParenClose {
		return nil
	}
	target := pos.scope.Query.From[pos.scope.Query.Target]
	rel := inv.relation(path, target.Schema, target.Name)
	if rel == nil || rel.Kind != "table" && rel.Kind != "partitioned table" && rel.Kind != "foreign table" {
		return nil
	}
	var names []string
	for _, col := range rel.Columns {
		if col.Identity == pgmo.IdentityNone && col.Generated == pgmo.GeneratedNone {
			names = append(names, pgsql.QuoteIdent(col.Name))
		}
	}
	if len(names) == 0 {
		return nil
	}
	return []editor.CompletionItem{c.allColumnsItem(names)}
}
