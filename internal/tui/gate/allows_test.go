package gate

import (
	"strings"
	"testing"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
)

// caps is a probed non-superuser "app" with the given attributes and
// role access; "app" holds its own privileges.
func caps(roles map[string]pgmo.RoleAccess, attrs ...string) *pgmo.Capabilities {
	c := &pgmo.Capabilities{Role: "app", PredefinedRoles: map[string]bool{}, Roles: map[string]pgmo.RoleAccess{"app": {Privileges: true}}}
	for k, v := range roles {
		c.Roles[k] = v
	}
	for _, a := range attrs {
		switch a {
		case "CREATEDB":
			c.CreateDB = true
		case "CREATEROLE":
			c.CreateRole = true
		case "REPLICATION":
			c.Replication = true
		case "BYPASSRLS":
			c.BypassRLS = true
		case "SUPERUSER":
			c.Superuser = true
		}
	}
	return c
}

const (
	v15 = pgmo.ServerVersion(150000)
	v16 = pgmo.ServerVersion(160000)
)

// Nothing is withheld when nothing is known, nor from a superuser, nor by an
// empty set.
func TestRightsAllowFailsOpen(t *testing.T) {
	every := []Right{Superuser, CreateDB, CreateRole, Replication, BypassRLS, Ownership, GrantOption, Self, RoleManage, RoleAlter, RoleGrantor, RelationOwnership, SchemaOwnership, DatabaseCreate, SchemaCreate, SchemaUsage, SchemaRename, DatabaseOwnership, PgMaintain, Signal}
	target := Target{Owner: "other", RelationOwner: "other", SchemaOwner: "other", DatabaseOwner: "other", SchemaGrants: []pgmo.PrivilegeGrant{}, Database: "db", Role: "su", RoleSuperuser: true, RoleReplication: true}
	for _, f := range []Facts{
		{},
		{Caps: &pgmo.Capabilities{}, Version: v16}, // zero: not probed
		{Caps: caps(map[string]pgmo.RoleAccess{"other": {}, "su": {}}, "SUPERUSER"), Version: v16},
	} {
		for _, r := range every {
			if !RightsAllow(f, target, r) {
				t.Errorf("%+v withheld by %+v", f.Caps, r)
			}
		}
	}
	if !RightsAllow(Facts{Caps: caps(nil), Version: v16}, target) {
		t.Error("an empty set withheld")
	}
}

// Ownership is the owner's privileges: its own, an inheriting member's; not a
// NOINHERIT member's. An owner the probe never saw, or none, is offered.
func TestOwnership(t *testing.T) {
	f := Facts{Caps: caps(map[string]pgmo.RoleAccess{"grp": {Privileges: true}, "other": {}, "admin": {Admin: true}}), Version: v16}
	for owner, want := range map[string]bool{"app": true, "grp": true, "other": false, "admin": false, "created_since": true, "": true} {
		if got := RightsAllow(f, Target{Owner: owner}, OwnerRights()...); got != want {
			t.Errorf("owner %q: %v, want %v", owner, got, want)
		}
	}
}

// A grant option held through a role whose privileges the role holds permits
// the Privileges page; one held by a role it does not inherit, a plain
// privilege, or PUBLIC's does not; an unknown grantee does.
func TestGrantOption(t *testing.T) {
	f := Facts{Caps: caps(map[string]pgmo.RoleAccess{"grp": {Privileges: true}, "other": {}}), Version: v16}
	for _, tc := range []struct {
		g    pgmo.PrivilegeGrant
		want bool
	}{
		{pgmo.PrivilegeGrant{Grantee: "app", Grantable: true}, true},
		{pgmo.PrivilegeGrant{Grantee: "grp", Grantable: true}, true},
		{pgmo.PrivilegeGrant{Grantee: "new", Grantable: true}, true},
		{pgmo.PrivilegeGrant{Grantee: "other", Grantable: true}, false},
		{pgmo.PrivilegeGrant{Grantee: "app"}, false},
		{pgmo.PrivilegeGrant{Grantee: "", Grantable: true}, false},
	} {
		got := RightsAllow(f, Target{Owner: "other", Grants: []pgmo.PrivilegeGrant{tc.g}}, PrivilegeRights()...)
		if got != tc.want {
			t.Errorf("%+v: %v, want %v", tc.g, got, tc.want)
		}
	}
	if !RightsAllow(f, Target{Owner: "grp"}, PrivilegeRights()...) {
		t.Error("the owner's member refused the Privileges page")
	}
}

// The role rules, by version, as checked live on pg15 and pg18.
func TestRoleRights(t *testing.T) {
	admin := map[string]pgmo.RoleAccess{"managed": {Admin: true}, "plain": {}, "su": {Admin: true}}
	managed, plain := Target{Role: "managed"}, Target{Role: "plain"}
	su := Target{Role: "su", RoleSuperuser: true}
	repl := Target{Role: "plain", RoleReplication: true}
	self := Target{Role: "app"}
	created := Target{Role: "created_since"}
	for _, tc := range []struct {
		name  string
		f     Facts
		t     Target
		right Right
		want  bool
	}{
		// 15: CREATEROLE manages every non-superuser role.
		{"15 manage plain", Facts{Caps: caps(admin, "CREATEROLE"), Version: v15}, plain, RoleManage, true},
		{"15 manage su", Facts{Caps: caps(admin, "CREATEROLE"), Version: v15}, su, RoleManage, false},
		{"15 manage no createrole", Facts{Caps: caps(admin), Version: v15}, managed, RoleManage, false},
		{"15 alter replication role", Facts{Caps: caps(admin, "CREATEROLE"), Version: v15}, repl, RoleAlter, false},
		{"15 manage replication role", Facts{Caps: caps(admin, "CREATEROLE"), Version: v15}, repl, RoleManage, true},
		{"15 grant by createrole", Facts{Caps: caps(admin, "CREATEROLE"), Version: v15}, plain, RoleGrantor, true},
		{"15 grant by admin", Facts{Caps: caps(admin), Version: v15}, managed, RoleGrantor, true},
		{"15 grant nothing", Facts{Caps: caps(admin), Version: v15}, plain, RoleGrantor, false},
		{"15 grant su", Facts{Caps: caps(admin, "CREATEROLE"), Version: v15}, su, RoleGrantor, false},
		// 16: CREATEROLE and ADMIN OPTION on the role.
		{"16 manage admin", Facts{Caps: caps(admin, "CREATEROLE"), Version: v16}, managed, RoleManage, true},
		{"16 manage no admin", Facts{Caps: caps(admin, "CREATEROLE"), Version: v16}, plain, RoleManage, false},
		{"16 manage admin no createrole", Facts{Caps: caps(admin), Version: v16}, managed, RoleManage, false},
		{"16 manage created since", Facts{Caps: caps(admin, "CREATEROLE"), Version: v16}, created, RoleManage, true},
		{"16 alter replication role", Facts{Caps: caps(admin, "CREATEROLE"), Version: v16}, Target{Role: "managed", RoleReplication: true}, RoleAlter, true},
		{"16 manage su", Facts{Caps: caps(admin, "CREATEROLE"), Version: v16}, su, RoleManage, false},
		{"16 grant by createrole", Facts{Caps: caps(admin, "CREATEROLE"), Version: v16}, plain, RoleGrantor, false},
		{"16 grant by admin", Facts{Caps: caps(admin), Version: v16}, managed, RoleGrantor, true},
		{"16 grant created since", Facts{Caps: caps(admin), Version: v16}, created, RoleGrantor, true},
		{"16 grant su", Facts{Caps: caps(admin), Version: v16}, su, RoleGrantor, false},
		// Self.
		{"self", Facts{Caps: caps(admin), Version: v16}, self, Self, true},
		{"not self", Facts{Caps: caps(admin), Version: v16}, plain, Self, false},
	} {
		if got := RightsAllow(tc.f, tc.t, tc.right); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The role sets: a role may change its own password and defaults, not its
// comment or attributes.
func TestRoleSets(t *testing.T) {
	f := Facts{Caps: caps(nil), Version: v16}
	self := Target{Role: "app"}
	if !RightsAllow(f, self, RoleGeneralRights()...) || !RightsAllow(f, self, RoleParameterRights()...) {
		t.Error("own General or Parameters withheld")
	}
	if RightsAllow(f, self, RoleCommentRights()...) {
		t.Error("own Comment offered without CREATEROLE")
	}
	if AllowsAll(f, self, RoleAttributeRights("LOGIN", v16)...) {
		t.Error("own LOGIN offered without CREATEROLE")
	}
}

// Each attribute's groups, by version and by what the role holds itself.
func TestRoleAttributeRights(t *testing.T) {
	roles := map[string]pgmo.RoleAccess{"managed": {Admin: true}}
	managed := Target{Role: "managed"}
	for _, tc := range []struct {
		attr  string
		v     pgmo.ServerVersion
		attrs []string
		want  bool
	}{
		{"LOGIN", v15, []string{"CREATEROLE"}, true},
		{"LOGIN", v16, []string{"CREATEROLE"}, true},
		{"LOGIN", v16, nil, false},
		{"SUPERUSER", v16, []string{"CREATEROLE", "CREATEDB", "REPLICATION", "BYPASSRLS"}, false},
		{"SUPERUSER", v16, []string{"SUPERUSER"}, true},
		{"CREATEDB", v15, []string{"CREATEROLE"}, true},
		{"CREATEDB", v16, []string{"CREATEROLE"}, false},
		{"CREATEDB", v16, []string{"CREATEROLE", "CREATEDB"}, true},
		{"CREATEDB", v16, []string{"CREATEDB"}, false},
		{"REPLICATION", v15, []string{"CREATEROLE", "REPLICATION"}, false},
		{"REPLICATION", v16, []string{"CREATEROLE"}, false},
		{"REPLICATION", v16, []string{"CREATEROLE", "REPLICATION"}, true},
		{"BYPASSRLS", v15, []string{"CREATEROLE", "BYPASSRLS"}, false},
		{"BYPASSRLS", v16, []string{"CREATEROLE", "BYPASSRLS"}, true},
		{"BYPASSRLS", v16, []string{"CREATEROLE"}, false},
		{"CREATEROLE", v16, []string{"CREATEROLE"}, true},
	} {
		f := Facts{Caps: caps(roles, tc.attrs...), Version: tc.v}
		if got := AllowsAll(f, managed, RoleAttributeRights(tc.attr, tc.v)...); got != tc.want {
			t.Errorf("%s on %d holding %v: %v, want %v", tc.attr, tc.v, tc.attrs, got, tc.want)
		}
	}
}

// Each attribute right reads its own attribute.
func TestAttributeRightsReadTheirField(t *testing.T) {
	for _, tc := range []struct {
		r    Right
		attr string
	}{{CreateDB, "CREATEDB"}, {CreateRole, "CREATEROLE"}, {Replication, "REPLICATION"}, {BypassRLS, "BYPASSRLS"}} {
		for _, held := range []string{"CREATEDB", "CREATEROLE", "REPLICATION", "BYPASSRLS"} {
			f := Facts{Caps: caps(nil, held), Version: v16}
			if got := RightsAllow(f, Target{}, tc.r); got != (held == tc.attr) {
				t.Errorf("%s holding %s: %v", tc.attr, held, got)
			}
		}
	}
	f := Facts{Caps: caps(nil, "CREATEDB", "CREATEROLE", "REPLICATION", "BYPASSRLS"), Version: v16}
	if RightsAllow(f, Target{}, LeakproofRights()...) {
		t.Error("LEAKPROOF offered to a non-superuser")
	}
}

// AllowsAny passes when one target does; none passing withholds; no target
// withholds nothing.
func TestAllowsAny(t *testing.T) {
	f := Facts{Caps: caps(map[string]pgmo.RoleAccess{"a": {}, "b": {Admin: true}}), Version: v16}
	if !AllowsAny(f, []Target{{Role: "a"}, {Role: "b"}}, RoleGrantRights()...) {
		t.Error("withheld with b grantable")
	}
	if AllowsAny(f, []Target{{Role: "a"}}, RoleGrantRights()...) {
		t.Error("offered with nothing grantable")
	}
	if !AllowsAny(f, nil, RoleGrantRights()...) {
		t.Error("no targets withheld")
	}
	if ReadOnlyReasonAny(f, []Target{{Role: "b"}}, RoleGrantRights()...) != "" {
		t.Error("a reason while allowed")
	}
	if got := ReadOnlyReasonAny(f, []Target{{Role: "a"}}, RoleGrantRights()...); got != ReadOnlyPrefix+"Requires ADMIN OPTION on a role or SUPERUSER." {
		t.Errorf("reason %q", got)
	}
}

// The sentence names what would permit the action, SUPERUSER last.
func TestRequiresText(t *testing.T) {
	f16 := Facts{Caps: caps(nil), Version: v16}
	f15 := Facts{Caps: caps(nil), Version: v15}
	for _, tc := range []struct {
		f      Facts
		t      Target
		rights []Right
		want   string
	}{
		{f16, Target{Owner: "grp"}, OwnerRights(), "Requires the privileges of its owner (grp) or SUPERUSER."},
		{f16, Target{Owner: "grp"}, PrivilegeRights(), "Requires the privileges of its owner (grp), a privilege on it WITH GRANT OPTION or SUPERUSER."},
		{f16, Target{Role: "r"}, RoleGeneralRights(), "Requires CREATEROLE with ADMIN OPTION on r or SUPERUSER."},
		{f15, Target{Role: "r"}, RoleGeneralRights(), "Requires CREATEROLE or SUPERUSER."},
		{f15, Target{Role: "r", RoleReplication: true}, RoleGeneralRights(), "Requires SUPERUSER."},
		{f16, Target{Role: "r", RoleSuperuser: true}, RoleCommentRights(), "Requires SUPERUSER."},
		{f15, Target{Role: "r"}, RoleGrantRights(), "Requires ADMIN OPTION on r or CREATEROLE or SUPERUSER."},
		{f16, Target{}, []Right{CreateDB, Superuser}, "Requires the CREATEDB attribute or SUPERUSER."},
	} {
		if got := RequiresText(tc.f, tc.t, tc.rights...); got != tc.want {
			t.Errorf("RequiresText = %q, want %q", got, tc.want)
		}
	}
	f16 = Facts{Caps: caps(map[string]pgmo.RoleAccess{"grp": {}}), Version: v16}
	if got := ReadOnlyReason(f16, Target{Owner: "grp"}, OwnerRights()...); !strings.HasPrefix(got, ReadOnlyPrefix) {
		t.Errorf("ReadOnlyReason = %q", got)
	}
	if got := ReadOnlyReason(f16, Target{Owner: "app"}, OwnerRights()...); got != "" {
		t.Errorf("ReadOnlyReason for the owner = %q", got)
	}
}

// Item ANDs the gate into the item's own predicate, with a note shown only
// when the gate is why it is grey.
func TestItem(t *testing.T) {
	sc := &db.ServerConn{} // unprobed: offered
	item := Item(controls.MenuItem{Label: "Drop"}, sc, Target{Owner: "other"}, OwnerRights()...)
	if !item.Enabled() {
		t.Error("an unprobed connection withheld the item")
	}
	if item.Note != "needs ownership" || !item.NoteWhen() {
		t.Errorf("note %q", item.Note)
	}
	off := Item(controls.MenuItem{Label: "Drop", Enabled: func() bool { return false }}, sc, Target{}, OwnerRights()...)
	if off.Enabled() || off.NoteWhen() {
		t.Error("the item's own predicate lost, or the note blamed the gate")
	}
	if same := Item(controls.MenuItem{Label: "x"}, sc, Target{}); same.Enabled != nil || same.Note != "" {
		t.Error("an item with no rights was changed")
	}

	// Probed as "app", owning nothing of "other"'s.
	f := pgmotest.New(t)
	f.On("pg_control_system", pgmotest.Rows([]any{int64(77)}))
	f.On("pg_has_role", pgmotest.Rows([]any{"app", false, false, false, false, false, []string{}, []string{},
		[]string{"app", "other"}, []bool{true, false}, []bool{false, false}, []bool{false, false}}))
	probed := &db.ServerConn{Server: f.Server()}
	probed.ProbeCapabilities(t.Context())
	if Item(controls.MenuItem{Label: "Drop"}, probed, Target{Owner: "other"}, OwnerRights()...).Enabled() {
		t.Error("offered to a role not holding the owner's privileges")
	}
	if !Item(controls.MenuItem{Label: "Drop"}, probed, Target{Owner: "app"}, OwnerRights()...).Enabled() {
		t.Error("withheld from the owner")
	}
}

// DROP STATISTICS is its owner's, its table's or its schema's; renaming it its
// owner's alone. Any other object in a schema is its owner's or the schema's to
// drop.
func TestStatisticsDropRights(t *testing.T) {
	f := Facts{Caps: caps(map[string]pgmo.RoleAccess{"other": {}}), Version: v16}
	for _, tc := range []struct {
		owner, rel, schema string
		drop, ren          bool
	}{
		{"app", "other", "other", true, true},
		{"other", "app", "other", true, false},
		{"other", "other", "app", true, false},
		{"other", "other", "other", false, false},
		{"other", "", "other", true, false}, // no table owner known: offered
		{"other", "other", "", true, false}, // nor a schema's
	} {
		tg := Target{Owner: tc.owner, RelationOwner: tc.rel, SchemaOwner: tc.schema}
		if got, want := RightsAllow(f, tg, InSchemaDropRights()...), tc.owner == "app" || tc.schema != "other"; got != want {
			t.Errorf("%+v drop of a table: %v, want %v", tg, got, want)
		}
		if got := RightsAllow(f, tg, StatisticsDropRights()...); got != tc.drop {
			t.Errorf("%+v drop: %v, want %v", tg, got, tc.drop)
		}
		if got := RightsAllow(f, tg, DropRights()...); got != tc.ren {
			t.Errorf("%+v rename: %v, want %v", tg, got, tc.ren)
		}
	}
	if got := RequiresText(f, Target{Owner: "other", RelationOwner: "other", SchemaOwner: "other"}, StatisticsDropRights()...); got !=
		"Requires the privileges of its owner (other), the privileges of its table's owner (other), the privileges of its schema's owner (other) or SUPERUSER." {
		t.Errorf("RequiresText = %q", got)
	}
}

// Renaming a schema takes its ownership and CREATE on the database, read
// from the per-database probe: not held withholds, unknown (no probe, a
// database the probe did not see) offers.
func TestSchemaRenameRights(t *testing.T) {
	privs := map[string]pgmo.DatabasePrivileges{"db": {Create: false, Connect: true}, "open": {Create: true}}
	lookup := func(name string) (pgmo.DatabasePrivileges, bool) { p, ok := privs[name]; return p, ok }
	f := Facts{Caps: caps(map[string]pgmo.RoleAccess{"other": {}}), Version: v16, Database: lookup}
	for _, tc := range []struct {
		owner, db string
		want      bool
	}{
		{"app", "db", false},
		{"app", "open", true},
		{"app", "created_since", true},
		{"app", "", true},
		{"other", "open", false},
	} {
		if got := AllowsAll(f, Target{Owner: tc.owner, Database: tc.db}, SchemaRenameRights()...); got != tc.want {
			t.Errorf("owner %q in %q: %v, want %v", tc.owner, tc.db, got, tc.want)
		}
	}
	if !AllowsAll(Facts{Caps: caps(nil), Version: v16}, Target{Owner: "app", Database: "db"}, SchemaRenameRights()...) {
		t.Error("no database lookup withheld")
	}
	if got := RequiresText(f, Target{Database: "db"}, DatabaseCreate); got != "Requires CREATE on the database or SUPERUSER." {
		t.Errorf("RequiresText = %q", got)
	}
}

// Renaming a database takes its ownership and CREATEDB; dropping it the
// ownership alone.
func TestDatabaseRenameRights(t *testing.T) {
	for _, tc := range []struct {
		attrs []string
		owner string
		want  bool
	}{
		{[]string{"CREATEDB"}, "app", true},
		{nil, "app", false},
		{[]string{"CREATEDB"}, "other", false},
	} {
		f := Facts{Caps: caps(map[string]pgmo.RoleAccess{"other": {}}, tc.attrs...), Version: v15}
		if got := AllowsAll(f, Target{Owner: tc.owner}, DatabaseRenameRights()...); got != tc.want {
			t.Errorf("%v owner %q: %v, want %v", tc.attrs, tc.owner, got, tc.want)
		}
	}
}

// CREATE in a schema is read from its ACL (each case's owner, "other", one
// the role does not hold): a grant to the role, to a role whose privileges
// it holds, or to PUBLIC; one to a role it does not hold, USAGE alone or an
// ACL granting nothing refuse (checked live on 15 and 18:
// "permission denied for schema s").
func TestSchemaCreate(t *testing.T) {
	f := Facts{Caps: caps(map[string]pgmo.RoleAccess{"grp": {Privileges: true}, "other": {}}), Version: v16}
	grant := func(grantee string, p pgmo.Privilege) []pgmo.PrivilegeGrant {
		return []pgmo.PrivilegeGrant{{Grantee: "other", Privilege: pgmo.PrivilegeCreate}, {Grantee: grantee, Privilege: p}}
	}
	for _, tc := range []struct {
		name   string
		grants []pgmo.PrivilegeGrant
		want   bool
	}{
		{"to the role", grant("app", pgmo.PrivilegeCreate), true},
		{"to a held role", grant("grp", pgmo.PrivilegeCreate), true},
		{"to PUBLIC", grant("", pgmo.PrivilegeCreate), true},
		{"to a role not held", grant("other", pgmo.PrivilegeCreate), false},
		{"USAGE alone", grant("app", pgmo.PrivilegeUsage), false},
		{"an ACL granting nothing", nil, false},
	} {
		if got := RightsAllow(f, Target{Grants: tc.grants}, InSchemaCreateRights()...); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := RequiresText(f, Target{}, InSchemaCreateRights()...); got != "Requires CREATE on the schema or SUPERUSER." {
		t.Errorf("RequiresText = %q", got)
	}
}

// The create sets (P8.7b): each the right its CREATE needs, checked live on
// 15 and 18.
func TestCreateRights(t *testing.T) {
	privs := map[string]pgmo.DatabasePrivileges{"db": {Create: false}, "open": {Create: true}}
	lookup := func(name string) (pgmo.DatabasePrivileges, bool) { p, ok := privs[name]; return p, ok }
	plain := Facts{Caps: caps(nil), Version: v16, Database: lookup}
	all := Facts{Caps: caps(nil, "CREATEDB", "CREATEROLE"), Version: v16, Database: lookup}
	for _, tc := range []struct {
		name         string
		rights       []Right
		t            Target
		plain, attrs bool
	}{
		{"schema in db", SchemaCreateRights(), Target{Database: "db"}, false, false},
		{"schema in open", SchemaCreateRights(), Target{Database: "open"}, true, true},
		{"role", RoleCreateRights(), Target{}, false, true},
		{"database", DatabaseCreateRights(), Target{}, false, true},
		{"tablespace", TablespaceCreateRights(), Target{}, false, false},
	} {
		if got := RightsAllow(plain, tc.t, tc.rights...); got != tc.plain {
			t.Errorf("%s, no attributes: %v, want %v", tc.name, got, tc.plain)
		}
		if got := RightsAllow(all, tc.t, tc.rights...); got != tc.attrs {
			t.Errorf("%s, CREATEDB and CREATEROLE: %v, want %v", tc.name, got, tc.attrs)
		}
	}
}

// A role not yet existing (Target{}) is CREATE ROLE's: RoleAttributeRights
// then asks CREATEROLE alone on 15 for CREATEDB, and CREATEDB held oneself
// too on 16; SUPERUSER, and on 15 REPLICATION, a superuser's.
func TestRoleAttributeRightsForANewRole(t *testing.T) {
	for _, tc := range []struct {
		attr  string
		v     pgmo.ServerVersion
		attrs []string
		want  bool
	}{
		{"CREATEDB", v15, []string{"CREATEROLE"}, true},
		{"CREATEDB", v16, []string{"CREATEROLE"}, false},
		{"CREATEDB", v16, []string{"CREATEROLE", "CREATEDB"}, true},
		{"REPLICATION", v15, []string{"CREATEROLE", "REPLICATION"}, false},
		{"REPLICATION", v16, []string{"CREATEROLE", "REPLICATION"}, true},
		{"SUPERUSER", v16, []string{"CREATEROLE"}, false},
		{"LOGIN", v16, []string{"CREATEROLE"}, true},
		{"LOGIN", v16, nil, false},
	} {
		f := Facts{Caps: caps(nil, tc.attrs...), Version: tc.v}
		if got := AllowsAll(f, Target{}, RoleAttributeRights(tc.attr, tc.v)...); got != tc.want {
			t.Errorf("%s on %d with %v: %v, want %v", tc.attr, tc.v, tc.attrs, got, tc.want)
		}
	}
}

// The Maintenance menu's rights, as checked live on pg15–pg18: the
// relation's owner everywhere; the database's owner for VACUUM and ANALYZE
// only; from 17 MAINTAIN on the relation or pg_maintain.
func TestMaintainRights(t *testing.T) {
	const v17 = pgmo.ServerVersion(170000)
	roles := map[string]pgmo.RoleAccess{"other": {}, "dbo": {}}
	plain := caps(roles)
	maint := caps(roles)
	maint.PredefinedRoles["pg_maintain"] = true
	undefined := caps(roles) // a 15 or 16 server: no pg_maintain at all
	grant := []pgmo.PrivilegeGrant{{Grantee: "app", Privilege: pgmo.PrivilegeMaintain}}
	for _, tc := range []struct {
		name   string
		f      Facts
		t      Target
		rights []Right
		want   bool
	}{
		{"owner reindexes", Facts{Caps: plain, Version: v15}, Target{Owner: "app"}, MaintainRights(v15), true},
		{"non-owner may not reindex", Facts{Caps: plain, Version: v15}, Target{Owner: "other", DatabaseOwner: "app"}, MaintainRights(v15), false},
		{"database owner vacuums", Facts{Caps: plain, Version: v15}, Target{Owner: "other", DatabaseOwner: "app"}, VacuumRights(v15), true},
		{"non-owner may not vacuum", Facts{Caps: plain, Version: v15}, Target{Owner: "other", DatabaseOwner: "dbo"}, VacuumRights(v15), false},
		{"unknown database owner vacuums", Facts{Caps: plain, Version: v15}, Target{Owner: "other"}, VacuumRights(v15), true},
		{"MAINTAIN ignored before 17", Facts{Caps: plain, Version: v16}, Target{Owner: "other", Grants: grant}, MaintainRights(v16), false},
		{"MAINTAIN on 17", Facts{Caps: plain, Version: v17}, Target{Owner: "other", Grants: grant}, MaintainRights(v17), true},
		{"pg_maintain on 17", Facts{Caps: maint, Version: v17}, Target{Owner: "other"}, MaintainRights(v17), true},
		{"no MAINTAIN on 17", Facts{Caps: plain, Version: v17}, Target{Owner: "other"}, MaintainRights(v17), false},
		{"database owner, database-wide", Facts{Caps: plain, Version: v15}, Target{Owner: "app"}, DatabaseMaintainRights(v15), true},
		{"pg_maintain, database-wide", Facts{Caps: maint, Version: v17}, Target{Owner: "other"}, DatabaseMaintainRights(v17), true},
		{"non-owner, database-wide", Facts{Caps: undefined, Version: v16}, Target{Owner: "other"}, DatabaseMaintainRights(v16), false},
	} {
		if got := RightsAllow(tc.f, tc.t, tc.rights...); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// USAGE on the schema: pg_read_all_data and pg_write_all_data hold it
	// everywhere, pg_maintain does not.
	for role, want := range map[string]bool{"": false, "pg_maintain": false, "pg_read_all_data": true, "pg_write_all_data": true} {
		c := caps(roles)
		c.PredefinedRoles[role] = true
		f := Facts{Caps: c, Version: v17}
		if got := RightsAllow(f, Target{Owner: "app", SchemaGrants: []pgmo.PrivilegeGrant{}}, SchemaUsageRights()...); got != want {
			t.Errorf("a member of %q uses a schema granting nothing: %v, want %v", role, got, want)
		}
	}
	defined := caps(roles)
	defined.PredefinedRoles["pg_maintain"] = false
	for _, tc := range []struct {
		f    Facts
		t    Target
		r    []Right
		want string
	}{
		{Facts{Caps: undefined, Version: v16}, Target{Owner: "other", DatabaseOwner: "dbo"}, VacuumRights(v16),
			"Requires the privileges of its owner (other), the privileges of the database's owner (dbo) or SUPERUSER."},
		{Facts{Caps: defined, Version: v17}, Target{Owner: "other"}, MaintainRights(v17),
			"Requires the privileges of its owner (other), MAINTAIN on the relation, membership in pg_maintain or SUPERUSER."},
	} {
		if got := RequiresText(tc.f, tc.t, tc.r...); got != tc.want {
			t.Errorf("RequiresText = %q\nwant %q", got, tc.want)
		}
	}
}

// Signal is the process's role's privileges or pg_signal_backend; a
// superuser role's process and one with no role are a superuser's alone,
// whatever else is held. A role the probe never saw is offered.
func TestSignal(t *testing.T) {
	roles := map[string]pgmo.RoleAccess{"grp": {Privileges: true}, "other": {}, "su": {Superuser: true}, "susub": {Privileges: true, Superuser: true}}
	plain := Facts{Caps: caps(roles), Version: v16}
	sig := Facts{Caps: caps(roles), Version: v16}
	sig.Caps.PredefinedRoles["pg_signal_backend"] = true
	for _, tc := range []struct {
		f    Facts
		t    Target
		want bool
	}{
		{plain, Target{Role: "app"}, true}, // its own sessions
		{plain, Target{Role: "grp"}, true}, // an inherited role's
		{plain, Target{Role: "other"}, false},
		{plain, Target{Role: "new"}, true}, // unknown: offered
		{sig, Target{Role: "other"}, true},
		{sig, Target{Role: "su"}, false},    // the probe says superuser
		{sig, Target{Role: "susub"}, false}, // privileges held, still superuser's
		{sig, Target{Role: "x", RoleSuperuser: true}, false},
		{sig, Target{}, false}, // no role: autovacuum
		{Facts{Caps: caps(roles, "SUPERUSER"), Version: v16}, Target{}, true},
	} {
		if got := RightsAllow(tc.f, tc.t, SignalRights()...); got != tc.want {
			t.Errorf("Signal on %+v (pg_signal_backend %v) = %v, want %v", tc.t, tc.f.Caps.InRole("pg_signal_backend"), got, tc.want)
		}
	}
	// An autovacuum worker is also pg_signal_autovacuum_worker's, where the
	// server defines it (18); the launcher is not.
	worker, launcher := SignalTarget(&pgmo.Session{BackendType: "autovacuum worker"}), SignalTarget(&pgmo.Session{BackendType: "autovacuum launcher"})
	av := Facts{Caps: caps(roles), Version: pgmo.PostgreSQL18}
	av.Caps.PredefinedRoles[signalAutovacuum] = true
	none := Facts{Caps: caps(roles), Version: pgmo.PostgreSQL18}
	none.Caps.PredefinedRoles[signalAutovacuum] = false
	none.Caps.PredefinedRoles["pg_signal_backend"] = true
	if !RightsAllow(av, worker, SignalRights()...) || RightsAllow(av, launcher, SignalRights()...) ||
		RightsAllow(av, Target{Role: "other"}, SignalRights()...) || RightsAllow(none, worker, SignalRights()...) {
		t.Error("pg_signal_autovacuum_worker is not measured on autovacuum workers alone")
	}
	if got := none.note(worker, Signal); got != "needs membership in pg_signal_autovacuum_worker" {
		t.Errorf("worker's note = %q", got)
	}
	if got := sig.note(worker, Signal); got != "needs SUPERUSER" {
		t.Errorf("worker's note before 18 = %q", got)
	}
	if got := plain.note(Target{Role: "other"}, Signal); got != "needs pg_signal_backend" {
		t.Errorf("note = %q", got)
	}
	if got := sig.note(Target{Role: "su"}, Signal); got != "needs SUPERUSER" {
		t.Errorf("superuser's note = %q", got)
	}
	if got := RequiresText(plain, Target{Role: "other"}, Signal); got != "Requires the privileges of other or membership in pg_signal_backend or SUPERUSER." {
		t.Errorf("RequiresText = %q", got)
	}
}
