package sqlparse

import (
	"slices"
	"strings"
	"unicode"

	"github.com/radix29/pgms/internal/sqltext"
)

// TableName is a name a script uses as an existing relation, its parts as the
// server reads them.
type TableName struct {
	Database, Schema, Name string // Database and Schema may be empty

	Start, End int // the whole dotted name, as rune offsets
}

// TableNames returns the names in the script buf that must be relations already
// there for it to run: the sources of its queries and the targets of its
// INSERT, UPDATE, DELETE and MERGE statements.
//
// It is for telling the user a name is unknown, so it leaves out whatever may
// name something else: a CTE, an alias, a function call, a rule's OLD and NEW,
// a routine's dollar-quoted body, a template placeholder, and whatever the
// script itself creates or renames. Bare names are left out of a script that
// changes the search_path or the role, all names of one that creates an
// extension or imports a foreign schema, and everything from a psql command
// on: \c may have moved to another database.
//
// Adapted from gossms's table_names.go at 98864292b1a7, its GO, USE and
// sp_rename replaced by these.
func TableNames(buf []rune) []TableName {
	s := tableNameScan{buf: buf, known: map[string]bool{}, local: map[string]bool{"old": true, "new": true}, schemas: map[string]bool{}}
	for _, seg := range scriptStatements(buf) {
		s.statement(seg)
	}
	if s.opaque {
		return nil
	}
	return slices.DeleteFunc(s.names, func(n TableName) bool {
		return s.known[n.Name] || s.schemas[n.Schema] || s.ownedSequence(n.Name) ||
			n.Schema == "" && (s.local[n.Name] || s.path)
	})
}

// copiesFromStdin reports whether tokens are a COPY ... FROM STDIN, which data
// follows. FROM STDOUT is the same to the server; a COPY (query)'s own FROM is
// inside its parentheses.
func copiesFromStdin(tokens []Token) bool {
	if len(tokens) == 0 || !identFold(tokens[0], "copy") {
		return false
	}
	depth := 0
	for i, t := range tokens[1:] {
		switch {
		case t.Kind == TokenParenOpen:
			depth++
		case t.Kind == TokenParenClose:
			depth--
		case depth == 0 && tokens[i].Kind == TokenKeyword && tokens[i].Text == "FROM" && (identFold(t, "stdin") || identFold(t, "stdout")):
			return true
		}
	}
	return false
}

// scriptStatements splits buf, up to its first psql command, into its
// statements' tokens: by psql's ';', by the keywords that begin another
// statement (DMLStatementStarts), and before the query of a CREATE ... AS, a
// PREPARE or a DECLARE ... FOR.
func scriptStatements(buf []rune) [][]Token {
	var out [][]Token
	add := func(start, end int) (more bool) {
		tokens := Tokenize(buf, start, end).Tokens
		starts := DMLStatementStarts(tokens)
		from, depth := 0, 0
		for i, t := range tokens {
			switch t.Kind {
			case TokenParenOpen:
				depth++
			case TokenParenClose:
				depth--
			}
			cut := len(starts) > 0 && t.Start == starts[0]
			if cut {
				starts, depth = starts[1:], 0
			}
			if i > from && (cut || depth == 0 && opensBody(tokens[from], tokens[i-1], t)) {
				out = append(out, tokens[from:i])
				from = i
			}
		}
		if from < len(tokens) {
			out = append(out, tokens[from:])
		}
		return !copiesFromStdin(tokens)
	}
	var sp sqltext.Splitter
	var st sqltext.State
	start := 0
	for i := 0; i < len(buf); {
		fresh := st.Mode == sqltext.ModeNormal
		var t sqltext.Token
		t, st = sqltext.Next(buf, i, len(buf), st)
		if t.Kind == sqltext.KindEnd {
			break
		}
		i = t.End
		if !fresh {
			continue
		}
		if t.Kind == sqltext.KindPunct && buf[t.Start] == '\\' {
			// No operator has a '\': "SELECT 1 \gx" is a psql command too.
			add(start, t.Start)
			return out
		}
		if sp.Feed(buf, t) {
			if !add(start, t.Start) {
				return out
			}
			start = t.End
		}
	}
	add(start, len(buf))
	return out
}

// opensBody reports whether t, after prev in the statement lead begins, is the
// first word of the query it creates, prepares or declares a cursor for.
func opensBody(lead, prev, t Token) bool {
	if leadsQuery(lead) || !leadsQuery(t) || prev.Kind != TokenKeyword {
		return false
	}
	return prev.Text == "AS" || prev.Text == "FOR" && identFold(lead, "declare")
}

// leadsQuery reports whether a statement beginning with t is a query or
// changes rows.
func leadsQuery(t Token) bool {
	if t.Kind != TokenKeyword {
		return false
	}
	switch t.Text {
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		return true
	}
	return queryStarters[t.Text]
}

type tableNameScan struct {
	buf   []rune
	names []TableName

	known   map[string]bool // names the script creates, whatever qualifies them
	tables  []string        // the tables among them
	schemas map[string]bool // schemas it creates or renames
	local   map[string]bool // CTE names and aliases, which only a bare name can mean
	path    bool            // it changes what a bare name resolves through
	opaque  bool            // it creates objects it does not name
}

func (s *tableNameScan) statement(toks []Token) {
	first := toks[0]
	s.resolution(toks)
	switch ddlWord(first) {
	case "create":
		s.created(toks)
	case "alter":
		s.altered(toks)
	case "import":
		s.opaque = true
	}
	for i, t := range toks {
		if t.Kind == TokenKeyword && t.Text == "INTO" {
			s.selectInto(toks, i)
		}
	}
	q := (&queryParser{toks: toks, upTo: -1}).parseChain(false)
	if q == nil {
		return
	}
	if leadsQuery(first) {
		s.query(q)
		return
	}
	// COPY (SELECT ...), CREATE POLICY ... USING (EXISTS (SELECT ...)): only the
	// queries in parentheses are known to be ones. REVOKE ... FROM names no table.
	s.subqueries(q)
}

// resolution notes a statement that changes the search_path, or the role "$user"
// stands for.
func (s *tableNameScan) resolution(toks []Token) {
	switch ddlWord(toks[0]) {
	case "set", "reset", "discard":
		s.path = s.path || slices.ContainsFunc(toks[1:], func(t Token) bool {
			switch ddlWord(t) {
			case "search_path", "schema", "role", "authorization", "all":
				return true
			}
			return false
		})
		return
	}
	s.path = s.path || slices.ContainsFunc(toks, func(t Token) bool { // set_config('search_path', ...)
		return t.Kind == TokenLiteral && t.End-t.Start < 32 && strings.EqualFold(string(s.buf[t.Start:t.End]), "'search_path'")
	})
}

// created notes the object a CREATE makes.
func (s *tableNameScan) created(toks []Token) {
	r := &ddlReader{toks: toks, i: 1}
	r.skipAny("or", "replace", "global", "local", "temp", "temporary", "unlogged", "foreign", "recursive", "materialized")
	kind := lastWord(r.rest()[:min(1, len(r.rest()))])
	switch kind {
	case "table", "view", "sequence", "schema":
	case "extension":
		s.opaque = true
		return
	default:
		return
	}
	r.i++
	r.skip("if", "not", "exists")
	r.skip("authorization") // CREATE SCHEMA AUTHORIZATION r makes schema r
	name, ok := nameAt(toks, r.i)
	switch {
	case !ok:
	case kind == "schema":
		s.schemas[name] = true
	default:
		s.known[name] = true
		if kind == "table" {
			s.tables = append(s.tables, name)
		}
	}
}

// altered notes the names an ALTER leaves: RENAME TO's, and in SET SCHEMA the
// object's own under another schema.
func (s *tableNameScan) altered(toks []Token) {
	for i := range toks {
		if startsWith(toks[i:], "rename", "to") {
			if name, ok := nameAt(toks, i+2); ok {
				if ddlWord(toks[min(1, i)]) == "schema" {
					s.schemas[name] = true
				} else {
					s.known[name] = true
				}
			}
		}
		if startsWith(toks[i:], "set", "schema") && i > 0 && toks[i-1].Kind == TokenIdent {
			s.known[toks[i-1].Text] = true
		}
	}
}

// selectInto notes the table a SELECT ... INTO at toks[i] creates.
func (s *tableNameScan) selectInto(toks []Token, i int) {
	if i > 0 && toks[i-1].Kind == TokenKeyword && (toks[i-1].Text == "INSERT" || toks[i-1].Text == "MERGE") {
		return
	}
	r := &ddlReader{toks: toks, i: i + 1}
	// "INTO temp FROM a" creates a table called temp.
	for !r.done() && r.i+1 < len(toks) && (toks[r.i+1].Kind == TokenIdent || toks[r.i+1].Kind == TokenKeyword && toks[r.i+1].Text == "TABLE") &&
		slices.Contains([]string{"global", "local", "temp", "temporary", "unlogged", "table"}, ddlWord(toks[r.i])) {
		r.i++
	}
	if name, ok := nameAt(toks, r.i); ok {
		s.known[name] = true
	}
}

// nameAt is the last part of the dotted name at toks[i].
func nameAt(toks []Token, i int) (string, bool) {
	if i >= len(toks) || toks[i].Kind != TokenIdent {
		return "", false
	}
	parts, _ := multipartName(toks, i)
	return parts[len(parts)-1], true
}

// ownedSequence reports whether name may be the sequence of a serial or
// identity column of a table the script creates: orders_id_seq.
func (s *tableNameScan) ownedSequence(name string) bool {
	return strings.HasSuffix(name, "_seq") &&
		slices.ContainsFunc(s.tables, func(t string) bool { return strings.HasPrefix(name, t+"_") })
}

// query collects q's own references and those of every query inside it.
func (s *tableNameScan) query(q *Query) {
	if q == nil {
		return
	}
	for _, c := range q.CTEs {
		s.local[c.Name] = true
		s.query(c.Body)
	}
	for _, r := range q.From {
		if r.Alias != "" {
			s.local[r.Alias] = true
		}
		switch {
		case r.Derived != nil:
			s.query(r.Derived)
		case !r.Call:
			s.add(r)
		}
	}
	s.subqueries(q)
}

func (s *tableNameScan) subqueries(q *Query) {
	for _, sub := range q.Subqueries {
		s.query(sub)
	}
}

// valueFunctions are the functions a FROM calls without parentheses.
var valueFunctions = map[string]bool{
	"current_catalog": true, "current_date": true, "current_role": true, "current_schema": true, "current_time": true,
	"current_timestamp": true, "current_user": true, "localtime": true, "localtimestamp": true, "session_user": true,
	"system_user": true, "user": true,
}

// maxNameBytes is the longest name the server keeps whole (NAMEDATALEN - 1).
const maxNameBytes = 63

// add records r unless its text shows it may not be a relation's name.
func (s *tableNameScan) add(r FromRef) {
	text := string(s.buf[r.Start:r.End])
	if r.Name == "" || r.Schema == "" && s.buf[r.Start] != '"' && valueFunctions[r.Name] {
		return
	}
	// A U&"" name is not decoded, a longer one is cut by the server.
	if strings.Contains(text, `&"`) || max(len(r.Schema), len(r.Name)) > maxNameBytes {
		return
	}
	// "public." is a name being typed; "t_{x}", "t%s" and "t:x" are for a
	// template or psql to fill in.
	if c := runeAfter(s.buf, r.End); c == '.' || r.End < len(s.buf) && strings.ContainsRune("{<%:$", s.buf[r.End]) {
		return
	}
	s.names = append(s.names, TableName{Database: r.Database, Schema: r.Schema, Name: r.Name, Start: r.Start, End: r.End})
}

// runeAfter is the nearest non-space rune at or after off; 0 for none.
func runeAfter(buf []rune, off int) rune {
	for ; off < len(buf); off++ {
		if !unicode.IsSpace(buf[off]) {
			return buf[off]
		}
	}
	return 0
}
