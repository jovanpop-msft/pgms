package sqlparse

import (
	"slices"
	"testing"

	"github.com/radix29/gokit/slicex"
)

// An argument list as CREATE FUNCTION takes it: modes on either side of the
// name, types of several words, arguments with no name.
func TestPLRoutineAt(t *testing.T) {
	for _, tc := range []struct {
		text    string
		want    []string // name:type
		trigger bool
	}{
		{"CREATE FUNCTION f(a int, OUT b text, c INOUT numeric(10,2), IN OUT d app.t)", []string{"a:int", "b:text", "c:numeric(10,2)", "d:app.t"}, false},
		{"CREATE FUNCTION f(int, double precision, character varying(3), timestamp with time zone, app.t, text[])",
			[]string{":int", ":double precision", ":character varying(3)", ":timestamp with time zone", ":app.t", ":text[]"}, false},
		{"CREATE FUNCTION f(a double precision, b time without time zone, set int)", []string{"a:double precision", "b:time without time zone", "set:int"}, false},
		{"CREATE FUNCTION f(a text DEFAULT 'x,y)', b int = (1 + 2), VARIADIC c int[] DEFAULT ARRAY[1, 2])", []string{"a:text", "b:int", "c:int[]"}, false},
		{"CREATE FUNCTION f(a int) RETURNS TABLE (b int, \"C d\" text) AS", []string{"a:int", "b:int", "C d:text"}, false},
		{"CREATE FUNCTION f() RETURNS pg_catalog.trigger LANGUAGE plpgsql AS", nil, true},
		{"CREATE FUNCTION f(a int, ", []string{"a:int"}, false},
		{"DO LANGUAGE plpgsql", nil, false},
	} {
		buf := []rune(tc.text)
		r := PLRoutineAt(buf, 0, len(buf))
		got := slicex.Map(r.Parameters, func(p PLVariable) string { return p.Name + ":" + p.Type })
		if !slices.Equal(got, tc.want) || r.Trigger != tc.trigger {
			t.Errorf("%s: %q trigger %v, want %q %v", tc.text, got, r.Trigger, tc.want, tc.trigger)
		}
	}
}
