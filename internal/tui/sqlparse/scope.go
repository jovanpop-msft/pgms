package sqlparse

import (
	"slices"

	"github.com/radix29/pgms/internal/sqltext"
)

// ---------------------------------------------------------------------------
// Cursor context: what's being typed, and what qualifies it
// ---------------------------------------------------------------------------

// Cursor is the name being typed at the cursor.
type Cursor struct {
	// Prefix is the text typed so far, as typed: "Ord" in "FROM Ord|", "Or"
	// in `FROM "Or|` (inside the quotes, the quote not included). Matching a
	// candidate against it is a convenience, so it is not folded.
	Prefix string
	// Quoted reports that the name is being typed inside an unterminated
	// "quoted identifier.
	Quoted bool
	// ReplaceFrom is where the replaced span starts in the buffer: the
	// prefix's first rune, or the opening '"' of a quoted one.
	ReplaceFrom int
	// Chain is every dotted part ahead of the name, outermost first, each the
	// stored name the server reads (folded unless quoted): "s.t.co|" gives
	// [s t], "a.|" gives [a], an unqualified name nil. A chain broken by
	// anything but an identifier ("f(x).|", "1.|") is nil, and so is
	// MemberAccess's.
	Chain []string
	// MemberAccess reports a '.' right before the name: something is
	// qualified here, whether or not Chain could read what.
	MemberAccess bool
	// AfterCast reports a "::" right before the name: a type is expected.
	AfterCast bool
}

// CursorAt reads the name being typed at upTo from sc, a Tokenize of the
// statement up to upTo. A keyword token touching the cursor is a prefix too:
// "OR" on the way to orders, "pg_catalog.ar" to array_agg.
func CursorAt(buf []rune, sc Scan, upTo int) Cursor {
	tokens := sc.Tokens
	var c Cursor
	end := len(tokens) // tokens[:end] precede the name being typed
	switch {
	case sc.State == sqltext.ModeQuotedIdent:
		c.Prefix, c.Quoted, c.ReplaceFrom = string(buf[sc.QuoteStart+1:upTo]), true, sc.QuoteStart
	case end > 0 && (tokens[end-1].Kind == TokenIdent || tokens[end-1].Kind == TokenKeyword) && tokens[end-1].End == upTo:
		t := tokens[end-1]
		c.Prefix, c.Quoted, c.ReplaceFrom = string(buf[t.Start:t.End]), t.Quoted, t.Start
		end--
	default:
		c.ReplaceFrom = upTo
	}
	if end > 0 {
		switch tokens[end-1].Kind {
		case TokenDot:
			c.MemberAccess = true
			c.Chain = qualifierChain(tokens[:end])
		case TokenCast:
			c.AfterCast = true
		}
	}
	return c
}

// qualifierChain reads the identifiers joined by dots that end tokens (whose
// last token is a '.'), outermost first. Anything other than an identifier
// before a dot ("f(x).", "1.", "..") gives nil.
func qualifierChain(tokens []Token) []string {
	var parts []string
	i := len(tokens) - 1
	for i >= 1 && tokens[i].Kind == TokenDot {
		if tokens[i-1].Kind != TokenIdent {
			return nil
		}
		parts = append(parts, tokens[i-1].Text)
		i -= 2
	}
	slices.Reverse(parts)
	return parts
}

// ---------------------------------------------------------------------------
// Clause state
// ---------------------------------------------------------------------------

// Clause is the coarse "what kind of name is expected here" state: the last
// clause-introducing keyword before the cursor, at the query's own paren
// depth, wins.
type Clause int

const (
	ClauseUnknown Clause = iota
	// ClauseTable expects a relation: after FROM, JOIN, UPDATE, INSERT INTO,
	// MERGE INTO, a MERGE's or DELETE's USING, TABLE.
	ClauseTable
	// ClauseColumn expects an expression over the query's relations: the
	// select list, WHERE, ON, a join's USING list, GROUP BY, HAVING, ORDER
	// BY, SET, RETURNING, a CASE.
	ClauseColumn
)

// CurrentClause is the clause tokens (one query's, from its own start, up to
// the cursor) leave the cursor in. Tokens inside parentheses are skipped: a
// cursor inside "count(|" or "WHERE (a = |" is in the clause the group sits
// in. A parenthesised join's are not: "FROM (a JOIN b ON |" is in its ON.
func CurrentClause(tokens []Token) Clause {
	clause := ClauseUnknown
	depth := 0
	usingRefs := false // a MERGE's or DELETE's USING names relations
	create := false    // CREATE TABLE t (...) defines, it does not read
	// joined is set from a JOIN, and inJoin from its ON or USING, to the end of
	// the FROM clause: a comma there, outside an array's or subscript's
	// brackets, starts the next FROM item, as in parseBranch.
	joined, inJoin, brackets := false, false, 0
	var joins []func() // restore the state around each open parenthesised join
	for i, t := range tokens {
		switch t.Kind {
		case TokenParenOpen:
			if depth == 0 && clause == ClauseTable && opensJoin(tokens, i) {
				j, in, b := joined, inJoin, brackets
				joins = append(joins, func() { clause, joined, inJoin, brackets = ClauseTable, j, in, b })
				joined, inJoin, brackets = false, false, 0
				continue
			}
			depth++
			continue
		case TokenParenClose:
			if n := len(joins); depth == 0 && n > 0 {
				joins[n-1]()
				joins = joins[:n-1]
			}
			depth = max(depth-1, 0)
			continue
		}
		if depth != 0 {
			continue
		}
		if t.Kind != TokenKeyword {
			switch {
			case t.Kind == TokenComma && inJoin && brackets == 0:
				clause = ClauseTable
				joined, inJoin = false, false
			case t.Kind == TokenOther && t.Text == "[":
				brackets++
			case t.Kind == TokenOther && t.Text == "]":
				brackets = max(brackets-1, 0)
			}
			continue
		}
		switch {
		case fromEnders[t.Text]:
			joined, inJoin = false, false
		case t.Text == "JOIN":
			joined = true
		case t.Text == "ON" || t.Text == "USING":
			inJoin, brackets = joined, 0
		}
		switch t.Text {
		case "MERGE", "DELETE":
			usingRefs = usingRefs || !lockingOrAction(tokens, i)
			if t.Text == "DELETE" {
				clause = ClauseUnknown
			}
		case "SELECT", "WHERE", "ON", "HAVING", "SET", "AND", "OR", "BY", "RETURNING",
			"WHEN", "THEN", "ELSE", "CASE", "NOT", "BETWEEN", "LIKE", "ILIKE", "IN", "IS":
			clause = ClauseColumn
		case "FROM":
			if !IsDistinctFrom(tokens, i) {
				clause = ClauseTable
			}
		case "JOIN":
			clause = ClauseTable
		case "TABLE":
			clause = ClauseTable
			if create {
				clause = ClauseUnknown
			}
		case "UPDATE":
			if !lockingOrAction(tokens, i) {
				clause = ClauseTable
			}
		case "INTO":
			clause = ClauseTable
			if i > 0 && tokens[i-1].Kind == TokenKeyword && tokens[i-1].Text == "SELECT" {
				clause = ClauseUnknown
			}
		case "USING":
			clause = ClauseColumn
			if usingRefs {
				clause = ClauseTable
			}
		case "CREATE":
			create, clause = true, ClauseUnknown
		case "VALUES", "LIMIT", "OFFSET", "FETCH", "WINDOW", "ALTER", "DROP", "GRANT", "DO", "FOR":
			clause = ClauseUnknown
		}
	}
	return clause
}

// opensJoin reports whether the '(' at tokens[i], in a FROM clause, opens a
// parenthesised join: one where an item starts that holds no query.
func opensJoin(tokens []Token, i int) bool {
	if i == 0 || opensQuery(tokens, i) {
		return false
	}
	switch p := tokens[i-1]; p.Kind {
	case TokenParenOpen, TokenComma:
		return true
	case TokenKeyword:
		return p.Text == "JOIN" || p.Text == "USING" || p.Text == "FROM" && (i < 2 || !identFold(tokens[i-2], "rows"))
	}
	return false
}

// lockingOrAction reports an UPDATE, DELETE or MERGE keyword at tokens[i]
// that names no relation: "FOR UPDATE", "ON UPDATE CASCADE", "ON DELETE",
// "DO UPDATE SET", or a MERGE action ("THEN UPDATE SET", "THEN DELETE").
func lockingOrAction(tokens []Token, i int) bool {
	if i == 0 {
		return false
	}
	p := tokens[i-1]
	return p.Kind == TokenKeyword && (p.Text == "FOR" || p.Text == "ON" || p.Text == "DO" || p.Text == "THEN") ||
		identFold(p, "key") || identFold(p, "no")
}

// IsDistinctFrom reports whether tokens[i] is the FROM in an IS [NOT]
// DISTINCT FROM predicate.
func IsDistinctFrom(tokens []Token, i int) bool {
	is := func(at int, word string) bool {
		return at >= 0 && at < len(tokens) && tokens[at].Kind == TokenKeyword && tokens[at].Text == word
	}
	return is(i, "FROM") && is(i-1, "DISTINCT") && (is(i-2, "IS") || is(i-2, "NOT") && is(i-3, "IS"))
}

// identFold reports whether t is the bare identifier word (lower case): an
// unreserved keyword the grammar uses in one place, which the tokenizer
// leaves an identifier.
func identFold(t Token, word string) bool {
	return t.Kind == TokenIdent && !t.Quoted && t.Text == word
}
