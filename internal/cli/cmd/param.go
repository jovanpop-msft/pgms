package cmd

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/pgms/internal/sqltext"
)

// optParam is query run's --param n=value:type.
const optParam = "param"

func paramOption() spec.Option {
	return spec.Option{Name: optParam, Type: spec.TypeRepeat, Audit: spec.AuditHash,
		Help: "n=value:type, e.g. 1=42:int4: bind $n as a parameter of that type; one statement only"}
}

// maxParam is the highest $n the protocol can bind: Bind counts its
// parameters in an int16.
const maxParam = 65535

// param is one --param, checked offline: its type is resolved, and its value
// checked against it, once connected (checkParamTypes).
type param struct {
	n     int    // $n
	value string // as given: the type's input function reads it
	typ   string // as given: resolved on the session, as the script's names are
}

func (p param) name() string { return "$" + strconv.Itoa(p.n) }

// parseParam reads one --param value: the number up to the first '=', the
// type after the last ':' (a value may hold both characters; a type name
// holds neither).
func parseParam(raw string) (param, error) {
	bad := func(msg string) (param, error) {
		return param{}, usageError(fmt.Sprintf("--param %q: %s", raw, msg),
			"Give --param n=value:type for $n, e.g. --param 1=42:int4 or --param 2=O'Brien:text.")
	}
	name, rest, ok := strings.Cut(raw, "=")
	if !ok {
		return bad("no '='")
	}
	colon := strings.LastIndexByte(rest, ':')
	if colon < 0 {
		return bad("no ':type' after the value")
	}
	value, typ := rest[:colon], strings.TrimSpace(rest[colon+1:])
	digits := strings.TrimPrefix(strings.TrimSpace(name), "$")
	n, err := strconv.Atoi(digits)
	if err != nil || n < 1 || n > maxParam || strings.Trim(digits, "0123456789") != "" {
		return bad(fmt.Sprintf("%q is not a parameter number: $1 to $%d", name, maxParam))
	}
	switch {
	case typ == "":
		return bad("no type after the ':'")
	case strings.ContainsRune(typ, '('):
		// The server binds a parameter by its type's OID alone: a typmod
		// would be dropped without a word, and numeric(9,2) would round
		// nothing.
		return param{}, usageError(fmt.Sprintf("--param %q: a parameter's type has no length, precision or scale", raw),
			"Give the bare type (varchar, numeric): a value too long or too precise for a column fails when it is written there.")
	}
	return param{n: n, value: value, typ: typ}, nil
}

// readParams is query run's --param values, checked against script: one
// statement, whose $n are exactly the parameters given. Nil when none was
// given.
func readParams(values []string, script string) ([]param, error) {
	if len(values) == 0 {
		return nil, nil
	}
	var ps []param
	for _, raw := range values {
		p, err := parseParam(raw)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(ps, func(q param) bool { return q.n == p.n }) {
			return nil, usageError("--param "+p.name()+" given more than once", "Give each parameter once.")
		}
		ps = append(ps, p)
	}
	if n := len(sqltext.SplitStatements(script)); n != 1 {
		return nil, usageError(fmt.Sprintf("--param needs a script of one statement; this one has %d", n),
			"Bind parameters to a single statement: the extended protocol binds one statement's $n.")
	}
	slices.SortFunc(ps, func(a, b param) int { return a.n - b.n })
	used := query.ParamNumbers(script)
	for _, p := range ps {
		if !used[p.n] {
			return nil, usageError("--param "+p.name()+" is not in the script",
				"Give a --param for each $n the statement uses, and no others.")
		}
		delete(used, p.n)
	}
	if len(used) > 0 {
		missing := make([]int, 0, len(used))
		for n := range used {
			missing = append(missing, n)
		}
		slices.Sort(missing)
		names := slicex.Map(missing, func(n int) string { return "$" + strconv.Itoa(n) })
		return nil, usageError("the script uses "+strings.Join(names, ", ")+" but no --param gives it",
			"Give a --param for each $n the statement uses.")
	}
	return ps, nil
}

// bindParams resolves ps's types on sess and checks each value against its
// type; the result is what query.WithParams binds. Nothing of the script has
// been sent when it refuses.
func bindParams(ctx context.Context, sess Session, ps []param) ([]query.Param, error) {
	names := slicex.Map(ps, func(p param) string { return p.typ })
	types, err := sess.ParamTypes(ctx, names)
	if err != nil {
		te, named := errors.AsType[*query.ParamTypeError](err)
		if pe, ok := pgmo.AsPgError(err); ok && named {
			// to_regtype refuses a name it cannot parse.
			return nil, usageError(fmt.Sprintf("--param: type %q: %s", te.Name, pe.Message), "Give a type name as SQL writes it: int4, text, timestamptz, public.my_domain, int4[].")
		}
		return nil, err
	}
	out := make([]query.Param, len(ps))
	for i, p := range ps {
		t := types[i]
		if t.OID == 0 {
			return nil, output.NewError(output.CodeNotFound, fmt.Sprintf("--param %s: type %q does not exist", p.name(), p.typ),
				"Name a type the session's search_path finds, or schema-qualify it.")
		}
		if err := checkParamValue(p, t); err != nil {
			return nil, err
		}
		out[i] = query.Param{Value: p.value, OID: t.OID}
	}
	return out, nil
}

// ambiguousDate is a run of numbers separated by '-', '/' or '.': a date as
// DateStyle reads it, unless it is ISO's YYYY-MM-DD.
var ambiguousDate = regexp.MustCompile(`[0-9]+(?:[-/.][0-9]+)+`)

var isoDate = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// checkParamValue refuses a value the server would read one way under one
// setting and another way under another, with no error:
//
//   - a date type's input reads 01/02/2026 (and 01-02-2026, 26.01.02) by
//     DateStyle, so a value holding one is refused; ISO's YYYY-MM-DD reads
//     the same under every DateStyle. A number run after ':' is a time's
//     seconds or its zone, not a date.
//   - money's input reads its separators and currency sign by lc_monetary,
//     so 12.50 can be 1250.
//
// Anything else the type's input function refuses, the server reports.
func checkParamValue(p param, t query.ParamType) error {
	if t.Money {
		return usageError(fmt.Sprintf("--param %s: %s reads its separators by the server's lc_monetary, so the amount is not certain", p.name(), t.Name),
			"Bind numeric and cast in the SQL: $"+strconv.Itoa(p.n)+"::numeric::money.")
	}
	if !t.Dates {
		return nil
	}
	for _, loc := range ambiguousDate.FindAllStringIndex(p.value, -1) {
		if loc[0] > 0 && p.value[loc[0]-1] == ':' {
			continue
		}
		if d := p.value[loc[0]:loc[1]]; !isoDate.MatchString(d) {
			return usageError(fmt.Sprintf("--param %s: %q is read by the session's DateStyle, so the day is not certain", p.name(), d),
				"Write the date as YYYY-MM-DD (ISO 8601), with any time after it: 2026-01-02 10:00:00+01.")
		}
	}
	return nil
}
