package tui

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/propsheet"
)

// prop_privileges.go is the Privileges page every securable's Properties shows,
// gossms's Permissions page (server_permissions_matrix.go's
// buildPermissionsMatrix, perm_state.go, 765e0891e2a3) adapted to PostgreSQL's
// ACLs: a grantee list (PUBLIC, then every role) above the privileges the
// object's kind accepts for the selected grantee. PostgreSQL has no DENY, so a
// cell cycles (none) → Grant → Grant With Grant → (none).
//
// An ACL item is per grantee *and grantor*, and REVOKE takes away only what the
// role running it granted (a superuser's revoke is recorded as the owner's), so
// a grant another grantor made survives a REVOKE from this page; the Grantor
// column says who made each, and the reload after Apply shows what is left.

// privState is one privilege's state for one grantee.
type privState int

const (
	privNone privState = iota
	privGrant
	privGrantWith
)

// next advances grantee's cell one step round (none) → Grant → Grant With
// Grant → (none). PUBLIC's passes over Grant With Grant: the server refuses it a
// grant option (0LP01).
func (s privState) next(grantee string) privState {
	switch {
	case s == privNone:
		return privGrant
	case s == privGrant && grantee != "":
		return privGrantWith
	}
	return privNone
}

func (s privState) String() string {
	switch s {
	case privGrant:
		return "Grant"
	case privGrantWith:
		return "Grant With Grant"
	}
	return "(none)"
}

// privCycleNote is the hint under every privileges grid.
const privCycleNote = "Space/Enter (or click) on State cycles Grant → Grant With Grant → (none); PUBLIC takes no grant option."

// privGrantee is one row of the grantee list. Name "" is PUBLIC, as on
// pgmo.PrivilegeGrant.
type privGrantee struct {
	Name string
	Kind string // "Everyone", "Login role", "Group role", "Predefined role"
}

// label is the grantee as the grid shows it.
func (g privGrantee) label() string {
	if g.Name == "" {
		return "PUBLIC"
	}
	return g.Name
}

// privEdit tracks one (grantee, privilege) cell's pending state. orig is kept
// beside current because the statement depends on both (privTransitions).
type privEdit struct {
	grantee   string // "" is PUBLIC
	privilege pgmo.Privilege
	grantors  string
	orig      privState
	current   privState
}

// privGrantees is the grantee list a Privileges page offers: PUBLIC, every role
// holding a grant (in ACL order, a role the role list missed included), then
// the rest of roles by name.
func privGrantees(roles []*pgmo.Role, grants []pgmo.PrivilegeGrant) []privGrantee {
	kind := make(map[string]string, len(roles))
	for _, r := range roles {
		switch {
		case r.IsPredefined():
			kind[r.Name] = "Predefined role"
		case r.CanLogin:
			kind[r.Name] = "Login role"
		default:
			kind[r.Name] = "Group role"
		}
	}
	out := []privGrantee{{Name: "", Kind: "Everyone"}}
	seen := map[string]bool{"": true}
	for _, g := range grants {
		if !seen[g.Grantee] {
			seen[g.Grantee] = true
			out = append(out, privGrantee{Name: g.Grantee, Kind: cmp.Or(kind[g.Grantee], "Role")})
		}
	}
	for _, r := range roles {
		if !seen[r.Name] {
			seen[r.Name] = true
			out = append(out, privGrantee{Name: r.Name, Kind: kind[r.Name]})
		}
	}
	return out
}

// privEditsFor builds grantee's cells over catalog from grants: a privilege
// held under any grantor is held, with the grant option if any grantor gave it.
func privEditsFor(grantee string, catalog []pgmo.Privilege, grants []pgmo.PrivilegeGrant) []*privEdit {
	edits := make([]*privEdit, len(catalog))
	for i, p := range catalog {
		e := &privEdit{grantee: grantee, privilege: p}
		var grantors []string
		for _, g := range grants {
			if g.Grantee != grantee || g.Privilege != p {
				continue
			}
			if !slices.Contains(grantors, g.Grantor) {
				grantors = append(grantors, g.Grantor)
			}
			if g.Grantable {
				e.orig = privGrantWith
			} else if e.orig == privNone {
				e.orig = privGrant
			}
		}
		e.current = e.orig
		e.grantors = strings.Join(grantors, ", ")
		edits[i] = e
	}
	return edits
}

// privSummary is a grantee's privileges as the grantee list shows them:
// "USAGE*, CREATE", * marking the grant option as psql's \dp does.
func privSummary(edits []*privEdit) string {
	var parts []string
	for _, e := range edits {
		switch e.current {
		case privGrant:
			parts = append(parts, string(e.privilege))
		case privGrantWith:
			parts = append(parts, string(e.privilege)+"*")
		}
	}
	return strings.Join(parts, ", ")
}

// privTransitions are the statements that move one grantee's cells from orig to
// current: at most one per kind of change, each naming every privilege that
// takes it, in the order GRANT, GRANT … WITH GRANT OPTION, REVOKE GRANT OPTION
// FOR, REVOKE. No CASCADE: a revoke of a grant option someone has used is
// refused by the server (2BP01), never cascaded by default (docs/db-rules.md).
func privTransitions(grantee string, edits []*privEdit) []pgmo.PrivilegeChange {
	var grant, grantWith, revokeOption, revoke []pgmo.Privilege
	for _, e := range edits {
		if e.orig == e.current {
			continue
		}
		switch {
		case e.current == privGrant && e.orig == privNone:
			grant = append(grant, e.privilege)
		case e.current == privGrantWith:
			grantWith = append(grantWith, e.privilege)
		case e.current == privGrant: // from Grant With Grant
			revokeOption = append(revokeOption, e.privilege)
		default:
			revoke = append(revoke, e.privilege)
		}
	}
	var out []pgmo.PrivilegeChange
	add := func(action pgmo.PrivilegeAction, privs []pgmo.Privilege, option bool) {
		if len(privs) > 0 {
			out = append(out, pgmo.PrivilegeChange{Action: action, Privileges: privs,
				Grantees: []string{grantee}, GrantOption: option})
		}
	}
	add(pgmo.ActionGrant, grant, false)
	add(pgmo.ActionGrant, grantWith, true)
	add(pgmo.ActionRevoke, revokeOption, true)
	add(pgmo.ActionRevoke, revoke, false)
	return out
}

// The two grids' heights, in rows, and their columns.
const (
	privGranteesHeight = 8
	privCatalogHeight  = 8
)

var (
	privGranteeColumns = []string{"Grantee", "Type", "Privileges"}
	privStateColumns   = []string{"Privilege", "State", "Grantor"}
)

// columnRevokeWarning is what changes to a relation's privileges take from
// grants on its columns alone, "" for nothing: REVOKE on a table revokes the
// privilege on each column too, which the page does not show. A column grant by
// another grantor stays, so the text says "may".
func columnRevokeWarning(changes []pgmo.PrivilegeChange, cols []*pgmo.Column) string {
	var lost []string
	for _, c := range changes {
		if c.Action != pgmo.ActionRevoke {
			continue
		}
		for _, p := range c.Privileges {
			var names []string
			for _, col := range cols {
				if slices.ContainsFunc(col.Privileges, func(g pgmo.PrivilegeGrant) bool {
					return g.Privilege == p && slices.Contains(c.Grantees, g.Grantee) && (g.Grantable || !c.GrantOption)
				}) {
					names = append(names, pgsql.QuoteIdent(col.Name))
				}
			}
			if len(names) == 0 {
				continue
			}
			what := string(p)
			if c.GrantOption {
				what = "the grant option for " + what
			}
			lost = append(lost, privGrantee{Name: c.Grantees[0]}.label()+" may lose "+what+" on "+strings.Join(names, ", "))
		}
	}
	if len(lost) == 0 {
		return ""
	}
	return "A REVOKE on the whole object also takes the privilege granted on single columns: " + strings.Join(lost, "; ") + "."
}

// buildPrivilegesForm is privilegesForm and the page's apply over apply, which
// issues one GRANT or REVOKE.
func buildPrivilegesForm(roles []*pgmo.Role, catalog []pgmo.Privilege, grants []pgmo.PrivilegeGrant, aclDefault bool,
	apply func(ctx context.Context, c pgmo.PrivilegeChange) error) (*propsheet.Form, propApply) {
	f, changes := privilegesForm(roles, catalog, grants, aclDefault)
	return f, applyPrivilegeChanges(changes, apply)
}

// applyPrivilegeChanges is a page's apply: apply for each change, stopping at
// the first error.
func applyPrivilegeChanges(changes func() []pgmo.PrivilegeChange, apply func(ctx context.Context, c pgmo.PrivilegeChange) error) propApply {
	return func(ctx context.Context) error {
		for _, c := range changes() {
			if err := apply(ctx, c); err != nil {
				return err
			}
		}
		return nil
	}
}

// privilegesForm builds the Privileges page's two-pane editor over grants,
// the object's ACL as pgmo read it, offering catalog (the privileges its kind
// accepts) to every grantee. changes are the statements its edits ask for, in
// grantee-list order.
func privilegesForm(roles []*pgmo.Role, catalog []pgmo.Privilege, grants []pgmo.PrivilegeGrant, aclDefault bool) (f *propsheet.Form, changes func() []pgmo.PrivilegeChange) {
	grantees := privGrantees(roles, grants)

	// Cells are built for every grantee up front, from the ACL, so the grantee
	// list can show each one's privileges; a list of thousands of roles is a few
	// thousand small structs.
	edits := make(map[string][]*privEdit, len(grantees))
	for _, g := range grantees {
		edits[g.Name] = privEditsFor(g.Name, catalog, grants)
	}

	// The catalog is a handful of privileges, so its grid's filter box is not
	// put on the page.
	privileges := propsheet.NewFilterGrid(propsheet.FilterGridSpec[*privEdit]{
		Headers: privStateColumns, Height: privCatalogHeight,
		Match: func(*privEdit, string) bool { return true },
		Cells: func(e *privEdit) []string {
			return []string{string(e.privilege), e.current.String(), e.grantors}
		},
	})
	section := propsheet.Section("Privileges")
	granteeList := propsheet.NewFilterGrid(propsheet.FilterGridSpec[privGrantee]{
		Headers: privGranteeColumns, Height: privGranteesHeight,
		FilterLabel: "Filter grantees", FilterWidth: 28,
		Match: func(g privGrantee, term string) bool { return core.MatchesAny(term, g.label(), g.Kind) },
		Cells: func(g privGrantee) []string {
			return []string{g.label(), g.Kind, privSummary(edits[g.Name])}
		},
		Show: func(g privGrantee, present bool) {
			// A filter matching nobody clears the privileges: a cell cycled there
			// would edit a grantee the page no longer lists.
			if !present {
				privileges.SetItems(nil)
				section.SetTitle("Privileges")
				return
			}
			// SetItems puts the cursor on the first cell; its column is kept, so
			// State stays under it from one grantee to the next.
			_, col := privileges.Grid.SelectedCell()
			privileges.SetItems(edits[g.Name])
			privileges.Grid.SetSelectedCell(0, col)
			section.SetTitle("Privileges of " + g.label())
		},
	})
	privileges.BindCellToggle(1, func(e *privEdit) {
		e.current = e.current.next(e.grantee)
		// The grantee's summary follows the edit.
		granteeList.Refresh()
	})
	granteeList.SetItems(grantees)

	privsRow := privileges.Row
	privsRow.DirtyFn = func() bool {
		for _, es := range edits {
			for _, e := range es {
				if e.current != e.orig {
					return true
				}
			}
		}
		return false
	}
	privsRow.RevertFn = func() {
		for _, es := range edits {
			for _, e := range es {
				e.current = e.orig
			}
		}
		granteeList.Refresh()
		privileges.Refresh()
	}

	rows := []propsheet.Row{
		propsheet.Section("Grantees"),
		granteeList.Filter,
		granteeList.Row,
		section,
		privsRow,
		propsheet.Note(privCycleNote + " Tab moves between the grantee list and its privileges; * in Privileges marks the grant option."),
		propsheet.Note("REVOKE takes away what the connected role granted (a superuser's, what the owner granted): a grant by another grantor stays, and shows again after Apply."),
	}
	if aclDefault {
		rows = append(rows, propsheet.Note("No GRANT or REVOKE has touched this object: these are the owner's built-in defaults."))
	}
	changes = func() []pgmo.PrivilegeChange {
		// Walked over grantees, not the map: ranging a map picks a different order
		// every run, so which statements landed before a failure would not be
		// reproducible and Script Changes would reorder its output.
		var out []pgmo.PrivilegeChange
		for _, g := range grantees {
			out = append(out, privTransitions(g.Name, edits[g.Name])...)
		}
		return out
	}
	return propsheet.NewForm(rows...), changes
}
