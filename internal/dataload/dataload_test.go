package dataload

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo"
)

func readRows(f File) (rows [][]any, lines []int, err error) {
	for {
		cells, isNull, line, err := f.Next()
		if err == io.EOF {
			return rows, lines, nil
		}
		if err != nil {
			return rows, lines, err
		}
		row := make([]any, len(cells))
		for i, c := range cells {
			if !isNull[i] {
				row[i] = c
			}
		}
		rows, lines = append(rows, row), append(lines, line)
	}
}

// An empty field is NULL, "" the empty string; a quoted line break moves the
// later rows' file lines.
func TestCSVImport(t *testing.T) {
	f, err := newCSVImport(strings.NewReader("a,b\n\"\",\n\"x\ny\",NULL\n1,2\n\n"), ',', encodingUTF8, false)
	if err != nil {
		t.Fatal(err)
	}
	rows, lines, err := readRows(f)
	want := [][]any{{"", nil}, {"x\ny", "NULL"}, {"1", "2"}}
	if err != nil || !slices.EqualFunc(rows, want, slices.Equal) || !slices.Equal(lines, []int{2, 3, 5}) {
		t.Errorf("rows %q, lines %v, %v", rows, lines, err)
	}
	for text, part := range map[string]string{
		"a,b\n1\n":        "1 fields",
		"a\n1\n\nb\n2\n":  "second result set",
		"a,\n":            "header field 2 is empty",
		"":                "the file is empty",
		"a\n\"unclosed\n": "line",
	} {
		f, err := newCSVImport(strings.NewReader(text), ',', encodingUTF8, false)
		if err == nil {
			_, _, err = readRows(f)
		}
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("%q: %v, want %q", text, err, part)
		}
	}
}

// A json column takes its cell's JSON text; any other takes a string's
// value, a number as written and a bool by name.
func TestJSONLImport(t *testing.T) {
	f, err := newJSONLImport(strings.NewReader(
		`{"_resultSet":{"columns":[{"name":"t","key":"t"},{"name":"j","key":"j"}]}}
{"t":"x","j":"str"}
{"t":1.50,"j":{"k":[1]}}
{"t":true,"j":null}
{"_summary":{}}
`))
	if err != nil {
		t.Fatal(err)
	}
	SetJSONColumns(f, []bool{false, true})
	rows, _, err := readRows(f)
	want := [][]any{{"x", `"str"`}, {"1.50", `{"k":[1]}`}, {"true", nil}}
	if err != nil || !slices.EqualFunc(rows, want, slices.Equal) {
		t.Errorf("rows %q, %v", rows, err)
	}
}

// A file pgms wrote with rows or text missing is refused, not loaded in part.
func TestJSONLImportRefusesACutFile(t *testing.T) {
	const head = `{"_resultSet":{"columns":[{"name":"t","key":"t"}]}}` + "\n"
	const row = `{"t":"x"}` + "\n"
	for text, part := range map[string]string{
		row + `{"_summary":{"status":"ok","resultSets":[{"rowCount":1,"totalRowCount":9,"truncated":true,"truncatedBy":"max-rows"}]}}`: "line 3: the file holds 1 of 9 rows, cut by --max-rows",
		row + `{"_summary":{"status":"error","resultSets":[{"rowCount":1,"totalRowCount":1,"truncated":false}]}}`:                      "status error",
		`{"t":"xxx…[+1,234 chars]"}`: "line 2, column t: the text ends in …[+1,234 chars]",
		row + `{"_summary":{"status":"ok","resultSets":[{"rowCount":1,"totalRowCount":1,"truncated":false,"truncatedBy":null}]}}`: "",
		`{"t":"a…[+1 chars] b"}`: "",
	} {
		f, err := newJSONLImport(strings.NewReader(head + text))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = readRows(f)
		if part == "" && err != nil || part != "" && (err == nil || !strings.Contains(err.Error(), part)) {
			t.Errorf("%s: %v, want %q", text, err, part)
		}
	}
}

// A domain over jsonb is exported as JSON, so its cells are read as JSON.
func TestJSONColumns(t *testing.T) {
	got := JSONColumns([]pgmo.CopyColumn{
		{Name: "a", Type: "json", BaseTypeOID: pgtype.JSONOID},
		{Name: "b", Type: "app.settings", BaseTypeOID: pgtype.JSONBOID},
		{Name: "c", Type: "jsonb[]", BaseTypeOID: pgtype.JSONBArrayOID},
		{Name: "d", Type: "text", BaseTypeOID: pgtype.TextOID},
	})
	if want := []bool{true, true, false, false}; !slices.Equal(got, want) {
		t.Errorf("JSONColumns %v, want %v", got, want)
	}
}

// A row's line is the file's, whatever quoted line breaks and blank lines came
// before it.
func TestRowLines(t *testing.T) {
	var lines RowLines
	for row, line := range []int64{2, 3, 6, 7} {
		lines.Add(int64(row+1), line)
	}
	if got := []int64{lines.Line(1), lines.Line(2), lines.Line(3), lines.Line(4)}; !slices.Equal(got, []int64{2, 3, 6, 7}) {
		t.Errorf("lines %v", got)
	}
}

// The server's CONTEXT quotes names and data as they are: neither is taken for
// the row's place.
func TestFaultReadsTheServersContext(t *testing.T) {
	lines := RowLines{{row: 1, delta: 1}}
	for _, c := range []struct {
		name, table, where string
		line               int // 0: no place
		column             string
	}{
		{"a row", "t", "COPY t, line 3: \"-3\tMain St, line 1\t2024-01-01\"", 4, ""},
		{"a value", "t", `COPY t, line 3, column d: "Main St, line 1"`, 4, "d"},
		{"a null", "t", "COPY t, line 3, column d: null input", 4, "d"},
		{"the line alone", "t", "COPY t, line 3", 4, ""},
		{"a value of two lines", "t", "COPY t, line 3, column d: \"q\nCOPY t, line 1: \"x\"\"", 4, "d"},
		{"a value cut short", "t", "COPY t, line 3, column d: \"q\nCOPY t, line 1...\"", 4, "d"},
		{"a table named like a place", "a, line 7", `COPY a, line 7, line 3, column d: "x"`, 4, "d"},
		{"a table named like a pattern", "a.(b", `COPY a.(b, line 3: "x"`, 4, ""},
		{"a table's name that is not UTF-8", "a\xff", "COPY a\xff, line 3: \"x\"", 4, ""},
		{"a column named like a place", "t", `COPY t, line 3, column a, line 7: "x"`, 4, "a, line 7"},
		{"a column with a colon", "t", `COPY t, line 3, column a:b: "x: y"`, 4, "a:b"},
		{"a trigger", "t", "SQL statement \"INSERT INTO u\"\nPL/pgSQL function f() line 1 at SQL statement\nCOPY t, line 3: \"x\"", 4, ""},
		{"a trigger's statement", "t", "SQL statement \"SELECT 1/0 /* x\nCOPY t, line 1: \"z\" */\"\nPL/pgSQL function f() line 1 at EXECUTE\nCOPY t, line 3: \"x\"", 4, ""},
		{"another table's COPY", "t", `COPY u, line 3: "x"`, 0, ""},
		{"no COPY", "t", "PL/pgSQL function f() line 1 at RAISE", 0, ""},
		{"nothing", "t", "", 0, ""},
	} {
		at, value, ok := Fault(&pgconn.PgError{Code: "22007", Message: "refused", Where: c.where}, c.table, lines)
		if c.line == 0 {
			if ok {
				t.Errorf("%s: %+v, want no place", c.name, at)
			}
			continue
		}
		if !ok || !value || at.Line != c.line || at.Column != c.column {
			t.Errorf("%s: %+v, value %v, ok %v, want line %d, column %q", c.name, at, value, ok, c.line, c.column)
		}
	}
}

// A new table's column type is the narrowest that takes every value unchanged.
func TestReadSampleGuessesTypes(t *testing.T) {
	for _, c := range []struct {
		want  string
		cells []string
	}{
		{"boolean", []string{"t", "false"}},
		{"integer", []string{"0", "-12", "2147483647", ""}},
		{"bigint", []string{"1", "2147483648"}},
		{"numeric", []string{"1", "2.50", "9223372036854775808"}},
		{"double precision", []string{"1.5", "1e300", "NaN"}},
		{"double precision", []string{"0.30000000000000004", "-1.50E+3", "0e0", "5e-324", "-Infinity"}},
		{"numeric", []string{"9007199254740993", "1e3"}},
		{"numeric", []string{"12345678901234567890", "1e5"}},
		{"numeric", []string{"0.12345678901234567890", "1e-7"}},
		{"numeric", []string{"9007199254740993", "1.5", "NaN", "Infinity"}},
		{"numeric", []string{"1e-400"}},
		{"numeric", []string{"9e131071", "1e-16383"}},
		{"text", []string{"1e131072"}},
		{"text", []string{"1.0e-16383"}},
		{"text", []string{"1e200000"}},
		{"text", []string{"1e99999999999999999999"}},
		{"date", []string{"2026-02-28"}},
		{"timestamp", []string{"2026-02-28", "2026-02-28 10:20:30.5"}},
		{"timestamp with time zone", []string{"2026-02-28T10:20:30Z", "2026-02-28 10:20:30+02"}},
		{"uuid", []string{"6f9619ff-8b86-d011-b42d-00c04fc964ff"}},
		{"jsonb", []string{`"{""a"":1}"`, "[]"}},
		{"text", []string{"007", "12"}},
	} {
		s := sample(t, "f.csv", "c,x\n"+strings.Join(c.cells, ",1\n")+",1\n", 100)
		if s.Types[0] != c.want {
			t.Errorf("%q: %s, want %s", c.cells, s.Types[0], c.want)
		}
	}
	for _, cells := range []string{"2026-02-30", "01/02/2026", `""`, "yes", "+1", "1,000.0", "{a}"} {
		if s := sample(t, "f.tsv", "c\tx\n"+cells+"\t1\n", 100); s.Types[0] != "text" {
			t.Errorf("%s: %s, want text", cells, s.Types[0])
		}
	}
	// No value at all: nothing to narrow by.
	if s := sample(t, "f.csv", "c,x\n,1\n", 100); s.Types[0] != "text" || !s.Nulls[0][0] {
		t.Errorf("a column of NULLs: %s, nulls %v", s.Types[0], s.Nulls)
	}
}

// sample is ReadSample of text saved as name.
func sample(t *testing.T, name, text string, limit int) *Sample {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	f, _ := FormatOf(path)
	s, err := ReadSample(path, f, Options{}, limit)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestReadSampleStopsAtItsLimit(t *testing.T) {
	if s := sample(t, "f.csv", "c\n1\n2\nx\n", 2); s.Count != 2 || !s.More || s.Types[0] != "integer" {
		t.Errorf("%+v", s)
	}
	if s := sample(t, "f.csv", "c\n1\n2\n", 2); s.Count != 2 || s.More {
		t.Errorf("a file of the limit's rows: %+v", s)
	}
}

// A cell past the sample that its column's guessed type would change stops the
// load at its line; one it keeps, and any cell of a type not guessed, loads.
func TestReadRefusesWhatAGuessWouldChange(t *testing.T) {
	for _, c := range []struct {
		first, later string
		guess        string
		ok           bool
	}{
		{"1e300", "9007199254740993", "double precision", false},
		{"1e300", "0.5", "double precision", true},
		{"1", "00501", "integer", false},
		{"1", "-7", "integer", true},
		{"1.5", "1e5", "numeric", true},
		{"1.5", "NaN", "numeric", true},
		{"1.5", "007.5", "numeric", false},
		{"2026-01-02", "2026-01-02 10:30", "date", false},
		{"2026-01-02 10:30", "2026-01-02 10:30+05", "timestamp", false},
		{"2026-01-02 10:30", "2026-01-03", "timestamp", true},
		{"2026-01-02 10:30Z", "2026-01-02 10:30:00.1234567Z", "timestamp with time zone", false},
		{`"{""a"":1}"`, "5", "jsonb", true},
		{"x", "00501", "text", true},
	} {
		text := "c,x\n" + c.first + ",1\n,1\n" + c.later + ",1\n"
		s := sample(t, "f.csv", text, 1)
		if s.Guesses[0] != c.guess {
			t.Errorf("%s: guessed %s, want %s", c.first, s.Guesses[0], c.guess)
			continue
		}
		for _, guess := range []string{c.guess, ""} {
			file, err := NewFile(strings.NewReader(text), CSV, Options{})
			if err != nil {
				t.Fatal(err)
			}
			p := &Plan{}
			p.Add("c", &pgmo.Column{Name: "renamed"}, "")
			p.Add("x", &pgmo.Column{Name: "x"}, "")
			p.Columns[0].Guess = guess
			r := &Rows{}
			err = nil
			for _, e := range r.Read(p, file) {
				err = e
			}
			if c.ok || guess == "" {
				if err != nil || r.Count != 3 {
					t.Errorf("%s then %s as %q: %d rows, %v", c.first, c.later, guess, r.Count, err)
				}
				continue
			}
			if fe, ok := errors.AsType[*FileError](err); !ok || fe.Line != 4 || fe.Column != "c" {
				t.Errorf("%s then %s as %q: %v", c.first, c.later, guess, err)
			}
		}
	}
}

// A .jsonl names its types itself, and an object reads before its column is
// known to be json.
func TestReadSampleOfJSONL(t *testing.T) {
	s := sample(t, "f.jsonl", `{"_resultSet":{"columns":[{"name":"a","key":"a","type":"numeric(10,2)"},{"name":"b","key":"b","type":null}]}}
{"a":"1.50","b":{"k":1}}
{"_summary":{"status":"ok"}}
`, 10)
	if !slices.Equal(s.Types, []string{"numeric(10,2)", "jsonb"}) || !slices.Equal(s.Rows[0], []string{"1.50", `{"k":1}`}) {
		t.Errorf("%+v", s)
	}
}

// pg_type's bit and char are other types as SQL reads them.
func TestReadSampleOfJSONLTypes(t *testing.T) {
	s := sample(t, "f.jsonl", `{"_resultSet":{"columns":[{"name":"a","key":"a","type":"bit"},{"name":"b","key":"b","type":"char"},`+
		`{"name":"c","key":"c","type":"_bit"},{"name":"d","key":"d","type":"bpchar"}]}}
{"a":"1010","b":"x","c":"{101}","d":"abc"}
`, 10)
	if !slices.Equal(s.Types, []string{"bit varying", `"char"`, "bit varying[]", "bpchar"}) {
		t.Errorf("%q", s.Types)
	}
}

// An identity's options that a new sequence of its type would not have.
func TestIdentityOptions(t *testing.T) {
	seq := func(start, increment, low, high, cache int64) *pgmo.IdentitySequence {
		return &pgmo.IdentitySequence{Start: start, Increment: increment, MinValue: low, MaxValue: high, Cache: cache}
	}
	n := func(v int64) *int64 { return &v }
	for _, c := range []struct {
		dataType string
		seq      *pgmo.IdentitySequence
		want     pgmo.SequenceOptions
	}{
		{"smallint", seq(1, 1, 1, 1<<15-1, 1), pgmo.SequenceOptions{}},
		{"bigint", seq(1, 1, 1, 1<<63-1, 1), pgmo.SequenceOptions{}},
		{"bigint", seq(1, 1, 1, 1<<31-1, 1), pgmo.SequenceOptions{MaxValue: n(1<<31 - 1)}},
		{"integer", seq(1, 1, -5, 1<<31-1, 1), pgmo.SequenceOptions{MinValue: n(-5), Start: n(1)}},
		{"integer", seq(1, 1, 1, 1<<31-1, 20), pgmo.SequenceOptions{Cache: n(20)}},
	} {
		if got := identityOptions(c.seq, c.dataType); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %+v: %+v", c.dataType, *c.seq, got)
		}
	}
}

// A NOT NULL never validated may have NULLs under it, which the copy must take.
func TestCreateLikeUnvalidatedNotNull(t *testing.T) {
	cols := []*pgmo.Column{{Name: "a", Type: "integer", NotNull: true}, {Name: "b", Type: "integer", NotNull: true}}
	cons := []*pgmo.Constraint{{Kind: pgmo.ConstraintNotNull, Columns: []string{"a"}},
		{Kind: pgmo.ConstraintNotNull, Columns: []string{"b"}, Validated: true}}
	req, notes := CreateLike(cols, cons, CopySpec{Create: true})
	if req.Columns[0].NotNull || !req.Columns[1].NotNull || len(notes) != 1 || !strings.Contains(notes[0], "Column a allows NULLs") {
		t.Errorf("%+v, %q", req.Columns, notes)
	}
}

// A primary key keeps its deferral, and says what is not copied.
func TestCreateLikePrimaryKey(t *testing.T) {
	cons := []*pgmo.Constraint{{Kind: pgmo.ConstraintPrimaryKey, Columns: []string{"a INCLUDE"}, Deferrable: true, InitiallyDeferred: true,
		Definition: `PRIMARY KEY ("a INCLUDE") DEFERRABLE INITIALLY DEFERRED`}}
	spec := CopySpec{Create: true, PrimaryKey: true}
	req, notes := CreateLike(nil, cons, spec)
	if len(notes) != 0 || !req.Constraints[0].Deferrable || !req.Constraints[0].InitiallyDeferred {
		t.Errorf("%+v, %q", req.Constraints, notes)
	}
	cons[0].Definition = "PRIMARY KEY (a) INCLUDE (b)"
	if _, notes = CreateLike(nil, cons, spec); len(notes) != 1 || !strings.Contains(notes[0], "INCLUDE") {
		t.Errorf("notes %q", notes)
	}
}

// What CreateLike keeps of the source, and what it says it left out.
func TestCreateLike(t *testing.T) {
	cols := []*pgmo.Column{
		{Name: "id", Type: "integer", NotNull: true, Identity: pgmo.IdentityAlways,
			IdentitySequence: &pgmo.IdentitySequence{Start: 1, Increment: 1, MinValue: 1, MaxValue: 1<<31 - 1}},
		{Name: "n", Type: "bigint", Default: "nextval('app.n_seq'::regclass)"},
		{Name: "at", Type: "date", Default: "now()"},
		{Name: "g", Type: "integer", Generated: pgmo.GeneratedStored, GenerationExpression: "(id * 2)"},
	}
	cons := []*pgmo.Constraint{{Name: "t_pkey", Kind: pgmo.ConstraintPrimaryKey, Columns: []string{"id"}},
		{Name: "t_check", Kind: pgmo.ConstraintCheck}}
	spec := CopySpec{Target: pgmo.ObjectName{Schema: "app", Name: "t2"}, Create: true, Defaults: true, PrimaryKey: true}
	req, notes := CreateLike(cols, cons, spec)
	if len(notes) != 1 || !strings.Contains(notes[0], "Column n has no default") {
		t.Errorf("notes %q", notes)
	}
	if req.Columns[1].Default != "" || req.Columns[2].Default != "now()" || req.Columns[3].GenerationExpression != "(id * 2)" {
		t.Errorf("columns %+v", req.Columns)
	}
	if !reflect.DeepEqual(req.Columns[0].IdentityOptions, pgmo.SequenceOptions{}) {
		t.Errorf("a plain identity's options %+v", req.Columns[0].IdentityOptions)
	}
	if len(req.Constraints) != 1 || req.Constraints[0].Name != "" || !slices.Equal(req.Constraints[0].Columns, []string{"id"}) {
		t.Errorf("constraints %+v", req.Constraints)
	}
	spec.Defaults, spec.PrimaryKey = false, false
	if req, notes = CreateLike(cols, cons, spec); req.Columns[2].Default != "" || len(req.Constraints)+len(notes) != 0 {
		t.Errorf("without them: %+v, %q", req, notes)
	}
}

func TestMatchColumns(t *testing.T) {
	col := func(name string, g pgmo.GeneratedKind) *pgmo.Column { return &pgmo.Column{Name: name, Generated: g} }
	target := []*pgmo.Column{col("a", ""), col("g", pgmo.GeneratedStored), col("extra", "")}
	got, err := matchColumns([]*pgmo.Column{col("g", ""), col("a", ""), col("gone", pgmo.GeneratedStored)}, target, "app.t")
	if err != nil || !slices.Equal(got, []string{"a"}) {
		t.Errorf("%v, %v", got, err)
	}
	if _, err := matchColumns([]*pgmo.Column{col("a", ""), col("A", "")}, target, "app.t"); err == nil || !strings.Contains(err.Error(), `"A"`) {
		t.Errorf("a column the target lacks: %v", err)
	}
}

func TestOneColumnNote(t *testing.T) {
	if n := OneColumnNote(TSV, 1, 2); !strings.Contains(n, `one-column tsv`) || !strings.Contains(n, "2 ") {
		t.Errorf("%q", n)
	}
	if n := OneColumnNote(JSONL, 1, 2) + OneColumnNote(CSV, 2, 2) + OneColumnNote(CSV, 1, 0); n != "" {
		t.Errorf("%q", n)
	}
}

// A file pgms did not write, read as its Options say.
func TestCSVOptions(t *testing.T) {
	utf16 := "\xff\xfea\x00,\x00b\x00\n\x001\x00,\x00\xe9\x00\n\x00"
	for _, c := range []struct {
		name, text string
		o          Options
		cols       []string
		row        []any
		line       int
	}{
		{"semicolons", "a;b\n1;x,y\n", Options{Delimiter: ';'}, []string{"a", "b"}, []any{"1", "x,y"}, 2},
		{"no header", "1,\n", Options{NoHeader: true}, []string{"column1", "column2"}, []any{"1", nil}, 1},
		{"windows-1252", "a,b\n1,\x80\n", Options{Encoding: "windows-1252"}, []string{"a", "b"}, []any{"1", "\u20ac"}, 2},
		{"a UTF-16 mark", utf16, Options{}, []string{"a", "b"}, []any{"1", "\u00e9"}, 2},
		{"UTF-16 named, no mark", utf16[2:], Options{Encoding: encodingUTF16LE}, []string{"a", "b"}, []any{"1", "\u00e9"}, 2},
		{"UTF-16 named, with a mark", utf16, Options{Encoding: encodingUTF16LE}, []string{"a", "b"}, []any{"1", "\u00e9"}, 2},
		{"a UTF-8 mark", "\xef\xbb\xbfa,b\n1,2\n", Options{Encoding: encodingUTF8}, []string{"a", "b"}, []any{"1", "2"}, 2},
	} {
		f, err := NewFile(strings.NewReader(c.text), CSV, c.o)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		rows, lines, err := readRows(f)
		if err != nil || !slices.Equal(f.Columns(), c.cols) || len(rows) != 1 || !slices.Equal(rows[0], c.row) || lines[0] != c.line {
			t.Errorf("%s: columns %q, rows %q, lines %v, %v", c.name, f.Columns(), rows, lines, err)
		}
	}
}

// Text that is not in the file's encoding is refused with its place, not loaded
// with replacement characters.
func TestCSVRefusesAnotherEncoding(t *testing.T) {
	for text, o := range map[string]Options{
		"a,b\n1,\xe9\n": {},
		"a,b\n1,\x81\n": {Encoding: "windows-1252"},
	} {
		f, err := NewFile(strings.NewReader(text), CSV, o)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = readRows(f)
		fe, ok := errors.AsType[*FileError](err)
		if !ok || !errors.Is(err, ErrEncoding) || fe.Line != 2 || fe.Column != "b" {
			t.Errorf("%q: %v", text, err)
		}
	}
	if _, err := NewFile(strings.NewReader("\xe9\n"), CSV, Options{}); !errors.Is(err, ErrEncoding) {
		t.Errorf("a header: %v", err)
	}
}

func TestParseDelimiter(t *testing.T) {
	for s, want := range map[string]byte{";": ';', "|": '|', "tab": '\t', `\t`: '\t', "\t": '\t', "\x01": 1} {
		if b, err := ParseDelimiter(s); err != nil || b != want {
			t.Errorf("%q: %q, %v", s, b, err)
		}
	}
	for _, s := range []string{"", ";;", `"`, "\n", "\r", "\u00a7"} {
		if _, err := ParseDelimiter(s); err == nil {
			t.Errorf("%q: no error", s)
		}
	}
}

// What COPY writes in one session it reads in the other, so each setting that
// decides a value's text is the same in both, whatever their databases' own.
func TestCopySettingsAgree(t *testing.T) {
	for _, name := range []string{"datestyle", "intervalstyle", "lc_monetary"} {
		of := func(settings []string) string {
			i := slices.IndexFunc(settings, func(s string) bool { return strings.HasPrefix(s, name+" = ") })
			if i < 0 {
				return ""
			}
			return settings[i]
		}
		if src, dst := of(SourceSettings), of(TargetSettings); src == "" || src != dst {
			t.Errorf("%s: the source has %q, the target %q", name, src, dst)
		}
		if !strings.Contains(strings.ToLower(ExportSettings), "set "+name+" = ") {
			t.Errorf("%s: an exported file follows the database's", name)
		}
	}
	if money := "lc_monetary = 'C'"; !slices.Contains(SourceSettings, money) || !strings.Contains(ExportSettings, "SET "+money) {
		t.Error("money is not written in C's form, which a load reads")
	}
}

func TestMoneyText(t *testing.T) {
	for _, s := range []string{"-$1,234.56", "$0.05", "12.50", "12.5", "12", "+3", "1234567.89", "$1,234,567", "1,234", ".5", "12.5000", " 12.50 "} {
		if err := checkMoney(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"", "-", "$", "12,50", "12,50 \u20ac", "\u20ac12.50", "1.234,56", "1.234", "12.500", "1.234.567", "1,23,456",
		"1234,567", "1,234,56", "1e6", "NaN", "(5.00)", "12.", "1 234", "12.50\n"} {
		if err := checkMoney(s); err == nil {
			t.Errorf("%q: taken", s)
		}
	}
}

// A money cell in another locale's form ends the load at its line and column,
// a domain's too; a column left out or of another type takes any text.
func TestRowsCheckMoney(t *testing.T) {
	money := MoneyColumns([]pgmo.CopyColumn{
		{Name: "note", Type: "text", BaseTypeOID: pgtype.TextOID},
		{Name: "pay", Type: "app.amount", BaseTypeOID: moneyOID},
	})
	if !slices.Equal(money, []bool{false, true}) {
		t.Fatalf("MoneyColumns %v", money)
	}
	p := &Plan{}
	p.Add("out", &pgmo.Column{}, "not loaded")
	p.Add("n", &pgmo.Column{Name: "note"}, "")
	p.Add("p", &pgmo.Column{Name: "pay"}, "")
	for format, text := range map[Format]string{
		CSV: "out,n,p\n\"1,2\",\"1,2\",\"$1,234.50\"\nx,y,\nx,y,\"12,50\"\n",
		JSONL: `{"_resultSet":{"columns":[{"name":"out","key":"out"},{"name":"n","key":"n"},{"name":"p","key":"p"}]}}
{"out":"1,2","n":"1,2","p":"$1,234.50"}
{"out":"x","n":"y","p":null}
{"out":"x","n":"y","p":"12,50"}
`,
	} {
		f, err := NewFile(strings.NewReader(text), format, Options{})
		if err != nil {
			t.Fatal(err)
		}
		read := &Rows{Money: money}
		var last error
		for _, err := range read.Read(p, f) {
			last = err
		}
		fe, ok := errors.AsType[*FileError](last)
		if !ok || fe.Line != 4 || fe.Column != "p" || !strings.Contains(fe.Error(), `"12,50" is not an amount`) || read.Count != 2 {
			t.Errorf("%s: %v after %d rows", format, last, read.Count)
		}
	}
}
