package query

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgms/internal/sqltext"
)

// positionIn counts characters, not bytes, and every line end as sqltext
// does.
func TestPositionIn(t *testing.T) {
	for _, c := range []struct {
		text      string
		pos       int
		row, col  int
		line      string
		wantFound bool
	}{
		{"SELECT x", 8, 0, 7, "SELECT x", true},
		{"SELECT 'é', y", 13, 0, 12, "SELECT 'é', y", true},
		{"SELECT\n  FROM t", 11, 1, 3, "  FROM t", true},
		{"SELECT\r\n  FROM t", 12, 1, 3, "  FROM t", true},
		{"SELECT\rFROM t", 8, 1, 0, "FROM t", true},
		// The LF of a CRLF: the end of the CR's line.
		{"SELECT\r\nx", 8, 0, 6, "SELECT", true},
		// Past the end: "syntax error at end of input".
		{"SELECT (", 9, 0, 8, "SELECT (", true},
		{"a\tb", 3, 0, 2, "a b", true},
		{"x", 0, 0, 0, "", false},
	} {
		row, col, line, ok := positionIn(c.text, c.pos)
		if ok != c.wantFound || row != c.row || col != c.col || line != c.line {
			t.Errorf("positionIn(%q, %d) = %d, %d, %q, %v; want %d, %d, %q, %v",
				c.text, c.pos, row, col, line, ok, c.row, c.col, c.line, c.wantFound)
		}
	}
}

// An error's editor line counts the script's offset and the statement's
// own start; its column the statement's start column on its first line.
func TestErrorMessage(t *testing.T) {
	st := sqltext.Statement{Text: "SELECT nope FROM t;", Line: 2, Col: 4}
	pe := &pgconn.PgError{Severity: "ERROR", Code: "42703", Message: `column "nope" does not exist`,
		Position: 8, Hint: "Perhaps you meant x.", Where: "somewhere"}
	m := errorMessage(pe, st, Origin{Line: 10})
	if m.Line != 13 || m.Col != 11 || !m.IsError || m.Err != pe {
		t.Fatalf("line %d col %d", m.Line, m.Col)
	}
	want := strings.Join([]string{
		`ERROR:  42703: column "nope" does not exist`,
		"LINE 13: SELECT nope FROM t;",
		"                ^",
		"HINT:  Perhaps you meant x.",
		"CONTEXT:  somewhere",
	}, "\n")
	if m.Text != want {
		t.Errorf("text:\n%s\nwant:\n%s", m.Text, want)
	}
	// No position: the header and fields alone, no line.
	m = errorMessage(&pgconn.PgError{Severity: "FATAL", Code: "57P01", Message: "terminating"}, st, Origin{})
	if m.Line != 0 || m.Text != "FATAL:  57P01: terminating" {
		t.Errorf("%d %q", m.Line, m.Text)
	}
}

// An executed selection's origin shifts the line, and the column of each
// script line by where that line starts in the editor; the caret stays
// under the statement's text as psql quotes it.
func TestErrorMessageOrigin(t *testing.T) {
	pe := &pgconn.PgError{Severity: "ERROR", Code: "42703", Message: "m", Position: 13}
	// Ctrl+Enter on "SELECT 1; SELECT x,\n  nope" from editor column 10 of
	// line 3: the statement's second line starts at column 4 there (a block
	// selection's left edge).
	st := sqltext.Statement{Text: "SELECT x,\n  nope", Line: 0, Col: 0}
	m := errorMessage(pe, st, Origin{Line: 3, Cols: []int{10, 4}})
	if m.Line != 5 || m.Col != 6 {
		t.Errorf("line %d col %d, want 5 6", m.Line, m.Col)
	}
	if want := "ERROR:  42703: m\nLINE 5:   nope\n          ^"; m.Text != want {
		t.Errorf("text:\n%s\nwant:\n%s", m.Text, want)
	}
	// On the selection's first line the statement's own column adds too.
	st = sqltext.Statement{Text: "SELECT nope", Line: 0, Col: 3}
	pe.Position = 8
	if m = errorMessage(pe, st, Origin{Line: 3, Cols: []int{10}}); m.Line != 4 || m.Col != 20 {
		t.Errorf("first line: line %d col %d, want 4 20", m.Line, m.Col)
	}
}

// An error inside a function's query: psql's caret under the QUERY text's
// line, numbered within it; DETAIL and HINT before QUERY, CONTEXT last.
func TestErrorMessageInternalPosition(t *testing.T) {
	pe := &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: "42703", Message: "m",
		InternalQuery: "SELECT a\n FROM nope", InternalPosition: 16, Detail: "d", Hint: "h", Where: "w"}
	m := errorMessage(pe, sqltext.Statement{Text: "DO $$…$$"}, Origin{Line: 7})
	want := strings.Join([]string{
		"ERROR:  42703: m",
		"LINE 2:  FROM nope",
		"              ^",
		"DETAIL:  d",
		"HINT:  h",
		"QUERY:  SELECT a",
		" FROM nope",
		"CONTEXT:  w",
	}, "\n")
	if m.Text != want || m.Line != 0 {
		t.Errorf("line %d text:\n%s\nwant:\n%s", m.Line, m.Text, want)
	}
}

// A notice leaves CONTEXT out, as psql's default does, and SQLSTATE 00000.
func TestNoticeMessage(t *testing.T) {
	m := noticeMessage(&pgconn.Notice{Severity: "WARNING", Code: "25P01", Message: "w", Detail: "d", Where: "PL/pgSQL"})
	if m.Text != "WARNING:  25P01: w\nDETAIL:  d" || m.Notice == nil || m.IsError {
		t.Errorf("%+v", m)
	}
	m = noticeMessage(&pgconn.Notice{Severity: "NOTICE", Code: "00000", Message: "n"})
	if m.Text != "NOTICE:  n" {
		t.Errorf("%q", m.Text)
	}
}

// Severity is the untranslated one, so a German server's FEHLER still
// matches ERROR.
func TestMessageSeverity(t *testing.T) {
	for _, c := range []struct {
		m    Message
		want string
	}{
		{Message{IsError: true, Err: &pgconn.PgError{Severity: "FEHLER", SeverityUnlocalized: "ERROR"}}, "ERROR"},
		{Message{Notice: &pgconn.Notice{Severity: "WARNUNG", SeverityUnlocalized: "WARNING"}}, "WARNING"},
		{Message{Notice: &pgconn.Notice{Severity: "INFO"}}, "INFO"},
		{Message{IsError: true, Text: "conn lost"}, "ERROR"},
		{Message{Tag: "SELECT 1"}, ""},
	} {
		if got := c.m.Severity(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.m, got, c.want)
		}
	}
}

func TestRefused(t *testing.T) {
	for text, want := range map[string]string{
		"SELECT 1":                                            "",
		"COPY t TO STDOUT":                                    "COPY",
		"copy t (a) from stdin with csv":                      "COPY",
		"COPY t TO '/tmp/x'":                                  "",
		"COPY (SELECT 'stdin') TO '/tmp/x'":                   "",
		"COPY t FROM /* c */\n STDOUT":                        "COPY", // the server takes either word
		"COPY (SELECT 1) TO stdin":                            "COPY",
		"COPY stdin TO '/tmp/x'":                              "",
		"COPY t (stdout) FROM '/tmp/x'":                       "",
		"COPY (TABLE a) TO '/tmp/stdout'":                     "",
		"COPY (SELECT a FROM stdin) TO '/tmp/x'":              "",
		"COPY t FROM '/tmp/x' WHERE a IS DISTINCT FROM stdin": "",
		"-- note\n\\d t":                                      "psql",
		"/* c */ \\i file.sql":                                "psql",
		"SELECT 1 \\gset":                                     "",
		"SELECT stdin FROM copy":                              "",
	} {
		got := refused(text)
		if want == "" && got != "" || want != "" && !strings.HasPrefix(got, want) {
			t.Errorf("refused(%q) = %q, want prefix %q", text, got, want)
		}
	}
}

func TestTxStatus(t *testing.T) {
	for tx, want := range map[TxStatus]string{TxIdle: "idle", TxActive: "in transaction", TxFailed: "in failed transaction", 0: "unknown"} {
		if tx.String() != want {
			t.Errorf("%c: %q", tx, tx.String())
		}
	}
	if TxIdle.Open() || !TxActive.Open() || !TxFailed.Open() {
		t.Error("Open wrong")
	}
}

func TestResultSetNulls(t *testing.T) {
	rs := ResultSet{Columns: []string{"a", "b"}, Rows: [][]string{{"1", "NULL"}, {"NULL", "x"}}}
	rs.MarkNull(0, 1)
	if !rs.IsNull(0, 1) || rs.IsNull(1, 0) || rs.IsNull(5, 5) || rs.IsNull(-1, 0) {
		t.Error("IsNull wrong")
	}
	r := &Result{Sets: []ResultSet{rs, rs}}
	if r.TotalRows() != 4 || r.HasErrors() {
		t.Error("totals wrong")
	}
}

// The wording is psql's, payload unescaped.
func TestNotificationText(t *testing.T) {
	for payload, want := range map[string]string{
		"":     "Asynchronous notification \"C d\" received from server process with PID 7.",
		"a\nb": "Asynchronous notification \"C d\" with payload \"a\nb\" received from server process with PID 7.",
	} {
		if got := notificationText(&pgconn.Notification{PID: 7, Channel: "C d", Payload: payload}); got != want {
			t.Errorf("%q: %q, want %q", payload, got, want)
		}
	}
}
