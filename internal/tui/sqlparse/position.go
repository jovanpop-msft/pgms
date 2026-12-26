package sqlparse

import "math"

// position.go answers what a query's names mean at one offset within it: a
// relation of the statement is not readable everywhere in it. Checked on pg15
// and pg18:
//
//   - an INSERT's target is out of scope in the query it inserts from;
//   - "excluded" is in scope from DO UPDATE SET up to RETURNING, not in the
//     conflict target nor in RETURNING;
//   - a function's arguments in FROM see the items before it, never itself or
//     an UPDATE's, DELETE's or MERGE's target; a LATERAL query sees the same;
//   - any other query in FROM, and one in WITH, sees only what the queries
//     around this one offer it;
//   - a MERGE's WHEN NOT MATCHED sees the source alone, its BY SOURCE (17) the
//     target alone, both in the condition and in the action;
//   - the left of a SET's '=' and an INSERT's column list take the target's
//     columns alone;
//   - a join's USING list takes the names both its sides have;
//   - a join's ON reads its own two sides, not the FROM items before them.

// span bounds a parenthesised group by the rune offsets of its '(' and ')',
// or one part of a statement. The zero span holds nothing.
type span struct{ start, end int }

// openEnd is the end of a group no ')' closes yet: a cursor anywhere after its
// '(' is inside it.
const openEnd = math.MaxInt

func (s span) contains(off int) bool { return off > s.start && off <= s.end }

// argSpan is the argument list of a function in FROM.
type argSpan struct {
	span
	refs int // how many of the query's From items precede the function
}

// JoinSides is the relations a join joins: what its USING list chooses from
// and its ON condition relates.
type JoinSides struct {
	Left, Right []FromRef
}

// usingSpan is a join's USING list.
type usingSpan struct {
	span
	sides  JoinSides
	merged MergedJoin
}

// onClause is a join's ON, known by its offset.
type onClause struct {
	at    int
	sides JoinSides
}

// mergeArm is one WHEN clause of a MERGE, up to the next or RETURNING, and
// which side it cannot read.
type mergeArm struct {
	span
	noTarget, noSource bool
}

// mergeArmAt reads the WHEN [NOT] MATCHED [BY SOURCE | BY TARGET] at toks[i].
func mergeArmAt(toks []Token, i int) (arm mergeArm, ok bool) {
	arm.span = span{toks[i].Start, openEnd}
	i++
	not := i < len(toks) && toks[i].Kind == TokenKeyword && toks[i].Text == "NOT"
	if not {
		i++
	}
	if i >= len(toks) || !identFold(toks[i], "matched") {
		return arm, false
	}
	if not {
		arm.noSource = i+2 < len(toks) && toks[i+1].Kind == TokenKeyword && toks[i+1].Text == "BY" && identFold(toks[i+2], "source")
		arm.noTarget = !arm.noSource
	}
	return arm, true
}

// endArm ends the MERGE's WHEN clause still open, if any, at off.
func (q *Query) endArm(off int) {
	if n := len(q.arms); n > 0 && q.arms[n-1].end == openEnd {
		q.arms[n-1].end = off
	}
}

// refsAt is the relations an expression at off, in q's own text or a subquery
// starting there, can read.
func (q *Query) refsAt(off int) []FromRef {
	for _, a := range q.args {
		if !a.contains(off) {
			continue
		}
		return q.refsBefore(a.refs)
	}
	for _, a := range q.arms {
		switch {
		case !a.contains(off):
		case a.noTarget:
			return q.refsBefore(len(q.From))
		case a.noSource:
			return q.From[q.Target : q.Target+1]
		}
	}
	if q.conflictUpdate.contains(off) && q.Target >= 0 {
		ex := q.From[q.Target]
		ex.Alias, ex.ColumnAliases = "excluded", nil
		return append(append([]FromRef{}, q.From...), ex)
	}
	return q.From
}

// refsBefore is the relations the FROM item at n can read: those before it,
// less the target.
func (q *Query) refsBefore(n int) []FromRef {
	var refs []FromRef
	for i, r := range q.From[:n] {
		if i != q.Target {
			refs = append(refs, r)
		}
	}
	return refs
}

func (q *Query) inArgs(off int) bool {
	for _, a := range q.args {
		if a.contains(off) {
			return true
		}
	}
	return false
}

// joinAt is the sides of the join whose USING list holds off, or nil.
func (q *Query) joinAt(off int) *JoinSides {
	for i := range q.joinUsing {
		if q.joinUsing[i].contains(off) {
			return &q.joinUsing[i].sides
		}
	}
	return nil
}

// onAt is the sides of the join whose ON ends tokens (q's, up to the cursor),
// parentheses opened after it aside, or nil.
func (q *Query) onAt(tokens []Token) *JoinSides {
	n := len(tokens)
	for n > 0 && tokens[n-1].Kind == TokenParenOpen {
		n--
	}
	if n == 0 {
		return nil
	}
	for i := range q.joinOn {
		if q.joinOn[i].at == tokens[n-1].Start {
			return &q.joinOn[i].sides
		}
	}
	return nil
}

// inWindow reports whether tokens (a query's, up to the cursor) end inside a
// definition of its WINDOW clause: "WINDOW w AS (ORDER BY |".
func inWindow(tokens []Token) bool {
	i := firstOpen(tokens)
	return i > 0 && tokens[i-1].Kind == TokenKeyword && tokens[i-1].Text == "AS" && topLevel(tokens[:i], "window") >= 0
}

// assignsTo reports whether tokens (a query's, up to the cursor) end where a
// SET names the column to assign: after SET or a comma between assignments,
// with no '=' yet, "SET (a, b" included.
func assignsTo(tokens []Token) bool {
	inSet, left := false, false
	depth := 0 // of parentheses and of an array's or subscript's brackets
	for i, t := range tokens {
		switch t.Kind {
		case TokenParenOpen:
			depth++
		case TokenParenClose:
			depth = max(depth-1, 0)
		case TokenComma:
			if depth == 0 {
				left = inSet
			}
		case TokenOther:
			switch t.Text {
			case "[":
				depth++
			case "]":
				depth = max(depth-1, 0)
			}
			left = false
		case TokenArrow:
			left = false
		case TokenKeyword:
			if depth != 0 {
				continue
			}
			switch t.Text {
			case "SET":
				inSet, left = true, true
			case "FROM":
				if !IsDistinctFrom(tokens, i) {
					inSet, left = false, false
				}
			case "WHERE", "RETURNING":
				inSet, left = false, false
			}
		}
	}
	return left
}
