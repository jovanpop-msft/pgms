package tui

import (
	"context"
	"slices"
	"testing"

	"github.com/radix29/pgmo"
)

var schemaPrivs = []pgmo.Privilege{pgmo.PrivilegeUsage, pgmo.PrivilegeCreate}

// A cell cycles (none) → Grant → Grant With Grant → (none): no DENY,
// and no grant option for PUBLIC.
func TestPrivStateCycle(t *testing.T) {
	for grantee, want := range map[string][]string{
		"alice": {"Grant", "Grant With Grant", "(none)"},
		"":      {"Grant", "(none)", "Grant"}, // PUBLIC takes no grant option
	} {
		e := privEditsFor(grantee, schemaPrivs, nil)[0]
		var seen []string
		for range 3 {
			e.current = e.current.next(e.grantee)
			seen = append(seen, e.current.String())
		}
		if !slices.Equal(seen, want) {
			t.Errorf("%q: cycle %q, want %q", grantee, seen, want)
		}
	}
}

// A privilege any grantor gave is held; the grant option if any gave it; every
// grantor named once.
func TestPrivEditsForMergesGrantors(t *testing.T) {
	grants := []pgmo.PrivilegeGrant{
		{Grantee: "r", Grantor: "a", Privilege: pgmo.PrivilegeUsage},
		{Grantee: "r", Grantor: "b", Privilege: pgmo.PrivilegeUsage, Grantable: true},
		{Grantee: "r", Grantor: "a", Privilege: pgmo.PrivilegeUsage},
		{Grantee: "other", Grantor: "a", Privilege: pgmo.PrivilegeCreate},
	}
	e := privEditsFor("r", schemaPrivs, grants)
	if e[0].orig != privGrantWith || e[0].current != privGrantWith || e[0].grantors != "a, b" {
		t.Errorf("USAGE %+v", *e[0])
	}
	if e[1].orig != privNone || e[1].grantors != "" {
		t.Errorf("CREATE %+v: another grantee's grant leaked in", *e[1])
	}
	if got := privSummary(e); got != "USAGE*" {
		t.Errorf("summary %q", got)
	}
}

// PUBLIC first, then grantees in ACL order (a role the list lacks included),
// then the other roles; each typed.
func TestPrivGranteesOrder(t *testing.T) {
	roles := []*pgmo.Role{{Name: "pg_monitor", OID: 3373}, {Name: "alice", OID: 16384, CanLogin: true}, {Name: "bob", OID: 16385}}
	grants := []pgmo.PrivilegeGrant{{Grantee: "bob"}, {Grantee: ""}, {Grantee: "ghost"}}
	got := privGrantees(roles, grants)
	var names, kinds []string
	for _, g := range got {
		names, kinds = append(names, g.label()), append(kinds, g.Kind)
	}
	if want := []string{"PUBLIC", "bob", "ghost", "pg_monitor", "alice"}; !slices.Equal(names, want) {
		t.Errorf("order %q, want %q", names, want)
	}
	if want := []string{"Everyone", "Group role", "Role", "Predefined role", "Login role"}; !slices.Equal(kinds, want) {
		t.Errorf("kinds %q, want %q", kinds, want)
	}
}

// Each kind of change is one statement naming every privilege that takes it;
// nothing changed, nothing sent; never CASCADE.
func TestPrivTransitions(t *testing.T) {
	cell := func(p pgmo.Privilege, from, to privState) *privEdit {
		return &privEdit{privilege: p, orig: from, current: to}
	}
	got := privTransitions("r", []*privEdit{
		cell("A", privNone, privGrant),
		cell("B", privNone, privGrantWith),
		cell("C", privGrant, privGrantWith),
		cell("D", privGrantWith, privGrant),
		cell("E", privGrant, privNone),
		cell("F", privGrantWith, privNone),
		cell("G", privGrant, privGrant),
		cell("H", privNone, privGrant),
	})
	want := []pgmo.PrivilegeChange{
		{Action: pgmo.ActionGrant, Privileges: []pgmo.Privilege{"A", "H"}, Grantees: []string{"r"}},
		{Action: pgmo.ActionGrant, Privileges: []pgmo.Privilege{"B", "C"}, Grantees: []string{"r"}, GrantOption: true},
		{Action: pgmo.ActionRevoke, Privileges: []pgmo.Privilege{"D"}, Grantees: []string{"r"}, GrantOption: true},
		{Action: pgmo.ActionRevoke, Privileges: []pgmo.Privilege{"E", "F"}, Grantees: []string{"r"}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d statements %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i].Action != want[i].Action || !slices.Equal(got[i].Privileges, want[i].Privileges) ||
			!slices.Equal(got[i].Grantees, want[i].Grantees) || got[i].GrantOption != want[i].GrantOption || got[i].Cascade {
			t.Errorf("statement %d %+v, want %+v", i, got[i], want[i])
		}
	}
	if got := privTransitions("r", []*privEdit{cell("A", privGrant, privGrant)}); got != nil {
		t.Errorf("unchanged cells sent %+v", got)
	}
}

// The form: toggling a cell makes the page dirty and its apply sends the
// grantee's change; Revert puts every cell back; grantees go in list order.
func TestPrivilegesFormApplyAndRevert(t *testing.T) {
	roles := []*pgmo.Role{{Name: "a"}, {Name: "b"}}
	var sent []pgmo.PrivilegeChange
	f, apply := buildPrivilegesForm(roles, schemaPrivs, nil, true, func(_ context.Context, c pgmo.PrivilegeChange) error {
		sent = append(sent, c)
		return nil
	})
	grids := f.Grids()
	grantees, privs := grids[0], grids[1]
	if f.Dirty() {
		t.Fatal("a fresh page is dirty")
	}
	toggle := func(granteeRow, privRow int) {
		grantees.SetSelectedRow(granteeRow)
		grantees.OnSelectRow(granteeRow)
		privs.OnActivateCell(privRow, 1)
	}
	toggle(2, 1) // b: CREATE → Grant
	toggle(1, 0) // a: USAGE → Grant
	if !f.Dirty() {
		t.Fatal("a toggled cell left the page clean")
	}
	if got := privs.Row(0); got[1] != "Grant" {
		t.Errorf("a's USAGE row %q", got)
	}
	if got := grantees.Row(2); got[2] != "CREATE" {
		t.Errorf("b's summary %q", got)
	}
	if err := apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 || sent[0].Grantees[0] != "a" || sent[1].Grantees[0] != "b" {
		t.Errorf("sent %+v, want a's grant then b's", sent)
	}
	f.Revert()
	if f.Dirty() || grantees.Row(1)[2] != "" {
		t.Error("Revert left an edit")
	}
	privs.OnActivateCell(5, 1) // past the last row
	privs.OnActivateCell(0, 0) // not the State column
	if f.Dirty() {
		t.Error("an activation outside the State cells changed a cell")
	}
}

// A REVOKE on a relation takes the same privilege off each column, which the
// page does not list: the warning names the columns, and nothing a change
// leaves alone.
func TestColumnRevokeWarning(t *testing.T) {
	grant := func(to string, p pgmo.Privilege, option bool) pgmo.PrivilegeGrant {
		return pgmo.PrivilegeGrant{Grantee: to, Grantor: "o", Privilege: p, Grantable: option}
	}
	cols := []*pgmo.Column{
		{Name: "a", Privileges: []pgmo.PrivilegeGrant{grant("app", pgmo.PrivilegeSelect, false), grant("", pgmo.PrivilegeSelect, false)}},
		{Name: "B b", Privileges: []pgmo.PrivilegeGrant{grant("app", pgmo.PrivilegeSelect, true), grant("app", pgmo.PrivilegeUpdate, false)}},
		{Name: "c"},
	}
	change := func(a pgmo.PrivilegeAction, to string, option bool, p ...pgmo.Privilege) []pgmo.PrivilegeChange {
		return []pgmo.PrivilegeChange{{Action: a, Privileges: p, Grantees: []string{to}, GrantOption: option}}
	}
	const lead = "A REVOKE on the whole object also takes the privilege granted on single columns: "
	for _, c := range []struct {
		what    string
		changes []pgmo.PrivilegeChange
		want    string
	}{
		{"nothing", nil, ""},
		{"a grant", change(pgmo.ActionGrant, "app", false, pgmo.PrivilegeSelect), ""},
		{"no column has it", change(pgmo.ActionRevoke, "app", false, pgmo.PrivilegeInsert), ""},
		{"another role's", change(pgmo.ActionRevoke, "other", false, pgmo.PrivilegeSelect), ""},
		{"revoke", change(pgmo.ActionRevoke, "app", false, pgmo.PrivilegeSelect, pgmo.PrivilegeUpdate),
			lead + `app may lose SELECT on a, "B b"; app may lose UPDATE on "B b".`},
		{"PUBLIC", change(pgmo.ActionRevoke, "", false, pgmo.PrivilegeSelect), lead + "PUBLIC may lose SELECT on a."},
		{"the option", change(pgmo.ActionRevoke, "app", true, pgmo.PrivilegeSelect), lead + `app may lose the grant option for SELECT on "B b".`},
	} {
		if got := columnRevokeWarning(c.changes, cols); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.what, got, c.want)
		}
	}
}
