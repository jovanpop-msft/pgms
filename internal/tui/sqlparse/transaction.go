package sqlparse

import "slices"

// transaction.go reads the modes of a transaction: BEGIN's, START
// TRANSACTION's and SET TRANSACTION's. Checked on pg15 and pg19: a comma
// between two is optional, one may not lead or end the list.

// transactionModes are the modes by what each sets; the words of one kind
// exclude each other.
var transactionModes = [][]string{
	{"ISOLATION LEVEL"},
	{"READ ONLY", "READ WRITE"},
	{"DEFERRABLE", "NOT DEFERRABLE"},
}

// TransactionModesAt reads tokens, a statement's up to the word being typed, as
// a BEGIN or START TRANSACTION: the words that may come next. whole reports that
// the statement may end there instead. ok is false in any other statement.
func TransactionModesAt(tokens []Token) (words []string, whole, ok bool) {
	r := &ddlReader{toks: tokens}
	switch {
	case r.skip("begin"):
		if r.done() {
			return append([]string{"TRANSACTION", "WORK"}, modeWords(nil)...), true, true
		}
		if !r.skip("transaction") {
			r.skip("work")
		}
	case r.skip("start"):
		if r.done() {
			return []string{"TRANSACTION"}, false, true
		}
		if !r.skip("transaction") {
			return nil, false, false
		}
	default:
		return nil, false, false
	}
	return r.transactionModes()
}

// transactionModes is the words that may follow the list of modes the rest of
// the tokens are. ok is false where they are not one.
func (r *ddlReader) transactionModes() (words []string, whole, ok bool) {
	set := make([]bool, len(transactionModes))
	whole = true
	for first := true; !r.done(); first = false {
		if !first && r.toks[r.i].Kind == TokenComma {
			if r.i++; r.done() {
				return modeWords(set), false, true
			}
		}
		switch {
		case r.skip("isolation"):
			set[0] = true
			if r.done() {
				return []string{"LEVEL"}, false, true
			}
			if !r.skip("level") {
				return nil, false, false
			}
			switch {
			case r.done():
				return []string{"SERIALIZABLE", "REPEATABLE READ", "READ COMMITTED", "READ UNCOMMITTED"}, false, true
			case r.skip("serializable"), r.skip("repeatable", "read"),
				r.skip("read", "committed"), r.skip("read", "uncommitted"):
			case r.skip("repeatable") && r.done():
				return []string{"READ"}, false, true
			case r.skip("read") && r.done():
				return []string{"COMMITTED", "UNCOMMITTED"}, false, true
			default:
				return nil, false, false
			}
		case r.skip("read", "only"), r.skip("read", "write"):
			set[1] = true
		case r.skip("read") && r.done():
			return []string{"ONLY", "WRITE"}, false, true
		case r.skip("deferrable"), r.skip("not", "deferrable"):
			set[2] = true
		case r.skip("not") && r.done():
			return []string{"DEFERRABLE"}, false, true
		default:
			return nil, false, false
		}
	}
	return modeWords(set), true, true
}

// modeWords is the modes of the kinds not in set, which may be nil.
func modeWords(set []bool) []string {
	var words []string
	for i, mode := range transactionModes {
		if set == nil || !set[i] {
			words = slices.Concat(words, mode)
		}
	}
	return words
}
