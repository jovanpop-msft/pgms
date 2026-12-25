// Package safety is the command line's guardrail over SQL (docs/cli.md
// § Safety): Classify puts every statement of a script into an operation
// class — read, write, ddl or admin — and flags what the safety checks refuse
// or cannot see through. It is a guardrail, not the security boundary; that
// is the role's privileges.
//
// Ported from gossms internal/cli/safety (7fbc13e): the shape — Statement,
// Script, Flag, Policy, Check, Blocked — and the rule that it fails closed
// are gossms's; the rules are PostgreSQL's. It lexes with pgms's one lexer,
// internal/sqltext, and splits statements by SplitStatements, so a keyword
// inside a comment, literal, dollar quote or quoted identifier means nothing
// here either, and a statement is exactly what the executor sends.
//
// PostgreSQL-specific points (docs/cli.md § Safety):
//
//   - A function call can write: a SELECT is read only when every function
//     it calls is a built-in that cannot (funcs.go). A user function, an
//     extension's, or a volatile built-in not known to only read makes the
//     statement write, and the admin built-ins (pg_terminate_backend,
//     pg_reload_conf, …) admin.
//   - DO and EXECUTE of a statement not prepared in the script are SQL the
//     classifier cannot see; CALL runs a procedure body it does not read.
//   - VACUUM, ANALYZE, CLUSTER, REINDEX and TRUNCATE are ddl, as gossms's
//     UPDATE STATISTICS and TRUNCATE TABLE are; REINDEX SYSTEM/DATABASE,
//     CHECKPOINT, LOAD, GRANT, REVOKE and databases, roles, tablespaces,
//     replication, foreign servers and extensions are admin.
//   - COPY to or from a server file or program is admin; COPY … FROM STDIN
//     is write, COPY … TO STDOUT reads (the executor refuses both today).
package safety

import (
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/sqltext"
)

// Flag marks something about a statement that a safety check reads beyond its
// class.
type Flag uint16

const (
	// FlagTranControl: BEGIN, START TRANSACTION, COMMIT, END, ROLLBACK, ABORT,
	// PREPARE TRANSACTION, COMMIT/ROLLBACK PREPARED — refused under
	// --transaction, whose wrapping transaction they would end.
	FlagTranControl Flag = 1 << iota
	// FlagNotInTransaction: a statement PostgreSQL refuses inside a
	// transaction block (VACUUM, CREATE/DROP DATABASE, … CONCURRENTLY,
	// ALTER SYSTEM; notInTransaction).
	FlagNotInTransaction
	// FlagDynamic: SQL the classifier cannot see — a DO block, EXECUTE of a
	// statement not prepared in the script, query_to_xml('…'), dblink.
	FlagDynamic
	// FlagExec: a CALL, or a function that is not a built-in read function;
	// its body is unseen.
	FlagExec
	// FlagSequence: nextval or setval, which advance a sequence outside any
	// transaction — a rollback does not undo it (docs/cli.md § Transactions).
	FlagSequence
	// FlagUncounted: rows changed that no command tag counts — TRUNCATE, DROP
	// TABLE and the other DDL that removes or rewrites rows (uncountedDDL), a
	// write in a WITH or under EXPLAIN ANALYZE, a large-object write.
	FlagUncounted
	// FlagRewires: DDL that may change what a write to a table does beyond its
	// own rows, or which table a name is (rewires).
	FlagRewires
)

var flagNames = []struct {
	f    Flag
	name string
}{
	{FlagTranControl, "transaction-control"},
	{FlagNotInTransaction, "not-in-transaction"},
	{FlagDynamic, "dynamic-sql"},
	{FlagExec, "exec"},
	{FlagSequence, "sequence-advance"},
	{FlagUncounted, "uncounted"},
	{FlagRewires, "rewires-writes"},
}

// Has reports whether every flag in g is set in f.
func (f Flag) Has(g Flag) bool { return f&g == g }

// Names lists the set flags by name, in declaration order.
func (f Flag) Names() []string {
	var out []string
	for _, n := range flagNames {
		if f.Has(n.f) {
			out = append(out, n.name)
		}
	}
	return out
}

// Statement is one classified statement.
type Statement struct {
	// Line is the 1-based script line of the statement's first token.
	Line int

	Class spec.Class

	// Leader is the statement's leading keywords, upper-cased ("UPDATE",
	// "SELECT INTO", "CREATE TABLE", "CALL"); Object the name it acts on as
	// written ("sales.customer", "public.refresh_totals"), empty when there
	// is none.
	Leader, Object string

	// Reason says what raised the class above the leader's, or why the leader
	// alone gave it: "function public.f is not a built-in read function
	// (line 3)". Empty when the leader rule alone decided.
	Reason string

	Flags Flag

	// Writes is the table writes whose rows the statement's command tag
	// counts, for --max-rows-affected (writes.go).
	Writes []Write
}

// Script is a classified script.
type Script struct {
	Statements []Statement
	// Class is the highest statement class, read for an empty script.
	Class spec.Class
	// Flags is every statement's flags.
	Flags Flag
}

// rank orders the classes; Classify never yields anything outside it.
var rank = map[spec.Class]int{spec.ClassRead: 0, spec.ClassWrite: 1, spec.ClassDDL: 2, spec.ClassAdmin: 3}

// Rank orders the classes read < write < ddl < admin; -1 for anything else.
func Rank(c spec.Class) int {
	if r, ok := rank[c]; ok {
		return r
	}
	return -1
}

func maxClass(a, b spec.Class) spec.Class {
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// token is one lexed token of a statement. word is a word's text folded to
// upper case in ASCII only, as PostgreSQL's lexer folds keywords (a Turkish
// dotless ı must not become I); a quoted identifier's is its name and a string
// literal's its value, unquoted and not folded (decode), with unread set when
// that cannot be told.
type token struct {
	kind  sqltext.Kind
	word  string
	raw   string
	line  int // 1-based script line
	depth int // parenthesis depth, 0 at the statement's top level

	unread bool
}

func (t token) is(w string) bool { return t.kind == sqltext.KindWord && t.word == w }

func (t token) punct(p string) bool { return t.kind == sqltext.KindPunct && t.raw == p }

// isName reports whether t can be (part of) an object name.
func (t token) isName() bool { return t.kind == sqltext.KindWord || t.kind == sqltext.KindQuotedIdent }

// Classify classifies every statement of script. It fails closed: a
// statement it does not recognise is write, a function it does not know
// raises a statement to write, and a data-changing keyword anywhere in a
// reading statement (a WITH's INSERT, EXPLAIN ANALYZE's UPDATE) raises it.
func Classify(script string) *Script {
	sc := &Script{Class: spec.ClassRead}
	prepared := map[string]Statement{} // PREPARE name → its statement, for EXECUTE
	created := map[string]bool{}       // the tables created so far, by last name part
	for _, s := range sqltext.SplitStatements(script) {
		toks := lex(s)
		if len(toks) == 0 {
			continue
		}
		st := classifyStatement(toks, prepared)
		st.markCreated(created)
		if name := createdTable(toks); len(name) > 0 {
			created[name[len(name)-1]] = true
		}
		sc.Statements = append(sc.Statements, st)
		sc.Class = maxClass(sc.Class, st.Class)
		sc.Flags |= st.Flags
	}
	return sc
}

// lex is s's tokens without comments and line ends.
func lex(s sqltext.Statement) []token {
	buf := []rune(s.Text)
	var out []token
	var st sqltext.State
	line, depth := s.Line+1, 0
	for i := 0; ; {
		var t sqltext.Token
		t, st = sqltext.Next(buf, i, len(buf), st)
		if t.Kind == sqltext.KindEnd {
			break
		}
		i = t.End
		raw := string(buf[t.Start:t.End])
		startLine := line
		line += strings.Count(raw, "\n")
		switch t.Kind {
		case sqltext.KindNewline:
			st = st.NextLine()
			continue
		case sqltext.KindComment:
			continue
		}
		tk := token{kind: t.Kind, raw: raw, line: startLine, depth: depth}
		switch t.Kind {
		case sqltext.KindWord:
			tk.word = sqltext.UpperASCII(raw)
		case sqltext.KindQuotedIdent, sqltext.KindString, sqltext.KindDollarString:
			tk.decode('\\')
		case sqltext.KindPunct:
			switch raw {
			case "(", "[":
				depth++
			case ")", "]":
				depth = max(depth-1, 0)
				tk.depth = depth
			}
		}
		out = joinUescape(append(out, tk))
	}
	return out
}

// classifyStatement classifies one statement: its leader, then the floor
// (data-changing keywords) and the functions it calls.
func classifyStatement(toks []token, prepared map[string]Statement) Statement {
	st := Statement{Line: toks[0].line, Class: spec.ClassWrite}
	from := leaderRule(&st, toks, prepared)
	if from >= 0 {
		st.scan(toks[min(from, len(toks)):])
	}
	return st
}

// scan reads a part of the statement that runs now: the floor, the functions
// it calls and the tables it writes.
func (st *Statement) scan(toks []token) {
	floor(st, toks)
	calls(st, toks)
	readWrites(st, toks)
}

// raise lifts st to class c for reason, keeping the first reason that set the
// highest class.
func (st *Statement) raise(c spec.Class, reason string) {
	if rank[c] > rank[st.Class] {
		st.Class, st.Reason = c, reason
	}
}

func at(line int) string { return " (line " + strconv.Itoa(line) + ")" }

// leaderRule sets st's class from its leading keywords (docs/cli.md
// § Safety). It returns the index the floor and the call scan start at, or
// -1 when nothing in the statement runs now (EXPLAIN without ANALYZE,
// PREPARE) or the leader rule already read all of it.
func leaderRule(st *Statement, toks []token, prepared map[string]Statement) int {
	t := toks[0]
	next := func(i int) token {
		if i < len(toks) {
			return toks[i]
		}
		return token{}
	}
	if t.kind != sqltext.KindWord {
		if t.punct("(") {
			st.Class, st.Leader = spec.ClassRead, "(" // (SELECT …) UNION (SELECT …)
			return 0
		}
		st.Leader, st.Reason = t.raw, "not a statement the classifier knows"
		return 0
	}
	st.Leader = t.word
	switch w := t.word; w {
	case "SELECT", "VALUES", "TABLE", "WITH":
		st.Class = spec.ClassRead
		selectInto(st, toks)
		if w == "TABLE" {
			st.Object = objectName(toks, 1)
		}
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		st.Class = spec.ClassWrite
		st.Object = dmlTarget(toks)
	case "CREATE", "ALTER", "DROP":
		return createAlterDrop(st, toks, prepared)
	case "TRUNCATE":
		st.Class, st.Leader, st.Flags = spec.ClassDDL, "TRUNCATE", FlagUncounted
		i := 1
		for next(i).is("TABLE") || next(i).is("ONLY") {
			i++
		}
		st.Object = objectName(toks, i)
	case "VACUUM":
		st.Class, st.Flags = spec.ClassDDL, FlagNotInTransaction
		st.Object = maintTarget(toks, 1)
		return -1
	case "ANALYZE", "ANALYSE":
		st.Class, st.Leader = spec.ClassDDL, "ANALYZE"
		st.Object = maintTarget(toks, 1)
		return -1
	case "CLUSTER":
		st.Class = spec.ClassDDL
		st.Object = maintTarget(toks, 1)
		if st.Object == "" {
			st.Flags = FlagNotInTransaction // every table at once
		}
		return -1
	case "REINDEX":
		reindex(st, toks)
		return -1
	case "REFRESH":
		st.Class, st.Leader = spec.ClassDDL, "REFRESH MATERIALIZED VIEW"
		i := 3
		if next(i).is("CONCURRENTLY") {
			i++
		}
		st.Object = objectName(toks, i)
		return -1
	case "COMMENT":
		st.Class, st.Leader = spec.ClassDDL, "COMMENT ON"
		return -1
	case "IMPORT":
		st.Class, st.Leader = spec.ClassDDL, "IMPORT FOREIGN SCHEMA"
		return -1
	case "GRANT", "REVOKE", "REASSIGN", "SECURITY":
		st.Class = spec.ClassAdmin
		switch w {
		case "REASSIGN":
			st.Leader = "REASSIGN OWNED"
		case "SECURITY":
			st.Leader = "SECURITY LABEL"
		}
		st.Reason = st.Leader + " is administration"
		return -1
	case "CHECKPOINT", "LOAD":
		st.Class, st.Reason = spec.ClassAdmin, w+" is administration"
		return -1
	case "COPY":
		copyStatement(st, toks)
		return -1
	case "CALL":
		st.Class, st.Flags = spec.ClassWrite, FlagExec
		st.Object = objectName(toks, 1)
		st.Reason = "procedure " + st.Object + "'s body is unseen"
		return nameEnd(toks, 1)
	case "DO":
		st.Class, st.Flags = spec.ClassWrite, FlagDynamic
		st.Reason = "a DO block runs code the classifier cannot see"
		return -1
	case "PREPARE":
		if next(1).is("TRANSACTION") {
			st.Class, st.Leader, st.Flags = spec.ClassAdmin, "PREPARE TRANSACTION", FlagTranControl
			st.Reason = "a prepared transaction outlives the session"
			return -1
		}
		// Nothing runs until EXECUTE, which takes the statement's class.
		st.Class, st.Object = spec.ClassRead, next(1).raw
		for i, tk := range toks {
			if tk.depth == 0 && tk.is("AS") && i+1 < len(toks) {
				prepare(prepared, next(1), classifyStatement(toks[i+1:], prepared))
				break
			}
		}
		return -1
	case "EXECUTE":
		st.Object = next(1).raw
		// Its arguments are expressions that run now, whatever it runs.
		if p, ok := prepared[next(1).name()]; ok && !next(1).unread {
			st.Class, st.Flags, st.Reason = p.Class, p.Flags, p.Reason
			for _, w := range p.Writes {
				w.Line = st.Line
				st.Writes = append(st.Writes, w)
			}
			if p.Reason == "" && p.Class != spec.ClassRead {
				st.Reason = "runs " + p.Leader + at(p.Line)
			}
			return 2
		}
		st.Class, st.Flags = spec.ClassWrite, FlagDynamic
		st.Reason = "prepared statement " + st.Object + " is not prepared in the script"
		return 2
	case "EXPLAIN":
		return explain(st, toks, prepared)
	case "DECLARE":
		st.Class = spec.ClassRead // a cursor's query is a SELECT or VALUES
		st.Object = next(1).raw
	case "BEGIN", "START", "COMMIT", "END", "ROLLBACK", "ABORT":
		tranControl(st, toks)
		return -1
	case "SAVEPOINT", "RELEASE":
		st.Class = spec.ClassRead
		return -1
	case "SET":
		setStatement(st, toks)
		return -1
	case "LOCK":
		st.Class, st.Reason = spec.ClassWrite, "LOCK takes table locks writers wait for"
		i := 1
		for next(i).is("TABLE") || next(i).is("ONLY") {
			i++
		}
		st.Object = objectName(toks, i)
		return -1
	case "NOTIFY":
		st.Class = spec.ClassWrite
		return -1
	case "RESET":
		resetStatement(st, toks)
		return -1
	case "SHOW", "FETCH", "MOVE", "CLOSE", "LISTEN", "UNLISTEN", "DEALLOCATE":
		st.Class = spec.ClassRead
		return -1
	case "DISCARD":
		st.Class = spec.ClassRead
		if next(1).is("ALL") {
			st.Flags = FlagNotInTransaction
		}
		return -1
	default:
		st.Reason = "not a statement the classifier knows"
	}
	return 0
}

// prepare records st as what an EXECUTE of name runs. A name prepared twice
// keeps the higher class and both statements' flags and writes: the server
// refuses the second PREPARE unless the first was deallocated.
func prepare(prepared map[string]Statement, name token, st Statement) {
	if name.unread {
		return // an EXECUTE of it finds nothing: write
	}
	key := name.name()
	if old, ok := prepared[key]; ok {
		flags, writes := old.Flags|st.Flags, slices.Concat(old.Writes, st.Writes)
		if rank[old.Class] > rank[st.Class] {
			st = old
		}
		st.Flags, st.Writes = flags, writes
	}
	prepared[key] = st
}

// selectInto makes a SELECT with an INTO at its own level ddl: it creates
// the table. INSERT INTO and MERGE INTO are not it.
func selectInto(st *Statement, toks []token) {
	if i := selectIntoAt(toks); i >= 0 {
		st.Class, st.Leader, st.Object = spec.ClassDDL, "SELECT INTO", objectName(toks, intoTarget(toks, i+1))
		st.Reason = "SELECT … INTO creates a table"
	}
}

// selectIntoAt is the index of a SELECT's own INTO, -1 for none.
func selectIntoAt(toks []token) int {
	for i, tk := range toks {
		if !tk.is("INTO") {
			continue
		}
		for j := i - 1; j >= 0; j-- {
			p := toks[j]
			if p.depth != tk.depth || p.kind != sqltext.KindWord {
				continue
			}
			if p.is("SELECT") {
				return i
			}
			if p.is("INSERT") || p.is("MERGE") {
				break
			}
		}
	}
	return -1
}

// intoTarget skips SELECT INTO's TEMP, TEMPORARY, UNLOGGED and TABLE.
func intoTarget(toks []token, i int) int {
	for i < len(toks) && (toks[i].is("TEMP") || toks[i].is("TEMPORARY") || toks[i].is("UNLOGGED") ||
		toks[i].is("TABLE") || toks[i].is("LOCAL") || toks[i].is("GLOBAL")) {
		i++
	}
	return i
}

// dmlTarget is the table an INSERT INTO, UPDATE, DELETE FROM or MERGE INTO
// names, past ONLY.
func dmlTarget(toks []token) string {
	i := 1
	for i < len(toks) && (toks[i].is("INTO") || toks[i].is("FROM") || toks[i].is("ONLY")) {
		i++
	}
	return objectName(toks, i)
}

// objectName is the dotted name starting at toks[i] as written
// ("sales.orders", `"My T"`), "" when none starts there.
func objectName(toks []token, i int) string {
	end := nameEnd(toks, i)
	if end <= i {
		return ""
	}
	var b strings.Builder
	for _, t := range toks[i:end] {
		b.WriteString(t.raw)
	}
	return b.String()
}

// nameEnd is the index after the dotted name starting at toks[i]; i when
// none starts there.
func nameEnd(toks []token, i int) int {
	j := i
	for j < len(toks) && toks[j].isName() {
		j++
		if j+1 < len(toks) && toks[j].punct(".") && toks[j+1].isName() {
			j++
			continue
		}
		break
	}
	return j
}

// maintTarget is the first table a VACUUM, ANALYZE or CLUSTER names, past
// its options ("(VERBOSE, ANALYZE)", FULL, FREEZE, VERBOSE, ANALYZE).
func maintTarget(toks []token, i int) string {
	if i < len(toks) && toks[i].punct("(") {
		for i < len(toks) && !(toks[i].punct(")") && toks[i].depth == 0) {
			i++
		}
		i++
	}
	for i < len(toks) && (toks[i].is("FULL") || toks[i].is("FREEZE") || toks[i].is("VERBOSE") ||
		toks[i].is("ANALYZE") || toks[i].is("ANALYSE")) {
		i++
	}
	return objectName(toks, i)
}

// reindex classifies REINDEX: ddl, admin for SYSTEM and DATABASE (every
// index of the catalog or the database), and never in a transaction block
// for those or CONCURRENTLY.
func reindex(st *Statement, toks []token) {
	st.Class = spec.ClassDDL
	i := 1
	if i < len(toks) && toks[i].punct("(") {
		for i < len(toks) && !(toks[i].punct(")") && toks[i].depth == 0) {
			if toks[i].is("CONCURRENTLY") {
				st.Flags |= FlagNotInTransaction
			}
			i++
		}
		i++
	}
	if i >= len(toks) {
		return
	}
	kind := toks[i].word
	st.Leader = "REINDEX " + kind
	i++
	if i < len(toks) && toks[i].is("CONCURRENTLY") {
		st.Flags |= FlagNotInTransaction
		i++
	}
	st.Object = objectName(toks, i)
	if kind == "SYSTEM" || kind == "DATABASE" {
		st.Class, st.Reason = spec.ClassAdmin, "REINDEX "+kind+" rebuilds every index of the "+map[string]string{"SYSTEM": "catalog", "DATABASE": "database"}[kind]
		st.Flags |= FlagNotInTransaction
	}
}

// tranControl classifies the transaction statements. ROLLBACK TO SAVEPOINT
// stays inside the transaction and reads; COMMIT/ROLLBACK PREPARED end a
// prepared transaction, administration.
func tranControl(st *Statement, toks []token) {
	n := func(i int) token {
		if i < len(toks) {
			return toks[i]
		}
		return token{}
	}
	if st.Leader == "ROLLBACK" && (n(1).is("TO") || n(2).is("TO")) {
		st.Leader, st.Class = "ROLLBACK TO SAVEPOINT", spec.ClassRead
		return
	}
	if (st.Leader == "COMMIT" || st.Leader == "ROLLBACK") && n(1).is("PREPARED") {
		st.Leader += " PREPARED"
		st.Class, st.Flags = spec.ClassAdmin, FlagTranControl
		st.Reason = "ends a prepared transaction"
		return
	}
	if st.Leader == "START" {
		st.Leader = "START TRANSACTION"
	}
	st.Class, st.Flags = spec.ClassWrite, FlagTranControl
}

// copyStatement classifies COPY: FROM writes the table (STDIN) or reads a
// server file or program (admin); TO reads (STDOUT) or writes a server file
// or runs a program (admin). What it runs is scanned: a COPY (query)'s query,
// a COPY … FROM's WHERE.
func copyStatement(st *Statement, toks []token) {
	st.Class = spec.ClassRead
	i := 1
	if i < len(toks) && toks[i].is("BINARY") { // COPY BINARY t, the form before 7.3
		i++
	}
	name := i
	if i < len(toks) && toks[i].punct("(") {
		st.Object = "(query)"
		i = closing(toks, i) + 1
	} else {
		st.Object = objectName(toks, i)
		i = nameEnd(toks, i)
		if i < len(toks) && toks[i].punct("(") { // a column list
			i = closing(toks, i) + 1
		}
	}
	if i >= len(toks) {
		st.Class, st.Reason = spec.ClassWrite, "not a statement the classifier knows"
		return
	}
	dir := toks[i].word
	var target token
	if i+1 < len(toks) {
		target = toks[i+1]
	}
	switch {
	case dir != "FROM" && dir != "TO":
		st.Class, st.Reason = spec.ClassWrite, "not a statement the classifier knows"
		return
	case target.is("PROGRAM"):
		st.Leader = "COPY " + dir + " PROGRAM"
		st.Class, st.Reason = spec.ClassAdmin, "COPY "+dir+" PROGRAM runs a command on the server"
	case target.kind == sqltext.KindString || target.kind == sqltext.KindDollarString:
		st.Leader = "COPY " + dir
		st.Class, st.Reason = spec.ClassAdmin, "COPY "+dir+" a file reads or writes the server's file system"
	case dir == "FROM":
		st.Leader, st.Class = "COPY FROM", spec.ClassWrite
	default:
		st.Leader = "COPY TO"
	}
	if toks[name].punct("(") {
		st.scan(toks[name:i])
		return
	}
	if dir == "FROM" {
		w := Write{Verb: "COPY FROM", Events: []string{"INSERT"}, Line: st.Line}
		w.setTarget(toks, name)
		st.Writes = []Write{w}
		for j := i; j < len(toks); j++ {
			if toks[j].depth == 0 && toks[j].is("WHERE") {
				st.scan(toks[j:])
				break
			}
		}
	}
}

// explain classifies EXPLAIN: without ANALYZE nothing runs, so it reads
// whatever it explains; EXPLAIN ANALYZE runs the statement and takes its
// class.
func explain(st *Statement, toks []token, prepared map[string]Statement) int {
	st.Class = spec.ClassRead
	i, analyze := 1, false
	if i < len(toks) && toks[i].punct("(") {
		end := closing(toks, i)
		for i++; i < end; i++ {
			// An option's name starts the list or follows a comma; the last
			// ANALYZE counts, as on the server.
			if t := toks[i]; (toks[i-1].punct("(") || toks[i-1].punct(",")) && t.isName() && explainAnalyze(t) {
				analyze = i+1 >= end || !isFalse(toks[i+1])
			}
		}
		i = end + 1
	} else {
		for i < len(toks) && (toks[i].is("ANALYZE") || toks[i].is("ANALYSE") || toks[i].is("VERBOSE")) {
			analyze = analyze || !toks[i].is("VERBOSE")
			i++
		}
	}
	if !analyze || i >= len(toks) {
		return -1
	}
	inner := classifyStatement(toks[i:], prepared)
	st.Leader = "EXPLAIN ANALYZE " + inner.Leader
	st.Class, st.Object, st.Flags, st.Reason = inner.Class, inner.Object, inner.Flags, inner.Reason
	if len(inner.Writes) > 0 {
		st.Flags |= FlagUncounted // the tag is EXPLAIN's
	}
	if inner.Class != spec.ClassRead && inner.Reason == "" {
		st.Reason = "EXPLAIN ANALYZE runs the statement"
	}
	return -1
}

// explainAnalyze reports whether an EXPLAIN option's name is ANALYZE: the
// keyword in either spelling, or a quoted "analyze", exactly. One that cannot
// be read is taken for it.
func explainAnalyze(t token) bool {
	return t.is("ANALYZE") || t.is("ANALYSE") || t.unread || t.kind == sqltext.KindQuotedIdent && t.word == "analyze"
}

// isFalse reports whether an EXPLAIN option's value turns it off: false, off
// or 0, bare or quoted. Anything else is on, or an error.
func isFalse(t token) bool {
	return t.raw == "0" || (t.isName() || t.isLiteral()) && !t.unread &&
		(sqltext.EqualFoldASCII(t.word, "false") || sqltext.EqualFoldASCII(t.word, "off"))
}

// createAlterDrop classifies CREATE, ALTER and DROP by the object type: ddl,
// admin for the objects adminObjects lists, never in a transaction block for
// the forms notInTransaction lists. Little in the statement runs now: a new
// table's column default, an index expression or a view's query runs later.
// What does is scanned: the query of CREATE TABLE … AS and CREATE MATERIALIZED
// VIEW … AS, from the returned index after their AS (-1 for none), and
// runsNow's expressions.
func createAlterDrop(st *Statement, toks []token, prepared map[string]Statement) int {
	verb, typ, i := objectType(toks)
	after := i
	st.Class, st.Leader = spec.ClassDDL, verb
	if typ == "" {
		return -1
	}
	st.Leader = verb + " " + typ
	concurrently := false
	for ; i < len(toks); i++ {
		switch {
		case toks[i].is("CONCURRENTLY"):
			concurrently = true
		case toks[i].is("IF") || toks[i].is("NOT") || toks[i].is("EXISTS"):
		default:
			goto named
		}
	}
named:
	if !unnamedObjects[typ] {
		st.Object = objectName(toks, i)
	}
	if adminObjects[typ] {
		st.Class, st.Reason = spec.ClassAdmin, verb+" "+typ+" is administration"
	}
	if notInTransaction(verb, typ, toks, concurrently) {
		st.Flags |= FlagNotInTransaction
	}
	if uncountedDDL(verb, typ, toks, after) {
		st.Flags |= FlagUncounted
	}
	if rewires(verb, typ, toks, after) {
		st.Flags |= FlagRewires
	}
	if verb == "CREATE" && typ == "SCHEMA" {
		// Its elements may be GRANTs (GRANT is reserved, so never a name).
		for _, t := range toks {
			if t.depth == 0 && t.is("GRANT") {
				st.raise(spec.ClassAdmin, "CREATE SCHEMA's GRANT is administration"+at(t.line))
				break
			}
		}
	}
	for _, part := range runsNow(verb, typ, toks, after) {
		calls(st, part)
	}
	if verb == "CREATE" && (typ == "TABLE" || typ == "MATERIALIZED VIEW") {
		for j := i; j < len(toks); j++ {
			if toks[j].depth != 0 || !toks[j].is("AS") {
				continue
			}
			if j+1 < len(toks) && toks[j+1].is("EXECUTE") {
				run := classifyStatement(toks[j+1:], prepared)
				st.raise(run.Class, run.Reason)
				st.Flags |= run.Flags
				return -1
			}
			return j + 1
		}
	}
	return -1
}

// runsNow is the parts of a CREATE or ALTER whose expressions the server
// evaluates at once: for ALTER TABLE a column or constraint added (its
// DEFAULT, stored expression or CHECK, over the rows there are), a column's
// new type (USING) or expression and an attached partition's bounds, a new
// partition's bounds, and a CHECK added to a domain. ALTER … SET DEFAULT is
// not one.
func runsNow(verb, typ string, toks []token, at int) (parts [][]token) {
	switch {
	case verb == "ALTER" && typ == "TABLE":
		for _, a := range tableActions(toks, at) {
			if len(a) > 0 && (a[0].is("ADD") || a[0].is("ATTACH") || a[0].is("ALTER") && rewritesColumn(a)) {
				parts = append(parts, a)
			}
		}
	case verb == "ALTER" && typ == "DOMAIN":
		for i := at; i < len(toks); i++ {
			if toks[i].is("ADD") {
				return [][]token{toks[i:]}
			}
		}
	case verb == "CREATE" && (typ == "TABLE" || typ == "FOREIGN TABLE"):
		for i := at; i+1 < len(toks); i++ {
			if toks[i].depth == 0 && toks[i].is("FOR") && toks[i+1].is("VALUES") {
				return [][]token{toks[i:]}
			}
		}
	}
	return parts
}

// objectType is sqltext.ObjectType over toks.
func objectType(toks []token) (verb, typ string, i int) {
	return sqltext.ObjectType(func(i int) string {
		if i < len(toks) && toks[i].kind == sqltext.KindWord {
			return toks[i].word
		}
		return ""
	})
}

// notInTransaction reports whether the CREATE/ALTER/DROP form is one
// PostgreSQL refuses inside a transaction block (checked on pg15 and pg18).
func notInTransaction(verb, typ string, toks []token, concurrently bool) bool {
	has := func(w string) bool {
		for _, t := range toks {
			if t.is(w) {
				return true
			}
		}
		return false
	}
	switch {
	case typ == "DATABASE":
		return verb != "ALTER" || has("TABLESPACE")
	case typ == "TABLESPACE":
		return verb != "ALTER"
	case typ == "SYSTEM":
		return true
	case typ == "SUBSCRIPTION":
		// CREATE makes a slot, DROP drops it, REFRESH copies: each by default.
		return verb != "ALTER" || has("REFRESH")
	case typ == "INDEX":
		return concurrently || has("CONCURRENTLY")
	}
	return false
}

// floor raises a reading statement for a data-changing keyword anywhere in
// it: a WITH's INSERT, a COPY (query)'s DELETE … RETURNING, SELECT … FOR
// UPDATE's row locks. A keyword is an unreserved word in PostgreSQL, so a
// column of that name raises the statement too: fail closed.
func floor(st *Statement, toks []token) {
	for i, tk := range toks {
		if tk.kind != sqltext.KindWord {
			continue
		}
		switch tk.word {
		case "INSERT", "UPDATE", "DELETE", "MERGE":
			if i > 0 && toks[i-1].is("ON") {
				continue // ON UPDATE / ON DELETE of a foreign key
			}
			if i > 0 && (toks[i-1].is("FOR") || toks[i-1].is("KEY")) {
				st.raise(spec.ClassWrite, "FOR "+tk.word+" locks rows"+at(tk.line))
				continue
			}
			st.raise(spec.ClassWrite, "keyword "+tk.word+at(tk.line))
		case "SHARE":
			if i > 0 && (toks[i-1].is("FOR") || toks[i-1].is("KEY")) {
				st.raise(spec.ClassWrite, "FOR SHARE locks rows"+at(tk.line))
			}
		}
	}
}
