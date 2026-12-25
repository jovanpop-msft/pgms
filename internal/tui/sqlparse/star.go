package sqlparse

import (
	"slices"

	"github.com/radix29/gokit/slicex"
)

// star.go finds the "*" or "o.*" the cursor stands right after, for writing its
// columns out, and what a query's own "*" merges or cannot tell.

// Star is a '*' that multiplies nothing, the cursor right after it.
type Star struct {
	Start int // rune offset of the '*'
	// Qualifier is the names ahead of it, dots left out: "o" of "o.*".
	Qualifier []Token
	// Item reports the star as a whole item of a select or RETURNING list,
	// which its columns can stand for: not the one of count(*) or f(o.*).
	Item bool
}

// StarAt is the star ending at upTo, or nil: none there, or an operator. before
// is the statement's tokens up to upTo, after those past it.
func StarAt(before, after []Token, upTo int) *Star {
	i := len(before) - 1
	if i < 0 || before[i].Kind != TokenStar || before[i].End != upTo {
		return nil
	}
	s := &Star{Start: before[i].Start}
	for i >= 2 && before[i-1].Kind == TokenDot && before[i-2].Kind == TokenIdent {
		i -= 2
		s.Qualifier = append(s.Qualifier, before[i])
	}
	slices.Reverse(s.Qualifier)
	if startsItem(before[:i]) {
		s.Item = endsItem(after)
		return s
	}
	if len(s.Qualifier) == 0 && (i == 0 || before[i-1].Kind != TokenDot && before[i-1].Kind != TokenParenOpen && before[i-1].Kind != TokenComma) {
		return nil
	}
	return s
}

// startsItem reports whether an item of a select or RETURNING list starts after
// tokens.
func startsItem(tokens []Token) bool {
	n := len(tokens)
	if n == 0 {
		return false
	}
	is := func(i int, word string) bool {
		return i >= 0 && tokens[i].Kind == TokenKeyword && tokens[i].Text == word
	}
	switch last := tokens[n-1]; last.Kind {
	case TokenKeyword:
		return is(n-1, "SELECT") || is(n-1, "RETURNING") || (is(n-1, "ALL") || is(n-1, "DISTINCT")) && is(n-2, "SELECT")
	case TokenParenClose:
		i := openParen(tokens[:n-1])
		return is(i-1, "ON") && is(i-2, "DISTINCT") && is(i-3, "SELECT")
	case TokenComma:
		return inItemList(tokens[:n-1])
	}
	return false
}

// inItemList reports whether tokens end in a select or RETURNING list, at its
// own level.
func inItemList(tokens []Token) bool {
	depth := 0
	for i, t := range slices.Backward(tokens) {
		switch {
		case t.Kind == TokenParenClose, t.Kind == TokenOther && t.Text == "]":
			depth++
		case t.Kind == TokenParenOpen, t.Kind == TokenOther && t.Text == "[":
			if depth == 0 {
				return false
			}
			depth--
		case t.Kind != TokenKeyword || depth > 0 || IsDistinctFrom(tokens, i):
		case t.Text == "SELECT" || t.Text == "RETURNING":
			return true
		case selectListEnders[t.Text] || setOperators[t.Text] || t.Text == "SET":
			return false
		}
	}
	return false
}

// endsItem reports whether a select list's item can end where after starts.
func endsItem(after []Token) bool {
	if len(after) == 0 {
		return true
	}
	t := after[0]
	return t.Kind == TokenComma || t.Kind == TokenParenClose ||
		t.Kind == TokenKeyword && (selectListEnders[t.Text] || setOperators[t.Text])
}

// MergedJoin is a join with a USING list, whose columns a "*" yields once,
// ahead of its sides' others: From[Left:Right] and From[Right:End].
type MergedJoin struct {
	Columns          []string
	Left, Right, End int
}

// MergedJoins is q's joins with a USING list, an inner one ahead of the one it
// is a side of.
func (q *Query) MergedJoins() []MergedJoin {
	return slicex.Map(q.joinUsing, func(u usingSpan) MergedJoin { return u.merged })
}

// guessesName reports whether the name classifySelectItem gave item may not be
// the server's. What it took for a bare alias (alias) can end an expression,
// "sum(x) OVER w" or "a AT LOCAL"; of the rest only a plain column, a call or a
// cast of either has a name it knows.
func guessesName(item []Token, alias bool) bool {
	n := len(item)
	if alias {
		last, prev := item[n-1], item[n-2]
		if identFold(last, "isnull") || identFold(last, "notnull") {
			return true
		}
		if prev.Kind != TokenIdent && prev.Kind != TokenLiteral || n == 2 {
			return false
		}
		k := item[n-3].Kind
		return k != TokenDot && k != TokenOther && k != TokenStar && k != TokenCast
	}
	if i := slices.IndexFunc(item, func(t Token) bool { return t.Kind == TokenCast }); i >= 0 {
		if !slices.ContainsFunc(item[i:], notTypeToken) {
			item = item[:i]
		}
	}
	if n = len(item); n == 3 && item[0].Kind == TokenIdent && item[1].Kind == TokenParenOpen {
		return identFold(item[0], "trim") // the server's btrim
	}
	if n == 0 || item[n-1].Kind != TokenIdent {
		return true
	}
	_, ok := dottedIdents(item[:n-1])
	return !ok
}

// notTypeToken reports a token no cast's type holds.
func notTypeToken(t Token) bool {
	switch t.Kind {
	case TokenIdent:
		return identFold(t, "at") || identFold(t, "isnull") || identFold(t, "notnull")
	case TokenCast, TokenDot, TokenParenOpen, TokenParenClose:
		return false
	case TokenOther:
		return t.Text != "[" && t.Text != "]"
	}
	return true
}
