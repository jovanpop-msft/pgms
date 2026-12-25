package query

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/radix29/pgms/internal/sqltext"
)

// Param is one bound parameter: $n's value as text, converted by its type's
// input function on the server, and the type's OID.
type Param struct {
	Value string
	OID   uint32
}

// WithParams binds ps to $1…$n of the script, which must be one statement:
// the extended protocol binds one statement's parameters. A value is never
// pasted into the SQL text.
func WithParams(ps []Param) Option {
	return func(o *runOptions) { o.params = ps }
}

// errParamsNeedOneStatement is what a run with parameters and more than one
// statement reports instead of running.
var errParamsNeedOneStatement = errors.New("bound parameters need a script of one statement")

// paramArgs is ps as ExecParams takes them; nil for none.
func paramArgs(ps []Param) (values [][]byte, oids []uint32) {
	if len(ps) == 0 {
		return nil, nil
	}
	values, oids = make([][]byte, len(ps)), make([]uint32, len(ps))
	for i, p := range ps {
		values[i], oids[i] = []byte(p.Value), p.OID
	}
	return values, oids
}

// ParamNumbers is the set of $n a script refers to, in its statements'
// code (not in a literal, comment or quoted identifier). A $n with letters
// after it ($1abc, which the server refuses) counts by its digits.
func ParamNumbers(script string) map[int]bool {
	buf := []rune(script)
	out := map[int]bool{}
	var st sqltext.State
	for i := 0; i < len(buf); {
		var t sqltext.Token
		t, st = sqltext.Next(buf, i, len(buf), st)
		if t.Kind == sqltext.KindEnd {
			break
		}
		if t.Kind == sqltext.KindParam {
			j := t.Start + 1
			for j < t.End && buf[j] >= '0' && buf[j] <= '9' {
				j++
			}
			if n, err := strconv.Atoi(string(buf[t.Start+1 : j])); err == nil {
				out[n] = true
			}
		}
		i = t.End
	}
	return out
}

// ParamType is a type name resolved on the session: what a parameter
// declared with it binds as.
type ParamType struct {
	// OID is the type's, 0 when the name names no type.
	OID uint32

	// Name is format_type's spelling of it.
	Name string

	// Dates reports that the type is, or holds (through a domain, an array,
	// a range, a multirange or a composite's attribute), date, timestamp or timestamptz: types whose
	// input reads a numeric date by the session's DateStyle.
	Dates bool

	// Money reports that the type is, or holds, money, whose input reads
	// separators and the currency sign by lc_monetary.
	Money bool
}

// paramTypeSQL resolves $1 as the session's search_path does (to_regtype),
// then walks what the type is made of: a domain's base, an array's element,
// a range's subtype, a multirange's range and a composite's attributes.
const paramTypeSQL = `WITH RECURSIVE r(oid) AS (
    SELECT pg_catalog.to_regtype($1)::oid
  UNION
    SELECT v.x
    FROM r
    JOIN pg_catalog.pg_type t ON t.oid = r.oid
    CROSS JOIN LATERAL (
        SELECT NULLIF(t.typbasetype, 0)
        UNION ALL SELECT NULLIF(t.typelem, 0)
        UNION ALL SELECT g.rngsubtype FROM pg_catalog.pg_range g WHERE g.rngtypid = t.oid
        UNION ALL SELECT g.rngtypid FROM pg_catalog.pg_range g WHERE g.rngmultitypid = t.oid
        UNION ALL SELECT a.atttypid FROM pg_catalog.pg_attribute a
            WHERE a.attrelid = t.typrelid AND a.attnum > 0 AND NOT a.attisdropped
    ) v(x)
    WHERE v.x IS NOT NULL
)
SELECT t.oid::int8, pg_catalog.format_type(t.oid, NULL),
    EXISTS (SELECT 1 FROM r WHERE r.oid IN ('pg_catalog.date'::pg_catalog.regtype,
        'pg_catalog.timestamp'::pg_catalog.regtype, 'pg_catalog.timestamptz'::pg_catalog.regtype)),
    EXISTS (SELECT 1 FROM r WHERE r.oid = 'pg_catalog.money'::pg_catalog.regtype)
FROM pg_catalog.pg_type t
WHERE t.oid = pg_catalog.to_regtype($1)::oid`

// ParamTypeError is ParamTypes's failure on one name: the server could not
// parse it, or the read failed.
type ParamTypeError struct {
	Name string
	Err  error
}

func (e *ParamTypeError) Error() string { return fmt.Sprintf("type %q: %v", e.Name, e.Err) }

func (e *ParamTypeError) Unwrap() error { return e.Err }

// ParamTypes resolves each of names on the session, so a name the script
// would see under its search_path means the same here. A name that names no
// type comes back with OID 0; one the server cannot parse is an error naming
// it.
func (s *Session) ParamTypes(ctx context.Context, names []string) ([]ParamType, error) {
	s.busy.Lock()
	defer s.busy.Unlock()
	if s.lost.Load() {
		return nil, ErrSessionLost
	}
	out := make([]ParamType, len(names))
	for i, name := range names {
		var oid int64
		var p ParamType
		err := s.conn.QueryRow(ctx, paramTypeSQL, unprepared, name).Scan(&oid, &p.Name, &p.Dates, &p.Money)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			p = ParamType{}
		case err != nil:
			if s.conn.PgConn().IsClosed() {
				s.lost.Store(true)
			}
			return nil, &ParamTypeError{Name: name, Err: err}
		default:
			p.OID = uint32(oid)
		}
		out[i] = p
	}
	return out, nil
}
