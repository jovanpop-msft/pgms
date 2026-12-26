package tui

import (
	"context"
	"slices"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/propsheet"
)

// role_membership.go is Role Properties' Member Of and Members pages (P8.5b),
// after gossms ffa8e8b6afc7's server-role membership pages
// (login_props.go's Server Roles, server_role_props.go's Members): a toggle
// grid with one row per other role and a column per grant option — Granted,
// Admin and, from PostgreSQL 16, Inherit and Set.
//
// From 16 one membership may be granted several times by different grantors;
// a row shows the union of their options, the Grantors column who made them.
// Apply writes the connected role's own grant (pgmo's GrantedBy ""): revoking
// a membership another grantor also gave leaves it showing after the reload,
// as the Privileges page does (docs/open-threads.md § Properties, Server Settings and the gate).

// memberCols are the toggle columns, in toggle order: Granted, Admin, and
// from 16 Inherit and Set.
const (
	memberGranted = iota
	memberAdmin
	memberInherit
	memberSet
)

// membershipState is one row's options: the union of every grant's.
type membershipState struct {
	granted, admin, inherit, set bool
}

func (m membershipState) values(v16 bool) []bool {
	if v16 {
		return []bool{m.granted, m.admin, m.inherit, m.set}
	}
	return []bool{m.granted, m.admin}
}

func membershipFromValues(v []bool) membershipState {
	m := membershipState{granted: v[memberGranted], admin: v[memberAdmin]}
	if len(v) > memberSet {
		m.inherit, m.set = v[memberInherit], v[memberSet]
	}
	return m
}

// membershipRow is one row of a membership page: the other role, the grants
// between it and the page's role, and the INHERIT option a new grant to the
// member defaults to (the member's INHERIT attribute).
type membershipRow struct {
	other          string
	loaded         membershipState
	grantors       []string
	inheritDefault bool
}

// grantorLabel is a grantor as the Grantors column names it: one dropped
// since (before 16 the grant outlives it) has no name.
func grantorLabel(g string) string {
	if g == "" {
		return "(dropped role)"
	}
	return g
}

// pgDatabaseOwner is the predefined role whose one member is each database's
// owner, implicitly: the server refuses it explicit members (0LP01).
const pgDatabaseOwner = "pg_database_owner"

// membershipRows is a membership page's rows: every role but self with the
// grants ms makes between it and self, those held first, each part by name
// (else the predefined roles, pg_ sorting first, bury them). memberOf picks
// the side — Member Of (self the member, the row the role granted) or Members
// (self the role granted, the row the member). Members leaves out predefined
// roles not already members: granting one membership in another role is no
// use. Neither offers pg_database_owner, which takes no explicit member.
func membershipRows(self string, roles []*pgmo.Role, ms []pgmo.RoleMembership, memberOf bool) []*membershipRow {
	byName := make(map[string]*pgmo.Role, len(roles))
	for _, r := range roles {
		byName[r.Name] = r
	}
	other := func(m pgmo.RoleMembership) string {
		if memberOf {
			return m.Role
		}
		return m.Member
	}
	held := map[string]*membershipRow{}
	for _, m := range ms {
		name := other(m)
		row := held[name]
		if row == nil {
			row = &membershipRow{other: name}
			held[name] = row
		}
		row.loaded.granted = true
		row.loaded.admin = row.loaded.admin || m.Admin
		row.loaded.inherit = row.loaded.inherit || m.Inherit
		row.loaded.set = row.loaded.set || m.Set
		if g := grantorLabel(m.Grantor); !slices.Contains(row.grantors, g) {
			row.grantors = append(row.grantors, g)
		}
	}
	var rows, rest []*membershipRow
	for _, r := range roles {
		if r.Name == self {
			continue
		}
		if row := held[r.Name]; row != nil {
			rows = append(rows, row)
			continue
		}
		if !memberOf && r.IsPredefined() || r.Name == pgDatabaseOwner {
			continue
		}
		rest = append(rest, &membershipRow{other: r.Name})
	}
	rows = append(rows, rest...)
	for _, row := range rows {
		member := self
		if !memberOf {
			member = row.other
		}
		if r := byName[member]; r != nil {
			row.inheritDefault = r.Inherit
		}
	}
	return rows
}

// membershipColumns are a membership page's grid columns.
func membershipColumns(memberOf, v16 bool) (columns []string, toggles []int) {
	first := "Member"
	if memberOf {
		first = "Role"
	}
	columns = []string{first, "Granted", "Admin"}
	if v16 {
		columns = append(columns, "Inherit", "Set")
	}
	columns = append(columns, "Grantors")
	for i := 1; i < len(columns)-1; i++ {
		toggles = append(toggles, i)
	}
	return columns, toggles
}

// followMembershipToggles keeps a row's options consistent as the user toggles
// them: granting fills a new grant's defaults (INHERIT from the member's
// attribute, SET true, 16+), revoking clears the options, and an option checked
// on a row not granted grants it. A Toggle from here re-enters OnToggle, which
// the busy latch ignores.
func followMembershipToggles(t *propsheet.ToggleGridRow, rows []*membershipRow, v16 bool) {
	busy := false
	t.OnToggle = func(row, col int, on bool) {
		if busy || row < 0 || row >= len(rows) {
			return
		}
		busy = true
		defer func() { busy = false }()
		v := t.Values()[row]
		set := func(c int, want bool) {
			if c < len(v) && v[c] != want {
				t.Toggle(row, c)
			}
		}
		defaults := func(except int) {
			if !v16 {
				return
			}
			if except != memberInherit {
				set(memberInherit, rows[row].inheritDefault)
			}
			if except != memberSet {
				set(memberSet, true)
			}
		}
		switch {
		case col == memberGranted && on:
			defaults(-1)
		case col == memberGranted:
			for c := memberAdmin; c < len(v); c++ {
				set(c, false)
			}
		case on && !v[memberGranted]:
			set(memberGranted, true)
			defaults(col)
		}
	}
}

// lockUngrantable locks the rows of a Member Of grid whose role the connected
// role may not grant, the server refusing a grant or a revoke of it; roles are
// the grid's rows in order. It returns the note saying so, nil with none locked.
func lockUngrantable(grid *propsheet.ToggleGridRow, f gate.Facts, roles []*pgmo.Role) propsheet.Row {
	locked := false
	for i, r := range roles {
		if r != nil && !gate.RightsAllow(f, gate.RoleTarget(r), gate.RoleGrantRights()...) {
			grid.SetRowReadOnly(i, true)
			locked = true
		}
	}
	if !locked {
		return nil
	}
	return propsheet.Note("A row with ✓ or ✗ in place of a checkbox is a role you may not grant.")
}

// membershipWrite is one row's change as pgmo calls: granted is the role
// granted, member its member.
type membershipWrite struct {
	granted, member string
	add             *pgmo.MembershipOptions
	remove          *pgmo.RevokeMembershipOptions
}

// membershipWrites is what turning was into now takes for one pair: a revoke,
// a grant with the options that differ from a new grant's defaults, or on an
// existing membership the options changed: REVOKE … OPTION FOR each one turned
// off, then one GRANT … WITH those turned on.
//
// The membership may be another grantor's, and then that GRANT makes a second
// one, whose options left out take a new grant's defaults: INHERIT and SET shown
// off are written FALSE, or ticking Admin would turn them on too. A GRANT … WITH
// SET FALSE would make one as well, taking nothing away; the REVOKE changes
// nothing there, and the server says so in a warning.
func membershipWrites(granted, member string, was, now membershipState, inheritDefault, v16 bool) []membershipWrite {
	if !v16 {
		// 15 has no INHERIT or SET option: what the grid does not show cannot change.
		was.inherit, was.set, now.inherit, now.set = false, false, false, false
	}
	w := membershipWrite{granted: granted, member: member}
	switch {
	case was == now, !was.granted && !now.granted:
		return nil
	case !now.granted:
		w.remove = &pgmo.RevokeMembershipOptions{}
		return []membershipWrite{w}
	case !was.granted:
		var o pgmo.MembershipOptions
		if now.admin {
			o.Admin = new(true)
		}
		if v16 && now.inherit != inheritDefault {
			o.Inherit = new(now.inherit)
		}
		if v16 && !now.set {
			o.Set = new(false)
		}
		w.add = &o
		return []membershipWrite{w}
	}
	var writes []membershipWrite
	var on pgmo.MembershipOptions
	changed := false
	for _, o := range []struct {
		option   pgmo.MembershipOption
		was, now bool
		grant    **bool
	}{
		{pgmo.MembershipAdmin, was.admin, now.admin, &on.Admin},
		{pgmo.MembershipInherit, was.inherit, now.inherit, &on.Inherit},
		{pgmo.MembershipSet, was.set, now.set, &on.Set},
	} {
		switch {
		case o.was && !o.now:
			off := w
			off.remove = &pgmo.RevokeMembershipOptions{Option: o.option}
			writes = append(writes, off)
		case !o.was && o.now:
			*o.grant = new(true)
			changed = true
		}
	}
	if !changed {
		return writes
	}
	if v16 && !now.inherit {
		on.Inherit = new(false)
	}
	if v16 && !now.set {
		on.Set = new(false)
	}
	w.add = &on
	return append(writes, w)
}

func (w membershipWrite) run(ctx context.Context, s *pgmo.Server) error {
	ref := s.RoleRef(w.granted)
	if w.remove != nil {
		return ref.RemoveMember(ctx, w.member, *w.remove)
	}
	return ref.AddMember(ctx, w.member, *w.add)
}

// pageRoleMembership is the Member Of page (memberOf) or the Members page.
func pageRoleMembership(sc *db.ServerConn, name string, memberOf bool) propPage {
	title := "Members"
	if memberOf {
		title = "Member Of"
	}
	return propPage{
		title: title,
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			role, err := findRole(ctx, sc, name)
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			v16 := sc.Server.Version() >= pgmo.PostgreSQL16
			ms := role.Members
			if memberOf {
				ms = role.MemberOf
			}
			rows := membershipRows(name, roles, ms, memberOf)
			columns, toggles := membershipColumns(memberOf, v16)
			grid := propsheet.NewToggleGrid(columns, toggles, 14)
			text := make([][]string, len(rows))
			values := make([][]bool, len(rows))
			for i, r := range rows {
				text[i] = []string{r.other, strings.Join(r.grantors, ", ")}
				values[i] = r.loaded.values(v16)
			}
			grid.SetRows(text, values)
			followMembershipToggles(grid, rows, v16)

			what := "the roles " + name + " is a member of: it holds their privileges"
			if !memberOf {
				what = "the roles that are members of " + name + ": they hold its privileges"
			}
			opts := "Admin: the member may grant the role to others and revoke it."
			if v16 {
				opts += " Inherit: the member uses the role's privileges without SET ROLE. Set: the member may SET ROLE to it."
			}
			f := propsheet.NewForm(
				propsheet.Section(title),
				grid,
				propsheet.Note("Granted marks "+what+". "+opts),
				propsheet.Note("A row shows every grantor's grants together; Apply grants and revokes as the connected role, so another grantor's grant stays."),
			)
			apply := func(ctx context.Context) error {
				for i, r := range rows {
					now := membershipFromValues(grid.Values()[i])
					granted, member := r.other, name
					if !memberOf {
						granted, member = name, r.other
					}
					for _, w := range membershipWrites(granted, member, r.loaded, now, r.inheritDefault, v16) {
						if err := w.run(ctx, sc.Server); err != nil {
							return err
						}
					}
				}
				return nil
			}
			// Members grants this role; Member Of, each row's role: a page with none
			// to grant is read-only, else only the rows that are not.
			if !memberOf {
				return gated(sc, f, apply, gate.RoleTarget(role), gate.RoleGrantRights()...)
			}
			byName := make(map[string]*pgmo.Role, len(roles))
			var targets []gate.Target
			for _, r := range roles {
				byName[r.Name] = r
				if r.Name != name {
					targets = append(targets, gate.RoleTarget(r))
				}
			}
			facts := gate.FactsOf(sc)
			reason := gate.ReadOnlyReasonAny(facts, targets, gate.RoleGrantRights()...)
			if reason == "" {
				rowRoles := slicex.Map(rows, func(r *membershipRow) *pgmo.Role { return byName[r.other] })
				if note := lockUngrantable(grid, facts, rowRoles); note != nil {
					f.Add(note)
				}
			}
			return gatedBy(f, apply, reason)
		},
	}
}
