package sqlparse

import (
	"slices"

	"github.com/radix29/pgms/internal/sqltext"
)

// ---------------------------------------------------------------------------
// Query tree: CTEs, derived tables and subqueries
//
// The parser builds a shallow tree of queries so a CTE body, a derived table
// and the cursor's own innermost SELECT each have a shape of their own. It
// is a lexical approximation, not a PostgreSQL parser: anything unrecognised
// becomes an unnamed item or a skipped span, never a guess.
// ---------------------------------------------------------------------------

// Query is one query's completion-relevant shape: a SELECT, VALUES, or the
// INSERT, UPDATE, DELETE or MERGE a statement (or a data-modifying CTE) is.
type Query struct {
	CTEs []CTE // WITH-bound names this query and its children see
	// Select is the select list, in order; for INSERT, UPDATE, DELETE and
	// MERGE their RETURNING list, the columns such a query yields.
	Select []SelectItem
	// From is every relation the query reads by name at its own level:
	// FROM and JOIN items, the target of INSERT INTO, UPDATE, DELETE FROM and
	// MERGE INTO, and a MERGE's or DELETE's USING items.
	From []FromRef

	// Target is the index in From of an INSERT's, UPDATE's, DELETE's or
	// MERGE's target, or -1.
	Target int
	insert bool // an INSERT, whose Target is the relation inserted into
	// Merge is a MERGE, whose RETURNING * yields the source ahead of the target.
	Merge bool
	// StarUnread reports a FROM whose "*" is not its relations' columns in
	// order: a NATURAL join, a parenthesised one with an alias, a USING list
	// that could not be read.
	StarUnread bool

	// Where its names mean something else than From (position.go).
	insertColumns  []span      // an INSERT's "(a, b)" column list, or each of a MERGE's
	arms           []mergeArm  // a MERGE's WHEN clauses
	conflictUpdate span        // from an ON CONFLICT's SET or DO SELECT to RETURNING
	args           []argSpan   // argument lists of the functions in From
	joinUsing      []usingSpan // its joins' USING lists
	joinOn         []onClause  // its joins' ONs

	// itemStart and joins are parse state: the index in From of the first ref
	// of the comma-separated FROM item, and of the right side of each join in
	// it still waiting for its ON or USING, outermost first.
	itemStart int
	joins     []int

	// Subqueries holds parenthesised queries that bind no name into this one
	// (an EXISTS or IN predicate, a scalar subquery), the query an INSERT
	// inserts from, and the second and later branches of a
	// UNION/EXCEPT/INTERSECT chain, whose result names come from the first
	// branch. Kept so a cursor inside one finds its own scope.
	Subqueries []*Query

	// Values reports a VALUES list: its columns are column1, column2, …
	// (ValuesWidth of them) unless an alias list renames them.
	Values      bool
	ValuesWidth int

	Start int // rune offset of the query's first token
	End   int // rune offset just past its last token, or of its closing ')'

	// bounded records that End is a real end (a ')' or a set operator closed
	// the query) rather than "as far as the tokens went". A cursor past an
	// unbounded query's End is still inside it: the half-typed statement
	// completion exists for.
	bounded bool

	// branch marks the second or later branch of a set operation, hung off
	// the first's Subqueries, or an INSERT's source: not a correlated
	// subquery, it reads nothing of the query it hangs off.
	branch bool
	// chained is the first branch of the set operation this is a later one of.
	chained *Query

	// tokStart/tokEnd bound this query's own tokens in the stream ScopeAt
	// was handed, for the clause scan.
	tokStart, tokEnd int
}

// SelectItem is one entry of a select list.
type SelectItem struct {
	Star      bool // "*" (StarQual nil) or "q.*" / "s.t.*" (StarQual the parts)
	StarQual  []string
	Qualifier string // "a" in "a.col"
	// Name is the column's name as PostgreSQL names the result: the column
	// in "a.col", the function in "count(*)", what a cast casts; "" for an
	// expression it would call ?column?.
	Name  string
	Alias string // AS alias, or a trailing bare identifier
	// Guess reports an OutputName the server may not give the column.
	Guess bool

	// Start and End bound the item in the buffer, in runes, its alias included.
	Start, End int
}

// OutputName is the name the item's result column is known by: its alias,
// else Name.
func (it SelectItem) OutputName() string {
	if it.Alias != "" {
		return it.Alias
	}
	return it.Name
}

// CTE is one WITH binding.
type CTE struct {
	Name    string
	Columns []string // explicit "(a, b, c)" list; nil when absent
	Body    *Query

	// Added are the columns a recursive one's SEARCH and CYCLE clauses add
	// after the body's.
	Added []AddedColumn
}

// AddedColumn is a column of CTE.Added; Type is "" where the clause's own
// values give it.
type AddedColumn struct{ Name, Type string }

// FromRef is one relation reference.
type FromRef struct {
	// Schema and Name name a relation or a function. Database is a three-part
	// name's first part: PostgreSQL accepts only the current one, so nothing
	// resolves through it.
	Database, Schema, Name, Alias string

	// Start and End bound the whole dotted name in the buffer, in runes; both 0
	// for a Derived ref and ROWS FROM.
	Start, End int

	// ColumnAliases is the "AS a(x, y)" list renaming the first columns.
	ColumnAliases []string

	// Derived is the query behind "( ... ) [AS] alias", with Schema and Name
	// empty.
	Derived *Query
	// Lateral marks a Derived under LATERAL: it reads the items before it.
	Lateral bool

	// Call is set when the name is followed by an argument list: a function
	// in FROM, whose columns are its result's.
	Call bool
	// Ordinality is a function's WITH ORDINALITY, one more column.
	Ordinality bool

	// IsTarget marks the relation a statement writes: a table, whatever CTE
	// has its name.
	IsTarget bool
}

// RefName is what the reference is called inside the query: its alias, else
// its relation's name.
func (r FromRef) RefName() string {
	if r.Alias != "" {
		return r.Alias
	}
	return r.Name
}

// Scope is what is in scope at one cursor offset.
type Scope struct {
	Query  *Query  // innermost query containing the offset; nil if none parsed
	CTEs   []CTE   // visible CTE definitions, innermost first
	Clause Clause  // clause state within Query
	Outer  []Scope // visible correlation scopes, nearest first

	// Refs is the relations of Query readable at the offset: its From, less
	// what is out of scope there, plus an ON CONFLICT's "excluded".
	Refs []FromRef

	// InsertColumns reports the cursor in an INSERT's column list.
	InsertColumns bool
	// TargetColumns reports the cursor where only the target's columns
	// belong: an INSERT's column list, the left of a SET's '='.
	TargetColumns bool
	// Using is set inside a join's USING list, which takes only the columns
	// both sides have.
	Using *JoinSides
	// On is set where a join's condition starts: right after its ON, or in
	// parentheses opened there.
	On *JoinSides
	// Output is set where an ORDER BY's, GROUP BY's or DISTINCT ON's item starts,
	// which may be a name of the select list's.
	Output *OutputNames
}

// ScopeAt parses one statement's tokens into a Query tree and returns what is
// in scope at upTo. tokens must span the whole statement: a CTE or FROM
// typed below the cursor still defines the names the cursor completes
// against.
func ScopeAt(tokens []Token, upTo int) Scope {
	tokens = createdQuery(tokens, upTo)
	p := &queryParser{toks: tokens, upTo: upTo}
	root := p.parseChain(false)
	if root == nil {
		return Scope{}
	}
	f := scopeFinder{upTo: upTo}
	f.visit(root, nil, nil, 0)
	if f.best == nil {
		return Scope{}
	}
	q := f.best
	before := tokensBefore(tokens, q, upTo)
	s := Scope{Query: q, CTEs: f.ctes, Clause: CurrentClause(before), Outer: f.outer, Refs: q.refsAt(upTo), Using: q.joinAt(upTo),
		On: q.onAt(before), Output: q.outputAt(before)}
	if s.Output != nil && len(s.Refs) == 0 {
		s.Refs = s.Output.Query.From // "(SELECT ... FROM t) ORDER BY |"
	}
	s.InsertColumns = slices.ContainsFunc(q.insertColumns, func(c span) bool { return c.contains(upTo) })
	s.TargetColumns = s.InsertColumns || q.Target >= 0 && assignsTo(before)
	if s.TargetColumns || s.Using != nil || q.inArgs(upTo) || InRow(before) || inWindow(before) {
		s.Clause = ClauseColumn
	}
	if IsCall(before) && openParen(before) >= 0 {
		s.Clause = ClauseColumn // a CALL's arguments
	}
	return s
}

// createdQuery is the query a CREATE TABLE or VIEW ... AS, a PREPARE or a
// DECLARE ... FOR holds, when upTo is in it: what the statement creates is
// nothing the query reads. Else it is tokens.
func createdQuery(tokens []Token, upTo int) []Token {
	depth := 0
	for i, t := range tokens {
		switch {
		case t.Start >= upTo:
			return tokens
		case t.Kind == TokenParenOpen:
			depth++
		case t.Kind == TokenParenClose:
			depth--
		case i > 0 && depth == 0 && opensBody(tokens[0], tokens[i-1], t):
			return tokens[i:]
		}
	}
	return tokens
}

type scopeFinder struct {
	upTo  int
	best  *Query
	depth int
	ctes  []CTE
	outer []Scope
}

func (f *scopeFinder) visit(q *Query, enclosing []CTE, outer []Scope, depth int) {
	visible := enclosing
	if len(q.CTEs) > 0 {
		visible = append(append([]CTE{}, q.CTEs...), enclosing...)
	}
	if q.contains(f.upTo) && (f.best == nil || depth >= f.depth) {
		f.best, f.depth, f.ctes, f.outer = q, depth, visible, outer
	}
	for i := range q.CTEs {
		if q.CTEs[i].Body != nil {
			f.visit(q.CTEs[i].Body, visible, outer, depth+1)
		}
	}
	for i, r := range q.From {
		if r.Derived == nil {
			continue
		}
		correlated := outer
		if r.Lateral {
			correlated = append([]Scope{{Query: q, CTEs: visible, Refs: q.refsBefore(i)}}, outer...)
		}
		f.visit(r.Derived, visible, correlated, depth+1)
	}
	for _, s := range q.Subqueries {
		correlated := outer
		// Set-operation branches and an INSERT's source read nothing of q.
		if !s.branch {
			correlated = append([]Scope{{Query: q, CTEs: visible, Refs: q.refsAt(s.Start)}}, outer...)
		}
		f.visit(s, visible, correlated, depth+1)
	}
}

// StarAdds reports whether a "*" of q's yields the Added columns of the CTE
// called name: only where q itself has the WITH, not in a query inside it, the
// CTE's own body included, nor in a set operation, whose branches are queries
// inside it to the server.
func (q *Query) StarAdds(name string) bool {
	return !q.insert && !slices.ContainsFunc(q.Subqueries, func(s *Query) bool { return s.branch }) &&
		slices.ContainsFunc(q.CTEs, func(c CTE) bool { return c.Name == name })
}

func (q *Query) contains(off int) bool {
	if off < q.Start {
		return false
	}
	return !q.bounded || off <= q.End
}

// InSubquery reports whether off is in a parenthesised query of q's.
func (q *Query) InSubquery(off int) bool {
	return slices.ContainsFunc(q.Subqueries, func(s *Query) bool { return !s.branch && s.contains(off) })
}

// tokensBefore is q's own tokens up to the cursor, less the word being typed.
func tokensBefore(tokens []Token, q *Query, upTo int) []Token {
	lo, hi := q.tokStart, q.tokEnd
	// The word being typed is no clause word yet: "FROM or|" is on its way
	// to orders, not an OR.
	for hi > lo && (tokens[hi-1].Start >= upTo ||
		tokens[hi-1].End >= upTo && (tokens[hi-1].Kind == TokenIdent || tokens[hi-1].Kind == TokenKeyword)) {
		hi--
	}
	return tokens[lo:hi]
}

// ---------------------------------------------------------------------------
// The parser
// ---------------------------------------------------------------------------

type queryParser struct {
	toks []Token
	i    int
	upTo int // the cursor
}

func (p *queryParser) cur() (Token, bool) {
	if p.i < len(p.toks) {
		return p.toks[p.i], true
	}
	return Token{}, false
}

func (p *queryParser) at(k TokenKind) bool {
	t, ok := p.cur()
	return ok && t.Kind == k
}

func (p *queryParser) atKeyword(text string) bool {
	t, ok := p.cur()
	return ok && t.Kind == TokenKeyword && t.Text == text
}

func (p *queryParser) atIdent(word string) bool {
	t, ok := p.cur()
	return ok && identFold(t, word)
}

// setOperators end a query branch: what follows is a sibling query.
var setOperators = map[string]bool{"UNION": true, "EXCEPT": true, "INTERSECT": true}

// queryStarters open a query inside parentheses.
var queryStarters = map[string]bool{"SELECT": true, "WITH": true, "VALUES": true, "TABLE": true}

// parseChain parses one query and the UNION/EXCEPT/INTERSECT branches chained
// onto it, returning the first with the rest hung off its Subqueries. source
// is an INSERT's own query, which the INSERT's ON CONFLICT and RETURNING end.
func (p *queryParser) parseChain(source bool) *Query {
	head := p.parseBranch(source)
	if head == nil {
		return nil
	}
	for p.i < len(p.toks) {
		t := p.toks[p.i]
		if t.Kind != TokenKeyword || !setOperators[t.Text] {
			break
		}
		p.i++
		if p.atKeyword("ALL") || p.atKeyword("DISTINCT") {
			p.i++
		}
		if next := p.parseBranch(source); next != nil {
			next.branch, next.chained = true, head
			head.Subqueries = append(head.Subqueries, next)
			head.End, head.bounded = next.End, next.bounded
		}
	}
	return head
}

// parseBranch parses one query up to its closing ')', a set operator, or the
// end of the tokens, leaving that terminator unconsumed.
func (p *queryParser) parseBranch(source bool) *Query {
	if p.i >= len(p.toks) {
		return nil
	}
	q := &Query{tokStart: p.i, Start: p.toks[p.i].Start, Target: -1}
	if p.atKeyword("WITH") {
		p.parseCTEs(q)
	}
	usingRefs := false // in a MERGE or DELETE, the first USING names relations
	sourced := false   // an INSERT's source query was parsed
	// inJoin is set from a join's ON or USING to the end of the FROM clause: a
	// comma there, outside an array's or subscript's brackets, starts the next
	// FROM item.
	inJoin, brackets := false, 0
	for p.i < len(p.toks) {
		t := p.toks[p.i]
		if t.Kind == TokenParenClose || (t.Kind == TokenKeyword && setOperators[t.Text]) {
			break
		}
		if source && (p.atOnConflict() || t.Kind == TokenKeyword && t.Text == "RETURNING") {
			break
		}
		if q.insert && !sourced && p.atSource() {
			sourced = true
			if src := p.parseChain(true); src != nil {
				src.branch = true
				q.Subqueries = append(q.Subqueries, src)
			}
			continue
		}
		if t.Kind != TokenKeyword {
			switch {
			case t.Kind == TokenParenOpen:
				p.parseParenGroup(q)
				continue
			case t.Kind == TokenComma && inJoin && brackets == 0:
				p.i++
				p.parseFromRefs(q)
				inJoin = false
				continue
			case t.Kind == TokenOther && t.Text == "[":
				brackets++
			case t.Kind == TokenOther && t.Text == "]":
				brackets = max(brackets-1, 0)
			}
			p.i++
			continue
		}
		if fromEnders[t.Text] {
			inJoin = false
		}
		switch t.Text {
		case "SELECT":
			p.i++
			if q.insert && afterDo(p.toks, p.i-1) {
				q.conflictUpdate = span{t.Start, openEnd}
				continue
			}
			q.Select = p.parseSelectList(q, false)
		case "RETURNING":
			p.i++
			if q.conflictUpdate.end == openEnd {
				q.conflictUpdate.end = t.Start
			}
			q.endArm(t.Start)
			q.Select = p.parseSelectList(q, true)
		case "VALUES":
			p.i++
			if q.Target < 0 && q.Select == nil {
				q.Values = true
				q.ValuesWidth = p.valuesWidth()
			}
		case "FROM":
			p.i++
			if IsDistinctFrom(p.toks, p.i-1) {
				continue
			}
			if p.i >= 2 && p.toks[p.i-2].Kind == TokenKeyword && p.toks[p.i-2].Text == "DELETE" {
				p.parseTarget(q, true)
				usingRefs = true
				continue
			}
			p.parseFromRefs(q)
		case "JOIN":
			p.parseJoin(q)
		case "ON":
			p.i++
			inJoin = p.parseJoinOn(q) || inJoin
			brackets = 0
		case "USING":
			p.i++
			if usingRefs {
				usingRefs = false
				p.parseFromRefs(q)
			} else {
				inJoin = p.parseJoinUsing(q) || inJoin
				brackets = 0
			}
		case "UPDATE":
			p.i++
			if !lockingOrAction(p.toks, p.i-1) {
				p.parseTarget(q, true)
			}
		case "INTO":
			p.i++
			switch {
			case p.i >= 2 && p.toks[p.i-2].Kind == TokenKeyword && p.toks[p.i-2].Text == "INSERT":
				p.parseTarget(q, false)
				q.insert = q.Target >= 0
				if p.at(TokenParenOpen) && !p.atSource() {
					q.insertColumns = append(q.insertColumns, p.skipParenGroup())
				}
			case p.i >= 2 && p.toks[p.i-2].Kind == TokenKeyword && p.toks[p.i-2].Text == "MERGE":
				p.parseTarget(q, true)
				usingRefs, q.Merge = true, true
			default:
				// SELECT ... INTO [TEMP] TABLE t creates t, and reads nothing
				// of it.
				for p.atIdent("temp") || p.atIdent("temporary") || p.atIdent("local") || p.atIdent("global") || p.atIdent("unlogged") {
					p.i++
				}
				if p.atKeyword("TABLE") {
					p.i++
				}
			}
		case "TABLE":
			// "TABLE t" as a query of its own; CREATE TABLE and TRUNCATE TABLE
			// name a relation too.
			p.i++
			calls := len(q.args)
			p.parseFromRefs(q)
			q.args = q.args[:calls] // "CREATE TABLE t (" calls nothing
		case "WHEN":
			if arm, ok := mergeArmAt(p.toks, p.i); ok && q.Merge {
				q.endArm(t.Start)
				q.arms = append(q.arms, arm)
			}
			p.i++
		case "INSERT":
			p.i++
			if q.Merge && p.at(TokenParenOpen) {
				q.insertColumns = append(q.insertColumns, p.skipParenGroup())
			}
		case "SET":
			p.i++
			// INSERT ... ON CONFLICT ... DO UPDATE SET (as DO SELECT) reads the row proposed
			// for insertion as "excluded".
			if q.insert {
				q.conflictUpdate = span{t.Start, openEnd}
			}
		default:
			p.i++
		}
	}
	if p.i == q.tokStart {
		return nil // nothing here: an empty "()" or a stray terminator
	}
	q.tokEnd = p.i
	if t, ok := p.cur(); ok {
		q.End, q.bounded = t.Start, true
	} else {
		q.End = p.toks[p.i-1].End
	}
	return q
}

// fromEnders are the clause words that end a FROM clause.
var fromEnders = map[string]bool{
	"WHERE": true, "GROUP": true, "HAVING": true, "WINDOW": true, "ORDER": true, "LIMIT": true, "OFFSET": true,
	"FETCH": true, "FOR": true, "SET": true, "RETURNING": true, "SELECT": true,
}

// parseTarget parses an INSERT's, UPDATE's, DELETE's or MERGE's target:
// "[ONLY] [schema.]name [*] [[AS] alias]". An INSERT's alias needs AS
// (bareAlias false): "INSERT INTO t OVERRIDING ..." aliases nothing.
func (p *queryParser) parseTarget(q *Query, bareAlias bool) {
	if p.atKeyword("ONLY") {
		p.i++
	}
	t, ok := p.cur()
	if !ok || t.Kind != TokenIdent {
		return
	}
	parts, next := multipartName(p.toks, p.i)
	ref := refFromParts(parts)
	ref.Start, ref.End = t.Start, p.toks[next-1].End
	p.i = next
	if p.at(TokenStar) {
		p.i++
	}
	if bareAlias || p.atKeyword("AS") {
		ref.Alias = p.parseAlias()
	}
	ref.IsTarget = true
	q.Target = len(q.From)
	q.From = append(q.From, ref)
}

// parseCTEs parses "WITH [RECURSIVE] name [(cols)] AS [[NOT] MATERIALIZED]
// ( query ) {, ...}". Bindings that parsed are kept when a later one does
// not: the tail of a half-typed clause stops matching until the next
// binding's name arrives.
func (p *queryParser) parseCTEs(q *Query) {
	p.i++ // WITH
	if p.atIdent("recursive") {
		p.i++
	}
	resume := p.i
	var ctes []CTE
	for {
		t, ok := p.cur()
		if !ok || t.Kind != TokenIdent {
			break
		}
		cte := CTE{Name: t.Text}
		p.i++
		if p.at(TokenParenOpen) {
			cols, ok := p.parseColumnNameList()
			if !ok {
				break
			}
			cte.Columns = cols
		}
		if !p.atKeyword("AS") {
			break
		}
		p.i++
		if p.atKeyword("NOT") {
			p.i++
		}
		if p.atIdent("materialized") {
			p.i++
		}
		if !p.at(TokenParenOpen) {
			break
		}
		p.i++
		cte.Body = p.parseChain(false)
		if p.at(TokenParenClose) {
			p.i++
		}
		cte.Added = p.parseCTEClauses()
		ctes = append(ctes, cte)
		resume = p.i
		if p.at(TokenComma) {
			p.i++
			continue
		}
		q.CTEs = ctes
		return
	}
	q.CTEs = ctes
	p.i = resume
}

// parseCTEClauses consumes a recursive CTE's SEARCH and CYCLE clauses, which
// follow its body: "SEARCH DEPTH FIRST BY a SET ord", "CYCLE a SET
// is_cycle [TO x DEFAULT y] USING path", and returns the columns they add.
func (p *queryParser) parseCTEClauses() []AddedColumn {
	var added []AddedColumn
	// add takes the name after the SET or USING at p.i.
	add := func(typ string) {
		p.i++
		if t, ok := p.cur(); ok && t.Kind == TokenIdent {
			added = append(added, AddedColumn{t.Text, typ})
		}
		p.i = min(p.i+1, len(p.toks))
	}
	for p.atIdent("search") || p.atIdent("cycle") {
		order := "record[]"
		if p.i+1 < len(p.toks) && identFold(p.toks[p.i+1], "breadth") {
			order = "record"
		}
		for p.i < len(p.toks) {
			t := p.toks[p.i]
			if t.Kind == TokenComma && p.i+1 < len(p.toks) && p.toks[p.i+1].Kind == TokenIdent &&
				p.i+2 < len(p.toks) && (p.toks[p.i+2].Kind == TokenKeyword && p.toks[p.i+2].Text == "AS" || p.toks[p.i+2].Kind == TokenParenOpen) {
				return added // the next binding
			}
			if t.Kind == TokenKeyword && (t.Text == "SELECT" || t.Text == "INSERT" || t.Text == "UPDATE" || t.Text == "DELETE" || t.Text == "MERGE") {
				return added
			}
			if t.Kind == TokenKeyword && t.Text == "USING" {
				add("record[]") // the path
				break
			}
			if t.Kind == TokenKeyword && t.Text == "SET" {
				if p.atSearchSet() {
					add(order)
					break
				}
				mark := "boolean"
				if p.i+2 < len(p.toks) && p.toks[p.i+2].Kind == TokenKeyword && p.toks[p.i+2].Text == "TO" {
					mark = "" // TO x DEFAULT y: x's type
				}
				add(mark)
				continue
			}
			p.i++
		}
	}
	return added
}

func (p *queryParser) atSearchSet() bool {
	for j := p.i - 1; j >= 0; j-- {
		if identFold(p.toks[j], "search") {
			return true
		}
		if identFold(p.toks[j], "cycle") {
			return false
		}
	}
	return false
}

// parseColumnNameList parses "( a, b, c )" at p.i, reporting false — and
// consuming nothing — for a group holding anything else.
func (p *queryParser) parseColumnNameList() ([]string, bool) {
	start := p.i
	p.i++
	var names []string
	for {
		t, ok := p.cur()
		switch {
		case !ok:
			p.i = start
			return nil, false
		case t.Kind == TokenParenClose:
			p.i++
			return names, len(names) > 0
		case t.Kind == TokenIdent:
			names = append(names, t.Text)
			p.i++
		case t.Kind == TokenComma:
			p.i++
		default:
			p.i = start
			return nil, false
		}
	}
}

// parseAliasColumns parses an alias's column list, "(a, b)" or a function's
// column definition list "(a int, b text[])": the first identifier of each
// comma-separated element.
func (p *queryParser) parseAliasColumns() []string {
	start := p.i
	p.i++
	var names []string
	first := true
	depth := 1
	for p.i < len(p.toks) && depth > 0 {
		t := p.toks[p.i]
		switch t.Kind {
		case TokenParenOpen:
			depth++
		case TokenParenClose:
			depth--
		case TokenComma:
			if depth == 1 {
				first = true
			}
		case TokenIdent:
			if first && depth == 1 {
				names = append(names, t.Text)
			}
			first = false
		default:
			first = false
		}
		p.i++
	}
	if len(names) == 0 {
		p.i = start
		p.skipParenGroup()
	}
	return names
}

// valuesWidth counts the elements of the first row of a VALUES list at p.i,
// leaving p.i untouched.
func (p *queryParser) valuesWidth() int {
	if !p.at(TokenParenOpen) {
		return 0
	}
	n, depth := 1, 0
	for j := p.i; j < len(p.toks); j++ {
		switch p.toks[j].Kind {
		case TokenParenOpen:
			depth++
		case TokenParenClose:
			depth--
			if depth == 0 {
				return n
			}
		case TokenComma:
			if depth == 1 {
				n++
			}
		}
	}
	return n
}

// selectListEnders stop a select list.
var selectListEnders = map[string]bool{
	"FROM": true, "INTO": true, "WHERE": true, "GROUP": true, "ORDER": true, "HAVING": true,
	"WINDOW": true, "LIMIT": true, "OFFSET": true, "FETCH": true, "FOR": true, "RETURNING": true,
}

// endsSelectList reports whether tokens[i] is a word that ends the select list
// before it, not one inside an item: IS DISTINCT FROM, WITHIN GROUP,
// COLLATION FOR (...), a label after AS.
func endsSelectList(tokens []Token, i int) bool {
	t := tokens[i]
	if t.Kind != TokenKeyword || !selectListEnders[t.Text] && !setOperators[t.Text] {
		return false
	}
	if i == 0 {
		return true
	}
	prev := tokens[i-1]
	switch {
	case prev.Kind == TokenKeyword && prev.Text == "AS":
		// "a AS FROM t" is an alias not typed yet: after a label the item ends.
		return i+1 == len(tokens) || !endsItem(tokens[i+1:])
	case t.Text == "FROM":
		return !IsDistinctFrom(tokens, i)
	case t.Text == "GROUP":
		return !identFold(prev, "within")
	case t.Text == "FOR":
		return !identFold(prev, "collation") || i+1 == len(tokens) || tokens[i+1].Kind != TokenParenOpen
	}
	return true
}

// parseSelectList parses from just past SELECT (or RETURNING) to the list's
// end, leaving p.i on the terminator.
func (p *queryParser) parseSelectList(q *Query, returning bool) []SelectItem {
	if !returning {
		p.skipSelectModifiers()
	}
	var items []SelectItem
	var item []Token
	brackets := 0 // an array's or subscript's, whose commas separate no items
	flush := func() {
		if it, ok := classifySelectItem(item); ok {
			it.Start, it.End = item[0].Start, item[len(item)-1].End
			items = append(items, it)
		}
		item, brackets = item[:0], 0
	}
	for p.i < len(p.toks) {
		t := p.toks[p.i]
		switch {
		case t.Kind == TokenParenClose:
			flush()
			return items
		case !returning && endsSelectList(p.toks, p.i):
			flush()
			return items
		case returning && t.Kind == TokenKeyword && setOperators[t.Text] || p.atOnConflict():
			flush()
			return items
		case t.Kind == TokenComma && brackets == 0:
			flush()
			p.i++
		case t.Kind == TokenParenOpen:
			// The group's contents are a subquery's or an expression's, not this
			// item's shape; the brackets alone keep "count(*) c" an aliased call.
			p.parseParenGroup(q)
			item = append(item, t)
			if p.i > 0 && p.toks[p.i-1].Kind == TokenParenClose {
				item = append(item, p.toks[p.i-1])
			}
		default:
			switch {
			case t.Kind == TokenOther && t.Text == "[":
				brackets++
			case t.Kind == TokenOther && t.Text == "]":
				brackets = max(brackets-1, 0)
			}
			item = append(item, t)
			p.i++
		}
	}
	flush()
	return items
}

// skipSelectModifiers consumes ALL, DISTINCT and DISTINCT ON (...).
func (p *queryParser) skipSelectModifiers() {
	switch {
	case p.atKeyword("ALL"):
		p.i++
	case p.atKeyword("DISTINCT"):
		p.i++
		if p.atKeyword("ON") && p.i+1 < len(p.toks) && p.toks[p.i+1].Kind == TokenParenOpen {
			p.i++
			p.skipParenGroup()
		}
	}
}

// classifySelectItem reads one select-list item's tokens.
func classifySelectItem(item []Token) (SelectItem, bool) {
	if len(item) == 0 {
		return SelectItem{}, false
	}
	var it SelectItem
	if n := len(item); n >= 2 {
		last, prev := item[n-1], item[n-2]
		switch {
		case prev.Kind == TokenKeyword && prev.Text == "AS" && (last.Kind == TokenIdent || last.Kind == TokenKeyword):
			it.Alias = aliasText(last)
			item = item[:n-2]
		case last.Kind == TokenIdent && (prev.Kind == TokenIdent || prev.Kind == TokenParenClose || prev.Kind == TokenLiteral ||
			prev.Kind == TokenKeyword && (prev.Text == "END" || prev.Text == "NULL" || prev.Text == "TRUE" || prev.Text == "FALSE")):
			// A bare alias: "a b", "f(x) b", "1 b". A cast's type ("x::int")
			// follows "::", never one of these; a multi-word type ("x::double
			// precision") is the exception the alias then wrongly names.
			if !castTypeTail(item) {
				it.Alias, it.Guess = last.Text, guessesName(item, true)
				item = item[:n-1]
			}
		}
	}
	if it.Alias == "" {
		it.Guess = guessesName(item, false)
	}
	// What a cast casts names the column: "id::text" is id.
	for i, t := range item {
		if t.Kind == TokenCast && i > 0 {
			item = item[:i]
			break
		}
	}
	switch {
	case len(item) == 1 && item[0].Kind == TokenStar:
		it.Star = true
	case len(item) >= 3 && item[len(item)-1].Kind == TokenStar && item[len(item)-2].Kind == TokenDot:
		if parts, ok := dottedIdents(item[:len(item)-1]); ok {
			it.Star, it.StarQual = true, parts
		}
	case len(item) == 1 && item[0].Kind == TokenIdent:
		it.Name = item[0].Text
	case len(item) >= 3 && item[len(item)-1].Kind == TokenIdent && item[len(item)-2].Kind == TokenDot:
		if parts, ok := dottedIdents(item[:len(item)-1]); ok {
			it.Qualifier, it.Name = parts[len(parts)-1], item[len(item)-1].Text
		}
	case len(item) >= 3 && item[0].Kind == TokenIdent && item[1].Kind == TokenParenOpen && item[len(item)-1].Kind == TokenParenClose:
		it.Name = item[0].Text // count(*) is "count"
	case len(item) >= 1 && item[0].Kind == TokenKeyword && item[0].Text == "CASE":
		it.Name = "case"
	case len(item) >= 1 && item[0].Kind == TokenKeyword && item[0].Text == "CAST" ||
		len(item) >= 1 && item[0].Kind == TokenKeyword && item[0].Text == "ARRAY":
		it.Name = sqltext.LowerASCII(item[0].Text)
	}
	if !it.Star && it.OutputName() == "" && len(item) == 0 {
		return SelectItem{}, false
	}
	return it, true
}

// castTypeTail reports an item ending "x::type name", where the last word is
// a second word of the type, not an alias (double precision, character
// varying, time zone). Only the common ones are known.
func castTypeTail(item []Token) bool {
	n := len(item)
	if n < 3 || item[n-3].Kind != TokenCast {
		return false
	}
	switch item[n-2].Text {
	case "double", "character", "bit", "national":
		return true
	}
	return false
}

// dottedIdents reads "a.b." (identifiers each followed by a dot) into
// [a b]. ok is false for anything else.
func dottedIdents(toks []Token) ([]string, bool) {
	if len(toks)%2 != 0 {
		return nil, false
	}
	var parts []string
	for i := 0; i < len(toks); i += 2 {
		if toks[i].Kind != TokenIdent || toks[i+1].Kind != TokenDot {
			return nil, false
		}
		parts = append(parts, toks[i].Text)
	}
	return parts, true
}

// parseFromRefs parses the comma-separated reference list introduced by one
// FROM/JOIN/USING keyword. A JOIN later in the same clause comes back
// through the branch loop.
func (p *queryParser) parseFromRefs(q *Query) {
	q.itemStart, q.joins = len(q.From), nil
	p.parseJoined(q, false)
}

// parseJoin parses what the JOIN at p.i joins.
func (p *queryParser) parseJoin(q *Query) {
	conditional, natural := takesCondition(p.toks, p.i)
	q.StarUnread = q.StarUnread || natural
	p.i++
	p.parseJoined(q, conditional)
}

// parseJoined is parseFromRefs just past a JOIN, which waits for an ON or USING
// when conditional: the first reference joins the FROM item before it, one
// after a comma starts another.
func (p *queryParser) parseJoined(q *Query, conditional bool) {
	start := len(q.From)
	for p.parseRef(q) {
		if conditional && len(q.From) > start {
			q.joins = append(q.joins, start)
		}
		if !p.at(TokenComma) {
			return
		}
		p.i++
		start, conditional = len(q.From), false
		q.itemStart, q.joins = start, nil
	}
}

// takesCondition reports whether the JOIN at toks[i] has an ON or USING: a
// CROSS or natural one has none.
func takesCondition(toks []Token, i int) (conditional, natural bool) {
	for i--; i >= 0 && toks[i].Kind == TokenKeyword; i-- {
		switch toks[i].Text {
		case "CROSS", "NATURAL":
			return false, toks[i].Text == "NATURAL"
		case "INNER", "LEFT", "RIGHT", "FULL", "OUTER":
		default:
			return true, false
		}
	}
	return true, false
}

// closeJoin ends the innermost join still waiting for its condition and
// returns its sides: in "a JOIN b JOIN c ON … ON …" the first ON is c's, with
// b alone on its left. ok is false when none waits.
func (q *Query) closeJoin() (sides JoinSides, ok bool) {
	n := len(q.joins)
	if n == 0 {
		return sides, false
	}
	left, right := q.itemStart, q.joins[n-1]
	if n > 1 {
		left = q.joins[n-2]
	}
	q.joins = q.joins[:n-1]
	return JoinSides{Left: q.From[left:right:right], Right: q.From[right:len(q.From):len(q.From)]}, true
}

// parseJoinUsing parses a join's "(a, b)" just past its USING. false is a USING
// of something else.
func (p *queryParser) parseJoinUsing(q *Query) bool {
	if !p.at(TokenParenOpen) {
		return false
	}
	sides, ok := q.closeJoin()
	if ok {
		at := p.i
		names, read := p.parseColumnNameList()
		q.StarUnread = q.StarUnread || !read
		p.i = at
		end := len(q.From)
		right := end - len(sides.Right)
		q.joinUsing = append(q.joinUsing, usingSpan{p.skipParenGroup(), sides, MergedJoin{names, right - len(sides.Left), right, end}})
	}
	return ok
}

// parseJoinOn records a join's ON, just past it. false is an ON of something
// else.
func (p *queryParser) parseJoinOn(q *Query) bool {
	sides, ok := q.closeJoin()
	if ok {
		q.joinOn = append(q.joinOn, onClause{p.toks[p.i-1].Start, sides})
	}
	return ok
}

// atOnConflict reports an INSERT's ON CONFLICT at p.i.
func (p *queryParser) atOnConflict() bool {
	return p.atKeyword("ON") && p.i+1 < len(p.toks) && identFold(p.toks[p.i+1], "conflict")
}

// atSource reports that the query an INSERT inserts from starts at p.i, in
// parentheses or not. A word still being typed starts none: "(select|" may be
// on its way to a column.
func (p *queryParser) atSource() bool {
	j := p.i
	for j < len(p.toks) && p.toks[j].Kind == TokenParenOpen {
		j++
	}
	return j < len(p.toks) && p.toks[j].Kind == TokenKeyword && queryStarters[p.toks[j].Text] && p.toks[j].End != p.upTo
}

// parseRef parses one table reference:
//
//	[LATERAL] ( query ) [AS] alias [(cols)]
//	( joined refs ) [[AS] alias]
//	[LATERAL] [ONLY] [schema.]name [*] [TABLESAMPLE m (args) [REPEATABLE (s)]] [[AS] alias [(cols)]]
//	[LATERAL] [schema.]func(args) [WITH ORDINALITY] [[AS] alias [(cols)]]
//	[LATERAL] ROWS FROM (...) [WITH ORDINALITY] [[AS] alias [(cols)]]
func (p *queryParser) parseRef(q *Query) bool {
	lateral := p.atKeyword("LATERAL")
	if lateral {
		p.i++
	}
	if p.atKeyword("ONLY") {
		p.i++
	}
	t, ok := p.cur()
	if !ok {
		return false
	}
	if t.Kind == TokenParenOpen {
		p.i++
		if opensQuery(p.toks, p.i-1) {
			sub := p.parseChain(false)
			for p.at(TokenParenClose) && p.i+1 < len(p.toks) && p.toks[p.i+1].Kind == TokenParenClose && sub != nil && sub.Start > t.Start+1 {
				p.i++ // "((SELECT ...))": the extra closing parentheses
			}
			if p.at(TokenParenClose) {
				p.i++
			}
			if sub == nil {
				return false
			}
			ref := FromRef{Derived: sub, Lateral: lateral}
			p.parseRefTail(&ref)
			q.From = append(q.From, ref)
			return true
		}
		// A parenthesised join: its refs are this query's.
		item, joins := q.itemStart, q.joins
		p.parseFromRefs(q)
		for p.i < len(p.toks) && !p.at(TokenParenClose) {
			if p.atKeyword("JOIN") {
				p.parseJoin(q)
				continue
			}
			if p.atKeyword("ON") {
				p.i++
				p.parseJoinOn(q)
				continue
			}
			if p.atKeyword("USING") {
				p.i++
				p.parseJoinUsing(q)
				continue
			}
			if p.at(TokenParenOpen) {
				p.parseParenGroup(q)
				continue
			}
			p.i++
		}
		if p.at(TokenParenClose) {
			p.i++
		}
		q.itemStart, q.joins = item, joins
		if p.parseAlias() != "" {
			q.StarUnread = true // it hides its refs' names; not tracked
		}
		return true
	}
	if identFold(t, "rows") && p.i+2 < len(p.toks) && p.toks[p.i+1].Kind == TokenKeyword && p.toks[p.i+1].Text == "FROM" &&
		p.toks[p.i+2].Kind == TokenParenOpen {
		p.i += 3
		for p.i < len(p.toks) && !p.at(TokenParenClose) {
			if p.at(TokenParenOpen) {
				p.parseArgs(q)
				continue
			}
			p.i++
		}
		if p.at(TokenParenClose) {
			p.i++
		}
		ref := FromRef{Call: true, Ordinality: p.skipOrdinality()}
		p.parseRefTail(&ref)
		q.From = append(q.From, ref)
		return true
	}
	if t.Kind != TokenIdent {
		return false
	}
	parts, next := multipartName(p.toks, p.i)
	ref := refFromParts(parts)
	ref.Start, ref.End = t.Start, p.toks[next-1].End
	p.i = next
	switch {
	case p.at(TokenParenOpen):
		p.parseArgs(q)
		ref.Call, ref.Ordinality = true, p.skipOrdinality()
	case p.at(TokenStar):
		p.i++
	}
	if p.atKeyword("TABLESAMPLE") {
		p.i++
		if p.at(TokenIdent) {
			p.i++
		}
		if p.at(TokenParenOpen) {
			p.parseArgs(q)
		}
		if p.atIdent("repeatable") {
			p.i++
			if p.at(TokenParenOpen) {
				p.skipParenGroup()
			}
		}
	}
	p.parseRefTail(&ref)
	q.From = append(q.From, ref)
	return true
}

// parseArgs parses the argument list at p.i of a function in FROM.
func (p *queryParser) parseArgs(q *Query) {
	at, refs := len(q.args), len(q.From)
	q.args = append(q.args, argSpan{refs: refs})
	q.args[at].span = p.parseParenGroup(q)
}

// opensQuery reports whether the '(' at toks[i], a FROM item's, holds a query,
// extra parentheses included ("((SELECT 1))"), rather than a join, whose first
// item may be a query itself: "((SELECT 1) a JOIN b ON true)".
func opensQuery(toks []Token, i int) bool {
	j := i
	for j < len(toks) && toks[j].Kind == TokenParenOpen {
		j++
	}
	if j == len(toks) || toks[j].Kind != TokenKeyword || !queryStarters[toks[j].Text] {
		return false
	}
	// open counts the leading parentheses not closed yet, depth all of them.
	for open, depth := j-i, j-i; j < len(toks); j++ {
		switch toks[j].Kind {
		case TokenParenOpen:
			depth++
		case TokenParenClose:
			depth--
			if depth >= open {
				continue
			}
			open = depth
			if open == 0 {
				return true
			}
			if j+1 < len(toks) && !continuesQuery(toks[j+1]) {
				return false
			}
		}
	}
	return true
}

// continuesQuery reports whether t can follow a parenthesised query as part of
// a larger one.
func continuesQuery(t Token) bool {
	if t.Kind != TokenKeyword {
		return t.Kind == TokenParenClose
	}
	switch t.Text {
	case "ORDER", "LIMIT", "OFFSET", "FETCH", "FOR":
		return true
	}
	return setOperators[t.Text]
}

func (p *queryParser) skipOrdinality() bool {
	if p.atKeyword("WITH") && p.i+1 < len(p.toks) && identFold(p.toks[p.i+1], "ordinality") {
		p.i += 2
		return true
	}
	return false
}

// parseRefTail consumes an alias and its column list.
func (p *queryParser) parseRefTail(ref *FromRef) {
	ref.Alias = p.parseAlias()
	if ref.Alias != "" && p.at(TokenParenOpen) {
		ref.ColumnAliases = p.parseAliasColumns()
	} else if ref.Alias == "" && ref.Call && p.atKeyword("AS") {
		// "f() AS (a int, b text)": a column definition list with no alias.
		p.i++
		if p.at(TokenParenOpen) {
			ref.ColumnAliases = p.parseAliasColumns()
		}
	}
}

// multipartName reads the dotted name starting at the identifier tokens[i]
// and returns its parts and the index just past it. A trailing dot is left
// unconsumed: "FROM public." is a name being typed.
func multipartName(tokens []Token, i int) ([]string, int) {
	parts := []string{tokens[i].Text}
	j := i + 1
	for j+1 < len(tokens) && tokens[j].Kind == TokenDot && tokens[j+1].Kind == TokenIdent {
		parts = append(parts, tokens[j+1].Text)
		j += 2
	}
	return parts, j
}

// refFromParts names a reference from multipartName's parts, last part
// first.
func refFromParts(parts []string) FromRef {
	n := len(parts)
	ref := FromRef{Name: parts[n-1]}
	if n >= 2 {
		ref.Schema = parts[n-2]
	}
	if n >= 3 {
		ref.Database = parts[n-3]
	}
	return ref
}

// parseAlias consumes an optional "AS name" or bare trailing name.
func (p *queryParser) parseAlias() string {
	alias, next := aliasAt(p.toks, p.i)
	p.i = next
	return alias
}

// notAliases are unreserved words that can follow a table reference as the
// start of a clause, so they are no bare alias there.
var notAliases = map[string]bool{"overriding": true, "repeatable": true}

// aliasAt reads an optional "AS name" or bare trailing name at toks[i] and
// returns it with the index just past it. After AS any word is the alias
// (PostgreSQL's ColLabel); a bare alias is never one of keywordList.
func aliasAt(toks []Token, i int) (string, int) {
	if i < len(toks) && toks[i].Kind == TokenKeyword && toks[i].Text == "AS" {
		if i+1 < len(toks) && (toks[i+1].Kind == TokenIdent || toks[i+1].Kind == TokenKeyword) {
			return aliasText(toks[i+1]), i + 2
		}
		return "", i // "AS (a int)": a column definition list, parseRefTail's
	}
	if i >= len(toks) || toks[i].Kind != TokenIdent {
		return "", i
	}
	if t := toks[i]; !t.Quoted && notAliases[t.Text] {
		return "", i
	}
	return toks[i].Text, i + 1
}

// aliasText is the name an alias token defines: a keyword after AS is folded
// to lower case as a bare name is.
func aliasText(t Token) string {
	if t.Kind == TokenKeyword {
		return sqltext.LowerASCII(t.Text)
	}
	return t.Text
}

// parseParenGroup walks the group at p.i, leaves p.i past its ')' and returns
// its span. A group that opens a query is parsed as one and recorded on
// q.Subqueries; any other group is walked for nested ones.
func (p *queryParser) parseParenGroup(q *Query) span {
	group := span{p.toks[p.i].Start, openEnd}
	p.i++ // '('
	if t, ok := p.cur(); ok && t.Kind == TokenKeyword && queryStarters[t.Text] {
		if sub := p.parseChain(false); sub != nil {
			q.Subqueries = append(q.Subqueries, sub)
		}
		if p.at(TokenParenClose) {
			group.end = p.toks[p.i].Start
			p.i++
		}
		return group
	}
	for p.i < len(p.toks) {
		switch p.toks[p.i].Kind {
		case TokenParenClose:
			group.end = p.toks[p.i].Start
			p.i++
			return group
		case TokenParenOpen:
			p.parseParenGroup(q)
		default:
			p.i++
		}
	}
	return group
}

// skipParenGroup walks the group at p.i without recording anything in it and
// returns its span.
func (p *queryParser) skipParenGroup() span {
	group := span{p.toks[p.i].Start, openEnd}
	depth := 0
	for p.i < len(p.toks) {
		t := p.toks[p.i]
		switch t.Kind {
		case TokenParenOpen:
			depth++
		case TokenParenClose:
			depth--
		}
		p.i++
		if depth == 0 {
			group.end = t.Start
			break
		}
	}
	return group
}
