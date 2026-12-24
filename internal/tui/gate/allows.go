package gate

import (
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
)

// allows.go is the rule itself: whether any one of a set of rights permits an
// action on a target.

// Allows reports whether an action on t needing any one of rights may still be
// offered on sc, from the cached probe: no query, so menus may ask it while
// they draw.
func Allows(sc *db.ServerConn, t Target, rights ...Right) bool {
	return RightsAllow(FactsOf(sc), t, rights...)
}

// RightsAllow is the whole of the rule, in one place: whether an action on t
// needing any one of rights may still be offered, given f.
//
// The test is "not refused", never "known to hold": the action is withheld
// only when the probe answered and every right reads "no". An empty set
// withholds nothing.
func RightsAllow(f Facts, t Target, rights ...Right) bool {
	if len(rights) == 0 || !f.Caps.Probed() || f.Caps.IsSuperuser() {
		return true
	}
	for _, r := range rights {
		if f.permits(r, t) {
			return true
		}
	}
	return false
}

// AllowsAll is RightsAllow for an action needing a right from *each* of
// groups: every group is any-of and every group must pass. For a statement
// refused with either half missing — from 16, ALTER ROLE … CREATEDB needs
// RoleAlter on the role and CREATEDB of one's own.
func AllowsAll(f Facts, t Target, groups ...[]Right) bool {
	return Refusing(f, t, groups...) == nil
}

// Refusing is the first of groups that withholds the action (AllowsAll), nil
// when none does: the one to word the note or the banner from.
func Refusing(f Facts, t Target, groups ...[]Right) []Right {
	for _, g := range groups {
		if !RightsAllow(f, t, g...) {
			return g
		}
	}
	return nil
}

// AllowsAny reports whether rights permit the action on at least one of
// targets — a page whose rows are each another target (Member Of, each row a
// role to be granted). No targets withholds nothing.
func AllowsAny(f Facts, targets []Target, rights ...Right) bool {
	if len(targets) == 0 {
		return true
	}
	for _, t := range targets {
		if RightsAllow(f, t, rights...) {
			return true
		}
	}
	return false
}

// permits reports whether r permits the action on t for a probed
// non-superuser. Unknown answers (a role created since the probe) permit.
func (f Facts) permits(r Right, t Target) bool {
	c := f.Caps
	v16 := f.Version >= pgmo.PostgreSQL16
	switch r.kind {
	case kindAttribute:
		switch r.attr {
		case "CREATEDB":
			return c.CreateDB
		case "CREATEROLE":
			return c.CreateRole
		case "REPLICATION":
			return c.Replication
		case "BYPASSRLS":
			return c.BypassRLS
		}
	case kindOwner:
		return holds(c, t.Owner)
	case kindRelationOwner:
		return holds(c, t.RelationOwner)
	case kindSchemaOwner:
		return holds(c, t.SchemaOwner)
	case kindSchemaUsage:
		return t.SchemaGrants == nil || granted(c, t.SchemaGrants, pgmo.PrivilegeUsage)
	case kindDatabaseOwner:
		return holds(c, t.DatabaseOwner)
	case kindPredefined:
		return c.InRole(r.attr)
	case kindSignal:
		if t.AutovacuumWorker && c.InRole(signalAutovacuum) {
			return true
		}
		if f.superuserOnly(t) {
			return false
		}
		return c.InRole("pg_signal_backend") || holds(c, t.Role)
	case kindDatabaseCreate:
		if f.Database == nil {
			return true
		}
		// No database named is one never read: unknown, so offered.
		p, known := f.Database(t.Database)
		return p.Create || !known
	case kindPrivilege:
		return granted(c, t.Grants, r.priv)
	case kindGrantOption:
		for _, g := range t.Grants {
			// PUBLIC cannot hold a grant option.
			if g.Grantable && !g.IsPublic() && holds(c, g.Grantee) {
				return true
			}
		}
	case kindSelf:
		// A probed role always has a name, so no target role never matches.
		return t.Role == c.Role
	case kindRoleManage:
		return f.manages(t, v16)
	case kindRoleAlter:
		return f.manages(t, v16) && (v16 || !t.RoleReplication)
	case kindRoleGrantor:
		if t.RoleSuperuser {
			return false
		}
		if !v16 && c.CreateRole {
			return true
		}
		admin, known := c.AdminOf(t.Role)
		return admin || !known || t.Role == ""
	}
	return false
}

// manages is RoleManage: CREATEROLE, and from 16 ADMIN OPTION on the role;
// never a superuser role.
func (f Facts) manages(t Target, v16 bool) bool {
	if t.RoleSuperuser || !f.Caps.CreateRole {
		return false
	}
	if !v16 || t.Role == "" {
		return true
	}
	admin, known := f.Caps.AdminOf(t.Role)
	return admin || !known
}

// signalAutovacuum is the predefined role (18) that may signal autovacuum
// workers, which have no role of their own to hold the privileges of.
const signalAutovacuum = "pg_signal_autovacuum_worker"

// superuserOnly reports a Signal target only a superuser may signal: a
// process with no role, or a superuser role's — as Target says, or the probe
// (a role created since is unknown, so not refused).
func (f Facts) superuserOnly(t Target) bool {
	if t.Role == "" || t.RoleSuperuser {
		return true
	}
	super, _ := f.Caps.IsSuperuserRole(t.Role)
	return super
}

// granted reports whether grants give p to PUBLIC or to a role whose
// privileges c holds.
func granted(c *pgmo.Capabilities, grants []pgmo.PrivilegeGrant, p pgmo.Privilege) bool {
	for _, g := range grants {
		if g.Privilege == p && (g.IsPublic() || holds(c, g.Grantee)) {
			return true
		}
	}
	return false
}

// holds reports whether c holds role's privileges, unknown (a role created
// since the probe, or none named: "" is no role's name) counting as held.
func holds(c *pgmo.Capabilities, role string) bool {
	held, known := c.HoldsPrivilegesOf(role)
	return held || !known
}
