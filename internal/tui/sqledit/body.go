package sqledit

import "github.com/radix29/pgms/internal/sqltext"

// body.go lexes what is inside a routine's body (sqltext.BodyHead tells one from
// a string), for the highlighter and the paired tokens (pairs.go). To the server, the executor and
// Ctrl+Enter a body stays one string token (sqltext.Next).

// lineState is what the highlighter and PairAt carry from one line to the next.
// States compare with ==, as editor.LineStateAt needs.
type lineState struct {
	script sqltext.State // the script's, as the executor lexes it
	head   sqltext.BodyHead
	atomic atomicState // for partnerOf alone
	// body is the language of the dollar quote script is in, and inner the
	// lexer state inside it. Both are zero outside one.
	body  sqltext.BodyLang
	inner sqltext.State
	// sysPart walks pg_catalog "." pg_class, over a line break or a comment
	// after the dot too: 1 after a system schema directly followed by '.', 2 after that dot.
	sysPart uint8
}

// nextSysPart is sysPart after token t of line.
func nextSysPart(sysPart uint8, line []rune, t sqltext.Token) uint8 {
	switch {
	case t.Kind == sqltext.KindPunct && sysPart == 1: // the '.' seen when the schema was read
		return 2
	case t.Kind == sqltext.KindWord && sysPart != 2 && t.End < len(line) && line[t.End] == '.' &&
		foldedIn(line[t.Start:t.End], systemSchemas):
		return 1
	case t.Kind == sqltext.KindComment && sysPart == 2:
		return 2
	}
	return 0
}

// lineEnd is scan for the state alone, editor.LineStateAt's step.
func lineEnd(line []rune, s lineState) lineState { return s.scan(line, nil) }

// scan lexes line, which s is the state at the start of, and returns the state
// the next line starts in. emitTo, when not nil, gets each token with the
// language it is code of. A routine's body gives its opening delimiter, the
// tokens inside it and its closing delimiter, the delimiters as
// KindDollarString; a dollar quote inside a body is a string.
//
// emitTo also gets sysPart, as it was before the token.
func (s lineState) scan(line []rune, emitTo func(t sqltext.Token, lang sqltext.BodyLang, sysPart uint8)) lineState {
	emit := func(t sqltext.Token, lang sqltext.BodyLang) {
		if emitTo != nil {
			emitTo(t, lang, s.sysPart)
		}
		s.sysPart = nextSysPart(s.sysPart, line, t)
	}
	for i := 0; ; {
		was := s.script
		var t sqltext.Token
		t, s.script = sqltext.Next(line, i, len(line), was)
		if t.Kind == sqltext.KindEnd {
			s.script, s.inner = s.script.NextLine(), s.inner.NextLine()
			return s
		}
		i = t.End
		if t.Kind != sqltext.KindDollarString {
			s.head = s.head.Next(t.Kind, line[t.Start:t.End])
			s.atomic = s.atomic.next(t.Kind, line[t.Start:t.End])
			emit(t, sqltext.LangSQL)
			continue
		}

		from, to := t.Start, t.End
		tagLen := len([]rune(was.Tag))
		if was.Mode != sqltext.ModeDollarString { // it opens here
			s.body, s.inner = s.head.Body(), sqltext.State{}
			tagLen = 2
			for line[t.Start+tagLen-1] != '$' {
				tagLen++
			}
			from += tagLen
		}
		closed := s.script.Mode != sqltext.ModeDollarString
		if closed {
			to -= tagLen
		}
		if s.body == sqltext.LangOther {
			emit(t, sqltext.LangOther)
		} else {
			if from > t.Start {
				emit(sqltext.Token{Kind: sqltext.KindDollarString, Start: t.Start, End: from}, sqltext.LangOther)
			}
			for from < to {
				var in sqltext.Token
				in, s.inner = sqltext.Next(line, from, to, s.inner)
				if in.Kind == sqltext.KindEnd {
					break
				}
				from = in.End
				emit(in, s.body)
			}
			if closed {
				emit(sqltext.Token{Kind: sqltext.KindDollarString, Start: to, End: t.End}, sqltext.LangOther)
			}
		}
		if closed {
			s.body, s.inner = sqltext.LangUnset, sqltext.State{}
			s.head = s.head.Next(t.Kind, nil)
			s.atomic = s.atomic.next(t.Kind, nil)
		}
	}
}
