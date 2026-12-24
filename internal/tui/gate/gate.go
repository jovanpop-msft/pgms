package gate

import (
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
)

// gate.go holds the types the rule reads: [Right], what an action needs;
// [Facts], what the probe learned of the connected role; [Target], the object
// the action is aimed at. The rule is in allows.go, wording in text.go, the
// named sets in sets.go, menu wrappers in menu.go.

// kind is what a Right asks about.
type kind int

const (
	kindSuperuser kind = iota + 1
	kindAttribute
	kindOwner
	kindGrantOption
	kindSelf
	kindRoleManage
	kindRoleAlter
	kindRoleGrantor
	kindRelationOwner
	kindSchemaOwner
	kindOnSchema
	kindDatabaseCreate
	kindPrivilege
	kindDatabaseOwner
	kindPredefined
	kindSignal
)

// Right is one thing that permits an action. Any one of a set suffices
// (RightsAllow); a statement needing two at once asks AllowsAll.
//
// Every right was checked live on pg15 and pg18 against the statement it
// stands for, as a throwaway role holding it and one not: a right that
// withholds where the server allows hides a working action.
type Right struct {
	kind kind
	// attr is a kindAttribute's role attribute, as the server spells it,
	// or a kindPredefined's predefined role.
	attr string
	// priv is a kindPrivilege's or kindOnSchema's privilege, and on how the
	// sentence names the object holding the ACL ("the schema").
	priv pgmo.Privilege
	on   string
}

// PrivilegeOn is the privilege p on the object whose ACL is Target.Grants,
// held directly, through PUBLIC, or through a role whose privileges the
// connected role holds; on names that object in the sentence ("the
// table"). The owner's is in the ACL too (pgmo reads a never-set ACL as the
// owner's defaults), so an owner who revoked its own is refused, as the
// server refuses it. Unlike the other fields, empty Grants measure
// something: an ACL granting nothing, which refuses.
func PrivilegeOn(p pgmo.Privilege, on string) Right {
	return Right{kind: kindPrivilege, priv: p, on: on}
}

// The rights the application gates on.
var (
	// Superuser is the SUPERUSER attribute alone: LEAKPROOF, and granting
	// SUPERUSER. Every other right is held by a superuser as well, so a set
	// never needs to list it.
	Superuser = Right{kind: kindSuperuser}

	// CreateDB, CreateRole, Replication and BypassRLS are the connected
	// role's own attributes. From 16, ALTER ROLE grants CREATEDB,
	// REPLICATION and BYPASSRLS only to a role holding the attribute itself
	// ("Only roles with the CREATEDB attribute may change the CREATEDB
	// attribute").
	CreateDB    = Right{kind: kindAttribute, attr: "CREATEDB"}
	CreateRole  = Right{kind: kindAttribute, attr: "CREATEROLE"}
	Replication = Right{kind: kindAttribute, attr: "REPLICATION"}
	BypassRLS   = Right{kind: kindAttribute, attr: "BYPASSRLS"}

	// Ownership is holding the privileges of Target.Owner — the owner itself
	// or an inheriting member of it. ALTER, COMMENT ON and GRANT on an object
	// need it ("must be owner of table t"); a NOINHERIT member is refused.
	// No privilege grants it.
	Ownership = Right{kind: kindOwner}

	// GrantOption is holding some privilege on the object WITH GRANT
	// OPTION, through a role whose privileges the connected role holds: a
	// non-owner may then GRANT and REVOKE what it holds (Target.Grants).
	GrantOption = Right{kind: kindGrantOption}

	// Self is the target role being the connected role: it may change its
	// own password and its own ALTER ROLE … SET defaults, and nothing else of
	// itself, without CREATEROLE.
	Self = Right{kind: kindSelf}

	// RoleManage is what COMMENT ON ROLE and ALTER ROLE … SET need on
	// another role: CREATEROLE, and from 16 ADMIN OPTION on that role as
	// well. A superuser role is a superuser's alone.
	RoleManage = Right{kind: kindRoleManage}

	// RoleAlter is what ALTER ROLE … WITH needs (the attributes, connection
	// limit, password, expiry): RoleManage, and before 16 a target without
	// REPLICATION too ("must be superuser to alter replication roles").
	RoleAlter = Right{kind: kindRoleAlter}

	// RoleGrantor is what GRANT and REVOKE of Target.Role need: ADMIN
	// OPTION on it, or before 16 CREATEROLE. A superuser role is granted by a
	// superuser alone, ADMIN OPTION notwithstanding.
	RoleGrantor = Right{kind: kindRoleGrantor}
	// RelationOwnership is Ownership of Target.RelationOwner: the relation
	// a part belongs to. DROP STATISTICS takes the statistics object's owner
	// or its table's.
	RelationOwnership = Right{kind: kindRelationOwner}
	// SchemaOwnership is Ownership of Target.SchemaOwner: DROP takes an
	// object's owner or its schema's. Unknown (no owner read) is held.
	SchemaOwnership = Right{kind: kindSchemaOwner}
	// DatabaseCreate is the CREATE privilege on Target.Database (held, or
	// through PUBLIC or an inherited role): ALTER SCHEMA … RENAME TO needs
	// it besides the schema's ownership ("permission denied for database").
	// Read from the connection's per-database probe; unprobed is held.
	DatabaseCreate = Right{kind: kindDatabaseCreate}
	// SchemaCreate is the CREATE privilege on the schema whose ACL is
	// Target.Grants (PrivilegeOn): CREATE SEQUENCE and every other object
	// created in a schema need it ("permission denied for schema s").
	SchemaCreate = PrivilegeOn(pgmo.PrivilegeCreate, "the schema")
	// SchemaUsage is the USAGE privilege on the schema whose ACL is
	// Target.SchemaGrants: a statement naming an object in a schema needs it
	// besides its right on the object ("permission denied for schema s"), the
	// object's and the schema's owner included. Unknown (nil) is held.
	SchemaUsage = Right{kind: kindOnSchema, priv: pgmo.PrivilegeUsage, on: "the schema"}
	// SchemaRename is the CREATE privilege on the schema whose ACL is
	// Target.SchemaGrants: renaming some objects in it needs that besides their
	// ownership ("permission denied for schema s"). Unknown (nil) is held.
	SchemaRename = Right{kind: kindOnSchema, priv: pgmo.PrivilegeCreate, on: "the schema"}
	// DatabaseOwnership is holding the privileges of Target.DatabaseOwner:
	// VACUUM and ANALYZE of any relation in the database but a shared
	// catalog. Unknown (no owner read) is held.
	DatabaseOwnership = Right{kind: kindDatabaseOwner}
	// PgMaintain is holding the privileges of pg_maintain (17 and later):
	// VACUUM, ANALYZE, REINDEX, CLUSTER and REFRESH MATERIALIZED VIEW of
	// every relation, and REINDEX DATABASE. Never held where the server
	// does not define it.
	PgMaintain = Right{kind: kindPredefined, attr: "pg_maintain"}
	// Signal is what pg_cancel_backend and pg_terminate_backend need on a
	// process of Target.Role: that role's privileges, or pg_signal_backend's.
	// A superuser role's process (RoleSuperuser, or the probe's answer for
	// Role), and one with no role (the autovacuum launcher), are a
	// superuser's alone — from 18 an autovacuum worker (AutovacuumWorker) is
	// also pg_signal_autovacuum_worker's —, pg_signal_backend notwithstanding: "must be a
	// superuser to cancel superuser query" on 15, "permission denied to
	// cancel query" on 18. The server's auxiliary processes (checkpointer,
	// background writer, …) are no one's: the server answers false with a
	// WARNING, which the caller reports.
	Signal = Right{kind: kindSignal}
)

// Facts is what the gate knows of the connected role: the cluster-scope
// capabilities (nil or unprobed: nothing known) and the server's version,
// which moves the role rules at 16.
type Facts struct {
	Caps    *pgmo.Capabilities
	Version pgmo.ServerVersion
	// Database answers a database's privileges from the cache (known false:
	// nothing known), nil for none — DatabaseCreate then holds.
	Database func(name string) (p pgmo.DatabasePrivileges, known bool)
}

// FactsOf is sc's facts, from the cache: no query, so the UI goroutine may
// ask. A nil connection knows nothing.
func FactsOf(sc *db.ServerConn) Facts {
	if sc == nil || sc.Server == nil {
		return Facts{}
	}
	return Facts{Caps: sc.Capabilities(), Version: sc.Server.Version(), Database: sc.CachedDatabasePrivileges}
}

// Target is the object an action is aimed at: the fields a right reads. A
// field left empty is "nothing to measure", which a right reading it answers
// by allowing.
type Target struct {
	// Owner is the object's owning role (Ownership); RelationOwner the
	// owner of the relation a part is on (RelationOwnership);
	// SchemaOwner the owner of the schema it is in (SchemaOwnership);
	// DatabaseOwner the owner of the database it is in (DatabaseOwnership).
	Owner, RelationOwner, SchemaOwner, DatabaseOwner string
	// Database is the database the action is in (DatabaseCreate).
	Database string

	// Grants are the object's ACL as read (GrantOption). A NULL ACL is the
	// owner's alone, which Ownership already answers for.
	Grants []pgmo.PrivilegeGrant
	// SchemaGrants are the ACL of the schema the object is in (SchemaUsage, SchemaRename):
	// nil where none was read, empty but not nil for one granting nothing.
	SchemaGrants []pgmo.PrivilegeGrant

	// Role is the role the action is aimed at (Self, RoleManage, RoleAlter,
	// RoleGrantor), RoleSuperuser and RoleReplication its attributes.
	Role                           string
	RoleSuperuser, RoleReplication bool

	// AutovacuumWorker is a process that is one (Signal).
	AutovacuumWorker bool
}

// SignalTarget is the Target for a signal sent to process s: its role,
// "" for a process with none.
func SignalTarget(s *pgmo.Session) Target {
	return Target{Role: s.Role, AutovacuumWorker: s.BackendType == "autovacuum worker"}
}

// RoleTarget is the Target for an action aimed at role r.
func RoleTarget(r *pgmo.Role) Target {
	return Target{Role: r.Name, RoleSuperuser: r.Superuser, RoleReplication: r.Replication}
}
