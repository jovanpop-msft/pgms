package gate

import (
	"slices"
	"strings"

	"github.com/radix29/pgmo"
)

// text.go words what a withheld action needs: the sentence a read-only page
// opens with, and the short note a withheld menu item carries.

// ReadOnlyPrefix opens the banner of a page whose writes are withheld.
const ReadOnlyPrefix = "Read-only: this role cannot change these settings. "

// phrase is how the sentence names r for target t, "" for a right with
// nothing to ask for there (Self on another role; a role right on a role
// only a superuser may touch).
func (f Facts) phrase(r Right, t Target) string {
	v16 := f.Version >= pgmo.PostgreSQL16
	switch r.kind {
	case kindSuperuser:
		return "SUPERUSER"
	case kindAttribute:
		return "the " + r.attr + " attribute"
	case kindOwner:
		if t.Owner == "" {
			return "ownership of the object"
		}
		return "the privileges of its owner (" + t.Owner + ")"
	case kindRelationOwner:
		if t.RelationOwner == "" {
			return "ownership of its table"
		}
		return "the privileges of its table's owner (" + t.RelationOwner + ")"
	case kindSchemaOwner:
		if t.SchemaOwner == "" {
			return "ownership of its schema"
		}
		return "the privileges of its schema's owner (" + t.SchemaOwner + ")"
	case kindSchemaUsage:
		return "USAGE on the schema"
	case kindDatabaseCreate:
		return "CREATE on the database"
	case kindDatabaseOwner:
		if t.DatabaseOwner == "" {
			return "ownership of the database"
		}
		return "the privileges of the database's owner (" + t.DatabaseOwner + ")"
	case kindPredefined:
		if !f.Caps.Defines(r.attr) {
			return ""
		}
		return "membership in " + r.attr
	case kindSignal:
		if t.AutovacuumWorker && f.Caps.Defines(signalAutovacuum) {
			return "membership in " + signalAutovacuum
		}
		if f.superuserOnly(t) {
			return ""
		}
		return "the privileges of " + t.Role + " or membership in pg_signal_backend"
	case kindPrivilege:
		return string(r.priv) + " on " + r.on
	case kindGrantOption:
		return "a privilege on it WITH GRANT OPTION"
	case kindRoleManage, kindRoleAlter:
		if t.RoleSuperuser || r.kind == kindRoleAlter && !v16 && t.RoleReplication {
			return ""
		}
		if v16 {
			return "CREATEROLE with ADMIN OPTION on " + roleWord(t.Role)
		}
		return "CREATEROLE"
	case kindRoleGrantor:
		if t.RoleSuperuser {
			return ""
		}
		if v16 {
			return "ADMIN OPTION on " + roleWord(t.Role)
		}
		return "ADMIN OPTION on " + roleWord(t.Role) + " or CREATEROLE"
	}
	return ""
}

// roleWord names a target role, "a role" when there is none (AllowsAny's
// sentence).
func roleWord(role string) string {
	if role == "" {
		return "a role"
	}
	return role
}

// orList joins names the way the sentence reads them: "A", "A or B",
// "A, B or C".
func orList(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// RequiresText is the sentence for an action on t withheld for want of any
// one of rights: "Requires A, B or SUPERUSER." SUPERUSER, which holds every
// right, ends every list.
func RequiresText(f Facts, t Target, rights ...Right) string {
	var names []string
	for _, r := range rights {
		if p := f.phrase(r, t); p != "" && !slices.Contains(names, p) && p != "SUPERUSER" {
			names = append(names, p)
		}
	}
	return "Requires " + orList(append(names, "SUPERUSER")) + "."
}

// ReadOnlyReason is the banner of a page whose writes on t need any one of
// rights: "" while RightsAllow lets them through, the prefix and
// RequiresText's sentence otherwise.
func ReadOnlyReason(f Facts, t Target, rights ...Right) string {
	if RightsAllow(f, t, rights...) {
		return ""
	}
	return ReadOnlyPrefix + RequiresText(f, t, rights...)
}

// ReadOnlyReasonAny is ReadOnlyReason for a page whose rows are each another
// target (AllowsAny): "" while rights permit the writes on any one of
// targets.
func ReadOnlyReasonAny(f Facts, targets []Target, rights ...Right) string {
	if AllowsAny(f, targets, rights...) {
		return ""
	}
	return ReadOnlyPrefix + RequiresText(f, Target{}, rights...)
}

// note is a withheld menu item's note: the first right with something to ask
// for, short — the whole sentence would double a context menu's width.
func (f Facts) note(t Target, rights ...Right) string {
	for _, r := range rights {
		switch r.kind {
		case kindOwner, kindRelationOwner, kindSchemaOwner:
			return "needs ownership"
		case kindGrantOption:
			return "needs a grant option"
		case kindSignal:
			if !f.superuserOnly(t) {
				return "needs pg_signal_backend"
			}
		}
		if p := f.phrase(r, t); p != "" {
			return "needs " + p
		}
	}
	return "needs SUPERUSER"
}
