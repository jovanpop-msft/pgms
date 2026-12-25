package sqledit

import (
	"strings"

	"github.com/radix29/pgms/internal/sqltext"
	"github.com/radix29/tuikit/controls/editor"
)

// LineComment is PostgreSQL's line-comment prefix, which Ctrl+/ inserts and
// strips (editor.Editor.SetLineComment).
const LineComment = "--"

// Configure gives e PostgreSQL's word rules for completion: where a name
// starts (sqltext.WordStart, so a$1 is one name and 1 or $1 starts none) and
// which keystrokes may open the popup (CompletionTrigger), its line-comment
// prefix (LineComment) and which tabs are data (TabData), has a double-click
// and Ctrl+F3 take a$1 and $1 whole (sqltext.IsWordContinue), and has it mark
// invisible characters, which PostgreSQL reads as part of a name and reports as a
// syntax error or an unknown column. The highlighter and the indent rule are separate, as not every SQL editor wants both: pass Highlighter to
// NewEditor/SetHighlighter and IndentRule(e) to SetIndentRule.
func Configure(e *editor.Editor) {
	e.SetWordStart(sqltext.WordStart)
	e.SetCompletionTrigger(CompletionTrigger)
	e.SetLineComment(LineComment)
	e.SetTabExpansion(TabData)
	e.SetWordRune(sqltext.IsWordContinue)
	e.SetMarkInvisibles(true)
}

// CompletionTrigger reports whether the text left of col begins a name being
// typed, so a typed character may open the completion popup: a word touches
// col (sqltext.WordStart, which starts a word only at a letter, '_' or a
// non-ASCII rune), or col follows a '"' opening a quoted identifier, which
// opens the popup on its own as a quoted name has no other first keystroke. A
// space, '.', a digit starting a numeric literal, a '$' starting a parameter
// or an empty line never does.
//
// PostgreSQL has no T-SQL '#' or '@' name sigil: both are operator runes
// (XOR, absolute value), so typing one opens nothing.
func CompletionTrigger(line []rune, col int) bool {
	if col <= 0 || col > len(line) {
		return false
	}
	return sqltext.WordStart(line, col) < col || line[col-1] == '"'
}

// indentKeywords are the clause keywords that, as the last token on a line,
// open a block the next line belongs inside. Only these three, deliberately not
// BEGIN/END or JOIN: anything needing matching to a closer needs a parser, and a
// half-done one indents wrongly more often than not.
var indentKeywords = map[string]bool{"select": true, "from": true, "where": true}

// IndentRule returns the SQL smart indent for e, to pass to e.SetIndentRule: one
// extra level when the text left of the cursor ends with an open parenthesis or
// with one of indentKeywords as its last token. "Last token" keeps indentation
// from drifting right across a query: `SELECT` alone indents the column list
// that follows, `SELECT a, b` does not, so the next clause starts at the same
// column as the one above.
//
// Text ending in a comment, literal or quoted identifier adds nothing: it is not
// code, so "-- copied from" opens no block. The rule needs e because the cursor's
// line may begin inside one left open above, which left alone cannot show.
func IndentRule(e *editor.Editor) func(left string) int {
	return func(left string) int {
		row, _ := e.CursorPos()
		if !endsInCode([]rune(left), stateAt(e.Document(), row)) {
			return 0
		}
		return indentLevels(left)
	}
}

// endsInCode reports whether the last token of line, which begins in st, is
// something other than a comment, string literal or quoted identifier. A
// routine's body is code, as the highlighter reads it.
func endsInCode(line []rune, st lineState) bool {
	last := sqltext.KindEnd
	st.scan(line, func(t sqltext.Token, _ sqltext.BodyLang, _ uint8) { last = t.Kind })
	switch last {
	case sqltext.KindComment, sqltext.KindString, sqltext.KindDollarString, sqltext.KindQuotedIdent:
		return false
	}
	return true
}

// indentLevels is IndentRule for a left known to end in code.
func indentLevels(left string) int {
	if strings.HasSuffix(left, "(") {
		return 1
	}
	// The token is whatever follows the last separator; a leading "(" counts as one
	// so "VALUES (SELECT" reads as "SELECT".
	if i := strings.LastIndexAny(left, " \t("); indentKeywords[strings.ToLower(left[i+1:])] {
		return 1
	}
	return 0
}

// SelectStatementAtCursor selects the statement containing e's cursor, by
// sqltext.StatementAt's rules — the selection is what the next F5 runs.
//
// No-ops (returns false, selection untouched) if the statement at the cursor is
// empty or all white space — e.g. the cursor sits on a blank line after the
// script's last ';'.
func SelectStatementAtCursor(e *editor.Editor) bool {
	row, col := e.CursorPos()
	return selectStatement(e, sqltext.StatementAt, row, col)
}

// SelectStatementAt selects the statement picked by a mouse click at (row,
// col), by sqltext.ClickedStatementAt's rules: the query editor's triple-click
// and its double-click on a line number. It returns false, selection
// untouched, on a blank row.
func SelectStatementAt(e *editor.Editor, row, col int) bool {
	return selectStatement(e, sqltext.ClickedStatementAt, row, col)
}

func selectStatement(e *editor.Editor, at func([][]rune, int, int) (int, int, int, int, bool), row, col int) bool {
	sr, sc, er, ec, ok := at(e.Document().Lines(), row, col)
	if !ok {
		return false
	}
	e.SelectRange(sr, sc, er, ec)
	return true
}
