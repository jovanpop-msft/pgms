//go:build livedb

package query

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// TestLiveBuiltinModifiers holds the names decoded here to the server's: each
// built-in type taking a modifier, and an array of it, as RowDescription
// sends it, against its typmodout.
func TestLiveBuiltinModifiers(t *testing.T) {
	s := liveSession(t)
	for _, c := range []struct{ typ, want string }{
		{"numeric(10,2)", "numeric(10,2)"}, {"numeric(3,-2)", "numeric(3,-2)"}, {"numeric(5)", "numeric(5,0)"},
		{"numeric(1000,1000)", "numeric(1000,1000)"}, {"numeric(2,-1000)", "numeric(2,-1000)"}, {"numeric", "numeric"},
		{"varchar(50)", "varchar(50)"}, {"varchar", "varchar"}, {"char(1)", "bpchar(1)"}, {"bpchar", "bpchar"},
		{"bit(8)", "bit(8)"}, {"varbit(9)", "varbit(9)"}, {"varbit", "varbit"},
		{"time(0)", "time(0)"}, {"timetz(1)", "timetz(1)"}, {"timestamp(2)", "timestamp(2)"}, {"timestamptz(3)", "timestamptz(3)"},
		{"interval", "interval"}, {"interval(3)", "interval(3)"},
		{"interval year", "interval year"}, {"interval month", "interval month"}, {"interval day", "interval day"},
		{"interval hour", "interval hour"}, {"interval minute", "interval minute"}, {"interval second", "interval second"},
		{"interval year to month", "interval year to month"}, {"interval day to hour", "interval day to hour"},
		{"interval day to minute", "interval day to minute"}, {"interval day to second(2)", "interval day to second(2)"},
		{"interval hour to minute", "interval hour to minute"}, {"interval hour to second", "interval hour to second"},
		{"interval minute to second(6)", "interval minute to second(6)"},
	} {
		res := s.Execute(context.Background(), "SELECT NULL::"+c.typ+" AS a, NULL::"+c.typ+"[] AS b")
		if res.HasErrors() || len(res.Sets) != 1 {
			t.Fatalf("%s: %q", c.typ, texts(res))
		}
		rs := res.Sets[0]
		if want := []string{c.want, "_" + c.want}; !slices.Equal(rs.ColumnTypes, want) {
			t.Errorf("%s: types %q, want %q", c.typ, rs.ColumnTypes, want)
		}
		base, _, _ := strings.Cut(strings.Fields(c.want)[0], "(")
		var out string
		if rs.columnMods[0] >= 0 {
			if err := s.conn.QueryRow(context.Background(), "SELECT pg_catalog."+base+"typmodout($1::pg_catalog.int4)::pg_catalog.text",
				unprepared, rs.columnMods[0]).Scan(&out); err != nil {
				t.Fatalf("%s: %v", c.typ, err)
			}
		}
		out = strings.TrimSuffix(strings.TrimSuffix(out, " with time zone"), " without time zone")
		if got := strings.TrimPrefix(rs.ColumnTypes[0], base); got != out {
			t.Errorf("%s: modifier %q, the server's %q", c.typ, got, out)
		}
	}
}

// TestLiveRemovedTypeNames: a user type the script goes on to drop, or whose
// creation it rolls back, is named, by the name it had then; a modifier of a
// user type is the server's to word.
func TestLiveRemovedTypeNames(t *testing.T) {
	s := liveSession(t)
	ctx := context.Background()
	res := s.Execute(ctx, `CREATE TYPE pg_temp.w105 AS ENUM ('a'); SELECT 'a'::pg_temp.w105; DROP TYPE pg_temp.w105;
		BEGIN; CREATE TYPE pg_temp.w105b AS ENUM ('b'); SELECT 'b'::pg_temp.w105b; SELECT 'b'::pg_temp.w105b; ROLLBACK`)
	if res.HasErrors() || len(res.Sets) != 3 || res.Tx != TxIdle {
		t.Fatalf("tx %v %q", res.Tx, texts(res))
	}
	for i, want := range []string{"w105", "w105b", "w105b"} {
		if got := res.Sets[i].ColumnTypes[0]; got != want && !strings.HasSuffix(got, "."+want) {
			t.Errorf("set %d: type %q, want %s", i+1, got, want)
		}
	}
	res = s.Execute(ctx, `BEGIN;
		CREATE TYPE pg_temp.vc;
		CREATE FUNCTION pg_temp.vcin(cstring, oid, int4) RETURNS pg_temp.vc LANGUAGE internal IMMUTABLE STRICT AS 'varcharin';
		CREATE FUNCTION pg_temp.vcout(pg_temp.vc) RETURNS cstring LANGUAGE internal IMMUTABLE STRICT AS 'varcharout';
		CREATE TYPE pg_temp.vc (INPUT = pg_temp.vcin, OUTPUT = pg_temp.vcout, TYPMOD_IN = varchartypmodin, TYPMOD_OUT = varchartypmodout, LIKE = varchar);
		CREATE TEMP TABLE vct (a pg_temp.vc(5), b pg_temp.vc) ON COMMIT DROP;
		SELECT a, b, a FROM vct;
		ROLLBACK`)
	if res.HasErrors() || len(res.Sets) != 1 {
		t.Fatalf("%q", texts(res))
	}
	got := res.Sets[0].ColumnTypes
	if !strings.HasSuffix(got[0], "vc(5)") || !strings.HasSuffix(got[1], "vc") || got[2] != got[0] {
		t.Errorf("types %q", got)
	}
}
