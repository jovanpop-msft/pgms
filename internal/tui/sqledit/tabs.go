package sqledit

import (
	"github.com/radix29/pgms/internal/sqltext"
	"github.com/radix29/tuikit/controls/editor"
)

// TabData is PostgreSQL's editor.DataSpans: the string literals, dollar quotes
// and quoted identifiers on line row, and the whole of a row after COPY … FROM
// STDIN, where a tab is part of a value or a name and must reach the server and
// the saved file as typed. Anywhere else, comments included, a tab is layout,
// which the editor turns into spaces.
//
// A routine's body is a dollar quote like any other here: the server stores it
// as written, whatever its language.
func TabData(doc *editor.Document, row int) []editor.LineSpan {
	var spans []editor.LineSpan
	line := doc.Line(row)
	st := editor.LineStateAt(doc, tabStatesKey{}, row, tabState{}, tabLineEnd)
	if st.copy == copyRows {
		return []editor.LineSpan{{Start: 0, Len: len(line)}}
	}
	st.scan(line, func(t sqltext.Token) {
		switch t.Kind {
		case sqltext.KindString, sqltext.KindDollarString, sqltext.KindQuotedIdent:
			spans = append(spans, editor.LineSpan{Start: t.Start, Len: t.End - t.Start})
		}
	})
	return spans
}

// copyStep is how far the text has come towards the rows of a COPY … FROM STDIN.
type copyStep uint8

const (
	copyStart copyStep = iota // at the start of a statement
	copyNone                  // in a statement that is no COPY
	copyWord                  // after COPY
	copyFrom                  // directly after COPY's FROM
	copyStdin                 // after COPY … FROM STDIN, its ';' to come
	copyEnded                 // that ';' read: the rows start on the next line
	copyRows                  // in the rows, up to a line holding only \.
)

// tabStatesKey owns the Document's TabData cache (editor.LineStateAt).
type tabStatesKey struct{}

// tabState is the state a line begins in for TabData. Unlike LineState it knows
// COPY's rows, which are not SQL: a lone quote in one opens no literal.
type tabState struct {
	script sqltext.State
	copy   copyStep
	meta   bool // after a psql meta-command's backslash, up to the end of the line
}

// tabLineEnd is editor.LineStateAt's step.
func tabLineEnd(line []rune, s tabState) tabState {
	if s.copy == copyRows {
		if string(line) == `\.` {
			return tabState{}
		}
		return s
	}
	s = s.scan(line, nil)
	switch {
	case s.copy == copyEnded, s.meta && s.copy == copyStdin: // \copy has no ';', \g is one
		return tabState{copy: copyRows}
	case s.meta: // its line ends a quote or comment left open too: \echo don't
		return tabState{}
	}
	s.script = s.script.NextLine()
	return s
}

// scan lexes line, which is no COPY row, and returns the state at its end.
// emit, when not nil, gets each token.
func (s tabState) scan(line []rune, emit func(sqltext.Token)) tabState {
	for i := 0; ; {
		var t sqltext.Token
		t, s.script = sqltext.Next(line, i, len(line), s.script)
		if t.Kind == sqltext.KindEnd {
			return s
		}
		i = t.End
		if emit != nil {
			emit(t)
		}
		if t.Kind == sqltext.KindPunct && line[t.Start] == '\\' && t.End < len(line) && line[t.End] == ';' {
			continue // psql's \; is a ';' that does not send the statement yet
		}
		if t.Kind != sqltext.KindComment {
			s.next(t.Kind, line[t.Start:t.End])
		}
	}
}

// next moves s.copy and s.meta past one token.
func (s *tabState) next(kind sqltext.Kind, text []rune) {
	word := func(keyword string) bool { return kind == sqltext.KindWord && sqltext.WordIs(text, keyword) }
	switch {
	case s.copy == copyEnded: // psql runs the rest of the line after the rows
	case kind == sqltext.KindPunct && text[0] == ';':
		if s.copy == copyStdin {
			s.copy = copyEnded
		} else {
			s.copy = copyStart
		}
	case !s.meta && kind == sqltext.KindPunct && text[0] == '\\':
		// SQL has no backslash of its own, so one in a statement is psql's too:
		// \g, \gset. The next line starts a statement, or is read as if it did:
		// no line inside one starts with COPY.
		s.meta = true
	case s.copy == copyStart && word("COPY"):
		s.copy = copyWord
	case s.copy == copyStart:
		s.copy = copyNone
	case s.copy == copyFrom && (word("STDIN") || word("STDOUT")): // the server takes either
		s.copy = copyStdin
	case s.copy == copyWord || s.copy == copyFrom:
		s.copy = copyWord
		if word("FROM") {
			s.copy = copyFrom
		}
	}
}
