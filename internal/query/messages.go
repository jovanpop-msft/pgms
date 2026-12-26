package query

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgms/internal/sqltext"
)

// Messages are worded as psql words them, with its VERBOSITY verbose
// SQLSTATE after the severity, so what a PostgreSQL user reads in psql they
// read here:
//
//	ERROR:  42P01: relation "nosuch" does not exist
//	LINE 3: SELECT * FROM nosuch;
//	                      ^
//	HINT:  …

// errorMessage is the Messages entry for the server's error pe, raised by
// statement st of a script taken from the editor at origin. Its position,
// when it has one, is a 1-based character offset into st.Text, which gives
// the editor line and column and psql's LINE/caret pair. An error inside a
// function's query (PL/pgSQL's PERFORM, a SQL function) has an internal
// position instead, into the QUERY text: psql quotes that line, numbered
// within the query, and the editor has no line to go to.
func errorMessage(pe *pgconn.PgError, st sqltext.Statement, origin Origin) Message {
	m := Message{IsError: true, Err: pe}
	var b strings.Builder
	writeHeader(&b, pe.Severity, pe.Code, pe.Message)
	switch {
	case pe.Position > 0:
		if row, col, text, ok := positionIn(st.Text, int(pe.Position)); ok {
			scriptCol := col
			if row == 0 {
				scriptCol += st.Col
			}
			m.Line, m.Col = origin.editorPos(st.Line+row, scriptCol)
			// The caret sits under the statement's line as psql quotes it.
			writeCaret(&b, m.Line, text, col)
		}
	case pe.InternalPosition > 0 && pe.InternalQuery != "":
		if row, col, text, ok := positionIn(pe.InternalQuery, int(pe.InternalPosition)); ok {
			writeCaret(&b, row+1, text, col)
		}
	}
	writeFields(&b, pe.Detail, pe.Hint)
	if pe.InternalQuery != "" {
		b.WriteString("\nQUERY:  ")
		b.WriteString(pe.InternalQuery)
	}
	if pe.Where != "" {
		b.WriteString("\nCONTEXT:  ")
		b.WriteString(pe.Where)
	}
	m.Text = b.String()
	return m
}

// writeCaret writes psql's LINE n: pair: line text, then a caret under its
// character col.
func writeCaret(b *strings.Builder, n int, text string, col int) {
	label := "LINE " + strconv.Itoa(n) + ": "
	b.WriteString("\n")
	b.WriteString(label)
	b.WriteString(text)
	b.WriteString("\n")
	b.WriteString(strings.Repeat(" ", len(label)+col))
	b.WriteString("^")
}

// noticeMessage is the Messages entry for the server's notice n (RAISE
// NOTICE, a WARNING, a DROP … IF EXISTS that found nothing). Its CONTEXT is
// left out, as psql's default SHOW_CONTEXT errors leaves it: every RAISE
// in a function would otherwise carry a line naming the function. Its
// SQLSTATE is written as an error's is, except 00000 (successful
// completion), which every plain RAISE NOTICE carries and says nothing.
func noticeMessage(n *pgconn.Notice) Message {
	code := n.Code
	if code == "00000" {
		code = ""
	}
	var b strings.Builder
	writeHeader(&b, n.Severity, code, n.Message)
	writeFields(&b, n.Detail, n.Hint)
	return Message{Text: b.String(), Notice: n}
}

// notificationText is a LISTEN/NOTIFY notification as psql prints it after the
// statement it was read with.
func notificationText(n *pgconn.Notification) string {
	payload := ""
	if n.Payload != "" {
		payload = fmt.Sprintf(" with payload \"%s\"", n.Payload)
	}
	return fmt.Sprintf("Asynchronous notification \"%s\"%s received from server process with PID %d.", n.Channel, payload, n.PID)
}

// writeHeader writes psql's first line: severity, SQLSTATE when given, text.
func writeHeader(b *strings.Builder, severity, code, text string) {
	if severity == "" {
		severity = "ERROR"
	}
	b.WriteString(severity)
	b.WriteString(":  ")
	if code != "" {
		b.WriteString(code)
		b.WriteString(": ")
	}
	b.WriteString(text)
}

// writeFields writes the DETAIL and HINT lines that are set.
func writeFields(b *strings.Builder, detail, hint string) {
	if detail != "" {
		b.WriteString("\nDETAIL:  ")
		b.WriteString(detail)
	}
	if hint != "" {
		b.WriteString("\nHINT:  ")
		b.WriteString(hint)
	}
}

// positionIn resolves a server error position — 1-based, counted in
// characters from the start of text — to the 0-based line and rune column it
// falls on, and that line's text with tabs as single spaces, so a caret
// written under it lines up. Line ends count as sqltext counts them: CRLF,
// lone CR and LF each end one line. A position past the end (the server
// points just after the text for "syntax error at end of input") lands after
// the last character. ok is false for a position below 1.
func positionIn(text string, pos int) (row, col int, line string, ok bool) {
	if pos < 1 {
		return 0, 0, "", false
	}
	rs := []rune(text)
	target := min(pos-1, len(rs))
	lineStart := 0
scan:
	for i := 0; i < target; {
		switch {
		case rs[i] == '\r' && i+1 < len(rs) && rs[i+1] == '\n':
			if i+1 == target {
				// The position names the LF of a CRLF: the line's end.
				target = i
				break scan
			}
			i += 2
		case rs[i] == '\r' || rs[i] == '\n':
			i++
		default:
			i++
			continue
		}
		row++
		lineStart = i
	}
	col = target - lineStart
	end := lineStart
	for end < len(rs) && rs[end] != '\n' && rs[end] != '\r' {
		end++
	}
	line = strings.ReplaceAll(string(rs[lineStart:end]), "\t", " ")
	return row, col, line, true
}
