package safety

import (
	"slices"
	"strings"
	"testing"

	"github.com/radix29/pgms/internal/cli/spec"
)

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		sql    string
		class  spec.Class
		leader string
		object string
		flags  []string
		reason string // a substring of the reason; "" for none
	}{
		{"SELECT 1", spec.ClassRead, "SELECT", "", nil, ""},
		{"select lower(relname), count(*) from pg_catalog.pg_class group by 1", spec.ClassRead, "SELECT", "", nil, ""},
		{"VALUES (1), (2)", spec.ClassRead, "VALUES", "", nil, ""},
		{"TABLE sales.orders", spec.ClassRead, "TABLE", "sales.orders", nil, ""},
		{"(SELECT 1) UNION (SELECT 2)", spec.ClassRead, "(", "", nil, ""},
		{"SHOW work_mem", spec.ClassRead, "SHOW", "", nil, ""},
		// Function calls.
		{"SELECT public.f(1)", spec.ClassWrite, "SELECT", "", []string{"exec"}, "function public.f is not a built-in read function"},
		{`SELECT "lower"('A')`, spec.ClassWrite, "SELECT", "", []string{"exec"}, "function lower"},
		{"SELECT pg_catalog.lower('A'), now(), random()", spec.ClassRead, "SELECT", "", nil, ""},
		{"CREATE SCHEMA s CREATE TABLE t (a int) GRANT SELECT ON t TO public", spec.ClassAdmin, "CREATE SCHEMA", "s", nil, "GRANT is administration"},
		{`CREATE SCHEMA s CREATE TABLE "grant" (a int)`, spec.ClassDDL, "CREATE SCHEMA", "s", nil, ""},
		{"SELECT pg_terminate_backend(42)", spec.ClassAdmin, "SELECT", "", nil, "pg_terminate_backend is administration"},
		{"SELECT cron.schedule('j', '* * * * *', 'SELECT 1')", spec.ClassAdmin, "SELECT", "", []string{"exec"}, "cron.schedule manages pg_cron's jobs"},
		{`SELECT radu."cron"."unschedule"(1)`, spec.ClassAdmin, "SELECT", "", []string{"exec"}, "manages pg_cron's jobs"},
		{"SELECT pg_stat_reset_shared('io')", spec.ClassAdmin, "SELECT", "", nil, "administration"},
		{"SELECT nextval('s')", spec.ClassWrite, "SELECT", "", []string{"sequence-advance"}, "advances a sequence"},
		{"SELECT lo_unlink(42)", spec.ClassWrite, "SELECT", "", []string{"uncounted"}, "changes data"},
		{"SELECT query_to_xml('delete from t', true, true, '')", spec.ClassWrite, "SELECT", "", []string{"dynamic-sql"}, "cannot see"},
		{"SELECT pg_size_pretty(pg_database_size('x')), pg_stat_get_numscans(1)", spec.ClassRead, "SELECT", "", nil, ""},
		// Not calls: aliases' column lists, types with modifiers, keywords.
		{"SELECT * FROM generate_series(1, 3) AS g(i)", spec.ClassRead, "SELECT", "", nil, ""},
		{"SELECT * FROM generate_series(1, 3) g(i) JOIN LATERAL unnest(ARRAY[1]) u(x) ON true", spec.ClassRead, "SELECT", "", nil, ""},
		{"WITH x(a) AS (SELECT 1) SELECT * FROM x", spec.ClassRead, "WITH", "", nil, ""},
		{"SELECT x::numeric(10,2), CAST(y AS varchar(3)), 'a'::character varying(3), 1::decimal(5,2)", spec.ClassRead, "SELECT", "", nil, ""},
		{"SELECT EXTRACT(year FROM now()), coalesce(a, b), count(*) FILTER (WHERE x) OVER (PARTITION BY y) FROM t", spec.ClassRead, "SELECT", "", nil, ""},
		{"SELECT * FROM t TABLESAMPLE SYSTEM (10) REPEATABLE (1)", spec.ClassRead, "SELECT", "", nil, ""},
		// A dotless ı is no I: ın is a name, not IN (P15.1.5).
		{"SELECT ın(1)", spec.ClassWrite, "SELECT", "", []string{"exec"}, "function ın"},
		// The floor.
		{"WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d", spec.ClassWrite, "WITH", "", []string{"uncounted"}, "keyword DELETE"},
		{"SELECT * FROM t FOR UPDATE", spec.ClassWrite, "SELECT", "", nil, "FOR UPDATE locks rows"},
		{"SELECT * FROM t FOR NO KEY UPDATE", spec.ClassWrite, "SELECT", "", nil, "locks rows"},
		{"SELECT * FROM t FOR SHARE", spec.ClassWrite, "SELECT", "", nil, "FOR SHARE"},
		{"SELECT 'DELETE FROM t' /* UPDATE */ -- INSERT", spec.ClassRead, "SELECT", "", nil, ""},
		{"SELECT * INTO TEMP t2 FROM t", spec.ClassDDL, "SELECT INTO", "t2", nil, "creates a table"},
		// DML.
		{"INSERT INTO s.t (a, b) SELECT 1, 2 ON CONFLICT (a) DO UPDATE SET b = 3", spec.ClassWrite, "INSERT", "s.t", nil, ""},
		{"UPDATE ONLY t SET x = 1", spec.ClassWrite, "UPDATE", "t", nil, ""},
		{"DELETE FROM \"My T\"", spec.ClassWrite, "DELETE", `"My T"`, nil, ""},
		{"MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN DELETE", spec.ClassWrite, "MERGE", "t", nil, ""},
		// DDL and admin.
		{"CREATE TABLE t (id int DEFAULT nextval('s'))", spec.ClassDDL, "CREATE TABLE", "t", nil, ""},
		{"CREATE TABLE t AS SELECT pg_terminate_backend(1)", spec.ClassAdmin, "CREATE TABLE", "t", nil, "pg_terminate_backend"},
		{"CREATE OR REPLACE FUNCTION f() RETURNS int LANGUAGE sql AS $$ DELETE FROM t; SELECT 1 $$", spec.ClassDDL, "CREATE FUNCTION", "f", nil, ""},
		{"CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS i ON t (lower(x))", spec.ClassDDL, "CREATE INDEX", "i", []string{"not-in-transaction"}, ""},
		{"DROP INDEX CONCURRENTLY i", spec.ClassDDL, "DROP INDEX", "i", []string{"not-in-transaction"}, ""},
		{"DROP TABLE IF EXISTS t", spec.ClassDDL, "DROP TABLE", "t", []string{"uncounted"}, ""},
		{"CREATE MATERIALIZED VIEW v AS SELECT 1", spec.ClassDDL, "CREATE MATERIALIZED VIEW", "v", nil, ""},
		{"TRUNCATE TABLE ONLY t", spec.ClassDDL, "TRUNCATE", "t", []string{"uncounted"}, ""},
		{"VACUUM (VERBOSE, ANALYZE) t", spec.ClassDDL, "VACUUM", "t", []string{"not-in-transaction"}, ""},
		{"ANALYZE VERBOSE t", spec.ClassDDL, "ANALYZE", "t", nil, ""},
		{"CLUSTER", spec.ClassDDL, "CLUSTER", "", []string{"not-in-transaction"}, ""},
		{"CLUSTER t USING i", spec.ClassDDL, "CLUSTER", "t", nil, ""},
		{"REINDEX TABLE CONCURRENTLY t", spec.ClassDDL, "REINDEX TABLE", "t", []string{"not-in-transaction"}, ""},
		{"REINDEX (VERBOSE) DATABASE app", spec.ClassAdmin, "REINDEX DATABASE", "app", []string{"not-in-transaction"}, "every index"},
		{"REFRESH MATERIALIZED VIEW CONCURRENTLY v", spec.ClassDDL, "REFRESH MATERIALIZED VIEW", "v", nil, ""},
		{"COMMENT ON TABLE t IS 'x'", spec.ClassDDL, "COMMENT ON", "", nil, ""},
		{"CREATE DATABASE app", spec.ClassAdmin, "CREATE DATABASE", "app", []string{"not-in-transaction"}, "administration"},
		{"ALTER DATABASE app SET work_mem = '1MB'", spec.ClassAdmin, "ALTER DATABASE", "app", nil, "administration"},
		{"ALTER DATABASE app SET TABLESPACE ts", spec.ClassAdmin, "ALTER DATABASE", "app", []string{"not-in-transaction"}, "administration"},
		{"ALTER SYSTEM SET work_mem = '1MB'", spec.ClassAdmin, "ALTER SYSTEM", "", []string{"not-in-transaction"}, "administration"},
		{"CREATE ROLE r LOGIN", spec.ClassAdmin, "CREATE ROLE", "r", nil, "administration"},
		{"CREATE EXTENSION IF NOT EXISTS hstore", spec.ClassAdmin, "CREATE EXTENSION", "hstore", []string{"uncounted"}, "administration"},
		{"CREATE FOREIGN DATA WRAPPER w", spec.ClassAdmin, "CREATE FOREIGN DATA WRAPPER", "w", nil, "administration"},
		{"CREATE FOREIGN TABLE f () SERVER s", spec.ClassDDL, "CREATE FOREIGN TABLE", "f", nil, ""},
		{"ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO r", spec.ClassAdmin, "ALTER DEFAULT PRIVILEGES", "", nil, "administration"},
		{"DROP OWNED BY r", spec.ClassAdmin, "DROP OWNED BY", "", []string{"uncounted"}, "administration"},
		{"GRANT SELECT ON t TO r", spec.ClassAdmin, "GRANT", "", nil, "administration"},
		{"CHECKPOINT", spec.ClassAdmin, "CHECKPOINT", "", nil, "administration"},
		{"SET session_replication_role = replica", spec.ClassAdmin, "SET", "session_replication_role", nil, "triggers"},
		{"SET LOCAL search_path = s", spec.ClassRead, "SET", "search_path", nil, ""},
		{"SET ROLE app", spec.ClassRead, "SET", "role", nil, ""},
		// COPY.
		{"COPY t TO STDOUT", spec.ClassRead, "COPY TO", "t", nil, ""},
		{"COPY t (a, b) FROM STDIN", spec.ClassWrite, "COPY FROM", "t", nil, ""},
		{"COPY t FROM '/tmp/x.csv'", spec.ClassAdmin, "COPY FROM", "t", nil, "file system"},
		{"COPY t TO PROGRAM 'gzip > /tmp/x'", spec.ClassAdmin, "COPY TO PROGRAM", "t", nil, "runs a command"},
		{"COPY (DELETE FROM t RETURNING *) TO STDOUT", spec.ClassWrite, "COPY TO", "(query)", []string{"uncounted"}, "keyword DELETE"},
		// Unseen code.
		{"CALL p(1)", spec.ClassWrite, "CALL", "p", []string{"exec"}, "body is unseen"},
		{"DO $$ BEGIN DELETE FROM t; END $$", spec.ClassWrite, "DO", "", []string{"dynamic-sql"}, "cannot see"},
		{"EXECUTE q(1)", spec.ClassWrite, "EXECUTE", "q", []string{"dynamic-sql"}, "not prepared in the script"},
		{"EXPLAIN SELECT public.f()", spec.ClassRead, "EXPLAIN", "", nil, ""},
		{"EXPLAIN ANALYZE DELETE FROM t", spec.ClassWrite, "EXPLAIN ANALYZE DELETE", "t", []string{"uncounted"}, "runs the statement"},
		{"EXPLAIN (ANALYZE false, COSTS) DELETE FROM t", spec.ClassRead, "EXPLAIN", "", nil, ""},
		{"EXPLAIN (BUFFERS, ANALYZE) SELECT public.f()", spec.ClassWrite, "EXPLAIN ANALYZE SELECT", "", []string{"exec"}, "public.f"},
		{"DECLARE c CURSOR FOR SELECT 1", spec.ClassRead, "DECLARE", "c", nil, ""},
		// Transactions.
		{"BEGIN", spec.ClassWrite, "BEGIN", "", []string{"transaction-control"}, ""},
		{"START TRANSACTION READ ONLY", spec.ClassWrite, "START TRANSACTION", "", []string{"transaction-control"}, ""},
		{"END", spec.ClassWrite, "END", "", []string{"transaction-control"}, ""},
		{"ROLLBACK TO SAVEPOINT a", spec.ClassRead, "ROLLBACK TO SAVEPOINT", "", nil, ""},
		{"SAVEPOINT a", spec.ClassRead, "SAVEPOINT", "", nil, ""},
		{"PREPARE TRANSACTION 'x'", spec.ClassAdmin, "PREPARE TRANSACTION", "", []string{"transaction-control"}, "outlives the session"},
		{"COMMIT PREPARED 'x'", spec.ClassAdmin, "COMMIT PREPARED", "", []string{"transaction-control"}, "ends a prepared transaction"},
		{"LOCK TABLE t IN ACCESS EXCLUSIVE MODE", spec.ClassWrite, "LOCK", "t", nil, "table locks"},
		{"DISCARD ALL", spec.ClassRead, "DISCARD", "", []string{"not-in-transaction"}, ""},
		// Names and settings as the server compares them (W58).
		{`EXPLAIN ("analyze") DELETE FROM t`, spec.ClassWrite, "EXPLAIN ANALYZE DELETE", "t", []string{"uncounted"}, "runs the statement"},
		{`EXPLAIN (U&"\0061nalyze") DELETE FROM t`, spec.ClassWrite, "EXPLAIN ANALYZE DELETE", "t", []string{"uncounted"}, "runs the statement"},
		{`EXPLAIN (COSTS off, U&"!0061nalyze" UESCAPE '!') DELETE FROM t`, spec.ClassWrite, "EXPLAIN ANALYZE DELETE", "t", []string{"uncounted"}, "runs the statement"},
		{`EXPLAIN (U&"\zz") DELETE FROM t`, spec.ClassWrite, "EXPLAIN ANALYZE DELETE", "t", []string{"uncounted"}, "runs the statement"},
		{"EXPLAIN (ANALYZE, ANALYZE off) DELETE FROM t", spec.ClassRead, "EXPLAIN", "", nil, ""},
		{"EXPLAIN (ANALYZE off, ANALYZE) DELETE FROM t", spec.ClassWrite, "EXPLAIN ANALYZE DELETE", "t", []string{"uncounted"}, "runs the statement"},
		{`SET "Session_Replication_Role" = replica`, spec.ClassAdmin, "SET", "session_replication_role", nil, "triggers"},
		{`SET LOCAL U&"session\005freplication_role" = replica`, spec.ClassAdmin, "SET", "session_replication_role", nil, "triggers"},
		{`SET U&"\zz" = replica`, spec.ClassAdmin, "SET", `U&"\zz"`, nil, "cannot be read"},
		{"SELECT set_config('Session_Replication_Role', 'replica', false)", spec.ClassAdmin, "SELECT", "", nil, "triggers"},
		{"SELECT set_config($$session_replication_role$$, 'replica', false)", spec.ClassAdmin, "SELECT", "", nil, "triggers"},
		{`SELECT set_config(E'session\x5freplication_role', 'replica', false)`, spec.ClassAdmin, "SELECT", "", nil, "cannot be read"},
		{"SELECT set_config('session_' || 'replication_role', 'replica', false)", spec.ClassWrite, "SELECT", "", nil, "not a literal"},
		{"SELECT set_config('standard_conforming_strings', 'off', false)", spec.ClassWrite, "SELECT", "", []string{"dynamic-sql"}, "where a literal ends"},
		{"SET standard_conforming_strings = off", spec.ClassWrite, "SET", "standard_conforming_strings", []string{"dynamic-sql"}, "where a literal ends"},
		{"SELECT search('x')", spec.ClassWrite, "SELECT", "", []string{"exec"}, "function search"},
		{"SELECT options(1)", spec.ClassWrite, "SELECT", "", []string{"exec"}, "function options"},
		{"SELECT public.values(1)", spec.ClassWrite, "SELECT", "", []string{"exec"}, "function public.values"},
		{"EXECUTE p(pg_terminate_backend(1))", spec.ClassAdmin, "EXECUTE", "p", []string{"dynamic-sql"}, "pg_terminate_backend"},
		{"EXECUTE", spec.ClassWrite, "EXECUTE", "", []string{"dynamic-sql"}, "not prepared"},
		{"COPY BINARY t FROM PROGRAM 'x'", spec.ClassAdmin, "COPY FROM PROGRAM", "t", nil, "runs a command"},
		{"COPY BINARY t FROM STDIN", spec.ClassWrite, "COPY FROM", "t", nil, ""},
		{"ALTER TABLE t ADD COLUMN c int DEFAULT nextval('s')", spec.ClassDDL, "ALTER TABLE", "t", []string{"sequence-advance"}, ""},
		// What holds a read run's session (W59).
		{"SET transaction_read_only = off", spec.ClassWrite, "SET", "transaction_read_only", nil, "read-only session"},
		{`SET LOCAL "Transaction_Read_Only" TO off`, spec.ClassWrite, "SET", "transaction_read_only", nil, "read-only session"},
		{"SET SESSION default_transaction_read_only TO DEFAULT", spec.ClassWrite, "SET", "default_transaction_read_only", nil, "read-only session"},
		{"RESET default_transaction_read_only", spec.ClassWrite, "RESET", "", nil, "read-only session"},
		{`RESET U&"transaction\005fread_only"`, spec.ClassWrite, "RESET", "", nil, "read-only session"},
		{`RESET U&"\zz"`, spec.ClassAdmin, "RESET", "", nil, "cannot be read"},
		{"RESET ALL", spec.ClassRead, "RESET", "", nil, ""},
		{"RESET work_mem", spec.ClassRead, "RESET", "", nil, ""},
		{"RESET standard_conforming_strings", spec.ClassRead, "RESET", "", nil, ""},
		{"RESET session_replication_role", spec.ClassAdmin, "RESET", "", nil, "triggers"},
		{"SELECT set_config('Default_Transaction_Read_Only', 'off', false)", spec.ClassWrite, "SELECT", "", nil, "read-only session"},
		{"SET TRANSACTION READ WRITE", spec.ClassWrite, "SET", "transaction", nil, "READ WRITE"},
		{"SET LOCAL TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ /* */ WRITE", spec.ClassWrite, "SET", "transaction", nil, "READ WRITE"},
		{"SET SESSION CHARACTERISTICS AS TRANSACTION DEFERRABLE READ WRITE", spec.ClassWrite, "SET", "characteristics", nil, "READ WRITE"},
		{"SET TRANSACTION ISOLATION LEVEL READ COMMITTED, READ ONLY", spec.ClassRead, "SET", "transaction", nil, ""},
		{"SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY", spec.ClassRead, "SET", "characteristics", nil, ""},
		// Unknown fails closed.
		{"FROBNICATE t", spec.ClassWrite, "FROBNICATE", "", nil, "not a statement the classifier knows"},
	} {
		sc := Classify(tc.sql)
		if len(sc.Statements) != 1 {
			t.Errorf("%q: %d statements", tc.sql, len(sc.Statements))
			continue
		}
		st := sc.Statements[0]
		if st.Class != tc.class || st.Leader != tc.leader || st.Object != tc.object || !slices.Equal(st.Flags.Names(), tc.flags) ||
			(tc.reason == "") != (st.Reason == "") || !strings.Contains(st.Reason, tc.reason) {
			t.Errorf("%q:\n got %s %q %q %v %q\nwant %s %q %q %v ~%q", tc.sql, st.Class, st.Leader, st.Object, st.Flags.Names(), st.Reason,
				tc.class, tc.leader, tc.object, tc.flags, tc.reason)
		}
	}
}

func TestClassifyScript(t *testing.T) {
	sc := Classify("-- header\nSELECT 1;\n\nPREPARE q AS\n  UPDATE t SET x = 1;\nEXECUTE q;\n;;\n/* end */")
	if len(sc.Statements) != 3 || sc.Class != spec.ClassWrite {
		t.Fatalf("%d statements, class %s", len(sc.Statements), sc.Class)
	}
	prep, exec := sc.Statements[1], sc.Statements[2]
	if prep.Class != spec.ClassRead || prep.Line != 4 || prep.Object != "q" {
		t.Errorf("PREPARE %+v", prep)
	}
	// EXECUTE takes the class of the statement the script prepared.
	if exec.Class != spec.ClassWrite || exec.Line != 6 || exec.Reason != "runs UPDATE (line 5)" {
		t.Errorf("EXECUTE %+v", exec)
	}
	if empty := Classify(" -- nothing\n"); empty.Class != spec.ClassRead || len(empty.Statements) != 0 {
		t.Errorf("empty script %+v", empty)
	}
}

// TestPrepared: an EXECUTE finds the statement the server would.
func TestPrepared(t *testing.T) {
	long := strings.Repeat("a", 63)
	for sql, want := range map[string]spec.Class{
		`PREPARE "x" AS DELETE FROM t; PREPARE "X" AS SELECT 1; EXECUTE "x"`:       spec.ClassWrite,
		`PREPARE "x" AS DELETE FROM t; PREPARE "X" AS SELECT 1; EXECUTE X`:         spec.ClassWrite,
		`PREPARE "x" AS DELETE FROM t; PREPARE "X" AS SELECT 1; EXECUTE "X"`:       spec.ClassRead,
		`PREPARE U&"\0078" AS DELETE FROM t; EXECUTE x`:                            spec.ClassWrite,
		`PREPARE x AS DELETE FROM t; PREPARE x AS SELECT 1; EXECUTE x`:             spec.ClassWrite,
		`PREPARE x(int) AS SELECT $1; EXECUTE x(1)`:                                spec.ClassRead,
		`PREPARE x(int) AS SELECT $1; EXECUTE x(public.f())`:                       spec.ClassWrite,
		`PREPARE x(bool) AS SELECT $1; EXECUTE x(pg_terminate_backend(1))`:         spec.ClassAdmin,
		`PREPARE x AS SELECT pg_terminate_backend(1); EXPLAIN ANALYZE EXECUTE x`:   spec.ClassAdmin,
		`PREPARE x AS SELECT pg_terminate_backend(1); CREATE TABLE t AS EXECUTE x`: spec.ClassAdmin,
		"PREPARE " + long + "b AS DELETE FROM t; EXECUTE " + long + "c":            spec.ClassWrite,
		"PREPARE " + long + "b AS SELECT 1; EXECUTE " + long + "c":                 spec.ClassRead,
	} {
		if got := Classify(sql).Class; got != want {
			t.Errorf("%s: %s, want %s", sql, got, want)
		}
	}
}

func TestCheck(t *testing.T) {
	write := Classify("UPDATE t SET x = 1")
	if b := Check(write, Policy{Allow: spec.ClassRead}); b == nil || b.Describe() != "UPDATE t (line 1)" ||
		b.Hint != "Re-run with --allow write if the change is intended." {
		t.Errorf("read policy: %+v", b)
	}
	if b := Check(write, Policy{Allow: spec.ClassWrite}); b != nil {
		t.Errorf("write policy refused: %+v", b)
	}
	if b := Check(write, Policy{Allow: spec.ClassAdmin, Ceiling: spec.ClassRead}); b == nil || b.Allowed != spec.ClassRead ||
		!strings.Contains(b.Hint, "ceiling (max_allow) is read") {
		t.Errorf("ceiling: %+v", b)
	}
	if b := Check(Classify("DROP TABLE t"), Policy{Allow: spec.ClassWrite, Ceiling: spec.ClassWrite}); b == nil ||
		!strings.Contains(b.Hint, "needs --allow ddl, above the profile's ceiling") {
		t.Errorf("above the ceiling: %+v", b)
	}
	tran := Classify("BEGIN; UPDATE t SET x = 1; COMMIT")
	if b := Check(tran, Policy{Allow: spec.ClassWrite}); b != nil {
		t.Errorf("unwrapped BEGIN refused: %+v", b)
	}
	if b := Check(tran, Policy{Allow: spec.ClassWrite, Transaction: true}); b == nil || len(b.Statements) != 2 {
		t.Errorf("wrapped BEGIN: %+v", b)
	}
	if b := Check(Classify("VACUUM t"), Policy{Allow: spec.ClassDDL, Transaction: true}); b == nil ||
		!strings.Contains(b.Message, "inside a transaction block") {
		t.Errorf("wrapped VACUUM: %+v", b)
	}
}

func TestRank(t *testing.T) {
	if Rank(spec.ClassRead) != 0 || Rank(spec.ClassAdmin) != 3 || Rank("nope") != -1 {
		t.Error("rank")
	}
}

// FuzzClassify checks that no script panics the classifier and that every
// statement gets a class.
func FuzzClassify(f *testing.F) {
	for _, s := range []string{"SELECT 1", "EXPLAIN (ANALYZE", "COPY (", "COPY t", "PREPARE", "EXECUTE", "REINDEX (",
		"CREATE", "SET", "ROLLBACK", "SELECT a.(", "f(", ")(", "VACUUM (", "SELECT $$x", "WITH x AS (INSERT",
		"WITH a(", "WITH a(x) AS (SELECT 1), b(", `U&"\0061" UESCAPE '!' (`, "U&'", "SET U&\"", "set_config('a'", "SELECT OPERATOR(", "SELECT 1) f(",
		"THEN INSERT (", "COPY BINARY (", "COPY t FROM STDIN WHERE", "ALTER TABLE t ADD", "EXPLAIN (ANALYZE,"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, st := range Classify(s).Statements {
			if Rank(st.Class) < 0 {
				t.Fatalf("%q: class %q", s, st.Class)
			}
		}
	})
}
