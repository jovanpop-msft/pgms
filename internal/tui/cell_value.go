package tui

import (
	"context"
	"strings"
	"time"

	"github.com/radix29/pgms/internal/format"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/pgms/internal/sqltext"
	"github.com/radix29/pgms/internal/tui/sqledit"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/theme"
)

// cell_value.go is Show Value for a result cell that is a document or a
// picture: gossms's cell_value.go at 1613e24866d7, keyed by the column's type
// OID (query.KindOf) rather than SQL Server's declared type names.

// cellValueKind is what a result-set cell's text was recognised as, and so
// which highlighter and panel title it gets. cellPlain means the grid's own
// value popup handles it, unchanged.
type cellValueKind int

const (
	cellPlain cellValueKind = iota
	cellXML
	cellJSON
	cellPicture
)

// classifyCellKind decides how Show Value displays value, a cell of a column
// of kind k. The type wins over the text: a json or jsonb column always
// opens as JSON, an xml one as XML (a fragment need not start with '<'), a
// bytea as a picture when its leading bytes are one. Only a text-kind column
// (text, varchar, a user type) is sniffed by shape.
func classifyCellKind(k query.ColumnKind, value string) cellValueKind {
	if strings.TrimSpace(value) == "" {
		return cellPlain // nothing to open; a NULL never gets here (controls.NullSource)
	}
	switch k {
	case query.KindJSON:
		return cellJSON
	case query.KindXML:
		return cellXML
	case query.KindBytea:
		if _, ok := sniffPictureHex(value); ok {
			return cellPicture
		}
		return cellPlain
	case query.KindText:
		return classifyCellValue(value)
	}
	return cellPlain
}

// classifyCellValue sniffs a text cell's shape: a JSON object or array, or an
// XML document. Every test reads a bounded prefix, never a parse: this runs
// on the UI goroutine and a text cell can be megabytes.
//
// PostgreSQL's own text output is full of brackets that are neither: an
// array is {…} ({"a b",c} starts like a JSON object), a circle <(0,0),2>, a
// range [1,5). So a '{' must open a JSON member (a string, then ':'), a '['
// must close with ']' and start like a JSON element, and a '<' must open a
// tag, a declaration or a processing instruction.
func classifyCellValue(s string) cellValueKind {
	t := strings.TrimSpace(s)
	if len(t) < 2 {
		return cellPlain
	}
	first, last := t[0], t[len(t)-1]
	switch {
	case first == '<' && last == '>' && xmlStart(t[1]):
		return cellXML
	case first == '{' && last == '}' && jsonObjectLike(t):
		return cellJSON
	case first == '[' && last == ']' && jsonArrayLike(t):
		return cellJSON
	}
	return cellPlain
}

// xmlStart reports whether c, the character after a leading '<', can open
// an XML tag, declaration or processing instruction.
func xmlStart(c byte) bool {
	return c == '?' || c == '!' || c == '_' || c == ':' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c >= 0x80
}

// jsonSniffLen bounds how far jsonObjectLike reads for the first member's
// colon.
const jsonSniffLen = 4096

// jsonObjectLike reports whether t, which starts with '{', opens with a JSON
// member: a string, then ':'. A PostgreSQL array's first element is followed
// by ',' or '}', never ':'.
func jsonObjectLike(t string) bool {
	i := skipJSONSpace(t, 1)
	if i >= len(t) || t[i] != '"' {
		return false
	}
	for i++; i < len(t) && i < jsonSniffLen; i++ {
		switch t[i] {
		case '\\':
			i++
		case '"':
			j := skipJSONSpace(t, i+1)
			return j < len(t) && t[j] == ':'
		}
	}
	return false
}

// jsonArrayLike reports whether t, which starts with '[' and ends with ']',
// starts its first element like a JSON value. A range ([1,5)) never gets
// here: it does not end with ']' unless inclusive ([1,5]), and that one is
// two numbers, which this accepts — a JSON array of numbers it reads the same.
func jsonArrayLike(t string) bool {
	i := skipJSONSpace(t, 1)
	if i >= len(t) {
		return false
	}
	switch c := t[i]; c {
	case '"', '{', '[', ']', '-', 't', 'f', 'n':
		return true
	default:
		return '0' <= c && c <= '9'
	}
}

// skipJSONSpace is the index of the first non-whitespace byte of t at or
// after i.
func skipJSONSpace(t string, i int) int {
	for i < len(t) && (t[i] == ' ' || t[i] == '\t' || t[i] == '\n' || t[i] == '\r') {
		i++
	}
	return i
}

// columnKind is the kind of the active result set's column col, KindText
// when there is none.
func (p *QueryPanel) columnKind(col int) query.ColumnKind {
	set, ok := p.activeResultSet()
	if !ok || col < 0 || col >= len(set.ColumnOIDs) {
		return query.KindText
	}
	return query.KindOf(set.ColumnOIDs[col])
}

// openCellValuePanel shows a structured cell value in a new panel: JSON
// pretty-printed and highlighted, XML highlighted, a picture as terminal art.
// Reports whether it took the value; a plain one is left to the grid's
// popup. A panel rather than a highlighted popup for the reason gossms gives:
// the popup wraps, and wrapped drawing scans a line's colour runs per column.
func (a *App) openCellValuePanel(k query.ColumnKind, column, value string) bool {
	switch classifyCellKind(k, value) {
	case cellJSON:
		return a.openValuePanel(column, format.LangJSON, prettyJSON(value, a.cfg.IndentWidth))
	case cellXML:
		return a.openValuePanel(column, format.LangXML, value)
	case cellPicture:
		return a.openPicturePanel(column, value)
	}
	return false
}

// prettyJSONTimeout bounds Show Value's pretty-printing, which runs on the
// UI goroutine: a JSON cell is rarely large, and one too large to lay out in
// this long opens as stored.
const prettyJSONTimeout = 500 * time.Millisecond

// prettyJSON lays a JSON document out one member per line, indented by
// indent: jsonb's output and a json column's stored text are both one line.
// Text that does not parse, or a layout that does not finish in time, is
// returned as it was.
func prettyJSON(value string, indent int) string {
	ctx, cancel := context.WithTimeout(context.Background(), prettyJSONTimeout)
	defer cancel()
	out, err := format.Format(ctx, format.LangJSON, value, format.Options{IndentWidth: indent})
	if err != nil {
		return value
	}
	return out
}

// setLanguage makes l the panel's language and gives the editor l's
// highlighter (none for plain text) and, for SQL, its paired-token marks, smart
// indent, line comment, word rule and tab expansion (the other languages keep
// every tab, so set the language before the text). Completion and statement
// selection check p.lang when asked. A fresh highlighter each time: the built-ins carry
// per-Editor state and must not be shared (controls.SetHighlighter).
func (p *QueryPanel) setLanguage(l format.Language) {
	p.lang = l
	var h editor.Highlighter
	var pairs editor.PairFinder
	var tabs editor.DataSpans
	var indent func(left string) int
	var comment string
	var word func(r rune) bool
	switch l {
	case format.LangSQL:
		h, pairs, tabs = sqledit.Highlighter(theme.Active()), sqledit.PairAt, sqledit.TabData
		indent, comment = sqledit.IndentRule(p.editor), sqledit.LineComment
		word = sqltext.IsWordContinue
	case format.LangXML:
		h = editor.XMLHighlighter(theme.Active())
	case format.LangJSON:
		h = editor.JSONHighlighter(theme.Active())
	}
	p.editor.SetHighlighter(h)
	p.editor.SetPairFinder(pairs)
	p.editor.SetTabExpansion(tabs)
	p.editor.SetIndentRule(indent)
	p.editor.SetLineComment(comment)
	p.editor.SetWordRune(word)
	p.editor.CloseCompletion()
}

// openValuePanel puts one cell's value in a new, unconnected query panel
// titled after its column plus lang's extension, highlighted as lang.
func (a *App) openValuePanel(column string, lang format.Language, value string) bool {
	title := lang.String()
	if column != "" {
		title = column + lang.Ext()
	}
	a.queryPanelCnt++
	qp := NewQueryPanel(a, title)
	qp.setLanguage(lang) // before the text: only SQL has code tabs to expand
	qp.editor.SetText(value)
	// Read back from the editor, not from value: SetText folds CRLF, so
	// seeding from value would leave the panel born dirty.
	qp.markSaved()
	a.panels.SetActiveIndex(a.panels.AddPanel(qp))
	a.focusPanels()
	a.setStatus("Opened " + title)
	return true
}
