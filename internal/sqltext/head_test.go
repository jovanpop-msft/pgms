package sqltext

import (
	"strings"
	"testing"
)

func TestFirstKeyword(t *testing.T) {
	for in, want := range map[string]string{
		"select 1":                    "SELECT",
		"-- note\n  /* x */ with a":   "WITH",
		"/* a /* b */ c */ table t":   "TABLE",
		"(select 1) union select 2":   "(",
		"create_x":                    "CREATE_X",
		"update1 set":                 "UPDATE1",
		"select$1":                    "SELECT$1",
		"":                            "",
		"-- only a comment":           "",
		";":                           "",
		"  vacuum analyze t":          "VACUUM",
		"insert into t values ($1)":   "INSERT",
		"'lit'":                       "",
		`"select" 1`:                  "",
		"$1":                          "",
		"$$select$$":                  "",
		"1 select":                    "",
		"EXECUTE p($1)":               "EXECUTE",
		"\tDECLARE c CURSOR FOR …":    "DECLARE",
		"merge into t using s on …":   "MERGE",
		"values ($1), ($2)":           "VALUES",
		"refresh materialized view x": "REFRESH",
		// Names to the server, though strings.ToUpper makes them keywords.
		"\u0131nsert into t": "\u0131NSERT",
		"\u017felect 1":      "\u017fELECT",
	} {
		if got := FirstKeyword(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Every statement here was run through EXPLAIN on 15 and 19 or differs from
// one that was only in spelling.
func TestQueryWrites(t *testing.T) {
	for _, c := range []struct {
		text string
		want bool
	}{
		{"with x as(delete from t returning 1) table x", true},
		{"with x as not materialized (update t set a = 1 returning *) select * from x", true},
		{"with x as (with y as (select 1) insert into t select * from y returning *) select * from x", true},
		{"(with d as (delete from t returning *) select * from d)", true},
		{"with x as (select 1) insert into t select * from x", true},
		{"with x as (select 1), y as (select 2) update only (t) as u set a = 1", true},
		{"with x as (select 1 a) merge into t using x on true when matched then delete", true},
		{"with recursive x as (select 1 a) search depth first by a set s update t set a = 1", true},
		{"with recursive x as (select 1 a) cycle a set c using p delete from t", true},
		{`with recursive x as (select 1 a) cycle a set c using "p" delete from t`, true},
		{"select 1 Into t", true},
		{"select e'x'into t", true},
		{"(select 1 into t)", true},
		{"with x as (select 1 a) select a as into, x.a into t from x", true},

		// The verbs as names.
		{"with x as (select insert, delete, merge, update from t) select * from x order by update desc", false},
		{"with x as (select count(*) update from t) select count(*) delete from x", false},
		{"with insert as (select 1), update as (select 2 a) select update.a is null from insert, update", false},
		{"with j as (select 1 v) select 1 from j, json_to_record(v) as (update int, insert int)", false},
		{"with j as (select 'abc' delete) select substring(delete from 2) from j", false},
		{`with x as (select "insert" from t) select 'delete from t' from x -- insert into t`, false},
		// A row lock keeps nothing the rollback undoes.
		{"with x as (select a from t for update) select * from x", false},
		{"with x as (select a from t for no key update) select * from x", false},

		{"select 1 as into", false},
		{"select a.into", false},
		{"select 'into' /* into */, $$into$$, $into$into$into$", false},
		// Digits and '$' continue a word, and non-ASCII letters fold to nothing.
		{"select x2into, a$into, into2 from t", false},
		{"select \u0131nto from t", false},
		{"", false},
		{") delete", false},
	} {
		if got := QueryWrites(c.text); got != c.want {
			t.Errorf("QueryWrites(%q) = %v", c.text, got)
		}
	}
}

func TestObjectType(t *testing.T) {
	for _, c := range []struct {
		text, verb, typ string
		next            int
	}{
		{"CREATE TABLE t (a int)", "CREATE", "TABLE", 2},
		{"create or replace /* x */ function f()", "CREATE", "FUNCTION", 4},
		{"CREATE GLOBAL TEMP TABLE t", "CREATE", "TABLE", 4},
		{"CREATE OR REPLACE TEMP RECURSIVE VIEW v", "CREATE", "VIEW", 6},
		{"CREATE MATERIALIZED VIEW v AS SELECT 1", "CREATE", "MATERIALIZED VIEW", 3},
		{"DROP FOREIGN DATA WRAPPER w", "DROP", "FOREIGN DATA WRAPPER", 4},
		{"ALTER TEXT SEARCH CONFIGURATION c", "ALTER", "TEXT SEARCH CONFIGURATION", 4},
		{"ALTER DEFAULT PRIVILEGES GRANT SELECT", "ALTER", "DEFAULT PRIVILEGES", 3},
		{`CREATE "TABLE" t`, "CREATE", "", 1},
		{`ALTER FOREIGN "TABLE"`, "ALTER", "FOREIGN", 2},
		{"DROP", "DROP", "", 1},
		{"CREATE OR", "CREATE", "OR", 2},
		{"CREATE TEMP", "CREATE", "", 2},
	} {
		buf := []rune(c.text)
		var words []string
		for tk := range codeTokens(buf) {
			w := ""
			if tk.Kind == KindWord {
				w = UpperASCII(string(buf[tk.Start:tk.End]))
			}
			words = append(words, w)
		}
		verb, typ, next := ObjectType(func(i int) string {
			if i < len(words) {
				return words[i]
			}
			return ""
		})
		if verb != c.verb || typ != c.typ || next != c.next {
			t.Errorf("%q: %q %q %d, want %q %q %d", c.text, verb, typ, next, c.verb, c.typ, c.next)
		}
	}
	for w := range objectWords {
		// A phrase is reached only through its prefixes.
		if i := strings.LastIndexByte(w, ' '); strings.Contains(w[:i], " ") && !objectWords[w[:i]] {
			t.Errorf("objectWords has %q without %q", w, w[:i])
		}
	}
}

// Only a CREATE TABLE or MATERIALIZED VIEW with an AS of its own runs a query.
func TestIsCreateTableAs(t *testing.T) {
	for _, c := range []struct {
		text string
		want bool
	}{
		{"CREATE TABLE t AS SELECT 1", true},
		{"create /* x */ unlogged table if not exists s.t (a, b) with (fillfactor = 50) as table u", true},
		{"CREATE GLOBAL TEMPORARY TABLE t ON COMMIT DROP AS EXECUTE p", true},
		{"CREATE MATERIALIZED VIEW v AS SELECT 1 WITH NO DATA", true},
		{"CREATE TABLE s.as AS SELECT 1", true},
		{"CREATE TABLE t (a int)", false},
		{"CREATE TABLE t (a int, b int GENERATED ALWAYS AS (a + 1) STORED)", false},
		{"CREATE TABLE t (a int GENERATED BY DEFAULT AS IDENTITY) PARTITION BY RANGE (a)", false},
		{`CREATE TABLE "as" (a int)`, false},
		{"CREATE TABLE s.as (a int)", false},
		{"CREATE TABLE t (a int) -- as", false},
		{"CREATE TABLE t \u0061\u017f SELECT 1", false},
		{"CREATE FOREIGN TABLE t (a int) SERVER s", false},
		{"CREATE VIEW v AS SELECT 1", false},
		{"CREATE OR REPLACE TEMP VIEW v AS SELECT 1", false},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql AS 'SELECT 1'", false},
		{"DROP TABLE t AS", false}, // no statement, but no CREATE either
		{"SELECT 1 AS a", false},
		{"", false},
	} {
		if got := IsCreateTableAs(c.text); got != c.want {
			t.Errorf("IsCreateTableAs(%q) = %v", c.text, got)
		}
	}
}
