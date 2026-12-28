package sqlparse

import "slices"

// output_names.go finds where ORDER BY, GROUP BY and DISTINCT ON take a select
// list's own names. Checked on pg15 and pg19:
//
//   - only as a whole item, extra parentheses aside: "ORDER BY total + 1" reads
//     the relations' columns alone;
//   - in GROUP BY also within "(a, b)", ROLLUP, CUBE and GROUPING SETS;
//   - in DISTINCT ON not within "((a, b))", a row;
//   - not in a window's or an aggregate's ORDER BY;
//   - after a set operation ORDER BY takes nothing but the first branch's names;
//   - "(SELECT ...) ORDER BY" sorts as the query in the parentheses would.

// OutputNames is the select list whose names an ORDER BY, GROUP BY or DISTINCT
// ON item can be.
type OutputNames struct {
	Query *Query
	// Only reports that no other name fits: the ORDER BY of a set operation.
	Only bool
	// Grouping is a GROUP BY's item, which cannot be an aggregate or a window
	// function.
	Grouping bool
}

// outputAt is what an item starting after tokens (q's, up to the cursor) can
// name of a select list, or nil.
func (q *Query) outputAt(tokens []Token) *OutputNames {
	switch itemClause(tokens) {
	case "GROUP":
		return &OutputNames{Query: q, Grouping: true}
	case "DISTINCT":
		return &OutputNames{Query: q}
	case "ORDER":
		if q.chained != nil {
			return &OutputNames{Query: q.chained.unwrapped(), Only: true}
		}
		inner := q.unwrapped()
		return &OutputNames{Query: inner, Only: slices.ContainsFunc(inner.Subqueries, func(s *Query) bool { return s.chained != nil })}
	}
	return nil
}

// unwrapped is the query in q's parentheses when q is nothing else:
// "(SELECT ...) ORDER BY".
func (q *Query) unwrapped() *Query {
	for q.Select == nil && !q.Values && len(q.From) == 0 && len(q.Subqueries) > 0 && !q.Subqueries[0].branch {
		q = q.Subqueries[0]
	}
	return q
}

// itemClause is "ORDER", "GROUP" or "DISTINCT" (its ON) when a whole item of a
// query's own such clause starts after tokens, else "".
func itemClause(tokens []Token) string {
	is := func(i int, word string) bool {
		return i >= 0 && tokens[i].Kind == TokenKeyword && tokens[i].Text == word
	}
	distinctOn := func(i int) bool { return is(i, "ON") && is(i-1, "DISTINCT") && is(i-2, "SELECT") }
	grouping := false // inside what only GROUP BY has
	i := len(tokens) - 1
	for i >= 0 {
		switch {
		case tokens[i].Kind == TokenParenOpen:
			i--
			if i >= 0 && (identFold(tokens[i], "rollup") || identFold(tokens[i], "cube")) {
				i, grouping = i-1, true
			} else if i >= 1 && identFold(tokens[i], "sets") && identFold(tokens[i-1], "grouping") {
				i, grouping = i-2, true
			}
		case tokens[i].Kind == TokenComma:
			i = listStart(tokens[:i])
			if i >= 0 && tokens[i].Kind == TokenParenOpen && !distinctOn(i-1) {
				grouping = true
			}
		case distinctOn(i) && i+1 < len(tokens) && !grouping:
			return "DISTINCT"
		case is(i, "BY"), (is(i, "ALL") || is(i, "DISTINCT")) && is(i-1, "BY") && is(i-2, "GROUP"):
			if !is(i, "BY") {
				i--
			}
			switch {
			case firstOpen(tokens[:i]) >= 0: // a window's or an aggregate's
			case is(i-1, "GROUP"):
				return "GROUP"
			case is(i-1, "ORDER") && !grouping:
				return "ORDER"
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

// listStart is the index of the BY or '(' that opened the list tokens are in,
// or -1.
func listStart(tokens []Token) int {
	depth := 0
	for i, t := range slices.Backward(tokens) {
		switch {
		case t.Kind == TokenParenClose, t.Kind == TokenOther && t.Text == "]":
			depth++
		case t.Kind == TokenOther && t.Text == "[":
			if depth == 0 {
				return -1
			}
			depth--
		case t.Kind == TokenParenOpen:
			if depth == 0 {
				return i
			}
			depth--
		case depth > 0 || t.Kind != TokenKeyword:
		case t.Text == "BY":
			return i
		case fromEnders[t.Text]:
			return -1 // another clause's list
		}
	}
	return -1
}
