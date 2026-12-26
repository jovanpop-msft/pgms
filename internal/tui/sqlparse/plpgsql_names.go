package sqlparse

import (
	"slices"
	"strconv"
	"strings"
)

// plpgsql_names.go reads the names a PL/pgSQL body has of its own at one
// offset: PLStatementAt keeps the declarations in scope there, Variables reads
// them. Checked on pg15 and pg18:
//
//   - a declaration sees the ones above it, not itself, and ends with its
//     block's END, whose exception handlers still see it;
//   - a FOR over a range or a bound cursor declares its variable, visible in the
//     loop and not in its header; over a query it needs one declared;
//   - SQLSTATE and SQLERRM exist in an exception handler only, a block nested in
//     one included;
//   - a trigger function has NEW, OLD and TG_*, an event trigger's TG_EVENT and
//     TG_TAG alone;
//   - constants, SQLSTATE and SQLERRM cannot be assigned to.

// PLVariable is one name of a PL/pgSQL body.
type PLVariable struct {
	Name string // as stored: folded unless quoted
	Type string // as written, "" when not known
	// Row is the dotted name of the relation or type whose columns are the
	// variable's fields, nil when it has none that can be known. RowType
	// reports a %ROWTYPE, which names a relation and never another type.
	Row     []string
	RowType bool

	Parameter bool
	Constant  bool
	Cursor    bool // OPEN, FETCH and CLOSE take it
	Builtin   bool // PL/pgSQL's own: FOUND, SQLERRM, NEW, TG_OP

	bound bool // a cursor declared with its query, which a FOR can loop over
}

// Assignable reports whether a statement can write v. Of PL/pgSQL's own names
// only NEW and OLD are meant to be.
func (v PLVariable) Assignable() bool {
	return !v.Constant && (!v.Builtin || v.Name == "new" || v.Name == "old")
}

// PLRoutine is what the text around a body, or the dialog holding one, gives it.
type PLRoutine struct {
	// Parameters are in order, the unnamed ones too ("$2" counts them), and the
	// columns of a RETURNS TABLE last.
	Parameters            []PLVariable
	Trigger, EventTrigger bool
}

// AddParameter adds a parameter called name (as stored) of type typ.
func (r *PLRoutine) AddParameter(name, typ string) {
	buf := []rune(typ)
	v := typed(buf, Tokenize(buf, 0, len(buf)).Tokens)
	v.Name, v.Parameter = name, true
	r.Parameters = append(r.Parameters, v)
}

// SetReturns records the result type typ.
func (r *PLRoutine) SetReturns(typ string) {
	buf := []rune(typ)
	r.returns(Tokenize(buf, 0, len(buf)).Tokens)
}

func (r *PLRoutine) returns(toks []Token) {
	if len(toks) >= 3 && identFold(toks[0], "pg_catalog") && toks[1].Kind == TokenDot {
		toks = toks[2:]
	}
	if len(toks) > 0 && toks[0].Kind == TokenIdent {
		r.Trigger, r.EventTrigger = toks[0].Text == "trigger", toks[0].Text == "event_trigger"
	}
}

// PLRoutineAt reads buf[from:to], a CREATE FUNCTION or PROCEDURE up to its
// body; a DO gives nothing.
func PLRoutineAt(buf []rune, from, to int) PLRoutine {
	var r PLRoutine
	toks := Tokenize(buf, from, to).Tokens
	open := slices.IndexFunc(toks, func(t Token) bool { return t.Kind == TokenParenOpen })
	if open < 0 {
		return r
	}
	args, closed := splitArgs(toks[open+1:])
	r.Parameters = parameters(buf, args)
	if !closed {
		return r
	}
	rest := toks[open+1+groupLen(toks[open+1:]):]
	if len(rest) < 2 || !identFold(rest[0], "returns") {
		return r
	}
	if rest[1].Kind == TokenKeyword && rest[1].Text == "TABLE" && len(rest) > 2 && rest[2].Kind == TokenParenOpen {
		cols, _ := splitArgs(rest[3:])
		r.Parameters = append(r.Parameters, parameters(buf, cols)...)
		return r
	}
	r.returns(rest[1:])
	return r
}

// groupLen is the number of tokens up to and with the ')' that closes toks.
func groupLen(toks []Token) int {
	depth := 0
	for i, t := range toks {
		switch t.Kind {
		case TokenParenOpen:
			depth++
		case TokenParenClose:
			if depth == 0 {
				return i + 1
			}
			depth--
		}
	}
	return len(toks)
}

// parameters reads an argument list, "[mode] [name [mode]] type [default]" each.
func parameters(buf []rune, args [][]Token) []PLVariable {
	var out []PLVariable
	for _, arg := range args {
		if len(arg) == 0 {
			continue
		}
		arg = skipMode(arg)
		name := ""
		if namesParameter(arg) {
			name = aliasText(arg[0])
			arg = skipMode(arg[1:])
		}
		v := typed(buf, arg)
		v.Name, v.Parameter = name, true
		out = append(out, v)
	}
	return out
}

// skipMode is arg past the mode it starts with: "IN OUT" is one too.
func skipMode(arg []Token) []Token {
	for len(arg) > 1 && (arg[0].Kind == TokenKeyword && (arg[0].Text == "IN" || arg[0].Text == "VARIADIC") ||
		identFold(arg[0], "out") || identFold(arg[0], "inout")) {
		arg = arg[1:]
	}
	return arg
}

// typeOfWords start a type of several words and cannot name a parameter.
var typeOfWords = map[string]bool{"character": true, "char": true, "national": true, "nchar": true, "bit": true,
	"time": true, "timestamp": true, "interval": true, "setof": true}

// namesParameter reports whether arg starts with a name, a type after it,
// rather than with its type.
func namesParameter(arg []Token) bool {
	if len(arg) < 2 || arg[0].Kind != TokenIdent && arg[0].Kind != TokenKeyword {
		return false
	}
	if arg[1].Kind != TokenIdent && !(arg[1].Kind == TokenKeyword && (arg[1].Text == "IN" || arg[1].Text == "VARIADIC")) {
		return false
	}
	return arg[0].Quoted || !typeOfWords[arg[0].Text] && !(arg[0].Text == "double" && identFold(arg[1], "precision"))
}

// typed is a variable of the type toks starts with, ended by a default, NOT
// NULL or COLLATE.
func typed(buf []rune, toks []Token) PLVariable {
	depth := 0
	end := slices.IndexFunc(toks, func(t Token) bool {
		switch t.Kind {
		case TokenParenOpen:
			depth++
		case TokenParenClose:
			depth--
		case TokenArrow:
			return true
		case TokenOther:
			return buf[t.Start] == '='
		case TokenKeyword:
			return depth == 0 && (t.Text == "DEFAULT" || t.Text == "NOT" || t.Text == "COLLATE")
		}
		return false
	})
	if end >= 0 {
		toks = toks[:end]
	}
	if len(toks) == 0 {
		return PLVariable{}
	}
	v := PLVariable{Type: strings.Join(strings.Fields(string(buf[toks[0].Start:toks[len(toks)-1].End])), " ")}
	v.Cursor = identFold(toks[len(toks)-1], "refcursor")
	n := targetEnd(toks, 0)
	if n == 0 || toks[n-1].Kind != TokenIdent {
		return v
	}
	v.RowType = len(toks) == n+2 && buf[toks[n].Start] == '%' && identFold(toks[n+1], "rowtype")
	if v.RowType || len(toks) == n && !identFold(toks[0], "record") {
		for i := 0; i < n; i += 2 {
			v.Row = append(v.Row, toks[i].Text)
		}
	}
	return v
}

// triggerVariables are a trigger function's own names; eventTriggerVariables an
// event trigger function's.
var (
	triggerVariables = []PLVariable{
		{Name: "new", Type: "record"}, {Name: "old", Type: "record"},
		{Name: "tg_name", Type: "name"}, {Name: "tg_when", Type: "text"}, {Name: "tg_level", Type: "text"},
		{Name: "tg_op", Type: "text"}, {Name: "tg_relid", Type: "oid"}, {Name: "tg_relname", Type: "name"},
		{Name: "tg_table_name", Type: "name"}, {Name: "tg_table_schema", Type: "name"},
		{Name: "tg_nargs", Type: "integer"}, {Name: "tg_argv", Type: "text[]"},
	}
	eventTriggerVariables = []PLVariable{{Name: "tg_event", Type: "text"}, {Name: "tg_tag", Type: "text"}}
	handlerVariables      = []PLVariable{{Name: "sqlstate", Type: "text", Constant: true}, {Name: "sqlerrm", Type: "text", Constant: true}}
	foundVariable         = []PLVariable{{Name: "found", Type: "boolean"}}
)

// Variables is the names the body of r has at the cursor s was found for,
// innermost first, a hidden one left out.
func (s PLStatement) Variables(buf []rune, r PLRoutine) []PLVariable {
	var all []PLVariable // outermost first
	builtin := func(vars []PLVariable) {
		for _, v := range vars {
			v.Builtin = true
			all = append(all, v)
		}
	}
	builtin(foundVariable)
	if r.Trigger {
		builtin(triggerVariables)
	}
	if r.EventTrigger {
		builtin(eventTriggerVariables)
	}
	all = append(all, r.Parameters...)
	if s.handler {
		builtin(handlerVariables)
	}
	for _, d := range s.declared {
		toks := Tokenize(buf, d.start, d.end).Tokens
		if len(toks) < 2 {
			continue
		}
		if d.loop {
			all = append(all, loopVariable(toks, all)...)
		} else {
			all = append(all, declaration(buf, toks, all, r))
		}
	}
	if s.Block == PLDeclare {
		// A cursor's query reads its arguments.
		all = append(all, cursorArguments(buf, Tokenize(buf, s.Start, s.End).Tokens)...)
	}
	seen := map[string]bool{"": true} // no name: an unnamed parameter
	var out []PLVariable
	for _, v := range slices.Backward(all) {
		if !seen[v.Name] {
			seen[v.Name] = true
			out = append(out, v)
		}
	}
	return out
}

// lookup is the innermost of vars, outermost first, that t names.
func lookup(vars []PLVariable, t Token) (PLVariable, bool) {
	for _, v := range slices.Backward(vars) {
		if t.Kind == TokenIdent && v.Name == t.Text {
			return v, true
		}
	}
	return PLVariable{}, false
}

// declaration reads one of a DECLARE section, outer being what is above it.
func declaration(buf []rune, toks []Token, outer []PLVariable, r PLRoutine) PLVariable {
	name := aliasText(toks[0])
	rest := toks[1:]
	if identFold(rest[0], "alias") && len(rest) == 3 {
		v, ok := lookup(outer, rest[2])
		if text := string(buf[rest[2].Start:rest[2].End]); text[0] == '$' {
			if n, err := strconv.Atoi(text[1:]); err == nil && n >= 1 && n <= len(r.Parameters) {
				v, ok = r.Parameters[n-1], true
			}
		}
		if !ok {
			v = PLVariable{}
		}
		v.Name = name
		return v
	}
	if cursorWord(rest) >= 0 {
		return PLVariable{Name: name, Type: "cursor", Cursor: true, bound: true}
	}
	constant := len(rest) > 1 && identFold(rest[0], "constant")
	if constant {
		rest = rest[1:]
	}
	v := typed(buf, rest)
	v.Name, v.Constant = name, constant
	return v
}

// cursorWord is the index of CURSOR in "[[NO] SCROLL] CURSOR", what follows a
// cursor's name, or -1.
func cursorWord(toks []Token) int {
	for i, t := range toks {
		switch {
		case identFold(t, "cursor"):
			return i
		case !identFold(t, "no") && !identFold(t, "scroll"):
			return -1
		}
	}
	return -1
}

// cursorArguments is the arguments of the cursor toks declare.
func cursorArguments(buf []rune, toks []Token) []PLVariable {
	if len(toks) < 2 {
		return nil
	}
	i := cursorWord(toks[1:])
	if i < 0 || i+2 >= len(toks) || toks[i+2].Kind != TokenParenOpen {
		return nil
	}
	args, _ := splitArgs(toks[i+3:])
	return parameters(buf, args)
}

// loopVariable is the variable a loop's header declares, none when it uses one
// that exists: a FOR over a query, a FOREACH, a WHILE.
func loopVariable(toks []Token, outer []PLVariable) []PLVariable {
	if len(toks) < 4 || toks[0].Kind != TokenKeyword || toks[0].Text != "FOR" ||
		toks[2].Kind != TokenKeyword || toks[2].Text != "IN" {
		return nil
	}
	v := PLVariable{Name: aliasText(toks[1])}
	depth := 0
	for i, t := range toks[3:] {
		switch t.Kind {
		case TokenParenOpen:
			depth++
		case TokenParenClose:
			depth--
		case TokenDot:
			if depth == 0 && toks[3+i-1].Kind == TokenDot {
				v.Type = "integer"
				return []PLVariable{v}
			}
		}
	}
	if c, ok := lookup(outer, toks[3]); ok && c.bound && (len(toks) == 4 || toks[4].Kind == TokenParenOpen) {
		v.Type = "record"
		return []PLVariable{v}
	}
	return nil
}

// TakesValue reports whether tokens, a statement's up to the name being typed,
// end where a value goes that CurrentClause does not know for an expression's:
// a VALUES list, a CALL's argument, LIMIT and OFFSET.
func TakesValue(tokens []Token) bool {
	n := len(tokens)
	if n == 0 {
		return false
	}
	if t := tokens[n-1]; t.Kind == TokenKeyword && (t.Text == "LIMIT" || t.Text == "OFFSET") {
		return true
	}
	return IsCall(tokens) && openParen(tokens) >= 0 || InRow(tokens)
}

// InRow reports whether tokens end inside a row of a VALUES list, at any depth.
func InRow(tokens []Token) bool {
	for open := openParen(tokens); open >= 0; open = openParen(tokens[:open]) {
		if inValues(tokens[:open]) {
			return true
		}
	}
	return false
}

// inValues reports whether a '(' after tokens opens a row of a VALUES list.
func inValues(tokens []Token) bool {
	depth := 0
	for _, t := range slices.Backward(tokens) {
		switch t.Kind {
		case TokenParenClose:
			depth++
		case TokenParenOpen:
			if depth == 0 {
				return false
			}
			depth--
		case TokenKeyword:
			if depth == 0 {
				return t.Text == "VALUES"
			}
		case TokenComma:
		default:
			if depth == 0 {
				return false
			}
		}
	}
	return false
}

// ReadsVariables reports whether tokens' statement takes a PL/pgSQL body's
// variables: a query, a data change or a CALL, and a CREATE TABLE AS's query,
// but no other utility statement.
func ReadsVariables(tokens []Token) bool {
	if len(tokens) == 0 {
		return false
	}
	t := tokens[0]
	if t.Kind == TokenParenOpen || IsCall(tokens) {
		return true
	}
	if t.Kind != TokenKeyword {
		return false
	}
	if t.Text != "CREATE" {
		return startsQuery[t.Text]
	}
	table := slices.IndexFunc(tokens, func(t Token) bool { return t.Kind == TokenKeyword && t.Text == "TABLE" })
	return table >= 0 && slices.ContainsFunc(tokens[table:], func(t Token) bool { return t.Kind == TokenKeyword && t.Text == "SELECT" })
}
