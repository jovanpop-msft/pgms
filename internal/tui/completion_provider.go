package tui

import (
	"slices"
	"strings"
	"time"

	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/sqltext"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/controls/editor"
)

// ---------------------------------------------------------------------------
// The SQL editor's completion.Provider (P9.3). Resolves the name at the
// cursor against the database's completionInventory (completion_inventory.go)
// through the search_path: relations and CTEs where a relation goes, the
// columns of the statement's relations where an expression goes, a join's
// condition after its ON (completion_joins.go), a select list's names in ORDER
// BY, GROUP BY and DISTINCT ON (completion_output_names.go), a call's parameters where an
// argument starts and procedures after CALL (completion_arguments.go), the
// columns a "*" or an INSERT's list stands for (completion_expand.go), a
// qualifier's members after a dot, types where a cast names one, what a DDL
// statement or a GRANT takes (completion_ddl.go, completion_ddl_names.go), the
// options in a list's parentheses (completion_option_lists.go), configuration
// parameters after SET and SHOW (completion_settings.go), the words that follow a keyword or a
// sort item (completion_follow.go), keywords for the rest
// (completion_keywords.go). A routine's body between its dollar quotes completes
// as its own language, PL/pgSQL's statements read as the SQL they run
// (completion_plpgsql.go).
//
// A lexical approximation over sqlparse, not a parser: anything genuinely
// ambiguous offers nothing rather than guessing. Adapted from gossms's
// completion_provider.go at 1613e24866d7; the T-SQL phases (temp tables,
// cross-database and linked-server names, EXEC, PIVOT, spatial members) have
// no PostgreSQL counterpart and are not ported.
// ---------------------------------------------------------------------------

// sqlCompletion is one editor's provider: where its names resolve (a
// connection and a database, read fresh on every call) and its scratch.
type sqlCompletion struct {
	app *App
	ed  *editor.Editor
	// target answers the connection and database names resolve in; a nil
	// connection offers nothing.
	target func() (*db.ServerConn, string)
	// since is when the editor's host opened: a snapshot read before it is
	// reloaded once, so an object created since is offered.
	since time.Time
	// path, when set, answers the search_path to resolve through in place
	// of the database's pool's: a query tab's own session's (P9.8). nil or
	// an empty answer falls back to the catalog's.
	path func() []string
	// off, when set, answers whether the host's text is not SQL now, so
	// nothing is offered.
	off func() bool
	// language, when set, names the language the whole text is a routine's body
	// in, the CREATE around it left out (New Function's editor). nil for a
	// script.
	language func() string
	// routine, set with language, is that routine's parameters and result.
	routine func() sqlparse.PLRoutine
	// buf backs the text of a host that is one PL/pgSQL body (statementAt).
	buf []rune
	// spans finds the cursor's statement without lexing (W14) or joining (W116)
	// the script on every keystroke. Live across calls, never reset.
	spans sqlparse.SpanCache
}

// installCompletion makes ed complete names of database on sc, returning
// the provider so a host can give it its own search_path.
func (a *App) installCompletion(ed *editor.Editor, target func() (*db.ServerConn, string)) *sqlCompletion {
	c := &sqlCompletion{app: a, ed: ed, target: target, since: time.Now()}
	ed.SetCompletionProvider(c.provide)
	return c
}

// searchPath is the path c resolves bare names through: its host's own, or
// the catalog's.
func (c *sqlCompletion) searchPath(inv *completionInventory) []string {
	if c.path != nil {
		if p := c.path(); len(p) > 0 {
			return p
		}
	}
	return inv.searchPath()
}

// loadingCompletionItem stands in for catalog names until the inventory's
// first load lands; the load re-asks the provider (RefreshCompletion).
var loadingCompletionItem = editor.CompletionItem{Label: "Loading suggestions...", Placeholder: true}

// completionPosition is what the provider's phases share about the cursor.
type completionPosition struct {
	// buf is the lines around the cursor's statement, not the script
	// (sqlparse.StatementText); every offset here is in it.
	buf   []rune
	row   int // where the cursor's line starts in buf
	upTo  int // the cursor's offset in buf
	cur   sqlparse.Cursor
	scope sqlparse.Scope
	// before is the statement's tokens ahead of the name being typed.
	before []sqlparse.Token
	// after is its tokens past that name.
	after []sqlparse.Token
	// next is the first character after the cursor (and after a quoted
	// name's closing quote), 0 at the end.
	next rune
	// star is the "*" the cursor is right after, nil when none or an operator.
	star *sqlparse.Star
	// inQuote reports the cursor inside a quoted name: its '"' was typed.
	inQuote bool
	// pl is what a PL/pgSQL body's statement takes here, nil in SQL; plBlock is
	// what that statement is inside of.
	pl      *sqlparse.PLReading
	plBlock sqlparse.PLBlock
	// vars is the names the body has of its own here, innermost first.
	vars []sqlparse.PLVariable
	// replaceAfter extends the replaced span over a quoted name's rest
	// through its closing quote.
	replaceAfter int
}

// replaceCol is the column the replaced span starts at.
func (pos *completionPosition) replaceCol() int { return pos.cur.ReplaceFrom - pos.row }

// provide answers one editor call.
func (c *sqlCompletion) provide(req editor.CompletionRequest) ([]editor.CompletionItem, int) {
	if c.app.cfg.IntelliSenseDisabled || c.off != nil && c.off() {
		return nil, req.Col
	}
	sc, database := c.target()
	if sc == nil || !sc.IsOpen() || database == "" {
		return nil, req.Col
	}
	pos, ok := c.positionAt(req)
	if !ok {
		return nil, req.Col
	}
	inv := c.app.completionInventoryFor(sc, database, c.since, c.ed)
	return finishItems(c.candidates(pos, inv), pos), pos.replaceCol()
}

// finishItems fits the candidates to the span they replace. After a typed '"'
// every part of an inserted name is quoted, needed or not, and no keyword is
// offered: "where" is a name (gossms 61ed123, whose '[' this is).
func finishItems(items []editor.CompletionItem, pos *completionPosition) []editor.CompletionItem {
	if pos.inQuote {
		items = slices.DeleteFunc(items, func(it editor.CompletionItem) bool { return it.Detail == detailKeyword })
		for i := range items {
			items[i].Text = quoteNameParts(items[i].Text)
		}
	}
	for i := range items {
		items[i].ReplaceAfter += pos.replaceAfter
	}
	// Inside a closed quote ("orders|") a commit still moves the cursor past the
	// '"', and Enter as a newline would split the name: nothing is Soft.
	if pos.replaceAfter == 0 {
		softenExactMatches(items, pos)
	}
	return items
}

// quoteNameParts quotes each bare part of the dotted name text starts with
// (sales.fn() gives "sales"."fn"()), leaving quoted parts and whatever follows
// the name alone.
func quoteNameParts(text string) string {
	buf := []rune(text)
	var out strings.Builder
	at := 0
	for {
		tok, _ := sqltext.Next(buf, at, len(buf), sqltext.State{})
		if tok.Start != at || tok.Kind != sqltext.KindWord && tok.Kind != sqltext.KindQuotedIdent {
			break
		}
		part := string(buf[at:tok.End])
		if tok.Kind == sqltext.KindWord {
			part = pgsql.QuoteIdentAlways(part)
		}
		out.WriteString(part)
		at = tok.End
		if at == len(buf) || buf[at] != '.' {
			break
		}
		out.WriteRune('.')
		at++
	}
	return out.String() + string(buf[at:])
}

// closesName reports whether the quoted token [start, end) around a cursor at
// upTo is the name being typed, closed further on, rather than one left open
// that ran into the next name's opening '"' (SELECT "na| FROM "Order Lines"):
// a closing quote is on the cursor's line and no word touches it.
func closesName(buf []rune, upTo, end int) bool {
	return !slices.Contains(buf[upTo:end], '\n') && (end == len(buf) || !sqltext.IsWordContinue(buf[end]))
}

// positionAt lexes the cursor's statement and finds the replaced span; false
// when nothing completes here: a literal or comment, mid-word, a name that
// starts on an earlier row.
func (c *sqlCompletion) positionAt(req editor.CompletionRequest) (*completionPosition, bool) {
	text, body, routine, ok := c.statementAt(req)
	if !ok {
		return nil, false
	}
	buf, start, end, upTo := text.Buf, text.Start, text.End, text.At
	pre := sqlparse.Tokenize(buf, start, upTo)
	pos := &completionPosition{buf: buf, row: text.Row, upTo: upTo}
	forward := upTo
	switch pre.State {
	case sqltext.ModeNormal:
		// Bounded by end: a body's closing "$$" continues no word.
		if upTo < end && sqltext.IsWordContinue(buf[upTo]) {
			return nil, false
		}
	case sqltext.ModeQuotedIdent:
		pos.inQuote = true
		quoted, after := sqltext.Next(buf, pre.QuoteStart, len(buf), sqltext.State{})
		forward = quoted.End
		if after.Mode == sqltext.ModeNormal && forward <= end && closesName(buf, upTo, forward) {
			pos.replaceAfter = forward - upTo
		} else {
			forward = upTo
		}
	default:
		return nil, false
	}
	pos.cur = sqlparse.CursorAt(buf, pre, upTo)
	if pos.replaceCol() < 0 {
		return nil, false
	}
	if forward < len(buf) {
		pos.next = buf[forward]
	}
	if forward > end {
		forward = end
	}
	// Statements with no ';' between them are lexed as one.
	whole := sqlparse.NarrowToDMLStatement(slices.Concat(pre.Tokens, sqlparse.Tokenize(buf, forward, end).Tokens), upTo)
	if body != nil {
		r := body.Read(buf, whole, pos.cur.ReplaceFrom)
		pos.pl, pos.plBlock, pos.vars = &r, body.Block, body.Variables(buf, routine)
		if r.AfterRange {
			pos.cur.MemberAccess = false
		}
		if r.Tokens == nil {
			return pos, true
		}
		whole = r.Tokens
	}
	split := slices.IndexFunc(whole, func(t sqlparse.Token) bool { return t.Start >= forward })
	if split < 0 {
		split = len(whole)
	}
	pos.before, pos.after = whole[:split:split], whole[split:]
	if n := len(pos.before); n > 0 && pos.before[n-1].Start >= pos.cur.ReplaceFrom {
		pos.before = pos.before[:n-1]
	}
	if !pos.inQuote {
		if pos.star = sqlparse.StarAt(pos.before, pos.after, upTo); pos.star != nil {
			pos.cur.ReplaceFrom = pos.star.Start
		}
	}
	pos.scope = sqlparse.ScopeAt(whole, upTo)
	return pos, true
}

// statementAt is the statement at the cursor: the script's, or the one inside
// the routine's body the cursor is in, with body set in a PL/pgSQL one, with the
// routine it is of. ok is false in a language completion does not read.
func (c *sqlCompletion) statementAt(req editor.CompletionRequest) (text sqlparse.StatementText, body *sqlparse.PLStatement, routine sqlparse.PLRoutine, ok bool) {
	lang := sqltext.LangSQL
	if c.language != nil {
		lang = sqltext.LanguageOf([]rune(c.language()))
	}
	switch lang {
	case sqltext.LangSQL:
		rev := sqlparse.TextRevision{Doc: req.Text.Doc, Version: req.Text.Version, DirtyFrom: req.Text.DirtyFrom}
		text = c.spans.Span(req.Lines, req.Row, req.Col, rev)
		if c.language != nil {
			return text, nil, routine, true
		}
		from, to, in, inBody := sqltext.BodyAt(text.Buf, text.Start, text.End, text.At)
		if !inBody {
			return text, nil, routine, true
		}
		if in == sqltext.LangSQL {
			start, end := sqltext.StatementSpan(text.Buf[from:to], text.At-from)
			text.Start, text.End = from+start, from+end
			return text, nil, routine, true
		}
		if in == sqltext.LangPLpgSQL {
			routine = sqlparse.PLRoutineAt(text.Buf, text.Start, from)
		}
		text.Start, text.End, lang = from, to, in
	case sqltext.LangPLpgSQL:
		text = sqlparse.WholeText(c.buf, req.Lines, req.Row, req.Col)
		c.buf = text.Buf
		if c.routine != nil {
			routine = c.routine()
		}
	}
	if lang != sqltext.LangPLpgSQL {
		return text, nil, routine, false
	}
	s := sqlparse.PLStatementAt(text.Buf, text.Start, text.End, text.At)
	text.Start, text.End = s.Start, s.End
	return text, &s, routine, true
}

// candidates picks the answer for pos.
func (c *sqlCompletion) candidates(pos *completionPosition, inv *completionInventory) []editor.CompletionItem {
	if pos.pl != nil {
		return c.plpgsqlItems(pos, inv)
	}
	return c.sqlItems(pos, inv)
}

// sqlItems is candidates in SQL. Keyword-only positions need no inventory;
// every other waits on it.
func (c *sqlCompletion) sqlItems(pos *completionPosition, inv *completionInventory) []editor.CompletionItem {
	cur := pos.cur
	if pos.star != nil && !pos.star.Item {
		return nil // count(*|)
	}
	if sqlparse.NamesType(pos.before) {
		if !inv.ready() {
			return c.loadingItems(inv)
		}
		return c.typePlaceItems(pos, inv, c.searchPath(inv))
	}
	if list, ok := sqlparse.OptionListAt(pos.before); ok {
		return c.optionListItems(pos, inv, list)
	}
	if setting, ok := sqlparse.SettingAt(pos.before); ok {
		return c.settingItems(pos, inv, setting)
	}
	if ddl, ok := sqlparse.DDLAt(pos.before); ok {
		return c.ddlItems(pos, inv, ddl)
	}
	if sqlparse.NamesConflictConstraint(pos.before) {
		return c.conflictConstraintItems(pos, inv)
	}
	if !cur.MemberAccess && !cur.AfterCast {
		words, ok := statementFollowChoices(pos.before, cur.Prefix, pos.pl != nil)
		if !ok {
			words, ok = sortFollowChoices(pos.before, cur.Prefix)
		}
		if ok {
			return c.keywordItems(words, cur.Prefix, true)
		}
	}
	// Right after a complete relation reference: an alias or a clause
	// keyword, never another relation.
	if !cur.MemberAccess && !cur.AfterCast && pos.scope.Clause == sqlparse.ClauseTable && afterReference(pos.before) {
		return c.keywordItems(followRefKeywords, cur.Prefix, true)
	}
	if !cur.MemberAccess && !cur.AfterCast && len(pos.before) == 0 {
		return c.keywordItems(statementKeywords, cur.Prefix, false)
	}
	if !inv.ready() {
		return c.loadingItems(inv)
	}
	path := c.searchPath(inv)
	if pos.star != nil {
		return c.starItems(pos, inv, path)
	}
	if !cur.MemberAccess && !cur.AfterCast {
		if call, ok := sqlparse.CallAt(pos.before, pos.after); ok {
			items, only := c.argumentItems(inv, path, call, cur.Prefix, pos.inQuote)
			if only {
				return items
			}
			return mergeArgumentItems(items, c.nameItems(pos, inv, path))
		}
	}
	return c.nameItems(pos, inv, path)
}

// conflictConstraintItems is the constraints an INSERT's ON CONFLICT ON
// CONSTRAINT can name: its target's.
func (c *sqlCompletion) conflictConstraintItems(pos *completionPosition, inv *completionInventory) []editor.CompletionItem {
	if !inv.ready() {
		return c.loadingItems(inv)
	}
	q := pos.scope.Query
	if q == nil || q.Target < 0 {
		return nil
	}
	return c.constraintItems(pos, inv, c.searchPath(inv), &q.From[q.Target], sqlparse.ConstraintConflict)
}

// loadingItems stands in for names while inv is not ready.
func (c *sqlCompletion) loadingItems(inv *completionInventory) []editor.CompletionItem {
	if inv.err != nil {
		return nil
	}
	return []editor.CompletionItem{loadingCompletionItem}
}

// nameItems is candidates by the clause the cursor is in.
func (c *sqlCompletion) nameItems(pos *completionPosition, inv *completionInventory, path []string) []editor.CompletionItem {
	cur := pos.cur
	switch {
	case cur.MemberAccess:
		if len(cur.Chain) == 0 {
			return nil
		}
		return c.memberItems(pos, inv, path)
	case sqlparse.NamesProcedure(pos.before):
		return sortItems(c.schemaItems(inv, cur.Prefix), c.procedureItems(inv, path, "", cur.Prefix, pos.next, pos.inQuote)...)
	case pos.scope.TargetColumns:
		q := pos.scope.Query
		if q.Target < 0 {
			return nil
		}
		r := resolver{inv: inv, path: path, ctes: pos.scope.CTEs}
		return append(c.insertListItems(pos, inv, path),
			c.columnItems([]resolvedRef{{name: q.From[q.Target].RefName(), cols: r.refColumns(q.From[q.Target], 0)}}, cur.Prefix, false)...)
	case pos.scope.Using != nil:
		r := resolver{inv: inv, path: path, ctes: pos.scope.CTEs}
		return sortItems(c.columnItems([]resolvedRef{{cols: r.sharedColumns(pos.scope.Using)}}, cur.Prefix, false))
	case pos.scope.Clause == sqlparse.ClauseTable:
		items := c.relationItems(inv, path, pos.scope.CTEs, cur.Prefix, true)
		return sortItems(items)
	case pos.scope.Clause == sqlparse.ClauseColumn:
		r := resolver{inv: inv, path: path, ctes: pos.scope.CTEs}
		if items, ok := c.resultItems(pos, r); ok {
			return items
		}
		refs := r.scopeRefs(pos.scope.Refs)
		var items, routines []editor.CompletionItem
		items = append(items, c.columnItems(refs, cur.Prefix, len(refs) > 1)...)
		items = append(items, c.aliasItems(pos, r, refs)...)
		items = append(items, c.refItems(append(refs, outerRefs(pos.scope)...), cur.Prefix)...)
		if cur.Prefix != "" {
			routines = c.routineItems(inv, path, "", cur.Prefix, pos.next, pos.inQuote)
			items = append(items, c.schemaItems(inv, cur.Prefix)...)
		}
		if sqlparse.ReadsVariables(pos.before) {
			items = append(items, c.variableItems(pos, anyVariable)...)
		}
		words := expressionKeywords
		if sqlparse.InRow(pos.before) {
			words = rowKeywords
		}
		items = append(c.keywordItems(words, cur.Prefix, false), sortItems(items, routines...)...)
		if pos.scope.On != nil {
			items = append(c.joinItems(r, pos.scope.On, cur.Prefix), items...)
		}
		return items
	default:
		var vars []editor.CompletionItem
		if sqlparse.TakesValue(pos.before) && sqlparse.ReadsVariables(pos.before) {
			vars = sortItems(c.variableItems(pos, anyVariable))
		}
		if cur.Prefix == "" || sqlparse.IsCall(pos.before) {
			return vars
		}
		return append(c.keywordItems(clauseKeywords, cur.Prefix, false), vars...)
	}
}

// outerRefs is the references of the queries around s's that no nearer one
// hides, by name alone: "alias." reads their columns (memberItems).
func outerRefs(s sqlparse.Scope) []resolvedRef {
	seen := map[string]bool{}
	for _, ref := range s.Refs {
		seen[ref.RefName()] = true
	}
	var refs []resolvedRef
	for _, o := range s.Outer {
		for _, ref := range o.Refs {
			if name := ref.RefName(); !seen[name] {
				seen[name] = true
				refs = append(refs, resolvedRef{name: name})
			}
		}
	}
	return refs
}

// memberItems answers after "q." or "s.t.": a reference's or relation's
// columns, a schema's relations or routines.
func (c *sqlCompletion) memberItems(pos *completionPosition, inv *completionInventory, path []string) []editor.CompletionItem {
	chain, prefix := pos.cur.Chain, pos.cur.Prefix
	r := resolver{inv: inv, path: path, ctes: pos.scope.CTEs}
	table := pos.scope.Clause == sqlparse.ClauseTable
	switch len(chain) {
	case 1:
		q := chain[0]
		if !table {
			// A reference by alias or name, in this query or a correlated parent.
			for _, s := range append([]sqlparse.Scope{pos.scope}, pos.scope.Outer...) {
				rr := resolver{inv: inv, path: path, ctes: s.CTEs}
				for _, ref := range s.Refs {
					if ref.RefName() == q {
						return sortItems(c.columnItems([]resolvedRef{{name: q, cols: rr.refColumns(ref, 0)}}, prefix, false))
					}
				}
			}
			if v, ok := pos.variable(q); ok && sqlparse.ReadsVariables(pos.before) {
				return c.fieldItems(inv, path, v, prefix)
			}
		}
		if !inv.schemas[q] {
			return nil
		}
		if sqlparse.NamesProcedure(pos.before) {
			return sortItems(nil, c.procedureItems(inv, path, q, prefix, pos.next, pos.inQuote)...)
		}
		var routines []editor.CompletionItem
		if table {
			routines = c.sourceRoutineItems(inv, path, q, prefix)
		} else if prefix != "" {
			routines = c.routineItems(inv, path, q, prefix, pos.next, pos.inQuote)
		}
		return sortItems(c.schemaRelationItems(inv, q, prefix), routines...)
	case 2:
		if table {
			return nil
		}
		// "s.t." names a FROM item by its relation's schema and name.
		for _, ref := range pos.scope.Refs {
			if ref.Alias == "" && ref.Name == chain[1] && (ref.Schema == chain[0] || ref.Schema == "" && r.schemaOf(ref) == chain[0]) {
				return sortItems(c.columnItems([]resolvedRef{{name: ref.Name, cols: r.refColumns(ref, 0)}}, prefix, false))
			}
		}
		if rel := inv.relation(path, chain[0], chain[1]); rel != nil {
			return sortItems(c.columnItems([]resolvedRef{{name: rel.Name, cols: catalogColumns(rel.Columns)}}, prefix, false))
		}
	}
	return nil
}

// afterReference reports whether before (a table clause's tokens up to the
// name being typed) ends with a complete reference: a name, an alias or a
// closing parenthesis, not FROM, JOIN, a comma or a dot waiting for one.
func afterReference(before []sqlparse.Token) bool {
	n := len(before)
	if n == 0 {
		return false
	}
	last := before[n-1]
	switch last.Kind {
	case sqlparse.TokenIdent:
		return true
	case sqlparse.TokenParenClose, sqlparse.TokenStar:
		return true
	}
	return false
}
