package sqledit

import (
	"github.com/radix29/pgms/internal/sqltext"
	"github.com/radix29/tuikit/controls/editor"
)

// PairAt is the query editor's editor.PairFinder: the parenthesis, square
// bracket, dollar-quote delimiter or block keyword the caret touches and its
// partner, or nil. Text in comments, literals and quoted identifiers never
// pairs, and neither do brackets across a ';'.
//
// The keywords are CASE with its END, BEGIN ATOMIC with its END, and in a
// PL/pgSQL body BEGIN, IF, LOOP and the CASE statement with theirs. Any other
// BEGIN of a script is a transaction's and pairs with nothing.
//
// Between two such tokens the caret means the one it encloses text with: a
// closer just left of it, then an opener just right, then the other two. An
// unpaired token marks nothing.
func PairAt(doc *editor.Document, row, col int) []editor.PairSpan {
	return pairIn(doc, row, col, sqltext.LangSQL)
}

// BodyPairAt is PairAt for an editor holding a routine's body alone
// (BodyHighlighter). language is asked on every call, but the Editor keeps the
// last answer: set the finder again when the language changes. A body in
// neither sql nor plpgsql has no pairs.
func BodyPairAt(language func() string) editor.PairFinder {
	return func(doc *editor.Document, row, col int) []editor.PairSpan {
		lang := sqltext.LanguageOf([]rune(language()))
		if lang == sqltext.LangOther {
			return nil
		}
		return pairIn(doc, row, col, lang)
	}
}

func pairIn(doc *editor.Document, row, col int, lang sqltext.BodyLang) []editor.PairSpan {
	at, ok := pairTokenAt(doc, row, col, lang)
	if !ok {
		return nil
	}
	partner, ok := partnerOf(doc, at, lang)
	if !ok {
		return nil
	}
	return []editor.PairSpan{at, partner}
}

type pairKind uint8

const (
	pairNone pairKind = iota
	pairParenOpen
	pairParenClose
	pairBracketOpen
	pairBracketClose
	pairQuoteOpen // a dollar quote's delimiters, of a body or a string
	pairQuoteClose
	pairInnerOpen // those of a dollar quote inside a body
	pairInnerClose
	pairCase // a CASE expression; as a token, any CASE
	pairEnd
	pairBegin // a PL/pgSQL block; as a token, any BEGIN
	pairAtomic
	pairIf
	pairLoop
	pairCaseStmt // a PL/pgSQL CASE statement
)

func (k pairKind) closer() bool {
	switch k {
	case pairParenClose, pairBracketClose, pairQuoteClose, pairInnerClose, pairEnd:
		return true
	}
	return false
}

// block reports whether an open k holds statements, which a ';' does not close.
func (k pairKind) block() bool {
	switch k {
	case pairBegin, pairAtomic, pairIf, pairLoop, pairCaseStmt, pairQuoteOpen:
		return true
	}
	return false
}

// pairToken is a token of a line as pairing reads it. A dollar quote gives one
// for each delimiter, and none for its text unless that is a routine's body.
type pairToken struct {
	kind pairKind
	lex  sqltext.Kind
	text []rune
	span editor.PairSpan
	lang sqltext.BodyLang // what the text around it is code of
}

func (t pairToken) is(keyword string) bool {
	return t.lex == sqltext.KindWord && sqltext.WordIs(t.text, keyword)
}

func (t pairToken) punct() rune {
	if t.lex == sqltext.KindPunct {
		return t.text[0]
	}
	return 0
}

// pairKindOf classifies a token that is no dollar quote, by its text alone.
func pairKindOf(t pairToken) pairKind {
	switch t.punct() {
	case '(':
		return pairParenOpen
	case ')':
		return pairParenClose
	case '[':
		return pairBracketOpen
	case ']':
		return pairBracketClose
	}
	switch {
	case t.is("BEGIN"):
		return pairBegin
	case t.is("CASE"):
		return pairCase
	case t.is("END"):
		return pairEnd
	case t.lang == sqltext.LangPLpgSQL && t.is("IF"):
		return pairIf
	case t.lang == sqltext.LangPLpgSQL && t.is("LOOP"):
		return pairLoop
	}
	return pairNone
}

// pairTokens gives emit the tokens of line row, comments left out. s is the
// state the line begins in and the result the one the next line does; lang is
// the language of the text outside any dollar quote.
func pairTokens(doc *editor.Document, row int, s lineState, lang sqltext.BodyLang, emit func(pairToken)) lineState {
	line := doc.Line(row)
	// The delimiters of the dollar quotes open here: the script's, and in a
	// body one of its own.
	outer, inner := "", ""
	if s.script.Mode == sqltext.ModeDollarString {
		outer = s.script.Tag
	}
	if s.inner.Mode == sqltext.ModeDollarString {
		inner = s.inner.Tag
	}
	send := func(k pairKind, lex sqltext.Kind, start, end int, in sqltext.BodyLang) {
		t := pairToken{k, lex, line[start:end], editor.PairSpan{Row: row, Start: start, Len: end - start}, in}
		if k == pairNone {
			t.kind = pairKindOf(t)
		}
		emit(t)
	}
	return s.scan(line, func(t sqltext.Token, in sqltext.BodyLang, _ uint8) {
		if in == sqltext.LangSQL {
			in = lang
		}
		switch t.Kind {
		case sqltext.KindComment:
			return
		case sqltext.KindDollarString:
		default:
			send(pairNone, t.Kind, t.Start, t.End, in)
			return
		}
		// scan gives a body's delimiters and a string outside one as LangOther.
		tag, open, closing := &inner, pairInnerOpen, pairInnerClose
		if in == sqltext.LangOther {
			tag, open, closing = &outer, pairQuoteOpen, pairQuoteClose
			inner = "" // ends with its body, closed or not
		}
		start := t.Start
		if *tag == "" {
			end := start + 2
			for line[end-1] != '$' {
				end++
			}
			*tag = string(line[start:end])
			send(open, t.Kind, start, end, in)
			start = end
		}
		// Its delimiter ends a dollar quote where it first repeats, so a token
		// ending in it is closed.
		if n := len([]rune(*tag)); t.End-start >= n && string(line[t.End-n:t.End]) == *tag {
			send(closing, t.Kind, t.End-n, t.End, in)
			*tag = ""
		}
	})
}

// nameMark tells a word that is a name whatever it spells: one after a '.',
// though not after PL/pgSQL's range "..", or after AS.
type nameMark struct{ dot, as bool }

// next is m after a token.
func (m nameMark) next(kind sqltext.Kind, text []rune) nameMark {
	switch kind {
	case sqltext.KindPunct:
		return nameMark{dot: text[0] == '.' && !m.dot}
	case sqltext.KindWord:
		return nameMark{as: !m.names() && sqltext.WordIs(text, "AS")}
	}
	return nameMark{}
}

func (m nameMark) names() bool { return m.dot || m.as }

// atomicState counts the BEGIN ATOMIC bodies open in a script. Unlike
// everything else that pairs outside a dollar quote they reach over a ';', so
// partnerOf needs it to know where it may start. It may count a body the pairer
// has closed, never the reverse: that only starts the search further up.
type atomicState struct {
	bodies, cases int
	begin         bool // the last token was a BEGIN
	name          nameMark
}

// next is a after a token of the script.
func (a atomicState) next(kind sqltext.Kind, text []rune) atomicState {
	if kind == sqltext.KindComment {
		return a
	}
	begin, named := a.begin, a.name.names()
	a.begin, a.name = false, a.name.next(kind, text)
	switch {
	case kind == sqltext.KindPunct && text[0] == ';':
		a.cases = 0
	case kind != sqltext.KindWord || named:
	case sqltext.WordIs(text, "BEGIN"):
		a.begin = true
	case begin && sqltext.WordIs(text, "ATOMIC"):
		a.bodies, a.cases = a.bodies+1, 0
	case a.bodies == 0:
	case sqltext.WordIs(text, "CASE"):
		a.cases++
	case sqltext.WordIs(text, "END"):
		if a.cases > 0 {
			a.cases--
		} else {
			a.bodies--
		}
	}
	return a
}

// pairTokenAt finds the pairing token the caret touches, by PairAt's order.
// It lexes one line, so a caret on anything else costs nothing more.
func pairTokenAt(doc *editor.Document, row, col int, lang sqltext.BodyLang) (editor.PairSpan, bool) {
	if row < 0 || row >= doc.Len() {
		return editor.PairSpan{}, false
	}
	const none = 4
	best, bestRank := editor.PairSpan{}, none
	var name nameMark
	pairTokens(doc, row, stateAt(doc, row), lang, func(t pairToken) {
		named := t.lex == sqltext.KindWord && name.names()
		name = name.next(t.lex, t.text)
		start, end := t.span.Start, t.span.Start+t.span.Len
		if t.kind == pairNone || named || start > col || end < col {
			return
		}
		// Inside a token, both ranks below are 0 or 1 and nothing competes.
		rank := 0
		switch {
		case end == col && !t.kind.closer():
			rank = 2
		case start == col && t.kind.closer():
			rank = 3
		case start == col:
			rank = 1
		}
		if rank < bestRank {
			best, bestRank = t.span, rank
		}
	})
	return best, bestRank < none
}

// partnerOf finds the partner of target, a token pairTokenAt returned, by
// pairing from the start of its statement until target's own pair closes.
//
// From the start, not outward from target: whether an END is a CASE
// expression's or a block's depends on what is open there.
func partnerOf(doc *editor.Document, target editor.PairSpan, lang sqltext.BodyLang) (editor.PairSpan, bool) {
	p := pairer{target: target}
	from := target.Row
	if lang == sqltext.LangPLpgSQL {
		from = 0 // the whole text is one body
	}
	// The line states are cached, so this lexes nothing.
	for from > 0 && !stateAt(doc, from).betweenStatements() {
		from--
	}
	s := stateAt(doc, from)
	for row := from; row < doc.Len() && !p.done; row++ {
		p.newLine()
		s = pairTokens(doc, row, s, lang, p.feed)
	}
	if !p.done {
		p.settle(pairToken{}) // an END that is the last token
	}
	return p.partner, p.found
}

// betweenStatements reports whether nothing is open at s but a parenthesis or a
// CASE its ';' has ended.
func (s lineState) betweenStatements() bool {
	return s.script == sqltext.State{} && s.head == sqltext.BodyHead{} && s.atomic.bodies == 0
}

// openPair is an opener waiting for its closer.
type openPair struct {
	kind pairKind
	span editor.PairSpan
}

// pairLead is what the first word of a PL/pgSQL statement makes of the rest,
// as sqlparse.PLStatementAt reads it.
type pairLead uint8

const (
	leadNone      pairLead = iota // nothing read yet
	leadOther                     // runs to its ';'
	leadCondition                 // IF, ELSIF, CASE, WHEN: to its THEN
	leadLoop                      // FOR, FOREACH, WHILE: to its LOOP
	leadEnd                       // END: to its ';'
	leadLabel                     // <<label>>
	leadDirective                 // #variable_conflict: to the end of the line
)

// pairer pairs tokens, fed in order, until it knows target's partner.
type pairer struct {
	target, partner editor.PairSpan
	found, done     bool

	open []openPair
	// held is a BEGIN or END whose meaning the next token decides.
	held     editor.PairSpan
	heldKind pairKind
	name     nameMark

	// Of a PL/pgSQL body: where its statement is, whether that is in a DECLARE
	// section, and whether the last token was a '>'.
	lead      pairLead
	declaring bool
	angle     bool
}

func (p *pairer) newLine() {
	if p.lead == leadDirective {
		p.lead = leadNone
	}
	p.angle = false
}

func (p *pairer) feed(t pairToken) {
	if p.done {
		return
	}
	p.settle(t)
	if p.done {
		return
	}
	named := t.lex == sqltext.KindWord && p.name.names()
	p.name = p.name.next(t.lex, t.text)

	switch t.kind {
	case pairQuoteOpen:
		// What is inside is a text of its own.
		p.push(t.kind, t.span)
		p.lead, p.declaring, p.name = leadNone, false, nameMark{}
		return
	case pairQuoteClose:
		p.close(t.span, pairQuoteOpen)
		p.lead, p.declaring, p.name = leadOther, false, nameMark{}
		return
	case pairInnerOpen:
		p.push(t.kind, t.span)
	case pairInnerClose:
		p.close(t.span, pairInnerOpen)
	case pairParenOpen, pairBracketOpen:
		p.push(t.kind, t.span)
	case pairParenClose:
		p.close(t.span, pairParenOpen)
	case pairBracketClose:
		p.close(t.span, pairBracketOpen)
	}
	if t.punct() == ';' {
		p.statement()
		return
	}
	plpgsql := t.lang == sqltext.LangPLpgSQL && !p.inAtomic()
	switch {
	case plpgsql:
		p.plpgsql(t, named)
	case named:
	case t.kind == pairCase:
		p.push(pairCase, t.span)
	case t.kind == pairBegin:
		p.held, p.heldKind = t.span, pairBegin
	case t.kind == pairEnd:
		p.close(t.span, pairCase, pairAtomic)
	}
	p.unpaired(t.span)
}

// plpgsql takes a token of a PL/pgSQL body. A word opens a block only where its
// statement starts: the IF of DROP TABLE IF EXISTS and a column named begin do
// not.
func (p *pairer) plpgsql(t pairToken, named bool) {
	angle := p.angle
	p.angle = t.punct() == '>'
	if t.lex != sqltext.KindWord || named {
		switch {
		case p.lead == leadLabel && p.angle && angle:
			p.lead = leadNone
		case p.lead != leadNone:
		case t.punct() == '<':
			p.lead = leadLabel
		case t.punct() == '#':
			p.lead = leadDirective
		default:
			p.lead = leadOther
		}
		return
	}
	switch {
	case p.lead == leadEnd, p.lead == leadLabel, p.lead == leadDirective:
		return
	case t.kind == pairEnd:
		if p.inCase() {
			p.close(t.span, pairCase)
			return
		}
		p.statement() // a missing ';'
		p.held, p.heldKind, p.lead = t.span, pairEnd, leadEnd
		return
	case p.declaring && t.kind == pairBegin:
		p.statement() // nothing declared can be named BEGIN
	case p.lead != leadNone && t.kind == pairCase:
		p.push(pairCase, t.span)
		return
	case t.kind == pairLoop && (p.lead == leadNone || p.lead == leadLoop):
		p.statement()
		p.push(pairLoop, t.span)
		return
	case p.inCase(): // its own THEN and ELSE
		return
	case p.lead == leadCondition && t.is("THEN"):
		p.statement()
		return
	case t.is("ELSE"):
		p.statement()
		return
	case t.is("ELSIF"), t.is("ELSEIF"):
		p.statement()
		p.lead = leadCondition
		return
	case p.lead != leadNone:
		if t.kind == pairBegin { // CREATE FUNCTION ... BEGIN ATOMIC
			p.held, p.heldKind = t.span, pairBegin
		}
		return
	}

	// The first word of a statement.
	p.lead = leadOther
	switch {
	case t.kind == pairBegin:
		p.push(pairBegin, t.span)
		p.lead, p.declaring = leadNone, false
	case t.is("DECLARE"):
		p.lead, p.declaring = leadNone, true
	case t.is("EXCEPTION") && !p.declaring:
		p.lead = leadNone
	case t.kind == pairIf:
		p.push(pairIf, t.span)
		p.lead = leadCondition
	case t.kind == pairCase:
		p.push(pairCaseStmt, t.span)
		p.lead = leadCondition
	case t.is("WHEN"):
		p.lead = leadCondition
	case t.is("FOR"), t.is("FOREACH"), t.is("WHILE"):
		p.lead = leadLoop
	}
}

// settle gives the held BEGIN or END its meaning, next being the token after
// it.
func (p *pairer) settle(next pairToken) {
	span, kind := p.held, p.heldKind
	p.heldKind = pairNone
	switch kind {
	case pairBegin:
		if next.is("ATOMIC") {
			p.statement()
			p.push(pairAtomic, span)
		}
	case pairEnd:
		// It may close past an inner block not finished yet, but END IF not
		// past a BEGIN.
		switch {
		case next.is("IF"):
			p.close(span, pairIf)
		case next.is("LOOP"):
			p.close(span, pairLoop)
		case next.is("CASE"):
			p.close(span, pairCaseStmt)
		default:
			p.close(span, pairBegin)
		}
	default:
		return
	}
	p.unpaired(span)
}

// statement starts a new statement. It drops the openers none can be inside:
// an unclosed parenthesis or CASE must not take a later statement's closer.
func (p *pairer) statement() {
	n := len(p.open)
	for n > 0 && !p.open[n-1].kind.block() {
		n--
	}
	p.truncate(n)
	p.lead = leadNone
}

// inCase reports whether a CASE expression is open in this statement.
func (p *pairer) inCase() bool {
	for i := len(p.open) - 1; i >= 0 && !p.open[i].kind.block(); i-- {
		if p.open[i].kind == pairCase {
			return true
		}
	}
	return false
}

// inAtomic reports whether the innermost block is a BEGIN ATOMIC body, whose
// statements are SQL.
func (p *pairer) inAtomic() bool {
	for i := len(p.open) - 1; i >= 0; i-- {
		if k := p.open[i].kind; k.block() {
			return k == pairAtomic
		}
	}
	return false
}

func (p *pairer) push(k pairKind, span editor.PairSpan) {
	p.open = append(p.open, openPair{k, span})
}

// close pairs span with the innermost opener of one of kinds, never looking
// past a BEGIN or a dollar quote: with none, span pairs with nothing. A bracket
// needs no other bound, as no block opens inside one (statement).
func (p *pairer) close(span editor.PairSpan, kinds ...pairKind) {
	for i := len(p.open) - 1; i >= 0; i-- {
		k := p.open[i].kind
		for _, want := range kinds {
			if k == want {
				p.closeAt(i, span)
				return
			}
		}
		switch k {
		case pairBegin, pairAtomic:
			if kinds[0] != pairQuoteOpen {
				return
			}
		case pairQuoteOpen:
			return
		}
	}
}

// closeAt pairs span with open[i], dropping the unclosed openers inside it.
func (p *pairer) closeAt(i int, span editor.PairSpan) {
	switch p.target {
	case span:
		p.partner, p.found, p.done = p.open[i].span, true, true
	case p.open[i].span:
		p.partner, p.found, p.done = span, true, true
	default:
		p.truncate(i + 1)
		p.open = p.open[:i]
	}
}

// truncate drops open[n:]; if target is one of them it has no partner.
func (p *pairer) truncate(n int) {
	for _, o := range p.open[n:] {
		if o.span == p.target {
			p.done = true
		}
	}
	p.open = p.open[:n]
}

// unpaired ends the search if span, a token just taken, is target and neither
// open nor held: it pairs with nothing.
func (p *pairer) unpaired(span editor.PairSpan) {
	if span != p.target || p.done || p.heldKind != pairNone && p.held == span {
		return
	}
	if n := len(p.open); n == 0 || p.open[n-1].span != span {
		p.done = true
	}
}
