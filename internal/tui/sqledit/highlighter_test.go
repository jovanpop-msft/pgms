package sqledit

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/theme"
)

// docOf returns a fresh Document holding lines: a fresh line-state cache, so
// highlighting it is a full replay.
func docOf(lines [][]rune) *editor.Document {
	e := editor.NewEditor(nil)
	parts := make([]string, len(lines))
	for i, l := range lines {
		parts[i] = string(l)
	}
	e.SetText(strings.Join(parts, "\n"))
	return e.Document()
}

func runesOf(lines ...string) [][]rune {
	out := make([][]rune, len(lines))
	for i, l := range lines {
		out[i] = []rune(l)
	}
	return out
}

// highlightWords returns the text of every run the highlighter colours on a
// one-line document.
func highlightWords(t *testing.T, line string) []string {
	t.Helper()
	return highlightLineWords(t, runesOf(line), 0)
}

// highlightLineWords is highlightWords for line idx of a multi-line document,
// so tests can exercise state carried across lines. It fails rather than
// hangs if the highlighter never returns.
func highlightLineWords(t *testing.T, lines [][]rune, idx int) []string {
	t.Helper()
	hl := Highlighter(&theme.Default)
	done := make(chan []editor.ColorRun, 1)
	go func() { done <- hl(docOf(lines), idx) }()
	select {
	case runs := <-done:
		line := lines[idx]
		out := make([]string, len(runs))
		for i, run := range runs {
			out[i] = string(line[run.Start : run.Start+run.Len])
		}
		return out
	case <-time.After(30 * time.Second):
		t.Fatal("Highlighter did not return — infinite loop?")
		return nil
	}
}

// styleOf is the style Highlighter gives the run starting at col on a
// one-line document, and whether there is one.
func styleOf(line string, col int) (editor.ColorRun, bool) {
	for _, r := range Highlighter(&theme.Default)(docOf(runesOf(line)), 0) {
		if r.Start == col {
			return r, true
		}
	}
	return editor.ColorRun{}, false
}

// Each keyword group is coloured: a reserved word, an unreserved statement
// verb, a type/function-name keyword, a 16+ SQL/JSON word, a type name from
// pg_type, a pseudo type, a serial shorthand and an aggregate — in any case.
func TestSQLHighlighterRecognizesKeywordGroups(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{"SELECT 1", "SELECT"},
		{"vacuum analyze t", "vacuum"},
		{"SELECT coalesce(a, b)", "coalesce"},
		{"SELECT * FROM JSON_TABLE(j, '$' COLUMNS (a int))", "JSON_TABLE"},
		{"SELECT x::jsonb", "jsonb"},
		{"SELECT x::timestamptz", "timestamptz"},
		{"SELECT x::regclass", "regclass"},
		{"CREATE FUNCTION f() RETURNS void", "void"},
		{"CREATE FUNCTION f() RETURNS trigger", "trigger"},
		{"CREATE TABLE t (id bigserial)", "bigserial"},
		{"SELECT count(*), string_agg(a, ',')", "string_agg"},
		{"SELECT row_number() OVER ()", "row_number"},
	} {
		if words := highlightWords(t, tc.line); !slices.Contains(words, tc.want) {
			t.Errorf("highlightWords(%q) = %q, want it to include %q", tc.line, words, tc.want)
		}
	}
}

// A dollar quote that is no routine's body is one string run, delimiters
// included: the keywords and ';' inside it are not code. Across lines every
// line is one run, and only the matching tag closes it.
func TestSQLHighlighterDollarQuoteIsOneString(t *testing.T) {
	if got, want := highlightWords(t, "SELECT $$ SELECT 1; $$ AS x"), []string{"SELECT", "$$ SELECT 1; $$", "AS"}; !slices.Equal(got, want) {
		t.Errorf("one line: runs = %q, want %q", got, want)
	}
	if got, want := highlightWords(t, "SELECT $a$ x $b$ y $a$, 1"), []string{"SELECT", "$a$ x $b$ y $a$", "1"}; !slices.Equal(got, want) {
		t.Errorf("tagged: runs = %q, want %q", got, want)
	}

	lines := runesOf(
		"COMMENT ON FUNCTION f() IS $fn$",
		"BEGIN",
		"  RETURN (SELECT $$x$$); -- not a comment",
		"END $fn$, LANGUAGE;",
		"SELECT 2",
	)
	if got, want := highlightLineWords(t, lines, 0), []string{"COMMENT", "ON", "FUNCTION", "IS", "$fn$"}; !slices.Equal(got, want) {
		t.Errorf("line 0: runs = %q, want %q", got, want)
	}
	for _, idx := range []int{1, 2} {
		if got, want := highlightLineWords(t, lines, idx), []string{string(lines[idx])}; !slices.Equal(got, want) {
			t.Errorf("line %d: runs = %q, want the whole line as one string run", idx, got)
		}
	}
	if got, want := highlightLineWords(t, lines, 3), []string{"END $fn$", "LANGUAGE"}; !slices.Equal(got, want) {
		t.Errorf("line 3: runs = %q, want %q", got, want)
	}
	if got, want := highlightLineWords(t, lines, 4), []string{"SELECT", "2"}; !slices.Equal(got, want) {
		t.Errorf("line 4: runs = %q, want %q", got, want)
	}

	str, _ := styleOf("'x'", 0)
	dollar, _ := styleOf("$$x$$", 0)
	if str.Style != dollar.Style {
		t.Errorf("a dollar quote's style = %v, want the string style %v", dollar.Style, str.Style)
	}
}

// Every string form is a string run with its prefix, and an E'x' backslash
// escapes the quote after it where a plain literal's backslash does not.
func TestSQLHighlighterStringForms(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
	}{
		{`SELECT E'it\'s', 1`, []string{"SELECT", `E'it\'s'`, "1"}},
		{`SELECT 'a\', 1`, []string{"SELECT", `'a\'`, "1"}},
		{`SELECT U&'d\0061t', 1`, []string{"SELECT", `U&'d\0061t'`, "1"}},
		{"SELECT B'101', X'1F'", []string{"SELECT", "B'101'", "X'1F'"}},
		{"SELECT 'it''s', 1", []string{"SELECT", "'it''s'", "1"}},
	} {
		if got := highlightWords(t, tc.line); !slices.Equal(got, tc.want) {
			t.Errorf("highlightWords(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}

// A keyword inside a "quoted" identifier is a name, and a "/*" inside one
// opens no comment; a $n parameter and a quoted identifier are not coloured.
func TestSQLHighlighterQuotedIdentifiersAndParameters(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		idx   int
		want  []string
	}{
		{"keyword in double quotes", []string{`SELECT "order" FROM t`}, 0, []string{"SELECT", "FROM"}},
		{"comment opener in double quotes", []string{`SELECT "a/*b" FROM t`, "SELECT 1"}, 1, []string{"SELECT", "1"}},
		{"doubled quote stays inside", []string{`SELECT "a""select" FROM t`}, 0, []string{"SELECT", "FROM"}},
		{"U& identifier", []string{`SELECT U&"select" FROM t`}, 0, []string{"SELECT", "FROM"}},
		{"parameter", []string{"SELECT $1 FROM t WHERE a = $2"}, 0, []string{"SELECT", "FROM", "WHERE"}},
		{"identifier carried over", []string{`SELECT "one`, `select two" FROM t`}, 1, []string{"FROM"}},
		{"string carried over", []string{"SELECT 'one", "SELECT two'", "SELECT 3"}, 1, []string{"SELECT two'"}},
		{"after a carried string", []string{"SELECT 'one", "SELECT two'", "SELECT 3"}, 2, []string{"SELECT", "3"}},
		{"line comment ends with its line", []string{"SELECT 1 -- x", "SELECT 2"}, 1, []string{"SELECT", "2"}},
		{"cast", []string{"SELECT 1::int"}, 0, []string{"SELECT", "1", "int"}},
		{"number forms", []string{"SELECT 1.5, .5, 1e-3, 1_000"}, 0, []string{"SELECT", "1.5", ".5", "1e-3", "1_000"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := highlightLineWords(t, runesOf(tc.lines...), tc.idx); !slices.Equal(got, tc.want) {
				t.Errorf("runs on %q = %q, want %q", tc.lines[tc.idx], got, tc.want)
			}
		})
	}
}

// PostgreSQL nests block comments, so the first "*/" closes only the inner
// one: the SELECT below it is comment text, as the server reads it. Checked
// on one line and across lines, since the second goes through the depth the
// cache carries.
func TestSQLHighlighterNestedBlockComment(t *testing.T) {
	if got, want := highlightWords(t, "/* outer /* inner */ SELECT */ SELECT 1"), []string{"/* outer /* inner */ SELECT */", "SELECT", "1"}; !slices.Equal(got, want) {
		t.Errorf("one line: runs = %q, want %q", got, want)
	}

	lines := runesOf(
		"SELECT 1",
		"/* outer /* inner */",
		"SELECT",
		"*/ SELECT 2",
		"SELECT 3",
	)
	hl := Highlighter(&theme.Default)
	doc := docOf(lines)
	if runs := hl(doc, 2); len(runs) != 1 || runs[0] != (editor.ColorRun{Start: 0, Len: 6, Style: hl(doc, 1)[0].Style}) {
		t.Errorf("line 2 runs = %v, want one comment-styled run over the whole line", runs)
	}
	if got, want := highlightLineWords(t, lines, 3), []string{"*/", "SELECT", "2"}; !slices.Equal(got, want) {
		t.Errorf("line 3: runs = %q, want %q — the outer comment closes here", got, want)
	}
	if got, want := highlightLineWords(t, lines, 4), []string{"SELECT", "3"}; !slices.Equal(got, want) {
		t.Errorf("line 4: runs = %q, want %q", got, want)
	}
}

// A "/*" or "$$" inside a "--" comment or a string literal opens nothing, and
// quotes inside a block comment close nothing.
func TestSQLHighlighterOpenersInsideCommentsAndStrings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		idx   int
		want  []string
	}{
		{"comment opener in a line comment", []string{"SELECT 4 -- has /* in it", "SELECT 5"}, 1, []string{"SELECT", "5"}},
		{"dollar quote in a line comment", []string{"SELECT 4 -- has $$ in it", "SELECT 5"}, 1, []string{"SELECT", "5"}},
		{"comment opener in a string", []string{"SELECT '/*' AS s", "SELECT 5"}, 1, []string{"SELECT", "5"}},
		{"dollar quote in a string", []string{"SELECT '$$' AS s", "SELECT 5"}, 1, []string{"SELECT", "5"}},
		{"open comment swallows the line", []string{"SELECT 1 /* open", "SELECT 2 FROM t"}, 1, []string{"SELECT 2 FROM t"}},
		{"quote inside a comment", []string{"SELECT 1 /* open", "'*/ SELECT 3"}, 1, []string{"'*/", "SELECT", "3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := highlightLineWords(t, runesOf(tc.lines...), tc.idx); !slices.Equal(got, tc.want) {
				t.Errorf("runs on %q = %q, want %q", tc.lines[tc.idx], got, tc.want)
			}
		})
	}
}

// Unterminated constructs and lone delimiters must not spin the highlighter.
func TestSQLHighlighterDoesNotHang(t *testing.T) {
	for _, lines := range [][]string{
		{"SELECT 1 /* never closed", "SELECT 2"},
		{"SELECT $$ never closed", "SELECT 2"},
		{"SELECT $tag$ never closed $other$", "SELECT 2"},
		{"$"}, {"$$"}, {"$1abc"}, {`E'\`}, {`U&"`}, {"1e"}, {"1.."}, {"#"}, {"@"},
	} {
		for idx := range lines {
			highlightLineWords(t, runesOf(lines...), idx)
		}
	}
}

// memoCorpus is the document the cache differential tests below run over:
// every shape whose highlighting depends on carried-over state.
var memoCorpus = runesOf(
	"SELECT 1",
	"SELECT /* closed on this line */ 2",
	"SELECT /* opens here /* nested",
	"still inside */ the outer comment",
	"",
	"*/ SELECT 3",
	"SELECT 4 -- line comment with /* inside it",
	"SELECT '/* in a string literal */' AS s",
	"CREATE FUNCTION f() RETURNS int AS $body$",
	"  SELECT $$ inner $$;",
	"$body$ LANGUAGE sql;",
	"SELECT E'carried \\",
	"on' , 5",
	`SELECT "quoted`,
	`ident" FROM t`,
	"SELECT 7 /* trailing, never closed",
	"dangling",
)

// reference highlights one line with no cache to reuse: docOf builds a fresh
// Document, whose empty line-state cache replays every line before idx, so this
// is the cached implementation's own uncached answer.
func reference(lines [][]rune, idx int) []editor.ColorRun {
	return Highlighter(&theme.Default)(docOf(lines), idx)
}

// One Document walked in Draw's own increasing order, and in the orders a
// redraw, a scroll or a repeat produces, must colour every line exactly as
// the full replay does.
func TestSQLHighlighterCacheMatchesFullReplay(t *testing.T) {
	orders := map[string][]int{
		"draw order":                            {0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		"restart at top":                        {0, 1, 2, 3, 0, 1, 2, 3},
		"scrolled forward":                      {0, 1, 2, 8, 9, 10, 11},
		"scrolled backward":                     {12, 13, 14, 2, 3, 4},
		"same line repeated":                    {3, 3, 3, 4, 4},
		"reverse":                               {16, 15, 14, 13, 12, 11, 10, 9},
		"single jump into unterminated comment": {15, 16},
	}
	for name, order := range orders {
		t.Run(name, func(t *testing.T) {
			hl := Highlighter(&theme.Default)
			doc := docOf(memoCorpus)
			for _, idx := range order {
				if got, want := hl(doc, idx), reference(memoCorpus, idx); !slices.Equal(got, want) {
					t.Errorf("line %d (%q): cached = %v, full replay = %v", idx, string(memoCorpus[idx]), got, want)
				}
			}
		})
	}
}

// TestSQLKeywordsFitTheFoldBuffer: isSQLKeyword rejects any word longer than
// its stack buffer, so a keyword that outgrew it would silently stop being
// coloured. Every key must also be upper-case, the form it is looked up in.
func TestSQLKeywordsFitTheFoldBuffer(t *testing.T) {
	for kw := range plpgsqlKeywords {
		if len(kw) > maxSQLKeywordLen || kw != strings.ToUpper(kw) || sqlKeywords[kw] {
			t.Errorf("PL/pgSQL keyword %q: want at most %d bytes, upper-case, not in sqlKeywords", kw, maxSQLKeywordLen)
		}
	}
	for kw := range sqlKeywords {
		if len(kw) > maxSQLKeywordLen {
			t.Errorf("keyword %q is %d bytes, over maxSQLKeywordLen (%d)", kw, len(kw), maxSQLKeywordLen)
		}
		if kw != strings.ToUpper(kw) {
			t.Errorf("keyword %q is not upper-case", kw)
		}
		if !isSQLKeyword([]rune(strings.ToLower(kw))) {
			t.Errorf("isSQLKeyword(%q) = false", strings.ToLower(kw))
		}
	}
}

// Colouring a line allocates its run slice and nothing per word.
func TestSQLHighlighterDoesNotAllocatePerWord(t *testing.T) {
	hl := Highlighter(&theme.Default)
	doc := docOf(runesOf("SELECT a, b, c FROM public.t WHERE x = 1 AND y IN (SELECT z FROM u) ORDER BY a DESC"))
	hl(doc, 0) // warm the line-state cache
	if n := testing.AllocsPerRun(100, func() { hl(doc, 0) }); n > 2 {
		t.Errorf("Highlighter allocated %v times per line, want at most 2 (the run slice and its growth)", n)
	}
}

// A theme switch must recolour an editor already open: the highlighter is
// handed the live palette and must read it per call, not once at construction.
func TestHighlighterFollowsAPaletteSwitch(t *testing.T) {
	saved := *theme.Active()
	defer theme.SetPalette(saved)

	h := Highlighter(theme.Active())
	doc := docOf(runesOf("select 1"))
	theme.SetPalette(theme.Default)
	if before := h(doc, 0); len(before) == 0 {
		t.Fatal(`no runs for "select 1"`)
	}
	theme.SetPalette(theme.Light)
	after := h(doc, 0)
	if len(after) == 0 {
		t.Fatal(`no runs for "select 1" after the switch`)
	}
	if bg := after[0].Style.GetBackground(); bg != theme.Light.EditorBg {
		t.Errorf("after switching to Light the first run's background is %v, want %v", bg, theme.Light.EditorBg)
	}
}

// Each kind of run has its own palette colour, and a keyword is bold: one
// shared style would leave the highlighter colouring nothing apart.
func TestSQLHighlighterStylesPerKind(t *testing.T) {
	const line = "SELECT 'a', 1 -- c"
	p := theme.Default
	for _, tc := range []struct {
		col  int
		fg   tcell.Color
		bold bool
	}{
		{0, p.EditorKeyword, true},
		{len("SELECT "), p.EditorString, false},
		{len("SELECT 'a', "), p.EditorNumber, false},
		{len("SELECT 'a', 1 "), p.EditorComment, false},
	} {
		run, ok := styleOf(line, tc.col)
		if !ok {
			t.Errorf("no run at column %d", tc.col)
			continue
		}
		if fg := run.Style.GetForeground(); fg != tc.fg {
			t.Errorf("run at column %d: foreground %v, want %v", tc.col, fg, tc.fg)
		}
		if bold := run.Style.HasBold(); bold != tc.bold {
			t.Errorf("run at column %d: bold %v, want %v", tc.col, bold, tc.bold)
		}
	}
}

// runStyleAt is the style of the run covering rune col of line, under hl, and
// whether any run covers it.
func runStyleAt(hl editor.Highlighter, line string, col int) (tcell.Style, bool) {
	for _, r := range hl(docOf(runesOf(line)), 0) {
		if col >= r.Start && col < r.Start+r.Len {
			return r.Style, true
		}
	}
	return tcell.StyleDefault, false
}

// Classic colours punctuation and the logical operator words, PostgreSQL's own
// among them, as operators in regular weight. Default, whose EditorOperator is
// Text, colours no punctuation and keeps those words bold keywords.
func TestSQLHighlighterOperatorRole(t *testing.T) {
	const line = "SELECT f(a) FROM t NATURAL JOIN u WHERE a = 1 AND b ILIKE c::text OR d ISNULL;"
	classic, def := Highlighter(&theme.Classic), Highlighter(&theme.Default)
	op := theme.On(theme.Classic.EditorBg, theme.Classic.EditorOperator)
	for _, w := range []string{"(", "=", "::", ";"} {
		if got, ok := runStyleAt(classic, line, strings.Index(line, w)); !ok || got != op {
			t.Errorf("Classic %q: style = %v (run %v), want the operator's", w, got, ok)
		}
		if st, ok := runStyleAt(def, line, strings.Index(line, w)); ok {
			t.Errorf("Default colours %q (%v), want plain text as before", w, st)
		}
	}
	kw := theme.On(theme.Default.EditorBg, theme.Default.EditorKeyword).Bold(true)
	for _, w := range []string{"NATURAL", "JOIN", "AND", "ILIKE", "OR", "ISNULL"} {
		col := strings.Index(line, " "+w) + 1
		if got, _ := runStyleAt(classic, line, col); got != op {
			t.Errorf("Classic %s: style = %v, want the operator's", w, got)
		}
		if got, _ := runStyleAt(def, line, col); got != kw {
			t.Errorf("Default %s: style = %v, want the bold keyword's as before", w, got)
		}
	}
	if got, _ := runStyleAt(classic, line, 0); got != theme.On(theme.Classic.EditorBg, theme.Classic.EditorKeyword) {
		t.Errorf("Classic SELECT: style = %v, want the keyword's in regular weight", got)
	}
}

// An aggregate or window function takes EditorSystemFunction; a keyword that
// is also a function (coalesce) stays a keyword. An unset role falls back to
// the keyword's colour.
func TestSQLHighlighterSystemFunctionRole(t *testing.T) {
	const line = "SELECT count(*), row_number() OVER (), coalesce(a, 1)"
	unset := theme.Classic
	unset.EditorSystemFunction = tcell.ColorDefault
	for _, tc := range []struct {
		name string
		p    *theme.Palette
		fn   tcell.Color
		bold bool
	}{
		{"Classic", &theme.Classic, theme.Classic.EditorSystemFunction, false},
		{"Default", &theme.Default, theme.Default.EditorKeyword, true},
		{"unset", &unset, theme.Classic.EditorKeyword, false},
	} {
		hl := Highlighter(tc.p)
		for _, w := range []string{"count", "row_number"} {
			if got, _ := runStyleAt(hl, line, strings.Index(line, w)); got != theme.On(tc.p.EditorBg, tc.fn).Bold(tc.bold) {
				t.Errorf("%s %s: style = %v, want %v bold %v", tc.name, w, got, tc.fn, tc.bold)
			}
		}
		if got, _ := runStyleAt(hl, line, strings.Index(line, "coalesce")); got.GetForeground() != tc.p.EditorKeyword {
			t.Errorf("%s coalesce: style = %v, want the keyword's", tc.name, got)
		}
	}
}

// A palette with the role (Classic, Default) colours the schema, the dot and the name of a pg_catalog or
// information_schema object, whatever the name is otherwise, quoted included;
// never a user schema's, nor a schema's name standing alone.
func TestSQLHighlighterSystemObjects(t *testing.T) {
	const line = `SELECT pg_catalog.count(*), a::PG_CATALOG."char" FROM information_schema.tables, app.orders, pg_catalog WHERE a = pg_catalog`
	classic, def := Highlighter(&theme.Classic), Highlighter(&theme.Default)
	sys := theme.On(theme.Classic.EditorBg, theme.Classic.EditorSystemObject)
	for _, w := range []string{"pg_catalog.", ".count", "count", "PG_CATALOG", `."char"`, `"char"`, "information_schema", ".tables", "tables"} {
		if got, ok := runStyleAt(classic, line, strings.Index(line, w)); !ok || got != sys {
			t.Errorf("Classic %q: style = %v (run %v), want the system object's", w, got, ok)
		}
	}
	for _, col := range []int{strings.Index(line, "(*"), strings.Index(line, "app"), strings.Index(line, ".orders"),
		strings.Index(line, "orders"), strings.Index(line, "pg_catalog WHERE"), strings.LastIndex(line, "pg_catalog")} {
		if got, _ := runStyleAt(classic, line, col); got == sys {
			t.Errorf("Classic colours %q as a system object", line[col:])
		}
	}
	defSys := theme.On(theme.Default.EditorBg, theme.Default.EditorSystemObject)
	for _, w := range []string{"pg_catalog.", ".count", "count", `"char"`, "information_schema"} {
		if got, ok := runStyleAt(def, line, strings.Index(line, w)); !ok || got != defSys {
			t.Errorf("Default %q: style = %v (run %v), want the system object's", w, got, ok)
		}
	}
	// A palette without the role leaves them plain, a function its keyword's.
	unset := theme.Default
	unset.EditorSystemObject = tcell.ColorDefault
	plain := Highlighter(&unset)
	kw := theme.On(theme.Default.EditorBg, theme.Default.EditorKeyword).Bold(true)
	if got, _ := runStyleAt(plain, line, strings.Index(line, "count")); got != kw {
		t.Errorf("unset count: style = %v, want the bold keyword's", got)
	}
	for _, w := range []string{"pg_catalog.", ".count", `"char"`, "information_schema"} {
		if st, ok := runStyleAt(plain, line, strings.Index(line, w)); ok {
			t.Errorf("unset colours %q (%v), want plain text", w, st)
		}
	}
}

// A system object keeps its colour on the line after its dot, past a comment
// and a blank line, in a routine's body too.
func TestSQLHighlighterSystemObjectAcrossLines(t *testing.T) {
	doc := docOf(runesOf(
		`SELECT 1 FROM pg_catalog. -- the catalog`, ``, `/* its */ pg_class, app.`, `pg_class;`,
		`DO $$ BEGIN PERFORM information_schema.`, `tables; END $$`))
	sys := theme.On(theme.Classic.EditorBg, theme.Classic.EditorSystemObject)
	hl := Highlighter(&theme.Classic)
	for _, c := range []struct {
		row  int
		word string
		want bool
	}{{2, "pg_class", true}, {2, "app", false}, {3, "pg_class", false}, {5, "tables", true}, {5, "END", false}} {
		col, got := strings.Index(string(doc.Line(c.row)), c.word), false
		for _, r := range hl(doc, c.row) {
			got = got || r.Start <= col && col < r.Start+r.Len && r.Style == sys
		}
		if got != c.want {
			t.Errorf("line %d %q: system object's colour %v, want %v", c.row, c.word, got, c.want)
		}
	}
}
