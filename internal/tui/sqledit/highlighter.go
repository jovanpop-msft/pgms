package sqledit

import (
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/sqltext"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/theme"
)

// Highlighter is the PostgreSQL syntax highlighter for an editor.Editor.
//
// It colours what sqltext.Next lexes — the lexer the executor splits scripts
// by and Ctrl+Enter selects statements by — so a keyword inside a "quoted"
// identifier is not coloured, and a "/*" inside one opens no comment. Every
// string form (E'x', U&'x', B'1', X'f') is a string with its prefix, and so is
// a dollar quote, delimiters included. The exception is a routine's body, of
// CREATE FUNCTION, CREATE PROCEDURE or DO in sql or plpgsql: its delimiters
// are string-coloured and what they hold is coloured as code (body.go,
// docs/ui-rules.md § pgMS-specific). Block comments nest.
// A literal, identifier, dollar quote or comment left open at the end of a
// line carries onto the next, as it does for the server.
//
// The state each line begins in comes from stateAt, the Document's cache (see
// editor.LineStateAt): replaying every prior line per row would be O(H*N) per
// Draw, and Draw runs on every event. The cache lives on the Document, not in
// this closure, so LineState reads the same states instead of lexing the script
// a second time, and the returned Highlighter holds no state.
func Highlighter(p *theme.Palette) editor.Highlighter {
	return func(doc *editor.Document, idx int) []editor.ColorRun {
		return highlightLine(p, doc, idx, sqltext.LangSQL)
	}
}

// BodyHighlighter is Highlighter for an editor holding a routine's body alone,
// without the CREATE or the quotes around it. language names the routine's
// language and is asked on every call, so a picker beside the editor recolours
// it. A body in neither sql nor plpgsql is plain text.
func BodyHighlighter(p *theme.Palette, language func() string) editor.Highlighter {
	return func(doc *editor.Document, idx int) []editor.ColorRun {
		lang := sqltext.LanguageOf([]rune(language()))
		if lang == sqltext.LangOther {
			return nil
		}
		return highlightLine(p, doc, idx, lang)
	}
}

// highlightLine colours line idx of doc, whose text outside any dollar quote
// is in lang.
func highlightLine(p *theme.Palette, doc *editor.Document, idx int, lang sqltext.BodyLang) []editor.ColorRun {
	// Built per call, not once: p is the live palette, so a theme switch
	// recolours an open editor.
	kwStyle := theme.On(p.EditorBg, p.EditorKeyword).Bold(!p.EditorKeywordPlain)
	fnStyle := theme.On(p.EditorBg, orColor(p.EditorSystemFunction, p.EditorKeyword)).Bold(!p.EditorKeywordPlain)
	strStyle := theme.On(p.EditorBg, p.EditorString)
	cmtStyle := theme.On(p.EditorBg, p.EditorComment)
	numStyle := theme.On(p.EditorBg, p.EditorNumber)
	// Operators and system objects are plain text unless the palette gives
	// them a colour of their own; a run in plain text would change nothing
	// on screen, so none is emitted.
	opColor, sysColor := orColor(p.EditorOperator, p.Text), orColor(p.EditorSystemObject, p.Text)
	colorOps, colorSys := opColor != p.Text, sysColor != p.Text
	opStyle := theme.On(p.EditorBg, opColor)
	sysStyle := theme.On(p.EditorBg, sysColor)
	line := doc.Line(idx)
	runs := make([]editor.ColorRun, 0, 8)
	stateAt(doc, idx).scan(line, func(t sqltext.Token, in sqltext.BodyLang, sysPart uint8) {
		if in == sqltext.LangSQL {
			in = lang // the text's own, or a body in SQL inside it
		}
		if !colorSys {
			sysPart = 0
		}
		switch t.Kind {
		case sqltext.KindComment:
			runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: cmtStyle})
		case sqltext.KindString, sqltext.KindDollarString:
			runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: strStyle})
		case sqltext.KindNumber:
			runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: numStyle})
		case sqltext.KindPunct:
			if sysPart == 1 { // the '.' after the schema
				runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: sysStyle})
			} else if colorOps {
				runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: opStyle})
			}
		case sqltext.KindQuotedIdent:
			// pg_catalog."char" is as much the catalog's as pg_catalog.int4.
			if sysPart == 2 {
				runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: sysStyle})
			}
		case sqltext.KindWord:
			word := line[t.Start:t.End]
			switch {
			case sysPart == 2:
				runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: sysStyle})
			case colorSys && t.End < len(line) && line[t.End] == '.' && foldedIn(word, systemSchemas):
				runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: sysStyle})
			case p.EditorOperatorWordsAsOperators && foldedIn(word, sqlOperatorWords):
				if colorOps {
					runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: opStyle})
				}
			case foldedIn(word, sqlSystemFunctions):
				runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: fnStyle})
			case isSQLKeyword(word), in == sqltext.LangPLpgSQL && foldedIn(word, plpgsqlKeywords):
				runs = append(runs, editor.ColorRun{Start: t.Start, Len: t.End - t.Start, Style: kwStyle})
			}
		}
	})
	return runs
}

// lineStatesKey owns the Document's PostgreSQL line-state cache
// (editor.LineStateAt).
type lineStatesKey struct{}

// LineState returns the lexer state line row of doc begins in — inside a
// string, dollar quote, comment (with its nesting depth) or quoted identifier
// carried over from the lines above, or sqltext.ModeNormal. A line-oriented
// rewrite of SQL checks it before treating the line as code. It reads the cache
// Highlighter fills, so after a Draw it costs nothing, and an edit costs only
// the lines whose state changed.
//
// It is the script's state, as the executor lexes it: a line in a routine's
// body is in a dollar quote, though Highlighter colours it as code.
func LineState(doc *editor.Document, row int) sqltext.State {
	return stateAt(doc, row).script
}

// stateAt is the highlighter's whole state at the start of line row of doc.
func stateAt(doc *editor.Document, row int) lineState {
	return editor.LineStateAt(doc, lineStatesKey{}, row, lineState{}, lineEnd)
}

// maxSQLKeywordLen bounds isSQLKeyword's stack buffer, so it must be a
// constant. TestSQLKeywordsFitTheFoldBuffer fails if a keyword outgrows it.
const maxSQLKeywordLen = 32

// isSQLKeyword reports whether word is in sqlKeywords, ignoring case, without
// allocating: it runs per word per visible line on every Draw.
//
// Case is ignored as the server folds an unquoted word to lower case before
// matching keywords; a "quoted" word is a KindQuotedIdent and never gets here.
func isSQLKeyword(word []rune) bool {
	return foldedIn(word, sqlKeywords)
}

// foldedIn reports whether word is in set, whose keys are upper case, ignoring
// case and without allocating. The word is ASCII-uppercased into a stack array,
// and Go compiles a map index on string(byteSlice) without copying. A word
// longer than any keyword, or with a non-ASCII rune, cannot be one.
func foldedIn(word []rune, set map[string]bool) bool {
	if len(word) > maxSQLKeywordLen {
		return false
	}
	var scratch [maxSQLKeywordLen]byte
	for i, c := range word {
		if c >= utf8.RuneSelf {
			return false
		}
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		scratch[i] = byte(c)
	}
	return set[string(scratch[:len(word)])]
}

// orColor is c, or fallback when the palette leaves c unset.
func orColor(c, fallback tcell.Color) tcell.Color {
	if c == tcell.ColorDefault {
		return fallback
	}
	return c
}
