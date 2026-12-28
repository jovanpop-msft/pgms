package explain

import (
	"strings"
	"unicode"

	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/sqltext"
)

// index_seed.go reads, out of a plan node's conditions, the columns an index
// for it would start from: What-If Index's first draft, which the user edits.
// It proposes nothing by itself.

// scanConditions are the keys of a scan's own conditions, joinConditions
// those of the joins above it.
var (
	scanConditions = []string{"Index Cond", "Recheck Cond", "Filter", "Order By"}
	joinConditions = []string{"Hash Cond", "Merge Cond", "Join Filter"}
)

// Scanned is the node that names the table n reads: n itself, or for a
// Bitmap Index Scan the Bitmap Heap Scan above it. nil for a node that reads
// no table.
func (n *Node) Scanned() *Node {
	for ; n != nil; n = n.Parent {
		if n.RelationName != "" {
			return n
		}
		if n.NodeType != "Bitmap Index Scan" && n.NodeType != "BitmapAnd" && n.NodeType != "BitmapOr" {
			return nil
		}
	}
	return nil
}

// ConditionColumns returns the columns of the table n reads (Scanned) that
// its conditions name, those compared with = first and otherwise in the
// order EXPLAIN writes them; for a scan with no condition, those the joins
// above it compare. Stored names, each once.
func (n *Node) ConditionColumns() []string {
	scan := n.Scanned()
	if scan == nil {
		return nil
	}
	var c columnList
	var own func(n *Node)
	own = func(n *Node) {
		for _, key := range scanConditions {
			c.read(n.condition(key), scan.Alias, false)
		}
		for _, child := range n.Children {
			if child.Scanned() == scan {
				own(child)
			}
		}
	}
	own(scan)
	if len(c.equal)+len(c.other) == 0 {
		for up := scan.Parent; up != nil; up = up.Parent {
			for _, key := range joinConditions {
				c.read(up.condition(key), scan.Alias, true)
			}
		}
	}
	for _, name := range c.other {
		c.equal = appendNew(c.equal, name)
	}
	return c.equal
}

// condition is the expression EXPLAIN reported under key, "" for none.
func (n *Node) condition(key string) string {
	v, _ := n.Properties.Get(key)
	s, _ := v.(string)
	return s
}

// columnList gathers column names, those compared with = apart.
type columnList struct{ equal, other []string }

func appendNew(list []string, name string) []string {
	for _, have := range list {
		if have == name {
			return list
		}
	}
	return append(list, name)
}

// read adds the columns of expr, a condition as the server deparses it, that
// belong to alias. The deparser writes keywords in capitals and quotes a name
// that has any, so a bare word in lower case is a name; it is a column unless
// it is a type (after "::"), a function (before "("), an EXTRACT's field, an
// alias (after AS) or true or false. A column of another relation is always
// qualified, and so in a join is one of alias (qualified); in a scan it stands
// bare.
func (c *columnList) read(expr, alias string, qualified bool) {
	buf := []rune(expr)
	var toks []sqltext.Token
	var st sqltext.State
	for i := 0; ; {
		var t sqltext.Token
		t, st = sqltext.Next(buf, i, len(buf), st)
		if t.Kind == sqltext.KindEnd {
			break
		}
		i = t.End
		toks = append(toks, t)
	}
	text := func(i int) string {
		if i < 0 || i >= len(toks) {
			return ""
		}
		return string(buf[toks[i].Start:toks[i].End])
	}
	isName := func(i int) bool {
		if i < 0 || i >= len(toks) {
			return false
		}
		return toks[i].Kind == sqltext.KindQuotedIdent ||
			toks[i].Kind == sqltext.KindWord && !strings.ContainsFunc(text(i), unicode.IsUpper)
	}

	// One comparison at a time: AND and OR part them.
	for from := 0; from < len(toks); {
		to := from
		for to < len(toks) && text(to) != "AND" && text(to) != "OR" {
			to++
		}
		var names []string
		equal := false
		for i := from; i < to; i++ {
			if text(i) == "=" && !isOperatorRune(text(i-1)) && !isOperatorRune(text(i+1)) {
				equal = true
			}
			if text(i) == ":" && text(i+1) == ":" {
				i = typeEnd(i+2, isName, text) - 1
				continue
			}
			if text(i) == "COLLATE" {
				i++ // the collation's name
				for text(i+1) == "." {
					i += 2
				}
				continue
			}
			if !isName(i) || text(i-1) == "." || text(i-1) == "AS" || text(i-1) == "(" && text(i-2) == "EXTRACT" {
				continue
			}
			name := i
			if text(i+1) == "." {
				if name = i + 2; !isName(name) || pgsql.UnquoteIdent(text(i)) != alias || text(name+1) == "." {
					continue
				}
			} else if qualified {
				continue
			}
			if text(name+1) == "(" || text(name) == "true" || text(name) == "false" || text(name) == "hashed" {
				continue
			}
			names = append(names, pgsql.UnquoteIdent(text(name)))
		}
		for _, name := range names {
			if equal {
				c.equal = appendNew(c.equal, name)
			} else {
				c.other = appendNew(c.other, name)
			}
		}
		from = to + 1
	}
}

// isOperatorRune reports a token that, beside a '=', makes another operator
// of it: <=, >=, !=, ~=.
func isOperatorRune(s string) bool {
	return len(s) == 1 && strings.Contains("<>!=~*@#%^&|?+-/`", s)
}

// typeEnd is the index of the token after the type name starting at i, as
// format_type writes one: a name, qualified or of several words (character
// varying, timestamp(3) without time zone), a modifier, array brackets.
func typeEnd(i int, isName func(int) bool, text func(int) string) int {
	for isName(i) {
		i++
		if text(i) == "." {
			i++
			continue
		}
		if text(i) == "(" {
			for text(i) != ")" && text(i) != "" {
				i++
			}
			i++
		}
	}
	for text(i) == "[" || text(i) == "]" {
		i++
	}
	return i
}
