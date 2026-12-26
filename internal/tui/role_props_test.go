package tui

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/propsheet"
)

// Password expires takes blank and infinity (never), -infinity, and a local
// date with or without a time or an offset; anything else, or a year past
// 9999, is refused.
func TestParseValidUntil(t *testing.T) {
	for in, want := range map[string]time.Time{
		"":                           {},
		" Infinity ":                 {},
		"-infinity":                  pgmo.ValidUntilNegativeInfinity,
		"2027-06-30":                 time.Date(2027, 6, 30, 0, 0, 0, 0, time.Local),
		"2027-06-30 18:00":           time.Date(2027, 6, 30, 18, 0, 0, 0, time.Local),
		"2027-06-30 18:00:05 +02":    time.Date(2027, 6, 30, 16, 0, 5, 0, time.UTC),
		"2027-06-30 18:00:05 -03:30": time.Date(2027, 6, 30, 21, 30, 5, 0, time.UTC),
	} {
		got, err := parseValidUntil(in)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseValidUntil(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"tomorrow", "2027-13-01", "30/06/2027"} {
		if _, err := parseValidUntil(in); err == nil {
			t.Errorf("parseValidUntil(%q) accepted", in)
		}
	}
	// What the row shows reads back as the same instant.
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	if got, err := parseValidUntil(validUntil(at)); err != nil || !got.Equal(at) {
		t.Errorf("round trip of %v: %v, %v", at, got, err)
	}
}

// testRoleRows builds the General page's rows over a LOGIN role with no
// limit and no expiry.
func testRoleRows() roleRows {
	return roleRows{
		login: propsheet.Check("Can log in", true), superuser: propsheet.Check("Superuser", false),
		createDB: propsheet.Check("Create databases", false), createRole: propsheet.Check("Create roles", false),
		inherit: propsheet.Check("Inherit", true), replication: propsheet.Check("Replication", false),
		bypassRLS:  propsheet.Check("Bypass", false),
		connLimit:  propsheet.Int("Connection limit", -1, -1, 1<<31-1, ""),
		validUntil: propsheet.Text("Password expires", "", 28),
		password:   propsheet.Password("New password", 28), confirm: propsheet.Password("Confirm password", 28),
		clearPassword: propsheet.Check("Remove the password", false),
	}
}

// Untouched rows alter nothing; each edited one sets exactly its attribute.
func TestRoleAttributesOnlyEdited(t *testing.T) {
	r := testRoleRows()
	if a := r.attributes(); a != (pgmo.RoleAttributes{}) {
		t.Fatalf("untouched rows produced %+v", a)
	}
	r.login.Edit(false)
	r.createDB.Edit(true)
	r.connLimit.Edit("5")
	r.validUntil.Edit("infinity")
	a := r.attributes()
	if a.CanLogin == nil || *a.CanLogin || a.CreateDB == nil || !*a.CreateDB || a.ConnectionLimit == nil ||
		*a.ConnectionLimit != 5 || a.ValidUntil == nil || !a.ValidUntil.IsZero() || a.Superuser != nil || a.Inherit != nil {
		t.Errorf("attributes %+v", a)
	}
}

// The password must match its confirmation, and cannot be both typed and
// removed.
func TestRolePasswordError(t *testing.T) {
	r := testRoleRows()
	if r.passwordError() != nil {
		t.Fatal("blank rows refused")
	}
	r.password.Edit("s3cret")
	if r.passwordError() == nil {
		t.Error("an unconfirmed password accepted")
	}
	r.confirm.Edit("s3cret")
	if err := r.passwordError(); err != nil {
		t.Errorf("a confirmed password refused: %v", err)
	}
	r.clearPassword.Edit(true)
	if r.passwordError() == nil {
		t.Error("a password typed and removed at once accepted")
	}
}

// A row unions every grantor's grant of one membership; self is left out;
// Members leaves out a predefined role that is not already a member; the
// INHERIT default is the member's attribute.
func TestMembershipRows(t *testing.T) {
	pgMonitor := &pgmo.Role{OID: 3373, Name: "pg_monitor", Inherit: true}
	roles := []*pgmo.Role{
		{OID: 20000, Name: "alice", Inherit: false},
		{OID: 20001, Name: "bob", Inherit: true},
		pgMonitor,
		{OID: 6171, Name: "pg_database_owner"},
		{OID: 20002, Name: "staff", Inherit: true},
	}
	if !pgMonitor.IsPredefined() {
		t.Fatal("setup: pg_monitor is not predefined")
	}
	memberOf := []pgmo.RoleMembership{
		{Role: "staff", Member: "alice", Grantor: "postgres", Admin: false, Inherit: true, Set: true},
		{Role: "staff", Member: "alice", Grantor: "bob", Admin: true, Inherit: false, Set: false},
		{Role: "pg_monitor", Member: "alice", Grantor: "", Set: true},
	}
	rows := membershipRows("alice", roles, memberOf, true)
	names := slicex.Map(rows, func(r *membershipRow) string { return r.other })
	if want := []string{"pg_monitor", "staff", "bob"}; !slices.Equal(names, want) {
		t.Fatalf("Member Of rows %q, want %q (held first, no pg_database_owner)", names, want)
	}
	staff := rows[1]
	if staff.loaded != (membershipState{granted: true, admin: true, inherit: true, set: true}) ||
		!slices.Equal(staff.grantors, []string{"postgres", "bob"}) || staff.inheritDefault {
		t.Errorf("staff row %+v, want the union of both grants, alice's INHERIT default (false)", staff)
	}
	if rows[0].grantors[0] != "(dropped role)" || rows[2].loaded.granted {
		t.Errorf("pg_monitor %+v, bob %+v", rows[0], rows[2])
	}

	members := membershipRows("staff", roles, []pgmo.RoleMembership{{Role: "staff", Member: "alice"}}, false)
	names = nil
	for _, r := range members {
		names = append(names, r.other)
	}
	if want := []string{"alice", "bob"}; !slices.Equal(names, want) {
		t.Errorf("Members rows %q, want %q (no pg_monitor, no staff)", names, want)
	}
	if members[0].inheritDefault || !members[1].inheritDefault {
		t.Errorf("INHERIT defaults %v %v, want the members' own", members[0].inheritDefault, members[1].inheritDefault)
	}
}

// What each change of one membership writes, on 16+ and on 15.
func TestMembershipWrites(t *testing.T) {
	g := func(admin, inherit, set bool) membershipState {
		return membershipState{granted: true, admin: admin, inherit: inherit, set: set}
	}
	none := membershipState{}
	for _, tc := range []struct {
		name     string
		was, now membershipState
		v16      bool
		want     string
	}{
		{"unchanged", g(false, true, true), g(false, true, true), true, ""},
		{"never granted", none, none, true, ""},
		{"revoke", g(true, true, true), none, true, "remove"},
		{"grant with defaults", none, g(false, true, true), true, "add{}"},
		{"grant admin, no inherit, no set", none, g(true, false, false), true, "add{admin=true inherit=false set=false}"},
		{"16: admin off", g(true, true, true), g(false, true, true), true, "remove ADMIN"},
		{"16: set off", g(false, true, true), g(false, true, false), true, "remove SET"},
		{"16: admin on, the rest shown off", g(false, false, false), g(true, false, false), true, "add{admin=true inherit=false set=false}"},
		{"16: admin on", g(false, true, true), g(true, true, true), true, "add{admin=true}"},
		{"16: set on for inherit", g(false, true, false), g(false, false, true), true, "remove INHERIT, add{inherit=false set=true}"},
		{"15: admin on", g(false, true, true), g(true, false, false), false, "add{admin=true}"},
		{"15: admin off", g(true, true, true), g(false, false, false), false, "remove ADMIN"},
		{"15: unshown options", g(false, true, true), g(false, false, false), false, ""},
		{"15: grant", none, g(false, false, false), false, "add{}"},
	} {
		ws := membershipWrites("staff", "alice", tc.was, tc.now, true, tc.v16)
		got := ""
		for _, w := range ws {
			if w.granted != "staff" || w.member != "alice" {
				t.Errorf("%s: write on %s for %s", tc.name, w.granted, w.member)
			}
			if got != "" {
				got += ", "
			}
			got += describeMembershipWrite(w)
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func describeMembershipWrite(w membershipWrite) string {
	if w.remove != nil {
		if w.remove.Option != "" {
			return "remove " + string(w.remove.Option)
		}
		return "remove"
	}
	var parts []string
	opt := func(name string, b *bool) {
		if b != nil {
			parts = append(parts, name+"="+boolWord(*b))
		}
	}
	opt("admin", w.add.Admin)
	opt("inherit", w.add.Inherit)
	opt("set", w.add.Set)
	s := "add{"
	for i, p := range parts {
		if i > 0 {
			s += " "
		}
		s += p
	}
	return s + "}"
}

func boolWord(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// Granting fills a new grant's defaults, revoking clears the options, and an
// option ticked on a row not granted grants it without undoing the tick.
func TestFollowMembershipToggles(t *testing.T) {
	rows := []*membershipRow{{other: "staff", inheritDefault: false}}
	columns, toggles := membershipColumns(true, true)
	grid := propsheet.NewToggleGrid(columns, toggles, 5)
	grid.SetRows([][]string{{"staff", ""}}, [][]bool{{false, false, false, false}})
	followMembershipToggles(grid, rows, true)

	grid.Toggle(0, memberGranted)
	if got := grid.Values()[0]; !slices.Equal(got, []bool{true, false, false, true}) {
		t.Errorf("after Granted: %v, want granted with SET and alice's INHERIT default (off)", got)
	}
	grid.Toggle(0, memberAdmin)
	grid.Toggle(0, memberGranted)
	if got := grid.Values()[0]; !slices.Equal(got, []bool{false, false, false, false}) {
		t.Errorf("after revoking: %v, want every option cleared", got)
	}
	grid.Toggle(0, memberInherit)
	if got := grid.Values()[0]; !slices.Equal(got, []bool{true, false, true, true}) {
		t.Errorf("after ticking Inherit alone: %v, want granted, Inherit kept, SET defaulted", got)
	}
	if !grid.Dirty() {
		t.Error("toggled grid is clean")
	}

	// 15: two toggle columns, no defaults to fill.
	columns, toggles = membershipColumns(false, false)
	if !slices.Equal(columns, []string{"Member", "Granted", "Admin", "Grantors"}) || !slices.Equal(toggles, []int{1, 2}) {
		t.Errorf("15 columns %q toggles %v", columns, toggles)
	}
	grid = propsheet.NewToggleGrid(columns, toggles, 5)
	grid.SetRows([][]string{{"bob", ""}}, [][]bool{{false, false}})
	followMembershipToggles(grid, rows, false)
	grid.Toggle(0, memberAdmin)
	if got := grid.Values()[0]; !slices.Equal(got, []bool{true, true}) {
		t.Errorf("15, after Admin: %v, want granted with admin", got)
	}
}

// The General page's rows follow the gate: on 16 a CREATEROLE role with ADMIN
// OPTION on the role may change LOGIN and the limit but not CREATEDB, which
// it lacks itself, nor SUPERUSER; on its own role (no ADMIN OPTION on
// itself) nothing but the password.
func TestRoleRowsGate(t *testing.T) {
	sc := probedConn(t, pgmo.PostgreSQL16)
	f := gate.FactsOf(sc)
	readOnly := func(r roleRows) map[string]bool {
		return map[string]bool{
			"login": r.login.ReadOnly(), "superuser": r.superuser.ReadOnly(), "createdb": r.createDB.ReadOnly(),
			"createrole": r.createRole.ReadOnly(), "inherit": r.inherit.ReadOnly(), "replication": r.replication.ReadOnly(),
			"bypassrls": r.bypassRLS.ReadOnly(), "connlimit": r.connLimit.ReadOnly(), "validuntil": r.validUntil.ReadOnly(),
			"password": r.password.ReadOnly(),
		}
	}
	managed := testRoleRows()
	managed.gate(f, gate.Target{Role: "managed"}, pgmo.PostgreSQL16)
	want := map[string]bool{"superuser": true, "createdb": true, "replication": true, "bypassrls": true}
	if got := readOnly(managed); !maps.Equal(got, withFalse(got, want)) {
		t.Errorf("managed role: read-only %v, want %v", got, want)
	}
	self := testRoleRows()
	self.gate(f, gate.Target{Role: "app"}, pgmo.PostgreSQL16)
	for k, ro := range readOnly(self) {
		if ro != (k != "password") {
			t.Errorf("own role: %s read-only %v", k, ro)
		}
	}
	// Unprobed: every row offered.
	open := testRoleRows()
	open.gate(gate.Facts{}, gate.Target{Role: "x"}, pgmo.PostgreSQL16)
	for k, ro := range readOnly(open) {
		if ro {
			t.Errorf("unprobed: %s read-only", k)
		}
	}
}

// withFalse is want with every key of got it lacks set false.
func withFalse(got, want map[string]bool) map[string]bool {
	out := maps.Clone(want)
	for k := range got {
		if _, ok := out[k]; !ok {
			out[k] = false
		}
	}
	return out
}
