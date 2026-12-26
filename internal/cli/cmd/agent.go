package cmd

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"

	"github.com/radix29/pgms/internal/cli/connect"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/config"
)

// AgentContextCommand is `agent context`: the live facts an agent grounds
// itself in. `agent guide` takes the same connection options and, given one,
// adds this command's answer as its last section. Ported from gossms's
// agent.go.
func AgentContextCommand(d Deps) *spec.Command {
	return &spec.Command{
		Path:    []string{"agent", "context"},
		Summary: "Show what a profile reaches: server, role, database, ceiling, databases, missing privileges, profiles",
		Description: "Connects as every command will and reports what an agent should know before it acts: the " +
			"server's version, whether it is a standby and the managed service it runs on, the role privileges " +
			"are checked against (current_user) with its attributes and the predefined roles whose privileges " +
			"it holds, the connection's database and the role's privileges there, the default --allow and the " +
			"profile's ceiling (max_allow) that caps it, every database with whether the role may connect to " +
			"it, the privileges commands need that the role is known to lack (missing_permissions), and the " +
			"profiles saved on this machine. The rows of the commands that act on a <database> argument (db set, db " +
			"drop, maint backup) answer for --target-database, else for the connection's database: scope names it. A read that fails is a warning, and what it would have said is null.",
		Options: append(ConnectOptions(), spec.Option{Name: optTargetDatabase, Type: spec.TypeString,
			Help: "The database a later db set, db drop or maint backup will act on, its name exact: their rows answer " +
				"for it (default: the connection's)"}),
		Class: spec.ClassRead,
		Run:   d.agentContext,
		Examples: []string{
			"pgms agent context -p dev",
			"pgms agent context -p dev -o json",
			"pgms agent context --service pg18",
			"pgms agent context -p dev --target-database sales",
		},
	}
}

const optTargetDatabase = "target-database"

// contextTarget is the database missing_permissions' database rows answer
// for. An owner or privileges that were not read are "" and nil: unknown.
type contextTarget struct {
	name, owner string
	privs       *pgmo.DatabasePrivileges
}

// targetOf is --target-database, or the connection's database when it is
// not given, from the reads made. A listing that failed (dbs nil) leaves the
// owner unknown; one without the name is NOT_FOUND.
func targetOf(inv *spec.Invocation, database string, dbs []*pgmo.Database, privs map[string]pgmo.DatabasePrivileges) (contextTarget, error) {
	t := contextTarget{name: database}
	if name, _ := inv.Values[optTargetDatabase].(string); name != "" {
		t.name = name
	}
	if p, ok := privs[t.name]; ok {
		t.privs = &p
	}
	i := slices.IndexFunc(dbs, func(d *pgmo.Database) bool { return d.Name == t.name })
	switch {
	case i >= 0:
		t.owner = dbs[i].Owner
	case dbs != nil && t.name != database:
		return t, output.NewError(output.CodeNotFound, fmt.Sprintf("--target-database: no database %s on the server", pgsql.QuoteIdent(t.name)),
			"Run `pgms db list --include-templates` for the databases. The name is matched exactly, case included.")
	}
	return t, nil
}

func (d Deps) agentContext(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	res := &output.Result{}
	cfg, profile, ceiling, err := d.profileCeiling(inv)
	if err != nil {
		return nil, err
	}
	_, sc, err := d.dial(ctx, inv, cfg, profile, false, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	srv := sc.Server

	maxAllow, source := string(ceiling), "profile"
	switch {
	case profile == "":
		maxAllow, source = string(config.AllowAdmin), "none (ad-hoc connection: only --allow applies)"
	default:
		if p, err := cfg.ProfileByName(profile); err == nil && p.MaxAllow == "" {
			source = "default (the profile sets no max_allow)"
		}
	}

	info, err := srv.Info(ctx)
	if err != nil {
		res.Warnings = append(res.Warnings, "The server's details were not read: "+err.Error())
	}
	caps, err := srv.Capabilities(ctx)
	if err != nil {
		res.Warnings = append(res.Warnings, "The role's attributes and predefined roles were not probed: "+err.Error())
	}
	privs, err := srv.DatabasePrivileges(ctx)
	if err != nil {
		res.Warnings = append(res.Warnings, "Database privileges were not read: "+err.Error())
	}

	dbs, err := srv.Databases(ctx, pgmo.ObjectFilter{})
	if err != nil {
		res.Warnings = append(res.Warnings, "Databases were not read: "+err.Error())
	}
	target, err := targetOf(inv, srv.CurrentDatabase(), dbs, privs)
	if err != nil {
		return res, err
	}

	role := sc.User()
	if caps.Probed() {
		role = caps.Role
	}
	database := srv.CurrentDatabase()
	p, ok := privs[database]
	dbPrivs := output.Field{Key: "databasePrivileges", Null: !ok}
	if ok {
		dbPrivs.Value = strings.Join(heldPrivileges(p), ", ")
	}
	res.Fields = slices.Concat([]output.Field{
		{Key: "profile", Value: profile, Null: profile == ""},
		{Key: "address", Value: sc.Address()},
	}, versionFields(srv.Version()), infoFields(info), []output.Field{
		{Key: "role", Value: role},
	}, capabilityFields(caps), []output.Field{
		{Key: "database", Value: database},
		dbPrivs,
		{Key: "targetDatabase", Value: target.name},
		{Key: "defaultAllow", Value: string(spec.ClassRead)},
		{Key: "maxAllow", Value: maxAllow},
		{Key: "maxAllowSource", Value: source},
	})

	res.Sets = append(res.Sets, contextDatabases(dbs, privs), missingPermissions(caps, target))
	profiles, warn, err := d.contextProfiles(cfg, profile)
	res.Warnings = append(res.Warnings, warn...)
	if err != nil {
		res.Warnings = append(res.Warnings, "Profiles were not read: "+err.Error())
	}
	res.Sets = append(res.Sets, profiles)
	return res, nil
}

// infoFields is what Server.Info adds to the record: null when it was not
// read.
func infoFields(info *pgmo.ServerInfo) []output.Field {
	if info == nil {
		return []output.Field{{Key: "inRecovery", Null: true}, {Key: "managedService", Null: true}}
	}
	return []output.Field{
		{Key: "inRecovery", Value: boolText(info.InRecovery)},
		{Key: "managedService", Value: string(info.Managed)},
	}
}

// capabilityFields is the role's cluster-scope capabilities: null when they
// were not probed, since "not probed" is not "not held".
func capabilityFields(caps *pgmo.Capabilities) []output.Field {
	if !caps.Probed() {
		return []output.Field{{Key: "isSuperuser", Null: true}, {Key: "roleAttributes", Null: true},
			{Key: "predefinedRoles", Null: true}}
	}
	var attrs []string
	for _, a := range []struct {
		name string
		held bool
	}{
		{"CREATEROLE", caps.CreateRole}, {"CREATEDB", caps.CreateDB},
		{"REPLICATION", caps.Replication}, {"BYPASSRLS", caps.BypassRLS},
	} {
		if a.held {
			attrs = append(attrs, a.name)
		}
	}
	var roles []string
	for _, r := range pgmo.ProbedPredefinedRoles {
		if caps.InRole(r) {
			roles = append(roles, r)
		}
	}
	return []output.Field{
		{Key: "isSuperuser", Value: boolText(caps.IsSuperuser())},
		{Key: "roleAttributes", Value: strings.Join(attrs, ", ")},
		{Key: "predefinedRoles", Value: strings.Join(roles, ", ")},
	}
}

// heldPrivileges is the database privileges p holds, in GRANT's words.
func heldPrivileges(p pgmo.DatabasePrivileges) []string {
	var out []string
	for _, h := range []struct {
		name string
		held bool
	}{{"CREATE", p.Create}, {"CONNECT", p.Connect}, {"TEMPORARY", p.Temporary}} {
		if h.held {
			out = append(out, h.name)
		}
	}
	return out
}

// contextDatabases is every database of the cluster and what the role may
// do with it: accessible is DatabasePrivileges.CanConnect (CONNECT held, and
// the database takes connections), create and temporary its privileges —
// NULL when the privileges were not read.
func contextDatabases(dbs []*pgmo.Database, privs map[string]pgmo.DatabasePrivileges) output.Set {
	set := output.Set{Name: "databases", Columns: []output.Column{
		{Name: "name", Type: "name"}, {Name: "accessible", Type: "bool", Nullable: true},
		{Name: "create", Type: "bool", Nullable: true}, {Name: "temporary", Type: "bool", Nullable: true},
		{Name: "is_template", Type: "bool"},
	}}
	for _, db := range dbs {
		var accessible, create, temporary *string
		if p, ok := privs[db.Name]; ok {
			accessible, create, temporary = boolCell(p.CanConnect()), boolCell(p.Create), boolCell(p.Temporary)
		}
		set.Rows = append(set.Rows, []*string{ptr(db.Name), accessible, create, temporary, boolCell(db.IsTemplate)})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// contextProfiles is the saved profiles, by name, SSH profiles from their
// metadata as profile list's. An ad-hoc call has read no configuration yet;
// it reads it here, and a failure is only a warning, as an unloadable SSH
// file is (warn).
func (d Deps) contextProfiles(cfg *config.Config, profile string) (output.Set, []string, error) {
	set := output.Set{Name: "profiles", Columns: []output.Column{
		{Name: "name"}, {Name: "server"}, {Name: "database"}, {Name: "max_allow"},
	}}
	if profile == "" {
		loaded, err := d.load()
		if err != nil {
			return set, nil, err
		}
		cfg = loaded
	}
	meta, err := loaded(config.LoadMetadata())
	if err != nil {
		return set, nil, err
	}
	var profiles []config.Connection
	for _, c := range cfg.Profiles() {
		if c.SSH == nil {
			profiles = append(profiles, c)
		}
	}
	for _, c := range meta.Profiles() {
		if c.SSH != nil {
			profiles = append(profiles, c)
		}
	}
	slices.SortStableFunc(profiles, func(a, b config.Connection) int {
		return strings.Compare(strings.ToLower(a.Profile), strings.ToLower(b.Profile))
	})
	for _, c := range profiles {
		set.Rows = append(set.Rows, []*string{ptr(c.Profile), ptr(connect.Address(c)), ptr(c.Database),
			ptr(string(c.Ceiling()))})
	}
	set.TotalRowCount = len(set.Rows)
	return set, sshWarnings(meta), nil
}

// boolText is a record field's boolean.
func boolText(b bool) string { return strconv.FormatBool(b) }

// boolCell is a bool column's cell.
func boolCell(b bool) *string { return ptr(boolText(b)) }

// permissionNeed is one privilege a command needs beyond connecting, for
// missing_permissions. It is missing when the role's capabilities were
// probed and it holds none of roles (a superuser holds every one); a role
// the server does not define leaves it unknown, not missing.
type permissionNeed struct {
	permission string
	roles      []string // predefined roles, holding any: not missing
	// held, when set, answers in place of roles: a need no predefined role
	// covers.
	held func(*pgmo.Capabilities) bool
	// target, when set, answers instead for a need on the database a command
	// acts on; known is false when it was not read.
	target   func(*pgmo.Capabilities, contextTarget) (held, known bool)
	commands []string // the command paths it affects, as typed
	effect   string
}

// permissionNeeds is what the implemented commands need beyond connecting.
// Every command named here must exist (TestAgentContextNamesOnlyCommands).
var permissionNeeds = []permissionNeed{
	{
		permission: readAllSettings + " (role)",
		roles:      []string{readAllSettings},
		commands:   []string{"server info", "server config list", "server config get"},
		effect: "NULL, warned: the data directory and configuration file paths (server info); superuser-only " +
			"parameters hidden, warned (server config list), and NOT_FOUND (server config get)",
	},
	{
		permission: readAllStats + " (role)",
		roles:      []string{readAllStats},
		commands: []string{"db list", "db info", "monitor sessions", "monitor blocking", "monitor waits",
			"monitor top-queries", "maint health"},
		effect: "NULL, warned: the size of a database the role holds no CONNECT on (db list, db info); another " +
			"role's session shown with its state, wait and query withheld, and left out of monitor waits' " +
			"counts, warned; another role's statements with no query or query_id (monitor top-queries), warned; " +
			"old-transactions not checked or in part (maint health)",
	},
	{
		permission: "pg_monitor (role)",
		roles:      []string{"pg_monitor"},
		commands:   []string{"server log"},
		effect: "PERMISSION_DENIED: the log directory cannot be listed (--archive above 0), and before 17 the " +
			"current file cannot be named either. Reading a file also needs a superuser or EXECUTE on " +
			"pg_read_binary_file and pg_stat_file, which is not probed here",
	},
	{
		permission: pgStatScanTables + " (role)",
		roles:      []string{pgStatScanTables},
		commands:   []string{"object indexes", "maint index-fragmentation", "maint health"},
		effect: "PERMISSION_DENIED: pgstatindex (object indexes only with --fragmentation), which also needs the " +
			"pgstattuple extension in the database; bloat not checked, PARTIAL (maint health --check bloat)",
	},
	{
		permission: signalBackend + " (role)",
		roles:      []string{signalBackend},
		commands:   []string{"monitor kill", "job stop"},
		effect: "PERMISSION_DENIED: the sessions of roles whose privileges the role does not hold (a superuser's " +
			"need a superuser whatever is granted)",
	},
	{
		permission: "ADMIN OPTION on a role, or CREATEROLE",
		held:       administersRoles,
		commands:   []string{"security role add-member", "security role remove-member"},
		effect: "PERMISSION_DENIED: the role may grant and revoke no role. Holding it for one role is not holding " +
			"it for another",
	},
	{
		permission: "CREATEDB (role attribute)",
		held:       createsDatabases,
		commands:   []string{"db create", "maint restore"},
		effect: "PERMISSION_DENIED: the role may create no database (maint restore into one that does not " +
			"exist, or with --create)",
	},
	{
		permission: "ownership of the database",
		target: func(caps *pgmo.Capabilities, t contextTarget) (held, known bool) {
			if t.owner == "" {
				return false, false
			}
			return caps.HoldsPrivilegesOf(t.owner)
		},
		commands: []string{"db set", "db drop"},
		effect:   "PERMISSION_DENIED: only its owner, a member of the owner or a superuser alters or drops a database",
	},
	{
		permission: "CONNECT on the database",
		target: func(_ *pgmo.Capabilities, t contextTarget) (held, known bool) {
			return t.privs != nil && t.privs.Connect, t.privs != nil
		},
		commands: []string{"maint backup", "script db", "db space", "db table-sizes"},
		effect: "PERMISSION_DENIED: it cannot be opened. With it, maint backup also needs to read every table " +
			"(pg_read_all_data, or owning them), which is not probed here",
	},
}

// createsDatabases reports whether the role may CREATE DATABASE.
func createsDatabases(caps *pgmo.Capabilities) bool { return caps.IsSuperuser() || caps.CreateDB }

// administersRoles reports whether the role may change some role's members:
// a superuser, CREATEROLE (from 16 it still administers the roles it
// creates), or ADMIN OPTION on any role but itself.
func administersRoles(caps *pgmo.Capabilities) bool {
	if caps.IsSuperuser() || caps.CreateRole {
		return true
	}
	for name, r := range caps.Roles {
		if r.Admin && name != caps.Role {
			return true
		}
	}
	return false
}

// missing reports whether the need is known to be unmet by caps.
func (n permissionNeed) missing(caps *pgmo.Capabilities, target contextTarget) bool {
	if !caps.Probed() {
		return false
	}
	if n.target != nil {
		held, known := n.target(caps, target)
		return known && !held
	}
	if n.held != nil {
		return !n.held(caps)
	}
	answered := false
	for _, r := range n.roles {
		if caps.InRole(r) {
			return false
		}
		if _, defined := caps.PredefinedRoles[r]; defined {
			answered = true
		}
	}
	return answered
}

// missingPermissions is permissionNeeds the role is known to lack. Unprobed
// capabilities answer nothing, so list nothing.
func missingPermissions(caps *pgmo.Capabilities, target contextTarget) output.Set {
	set := output.Set{Name: "missing_permissions", Columns: []output.Column{
		{Name: "permission"}, {Name: "scope"}, {Name: "commands"}, {Name: "effect"},
	}}
	for _, n := range permissionNeeds {
		if n.missing(caps, target) {
			scope := "cluster"
			if n.target != nil {
				scope = "database " + pgsql.QuoteIdent(target.name)
			}
			set.Rows = append(set.Rows, []*string{ptr(n.permission), ptr(scope),
				ptr(strings.Join(n.commands, ", ")), ptr(n.effect)})
		}
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// PermissionNeedCommands is every command path missing_permissions names,
// for the test that keeps them real.
func PermissionNeedCommands() []string {
	var out []string
	for _, n := range permissionNeeds {
		out = append(out, n.commands...)
	}
	return out
}
