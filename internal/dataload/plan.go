package dataload

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
)

// plan.go is what a load does with a file: which column goes where, the rows
// it sends, and the file's line behind a failure.

// Column is one file column and what the load does with it.
type Column struct {
	File string
	Col  *pgmo.Column // the table's column it names
	Skip string       // why it is not loaded ("generated"); "" when it is
	// Guess is the type of a column made for the file, when it is the one
	// guessed from its first rows (Sample.Guesses): a later cell it does not
	// fit is refused. "" checks none.
	Guess string
}

// Plan is the file's columns mapped onto the table's.
type Plan struct {
	Columns  []Column       // in file order
	Load     []int          // the file columns loaded, in load order
	Defaults []*pgmo.Column // the table's columns the file does not name
}

// Add appends the file's next column, loading col unless skip says why not. A
// column the server generates is skipped whatever skip is.
func (p *Plan) Add(file string, col *pgmo.Column, skip string) {
	if skip == "" && col.Generated != pgmo.GeneratedNone {
		skip = "generated"
	}
	if skip == "" {
		p.Load = append(p.Load, len(p.Columns))
	}
	p.Columns = append(p.Columns, Column{File: file, Col: col, Skip: skip})
}

// LoadColumns is the destination columns of the load, in load order.
func (p *Plan) LoadColumns() []string {
	return slicex.Map(p.Load, func(fi int) string { return p.Columns[fi].Col.Name })
}

// Identities are the identity columns taking the file's values, quoted.
func (p *Plan) Identities() []string {
	var out []string
	for _, c := range p.Columns {
		if c.Skip == "" && c.Col.Identity != pgmo.IdentityNone {
			out = append(out, pgsql.QuoteIdent(c.Col.Name))
		}
	}
	return out
}

// IdentityNote warns that the identity columns named take the file's values;
// "" for none.
func IdentityNote(identity []string) string {
	if len(identity) == 0 {
		return ""
	}
	return "Identity column " + strings.Join(identity, ", ") + " takes the file's values, and its sequence " +
		"is not advanced: a later insert can collide with a loaded value until the sequence is restarted past it."
}

// Rows is the load's rows as read: each file row's
// loaded cells. Count is the rows yielded so far, and EmptyCells the empty
// strings read (a one-column CSV cannot tell them from NULL). Lines maps a
// row's number back to its file line.
type Rows struct {
	// Money marks the loaded columns that hold money, in load order
	// (MoneyColumns): a cell of one is refused unless it is in the form
	// UseFileSettings has the server read. Nil checks none.
	Money []bool

	Count, EmptyCells int64
	Lines             RowLines
}

// Read is file's rows, p's loaded columns alone.
func (r *Rows) Read(p *Plan, file File) iter.Seq2[[]any, error] {
	return func(yield func([]any, error) bool) {
		for {
			cells, isNull, line, err := file.Next()
			if err == io.EOF {
				return
			}
			if err != nil {
				yield(nil, err)
				return
			}
			vals := make([]any, len(p.Load))
			for i, fi := range p.Load {
				if isNull[fi] {
					continue
				}
				if cells[fi] == "" {
					r.EmptyCells++
				}
				if r.Money != nil && r.Money[i] {
					if err := checkMoney(cells[fi]); err != nil {
						yield(nil, &FileError{Line: line, Column: p.Columns[fi].File, Err: err})
						return
					}
				}
				if guess := p.Columns[fi].Guess; guess != "" {
					if err := checkGuess(cells[fi], guess); err != nil {
						yield(nil, &FileError{Line: line, Column: p.Columns[fi].File, Err: err})
						return
					}
				}
				vals[i] = cells[fi]
			}
			r.Count++
			r.Lines.Add(r.Count, int64(line))
			if !yield(vals, nil) {
				return
			}
		}
	}
}

// OneColumnNote warns that a .csv or .tsv of one column writes a NULL as "",
// as it does an empty string: empty of them were read. "" for nothing to say.
func OneColumnNote(f Format, columns int, empty int64) string {
	if f == JSONL || columns != 1 || empty == 0 {
		return ""
	}
	return fmt.Sprintf("A one-column %s file writes a NULL as \"\", the same as "+
		"an empty string: its %d \"\" cells were read as empty strings, none as NULL. Export to .jsonl to keep NULLs.", f, empty)
}

// RowLines maps a row number to the file line it began on, keeping one entry
// for each place the difference between the two changes: a quoted value
// holding line breaks, or a blank line.
type RowLines []struct{ row, delta int64 }

// Add records that row began on line.
func (l *RowLines) Add(row, line int64) {
	if n := len(*l); n == 0 || (*l)[n-1].delta != line-row {
		*l = append(*l, struct{ row, delta int64 }{row, line - row})
	}
}

// Line is the file line row began on.
func (l RowLines) Line(row int64) int64 {
	i := sort.Search(len(l), func(i int) bool { return l[i].row > row })
	if i == 0 {
		return row
	}
	return row + l[i-1].delta
}

// JSONColumns marks the json and jsonb columns of cols, and those of a
// domain over one: the export writes their cells as JSON too.
func JSONColumns(cols []pgmo.CopyColumn) []bool {
	return slicex.Map(cols, func(c pgmo.CopyColumn) bool {
		return c.BaseTypeOID == pgtype.JSONOID || c.BaseTypeOID == pgtype.JSONBOID
	})
}

// moneyOID is money's OID, which pgtype does not name.
const moneyOID = 790

// MoneyColumns marks the money columns of cols, and those of a domain over it.
func MoneyColumns(cols []pgmo.CopyColumn) []bool {
	return slicex.Map(cols, func(c pgmo.CopyColumn) bool { return c.BaseTypeOID == moneyOID })
}

// moneyText is an amount as lc_monetary C writes it, -$1,234.56, the sign, the
// $, the commas and the decimals optional. Three decimals are left out: 1.234
// is 1234 where the point groups thousands.
var moneyText = regexp.MustCompile(`^ *[-+]?\$?(?:(?:[0-9]+|[0-9]{1,3}(?:,[0-9]{3})+)(?:\.(?:[0-9]{1,2}|[0-9]{4,}))?|\.(?:[0-9]{1,2}|[0-9]{4,})) *$`)

// checkMoney refuses a money cell in another form than moneyText's. The server
// would take some of them as another amount without a word: under C, 12,50 is
// 1250 and an empty string is 0.
func checkMoney(cell string) error {
	if moneyText.MatchString(cell) {
		return nil
	}
	return fmt.Errorf("%q is not an amount written like -$1,234.56: a decimal point, commas only between groups of "+
		"three digits, and not three decimals, which can be thousands", cell)
}

// copyPlace is what follows "COPY <table>, line " in the last entry of a
// CONTEXT, whole: the row and, when it is one value's fault, the column. Only a
// column's value can hold a line break: a row is quoted as sent, its breaks
// escaped.
var copyPlace = regexp.MustCompile(`\A(\d+)(?:, column ((?s:.+?)): (?:null input|"(?s:.*)")|: "[^\n]*")?\z`)

// copyContext is the row, and the column or "", that where, the CONTEXT of a
// failed COPY into table, names. The server writes names unquoted and data as
// it is, and either can read as a place: so the table's name is matched as
// given, and the entry has to run to the end of where, as a trigger's entries
// come before it. Of two that do, the second is inside the first's value.
func copyContext(where, table string) (row int64, column string, ok bool) {
	for more := true; more; _, where, more = strings.Cut(where, "\n") {
		rest, found := strings.CutPrefix(where, "COPY "+table+", line ")
		if !found {
			continue
		}
		if m := copyPlace.FindStringSubmatch(rest); m != nil {
			row, err := strconv.ParseInt(m[1], 10, 64)
			return row, m[2], err == nil
		}
	}
	return 0, "", false
}

// dataException is SQLSTATE class 22: a value its column's type refuses.
const dataException = "22"

// Fault is where in the file a failed load into table failed: a *FileError of
// the reading, a value pgmo refused, or the row the server's CONTEXT names.
// table is its name alone, unquoted. ok is false when err names no place.
// value reports that the file is at fault — it does not read, or a value does
// not fit its column — rather than a rule of the table's (a constraint, a
// trigger).
func Fault(err error, table string, lines RowLines) (at *FileError, value, ok bool) {
	if fe, ok := errors.AsType[*FileError](err); ok {
		return fe, true, true
	}
	if ve, ok := errors.AsType[*pgmo.CopyValueError](err); ok {
		return &FileError{Line: int(lines.Line(ve.Row)), Column: pgsql.QuoteIdent(ve.Column), Err: errors.New(ve.Reason)}, true, true
	}
	if pe, ok := pgmo.AsPgError(err); ok {
		if row, column, ok := copyContext(pe.Where, table); ok {
			return &FileError{Line: int(lines.Line(row)), Column: column, Err: errors.New(pe.Message)},
				strings.HasPrefix(pe.Code, dataException), true
		}
	}
	return nil, false, false
}
