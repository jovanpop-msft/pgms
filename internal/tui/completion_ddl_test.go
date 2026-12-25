package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/controls/editor"
)

// ddlInventory is testInventory's database with one object of every kind, and
// overloaded routines: public and app on the path, sales off it. app's x_table and
// x_two(integer) are hidden by public's.
func ddlInventory() *completionInventory {
	cols := []pgmo.CatalogColumn{{Name: "id", Type: "integer"}, {Name: "Note", Type: "text"}}
	args := func(spec ...string) []pgmo.CatalogArgument {
		var out []pgmo.CatalogArgument
		for _, s := range spec {
			mode, typ, _ := strings.Cut(s, " ")
			out = append(out, pgmo.CatalogArgument{Name: "a_" + typ, Type: typ, Mode: pgmo.ArgumentMode(mode)})
		}
		return out
	}
	inv := &completionInventory{}
	inv.apply(&pgmo.Catalog{
		SearchPath: []string{"pg_catalog", "public", "app"},
		Schemas:    []string{"app", "pg_catalog", "public", "sales"},
		Relations: []pgmo.CatalogRelation{
			{Schema: "public", Name: "x_table", Kind: "table", Columns: cols},
			{Schema: "app", Name: "x_table", Kind: "table", Columns: []pgmo.CatalogColumn{{Name: "app_only", Type: "text"}}},
			{Schema: "public", Name: "x_part", Kind: "partitioned table", Columns: cols},
			{Schema: "public", Name: "x_view", Kind: "view", Columns: cols},
			{Schema: "public", Name: "x_mat", Kind: "materialized view", Columns: cols},
			{Schema: "public", Name: "x_foreign", Kind: "foreign table", Columns: cols},
			{Schema: "sales", Name: "x_leads", Kind: "table", Columns: cols},
			{Schema: "pg_catalog", Name: "x_system", Kind: "table", Columns: cols},
		},
		Routines: []pgmo.CatalogRoutine{
			{Schema: "pg_catalog", Name: "x_sysfn", Kind: "function", Returns: "text"},
			{Schema: "public", Name: "x_one", Kind: "function", Returns: "integer", Arguments: args("i integer")},
			{Schema: "public", Name: "x_two", Kind: "function", Returns: "integer", Arguments: args("i integer", "o text")},
			{Schema: "public", Name: "x_two", Kind: "function", Returns: "text", Arguments: args("i text", "v integer[]")},
			{Schema: "app", Name: "x_two", Kind: "function", Returns: "date", Arguments: args("i integer")},
			{Schema: "app", Name: "x_two", Kind: "function", Returns: "date", Arguments: args("i date")},
			{Schema: "public", Name: "x_two", Kind: "procedure", Arguments: args("i bigint")},
			{Schema: "public", Name: "x_proc", Kind: "procedure", Arguments: args("i integer", "o text")},
			{Schema: "public", Name: "x_proc", Kind: "procedure"},
			{Schema: "public", Name: "x_agg", Kind: "aggregate", Returns: "integer", Arguments: args("i integer")},
			{Schema: "public", Name: "x_cnt", Kind: "aggregate", Returns: "bigint"},
			{Schema: "public", Name: "x_trig", Kind: "function", Returns: "trigger"},
			{Schema: "sales", Name: "x_off", Kind: "function", Returns: "text"},
		},
		Types: []pgmo.CatalogType{{Schema: "pg_catalog", Name: "x_systype"}, {Schema: "public", Name: "x_enum"},
			{Schema: "public", Name: "x_domain", Domain: true}, {Schema: "sales", Name: "x_offtype"}},
	})
	return inv
}

// Every position offers the names of its kind and no others. An "x_" typed, or
// a list, gives the labels; keywords and schemas are left out of the answer.
func TestCompletionDDLObjects(t *testing.T) {
	const (
		tables   = "app.x_table x_part x_table sales.x_leads "
		grants   = tables + "x_foreign x_mat x_system x_view"
		oneFn    = "x_one x_trig sales.x_off "
		twoFns   = "app.x_two(integer) x_two(date) x_two(integer) x_two(text,_integer[]) "
		types    = "x_domain x_enum sales.x_offtype"
		anyTypes = "x_domain x_enum x_systype"
	)
	for _, tc := range []struct{ text, want string }{
		{"DROP TABLE x_|", tables},
		{"DROP TABLE IF EXISTS x_table, x_|", tables},
		{"DROP VIEW x_|", "x_view"},
		{"DROP MATERIALIZED VIEW x_|", "x_mat"},
		{"DROP FOREIGN TABLE x_|", "x_foreign"},
		{"DROP TABLE public.x_|", "x_part x_table"},
		{"DROP TABLE pg_catalog.x_|", "x_system"},
		{"DROP INDEX x_|", ""},
		{"DROP SEQUENCE IF EXISTS x_|", ""},
		{"DROP TYPE x_|", types},
		{"DROP DOMAIN x_|", "x_domain"},
		{"DROP TYPE sales.x_|", "x_offtype"},
		{"DROP FUNCTION x_|", oneFn + twoFns},
		{"DROP FUNCTION x_two(integer), x_|", oneFn + twoFns},
		{"DROP FUNCTION app.x_|", "x_two(date) x_two(integer)"},
		{"DROP PROCEDURE x_|", "x_proc() x_proc(integer,_OUT_text) x_two"},
		{"DROP AGGREGATE x_|", "x_agg(integer) x_cnt(*)"},
		{"DROP ROUTINE x_two|", "app.x_two(integer) x_two(bigint) x_two(date) x_two(integer) x_two(text,_integer[])"},
		{"ALTER TABLE x_|", tables},
		{"ALTER TABLE ONLY x_|", tables},
		{"ALTER VIEW IF EXISTS x_|", "x_view"},
		{"TRUNCATE x_|", tables + "x_foreign"},
		{"TRUNCATE TABLE x_|", tables + "x_foreign"},
		{"LOCK TABLE x_|", tables + "x_system x_view"},
		{"COPY x_|", tables + "x_foreign x_system"},
		{"COPY x_table FROM x_|", ""},
		{"COPY x_table TO x_|", ""},
		{"REFRESH MATERIALIZED VIEW x_|", "x_mat"},
		{"REFRESH MATERIALIZED VIEW CONCURRENTLY x_|", "x_mat"},
		{"ANALYZE x_|", tables + "x_foreign x_mat x_system"},
		{"VACUUM (ANALYZE, FULL) x_|", tables + "x_foreign x_mat x_system"},
		{"CREATE INDEX ON x_|", tables + "x_mat"},
		{"CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS i ON ONLY x_|", tables + "x_mat"},
		{"CREATE INDEX x_|", ""},
		{"CREATE TABLE x_|", ""},
		{"CREATE TABLE n PARTITION OF x_|", "x_part"},
		{"CREATE TABLE n (a int) INHERITS (x_|", tables + "x_foreign"},
		{"CREATE TABLE n (LIKE x_|", grants},
		{"CREATE TABLE n (a int REFERENCES x_|", tables},
		{"ALTER TABLE x_table ATTACH PARTITION x_|", tables + "x_foreign"},
		{"ALTER TABLE x_table ADD FOREIGN KEY (id) REFERENCES x_|", tables},
		{"CREATE TRIGGER g INSTEAD OF INSERT OR UPDATE ON x_|", tables + "x_foreign x_view"},
		{"CREATE TRIGGER g BEFORE INSERT ON x_table FOR EACH ROW EXECUTE FUNCTION x_|", "x_trig"},
		{"DROP TRIGGER g ON x_|", tables + "x_foreign x_view"},
		{"CREATE POLICY p ON x_|", tables},
		{"GRANT SELECT ON x_|", grants},
		{"GRANT SELECT, INSERT (id) ON TABLE x_view, x_|", grants},
		{"REVOKE GRANT OPTION FOR SELECT ON x_|", grants},
		{"GRANT EXECUTE ON FUNCTION x_|", "x_agg x_cnt x_sysfn " + oneFn + twoFns},
		{"GRANT USAGE ON TYPE x_|", types + " x_systype"},
		{"GRANT SELECT ON x_table TO x_|", ""},
		{"GRANT USAGE ON SEQUENCE x_|", ""},
		{"COMMENT ON VIEW x_|", "x_view"},
		{"COMMENT ON COLUMN x_|", tables + "x_foreign x_mat x_view"},
		// Types.
		{"SELECT CAST(1 AS x_|", anyTypes},
		{"SELECT CAST(1 AS sales.x_|", "x_offtype"},
		{"SELECT 1::sales.x_|", "x_offtype"},
		{"SELECT 1::sales.int|", ""},
		{"ALTER TABLE x_table ADD COLUMN c x_|", anyTypes},
		{"ALTER TABLE x_table ADD c x_|", anyTypes},
		{"ALTER TABLE x_table ADD COLUMN c numeric(10, 2), ADD IF NOT EXISTS d x_|", anyTypes},
		{"ALTER TABLE x_table ALTER id TYPE x_|", anyTypes},
		{"ALTER TABLE x_table ALTER COLUMN id SET DATA TYPE sales.x_|", "x_offtype"},
		{"CREATE TABLE n (a x_|", anyTypes},
		{"CREATE TABLE n (a numeric(1, 2) CHECK (a > 0), b x_|", anyTypes},
		{"CREATE DOMAIN n AS x_|", anyTypes},
		{"CREATE TYPE n AS (a x_|", anyTypes},
		{"CREATE FUNCTION f(a x_|", anyTypes},
		{"CREATE FUNCTION f(a int, OUT b x_|", anyTypes},
		{"CREATE FUNCTION f(a IN x_|", anyTypes},
		{"CREATE OR REPLACE FUNCTION f(a int) RETURNS x_|", anyTypes},
		{"CREATE FUNCTION f() RETURNS TABLE (a x_|", anyTypes},
		{"CREATE FUNCTION f() RETURNS SETOF x_|", anyTypes + " " + grants},
		{"DROP FUNCTION x_two(integer, x_|", anyTypes},
		// Names being made up.
		{"CREATE TABLE n (x_|", ""},
		{"CREATE TABLE n (a int, x_|", ""},
		{"ALTER TABLE x_table ADD COLUMN x_|", ""},
		{"ALTER TABLE x_table RENAME TO x_|", ""},
		{"CREATE FUNCTION f(x_|", ""},
	} {
		items, _ := completeIn(t, ddlInventory(), tc.text)
		var got []string
		for _, it := range items {
			if it.Detail != detailKeyword && it.Detail != detailSchema {
				got = append(got, strings.ReplaceAll(it.Label, " ", "_"))
			}
		}
		want := strings.Fields(tc.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", tc.text, got, want)
		}
	}
}

func TestCompletionDDLColumns(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"ALTER TABLE x_table ALTER COLUMN |", "id Note"},
		{"ALTER TABLE x_table ALTER |", "id Note"},
		{"ALTER TABLE x_table DROP COLUMN IF EXISTS |", "id Note"},
		{"ALTER TABLE app.x_table RENAME COLUMN |", "app_only"},
		{"ALTER TABLE x_table DROP COLUMN id, DROP |", "id Note"},
		{"ALTER VIEW x_view ALTER COLUMN |", "id Note"},
		{"ALTER TABLE x_table DROP CONSTRAINT |", ""},
		{"ALTER TABLE x_table RENAME id TO |", ""},
		{"ALTER TABLE x_table ADD PRIMARY KEY (|", "id Note"},
		{"ALTER TABLE x_table ADD CONSTRAINT c CHECK (|", "id Note"},
		{"ALTER TABLE x_table ADD FOREIGN KEY (id) REFERENCES app.x_table (|", "app_only"},
		{"ALTER TABLE x_table ALTER id TYPE text USING |", "id Note"},
		{"ALTER TABLE x_table ALTER id SET DEFAULT |", ""},
		{"CREATE INDEX ON x_table (|", "id Note"},
		{"CREATE INDEX i ON x_table USING gin (id, |", "id Note"},
		{"CREATE INDEX ON x_table (id) INCLUDE (|", "id Note"},
		{"CREATE INDEX ON x_table (id) WHERE |", "id Note"},
		{"CREATE INDEX ON x_table (id) WITH (|", ""},
		{"CREATE TABLE n (a int, \"B\" numeric(3, 1) DEFAULT 1, PRIMARY KEY (|", "a B"},
		{"CREATE TABLE n (a int, CHECK (|", "a"},
		{"CREATE TABLE n (a int, b int REFERENCES x_table (|", "id Note"},
		{"CREATE TABLE n (a int DEFAULT |", ""},
		{"CREATE TABLE n (a numeric(|", ""},
		{"CREATE TABLE n (a int, b int) PARTITION BY RANGE (|", "a b"},
		{"CREATE POLICY p ON x_table USING (|", "id Note"},
		{"COPY x_table (|", "id Note"},
		{"ANALYZE x_table (|", "id Note"},
		{"COMMENT ON COLUMN x_table.|", "id Note"},
		{"COMMENT ON COLUMN app.x_table.|", "app_only"},
	} {
		items, _ := completeIn(t, ddlInventory(), tc.text)
		got := slicex.Map(items, func(it editor.CompletionItem) string { return it.Label })
		if want := strings.Fields(tc.want); !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", tc.text, got, want)
		}
	}
}

// What a commit writes, and which words and functions go with the names.
func TestCompletionDDLInserts(t *testing.T) {
	for _, tc := range []struct{ text, label, insert string }{
		{"DROP FUNCTION x_o|", "x_one", "x_one"},
		{"DROP FUNCTION x_o|", "sales.x_off", "sales.x_off"},
		{"DROP FUNCTION x_t|", "x_two(text, integer[])", "x_two(text, integer[])"},
		{"DROP FUNCTION x_t|(integer)", "x_two", "x_two"},
		{"DROP FUNCTION \"x_t|", "x_two(text, integer[])", `"x_two"(text, integer[])`},
		{"DROP FUNCTION x_two(|", "text, integer[]", "text, integer[])"},
		{"DROP FUNCTION x_two(|)", "text, integer[]", "text, integer[]"},
		{"DROP FUNCTION x_two(int|", "integer", "integer)"},
		{"DROP AGGREGATE x_cnt(|", "*", "*)"},
		{"DROP ROUTINE x_cnt(|", "no arguments", ")"},
		{"DROP PROCEDURE x_proc(|", "no arguments", ")"},
		{"DROP PROCEDURE x_proc(|", "integer, OUT text", "integer, OUT text)"},
		{"CREATE TRIGGER g BEFORE INSERT ON x_table EXECUTE FUNCTION x_t|", "x_trig", "x_trig()"},
		{"ALTER TABLE x_table DROP COLUMN n|", "Note", `"Note"`},
		{"CREATE INDEX ON x_table (x_o|", "x_one", "x_one()"},
		{"CREATE TABLE n (a int DEFAULT x_o|", "x_one", "x_one()"},
		{"DROP SCHEMA |", "sales", "sales"},
		{"GRANT USAGE ON SCHEMA |", "pg_catalog", "pg_catalog"},
		{"GRANT SELECT ON ALL TABLES IN SCHEMA |", "sales", "sales"},
		{"ALTER TABLE x_table SET SCHEMA |", "sales", "sales"},
		{"DROP TABLE x_table c|", "CASCADE", "CASCADE"},
		{"ALTER TABLE x_table a|", "ADD COLUMN", "ADD COLUMN"},
		{"CREATE FUNCTION f() RETURNS s|", "SETOF", "SETOF"},
		{"CREATE TABLE n (a int n|", "NOT NULL", "NOT NULL"},
	} {
		items, _ := completeIn(t, ddlInventory(), tc.text)
		if it, ok := hasLabel(items, tc.label); !ok || it.Text != tc.insert {
			t.Errorf("%s: %q inserts %q, want %q; all %q", tc.text, tc.label, it.Text, tc.insert, itemRows(items))
		}
	}
	items, _ := completeIn(t, ddlInventory(), "DROP SCHEMA |")
	if _, ok := hasLabel(items, "pg_catalog"); ok {
		t.Error("DROP SCHEMA offers pg_catalog")
	}
	items, _ = completeIn(t, ddlInventory(), "DROP FUNCTION x_two|(integer)")
	if got := itemRows(items); !slices.Equal(got, []string{"app.x_two|function", "x_two|function"}) {
		t.Errorf("before a '(' = %q", got)
	}
}

// The queries inside DDL, and the statements beside it, complete as before.
func TestCompletionBesideDDL(t *testing.T) {
	for _, tc := range []struct{ text, want, not string }{
		{"CREATE VIEW v AS SELECT | FROM x_table", "id", ""},
		{"CREATE TABLE n AS SELECT | FROM x_table", "id", ""},
		{"CREATE TABLE n (a, b) AS SELECT | FROM x_table", "id", ""},
		{"COPY (SELECT | FROM x_table) TO STDOUT", "id", ""},
		{"CREATE POLICY p ON x_part USING (EXISTS (SELECT | FROM app.x_table))", "app_only", ""},
		{"ALTER TABLE x_table DROP COLUMN id\nSELECT | FROM app.x_table", "app_only", ""},
		{"ALTER TABLE x_table DROP COLUMN id\nDROP VIEW |", "x_view", "x_table"},
		{"ALTER DEFAULT PRIVILEGES GRANT SELECT ON |", "", "*"},
		{"DO $$ BEGIN ALTER TABLE x_table DROP COLUMN |; END $$", "id", "x_view"},
		{"DO $$ BEGIN DROP VIEW |; END $$", "x_view", "x_table"},
	} {
		items, _ := completeIn(t, ddlInventory(), tc.text)
		check := func(word string, want bool) {
			if _, ok := hasLabel(items, word); ok != want {
				t.Errorf("%s: offers %q = %v; all %q", tc.text, word, ok, itemRows(items))
			}
		}
		if tc.want != "" {
			check(tc.want, true)
		}
		if tc.not == "*" && len(items) > 0 {
			t.Errorf("%s: offers %q", tc.text, itemRows(items))
		} else if tc.not != "" {
			check(tc.not, false)
		}
	}
}

// Nothing waits on the catalog where only words can follow.
func TestCompletionDDLLoading(t *testing.T) {
	inv := &completionInventory{loading: true}
	items, _ := completeIn(t, inv, "DROP TABLE |")
	if !slices.ContainsFunc(items, func(it editor.CompletionItem) bool { return it.Placeholder }) {
		t.Errorf("DROP TABLE = %q", itemRows(items))
	}
	items, _ = completeIn(t, inv, "DROP TABLE t c|")
	if got := itemRows(items); !slices.Equal(got, []string{"CASCADE|keyword"}) {
		t.Errorf("DROP TABLE t c = %q", got)
	}
}
