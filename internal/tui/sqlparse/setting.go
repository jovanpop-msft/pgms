package sqlparse

import "strings"

// setting.go reads the statements that set, show and reset a configuration
// parameter: SET, SHOW, RESET, and ALTER SYSTEM, DATABASE and ROLE's SET and
// RESET.

// SettingPlace is what a position of such a statement takes.
type SettingPlace uint8

const (
	SettingNothing SettingPlace = iota // a snapshot, what follows a value
	SettingWords                       // only Keywords
	SettingName                        // a parameter Use takes
	SettingValue                       // a value of the parameter Name
)

// SettingUse is what a statement does with a parameter: the server refuses
// some to each but SHOW.
type SettingUse uint8

const (
	SettingShow   SettingUse = iota
	SettingSet               // SET, and what a database or role stores for a session's start
	SettingReset             // the same ones' RESET
	SettingSystem            // ALTER SYSTEM's, either
)

// Setting is a position of a statement about a configuration parameter.
type Setting struct {
	Place SettingPlace
	Use   SettingUse
	// Name is the parameter a value is for, as FoldIdent reads each part.
	Name string
	// Keywords are the words that may be typed here instead.
	Keywords []string
}

// SettingAt reads tokens, a statement's up to the name being typed. ok is false
// in any other statement, in an ALTER ahead of its SET or RESET, and where a SET
// names a role (DDLAt).
func SettingAt(tokens []Token) (s Setting, ok bool) {
	toks := unqualified(tokens)
	if len(toks) == 0 {
		return s, false
	}
	r := &ddlReader{toks: toks, i: 1}
	switch ddlWord(toks[0]) {
	case "set":
		if _, ok := (&ddlReader{toks: toks, i: 1}).sessionRole(); ok {
			return s, false
		}
		words := []string{"LOCAL", "SESSION", "TIME ZONE", "ROLE", "SESSION AUTHORIZATION", "TRANSACTION", "CONSTRAINTS"}
		switch {
		case r.skip("local"):
			words = []string{"TIME ZONE", "ROLE", "SESSION AUTHORIZATION"}
		case r.skip("session"):
			words = []string{"TIME ZONE", "ROLE", "AUTHORIZATION", "SESSION AUTHORIZATION", "CHARACTERISTICS AS TRANSACTION"}
		}
		return r.assignment(SettingSet, words), true
	case "show":
		return r.settingName(SettingShow, "ALL", "TIME ZONE", "SESSION AUTHORIZATION", "TRANSACTION ISOLATION LEVEL"), true
	case "reset":
		return r.settingName(SettingReset, "ALL", "TIME ZONE", "ROLE", "SESSION AUTHORIZATION"), true
	case "alter":
		return r.alterSetting()
	}
	return s, false
}

// alterSetting reads an ALTER SYSTEM, DATABASE, ROLE or USER.
func (r *ddlReader) alterSetting() (Setting, bool) {
	set, reset, words := SettingSet, SettingReset, []string{"TIME ZONE"}
	switch {
	case r.skip("system"):
		if r.done() {
			return Setting{Place: SettingWords, Keywords: []string{"SET", "RESET"}}, true
		}
		set, reset = SettingSystem, SettingSystem
	case r.skip("database"):
		r.i++ // its name
		if startsWith(r.rest(), "set", "tablespace") {
			return Setting{}, false // DDLAt's
		}
		words = append(words, "TABLESPACE")
	case r.skip("role"), r.skip("user"):
		r.i++ // its name, or ALL
		if r.skip("in", "database") {
			r.i++
		}
	default:
		return Setting{}, false
	}
	switch {
	case r.done():
	case r.skip("set"):
		return r.assignment(set, words), true
	case r.skip("reset"):
		return r.settingName(reset, "ALL", "TIME ZONE"), true
	}
	return Setting{}, false
}

// settingName is a parameter's name with nothing after it.
func (r *ddlReader) settingName(use SettingUse, words ...string) Setting {
	if r.done() {
		return Setting{Place: SettingName, Use: use, Keywords: words}
	}
	return Setting{}
}

// assignment reads "name = value" from the name on; words may stand for the
// name.
func (r *ddlReader) assignment(use SettingUse, words []string) Setting {
	if r.done() {
		return Setting{Place: SettingName, Use: use, Keywords: words}
	}
	switch ddlWord(r.toks[r.i]) {
	case "time":
		switch r.i++; {
		case r.done():
			return Setting{Place: SettingWords, Keywords: []string{"ZONE"}}
		case r.skip("zone") && r.done():
			return Setting{Place: SettingWords, Keywords: []string{"LOCAL", "DEFAULT"}}
		}
		return Setting{}
	case "transaction", "characteristics":
		return r.setTransaction()
	case "role", "session", "authorization", "constraints",
		"schema", "names", "catalog", "xml":
		return Setting{} // not a parameter's name, or one with a syntax of its own
	}
	if r.toks[r.i].Kind != TokenIdent {
		return Setting{}
	}
	parts, next := multipartName(r.toks, r.i)
	r.i = next
	if r.done() {
		words := []string{"TO"}
		if use == SettingSet && ddlWord(r.toks[0]) == "alter" {
			words = append(words, "FROM CURRENT")
		}
		return Setting{Place: SettingWords, Keywords: words}
	}
	// "=" is a TokenOther, as any operator: no other can follow.
	if t := r.toks[r.i]; t.Kind != TokenOther && ddlWord(t) != "to" {
		return Setting{}
	}
	if r.i++; !r.done() {
		return Setting{}
	}
	return Setting{Place: SettingValue, Use: use, Name: strings.Join(parts, "."), Keywords: []string{"DEFAULT"}}
}

// setTransaction reads SET TRANSACTION and SET SESSION CHARACTERISTICS AS
// TRANSACTION from that word on. A snapshot is the first's alone, and refused
// after LOCAL.
func (r *ddlReader) setTransaction() Setting {
	if ddlWord(r.toks[0]) != "set" {
		return Setting{} // no default of a database or role
	}
	snapshot := r.i == 1
	switch {
	case r.skip("transaction"), r.skip("characteristics", "as", "transaction"):
	case r.skip("characteristics", "as") && r.done():
		return Setting{Place: SettingWords, Keywords: []string{"TRANSACTION"}}
	case r.skip("characteristics") && r.done():
		return Setting{Place: SettingWords, Keywords: []string{"AS TRANSACTION"}}
	default:
		return Setting{}
	}
	snapshot = snapshot && r.done()
	words, _, ok := r.transactionModes()
	if !ok || len(words) == 0 {
		return Setting{}
	}
	if snapshot {
		words = append(words, "SNAPSHOT")
	}
	return Setting{Place: SettingWords, Keywords: words}
}

// leadsSetting reports whether toks are a statement SettingAt reads. No
// keyword that starts a statement can be a part of one.
func leadsSetting(toks []Token) bool {
	switch {
	case startsWith(toks, "set"), startsWith(toks, "show"), startsWith(toks, "reset"),
		startsWith(toks, "alter", "system"), startsWith(toks, "alter", "database"), startsWith(toks, "alter", "role"):
		return true
	}
	return startsWith(toks, "alter", "user") && !startsWith(toks, "alter", "user", "mapping")
}
