package query

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
)

// Explainable and Writes tell statements apart by their keywords, outside
// comments and literals.
func TestExplainableWrites(t *testing.T) {
	for _, c := range []struct {
		text            string
		explain, writes bool
	}{
		{"SELECT 1", true, false},
		{"-- c\n/* d */ select * from t", true, false},
		{"(SELECT 1) UNION SELECT 2", true, false},
		{"TABLE t", true, false},
		{"VALUES (1)", true, false},
		{"WITH x AS (SELECT 1) SELECT * FROM x", true, false},
		{"WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d", true, true},
		{"(WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d)", true, true},
		{"WITH x AS (SELECT insert FROM t) SELECT * FROM x", true, false},
		{"SELECT 'update' FROM t", true, false},
		{`SELECT "insert" FROM t`, true, false},
		{"SELECT * INTO t2 FROM t", true, true},
		{"SELECT x2into, a$into FROM update1", true, false},
		{"WITH x AS (SELECT 1) SELECT * FROM update1", true, false},
		{"CREATE TABLE t1as (a int)", false, false},
		{"INSERT INTO t VALUES (1)", true, true},
		{"update t set a = 1", true, true},
		{"DELETE FROM t", true, true},
		{"MERGE INTO t USING s ON true WHEN MATCHED THEN DO NOTHING", true, true},
		{"EXECUTE p(1)", true, true},
		{"DECLARE c CURSOR FOR SELECT 1", true, false},
		{"CREATE TABLE t2 AS SELECT 1", true, true},
		{"CREATE MATERIALIZED VIEW v AS SELECT 1", true, true},
		{"CREATE TABLE t2 (a int)", false, false},
		{"CREATE TABLE t2 (a int, b int GENERATED ALWAYS AS (a) STORED)", false, false},
		{"CREATE VIEW v AS SELECT 1", false, false},
		{"CREATE FUNCTION f() RETURNS int LANGUAGE sql AS 'SELECT 1'", false, false},
		{"CREATE TYPE ty AS (a int)", false, false},
		{"CREATE DOMAIN d AS int", false, false},
		{"CREATE SEQUENCE s AS bigint", false, false},
		{"REFRESH MATERIALIZED VIEW v", false, false},
		{"SET search_path = x", false, false},
		{"BEGIN", false, false},
		{"DO $$ BEGIN END $$", false, false},
		{"", false, false},
	} {
		if got := Explainable(c.text); got != c.explain {
			t.Errorf("Explainable(%q) = %v", c.text, got)
		}
		if c.explain {
			if got := Writes(c.text); got != c.writes {
				t.Errorf("Writes(%q) = %v", c.text, got)
			}
		}
	}
}

// The run's documents merge into one EXPLAIN document, each entry led by
// its statement, which pgmo's parser reads back.
func TestMergePlans(t *testing.T) {
	if mergePlans(nil) != nil {
		t.Error("no plans: want nil")
	}
	doc := "[\n  {\n    \"Plan\": {\n      \"Node Type\": \"Result\"\n    }\n  }\n]"
	two := "[\n  {\n    \"Plan\": {\n      \"Node Type\": \"Seq Scan\"\n    }\n  }\n]"
	got := mergePlans([]planDoc{{json: []byte(doc), text: "SELECT 1 < 2"}, {json: []byte("not json"), text: "x"},
		{json: []byte(two), text: "SELECT \"a\"\nFROM t"}})
	plans, err := pgmo.ParseExplainJSON(got)
	if err != nil {
		t.Fatalf("%v\n%s", err, got)
	}
	if len(plans) != 2 || plans[0].QueryText != "SELECT 1 < 2" || plans[1].QueryText != "SELECT \"a\"\nFROM t" ||
		plans[0].Plan.NodeType != "Result" || plans[1].Plan.NodeType != "Seq Scan" {
		t.Fatalf("plans %+v\n%s", plans, got)
	}
	if !strings.HasPrefix(string(got), "[\n  {\n    \"Query Text\": \"SELECT 1 < 2\",\n    \"Plan\"") {
		t.Errorf("layout:\n%s", got)
	}
}

// A utility statement's entry, a bare string, is kept in its place: before
// the plan of the UPDATE whose rule adds it, or alone.
func TestMergePlansKeepsUtility(t *testing.T) {
	got := mergePlans([]planDoc{
		{json: []byte(`["Notify", {"Plan": {"Node Type": "ModifyTable"}}]`), text: "UPDATE t SET a = 1"},
		{json: []byte(`["CREATE TABLE AS"]`), text: "CREATE TABLE IF NOT EXISTS t AS SELECT 1"},
	})
	plans, err := pgmo.ParseExplainJSON(got)
	if err != nil || len(plans) != 3 {
		t.Fatalf("%d plans, %v\n%s", len(plans), err, got)
	}
	if plans[0].Utility != "Notify" || plans[1].QueryText != "UPDATE t SET a = 1" || plans[2].Utility != "CREATE TABLE AS" {
		t.Errorf("plans:\n%s", got)
	}
}

// An analyzed MERGE into a partitioned table comes as invalid JSON, its counts
// inside "Target Tables": it is a plan all the same, and the document is JSON.
func TestMergePlansMergeTargets(t *testing.T) {
	got := mergePlans([]planDoc{{text: "MERGE", json: []byte(`[{"Plan": {"Node Type": "ModifyTable",
		"Target Tables": [{"Relation Name": "p1"}, "Tuples Inserted": 0, "Tuples Skipped": 0]}}]`)}})
	if plans, err := pgmo.ParseExplainJSON(got); err != nil || len(plans) != 1 || !json.Valid(got) {
		t.Errorf("%d plans, %v\n%s", len(plans), err, got)
	}
}

// A statement a DO INSTEAD NOTHING rule rewrites to nothing has an empty
// document: it adds no entry, and alone it makes no document.
func TestMergePlansWithoutPlan(t *testing.T) {
	empty := planDoc{json: []byte("[\n]"), text: "DELETE FROM t"}
	if got := mergePlans([]planDoc{empty}); got != nil {
		t.Errorf("alone: %s", got)
	}
	got := mergePlans([]planDoc{empty, {json: []byte(`[{"Plan": {"Node Type": "Result"}}]`), text: "SELECT 2"}, empty})
	plans, err := pgmo.ParseExplainJSON(got)
	if err != nil || len(plans) != 1 || plans[0].QueryText != "SELECT 2" {
		t.Errorf("%d plans, %v\n%s", len(plans), err, got)
	}
}

// A note numbers the plans as the document does, whatever number of them
// rules make of its statement.
func TestPlanNote(t *testing.T) {
	for _, c := range []struct {
		mode         planMode
		text         string
		first, count int
		want         string
	}{
		{planEstimated, "SELECT 1", 1, 1, "Plan 1: SELECT planned, not executed."},
		{planActual, "(SELECT 1)", 2, 1, "Plan 2: SELECT executed under EXPLAIN ANALYZE and rolled back."},
		{planEstimated, "INSERT INTO t VALUES (1)", 2, 2,
			"Plans 2 to 3: INSERT, which rules rewrite to 2 statements, planned, not executed."},
		{planActual, "UPDATE t SET a = 1", 1, 3,
			"Plans 1 to 3: UPDATE, which rules rewrite to 3 statements, executed under EXPLAIN ANALYZE and rolled back."},
		{planEstimated, "DELETE FROM t", 2, 0, "Statement 4 (DELETE) has no plan: a rule rewrites it to nothing (DO INSTEAD NOTHING)."},
		{planActual, "DELETE FROM t", 1, 0, "Statement 4 (DELETE) has no plan: a rule rewrites it to nothing (DO INSTEAD NOTHING)."},
	} {
		if got := planNote(c.mode, 4, c.text, c.first, c.count); got != c.want {
			t.Errorf("planNote(%v, %q, %d, %d) = %q", c.mode, c.text, c.first, c.count, got)
		}
	}
}

// An error's position moves from the EXPLAIN to the statement.
func TestShiftPosition(t *testing.T) {
	head := "EXPLAIN (FORMAT JSON)\n"
	err := shiftPosition(&pgconn.PgError{Position: int32(len(head)) + 8}, head)
	if pe, ok := errors.AsType[*pgconn.PgError](err); !ok || pe.Position != 8 {
		t.Errorf("shifted %v", err)
	}
	err = shiftPosition(&pgconn.PgError{Position: 3}, head)
	if pe, _ := errors.AsType[*pgconn.PgError](err); pe.Position != 0 {
		t.Errorf("in the head: %d", pe.Position)
	}
	plain := errors.New("x")
	if shiftPosition(plain, head) != plain {
		t.Error("not a PgError: changed")
	}
}
