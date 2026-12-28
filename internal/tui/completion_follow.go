package tui

import (
	"slices"
	"strings"

	"github.com/radix29/pgms/internal/tui/sqlparse"
)

// completion_follow.go is the fixed words that follow a statement's leading
// keyword, a set operator, a WITH's list or a sort item, positions the clause
// analysis knows nothing about. Ported from gossms's completion_follow.go
// (ec33388) with PostgreSQL's words, each checked on pg15 and pg18.

var (
	// setOperandKeywords follow a set operator; EXCEPT and INTERSECT take ALL
	// and DISTINCT as UNION does.
	setOperandKeywords = append([]string{"ALL", "DISTINCT"}, queryKeywords...)
	// queryKeywords start a query that may not modify data.
	queryKeywords = []string{"SELECT", "VALUES", "TABLE"}
	// withBodyKeywords start the statement a WITH's list leads into.
	withBodyKeywords = []string{"SELECT", "INSERT INTO", "UPDATE", "DELETE FROM", "MERGE INTO", "VALUES", "TABLE"}
	// explainKeywords start the statement an EXPLAIN reports on.
	explainKeywords = append(append([]string{}, withBodyKeywords...), "WITH", "EXECUTE", "DECLARE",
		"CREATE TABLE", "CREATE MATERIALIZED VIEW", "REFRESH MATERIALIZED VIEW")

	nullsKeywords    = []string{"NULLS FIRST", "NULLS LAST"}
	sortTailKeywords = []string{"LIMIT", "OFFSET", "FETCH FIRST", "FOR UPDATE"}
)

// statementFinalWords end a statement, so nothing need follow them: fully
// typed, Enter after them breaks the line instead of adding a space.
var statementFinalWords = map[string]bool{"BEGIN": true, "END": true, "COMMIT": true, "ROLLBACK": true,
	"CHAIN": true, "EXIT": true, "CONTINUE": true,
	"TRANSACTION": true, "WORK": true, "SERIALIZABLE": true, "REPEATABLE READ": true, "READ": true,
	"READ COMMITTED": true, "COMMITTED": true, "READ UNCOMMITTED": true, "UNCOMMITTED": true,
	"READ ONLY": true, "ONLY": true, "READ WRITE": true, "WRITE": true, "DEFERRABLE": true, "NOT DEFERRABLE": true}

// statementFollowChoices is the words that go after tokens, a statement's up to
// the word being typed, when no name can. plpgsql leaves out what a PL/pgSQL
// body refuses. ok is false at any other position.
func statementFollowChoices(tokens []sqlparse.Token, prefix string, plpgsql bool) (choices []string, ok bool) {
	open, frame := innermostGroup(tokens)
	n := len(frame)
	if n == 0 {
		return nil, false
	}
	last := frame[n-1]
	named := n > 1 && (frame[n-2].Kind == sqlparse.TokenDot || wordIs(frame[n-2], "as")) // "a AS union"
	switch {
	case isSetOperator(last) && !named:
		return setOperandKeywords, true
	case n > 1 && (wordIs(last, "all") || wordIs(last, "distinct")) && isSetOperator(frame[n-2]):
		return queryKeywords, true
	}
	// A group is a statement's place only as a WITH's body, "a AS (".
	nested := open >= 0
	body := !nested || open > 0 && (wordIs(tokens[open-1], "as") || wordIs(tokens[open-1], "materialized"))
	if with := withListEnd(frame); with >= 0 {
		if body && (with == 0 || leadsExplain(frame[:with])) {
			return withBodyKeywords, true
		}
		return queryKeywords, true
	}
	if body && (n == 1 || leadsExplain(frame[:n-1]) || withListEnd(frame[:n-1]) == 0) {
		switch {
		case wordIs(last, "insert"), wordIs(last, "merge"):
			return []string{"INTO"}, true
		case wordIs(last, "delete"):
			return []string{"FROM"}, true
		}
	}
	if nested {
		return nil, false
	}
	switch {
	case leadsExplain(frame):
		choices = explainKeywords
		switch {
		case n == 1:
			choices = append([]string{"ANALYZE", "VERBOSE"}, choices...)
		case n == 2 && wordIs(last, "analyze"):
			choices = append([]string{"VERBOSE"}, choices...)
		}
		return choices, true
	case n == 1 && wordIs(last, "refresh"):
		return []string{"MATERIALIZED VIEW"}, true
	case n == 2 && wordIs(frame[0], "refresh") && wordIs(last, "materialized"):
		return []string{"VIEW"}, true
	}
	if !plpgsql {
		if words, whole, ok := sqlparse.TransactionModesAt(frame); ok {
			if whole && prefix != "" {
				words = append(words, statementKeywords...) // as after COMMIT
			}
			return words, true
		}
	}
	if !wordIs(frame[0], "commit") && !wordIs(frame[0], "rollback") {
		return nil, false
	}
	switch {
	case n == 1:
		choices = []string{"AND CHAIN", "AND NO CHAIN"}
		if !plpgsql {
			choices = append(choices, "PREPARED")
			if wordIs(last, "rollback") {
				choices = append(choices, "TO SAVEPOINT")
			}
		}
		if prefix != "" {
			// The next statement, with no ';' typed yet.
			choices = append(choices, statementKeywords...)
		}
		return choices, true
	case n == 2 && wordIs(last, "and"):
		return []string{"CHAIN", "NO CHAIN"}, true
	case n == 3 && wordIs(frame[1], "and") && wordIs(last, "no"):
		return []string{"CHAIN"}, true
	}
	return nil, false
}

// sortFollowChoices is the words after a finished item of an ORDER BY: its
// direction, its nulls, and in a query's own ORDER BY, not an aggregate's or a
// window's, the clauses that come next. Beside a started word an operator may
// still continue the item.
func sortFollowChoices(tokens []sqlparse.Token, prefix string) (choices []string, ok bool) {
	_, frame := innermostGroup(tokens)
	item, query := sortItemAt(frame)
	n := len(item)
	if n == 0 {
		return nil, false
	}
	last := item[n-1]
	var tail []string
	if query {
		tail = sortTailKeywords
	}
	switch {
	case wordIs(last, "nulls"):
		return []string{"FIRST", "LAST"}, true
	case n > 1 && wordIs(item[n-2], "nulls") && (wordIs(last, "first") || wordIs(last, "last")):
		return tail, true
	case wordIs(last, "asc"), wordIs(last, "desc"):
		return append(slices.Clone(nullsKeywords), tail...), true
	case !endsExpression(item):
		return nil, false
	}
	choices = append(append([]string{"ASC", "DESC"}, nullsKeywords...), tail...)
	if prefix != "" {
		choices = append(choices, valueKeywords...)
	}
	return choices, true
}

// sortItemAt is the tokens of the ORDER BY item that ends frame, nil when frame
// ends in none. query reports that a query is sorted.
func sortItemAt(frame []sqlparse.Token) (item []sqlparse.Token, query bool) {
	start, depth := -1, 0
	for i, t := range frame {
		switch t.Kind {
		case sqlparse.TokenParenOpen:
			depth++
		case sqlparse.TokenParenClose:
			depth--
		case sqlparse.TokenComma:
			if depth == 0 && start >= 0 {
				start = i + 1
			}
		case sqlparse.TokenKeyword:
			if depth > 0 {
				continue
			}
			switch t.Text {
			case "BY":
				start = -1
				if i > 0 && wordIs(frame[i-1], "order") {
					start = i + 1
				}
			case "SELECT", "VALUES", "TABLE", "UNION", "EXCEPT", "INTERSECT":
				start, query = -1, true
			case "LIMIT", "OFFSET", "FETCH", "FOR":
				start = -1
			}
		}
	}
	if start < 0 {
		return nil, query
	}
	return frame[start:], query
}

// endsExpression reports whether item, a sort item's tokens, is an expression
// that may end here. A word right after an operand ("ts AT", "b ROWS") starts
// something this does not read.
func endsExpression(item []sqlparse.Token) bool {
	cases, betweens, depth := 0, 0, 0
	for _, t := range item {
		switch t.Kind {
		case sqlparse.TokenParenOpen:
			depth++
		case sqlparse.TokenParenClose:
			depth--
		case sqlparse.TokenKeyword:
			if depth > 0 {
				continue
			}
			switch t.Text {
			case "CASE":
				cases++
			case "END":
				cases--
			case "BETWEEN":
				betweens++
			case "AND":
				betweens = max(betweens-1, 0)
			}
		}
	}
	if cases > 0 || betweens > 0 {
		return false
	}
	n := len(item)
	switch last := item[n-1]; last.Kind {
	case sqlparse.TokenParenClose, sqlparse.TokenLiteral:
		return true
	case sqlparse.TokenOther:
		return last.Text == "]"
	case sqlparse.TokenKeyword:
		return last.Text == "END" || last.Text == "NULL" || last.Text == "TRUE" || last.Text == "FALSE"
	case sqlparse.TokenIdent:
		if n == 1 {
			return true
		}
		switch p := item[n-2]; p.Kind {
		case sqlparse.TokenIdent, sqlparse.TokenLiteral, sqlparse.TokenParenClose:
			return false
		case sqlparse.TokenOther:
			return p.Text != "]"
		}
		return true
	}
	return false
}

// withListEnd is the index in frame of the WITH whose list of common table
// expressions ends frame, its statement still to come, or -1.
func withListEnd(frame []sqlparse.Token) int {
	n := len(frame)
	if n == 0 || frame[n-1].Kind != sqlparse.TokenParenClose {
		return -1
	}
	with, depth, group := -1, 0, 0 // group is the last top-level '('
	for i, t := range frame {
		switch t.Kind {
		case sqlparse.TokenParenOpen:
			if depth == 0 {
				group = i
			}
			depth++
		case sqlparse.TokenParenClose:
			depth--
		case sqlparse.TokenKeyword:
			if depth > 0 {
				continue
			}
			switch t.Text {
			case "WITH":
				with = i
			case "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "VALUES", "TABLE", "WINDOW":
				with = -1 // past the list: "WINDOW w AS (...)" ends as one too
			}
		}
	}
	if with < 0 || group < with+3 || !wordIs(frame[group-1], "as") && !wordIs(frame[group-1], "materialized") {
		return -1
	}
	return with
}

// leadsExplain reports whether tokens are an EXPLAIN and its options, its
// statement still to come.
func leadsExplain(tokens []sqlparse.Token) bool {
	n := len(tokens)
	if n == 0 || !wordIs(tokens[0], "explain") {
		return false
	}
	if n > 1 && tokens[1].Kind == sqlparse.TokenParenOpen {
		return tokens[n-1].Kind == sqlparse.TokenParenClose &&
			!slices.ContainsFunc(tokens[2:n-1], func(t sqlparse.Token) bool { return t.Kind == sqlparse.TokenParenOpen })
	}
	rest := tokens[1:]
	if len(rest) > 0 && wordIs(rest[0], "analyze") {
		rest = rest[1:]
	}
	if len(rest) > 0 && wordIs(rest[0], "verbose") {
		rest = rest[1:]
	}
	return len(rest) == 0
}

// innermostGroup is the tokens after the last '(' still open, and its index;
// all of them and -1 when none is.
func innermostGroup(tokens []sqlparse.Token) (open int, frame []sqlparse.Token) {
	depth := 0
	for i, t := range slices.Backward(tokens) {
		switch t.Kind {
		case sqlparse.TokenParenClose:
			depth++
		case sqlparse.TokenParenOpen:
			if depth == 0 {
				return i, tokens[i+1:]
			}
			depth--
		}
	}
	return -1, tokens
}

func isSetOperator(t sqlparse.Token) bool {
	return wordIs(t, "union") || wordIs(t, "except") || wordIs(t, "intersect")
}

// wordIs reports whether t is the bare word, given in lower case.
func wordIs(t sqlparse.Token, word string) bool {
	switch t.Kind {
	case sqlparse.TokenIdent:
		return !t.Quoted && t.Text == word
	case sqlparse.TokenKeyword:
		return t.Text == strings.ToUpper(word)
	}
	return false
}
