package tui

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/propsheet"
)

// role_props.go is Role Properties (P8.5b), after gossms ffa8e8b6afc7
// (login_props.go, role_props.go, role_general_page.go): PostgreSQL has one
// kind of principal, so a login and a group are both roles, told apart by the
// LOGIN attribute. General (the attributes, connection limit, password and its
// expiry), Member Of and Members (role_membership.go), Parameters (ALTER ROLE …
// [IN DATABASE …] SET) and Comment.
//
// The name is not edited here (Rename is the tree's, P8.7). A predefined role
// (pg_monitor, …) takes no ALTER ROLE — the server refuses it (42939) — so its
// General page is static; its memberships are granted like any role's.

func rolePropPages(sc *db.ServerConn, name string) []propPage {
	return []propPage{
		pageRoleGeneral(sc, name),
		pageRoleMembership(sc, name, true),
		pageRoleMembership(sc, name, false),
		pageRoleParameters(sc, name),
		pageRoleComment(sc, name),
	}
}

func findRole(ctx context.Context, sc *db.ServerConn, name string) (*pgmo.Role, error) {
	return sc.Server.RoleByName(ctx, name)
}

// validUntilLayouts are the forms the Password expires row takes, tried in
// order; one without an offset is local time, as the row shows it.
var validUntilLayouts = []string{
	"2006-01-02 15:04:05 -07",
	"2006-01-02 15:04:05 -07:00",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
}

// parseValidUntil reads the Password expires row: blank or infinity for no
// expiry (the zero Time, as pgmo writes 'infinity'), -infinity for a password
// that is always expired, otherwise a date and time.
func parseValidUntil(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	switch strings.ToLower(s) {
	case "", "infinity":
		return time.Time{}, nil
	case "-infinity":
		return pgmo.ValidUntilNegativeInfinity, nil
	}
	for _, layout := range validUntilLayouts {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			if t.Year() < 1 || t.Year() > 9999 {
				break
			}
			return t, nil
		}
	}
	return time.Time{}, errors.New("password expires must be blank (never), -infinity, or a date and time such as 2027-06-30 or 2027-06-30 18:00")
}

// roleRows are the General page's editable rows.
type roleRows struct {
	login, superuser, createDB, createRole, inherit, replication, bypassRLS *propsheet.CheckRow

	connLimit, validUntil *propsheet.TextRow
	password, confirm     *propsheet.TextRow
	clearPassword         *propsheet.CheckRow
}

// attributes reads the attribute rows into one ALTER ROLE … WITH: a row left
// as loaded stays nil. The rows' validators have run.
func (r roleRows) attributes() pgmo.RoleAttributes {
	var a pgmo.RoleAttributes
	check := func(row *propsheet.CheckRow) *bool {
		if !row.Dirty() {
			return nil
		}
		return new(row.Checked())
	}
	a.CanLogin = check(r.login)
	a.Superuser = check(r.superuser)
	a.CreateDB = check(r.createDB)
	a.CreateRole = check(r.createRole)
	a.Inherit = check(r.inherit)
	a.Replication = check(r.replication)
	a.BypassRLS = check(r.bypassRLS)
	if r.connLimit.Dirty() {
		if n, err := r.connLimit.IntValue(); err == nil {
			a.ConnectionLimit = new(int(n))
		}
	}
	if r.validUntil.Dirty() {
		if t, err := parseValidUntil(r.validUntil.Value()); err == nil {
			a.ValidUntil = &t
		}
	}
	return a
}

// gate makes each attribute row the gate's (P8.6): a role allowed the page
// (its own, for the password) may still be refused an attribute, and that
// row is read-only.
func (r roleRows) gate(f gate.Facts, t gate.Target, v pgmo.ServerVersion) {
	for _, a := range []struct {
		row  interface{ SetReadOnly(bool) }
		attr string
	}{
		{r.login, "LOGIN"}, {r.superuser, "SUPERUSER"}, {r.createDB, "CREATEDB"}, {r.createRole, "CREATEROLE"},
		{r.inherit, "INHERIT"}, {r.replication, "REPLICATION"}, {r.bypassRLS, "BYPASSRLS"},
		{r.connLimit, "CONNECTION LIMIT"}, {r.validUntil, "VALID UNTIL"},
	} {
		if !gate.AllowsAll(f, t, gate.RoleAttributeRights(a.attr, v)...) {
			a.row.SetReadOnly(true)
		}
	}
}

// passwordError is the Password section's refusal, or nil. New Role has no
// Remove the password row (clearPassword nil).
func (r roleRows) passwordError() error {
	pw := r.password.Value()
	switch {
	case pw != r.confirm.Value():
		return errors.New("the password and its confirmation differ")
	case pw != "" && r.clearPassword != nil && r.clearPassword.Checked():
		return errors.New("type a new password or remove it, not both")
	case strings.ContainsRune(pw, 0):
		return errors.New("a password cannot hold a NUL character")
	}
	return nil
}

func pageRoleGeneral(sc *db.ServerConn, name string) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			role, err := findRole(ctx, sc, name)
			if err != nil {
				return nil, nil, err
			}
			head := []propsheet.Row{
				propsheet.Section("Role"),
				propsheet.Static("Name", role.Name),
				propsheet.Static("OID", strconv.FormatUint(uint64(role.OID), 10)),
			}
			if role.IsPredefined() {
				return propsheet.NewForm(append(head,
					propsheet.Static("Predefined", boolStr(true)),
					propsheet.Section("Attributes"),
					propsheet.Static("Can log in", boolStr(role.CanLogin)),
					propsheet.Static("Inherit", boolStr(role.Inherit)),
					propsheet.Note("A role PostgreSQL defines itself: its attributes are not altered. Grant it on its Members page."),
				)...), nil, nil
			}

			var r roleRows
			r.login = propsheet.Check("Can log in", role.CanLogin)
			r.superuser = propsheet.Check("Superuser", role.Superuser)
			r.createDB = propsheet.Check("Create databases", role.CreateDB)
			r.createRole = propsheet.Check("Create roles", role.CreateRole)
			r.inherit = propsheet.Check("Inherit", role.Inherit)
			r.replication = propsheet.Check("Replication", role.Replication)
			r.bypassRLS = propsheet.Check("Bypass row-level security", role.BypassRLS)
			r.connLimit = propsheet.Int("Connection limit", int64(role.ConnectionLimit), -1, math.MaxInt32, "(-1: no limit)")
			r.validUntil = propsheet.Text("Password expires", validUntil(role.ValidUntil), 28)
			r.validUntil.SetValidate(func(v string) error {
				_, err := parseValidUntil(v)
				return err
			})
			r.password = propsheet.Password("New password", 28)
			r.confirm = propsheet.Password("Confirm password", 28)
			r.clearPassword = propsheet.Check("Remove the password", false)
			// On both rows: Validate runs a dirty row's, and either may be the one typed.
			r.password.SetValidate(func(string) error { return r.passwordError() })
			r.confirm.SetValidate(func(string) error { return r.passwordError() })

			v := sc.Server.Version()
			target := gate.RoleTarget(role)
			r.gate(gate.FactsOf(sc), target, v)

			inheritNote := "Inherit: the role uses the privileges of the roles it is a member of without SET ROLE."
			grantNote := " Only a superuser grants Superuser, Replication and Bypass row-level security, or alters a role with Replication."
			if v >= pgmo.PostgreSQL16 {
				inheritNote = "Inherit is the default of each membership's INHERIT option granted to this role later; the Member Of page sets it per membership."
				grantNote = " Only a superuser grants Superuser; Create databases, Replication and Bypass row-level security only a role holding them itself."
			}
			rows := append(head,
				propsheet.Section("Attributes"),
				r.login,
				r.superuser,
				r.createDB,
				r.createRole,
				r.inherit,
				r.replication,
				r.bypassRLS,
				r.connLimit,
				propsheet.Note(inheritNote+grantNote),
				propsheet.Section("Password"),
				r.password,
				r.confirm,
				r.clearPassword,
				r.validUntil,
				propsheet.Note("Leave the password blank to keep it; it is sent as a SCRAM-SHA-256 verifier, never in clear. "+
					"Password expires: blank for never, a date and time (local unless an offset is typed), or -infinity. "+
					"It stops the password logging the role in, not other authentication methods."),
			)
			if role.IsBootstrapSuperuser() {
				rows = append(rows, propsheet.Note("The bootstrap superuser: from PostgreSQL 16 it cannot lose Superuser."))
			}
			f := propsheet.NewForm(rows...)
			apply := func(ctx context.Context) error {
				ref := sc.Server.RoleRef(name)
				if a := r.attributes(); a != (pgmo.RoleAttributes{}) {
					if err := ref.Alter(ctx, a); err != nil {
						return err
					}
				}
				switch {
				case r.password.Value() != "":
					return ref.SetPassword(ctx, r.password.Value())
				case r.clearPassword.Checked():
					return ref.ClearPassword(ctx)
				}
				return nil
			}
			return gated(sc, f, apply, target, gate.RoleGeneralRights()...)
		},
	}
}

func pageRoleParameters(sc *db.ServerConn, name string) propPage {
	return propPage{
		title: "Parameters",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			role, err := findRole(ctx, sc, name)
			if err != nil {
				return nil, nil, err
			}
			dbs, err := sc.Server.Databases(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			scopes := slicex.Map(dbs, func(d *pgmo.Database) string { return d.Name })
			settings := map[string][]pgmo.ParameterSetting{"": role.Settings}
			for _, ds := range role.DatabaseSettings {
				settings[ds.Database] = ds.Settings
			}
			ref := sc.Server.RoleRef(name)
			f, apply := parametersForm(paramsSpec{
				settings: settings,
				scopes:   scopes,
				set: func(ctx context.Context, scope, param string, values ...string) error {
					if scope == "" {
						return ref.SetParameter(ctx, param, values...)
					}
					return ref.SetDatabaseParameter(ctx, scope, param, values...)
				},
				reset: func(ctx context.Context, scope, param string) error {
					if scope == "" {
						return ref.ResetParameter(ctx, param)
					}
					return ref.ResetDatabaseParameter(ctx, scope, param)
				},
				note: "ALTER ROLE … SET: the defaults every session of this role gets; one for a database (IN DATABASE) " +
					"outranks the role's own, which outranks the database's. Sessions already connected keep theirs.",
			})
			return gated(sc, f, apply, gate.RoleTarget(role), gate.RoleParameterRights()...)
		},
	}
}

func pageRoleComment(sc *db.ServerConn, name string) propPage {
	return propPage{
		title: "Comment",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			role, err := findRole(ctx, sc, name)
			if err != nil {
				return nil, nil, err
			}
			f, apply := commentForm(role.Comment, func(ctx context.Context, text string) error {
				return sc.Server.RoleRef(name).SetComment(ctx, text)
			})
			return gated(sc, f, apply, gate.RoleTarget(role), gate.RoleCommentRights()...)
		},
	}
}

// showRolePropertiesFor opens Role Properties. The role folders reload after a
// write: LOGIN moves a role between Login Roles and Group Roles, and a
// membership shows in both roles' Details.
func (a *App) showRolePropertiesFor(sc *db.ServerConn, name string) {
	a.propDialog().showReloading(sc, "", "Role Properties", "Role: "+name, sc.Label(),
		func() []propPage { return rolePropPages(sc, name) },
		folderOf("", NodeLoginRoles, NodeGroupRoles, NodeSystemRoles))
}
