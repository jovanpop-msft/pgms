package sqlparse

import "strings"

// ddl_names.go is what a statement takes where it names an object no query
// does: an index, a sequence, a trigger, a role, a database, a tablespace, an
// extension or an index's access method. ddl.go reads the statements; here are
// the places of a role, which many of them have, and what may follow each kind.
// Checked on pg15 to pg19.

// DDLUse is what a statement does with an object it names: the server refuses
// some to each but DDLNamed, whatever the role's rights.
type DDLUse uint16

const (
	DDLNamed      DDLUse = 0         // COMMENT, GRANT ... ON, REINDEX, OWNER TO, SET ROLE
	DDLDropped    DDLUse = 1 << iota // DROP
	DDLAltered                       // ALTER
	DDLMember                        // GRANT role TO role, either side; CREATE ROLE's IN ROLE, ROLE, ADMIN
	DDLOwned                         // DROP OWNED BY, REASSIGN OWNED BY
	DDLStored                        // SET TABLESPACE and the like: relations go there
	DDLCurrent                       // REINDEX DATABASE: the database connected to
	DDLClusterBy                     // CLUSTER t USING, REPACK t USING INDEX
	DDLClusterOn                     // ALTER TABLE t CLUSTER ON
	DDLIdentity                      // ALTER TABLE t REPLICA IDENTITY USING INDEX
	DDLUnique                        // ALTER TABLE t ADD UNIQUE USING INDEX
	DDLPrimaryKey                    // ALTER TABLE t ADD PRIMARY KEY USING INDEX
)

var (
	ddlRoleWords    = []string{"CURRENT_USER", "SESSION_USER", "CURRENT_ROLE"}
	ddlGranteeWords = append([]string{"PUBLIC"}, ddlRoleWords...)
	// The privileges GRANT and REVOKE lead with, beside the roles they take there.
	ddlPrivileges = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER", "MAINTAIN", "USAGE", "CREATE",
		"CONNECT", "TEMPORARY", "EXECUTE", "SET", "ALTER SYSTEM", "ALL PRIVILEGES"}
)

// ddlSingle are the kinds a DROP names one of.
const ddlSingle = DDLDatabase | DDLTablespace

// ddlDropTails is what may follow a DROP's names where CASCADE may not.
var ddlDropTails = map[DDLKind][]string{DDLRole: nil, DDLTablespace: nil, DDLDatabase: {"WITH (FORCE)"}}

// ddlAlterTails is what may follow an ALTER's name.
var ddlAlterTails = map[DDLKind][]string{
	DDLIndex: {"RENAME TO", "SET", "RESET", "SET TABLESPACE", "ATTACH PARTITION", "ALTER COLUMN", "DEPENDS ON EXTENSION"},
	DDLSequence: {"RESTART", "RESTART WITH", "INCREMENT BY", "START WITH", "MINVALUE", "NO MINVALUE", "MAXVALUE", "NO MAXVALUE", "CACHE",
		"CYCLE", "NO CYCLE", "AS", "OWNED BY", "OWNER TO", "RENAME TO", "SET SCHEMA", "SET LOGGED", "SET UNLOGGED"},
	DDLRole: {"WITH", "SUPERUSER", "NOSUPERUSER", "CREATEDB", "NOCREATEDB", "CREATEROLE", "NOCREATEROLE", "INHERIT", "NOINHERIT", "LOGIN",
		"NOLOGIN", "REPLICATION", "NOREPLICATION", "BYPASSRLS", "NOBYPASSRLS", "CONNECTION LIMIT", "PASSWORD", "VALID UNTIL",
		"RENAME TO", "IN DATABASE", "SET", "RESET"},
	DDLDatabase: {"WITH", "ALLOW_CONNECTIONS", "CONNECTION LIMIT", "IS_TEMPLATE", "RENAME TO", "OWNER TO", "SET TABLESPACE", "SET", "RESET",
		"REFRESH COLLATION VERSION"},
	DDLTablespace: {"RENAME TO", "OWNER TO", "SET", "RESET"},
	DDLExtension:  {"UPDATE", "UPDATE TO", "SET SCHEMA", "ADD", "DROP"},
}

// roles reads a list of roles from the front, tail being what may follow it.
func (r *ddlReader) roles(use DDLUse, words, tail []string) DDL {
	d, _ := r.list(DDL{Kinds: DDLRole, Use: use, Keywords: words}, tail...)
	return d
}

// role is roles for a place that takes one.
func (r *ddlReader) role(tail ...string) DDL { return r.roleOr(ddlRoleWords, tail...) }

// roleOr is role where words, not CURRENT_USER and the like, may stand for the
// name.
func (r *ddlReader) roleOr(words []string, tail ...string) DDL {
	d := r.roles(DDLNamed, words, tail)
	if topLevelComma(r.toks) {
		return DDL{}
	}
	return d
}

// sessionRole reads a SET ROLE or SET SESSION AUTHORIZATION, LOCAL or SESSION
// ahead of either. ok is false in any other SET.
func (r *ddlReader) sessionRole() (DDL, bool) {
	switch {
	case r.skip("session", "authorization"), r.skip("local", "session", "authorization"), r.skip("session", "session", "authorization"):
		return r.roleOr([]string{"DEFAULT"}), true
	case r.skip("role"), r.skip("local", "role"), r.skip("session", "role"):
		// It is a parameter too: SET role = r.
		if !r.done() && (r.toks[r.i].Kind == TokenOther || ddlWord(r.toks[r.i]) == "to") {
			r.i++
		}
		return r.roleOr([]string{"NONE"}), true
	}
	return DDL{}, false
}

// createRole reads a CREATE of what has an owner or members, past CREATE. ok is
// false but where it names a role.
func (r *ddlReader) createRole() (DDL, bool) {
	switch {
	case r.skip("schema"):
		r.skip("if", "not", "exists")
		if !r.skip("authorization") && (r.name() == nil || !r.skip("authorization")) {
			return DDL{}, false
		}
		if len(r.rest()) > 1 {
			return DDL{}, false // the statements of its objects
		}
		return r.role(), true
	case r.skip("tablespace"):
		if r.name() == nil || !r.skip("owner") {
			return DDL{}, false
		}
		return r.role("LOCATION"), true
	case r.skip("database"):
		if r.name() == nil {
			return DDL{}, false
		}
		r.skip("with")
		for !r.done() { // name [=] value
			owner := r.skip("owner")
			if !owner && !r.skip("connection", "limit") {
				r.i++
			}
			if !r.done() && r.toks[r.i].Kind == TokenOther {
				r.i++
			}
			if owner && r.done() {
				return r.roleOr([]string{"DEFAULT"}), true
			}
			r.i++
		}
	case startsWith(r.rest(), "user", "mapping"):
	case r.skip("role"), r.skip("user"), r.skip("group"):
		if r.name() == nil {
			return DDL{}, false
		}
		for !r.done() {
			if !r.skip("in", "role") && !r.skip("in", "group") && !r.skip("role") && !r.skip("user") && !r.skip("admin") {
				r.i++
				continue
			}
			if d, _, ok := r.names(DDL{Kinds: DDLRole, Use: DDLMember, Keywords: ddlRoleWords}, nil); ok {
				return d, true
			}
		}
	}
	return DDL{}, false
}

// topLevelComma reports a comma outside parentheses.
func topLevelComma(toks []Token) bool {
	parts, _ := splitArgs(toks)
	return len(parts) > 1
}

// newOwner reads an ALTER's OWNER TO, its last action. ok is false in any other
// action.
func (r *ddlReader) newOwner() (DDL, bool) {
	parts, _ := splitArgs(r.toks)
	act := parts[len(parts)-1]
	to := topLevel(act, "to")
	if to < 1 || ddlWord(act[to-1]) != "owner" {
		return DDL{}, false
	}
	if to > 1 {
		switch ddlWord(act[to-2]) { // a column, constraint or attribute called owner
		case "rename", "column", "constraint", "attribute":
			return DDL{}, false
		}
	}
	return (&ddlReader{toks: act, i: to + 1}).role(), true
}

// grantee reads the roles a GRANT or REVOKE is for, and its GRANTED BY's. member
// says that it is a role that is granted. ok is false ahead of them.
func (r *ddlReader) grantee(member bool) (DDL, bool) {
	revoke := ddlWord(r.toks[0]) == "revoke"
	word := "to"
	if revoke {
		word = "from"
	}
	to := topLevel(r.toks, word)
	if to < 0 {
		return DDL{}, false
	}
	if by := topLevel(r.toks, "by"); by > to && ddlWord(r.toks[by-1]) == "granted" {
		r.i = by + 1
		return r.role(), true
	}
	use, words, tail := DDLNamed, ddlGranteeWords, []string{"WITH GRANT OPTION", "GRANTED BY"}
	if member {
		words, tail = ddlRoleWords, []string{"WITH ADMIN OPTION", "GRANTED BY"}
		if !revoke {
			use = DDLMember
		}
	}
	if revoke {
		tail = []string{"GRANTED BY", "CASCADE", "RESTRICT"}
	}
	r.i = to + 1
	r.skip("group") // noise
	return r.roles(use, words, tail), true
}

// granted reads a GRANT or REVOKE ahead of its ON and TO: privileges, or roles.
func (r *ddlReader) granted() DDL {
	last := r.toks[len(r.toks)-1]
	revoke := ddlWord(r.toks[0]) == "revoke"
	switch {
	case firstOpen(r.toks) >= 0:
		return DDL{}
	case len(r.toks) > 1 && last.Kind != TokenComma && !endsWith(r.toks, "option", "for"):
		if revoke {
			return DDL{Keywords: []string{"ON", "FROM"}}
		}
		return DDL{Keywords: []string{"ON", "TO"}}
	}
	d := DDL{Place: DDLObject, Kinds: DDLRole, Keywords: ddlPrivileges}
	switch {
	case !revoke:
		d.Use = DDLMember
	case len(r.toks) == 1:
		d.Keywords = append([]string{"GRANT OPTION FOR", "ADMIN OPTION FOR"}, ddlPrivileges...)
	}
	return d
}

// defaultPrivileges reads an ALTER DEFAULT PRIVILEGES past those words.
func (r *ddlReader) defaultPrivileges() DDL {
	verb := max(topLevel(r.toks, "grant"), topLevel(r.toks, "revoke"))
	if on := topLevel(r.toks, "on"); on >= 0 {
		if on+1 == len(r.toks) {
			return DDL{Keywords: []string{"TABLES", "SEQUENCES", "FUNCTIONS", "ROUTINES", "TYPES", "SCHEMAS"}}
		}
		if verb >= 0 {
			if d, ok := (&ddlReader{toks: r.toks[verb:]}).grantee(false); ok {
				return d
			}
		}
		return DDL{Keywords: []string{"TO", "FROM"}}
	}
	if verb < 0 {
		if in := topLevel(r.toks, "schema"); in >= 0 {
			r.i = in + 1
			d, _ := r.list(DDL{Kinds: DDLSchema}, "GRANT", "REVOKE")
			return d
		}
		if r.skip("for", "role") || r.skip("for", "user") {
			return r.roles(DDLNamed, ddlRoleWords, []string{"IN SCHEMA", "GRANT", "REVOKE"})
		}
	}
	return DDL{Keywords: []string{"FOR ROLE", "IN SCHEMA", "GRANT", "REVOKE"}}
}

// trigger is a trigger's name in a DROP, ALTER or COMMENT ON; its table follows
// (OnTable).
func trigger(use DDLUse, words ...string) DDL {
	return DDL{Place: DDLObject, Kinds: DDLTrigger, Use: use, Keywords: words}
}

// switchTrigger reads an ALTER TABLE's ENABLE or DISABLE past that word.
func (r *ddlReader) switchTrigger(enable bool, table *FromRef) DDL {
	words := []string{"TRIGGER", "RULE", "ROW LEVEL SECURITY"}
	if enable {
		words = append(words, "ALWAYS TRIGGER", "REPLICA TRIGGER", "ALWAYS RULE", "REPLICA RULE")
	}
	if r.done() {
		return DDL{Keywords: words}
	}
	if enable && !r.skip("always") {
		r.skip("replica")
	}
	if r.skip("trigger") && r.done() {
		d := trigger(DDLNamed)
		d.Table = table
		if !enable || ddlWord(r.toks[1]) == "trigger" {
			d.Keywords = []string{"ALL", "USER"}
		}
		return d
	}
	return DDL{}
}

// reindex reads a REINDEX, its options in parentheses passed.
func (r *ddlReader) reindex() DDL {
	if firstOpen(r.toks) == 1 {
		return DDL{}
	}
	if !r.done() && r.toks[r.i].Kind == TokenParenOpen {
		r.i++
		r.i += groupLen(r.rest())
	}
	d := DDL{System: true}
	switch {
	case r.done():
		return DDL{Keywords: []string{"INDEX", "TABLE", "SCHEMA", "DATABASE", "SYSTEM"}}
	case r.skip("index"):
		d.Kinds = DDLIndex
	case r.skip("table"):
		d.Kinds = ddlTables | DDLMaterializedView
	case r.skip("schema"):
		d.Kinds = DDLSchema
	case r.skip("database"), r.skip("system"):
		d.Kinds, d.Use = DDLDatabase, DDLCurrent
	default:
		return DDL{}
	}
	if !r.skip("concurrently") && r.done() {
		d.Keywords = []string{"CONCURRENTLY"}
	}
	d, _ = r.list(d)
	if topLevelComma(r.toks) {
		return DDL{}
	}
	return d
}

// tableIndex is an index of table, which takes no schema.
func tableIndex(table *FromRef, use DDLUse) DDL {
	return DDL{Place: DDLObject, Kinds: DDLIndex, Use: use, Table: table}
}

// ordered reads what a CLUSTER or REPACK takes past its options: d's one
// relation, then an index of it after the words by, the last of tail.
func (r *ddlReader) ordered(d DDL, by ...string) DDL {
	at, table, ok := r.names(d, []string{strings.ToUpper(strings.Join(by, " "))})
	switch {
	case topLevelComma(r.toks):
		return DDL{}
	case ok:
		return at
	case table != nil:
		return r.usingIndex(tableIndex(table, DDLClusterBy), by...)
	}
	return DDL{}
}

// usingIndex is d right after words, and the rest of them within them.
func (r *ddlReader) usingIndex(d DDL, words ...string) DDL {
	for i, w := range words {
		if r.done() {
			return DDL{Keywords: []string{strings.ToUpper(strings.Join(words[i:], " "))}}
		}
		if !r.skip(w) {
			return DDL{}
		}
	}
	if r.done() {
		return d
	}
	return DDL{}
}

// addUsingIndex reads an ALTER TABLE's ADD [CONSTRAINT c] UNIQUE or PRIMARY KEY
// USING INDEX, past ADD. ok is false in any other constraint.
func (r *ddlReader) addUsingIndex(table *FromRef) (d DDL, ok bool) {
	at := &ddlReader{toks: r.toks, i: r.i}
	if at.skip("constraint") {
		at.i++
	}
	var use DDLUse
	switch {
	case at.skip("unique"):
		use = DDLUnique
	case at.skip("primary", "key"):
		use = DDLPrimaryKey
	default:
		return d, false
	}
	switch rest := at.rest(); {
	case len(rest) == 0:
		return DDL{Keywords: []string{"USING INDEX"}}, true
	case ddlWord(rest[0]) != "using":
		return d, false
	case startsWith(rest, "using", "index") && len(rest) > 2:
		return DDL{Keywords: ddlDeferrable}, true
	}
	return at.usingIndex(tableIndex(table, use), "using", "index"), true
}

// tablespace is where a relation or a database goes.
func tablespace() DDL { return DDL{Place: DDLObject, Kinds: DDLTablespace, Use: DDLStored} }

// OnTable is the table after names past the cursor of a statement about a part
// of it, "ON t": COMMENT ON CONSTRAINT's, DROP TRIGGER's. nil when it is not
// there.
func OnTable(after []Token) *FromRef {
	r := &ddlReader{toks: after}
	if !r.skip("on") {
		return nil
	}
	return r.name()
}
