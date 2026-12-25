package sqlparse

import (
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/slicex"
)

func tableNameTexts(sql string) []string {
	buf := []rune(sql)
	return slicex.Map(TableNames(buf), func(n TableName) string { return string(buf[n.Start:n.End]) })
}

var tableNameCases = []struct {
	sql  string
	want []string
}{
	{`SELECT * FROM a, public.b x JOIN "c d" ON 1=1 LEFT JOIN db.public.e USING (id)`, []string{"a", "public.b", `"c d"`, "db.public.e"}},
	{"SELECT (SELECT 1 FROM a) FROM (SELECT * FROM b) d WHERE EXISTS (SELECT 1 FROM s.c)", []string{"b", "a", "s.c"}},
	{"SELECT 1 FROM a UNION ALL SELECT 2 FROM b ORDER BY 1", []string{"a", "b"}},
	{"(SELECT 1 FROM a) UNION (SELECT 2 FROM b)", []string{"a", "b"}},
	{"SELECT 1 FROM a\nSELECT 1 FROM b;\nSELECT 1 FROM c", []string{"a", "b", "c"}},
	{"SELECT * FROM ONLY a, b *, (c JOIN d ON true); TABLE e", []string{"a", "b", "c", "d", "e"}},
	{"SELECT * FROM a TABLESAMPLE system (1), LATERAL (SELECT * FROM b) x FOR UPDATE OF a", []string{"a", "b"}},
	{"EXPLAIN (ANALYZE) SELECT * FROM a; EXPLAIN ANALYZE DELETE FROM b", []string{"a", "b"}},
	// Targets.
	{"INSERT INTO a (x) SELECT x FROM b ON CONFLICT (x) DO UPDATE SET x = excluded.x RETURNING x", []string{"a", "b"}},
	{"INSERT INTO s.a AS t VALUES (1)", []string{"s.a"}},
	{"UPDATE a SET x = 1 FROM b; DELETE FROM c USING d WHERE true", []string{"a", "b", "c", "d"}},
	{"MERGE INTO a t USING b s ON t.x = s.x WHEN MATCHED THEN UPDATE SET x = 1 WHEN NOT MATCHED THEN INSERT (x) VALUES (1)", []string{"a", "b"}},
	// A bare name that is an alias or a CTE.
	{"WITH c AS (SELECT * FROM a) INSERT INTO b SELECT * FROM c", []string{"a", "b"}},
	{"WITH RECURSIVE c AS (SELECT * FROM a UNION ALL SELECT * FROM c) SELECT * FROM c JOIN public.c ON true", []string{"a", "public.c"}},
	{"WITH d AS (DELETE FROM a RETURNING *) SELECT * FROM d", []string{"a"}},
	{`WITH c AS (SELECT 1) SELECT * FROM C, "C"`, []string{`"C"`}},
	// Made by the script.
	{"CREATE TABLE s.a (id serial); SELECT * FROM a, a_id_seq, b_id_seq", []string{"b_id_seq"}},
	{"CREATE TEMP TABLE IF NOT EXISTS a AS SELECT * FROM b; SELECT * FROM a", []string{"b"}},
	{"SELECT * FROM v; CREATE OR REPLACE VIEW v AS SELECT * FROM b", []string{"b"}},
	{"CREATE MATERIALIZED VIEW m AS WITH x AS (SELECT * FROM a) TABLE x; SELECT * FROM m", []string{"a"}},
	{"CREATE FOREIGN TABLE f (a int) SERVER s; CREATE SEQUENCE q; SELECT * FROM f, q", nil},
	{"SELECT * INTO TEMP a FROM b; SELECT * FROM a", []string{"b"}},
	{"SELECT 1 x INTO TABLE a; SELECT 1 INTO temp FROM b; SELECT * FROM a, temp", []string{"b"}},
	{"CREATE SCHEMA s CREATE TABLE t (a int); SELECT * FROM s.x, y.x", []string{"y.x"}},
	{"ALTER TABLE a RENAME TO b; ALTER TABLE c SET SCHEMA d; SELECT * FROM b, d.c, e", []string{"e"}},
	{"ALTER SCHEMA a RENAME TO b; SELECT * FROM b.x, c.b", []string{"c.b"}},
	{"CREATE EXTENSION pg_stat_statements; SELECT * FROM pg_stat_statements", nil},
	{"IMPORT FOREIGN SCHEMA a FROM SERVER s INTO b; SELECT * FROM b.x", nil},
	// Not a catalog relation.
	{"SELECT * FROM f(1), s.g(), ROWS FROM (h(1), i()) x, unnest(ARRAY[1]) WITH ORDINALITY", nil},
	{`SELECT * FROM current_date, USER, "user"`, []string{`"user"`}},
	{"CREATE RULE r AS ON UPDATE TO t DO ALSO INSERT INTO a SELECT * FROM old, NEW", []string{"a"}},
	{"CREATE TRIGGER t AFTER UPDATE ON a REFERENCING OLD TABLE AS o FOR EACH ROW EXECUTE FUNCTION f()", nil},
	{"CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1 FROM a $$; DO $x$ BEGIN DELETE FROM b; END $x$", nil},
	{"GRANT SELECT ON a TO u; REVOKE SELECT ON a FROM u; COPY a FROM 'f'; TRUNCATE a; DROP TABLE a", nil},
	{"SELECT extract(epoch FROM y), trim(both FROM z), 1 WHERE a IS DISTINCT FROM b", nil},
	{"-- FROM a\nSELECT 'FROM b' /* FROM c */", nil},
	{"SELECT * FROM :t; SELECT * FROM {t}; SELECT * FROM t_{x}; SELECT * FROM t%s; SELECT * FROM <t>", nil},
	{`SELECT * FROM U&"d\0061t"`, nil},
	{"SELECT * FROM " + strings.Repeat("a", 64), nil},
	{"SELECT * FROM public.", nil},
	// Bodies.
	{"CREATE VIEW v AS (SELECT * FROM a); COPY (SELECT * FROM b) TO STDOUT", []string{"a", "b"}},
	{"PREPARE p AS SELECT * FROM a; DECLARE c CURSOR FOR SELECT * FROM b; FETCH NEXT FROM c", []string{"a", "b"}},
	{"CREATE POLICY p ON t FOR SELECT USING (EXISTS (SELECT 1 FROM a))", []string{"a"}},
	{"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC INSERT INTO a VALUES (1); SELECT 1 FROM b; END; SELECT 1 FROM c",
		[]string{"a", "b", "c"}},
	// What a bare name resolves through.
	{"SELECT * FROM a, s.b; SET search_path = x", []string{"s.b"}},
	{"SELECT set_config('search_path', 'x', false); SELECT * FROM a, s.b", []string{"s.b"}},
	{"SET LOCAL ROLE r; SELECT * FROM a", nil},
	{"DISCARD ALL; SELECT * FROM a", nil},
	{"SET work_mem = '1GB'; SELECT * FROM a", []string{"a"}},
	// psql's.
	{"SELECT * FROM a;\n\\c other\nSELECT * FROM b", []string{"a"}},
	{"SELECT * FROM a \\gx\nSELECT * FROM b", []string{"a"}},
	{"COPY t FROM STDIN;\nselect x from y\n", nil},
	{"COPY t (a) FROM STDOUT;\nselect x from y\n", nil},
	{"COPY (SELECT a FROM stdin) TO '/tmp/x';\nselect x from y\n", []string{"stdin", "y"}},
}

func TestTableNames(t *testing.T) {
	for _, c := range tableNameCases {
		if got := tableNameTexts(c.sql); !slices.Equal(got, c.want) {
			t.Errorf("%q:\n got %q\nwant %q", c.sql, got, c.want)
		}
	}
}

// The names are read while the script is typed: every prefix of one, and every
// tail, reads without a panic and within its bounds.
func TestTableNamesOfUnfinishedScripts(t *testing.T) {
	for _, c := range tableNameCases {
		all := []rune(c.sql)
		for i := range all {
			for _, buf := range [][]rune{all[:i], all[i:]} {
				for _, n := range TableNames(buf) {
					if n.Start < 0 || n.Start >= n.End || n.End > len(buf) {
						t.Fatalf("TableNames(%q): %+v out of range", string(buf), n)
					}
				}
			}
		}
	}
}
