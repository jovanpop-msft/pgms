package tui

import (
	"strings"

	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/controls/editor"
)

// completion_plpgsql.go is what a PL/pgSQL body adds to completion: the words
// its own statements take. sqlparse.PLStatement.Read tells where the cursor is
// and gives the SQL a statement runs, which completes as any other
// (completion_provider.go). Its own names are PLStatement.Variables', offered
// where an expression reads them and where a statement writes them.

// plpgsqlStatementKeywords start a statement anywhere in a block. No
// transaction's BEGIN or SAVEPOINT, and nothing that would return rows to no
// one: the server refuses them in a body.
var plpgsqlStatementKeywords = []string{
	"IF", "CASE", "LOOP", "WHILE", "FOR", "FOREACH", "EXIT", "CONTINUE", "RETURN", "RETURN NEXT", "RETURN QUERY",
	"RAISE", "RAISE NOTICE", "RAISE EXCEPTION", "PERFORM", "EXECUTE", "OPEN", "FETCH", "MOVE", "CLOSE",
	"GET DIAGNOSTICS", "ASSERT", "NULL", "BEGIN", "DECLARE",
	"SELECT", "INSERT INTO", "UPDATE", "DELETE FROM", "WITH", "MERGE INTO", "CALL", "COMMIT", "ROLLBACK",
	"CREATE", "ALTER", "DROP", "TRUNCATE", "COMMENT ON", "GRANT", "REVOKE", "ANALYZE",
	"REFRESH MATERIALIZED VIEW", "SET", "RESET", "LOCK TABLE", "NOTIFY",
}

// plpgsqlBlockKeywords also start one directly inside a block of that kind.
var plpgsqlBlockKeywords = map[sqlparse.PLBlock][]string{
	sqlparse.PLBegin:    {"END", "EXCEPTION"},
	sqlparse.PLHandlers: {"END", "WHEN"},
	sqlparse.PLIf:       {"END IF", "ELSIF", "ELSE"},
	sqlparse.PLCase:     {"END CASE", "WHEN", "ELSE"},
	sqlparse.PLLoop:     {"END LOOP"},
}

// plpgsqlQueryKeywords start a query run by RETURN QUERY or a cursor.
var plpgsqlQueryKeywords = []string{"SELECT", "WITH", "VALUES", "TABLE", "EXECUTE"}

// plpgsqlPlaceKeywords are the words of the places that take no others, and
// those that lead the ones of an expression (PLReturn, PLLoopSource).
var plpgsqlPlaceKeywords = map[sqlparse.PLPlace][]string{
	sqlparse.PLQuery:         plpgsqlQueryKeywords,
	sqlparse.PLReturn:        {"QUERY", "NEXT"},
	sqlparse.PLLoopSource:    {"SELECT", "WITH", "EXECUTE", "REVERSE"},
	sqlparse.PLLoopVariable:  {"IN"},
	sqlparse.PLArrayVariable: {"IN ARRAY", "SLICE"},
	sqlparse.PLRaise:         {"NOTICE", "EXCEPTION", "WARNING", "INFO", "LOG", "DEBUG"},
	sqlparse.PLExit:          {"WHEN"},
	sqlparse.PLCondition:     {"OTHERS", "SQLSTATE"},
	sqlparse.PLHandler:       {"OR", "THEN"},
	sqlparse.PLEnd:           {"IF", "LOOP", "CASE"},
}

// plpgsqlItems is candidates in a PL/pgSQL body.
func (c *sqlCompletion) plpgsqlItems(pos *completionPosition, inv *completionInventory) []editor.CompletionItem {
	cur, place := pos.cur, pos.pl.Place
	var items []editor.CompletionItem
	if !cur.MemberAccess && !cur.AfterCast {
		switch place {
		case sqlparse.PLStart:
			switch pos.plBlock {
			case sqlparse.PLNoBlock:
				return c.keywordItems([]string{"DECLARE", "BEGIN"}, cur.Prefix, false)
			case sqlparse.PLDeclare:
				return c.keywordItems([]string{"BEGIN"}, cur.Prefix, false) // or a new name
			}
			items = c.keywordItems(plpgsqlBlockKeywords[pos.plBlock], cur.Prefix, false)
			items = append(items, c.keywordItems(plpgsqlStatementKeywords, cur.Prefix, false)...)
			if cur.Prefix == "" {
				return items
			}
			return append(items, sortItems(c.variableItems(pos, sqlparse.PLVariable.Assignable))...)
		case sqlparse.PLTarget:
			return sortItems(c.variableItems(pos, sqlparse.PLVariable.Assignable))
		case sqlparse.PLLoopTarget:
			items = sortItems(c.variableItems(pos, sqlparse.PLVariable.Assignable))
			for i := range items {
				items[i].Soft = true // or a new name
			}
			return items
		case sqlparse.PLCursor:
			return sortItems(c.variableItems(pos, func(v sqlparse.PLVariable) bool { return v.Cursor }))
		case sqlparse.PLType:
			if !inv.ready() {
				return c.loadingItems(inv)
			}
			return c.typeItems(inv, c.searchPath(inv), "", cur.Prefix, pos.inQuote)
		case sqlparse.PLSQL:
			if pos.pl.Loop {
				afterRef := pos.scope.Clause == sqlparse.ClauseTable && afterReference(pos.before)
				items = c.keywordItems([]string{"LOOP"}, cur.Prefix, afterRef)
			}
		default:
			// EXIT and END are whole without what may follow them.
			all := place != sqlparse.PLExit && place != sqlparse.PLEnd && place != sqlparse.PLHandler
			items = c.keywordItems(plpgsqlPlaceKeywords[place], cur.Prefix, all)
			switch place {
			case sqlparse.PLCondition:
				items = append(items, conditionItems(inv, cur.Prefix)...)
			case sqlparse.PLRaise, sqlparse.PLRaiseCondition:
				// Mostly a format string follows: names only once one is started.
				if cur.Prefix != "" {
					items = append(items, c.keywordItems([]string{"SQLSTATE"}, cur.Prefix, false)...)
					items = append(items, conditionItems(inv, cur.Prefix)...)
				}
			}
		}
	}
	if cur.MemberAccess && (place == sqlparse.PLTarget || place == sqlparse.PLLoopTarget) {
		if len(cur.Chain) != 1 {
			return nil
		}
		v, ok := pos.variable(cur.Chain[0])
		switch {
		case !ok:
			return nil
		case !inv.ready():
			return c.loadingItems(inv)
		}
		return c.fieldItems(inv, c.searchPath(inv), v, cur.Prefix)
	}
	if pos.pl.Tokens == nil {
		return items
	}
	return append(items, c.sqlItems(pos, inv)...)
}

func anyVariable(sqlparse.PLVariable) bool { return true }

// variable is the body's own name called name at the cursor.
func (pos *completionPosition) variable(name string) (sqlparse.PLVariable, bool) {
	for _, v := range pos.vars {
		if v.Name == name {
			return v, true
		}
	}
	return sqlparse.PLVariable{}, false
}

// variableItems is the body's own names that keep takes, matching what is
// typed. PL/pgSQL's own are written as its documentation has them, NEW and
// TG_OP, but after a typed '"', which keeps the case.
func (c *sqlCompletion) variableItems(pos *completionPosition, keep func(sqlparse.PLVariable) bool) []editor.CompletionItem {
	pl := strings.ToLower(pos.cur.Prefix)
	var items []editor.CompletionItem
	for _, v := range pos.vars {
		ok, partial := nameMatch(v.Name, pl)
		if !ok || !keep(v) {
			continue
		}
		it := editor.CompletionItem{Text: pgsql.QuoteIdent(v.Name), Label: v.Name, Detail: detailVariable,
			Icon: c.icon(NodeColumn), Partial: partial}
		if v.Builtin && !pos.inQuote {
			it.Text = strings.ToUpper(v.Name)
			it.Label = it.Text
		}
		if v.Parameter {
			it.Detail = detailParameter
		}
		if v.Type != "" {
			it.Detail += ": " + v.Type
		}
		items = append(items, it)
	}
	return items
}

// fieldItems is the fields of v matching prefix: the columns of the relation
// its type is the row of. A plain record's, and NEW's, are not known.
func (c *sqlCompletion) fieldItems(inv *completionInventory, path []string, v sqlparse.PLVariable, prefix string) []editor.CompletionItem {
	n := len(v.Row)
	if n == 0 {
		return nil
	}
	schema, name := "", v.Row[n-1]
	if n > 1 {
		schema = v.Row[n-2]
	}
	if schema == "" && !v.RowType {
		// A type of the name ahead on the path is the one meant.
		for _, s := range path {
			if inv.types[s][name] != nil {
				return nil
			}
			if inv.relations[s][name] != nil {
				break
			}
		}
	}
	rel := inv.relation(path, schema, name)
	if rel == nil {
		return nil
	}
	return sortItems(c.columnItems([]resolvedRef{{name: v.Name, cols: catalogColumns(rel.Columns)}}, prefix, false))
}
