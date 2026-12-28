package dataload

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/export"
)

// sample.go reads the start of a file before it is loaded: rows to show, and
// each column's type guessed from its values, for a table made from the file.

// PreviewRows is how many rows a Sample keeps to show.
const PreviewRows = 100

// Sample is the start of a file.
type Sample struct {
	Columns []string
	// Types is each column's type, as SQL writes it: the file's own where it
	// names one (.jsonl), else the narrowest every value read fits, text for a
	// column with none.
	Types []string
	// Guesses are the Types guessed from the values, "" for one the file names:
	// what a Column's Guess is.
	Guesses []string
	// Rows are the first PreviewRows rows, Nulls their NULL cells.
	Rows  [][]string
	Nulls [][]bool
	// Count is the rows read; More reports that the file has more.
	Count int
	More  bool
	// Encoding is what a .csv or .tsv was read as, "" for a .jsonl.
	Encoding string
}

// ReadSample reads up to limit rows of the file at path. A row that does not
// read is the *FileError a load would end on.
func ReadSample(path string, f Format, o Options, limit int) (*Sample, error) {
	file, closer, err := Open(path, f, o)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	s := &Sample{Columns: file.Columns(), Types: make([]string, len(file.Columns())),
		Guesses: make([]string, len(file.Columns()))}
	switch f := file.(type) {
	case *csvImport:
		s.Encoding = f.encoding
	case *jsonlImport:
		f.loose = true
		for i, t := range f.types {
			s.Types[i] = columnType(t)
		}
	}
	guesses := make([]typeGuess, len(s.Columns))
	for {
		cells, isNull, _, err := file.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if s.Count == limit {
			s.More = true
			break
		}
		s.Count++
		if len(s.Rows) < PreviewRows {
			s.Rows, s.Nulls = append(s.Rows, cells), append(s.Nulls, isNull)
		}
		for i, c := range cells {
			if !isNull[i] {
				guesses[i].add(c)
			}
		}
	}
	for i := range s.Types {
		if s.Types[i] == "" {
			s.Types[i] = guesses[i].typeName()
			s.Guesses[i] = s.Types[i]
		}
	}
	return s, nil
}

// columnType is a .jsonl's type name, pg_type's spelling, as a column's type:
// bit without its length is bit(1) in SQL, and char is character(1).
func columnType(name string) string {
	switch name {
	case "bit":
		return "bit varying"
	case "_bit":
		return "bit varying[]"
	case "char":
		return `"char"`
	}
	return name
}

// guessed are the types a column may be given, the narrowest first, each with
// the test of a value it takes unchanged: a number with a leading zero (a
// postal code) is text, since a numeric column would drop it. Dates are ISO's
// alone: 01/02/2026 names two days, by the server's DateStyle. numeric comes
// twice: for plain numbers, then for those with an exponent, or beside a NaN,
// that double precision would round.
var guessed = []struct {
	name string
	fits func(string) bool
}{
	{"boolean", isBool},
	{"integer", func(s string) bool { return isInteger(s, 32) }},
	{"bigint", func(s string) bool { return isInteger(s, 64) }},
	{"numeric", plainNumber.MatchString},
	{"double precision", isFloat},
	{"numeric", isNumeric},
	{"date", func(s string) bool { d, ok := parseMoment(s); return ok && !d.time }},
	{"timestamp", func(s string) bool { d, ok := parseMoment(s); return ok && !d.zone }},
	{"timestamp with time zone", func(s string) bool { _, ok := parseMoment(s); return ok }},
	{"uuid", uuidText.MatchString},
	{"jsonb", isJSONDocument},
}

// typeGuess narrows guessed as a column's values are read: a set bit is a
// type some value did not fit.
type typeGuess struct {
	out  uint
	seen bool
}

func (g *typeGuess) add(cell string) {
	g.seen = true
	for i := range guessed {
		if g.out&(1<<i) == 0 && !guessed[i].fits(cell) {
			g.out |= 1 << i
		}
	}
}

func (g *typeGuess) typeName() string {
	if g.seen {
		for i, t := range guessed {
			if g.out&(1<<i) == 0 {
				return t.name
			}
		}
	}
	return "text"
}

// checkGuess refuses a cell its column's guessed type does not fit, in a row
// past those the type was guessed from. The server would store some of them
// changed without a word: a number rounded, a leading zero, a time or a time
// zone dropped. A uuid or jsonb column it keeps or refuses itself.
func checkGuess(cell, guess string) error {
	if guess == "uuid" || guess == "jsonb" {
		return nil
	}
	known := false
	for _, t := range guessed {
		if t.name == guess {
			if t.fits(cell) {
				return nil
			}
			known = true
		}
	}
	if !known {
		return nil // text
	}
	return fmt.Errorf("%q would not be kept as written in %s, the type guessed from the file's first rows: "+
		"give the column another type, such as text", cell, guess)
}

var (
	plainNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)
	uuidText    = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	momentText  = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?:[ T](\d{2}:\d{2}(?::\d{2}(?:\.\d{1,6})?)?)(Z|[+-]\d{2}(?::?\d{2})?)?)?$`)
)

func isBool(s string) bool {
	switch s {
	case "t", "f", "true", "false", "True", "False", "TRUE", "FALSE":
		return true
	}
	return false
}

func isInteger(s string, bits int) bool {
	if !plainNumber.MatchString(s) {
		return false
	}
	_, err := strconv.ParseInt(s, 10, bits)
	return err == nil
}

// isFloat reports a number that double precision gives back as it is, zeros at
// its ends aside: 1e300, but not 9007199254740993 or 1e-400.
func isFloat(s string) bool {
	if isNonFinite(s) {
		return true
	}
	d, ok := parseDecimal(s)
	if !ok {
		return false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return false
	}
	kept, ok := parseDecimal(strconv.FormatFloat(f, 'e', -1, 64))
	return ok && kept.digits == d.digits && (d.digits == "" || kept.point == d.point)
}

// The digits numeric holds before the decimal point and after it.
const (
	numericWhole    = 131072
	numericFraction = 16383
)

func isNumeric(s string) bool {
	if isNonFinite(s) {
		return true
	}
	d, ok := parseDecimal(s)
	return ok && d.point <= numericWhole && d.scale <= numericFraction
}

// isNonFinite reports a value both double precision and numeric take besides
// the numbers.
func isNonFinite(s string) bool {
	return s == "NaN" || s == "Infinity" || s == "-Infinity"
}

// decimal is a number's text taken apart, its sign aside.
type decimal struct {
	digits string // the significant ones, "" for zero
	point  int    // where the decimal point is, counted from digits' start
	scale  int    // the digits written after the point, the exponent applied
}

func parseDecimal(s string) (decimal, bool) {
	if !export.IsJSONNumber(s) {
		return decimal{}, false
	}
	mantissa, exponent := strings.TrimPrefix(s, "-"), 0
	if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
		// 32 bits: past any type's range, and no sum below overflows.
		e, err := strconv.ParseInt(mantissa[i+1:], 10, 32)
		if err != nil {
			return decimal{}, false
		}
		mantissa, exponent = mantissa[:i], int(e)
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	return decimal{
		digits: strings.TrimRight(digits, "0"),
		point:  len(digits) - len(fraction) + exponent,
		scale:  len(fraction) - exponent,
	}, true
}

// moment is what an ISO date or timestamp says besides its date.
type moment struct{ time, zone bool }

func parseMoment(s string) (moment, bool) {
	m := momentText.FindStringSubmatch(s)
	if m == nil || strings.HasPrefix(s, "0000") {
		return moment{}, false
	}
	if _, err := time.Parse(time.DateOnly, m[1]); err != nil {
		return moment{}, false
	}
	if m[2] != "" {
		layout := time.TimeOnly
		if len(m[2]) == len("15:04") {
			layout = "15:04"
		}
		if _, err := time.Parse(layout, m[2]); err != nil {
			return moment{}, false
		}
	}
	return moment{time: m[2] != "", zone: m[3] != ""}, true
}

func isJSONDocument(s string) bool {
	return s != "" && (s[0] == '{' || s[0] == '[') && json.Valid([]byte(s))
}
