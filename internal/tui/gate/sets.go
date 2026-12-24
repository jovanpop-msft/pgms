package gate

import "github.com/radix29/pgmo"

// sets.go is the named right sets an action asks about, one function per
// action family so a set is never written twice and cannot drift. Each was
// checked live on pg15 and pg18.

// OwnerRights are what permits ALTER and COMMENT ON an object with an owner:
// a schema, sequence, table, index (its table's owner), view, routine,
// database, tablespace, extension. The owner's privileges alone; a superuser
// besides, as always.
func OwnerRights() []Right { return []Right{Ownership} }

// PrivilegeRights are what permits GRANT and REVOKE on an object: its owner's
// privileges, or a grant option held on it (which permits granting that
// privilege only; the server refuses the rest).
func PrivilegeRights() []Right { return []Right{Ownership, GrantOption} }

// RoleGeneralRights are what permits a write on a role's General page: ALTER
// ROLE … WITH, or, on one's own role, a new password (the one ALTER ROLE a
// role may make of itself without CREATEROLE) — so it is also what permits
// the Password rows. RoleAttributeRights narrows it per attribute.
func RoleGeneralRights() []Right { return []Right{RoleAlter, Self} }

// RoleParameterRights are what permits ALTER ROLE … [IN DATABASE …] SET: a
// role manages its own defaults (only those the server lets a user set).
func RoleParameterRights() []Right { return []Right{RoleManage, Self} }

// RoleCommentRights are what permits COMMENT ON ROLE — not Self: a role may
// not comment on itself without CREATEROLE (and from 16 ADMIN OPTION on
// itself).
func RoleCommentRights() []Right { return []Right{RoleManage} }

// RoleGrantRights are what permits GRANT and REVOKE of a role, aimed at the
// role being granted.
func RoleGrantRights() []Right { return []Right{RoleGrantor} }

// RoleAttributeRights are the groups ALTER ROLE … WITH attr needs, every
// group passing (AllowsAll): attr as the server spells it (SUPERUSER,
// CREATEDB, …).
//
//   - SUPERUSER: a superuser.
//   - REPLICATION and BYPASSRLS: before 16 a superuser; from 16 RoleAlter
//     and the attribute held oneself.
//   - CREATEDB: RoleAlter, and from 16 CREATEDB held oneself.
//   - Every other (LOGIN, CREATEROLE, INHERIT, CONNECTION LIMIT, VALID
//     UNTIL): RoleAlter.
func RoleAttributeRights(attr string, v pgmo.ServerVersion) [][]Right {
	v16 := v >= pgmo.PostgreSQL16
	alter := []Right{RoleAlter}
	switch attr {
	case "SUPERUSER":
		return [][]Right{{Superuser}}
	case "REPLICATION":
		if !v16 {
			return [][]Right{{Superuser}}
		}
		return [][]Right{alter, {Replication}}
	case "BYPASSRLS":
		if !v16 {
			return [][]Right{{Superuser}}
		}
		return [][]Right{alter, {BypassRLS}}
	case "CREATEDB":
		if v16 {
			return [][]Right{alter, {CreateDB}}
		}
	}
	return [][]Right{alter}
}

// SignalRights are what permits Cancel Query and Terminate Session on a
// process of Target.Role (SignalTarget). Checked live on pg15 and pg18 as a
// role holding pg_signal_backend and one not, against a superuser's client
// session, the autovacuum launcher (no role) and the checkpointer.
func SignalRights() []Right { return []Right{Signal} }

// LeakproofRights are what permits marking a function LEAKPROOF; NOT
// LEAKPROOF is the owner's.
func LeakproofRights() []Right { return []Right{Superuser} }

// DropRights are what permits DROP of an object with an owner and no schema
// (InSchemaDropRights for one in a schema), and any object's
// RENAME TO and SET SCHEMA (the new schema's CREATE is the server's to
// check): its owner's privileges. A relation's part (column, constraint,
// index, trigger, policy, rule) is its relation's owner's.
func DropRights() []Right { return []Right{Ownership} }

// InSchemaDropRights are what permits DROP of an object in a schema (a
// relation, index, routine, sequence, type, domain): its owner's privileges or
// its schema's owner's. RENAME TO and SET SCHEMA are its own owner's alone
// (DropRights).
func InSchemaDropRights() []Right { return []Right{Ownership, SchemaOwnership} }

// StatisticsDropRights are what permits DROP STATISTICS: the statistics
// object's owner, its table's or its schema's. Renaming or moving one is its
// own owner's alone (DropRights).
func StatisticsDropRights() []Right { return []Right{Ownership, RelationOwnership, SchemaOwnership} }

// UserMappingDropRights are the groups DROP USER MAPPING needs, both passing
// (AllowsAll): the foreign server's owner drops any mapping of it, and a role
// its own (Target.Role) with USAGE on the server (Target.Grants) — not one it
// only holds through membership, nor PUBLIC's.
func UserMappingDropRights() [][]Right {
	return [][]Right{
		{Ownership, Self},
		{Ownership, PrivilegeOn(pgmo.PrivilegeUsage, "the foreign server")},
	}
}

// SchemaRenameRights are the groups ALTER SCHEMA … RENAME TO needs, both
// passing (AllowsAll): the schema's ownership and CREATE on its database.
// DROP SCHEMA needs the ownership alone.
func SchemaRenameRights() [][]Right { return [][]Right{{Ownership}, {DatabaseCreate}} }

// DatabaseRenameRights are the groups ALTER DATABASE … RENAME TO needs:
// the database's ownership and the CREATEDB attribute ("permission denied
// to rename database"). DROP DATABASE needs the ownership alone.
func DatabaseRenameRights() [][]Right { return [][]Right{{Ownership}, {CreateDB}} }

// RoleDropRights are what permits DROP ROLE and ALTER ROLE … RENAME TO:
// RoleManage — CREATEROLE, from 16 with ADMIN OPTION on the role; a
// superuser role a superuser's. The connected role itself is refused both
// whatever it holds ("current user cannot be renamed"), which is the
// caller's to withhold.
func RoleDropRights() []Right { return []Right{RoleManage} }

// The rights each New dialog's CREATE needs (P8.7b), checked live on pg15
// and pg18 as a role holding each and one not:
//
//   - CREATE SCHEMA: CREATE on the database. AUTHORIZATION another role
//     also takes membership in it (from 16, its SET option): the server's
//     to refuse.
//   - CREATE SEQUENCE (and every object created in a schema): CREATE on
//     the schema (SchemaCreate, Target.Grants the schema's ACL).
//   - CREATE ROLE: CREATEROLE; each attribute as RoleAttributeRights says
//     for a role not yet existing (15: CREATEDB with CREATEROLE alone,
//     SUPERUSER, REPLICATION and BYPASSRLS a superuser's; 16: CREATEDB,
//     REPLICATION and BYPASSRLS held oneself). IN ROLE r is RoleGrantor on
//     r (16: ADMIN OPTION on r; 15: CREATEROLE). ROLE and ADMIN, which make
//     other roles members of the new one, need nothing more.
//   - CREATE DATABASE: CREATEDB. OWNER another role takes membership in it
//     (16: SET), the server's to refuse.
//   - CREATE TABLESPACE: a superuser.
//   - CREATE EXTENSION: CREATE on the database for a trusted extension, a
//     superuser for any other.

// SchemaCreateRights are what permits CREATE SCHEMA, and installing a
// trusted extension: CREATE on the database (Target.Database).
func SchemaCreateRights() []Right { return []Right{DatabaseCreate} }

// InSchemaCreateRights are what permits creating an object in a schema:
// CREATE on it (Target.Grants its ACL).
func InSchemaCreateRights() []Right { return []Right{SchemaCreate} }

// RoleCreateRights are what permits CREATE ROLE at all.
func RoleCreateRights() []Right { return []Right{CreateRole} }

// DatabaseCreateRights are what permits CREATE DATABASE.
func DatabaseCreateRights() []Right { return []Right{CreateDB} }

// TablespaceCreateRights are what permits CREATE TABLESPACE, and installing
// an untrusted extension.
func TablespaceCreateRights() []Right { return []Right{Superuser} }

// The rights P8.7c's CREATEs need besides CREATE on the schema, checked
// live on pg15 and pg18 as a role holding each and one not:
//
//   - CREATE INDEX: ownership of the table or materialized view ("must be
//     owner of table t") and CREATE on its schema ("permission denied for
//     schema s"), even for the owner.
//   - CREATE TRIGGER: TRIGGER on the table ("permission denied for table
//     t"), and EXECUTE on the function (PUBLIC's by default).
//   - CREATE POLICY: ownership of the table.
//   - CREATE EVENT TRIGGER: a superuser.
//   - CREATE FUNCTION / PROCEDURE: USAGE on the language ("permission
//     denied for language plpgsql"), which an untrusted one (c) grants
//     nobody but a superuser, and CREATE on the schema.

// IndexCreateRights are what permits CREATE INDEX on a relation
// (Target.Owner its owner); CREATE on its schema is asked apart.
func IndexCreateRights() []Right { return []Right{Ownership} }

// TriggerCreateRights are what permits CREATE TRIGGER on a relation
// (Target.Grants its ACL).
func TriggerCreateRights() []Right { return []Right{PrivilegeOn(pgmo.PrivilegeTrigger, "the table")} }

// PolicyCreateRights are what permits CREATE POLICY on a table (Target.Owner
// its owner).
func PolicyCreateRights() []Right { return []Right{Ownership} }

// EventTriggerCreateRights are what permits CREATE EVENT TRIGGER.
func EventTriggerCreateRights() []Right { return []Right{Superuser} }

// LanguageUsageRights are what permits writing a routine in a language
// (Target.Grants its ACL): an untrusted language's ACL grants USAGE to no
// one, so only a superuser passes.
func LanguageUsageRights() []Right { return []Right{PrivilegeOn(pgmo.PrivilegeUsage, "the language")} }

// The rights the Maintenance menu's commands need (P10.4), checked live on
// pg15–pg18 as a role holding each and one not:
//
//   - VACUUM and ANALYZE of a relation: its owner, or the database's
//     owner; from 17 also MAINTAIN on it or pg_maintain. Anyone else is not
//     refused but skipped with a WARNING, so the gate is what tells.
//   - REINDEX TABLE / INDEX, CLUSTER, REFRESH MATERIALIZED VIEW: the
//     relation's owner ("must be owner of table t"; 17: "permission denied
//     for table t"), not the database's; from 17 also MAINTAIN or
//     pg_maintain.
//   - Database-wide VACUUM, ANALYZE and REINDEX DATABASE: the database's
//     owner ("must be owner of database d" for REINDEX; VACUUM and ANALYZE
//     skip what the role may not touch), from 17 also pg_maintain. Even the
//     owner's VACUUM skips the shared catalogs, with a warning each.
//   - Any of them naming a relation or an index also needs USAGE on its schema
//     (SchemaUsageRights); the database-wide ones name none.

// SchemaUsageRights are what permits naming an object in a schema
// (Target.SchemaGrants its ACL): USAGE on it, or pg_read_all_data or
// pg_write_all_data, which hold it on every schema. pg_maintain does not.
func SchemaUsageRights() []Right {
	return []Right{SchemaUsage, {kind: kindPredefined, attr: "pg_read_all_data"}, {kind: kindPredefined, attr: "pg_write_all_data"}}
}

// InSchemaRenameRights are what permits, besides the object's ownership,
// RENAME TO on a relation, index, routine or statistics object
// (Target.SchemaGrants its schema's ACL): CREATE on the schema, as if it were
// made anew. A type's, a domain's and a relation's part's rename does not ask.
func InSchemaRenameRights() []Right { return []Right{SchemaRename} }

// MaintainRights are what permits REINDEX, CLUSTER and REFRESH
// MATERIALIZED VIEW of a relation or one of its indexes (Target.Owner the
// relation's owner, Grants its ACL).
func MaintainRights(v pgmo.ServerVersion) []Right {
	if v < pgmo.PostgreSQL17 {
		return []Right{Ownership}
	}
	return []Right{Ownership, PrivilegeOn(pgmo.PrivilegeMaintain, "the relation"), PgMaintain}
}

// VacuumRights are what permits VACUUM and ANALYZE of a relation:
// MaintainRights, or the database's ownership (Target.DatabaseOwner).
func VacuumRights(v pgmo.ServerVersion) []Right {
	return append(MaintainRights(v), DatabaseOwnership)
}

// DatabaseMaintainRights are what permits a database-wide VACUUM, ANALYZE
// or REINDEX DATABASE (Target.Owner the database's owner).
func DatabaseMaintainRights(v pgmo.ServerVersion) []Right {
	if v < pgmo.PostgreSQL17 {
		return []Right{Ownership}
	}
	return []Right{Ownership, PgMaintain}
}
