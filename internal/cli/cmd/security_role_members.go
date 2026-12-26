package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
)

// security role add-member / remove-member: gossms's
// security_role_members.go over GRANT role TO member and REVOKE. Neither
// takes --confirm: each is undone by the other, and --dry-run is the
// safeguard. PostgreSQL has one kind of role, so there is no --scope; what a
// grant carries (ADMIN, INHERIT, SET, its grantor) is the options instead.

const (
	optAdmin     = "admin"
	optInherit   = "inherit"
	optSet       = "set"
	optOption    = "option"
	optGrantedBy = "granted-by"
	optCascade   = "cascade"
)

// dependentPrivileges is the SQLSTATE of a REVOKE refused because the member
// granted the role on (dependent_objects_still_exist).
const dependentPrivileges = "2BP01"

func roleMemberCommands(d Deps) []*spec.Command {
	roleArgs := []spec.Arg{
		{Name: "role", Help: "Role to be a member of, exactly as stored", Required: true},
		{Name: "member", Help: "Member role, exactly as stored", Required: true},
	}
	const shared = " Both roles are read first, their names matched exactly: either missing is exit 8. Record: role, " +
		"member, memberType, wasMember (a direct member before the change) and, on a real run, isMember, read back. " +
		"Set grants: the member's direct grants of the role, a row per grantor — after the change, or with --dry-run " +
		"as they stand. Needs --allow admin, and ADMIN OPTION on the role (before 16, CREATEROLE too suffices, for a " +
		"role that is not a superuser); without: exit 9."
	return []*spec.Command{
		{
			Path:    []string{"security", "role"},
			Summary: "Add a member to a role, or remove one",
			Class:   spec.ClassRead,
		},
		{
			Path:    []string{"security", "role", "add-member"},
			Summary: "Grant a role to another role",
			Description: "GRANT <role> TO <member>. --admin, --inherit and --set write that option of the grant, " +
				"--no-admin, --no-inherit and --no-set clear it; one not given is the server's default on a new grant " +
				"and unchanged on an existing one. --inherit, --set and --no-admin need 16 or later (exit 11). " +
				"Granting to a member already in the role is a warning." + shared,
			Args: roleArgs,
			Options: slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{
				{Name: optAdmin, Type: spec.TypeBool, Help: "ADMIN OPTION: the member may grant the role on"},
				{Name: optInherit, Type: spec.TypeBool, Help: "INHERIT: the member holds the role's privileges without SET ROLE (16+)"},
				{Name: optSet, Type: spec.TypeBool, Help: "SET: the member may SET ROLE to the role (16+)"},
				{Name: optGrantedBy, Type: spec.TypeString, Help: "Record the grant as made by this role (GRANTED BY)"},
			}),
			Class: spec.ClassAdmin,
			Run:   d.securityRoleAddMember,
			Examples: []string{
				"pgms security role add-member readers app -p dev --allow admin --dry-run",
				"pgms security role add-member readers app -p dev --allow admin",
				"pgms security role add-member readers app --admin --no-inherit -p dev --allow admin",
			},
		},
		{
			Path:    []string{"security", "role", "remove-member"},
			Summary: "Revoke a role from a member, or one option of its grant",
			Description: "REVOKE <role> FROM <member>. --option revokes that option alone and keeps the membership " +
				"(inherit and set need 16 or later, exit 11). From 16 a role may be granted by several grantors, and a " +
				"REVOKE takes back one grantor's grant — the connected role's, or for a superuser the bootstrap " +
				"superuser's — unless --granted-by names another: a member that stays one is a warning naming the " +
				"grantors left. --cascade also takes back the grants the member made through its ADMIN option; without " +
				"it the server refuses while one exists (exit 5). Removing a role that is not a member is a warning." + shared,
			Args: roleArgs,
			Options: slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{
				{Name: optOption, Type: spec.TypeEnum, Enum: []string{optAdmin, optInherit, optSet},
					Help: "Revoke only this option of the grant, keeping the membership"},
				{Name: optGrantedBy, Type: spec.TypeString, Help: "Revoke the grant made by this role (GRANTED BY)"},
				{Name: optCascade, Type: spec.TypeBool, Help: "CASCADE: also revoke the grants the member made of the role"},
			}),
			Class: spec.ClassAdmin,
			Run:   d.securityRoleRemoveMember,
			Examples: []string{
				"pgms security role remove-member readers app -p dev --allow admin --dry-run",
				"pgms security role remove-member readers app --option admin --cascade -p dev --allow admin",
			},
		},
	}
}

// givenBool is a bool option's value when it was given (--x or --no-x), nil
// when it was not.
func givenBool(inv *spec.Invocation, name string) *bool {
	if !inv.Given[name] {
		return nil
	}
	v := inv.Values[name].(bool)
	return &v
}

func (d Deps) securityRoleAddMember(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	grantor, _ := inv.Values[optGrantedBy].(string)
	opts := pgmo.MembershipOptions{Admin: givenBool(inv, optAdmin), Inherit: givenBool(inv, optInherit),
		Set: givenBool(inv, optSet), GrantedBy: grantor}
	return d.changeMembership(ctx, inv, membershipChange{
		apply: func(ctx context.Context, r *pgmo.Role, member string) error { return r.AddMember(ctx, member, opts) },
		before: func(role, member string, was bool) string {
			if !was {
				return ""
			}
			return fmt.Sprintf("%s is already a member of %s: the options given change on the connected role's own grant (--granted-by names another), or a grant is added beside those of others.", member, role)
		},
		after: func(role, member string, grants []pgmo.RoleMembership) string {
			if len(grants) > 0 {
				return ""
			}
			return fmt.Sprintf("Read back, %s is not a member of %s.", member, role)
		},
	})
}

func (d Deps) securityRoleRemoveMember(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	option, _ := inv.Values[optOption].(string)
	grantor, _ := inv.Values[optGrantedBy].(string)
	opts := pgmo.RevokeMembershipOptions{Option: pgmo.MembershipOption(strings.ToUpper(option)), GrantedBy: grantor,
		Cascade: inv.Values[optCascade].(bool)}
	return d.changeMembership(ctx, inv, membershipChange{
		apply: func(ctx context.Context, r *pgmo.Role, member string) error { return r.RemoveMember(ctx, member, opts) },
		before: func(role, member string, was bool) string {
			if was {
				return ""
			}
			return fmt.Sprintf("%s is not a direct member of %s: the statement changes nothing.", member, role)
		},
		after: func(role, member string, grants []pgmo.RoleMembership) string {
			left := grants
			what := "still a member of " + role
			if opts.Option != "" {
				// The membership stays; what must be gone is the option.
				left = slices.DeleteFunc(slices.Clone(grants), func(g pgmo.RoleMembership) bool { return !holdsOption(g, opts.Option) })
				what = "still a member of " + role + " with " + string(opts.Option)
			}
			if len(left) == 0 {
				return ""
			}
			names := slicex.Map(left, func(g pgmo.RoleMembership) string { return pgsql.QuoteIdent(g.Grantor) })
			return fmt.Sprintf("Read back, %s is %s, granted by %s: --granted-by names the grant to revoke.",
				member, what, strings.Join(names, ", "))
		},
	})
}

// holdsOption reports whether g carries option.
func holdsOption(g pgmo.RoleMembership, option pgmo.MembershipOption) bool {
	switch option {
	case pgmo.MembershipAdmin:
		return g.Admin
	case pgmo.MembershipInherit:
		return g.Inherit
	}
	return g.Set
}

// membershipChange is what add-member and remove-member differ in: the write,
// and the warnings before it (was: a direct member already) and after it
// (grants: the member's grants read back), "" for none. The names given to
// both are quoted.
type membershipChange struct {
	apply  func(ctx context.Context, r *pgmo.Role, member string) error
	before func(role, member string, was bool) string
	after  func(role, member string, grants []pgmo.RoleMembership) string
}

func (d Deps) changeMembership(ctx context.Context, inv *spec.Invocation, c membershipChange) (*output.Result, error) {
	if g, _ := inv.Values[optGrantedBy].(string); inv.Given[optGrantedBy] && g == "" {
		return nil, usageError("--"+optGrantedBy+": empty role name", "")
	}
	res := &output.Result{}
	sc, err := d.connectGated(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()

	r, err := namedRole(ctx, sc.Server, inv.Args[0])
	if err != nil {
		return res, err
	}
	m, err := namedRole(ctx, sc.Server, inv.Args[1])
	if err != nil {
		return res, err
	}
	role, member := pgsql.QuoteIdent(r.Name), pgsql.QuoteIdent(m.Name)
	grants := grantsTo(r, m.Name)
	was := len(grants) > 0
	res.Fields = []output.Field{
		{Key: "role", Value: r.Name}, {Key: "member", Value: m.Name}, {Key: "memberType", Value: roleType(m)},
		{Key: "wasMember", Value: boolText(was)},
	}
	if w := c.before(role, member, was); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	if err := applyWrite(ctx, inv, res, func(ctx context.Context) error { return c.apply(ctx, r, m.Name) }); err != nil {
		return res, membershipError(err)
	}
	if dryRun(inv) {
		res.Sets = []output.Set{grantsSet(grants)}
		return res, nil
	}
	now, err := sc.Server.RoleByName(ctx, r.Name)
	if err != nil {
		res.Fields = append(res.Fields, output.Field{Key: "isMember", Null: true})
		res.Warnings = append(res.Warnings, "The change was made, but the role's members were not read back: "+readError(err).Message)
		return res, nil
	}
	grants = grantsTo(now, m.Name)
	res.Fields = append(res.Fields, output.Field{Key: "isMember", Value: boolText(len(grants) > 0)})
	res.Sets = []output.Set{grantsSet(grants)}
	if w := c.after(role, member, grants); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	return res, nil
}

// grantsTo is r's direct grants to member, one per grantor.
func grantsTo(r *pgmo.Role, member string) []pgmo.RoleMembership {
	return slices.DeleteFunc(slices.Clone(r.Members), func(g pgmo.RoleMembership) bool { return g.Member != member })
}

// grantsSet is grants as the grants set: role-members' columns less the
// member, which the record names.
func grantsSet(grants []pgmo.RoleMembership) output.Set {
	set := output.Set{Name: "grants", Columns: []output.Column{
		{Name: "grantor", Type: "text", Nullable: true}, {Name: "admin", Type: "bool"},
		{Name: "inherit", Type: "bool"}, {Name: "set", Type: "bool"},
	}}
	for _, g := range grants {
		set.Rows = append(set.Rows, []*string{nonEmpty(g.Grantor), boolCell(g.Admin), boolCell(g.Inherit), boolCell(g.Set)})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// membershipError is applyWrite's error for a GRANT or REVOKE of a role,
// with the hint its refusals deserve.
func membershipError(err error) error {
	e, ok := errors.AsType[*output.Error](err)
	switch {
	case !ok:
	case e.Code == output.CodePermissionDenied:
		e.Hint = "Changing a role's members needs ADMIN OPTION on the role (before 16, CREATEROLE too suffices); a " +
			"superuser role's, a superuser. Use a role that has it, or have it granted."
	case e.SQL != nil && e.SQL.SQLState == dependentPrivileges:
		e.Hint = "The member granted the role on through its ADMIN option: add --cascade to revoke those grants too."
	}
	return err
}
