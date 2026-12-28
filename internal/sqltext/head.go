package sqltext

import (
	"iter"
	"slices"
)

// head.go tells what statement a text is, from Next's tokens: its first
// keyword, whether a query writes, and what a CREATE, ALTER or DROP acts on.

// codeTokens yields buf's tokens without comments and line ends.
func codeTokens(buf []rune) iter.Seq[Token] {
	return func(yield func(Token) bool) {
		var st State
		for i := 0; ; {
			var t Token
			t, st = Next(buf, i, len(buf), st)
			i = t.End
			switch t.Kind {
			case KindEnd:
				return
			case KindNewline, KindComment:
				continue
			}
			if !yield(t) {
				return
			}
		}
	}
}

// FirstKeyword is text's first word, upper-cased, comments skipped; "(" for
// a parenthesised statement, "" when it starts with anything else.
func FirstKeyword(text string) string {
	buf := []rune(text)
	for t := range codeTokens(buf) {
		switch {
		case t.Kind == KindWord:
			return UpperASCII(string(buf[t.Start:t.End]))
		case t.Kind == KindPunct && buf[t.Start] == '(':
			return "("
		}
		return ""
	}
	return ""
}

// QueryWrites reports whether text, a SELECT or a WITH statement, changes
// data: an INSERT, UPDATE, DELETE or MERGE is its main statement or a WITH
// query's, or a SELECT has an INTO. The four verbs are names too (a column
// insert), so one counts only where the grammar starts a statement
// (opensWrite); INTO is reserved, a name only after AS or a dot.
func QueryWrites(text string) bool {
	buf := []rune(text)
	toks := slices.Collect(codeTokens(buf))
	words := make([]string, len(toks)) // a bare word upper-cased, a punctuation rune, else ""
	for i, t := range toks {
		if t.Kind == KindWord || t.Kind == KindPunct {
			words[i] = UpperASCII(string(buf[t.Start:t.End]))
		}
	}
	selects := []bool{false} // per open parenthesis: a SELECT was read at its level
	for i, w := range words {
		prev := ""
		if i > 0 {
			prev = words[i-1]
		}
		top := len(selects) - 1
		switch w {
		case "(":
			selects = append(selects, false)
		case ")":
			if top > 0 {
				selects = selects[:top]
			}
		case "SELECT":
			if prev != "." && prev != "AS" {
				selects[top] = true
			}
		case "INTO":
			if prev != "." && prev != "AS" {
				return true
			}
		case "INSERT", "UPDATE", "DELETE", "MERGE":
			if !selects[top] && opensWrite(words, i) {
				return true
			}
		}
	}
	return false
}

// opensWrite reports whether the verb words[i] stands where a statement
// starts — first, first in a WITH query's parentheses, or after the last
// WITH query, its SEARCH … SET name or CYCLE … USING name included — and goes
// on as one: INSERT INTO, MERGE INTO, DELETE FROM, UPDATE … SET.
func opensWrite(words []string, i int) bool {
	at := func(j int) string {
		if j < 0 || j >= len(words) {
			return ""
		}
		return words[j]
	}
	switch prev, before := at(i-1), at(i-2); {
	case i == 0, prev == ")":
	case prev == "(" && (before == "AS" || before == "MATERIALIZED"):
	case before == "SET", before == "USING":
	default:
		return false
	}
	switch words[i] {
	case "INSERT", "MERGE":
		return at(i+1) == "INTO"
	case "DELETE":
		return at(i+1) == "FROM"
	}
	depth := 0
	for _, w := range words[i+1:] {
		switch w {
		case "(":
			depth++
		case ")":
			if depth--; depth < 0 {
				return false
			}
		case "SET":
			if depth == 0 {
				return true
			}
		}
	}
	return false
}

// typeModifiers are the words CREATE, ALTER and DROP may put before the
// object type: CREATE TEMP TABLE, CREATE UNIQUE INDEX, CREATE TRUSTED
// PROCEDURAL LANGUAGE, CREATE RECURSIVE VIEW, CREATE CONSTRAINT TRIGGER.
var typeModifiers = map[string]bool{
	"TEMP": true, "TEMPORARY": true, "UNLOGGED": true, "GLOBAL": true, "LOCAL": true, "UNIQUE": true,
	"TRUSTED": true, "PROCEDURAL": true, "RECURSIVE": true, "CONSTRAINT": true,
}

// objectWords are the object types longer than one word, each prefix that
// continues listed, so ObjectType can read them word by word.
var objectWords = map[string]bool{
	"MATERIALIZED VIEW": true, "FOREIGN TABLE": true, "FOREIGN DATA": true, "FOREIGN DATA WRAPPER": true,
	"EVENT TRIGGER": true, "USER MAPPING": true, "ACCESS METHOD": true, "TEXT SEARCH": true,
	"TEXT SEARCH CONFIGURATION": true, "TEXT SEARCH DICTIONARY": true, "TEXT SEARCH PARSER": true,
	"TEXT SEARCH TEMPLATE": true, "OPERATOR CLASS": true, "OPERATOR FAMILY": true, "LARGE OBJECT": true,
	"DEFAULT PRIVILEGES": true, "DEFAULT CONVERSION": true, "OWNED BY": true,
}

// ObjectType reads the head of a CREATE, ALTER or DROP: its verb, the object
// type words after it ("TABLE", "MATERIALIZED VIEW", "FOREIGN DATA WRAPPER")
// with OR REPLACE and the modifiers (TEMP, UNIQUE, …) skipped, and the index
// of the token after them. word is the statement's i'th token, comments and
// line ends not counted: a bare word upper-cased (UpperASCII), "" for any
// other token and past the end. typ is "" when no word stands there.
func ObjectType(word func(i int) string) (verb, typ string, next int) {
	verb = word(0)
	i := 1
	if verb == "CREATE" && word(i) == "OR" && word(i+1) == "REPLACE" {
		i += 2
	}
	for typeModifiers[word(i)] {
		i++
	}
	typ = word(i)
	if typ == "" {
		return verb, "", i
	}
	i++
	for objectWords[typ+" "+word(i)] {
		typ += " " + word(i)
		i++
	}
	return verb, typ, i
}

// IsCreateTableAs reports whether text is a CREATE TABLE … AS or CREATE
// MATERIALIZED VIEW … AS, the CREATEs that run a query: the type's own words,
// then an AS outside parentheses, where a column's GENERATED … AS stands
// inside them. An AS after a dot is a name (s.as).
func IsCreateTableAs(text string) bool {
	buf := []rune(text)
	toks := slices.Collect(codeTokens(buf))
	word := func(i int) string {
		if i < len(toks) && toks[i].Kind == KindWord {
			return UpperASCII(string(buf[toks[i].Start:toks[i].End]))
		}
		return ""
	}
	verb, typ, next := ObjectType(word)
	if verb != "CREATE" || typ != "TABLE" && typ != "MATERIALIZED VIEW" {
		return false
	}
	depth, dot := 0, false
	for i := next; i < len(toks); i++ {
		c := rune(0)
		if toks[i].Kind == KindPunct {
			c = buf[toks[i].Start]
		}
		switch {
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && !dot && word(i) == "AS":
			return true
		}
		dot = c == '.'
	}
	return false
}
