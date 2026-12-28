package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/controls/editor"
)

// inBody puts a PL/pgSQL body's text in the CREATE around it.
func inBody(body string) string {
	return "SELECT 1;\nCREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $f$\n" + body + "\n$f$;\nSELECT 2;"
}

// inBlock puts statements in a body's block.
func inBlock(text string) string { return inBody("DECLARE v int;\nBEGIN\n" + text + "\nEND") }

// checkOffers fails unless text's completion holds every label of want
// (space-separated, '_' for a space) and none of not.
func checkOffers(t *testing.T, text, want, not string) {
	t.Helper()
	checkLabels(t, text, want, not, "_")
}

// checkLabels is checkOffers with space standing for one.
func checkLabels(t *testing.T, text, want, not, space string) {
	t.Helper()
	items, _ := complete(t, text)
	for _, w := range strings.Fields(want) {
		if _, ok := hasLabel(items, strings.ReplaceAll(w, space, " ")); !ok {
			t.Errorf("%s\nno %q in %q", text, w, itemRows(items))
		}
	}
	for _, w := range strings.Fields(not) {
		if w == "*" && len(items) > 0 {
			t.Errorf("%s\noffers %q, want nothing", text, itemRows(items))
		}
		if _, ok := hasLabel(items, strings.ReplaceAll(w, space, " ")); ok {
			t.Errorf("%s\noffers %q", text, w)
		}
	}
}

// Which bodies complete, and as what: SQL and PL/pgSQL, wherever the LANGUAGE
// is; no other language and no dollar quote that is a string.
func TestCompletionInsideBodies(t *testing.T) {
	for _, tc := range []struct{ text, want, not string }{
		{"DO $$ BEGIN SELECT * FROM ite| END $$", "items", ""},
		{"DO $$ BEGIN PERF| END $$", "PERFORM", ""},
		{"DO $$BEGIN PERF|", "PERFORM", ""},
		{"DO $$|$$", "", "*"},
		{"DO $$be|$$", "BEGIN", ""},
		{"DO $|$ BEGIN END $$", "", "*"},
		{"DO LANGUAGE plperl $$ SEL| $$", "", "*"},
		{"DO $$ SEL| $$ LANGUAGE plperl", "", "*"},
		{"CREATE FUNCTION f() RETURNS int AS $$ SEL| $$ LANGUAGE sql", "SELECT", ""},
		{"CREATE FUNCTION f() RETURNS int AS $$ PERF| $$ LANGUAGE sql", "", "*"},
		{"CREATE FUNCTION f() RETURNS int AS $$ SELECT 1; SELECT cus| FROM orders; SELECT 2 $$ LANGUAGE sql", "customer", ""},
		{"CREATE PROCEDURE p() LANGUAGE sql AS $$ SELECT 1; SELECT | FROM orders $$; SELECT 1 FROM items", "customer", "sku"},
		{"CREATE FUNCTION f(a text DEFAULT $$ SEL| $$)", "", "*"},
		{"DO $$ BEGIN EXECUTE $q$ SEL| $q$; END $$", "", "*"},
		{"DO $$ BEGIN RAISE NOTICE 'sel|'; END $$", "", "*"},
		{"DO $$ BEGIN NULL; -- sel|\nEND $$", "", "*"},
		{"DO $$ BEGIN NULL; END $$; SEL|", "SELECT", ""},
	} {
		checkOffers(t, tc.text, tc.want, tc.not)
	}
}

// A statement starts after ';' and the words that open a block or a branch,
// and offers what that block takes.
func TestCompletionPLpgSQLStatementStarts(t *testing.T) {
	for _, before := range []string{"", "v := 1;", "IF v > 1 THEN", "IF v > 1 THEN NULL; ELSIF v = 0 THEN", "IF v > 1 THEN NULL; ELSE",
		"LOOP", "<<l>>", "<<l>> LOOP", "WHILE v > 0 LOOP", "FOR r IN SELECT * FROM orders LOOP", "DECLARE x int; BEGIN",
		"CASE v WHEN 1 THEN", "CASE WHEN CASE v WHEN 1 THEN true END THEN", "BEGIN NULL; EXCEPTION WHEN OTHERS THEN",
		"/* a */ -- b\n"} {
		checkOffers(t, inBlock(before+" p|"), "PERFORM", "")
		checkOffers(t, inBlock(before+" ra|"), "RAISE RAISE_NOTICE", "")
		checkOffers(t, inBlock(before+" sel|\nv := 2;"), "SELECT", "")
	}
	for _, tc := range []struct{ body, want, not string }{
		{"DECLARE v int; b|", "BEGIN", ""},
		{"DECLARE v|", "", "*"},
		{"#variable_conflict use_column\nd|", "DECLARE", ""},
		{"BEGIN e|", "END EXCEPTION", "END_IF ELSE"},
		{"BEGIN NULL; EXCEPTION w|", "WHEN", ""},
		{"BEGIN NULL; EXCEPTION WHEN o|", "OTHERS", ""},
		{"BEGIN IF true THEN NULL; e|", "END_IF ELSIF ELSE", "END EXCEPTION"},
		{"BEGIN IF true THEN NULL; END IF; e|", "END EXCEPTION", "END_IF"},
		{"BEGIN CASE v WHEN 1 THEN NULL; e|", "END_CASE ELSE", "END_IF"},
		{"BEGIN CASE v WHEN 1 THEN NULL; w|", "WHEN", ""},
		{"BEGIN LOOP NULL; e|", "END_LOOP EXIT", "END_IF"},
		{"BEGIN LOOP NULL; END l|", "LOOP", ""},
		{"BEGIN v|", "", "VALUES VACUUM"},
		{"BEGIN sav|", "", "*"},
	} {
		checkOffers(t, inBody(tc.body), tc.want, tc.not)
	}
	// The THEN and ELSE of an expression's CASE, and a MERGE's THEN, start no
	// statement.
	checkOffers(t, inBlock("v := CASE WHEN true THEN p|"), "", "PERFORM")
	checkOffers(t, inBlock("v := CASE WHEN true THEN 1 ELSE p|"), "", "PERFORM")
	checkOffers(t, inBlock("MERGE INTO orders o USING items i ON true WHEN MATCHED THEN UPDATE SET |"), "customer", "sku")
}

// Each statement completes as the SQL it runs.
func TestCompletionPLpgSQLExpressions(t *testing.T) {
	for _, text := range []string{"v := no|", "v = no|", "a[1] := no|", "a[no|", "NEW.x := no|", "IF no|", "IF v > no|",
		"IF false THEN NULL; ELSIF no|", "WHILE no|", "PERFORM no|", "RETURN no|", "RETURN NEXT no|", "RETURN QUERY EXECUTE no|",
		"EXECUTE no|", "EXECUTE 'x' INTO v USING no|", "FOR i IN 1..no|", "FOR i IN REVERSE no|", "FOR r IN no|",
		"FOR r IN EXECUTE no|", "FOREACH v IN ARRAY no|", "RAISE NOTICE 'x %', no|", "RAISE EXCEPTION USING HINT = no|",
		"RAISE EXCEPTION 'x %', 1 USING HINT = 'a', DETAIL := no|", "ASSERT no|", "EXIT WHEN no|", "CONTINUE l WHEN no|",
		"CASE no|", "CASE v WHEN no|", "CASE v WHEN 1 THEN NULL; WHEN no|", "OPEN c(no|", "OPEN c FOR EXECUTE no|"} {
		checkOffers(t, inBlock(text+"\n"), "now", "VIEW")
	}
	checkOffers(t, inBody("DECLARE v timestamptz := no|"), "now", "")
	checkOffers(t, inBody("DECLARE v timestamptz NOT NULL DEFAULT no|"), "now", "")

	for _, text := range []string{"SELECT | FROM orders;", "SELECT | INTO v FROM orders;", "SELECT customer INTO STRICT v FROM orders WHERE |;",
		"SELECT INTO v | FROM orders;", "SELECT id, total INTO v, r.b FROM orders WHERE |;", "PERFORM | FROM orders;", "v := | FROM orders;", "FOR r IN SELECT | FROM orders LOOP",
		"FOR r IN SELECT * FROM orders WHERE | LOOP NULL; END LOOP;", "RETURN QUERY SELECT | FROM orders;", "OPEN c FOR SELECT | FROM orders;",
		"IF EXISTS (SELECT 1 FROM orders WHERE |) THEN", "IF false THEN SELECT | FROM orders; END IF;",
		"UPDATE orders SET total = 1 WHERE | RETURNING id INTO v;", "SELECT * FROM orders WHERE |", "SELECT 1 FROM items; SELECT | FROM orders; SELECT 1 FROM items;"} {
		checkOffers(t, inBlock(text), "customer", "sku")
	}
	checkOffers(t, inBody("DECLARE c CURSOR FOR SELECT | FROM orders; BEGIN"), "customer", "")

	for _, tc := range []struct{ text, want, not string }{
		{"PERFORM * FROM |;", "orders items", ""},
		{"INSERT INTO |;", "orders", ""},
		{"INSERT INTO orders (|", "customer", ""},
		{"CALL |;", "app", "orders"},
		{"SELECT id INTO |;", "v", "FOUND id"},
		{"SELECT id INTO ord|;", "", "*"},
		{"SELECT id INTO v, ord|;", "", "*"},
		{"SELECT id INTO STRICT |;", "v", "FOUND id"},
		{"SELECT id INTO STRICT ord|;", "", "*"},
		{"SELECT id INTO v f|", "FROM", ""},
		{"FETCH c INTO ord|;", "", "*"},
		{"r.|", "", "*"},
		{"FOR |", "v", "FOUND"},
		{"FOR r |", "IN", ""},
		{"FOR r IN |", "SELECT EXECUTE REVERSE", ""},
		{"FOR r IN SELECT * FROM orders |", "LOOP WHERE", ""},
		{"WHILE v > 1 l|", "LOOP", ""},
		{"WHILE f(l|", "", "LOOP"},
		{"IF v > 1 t|", "THEN", "LOOP"},
		{"FOREACH v |", "IN_ARRAY", "IN"},
		{"RETURN |", "QUERY NEXT", ""},
		{"RETURN QUERY |", "SELECT EXECUTE", "QUERY"},
		{"RETURN qu|", "QUERY", ""},
		{"RAISE |", "NOTICE EXCEPTION", ""},
		{"RAISE NOTICE |", "", "*"},
		{"GET DIAGNOSTICS ord|", "", "*"},
		{"EXIT w|", "WHEN", ""},
		{"v := app.|", "items", ""},
	} {
		checkOffers(t, inBlock(tc.text), tc.want, tc.not)
	}
	checkOffers(t, inBody("DECLARE v in|"), "int4 integer", "")
	checkOffers(t, inBody("DECLARE v CONSTANT in|"), "int4 integer", "")
	checkOffers(t, inBody("DECLARE c CURSOR FOR |"), "SELECT", "")
	checkOffers(t, inBody("DECLARE v int |"), "", "*")
}

// A handler's WHEN and OR take a condition, what follows one OR or THEN, and the
// conditions are the server version's.
func TestCompletionPLpgSQLConditions(t *testing.T) {
	for _, tc := range []struct{ text, want, not string }{
		{"WHEN |", "OTHERS SQLSTATE division_by_zero", "OR THEN"},
		{"WHEN div|", "division_by_zero", ""},
		{"WHEN DIV|", "division_by_zero", ""},
		{"WHEN viol|", "unique_violation", ""},
		{"WHEN \"div|", "division_by_zero", ""},
		{"WHEN division_by_zero |", "", "*"},
		{"WHEN division_by_zero o|", "OR", "OTHERS"},
		{"WHEN division_by_zero t|", "THEN", "too_many_rows"},
		{"WHEN division_by_zero OR uniq|", "unique_violation", ""},
		{"WHEN SQLSTATE d|", "", "*"},
		{"WHEN SQLSTATE '22012' t|", "THEN", "too_many_rows"},
		{"WHEN no_d|", "no_data_found", "no_data"},
		{"WHEN division_by_zero THEN div|", "", "division_by_zero"},
		{"WHEN OTHERS THEN RAISE div|", "division_by_zero", ""},
		{"WHEN OTHERS THEN RAISE n|", "NOTICE not_null_violation", "no_data"},
		{"WHEN OTHERS THEN RAISE EXCEPTION uniq|", "unique_violation", ""},
		{"WHEN OTHERS THEN RAISE EXCEPTION o|", "", "OTHERS"},
		{"WHEN OTHERS THEN RAISE EXCEPTION sqls|", "SQLSTATE", ""},
		{"WHEN OTHERS THEN RAISE unique_violation d|", "", "*"},
	} {
		checkLabels(t, inBody("BEGIN NULL; EXCEPTION "+tc.text), tc.want, tc.not, "~")
	}
	inv := testInventory()
	for version, want := range map[pgmo.ServerVersion]string{
		0:                 "snapshot_too_old transaction_timeout file_name_too_long",
		pgmo.PostgreSQL16: "snapshot_too_old",
		pgmo.PostgreSQL17: "transaction_timeout",
		pgmo.PostgreSQL18: "transaction_timeout file_name_too_long",
	} {
		inv.version = version
		items, _ := completeIn(t, inv, inBody("BEGIN NULL; EXCEPTION WHEN |"))
		for _, name := range []string{"snapshot_too_old", "transaction_timeout", "file_name_too_long"} {
			if _, ok := hasLabel(items, name); ok != slices.Contains(strings.Fields(want), name) {
				t.Errorf("%v: %s offered = %v", version, name, ok)
			}
		}
	}
}

// A "*" in a body is written out as anywhere else.
func TestCompletionPLpgSQLStar(t *testing.T) {
	items, _ := complete(t, inBlock("FOR r IN SELECT *| FROM orders LOOP NULL; END LOOP;"))
	if len(items) != 1 || items[0].Text != "id, customer, total" {
		t.Errorf("items = %+v", items)
	}
}

// New Function's editor holds the body alone, in its picker's language.
func TestCompletionBodyEditorFollowsTheLanguage(t *testing.T) {
	for _, tc := range []struct {
		lang, text string
		want       []string
	}{
		{"plpgsql", "BEGIN PERF", []string{"PERFORM"}},
		{"sql", "BEGIN PERF", nil},
		{"sql", "SELECT 1; SEL", []string{"SELECT"}},
		{"plperl", "SEL", nil},
	} {
		c := &sqlCompletion{app: newTestApp(), language: func() string { return tc.lang }}
		pos, ok := c.positionAt(editor.CompletionRequest{Lines: [][]rune{[]rune(tc.text)}, Col: len(tc.text)})
		var got []string
		if ok {
			for _, it := range c.candidates(pos, testInventory()) {
				got = append(got, it.Label)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s %q: %q, want %q", tc.lang, tc.text, got, tc.want)
		}
	}
}
