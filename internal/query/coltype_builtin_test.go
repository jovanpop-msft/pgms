package query

import "testing"

func TestBuiltinTypeName(t *testing.T) {
	for oid, want := range map[uint32]string{23: "int4", 1007: "_int4", 1266: "timetz", oidMoney: "money", 2205: "regclass",
		2278: "void", 3615: "tsquery", 16384: "", 0: ""} {
		if got := BuiltinTypeName(oid); got != want {
			t.Errorf("BuiltinTypeName(%d) = %q, want %q", oid, got, want)
		}
	}
	for oid := range moreBuiltinTypes {
		if ty, ok := builtinTypes.TypeForOID(oid); ok {
			t.Errorf("%d is pgx's own %s: delete it", oid, ty.Name)
		}
	}
}

// The live check against the server's own typmodout is
// TestLiveBuiltinModifiers.
func TestBuiltinModifier(t *testing.T) {
	for _, c := range []struct {
		oid  uint32
		mod  int32
		want string
	}{
		{1700, (10<<16 | 2) + 4, "(10,2)"},
		{1231, (3<<16 | -2&0x7ff) + 4, "(3,-2)"},
		{1700, -1, ""},
		{1043, 54, "(50)"},
		{1042, 5, "(1)"},
		{1560, 8, "(8)"},
		{1184, 3, "(3)"},
		{1114, 0, "(0)"},
		{1186, 6<<16 | 0xffff, " year to month"},
		{1186, 0x7fff<<16 | 3, "(3)"},
		{1186, 0x1c00<<16 | 3, " hour to second(3)"},
		{23, -1, ""},
		{25, 9, ""},
	} {
		if got := builtinModifier(c.oid, c.mod); got != c.want {
			t.Errorf("builtinModifier(%d, %d) = %q, want %q", c.oid, c.mod, got, c.want)
		}
	}
}
