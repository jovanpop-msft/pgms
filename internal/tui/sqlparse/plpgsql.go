package sqlparse

import (
	"slices"

	"github.com/radix29/pgms/internal/sqltext"
)

// plpgsql.go reads a PL/pgSQL body: PLStatementAt finds the statement at the
// cursor, Read turns it into the SQL the server would run for it, so the scope
// parser needs to know nothing of PL/pgSQL. "IF a > |" and "x := |" become
// "SELECT a > |" and "SELECT |", which is how PL/pgSQL evaluates them; "FOR r
// IN SELECT |" its query; an INTO's targets go. Checked on pg15 and pg18:
//
//   - a statement ends at ';' and starts after BEGIN, DECLARE, THEN, ELSE, LOOP
//     and a <<label>> too;
//   - the THEN and ELSE of a CASE expression or a MERGE start none;
//   - ":=" and "=" both assign, and the expression may have a FROM.

// PLBlock is what a PL/pgSQL statement is directly inside of.
type PLBlock uint8

const (
	PLNoBlock  PLBlock = iota // before the body's BEGIN or DECLARE
	PLDeclare                 // a DECLARE section
	PLBegin                   // BEGIN, up to its EXCEPTION
	PLHandlers                // BEGIN, past its EXCEPTION
	PLIf
	PLCase
	PLLoop
)

// PLStatement is the statement of a PL/pgSQL body the cursor is in.
type PLStatement struct {
	// Start and End bound it in the buffer. What ends it (';', THEN, LOOP, an
	// END or ELSE with no ';' ahead of it) is left out.
	Start, End int
	Block      PLBlock

	// What Variables reads: the declarations in scope, outermost first, and
	// whether an exception handler is around the cursor.
	declared []plDeclared
	handler  bool
}

// plDeclared is a DECLARE section's declaration, or a loop's header.
type plDeclared struct {
	start, end int
	loop       bool
}

// plOpen is an open block. from is how many declarations are outside it.
type plOpen struct {
	kind PLBlock
	from int
}

// plLead is what the first word of a statement makes of the rest.
type plLead uint8

const (
	leadNone      plLead = iota // nothing read yet
	leadOther                   // runs to its ';'
	leadCondition               // IF, ELSIF, CASE, WHEN: to its THEN
	leadLoop                    // FOR, FOREACH, WHILE: to its LOOP
	leadEnd                     // END: to its ';'
	leadLabel                   // <<label>>
	leadDirective               // #variable_conflict: to the end of the line
)

// PLStatementAt is the statement of the body buf[from:to] holding offset at. A
// word that touches the cursor is still being typed: it ends nothing. Only the
// text up to the statement's end is lexed.
func PLStatementAt(buf []rune, from, to, at int) PLStatement {
	s := PLStatement{Start: from, End: to}
	var blocks []plOpen
	declaring := false
	declaredFrom := 0 // plOpen.from of the block a DECLARE leads
	lead := leadNone
	opens := PLNoBlock // the block a condition's THEN opens
	cases := 0         // CASE expressions open
	named := false     // after a '.' or an AS, where a word is a name

	block := func() PLBlock {
		switch {
		case declaring:
			return PLDeclare
		case len(blocks) == 0:
			return PLNoBlock
		}
		return blocks[len(blocks)-1].kind
	}
	open := func(kind PLBlock) { blocks = append(blocks, plOpen{kind, len(s.declared)}) }
	// found ends the search at the offset the statement does.
	found := func(end int) PLStatement {
		s.End, s.Block = end, block()
		s.handler = slices.ContainsFunc(blocks, func(b plOpen) bool { return b.kind == PLHandlers })
		return s
	}
	next := func(at int) { s.Start, lead, opens, cases, named = at, leadNone, PLNoBlock, 0, false }

	var st sqltext.State
	for i := from; ; {
		var t sqltext.Token
		t, st = sqltext.Next(buf, i, to, st)
		i = t.End
		past := t.Start >= at
		switch t.Kind {
		case sqltext.KindEnd:
			return found(to)
		case sqltext.KindComment:
			continue
		case sqltext.KindNewline:
			if lead == leadDirective {
				if past {
					return found(t.Start)
				}
				next(t.End)
			}
			continue
		}
		wasNamed := named
		named = false
		word := buf[t.Start:t.End]

		// ends: the statement ends ahead of this token; after: this token is
		// the last of what precedes the next statement.
		ends, after := false, false
		switch {
		case t.Kind == sqltext.KindPunct:
			switch word[0] {
			case ';':
				ends, after = true, true
			case '.':
				named = true
			case '<', '#':
				if lead == leadNone {
					lead = leadLabel
					if word[0] == '#' {
						lead = leadDirective
					}
				}
			case '>':
				after = lead == leadLabel && t.Start > from && buf[t.Start-1] == '>'
			}
		case t.Kind != sqltext.KindWord || wasNamed || t.Start < at && t.End >= at:
		case declaring:
			// Nothing declared can be named BEGIN: PL/pgSQL reserves it.
			ends = sqltext.WordIs(word, "BEGIN")
		case lead == leadEnd:
		case sqltext.WordIs(word, "AS"):
			named = true
		case sqltext.WordIs(word, "CASE"):
			if lead != leadNone {
				cases++
			}
		case sqltext.WordIs(word, "END"):
			if cases > 0 {
				cases--
			} else {
				ends = true
			}
		case cases > 0:
		case sqltext.WordIs(word, "ELSE"), sqltext.WordIs(word, "ELSIF"), sqltext.WordIs(word, "ELSEIF"):
			ends = true
		case lead == leadCondition && sqltext.WordIs(word, "THEN"):
			ends, after = true, true
			if opens != PLNoBlock && !past {
				open(opens)
			}
		case lead == leadLoop && sqltext.WordIs(word, "LOOP"):
			ends, after = true, true
			if !past {
				open(PLLoop)
				s.declared = append(s.declared, plDeclared{s.Start, t.Start, true})
			}
		}

		if past && (ends || after || lead == leadNone) {
			// With nothing ahead of the cursor what follows is a statement of
			// its own, not the rest of this one.
			return found(t.Start)
		}
		if declaring && ends && lead != leadNone {
			s.declared = append(s.declared, plDeclared{s.Start, t.Start, false})
		}
		if after {
			next(t.End)
			continue
		}
		if ends {
			next(t.Start)
		}
		if lead != leadNone {
			continue
		}

		// The first token of a statement.
		lead = leadOther
		if t.Kind != sqltext.KindWord || t.End >= at {
			continue
		}
		is := func(w string) bool { return sqltext.WordIs(word, w) }
		switch {
		case is("BEGIN"):
			open(PLBegin)
			if declaring {
				blocks[len(blocks)-1].from = declaredFrom
			}
			declaring = false
			next(t.End)
		case is("DECLARE"): // once more in a section too
			if !declaring {
				declaring, declaredFrom = true, len(s.declared)
			}
			next(t.End)
		case declaring:
		case is("LOOP"):
			open(PLLoop)
			next(t.End)
		case is("ELSE"):
			next(t.End)
		case is("EXCEPTION") && block() == PLBegin:
			blocks[len(blocks)-1].kind = PLHandlers
			next(t.End)
		case is("IF"):
			lead, opens = leadCondition, PLIf
		case is("CASE"):
			lead, opens = leadCondition, PLCase
		case is("ELSIF"), is("ELSEIF"), is("WHEN"):
			lead = leadCondition
		case is("FOR"), is("FOREACH"), is("WHILE"):
			lead = leadLoop
		case is("END"):
			lead = leadEnd
			if n := len(blocks) - 1; n >= 0 {
				s.declared, blocks = s.declared[:blocks[n].from], blocks[:n]
			}
		}
	}
}

// PLPlace is what a position of a PL/pgSQL statement takes.
type PLPlace uint8

const (
	// PLSQL is a place in SQL: PLReading.Tokens says which.
	PLSQL            PLPlace = iota
	PLNothing                // a name being declared, an option: nothing known here
	PLTarget                 // a variable to write: an assignment's, an INTO's, GET DIAGNOSTICS'
	PLLoopTarget             // a FOR's variable, or a new one's name
	PLCursor                 // a cursor's name
	PLStart                  // a statement's or declaration's first word
	PLType                   // a declared variable's type
	PLQuery                  // a query, or EXECUTE
	PLReturn                 // past RETURN: an expression, NEXT or QUERY
	PLLoopSource             // past a FOR's IN: an expression, a query, EXECUTE or REVERSE
	PLLoopVariable           // past a FOR's variable
	PLArrayVariable          // past a FOREACH's variable
	PLRaise                  // past RAISE: a level, or a condition
	PLRaiseCondition         // past RAISE and its level: a condition, or a format string
	PLExit                   // past EXIT or CONTINUE
	PLCondition              // past an exception handler's WHEN or OR: a condition
	PLHandler                // past a handler's condition: OR or THEN
	PLEnd                    // past END
)

// PLReading is a PL/pgSQL statement read for the name typed at one offset.
type PLReading struct {
	Place PLPlace
	// Tokens is the statement as the SQL it runs, offsets kept: for PLSQL,
	// PLReturn and PLLoopSource.
	Tokens []Token
	// Loop reports a loop's header outside parentheses: LOOP may follow.
	Loop bool
	// AfterRange reports a FOR's ".." right before the name: it qualifies
	// nothing.
	AfterRange bool
}

// Read reads the statement whose tokens are toks at the name typed from offset
// typed.
func (s PLStatement) Read(buf []rune, toks []Token, typed int) PLReading {
	n := slices.IndexFunc(toks, func(t Token) bool { return t.Start >= typed })
	if n < 0 {
		n = len(toks)
	}
	place := func(p PLPlace) PLReading { return PLReading{Place: p} }
	// sql is the statement from its i'th token on; expr has that token replaced
	// by SELECT.
	sql := func(i int) PLReading {
		out, inTargets := dropTargets(toks[i:], typed)
		if inTargets {
			return place(PLTarget)
		}
		return PLReading{Tokens: out}
	}
	expr := func(i int) PLReading {
		r := sql(i)
		if len(r.Tokens) > 0 {
			r.Tokens = slices.Clone(r.Tokens)
			r.Tokens[0] = Token{Kind: TokenKeyword, Text: "SELECT", Start: toks[i].Start, End: toks[i].End}
		}
		return r
	}
	// query is a place for a query or EXECUTE, whose text starts at i.
	query := func(i int) PLReading {
		switch {
		case i >= n:
			return place(PLQuery)
		case identFold(toks[i], "execute"):
			return expr(i)
		}
		return sql(i)
	}
	// find is the index of the first token of toks[from:n] outside parentheses
	// that ok takes, or -1.
	find := func(from int, ok func(Token) bool) int {
		depth := 0
		for i := from; i < n; i++ {
			switch toks[i].Kind {
			case TokenParenOpen:
				depth++
				continue
			case TokenParenClose:
				depth = max(depth-1, 0)
				continue
			}
			if depth == 0 && ok(toks[i]) {
				return i
			}
		}
		return -1
	}
	keyword := func(words ...string) func(Token) bool {
		return func(t Token) bool { return t.Kind == TokenKeyword && slices.Contains(words, t.Text) }
	}
	assigns := func(t Token) bool {
		return t.Kind == TokenArrow || t.Kind == TokenOther && buf[t.Start] == '='
	}

	if n == 0 {
		return place(PLStart)
	}
	if s.Block == PLDeclare {
		if i := slices.IndexFunc(toks[:n], func(t Token) bool { return identFold(t, "cursor") }); i > 0 {
			if f := find(i, keyword("FOR", "IS")); f >= 0 {
				return query(f + 1)
			}
			return place(PLNothing)
		}
		if i := find(0, func(t Token) bool { return assigns(t) || keyword("DEFAULT")(t) }); i >= 0 {
			return expr(i)
		}
		if n == 1 || n == 2 && identFold(toks[1], "constant") {
			return place(PLType)
		}
		return place(PLNothing)
	}

	lead := toks[0]
	if lead.Kind == TokenOther {
		return place(PLNothing) // a <<label>>, a #directive
	}
	if lead.Kind == TokenIdent {
		end := targetEnd(toks[:n], 0)
		if end == n && toks[n-1].Kind == TokenDot {
			return place(PLTarget) // "rec.|": a variable's field
		}
		if subscript := end < n && toks[end].Text == "["; subscript || end < n && assigns(toks[end]) {
			if i := find(end, assigns); i >= 0 {
				return expr(i)
			}
			return expr(0) // "a[|"
		}
	}
	word := lead.Text
	if lead.Quoted {
		word = ""
	}
	switch word {
	case "if", "elsif", "elseif", "perform", "assert", "execute", "CASE":
		return expr(0)
	case "WHEN":
		if s.Block == PLHandlers {
			switch last := toks[n-1]; {
			case n == 1 || last.Kind == TokenKeyword && last.Text == "OR":
				return place(PLCondition)
			case identFold(last, "sqlstate"):
				return place(PLNothing) // its code, a string
			}
			return place(PLHandler)
		}
		return expr(0)
	case "while":
		r := expr(0)
		r.Loop = openParen(toks[:n]) < 0
		return r
	case "FOR", "foreach":
		var r PLReading
		in := find(1, keyword("IN"))
		if word == "foreach" && in >= 0 {
			in = find(in, keyword("ARRAY"))
		}
		switch {
		case in < 0 && (n == 1 || toks[n-1].Kind != TokenIdent && toks[n-1].Kind != TokenLiteral):
			if word == "foreach" {
				return place(PLTarget)
			}
			return place(PLLoopTarget)
		case in < 0 && word == "foreach":
			return place(PLArrayVariable)
		case in < 0:
			return place(PLLoopVariable)
		case word == "foreach":
			r = expr(in)
		case in+1 == n:
			r = expr(in)
			r.Place = PLLoopSource
			return r
		case identFold(toks[in+1], "execute"):
			r = expr(in + 1)
		case identFold(toks[in+1], "reverse"):
			r = expr(in + 1)
		case toks[in+1].Kind == TokenKeyword && startsQuery[toks[in+1].Text]:
			r = sql(in + 1)
		default:
			r = expr(in)
		}
		r.Loop = openParen(toks[:n]) < 0
		r.AfterRange = toks[n-1].Kind == TokenDot && toks[n-2].Kind == TokenDot
		return r
	case "return":
		switch {
		case n == 1:
			r := expr(0)
			r.Place = PLReturn
			return r
		case identFold(toks[1], "query"):
			return query(2)
		case identFold(toks[1], "next"):
			return expr(1)
		}
		return expr(0)
	case "open":
		if i := find(1, keyword("FOR")); i >= 0 {
			return query(i + 1)
		}
		if openParen(toks[:n]) >= 0 {
			return expr(0) // a bound cursor's arguments
		}
		if n == 1 {
			return place(PLCursor)
		}
		return place(PLNothing)
	case "raise":
		if n == 1 {
			return place(PLRaise)
		}
		if n == 2 && toks[1].Kind == TokenIdent && !toks[1].Quoted && raiseLevels[toks[1].Text] {
			return place(PLRaiseCondition)
		}
		if u := find(1, keyword("USING")); u >= 0 {
			// option = expression [, ...]
			at := u
			for i := u; i >= 0; i = find(i+1, func(t Token) bool { return t.Kind == TokenComma }) {
				at = i
			}
			if i := find(at+1, assigns); i >= 0 {
				return expr(i)
			}
			return place(PLNothing)
		}
		if i := find(1, func(t Token) bool { return t.Kind == TokenComma }); i >= 0 {
			return expr(i)
		}
		return place(PLNothing)
	case "exit", "continue":
		if i := find(1, keyword("WHEN")); i >= 0 {
			return expr(i)
		}
		return place(PLExit)
	case "END":
		if n == 1 {
			return place(PLEnd)
		}
		return place(PLNothing)
	case "get":
		if last := toks[n-1]; last.Kind == TokenComma || last.Kind == TokenDot || identFold(last, "diagnostics") {
			return place(PLTarget)
		}
		return place(PLNothing)
	case "close":
		if n == 1 {
			return place(PLCursor)
		}
		return place(PLNothing)
	case "FETCH", "move":
		last := toks[n-1]
		if find(1, keyword("INTO")) >= 0 {
			if last.Kind == TokenComma || last.Kind == TokenDot || last.Kind == TokenKeyword {
				return place(PLTarget)
			}
			return place(PLNothing)
		}
		if n == 1 || last.Kind == TokenKeyword || last.Kind == TokenLiteral || last.Kind == TokenIdent && fetchDirections[last.Text] {
			return place(PLCursor)
		}
		return place(PLNothing)
	case "NULL":
		return place(PLNothing)
	}
	return sql(0)
}

// fetchDirections are the words of a FETCH or MOVE the cursor's name may follow.
var fetchDirections = map[string]bool{"next": true, "prior": true, "first": true, "last": true, "forward": true, "backward": true}

// raiseLevels are the levels of a RAISE.
var raiseLevels = map[string]bool{"debug": true, "log": true, "info": true, "notice": true, "warning": true, "exception": true}

// startsQuery are the words a FOR's query starts with; EXECUTE is no keyword of
// the tokenizer's.
var startsQuery = map[string]bool{"SELECT": true, "WITH": true, "VALUES": true, "TABLE": true,
	"INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true}

// dropTargets is tokens without PL/pgSQL's "INTO [STRICT] a, r.b", which the
// server takes out of the statement before running it; an INSERT's and a
// MERGE's INTO names a relation and stays. inTargets reports that the name
// typed from offset typed is one of those targets.
func dropTargets(tokens []Token, typed int) (out []Token, inTargets bool) {
	out = tokens
	for i := 1; i < len(out); i++ {
		if out[i].Kind != TokenKeyword || out[i].Text != "INTO" ||
			out[i-1].Kind == TokenKeyword && (out[i-1].Text == "INSERT" || out[i-1].Text == "MERGE") {
			continue
		}
		from := i + 1
		if from < len(out) && identFold(out[from], "strict") && out[from].Start < typed {
			from++
		}
		end := from
		for {
			end = targetEnd(out, end)
			if end >= len(out) || out[end].Kind != TokenComma || out[end-1].Kind != TokenIdent {
				break
			}
			end++
		}
		// A target is typed where a name is still to come.
		n := from
		for n < end && out[n].Start < typed {
			n++
		}
		if out[i].Start < typed && (n == len(out) || out[n].Start >= typed) &&
			(n == from || out[n-1].Kind != TokenIdent) {
			return nil, true
		}
		out = append(slices.Clone(out[:i]), out[end:]...)
		i--
	}
	return out, false
}

// targetEnd is the index past the dotted name starting at tokens[i], a dot with
// no name after it yet included.
func targetEnd(tokens []Token, i int) int {
	for i < len(tokens) && tokens[i].Kind == TokenIdent {
		i++
		if i == len(tokens) || tokens[i].Kind != TokenDot {
			break
		}
		i++
	}
	return i
}
