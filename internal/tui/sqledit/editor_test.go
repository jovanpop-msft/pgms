package sqledit

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/tuikittest"
)

// testCompletionProvider returns a CompletionProvider offering candidates
// whose name is case-insensitively prefixed by the word runes immediately
// before the cursor: the gate is under test here, not a real provider.
func testCompletionProvider(candidates ...string) editor.CompletionProvider {
	return func(req editor.CompletionRequest) ([]editor.CompletionItem, int) {
		lines, row, col := req.Lines, req.Row, req.Col
		if row >= len(lines) {
			return nil, col
		}
		line := lines[row]
		c := core.Clamp(col, 0, len(line))
		start := c
		for start > 0 && core.IsWordRune(line[start-1]) {
			start--
		}
		prefix := strings.ToLower(string(line[start:c]))
		var items []editor.CompletionItem
		for _, cand := range candidates {
			if strings.HasPrefix(strings.ToLower(cand), prefix) {
				items = append(items, editor.CompletionItem{Text: cand, Label: cand})
			}
		}
		return items, start
	}
}

// newSmartEditor is newTestEditor with IndentRule, as the query editor has it.
func newSmartEditor(text string) *editor.Editor {
	e := editor.NewEditor(nil)
	e.SetIndentRule(IndentRule(e))
	e.SetText(text)
	return e
}

// pressEnter presses Enter with the cursor at (row, col).
func pressEnter(e *editor.Editor, row, col int) {
	setCursor(e, row, col)
	e.HandleKey(tuikittest.Key(tcell.KeyEnter, tcell.ModNone))
}

func typeString(e *editor.Editor, s string) {
	for _, r := range s {
		e.HandleKey(tuikittest.Rune(r, tcell.ModNone))
	}
}

func TestSmartIndentTriggers(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want string // the new line's leading whitespace
	}{
		{"open paren", "INSERT INTO t (", "    "},
		{"paren after indent", "    INSERT INTO t (", "        "},
		{"select alone", "SELECT", "    "},
		{"from alone", "FROM", "    "},
		{"where alone", "WHERE", "    "},
		{"lowercase", "select", "    "},
		{"mixed case", "Where", "    "},
		{"trailing spaces ignored", "SELECT   ", "    "},
		{"keyword indented", "    FROM", "        "},
		{"keyword after paren", "VALUES (SELECT", "    "},
		{"keyword not last", "SELECT a, b", ""},
		{"from not last", "FROM t", ""},
		{"keyword as a suffix", "MySELECT", ""},
		{"unrelated word", "ORDER BY", ""},
		{"closing paren", "SELECT (1)", ""},
		{"empty line", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSmartEditor(tc.line)
			pressEnter(e, 0, len(tc.line))
			got := e.Text()[len(tc.line)+1:]
			if got != tc.want {
				t.Fatalf("new line = %q, want %q", got, tc.want)
			}
		})
	}
}

// Words and parentheses in a comment, literal or quoted identifier are not code,
// including on a line that begins inside one left open above; a routine's body
// is code.
func TestSmartIndentIgnoresCommentsAndLiterals(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string // Enter is pressed at its end
		want string // the new line's leading whitespace
	}{
		{"line comment keyword", "SELECT 1 -- copied from", ""},
		{"line comment paren", "SELECT 1 -- see (", ""},
		{"block comment", "/* rows where", ""},
		{"nested block comment", "/* a /* b */ copied from", ""},
		{"string", "SELECT 'copied from", ""},
		{"escape string", "SELECT E'it\\'s from", ""},
		{"quoted name", "SELECT \"valid from", ""},
		{"dollar string", "SELECT $$copied from", ""},
		{"inside a block comment", "/* rows\ncopied from", ""},
		{"inside a string", "SELECT 'rows\nsee (", ""},
		{"comment keeps the line's own indent", "    -- copied from", "    "},
		{"code after a closed comment", "/* a\nb */ SELECT", "    "},
		{"code after a line comment", "-- copied\nFROM", "    "},
		{"code after a string", "SELECT 'a' FROM", "    "},
		{"routine body", "CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$\nSELECT", "    "},
		{"comment in a routine body", "DO $$\n-- copied from", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSmartEditor(tc.text)
			row := strings.Count(tc.text, "\n")
			pressEnter(e, row, len(tc.text)-strings.LastIndex(tc.text, "\n")-1)
			if got := strings.TrimPrefix(e.Text(), tc.text+"\n"); got != tc.want {
				t.Fatalf("new line = %q, want %q", got, tc.want)
			}
		})
	}
}

// The bonus reads the text left of the cursor, so a split before the trigger
// does not take it.
func TestSmartIndentReadsLeftOfCursorOnly(t *testing.T) {
	e := newSmartEditor("SELECT a, b")
	pressEnter(e, 0, len("SELECT")) // split right after the keyword

	if got, want := e.Text(), "SELECT\n     a, b"; got != want {
		t.Fatalf("Text() = %q, want %q — the keyword is last to the cursor's left", got, want)
	}
}

// Clause indentation must not drift right down a query: each clause keyword
// starts back at the column of the one above it.
func TestSmartIndentDoesNotDriftAcrossClauses(t *testing.T) {
	e := newSmartEditor("")
	for _, s := range []string{"SELECT", "a, b", "FROM", "t", "WHERE", "x = 1"} {
		if s == "a, b" || s == "t" || s == "x = 1" {
			// Typed at the indent auto-indent just produced; the clause
			// keywords below go back to column 0 by hand, as a user would.
			typeString(e, s)
		} else {
			for _, col := e.CursorPos(); col > 0; _, col = e.CursorPos() {
				e.HandleKey(tuikittest.Key(tcell.KeyBackspace2, tcell.ModNone))
			}
			typeString(e, s)
		}
		e.HandleKey(tuikittest.Key(tcell.KeyEnter, tcell.ModNone))
	}
	// The trailing "    " is the last Enter carrying the "    x = 1" indent
	// down, which is auto-indent doing its job.
	want := "SELECT\n    a, b\nFROM\n    t\nWHERE\n    x = 1\n    "
	if got := e.Text(); got != want {
		t.Fatalf("Text() =\n%q\nwant\n%q", got, want)
	}
}

// '"' opens a quoted identifier, so it opens the popup on its own, and a
// digit-led fragment inside one still counts as a name.
func TestEditorCompletionDoubleQuoteOpens(t *testing.T) {
	e := newTestEditor("")
	Configure(e)
	e.SetCompletionProvider(testCompletionProvider("Customers"))
	typeString(e, `"`)
	if !e.OverlayActive() {
		t.Fatal(`expected '"' (quoted identifier start) to open the popup`)
	}

	e.SetText("")
	e.SetCompletionProvider(testCompletionProvider("2024data"))
	typeString(e, `"20`)
	if !e.OverlayActive() {
		t.Fatal("expected a quoted fragment starting with a digit to keep the popup open")
	}
}

// What opens the popup and what does not: a word's first letter (an
// underscore or a non-ASCII rune too, as both start a PostgreSQL name), but
// not T-SQL's '#' and '@' sigils, which are operators here, nor a parameter's
// '$' or a number.
func TestCompletionTrigger(t *testing.T) {
	for _, tc := range []struct {
		left string
		want bool
	}{
		{"SELECT c", true},
		{"SELECT _x", true},
		{"SELECT é", true},
		{"SELECT t.", false},
		{"SELECT t.c", true},
		{`SELECT "`, true},
		{`SELECT "My T`, true},
		{"SELECT a$", true}, // '$' continues a word
		{"SELECT ", false},
		{"SELECT 1", false},
		{"SELECT 1.5", false},
		{"SELECT $", false},
		{"SELECT $1", false},
		{"SELECT #", false},
		{"SELECT @", false},
		{"", false},
	} {
		line := []rune(tc.left)
		if got := CompletionTrigger(line, len(line)); got != tc.want {
			t.Errorf("CompletionTrigger(%q) = %v, want %v", tc.left, got, tc.want)
		}
	}
}

// TestConfigureCommentsWithDoubleDash pins that Configure hands the editor
// SQL's line-comment prefix: tuikit's Editor has none of its own, so a SQL
// editor that skipped it would leave Ctrl+/ dead.
func TestConfigureCommentsWithDoubleDash(t *testing.T) {
	e := editor.NewEditor(nil)
	Configure(e)
	e.SetText("SELECT 1")
	if !e.HandleKey(tuikittest.Rune('/', tcell.ModCtrl)) {
		t.Fatal("Ctrl+/ was not claimed")
	}
	if got := e.Text(); got != "-- SELECT 1" {
		t.Fatalf("Ctrl+/ = %q, want %q", got, "-- SELECT 1")
	}
}

// A pasted zero-width space shows, as PostgreSQL reads it as
// part of the name it touches.
func TestConfigureMarksInvisibles(t *testing.T) {
	e := editor.NewEditor(nil)
	Configure(e)
	e.SetText("a\u200Bb")
	e.SetBounds(0, 0, 10, 1)
	s := tuikittest.NewScreen(10, 1)
	e.Draw(s)
	row := ""
	for x := range 10 {
		str, _, _ := s.Get(x, 0)
		row += str
	}
	if !strings.Contains(row, "a·b") {
		t.Errorf("drew %q, want the zero-width space marked", row)
	}
}
