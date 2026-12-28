package tui

import (
	"slices"
	"strings"

	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/controls/editor"
)

// completion_output_names.go offers a select list's own names where ORDER BY,
// GROUP BY and DISTINCT ON take them (sqlparse.OutputNames).

// resultItems is the names of a set operation's result, all its ORDER BY takes.
// ok is false when that is not where the cursor is, or none could be read.
func (c *sqlCompletion) resultItems(pos *completionPosition, r resolver) (items []editor.CompletionItem, ok bool) {
	out := pos.scope.Output
	if out == nil || !out.Only {
		return nil, false
	}
	cols := slices.DeleteFunc(r.queryColumns(out.Query, r.ctes, 0), func(col completionColumn) bool {
		return col.name == "" || col.guess
	})
	if len(cols) == 0 {
		return nil, false
	}
	return sortItems(c.columnItems([]resolvedRef{{cols: cols}}, pos.cur.Prefix, false)), true
}

// aliasItems is the select list's aliases the item at the cursor can be, less
// those refs already offer a column of the same name for.
func (c *sqlCompletion) aliasItems(pos *completionPosition, r resolver, refs []resolvedRef) []editor.CompletionItem {
	out := pos.scope.Output
	if out == nil || out.Only {
		return nil
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		for _, col := range ref.cols {
			seen[col.name] = true
		}
	}
	pl := strings.ToLower(pos.cur.Prefix)
	var items []editor.CompletionItem
	for _, it := range out.Query.Select {
		if it.Alias == "" || it.Guess || seen[it.Alias] || out.Grouping && aggregates(pos, r, out.Query, it) {
			continue
		}
		seen[it.Alias] = true
		if ok, partial := nameMatch(it.Alias, pl); ok {
			items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(it.Alias), Label: it.Alias, Detail: detailAlias,
				Icon: c.icon(NodeColumn), Partial: partial})
		}
	}
	return items
}

// aggregates reports whether it, an item of q's select list, calls an aggregate
// or a window function of q's own: one in a subquery is that query's.
func aggregates(pos *completionPosition, r resolver, q *sqlparse.Query, it sqlparse.SelectItem) bool {
	toks := pos.before
	for i, t := range toks {
		if t.Start < it.Start || t.End > it.End || t.Kind != sqlparse.TokenIdent ||
			i+1 == len(toks) || toks[i+1].Kind != sqlparse.TokenParenOpen || q.InSubquery(t.Start) {
			continue
		}
		schema := ""
		if i >= 2 && toks[i-1].Kind == sqlparse.TokenDot {
			schema = toks[i-2].Text
		}
		for _, o := range r.inv.routine(r.path, schema, t.Text) {
			if o.Kind == "aggregate" || o.Kind == "window" {
				return true
			}
		}
	}
	return false
}
