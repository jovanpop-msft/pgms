package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/sqltext"
)

// security grant / revoke: gossms's security_permissions.go over pgmo's
// ApplyPrivileges. Neither takes --confirm: each is undone by the other, and
// --dry-run is the safeguard. PostgreSQL has no DENY. Several privileges are
// one statement, so all or none are granted, where gossms sends one each.

// The security writes' own options, beside security_role_members.go's.
const (
	optOn              = "on"
	optTo              = "to"
	optFrom            = "from"
	optWithGrantOption = "with-grant-option"
	optGrantOptionOnly = "grant-option-only"
	optForRole         = "for-role"
)

// The --on classes that are not object kinds: what is left of "::", in lower
// case.
const (
	onDatabase      = "database"
	onSchema        = "schema"
	onTablespace    = "tablespace"
	onLanguage      = "language"
	onWrapper       = "foreign data wrapper"
	onForeignServer = "foreign server"
	onObject        = "object"
)

// onObjectKinds are the object kinds each --on class that names a schema's
// object finds, GRANT's own words: ON TABLE takes a view, ON FUNCTION an
// aggregate. A trigger is not among them: it has no privileges.
var onObjectKinds = map[string][]string{
	onObject: slices.DeleteFunc(slices.Clone(objectKinds),
		func(k string) bool { return k == kindTrigger || k == kindSchema }),
	"table":     {kindTable, kindView, kindMaterializedView, kindForeignTable},
	"sequence":  {kindSequence},
	"function":  {kindFunction, kindAggregate},
	"procedure": {kindProcedure},
	"routine":   routineKinds,
	"type":      {kindType, kindDomain},
	"domain":    {kindDomain},
}

// columnPrivileges are the privileges a column takes.
var columnPrivileges = []pgmo.Privilege{pgmo.PrivilegeSelect, pgmo.PrivilegeInsert, pgmo.PrivilegeUpdate, pgmo.PrivilegeReferences}

const onHelp = "What the privilege is on: an object, <schema.name> or f(int, text), or <class>::<name> — TABLE, SEQUENCE, " +
	"FUNCTION, PROCEDURE, ROUTINE, TYPE, DOMAIN, SCHEMA, DATABASE (alone: the connection's), TABLESPACE, LANGUAGE, " +
	"FOREIGN DATA WRAPPER, FOREIGN SERVER, PARAMETER, LARGE OBJECT (its OID); ALL TABLES|SEQUENCES|FUNCTIONS|PROCEDURES|ROUTINES " +
	"IN SCHEMA::<schema>; or, for objects not created yet, 'DEFAULT TABLES|SEQUENCES|FUNCTIONS|TYPES|SCHEMAS|LARGE OBJECTS', " +
	"the first four also IN SCHEMA::<schema>"

func grantCommands(d Deps) []*spec.Command {
	args := []spec.Arg{{Name: "privilege", Required: true, Repeat: true,
		Help: "Privilege name, such as SELECT or USAGE, or ALL; several separated by commas"}}
	options := func(roleOpt, roleHelp string, own ...spec.Option) []spec.Option {
		return slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{
			{Name: optOn, Type: spec.TypeString, Help: onHelp},
			{Name: roleOpt, Type: spec.TypeString, Help: roleHelp + ", exactly as stored; PUBLIC is every role"},
			{Name: optColumns, Type: spec.TypeString, Help: "Only these columns of a table or view, comma-separated"},
			{Name: optForRole, Type: spec.TypeString,
				Help: "With --on DEFAULT …: the role creating the objects, exactly as stored; default the connected role"},
		}, own)
	}
	const shared = " --on names the object: a bare name is a table, view, sequence, routine, type or domain of the " +
		"connection's database (-d), looked up across schemas when it names none and folded as an identifier; a class " +
		"before :: picks the kind (TABLE takes views too, FUNCTION aggregates), and is how a schema, database, " +
		"tablespace, language, foreign-data wrapper, foreign server, parameter or large object is named. DATABASE:: and " +
		"TABLESPACE:: take any of the cluster's. 'ALL TABLES IN SCHEMA::sales' is every table and view the schema holds " +
		"now; 'DEFAULT TABLES IN SCHEMA::sales' those that --for-role (default the connected role) will create there, " +
		"'DEFAULT TABLES' anywhere in the database (ALTER DEFAULT PRIVILEGES): existing objects keep what they have. The object and the role are read first: either missing is exit 8. A privilege the object does " +
		"not take is exit 2, the hint listing those it does; MAINTAIN needs 17 (exit 11). Several privileges are one " +
		"statement: all or none. Record: verb, permission, class, object, objectCount (ALL … IN SCHEMA), owner, columns, " +
		"principal, principalType, modifier. Set permissions: the role's own entries on the object, its columns " +
		"included (with ALL … IN SCHEMA one row per object, columns left out) — after the change, or " +
		"with --dry-run as they stand. A change the set does not show is a warning, and so is one that changes " +
		"nothing. Needs --allow admin, and to own the object or hold the privilege WITH GRANT OPTION; without: exit 9."
	return []*spec.Command{
		{
			Path:    []string{"security", "grant"},
			Summary: "Grant privileges on an object to a role",
			Description: "GRANT <privilege> ON <object> TO <role>. A table's privilege is no use without USAGE on its " +
				"schema, which is a grant of its own. --with-grant-option lets the role grant it on." + shared,
			Args: args,
			Options: options(optTo, "Role granted to",
				spec.Option{Name: optWithGrantOption, Type: spec.TypeBool, Help: "WITH GRANT OPTION: the role may grant the privilege on"}),
			Class: spec.ClassAdmin,
			Run:   d.securityPrivilegeChange(pgmo.ActionGrant),
			Examples: []string{
				"pgms security grant SELECT --on sales.orders --to app_reader -p dev --allow admin --dry-run",
				"pgms security grant USAGE --on SCHEMA::sales --to app_reader -p dev --allow admin",
				"pgms security grant SELECT,UPDATE --on sales.orders --columns status,note --to app -p dev --allow admin",
				"pgms security grant EXECUTE --on 'sales.total(int)' --to app -p dev --allow admin",
				"pgms security grant SELECT --on 'ALL TABLES IN SCHEMA::sales' --to app_reader -p dev --allow admin",
				"pgms security grant SELECT --on 'DEFAULT TABLES IN SCHEMA::sales' --for-role owner --to app_reader -p dev --allow admin",
			},
		},
		{
			Path:    []string{"security", "revoke"},
			Summary: "Revoke privileges on an object from a role",
			Description: "REVOKE <privilege> ON <object> FROM <role>. It takes back the role's own grant only: what the " +
				"role holds through PUBLIC or, for a column, on the whole table stays, and is a warning; what it holds " +
				"through its roles is not looked at (security permissions). It also takes back only what the object's " +
				"owner granted (or the connected role, when it is not the owner): an entry of another grantor stays, " +
				"a warning naming it. --cascade also revokes what the role granted on through its grant option; " +
				"without it the server refuses while such a grant exists (exit 5). --grant-option-only keeps the " +
				"privilege and takes back only the right to grant it on." + shared,
			Args: args,
			Options: options(optFrom, "Role revoked from",
				spec.Option{Name: optCascade, Type: spec.TypeBool, Help: "CASCADE: also revoke what the role granted on"},
				spec.Option{Name: optGrantOptionOnly, Type: spec.TypeBool,
					Help: "GRANT OPTION FOR: keep the privilege, take back the right to grant it on"}),
			Class: spec.ClassAdmin,
			Run:   d.securityPrivilegeChange(pgmo.ActionRevoke),
			Examples: []string{
				"pgms security revoke SELECT --on sales.orders --from app_reader -p dev --allow admin --dry-run",
				"pgms security revoke CONNECT --on DATABASE::sales --from PUBLIC -p dev --allow admin",
				"pgms security revoke EXECUTE --on 'DEFAULT FUNCTIONS' --from PUBLIC -p dev --allow admin --dry-run",
			},
		},
	}
}

// onSpec is --on split before connecting: its class, in lower case, and the
// name after "::", unparsed ("" for a bare DATABASE, or a DEFAULT class
// without IN SCHEMA). forRole is --for-role, "" when not given.
type onSpec struct{ class, name, forRole string }

// parseOn splits --on's value. A known class before "::" picks the kind, its
// ASCII case ignored; a bare DATABASE is the connection's, a bare DEFAULT
// class the database's; anything else is an object's name.
func parseOn(s string) (onSpec, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return onSpec{}, usageError("--on is required", onHelp+".")
	}
	if before, name, ok := strings.Cut(s, "::"); ok && !strings.ContainsAny(before, `".(`) {
		class := onClass(before)
		_, known := onObjectKinds[class]
		_, allIn := onAllIn[class]
		_, inSchema, isDefault := defaultOf(class)
		switch class {
		case onDatabase, onSchema, onTablespace, onLanguage, onWrapper, onForeignServer, onParameter, onLargeObject:
			known = true
		}
		known = known || allIn || isDefault && inSchema
		if !known {
			return onSpec{}, usageError(fmt.Sprintf("--on %s: unknown class %q", s, strings.TrimSpace(before)),
				onHelp+".")
		}
		if name = strings.TrimSpace(name); name == "" {
			return onSpec{}, usageError(fmt.Sprintf("--on %s: no name after ::", s), onHelp+".")
		}
		return onSpec{class: class, name: name}, nil
	}
	class := onClass(s)
	if _, inSchema, ok := defaultOf(class); ok && !inSchema || class == onDatabase {
		return onSpec{class: class}, nil
	}
	return onSpec{class: onObject, name: s}, nil
}

// onClass is an --on class as written, in lower case, its spaces collapsed.
func onClass(s string) string { return strings.Join(strings.Fields(sqltext.LowerASCII(s)), " ") }

// parsePrivileges is the privilege argument's words as names: joined, split
// at commas, each in upper case with its spaces collapsed, duplicates
// dropped. ALL [PRIVILEGES] is all, and stands alone; TEMP is TEMPORARY.
func parsePrivileges(words []string) (privs []pgmo.Privilege, all bool, err error) {
	text := strings.Join(words, " ")
	for part := range strings.SplitSeq(text, ",") {
		name := strings.Join(strings.Fields(sqltext.UpperASCII(part)), " ")
		switch name {
		case "":
			return nil, false, usageError(fmt.Sprintf("privilege %q: an empty name", text),
				"Name the privilege, such as SELECT; separate several with commas: SELECT,INSERT.")
		case "ALL", "ALL PRIVILEGES":
			all = true
			continue
		case "TEMP":
			name = string(pgmo.PrivilegeTemporary)
		}
		if p := pgmo.Privilege(name); !slices.Contains(privs, p) {
			privs = append(privs, p)
		}
	}
	if all && privs != nil {
		return nil, false, usageError(fmt.Sprintf("privilege %q: ALL is every privilege, and stands alone", text), "Write ALL alone, or list the privileges.")
	}
	return privs, all, nil
}

func joinPrivileges(ps []pgmo.Privilege) string {
	s := slicex.Map(ps, func(p pgmo.Privilege) string { return string(p) })
	return strings.Join(s, ", ")
}

// privilegeRequest is grant's or revoke's arguments, checked before
// connecting. role is "" for PUBLIC, as pgmo's Grantee is.
type privilegeRequest struct {
	change  pgmo.PrivilegeChange
	on      onSpec
	role    string
	columns []string
}

func newPrivilegeRequest(inv *spec.Invocation, action pgmo.PrivilegeAction) (privilegeRequest, error) {
	req := privilegeRequest{change: pgmo.PrivilegeChange{Action: action}}
	var err error
	if req.change.Privileges, req.change.All, err = parsePrivileges(inv.Args); err != nil {
		return req, err
	}
	on, _ := inv.Values[optOn].(string)
	if req.on, err = parseOn(on); err != nil {
		return req, err
	}
	if inv.Given[optForRole] {
		if _, _, ok := defaultOf(req.on.class); !ok {
			return req, usageError("--for-role is for --on DEFAULT …", "Leave --for-role out: an object that exists is granted on whoever created it.")
		}
		if req.on.forRole = inv.Values[optForRole].(string); req.on.forRole == "" {
			return req, usageError("--for-role: empty role name", "Name the role that will create the objects.")
		}
	}
	roleOpt, grantOpt := optTo, optWithGrantOption
	if action == pgmo.ActionRevoke {
		roleOpt, grantOpt = optFrom, optGrantOptionOnly
	}
	req.role, _ = inv.Values[roleOpt].(string)
	switch req.role {
	case "":
		return req, usageError("--"+roleOpt+" is required", "Name the role, or PUBLIC for every role.")
	case "PUBLIC", "public": // no role can be named public
		req.role = ""
	}
	req.change.Grantees = []string{req.role}
	req.change.GrantOption, _ = inv.Values[grantOpt].(bool)
	req.change.Cascade, _ = inv.Values[optCascade].(bool)
	if req.role == "" && req.change.GrantOption {
		return req, usageError("--"+grantOpt+": PUBLIC cannot hold a grant option", "Name a role.")
	}
	req.columns, err = readColumnNames(inv)
	return req, err
}

// aclEntry is one privilege an object's ACL grants, or with column one of
// its columns'. object is set only on a target of several (ALL … IN SCHEMA).
type aclEntry struct {
	object, column string
	pgmo.PrivilegeGrant
}

// grantTarget is the object --on named, as read: what GRANT names it by, its
// owner, and its ACL. columns is nil for an object that has none.
type grantTarget struct {
	on       pgmo.Securable
	class    string // the class field: an object kind, or an --on class
	identity string // the object as SQL names it
	owner    string
	entries  []aclEntry
	index    map[heldKey][]aclEntry // of entries: held's
	columns  []*pgmo.Column

	// objects are the objects of ALL … IN SCHEMA, nil for any other target.
	objects []string
	// defaults is set for default privileges: what apply alters. wide is
	// then, for a schema's, the database-wide ones they add to.
	defaults *pgmo.DefaultPrivilegeScope
	wide     *grantTarget
	// setContext is a parameter's context; notes are warnings of the read.
	setContext pgmo.SettingContext
	notes      []string
}

// grantReader reads a grantTarget: once to resolve --on, and again after the
// change.
type grantReader func(context.Context) (*grantTarget, error)

func newGrantTarget(on pgmo.Securable, class, identity, owner string, acl []pgmo.PrivilegeGrant, cols []*pgmo.Column) *grantTarget {
	t := &grantTarget{on: on, class: class, identity: identity, owner: owner, columns: cols}
	for _, g := range acl {
		t.entries = append(t.entries, aclEntry{PrivilegeGrant: g})
	}
	for _, c := range cols {
		for _, g := range c.Privileges {
			t.entries = append(t.entries, aclEntry{column: c.Name, PrivilegeGrant: g})
		}
	}
	return t
}

// resolveGrantTarget is the read of what on names. An object is looked up
// here, by resolveObjectOf; the others when they are read.
func resolveGrantTarget(ctx context.Context, srv *pgmo.Server, on onSpec) (grantReader, error) {
	dbase := srv.DatabaseRef(srv.CurrentDatabase())
	if kinds, ok := onObjectKinds[on.class]; ok {
		return resolveGrantObject(ctx, dbase, on, kinds)
	}
	switch on.class {
	case onParameter:
		return parameterTarget(srv, on.name), nil
	case onLargeObject:
		return largeObjectTarget(dbase, on.name)
	}
	def, _, isDefault := defaultOf(on.class)
	allIn, isAllIn := onAllIn[on.class]
	name, kind := srv.CurrentDatabase(), on.class
	if isDefault || isAllIn {
		name, kind = "", onSchema
	}
	if on.name != "" {
		parts, err := pgsql.SplitIdentifiers(on.name, '.')
		if err != nil || len(parts) != 1 {
			return nil, usageError(fmt.Sprintf("--on %s::%s: a %s's name is one identifier", classOf(on.class), on.name, kind),
				`Double-quote a name holding a dot, a space or capitals: `+classOf(on.class)+`::"A.b".`)
		}
		name = parts[0]
	}
	where := ""
	switch on.class {
	case onDatabase, onTablespace:
	default:
		where = " in database " + pgsql.QuoteIdent(dbase.Name)
	}
	creator := on.forRole
	if isDefault {
		if creator != "" {
			if _, err := namedRole(ctx, srv, creator); err != nil {
				return nil, err
			}
		} else {
			caps, err := srv.Capabilities(ctx)
			if err != nil {
				return nil, readError(err)
			}
			creator = caps.Role
		}
	}
	return func(ctx context.Context) (*grantTarget, error) {
		var t *grantTarget
		var err error
		switch {
		case isAllIn:
			t, err = allInTarget(ctx, dbase, on.class, allIn, name)
		case isDefault:
			t, err = defaultTarget(ctx, dbase, srv.Version(), def, name, creator, on.forRole != "")
		default:
			t, err = readNamedTarget(ctx, srv, dbase, on.class, name)
		}
		if errors.Is(err, pgmo.ErrNotFound) {
			return nil, output.NewError(output.CodeNotFound, fmt.Sprintf("no %s %s%s", kind, pgsql.QuoteIdent(name), where),
				"Check the name: unquoted, it folds to lower case. A schema, language, wrapper or foreign server is looked up in "+
					"the connection's database (-d).")
		}
		return t, err
	}, nil
}

// readNamedTarget reads the object name of an --on class that has no schema.
func readNamedTarget(ctx context.Context, srv *pgmo.Server, dbase *pgmo.Database, class, name string) (*grantTarget, error) {
	id := pgsql.QuoteIdent(name)
	switch class {
	case onDatabase:
		o, err := srv.DatabaseByName(ctx, name)
		if err != nil {
			return nil, err
		}
		return newGrantTarget(o.Securable(), class, id, o.Owner, o.Privileges, nil), nil
	case onTablespace:
		o, err := srv.TablespaceByName(ctx, name)
		if err != nil {
			return nil, err
		}
		return newGrantTarget(o.Securable(), class, id, o.Owner, o.Privileges, nil), nil
	case onSchema:
		o, err := dbase.SchemaByName(ctx, name)
		if err != nil {
			return nil, err
		}
		return newGrantTarget(o.Securable(), class, id, o.Owner, o.Privileges, nil), nil
	case onLanguage:
		o, err := dbase.LanguageByName(ctx, name)
		if err != nil {
			return nil, err
		}
		return newGrantTarget(o.Securable(), class, id, o.Owner, o.Privileges, nil), nil
	case onWrapper:
		o, err := dbase.ForeignDataWrapperByName(ctx, name)
		if err != nil {
			return nil, err
		}
		return newGrantTarget(o.Securable(), class, id, o.Owner, o.Privileges, nil), nil
	}
	o, err := dbase.ForeignServerByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return newGrantTarget(o.Securable(), class, id, o.Owner, o.Privileges, nil), nil
}

func resolveGrantObject(ctx context.Context, dbase *pgmo.Database, on onSpec, kinds []string) (grantReader, error) {
	n, err := parseObjectName(on.name, dbase.Name)
	if err != nil {
		return nil, err
	}
	if n.Table != "" {
		return nil, usageError(fmt.Sprintf("--on %s: a trigger has no privileges", on.name), "Grant on its table, or on the function it calls.")
	}
	what := ""
	if on.class != onObject {
		what = on.class
	}
	o, err := resolveObjectOf(ctx, dbase, n, kinds, what)
	if err != nil {
		if e, ok := errors.AsType[*output.Error](err); ok && e.Hint == ambiguousKindHint {
			e.Hint = "Name the schema (schema.name), or the kind: TABLE::, SEQUENCE::, FUNCTION::, PROCEDURE::, TYPE::."
		}
		return nil, err
	}
	return func(ctx context.Context) (*grantTarget, error) { return readObjectTarget(ctx, dbase, o) }, nil
}

// readObjectTarget reads the object o found.
func readObjectTarget(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult) (*grantTarget, error) {
	kind := kindOf(o.Type)
	target := func(on pgmo.Securable, owner string, acl []pgmo.PrivilegeGrant, cols []*pgmo.Column) *grantTarget {
		return newGrantTarget(on, kind, o.Identity, owner, acl, cols)
	}
	switch kind {
	case kindTable:
		t, err := dbase.TableByName(ctx, o.Schema, o.Name)
		if err != nil {
			return nil, err
		}
		cols, err := t.Columns(ctx)
		if err != nil {
			return nil, err
		}
		return target(t.Securable(), t.Owner, t.Privileges, cols), nil
	case kindView:
		v, err := dbase.ViewByName(ctx, o.Schema, o.Name)
		if err != nil {
			return nil, err
		}
		cols, err := v.Columns(ctx)
		if err != nil {
			return nil, err
		}
		return target(v.Securable(), v.Owner, v.Privileges, cols), nil
	case kindMaterializedView:
		m, err := dbase.MaterializedViewByName(ctx, o.Schema, o.Name)
		if err != nil {
			return nil, err
		}
		cols, err := m.Columns(ctx)
		if err != nil {
			return nil, err
		}
		return target(m.Securable(), m.Owner, m.Privileges, cols), nil
	case kindForeignTable:
		f, err := dbase.ForeignTableByName(ctx, o.Schema, o.Name)
		if err != nil {
			return nil, err
		}
		cols, err := f.Columns(ctx)
		if err != nil {
			return nil, err
		}
		return target(f.Securable(), f.Owner, f.Privileges, cols), nil
	case kindSequence:
		s, err := dbase.SequenceByName(ctx, o.Schema, o.Name)
		if err != nil {
			return nil, err
		}
		return target(s.Securable(), s.Owner, s.Privileges, nil), nil
	case kindFunction:
		f, err := findRoutine(ctx, o, dbase.Functions, func(f *pgmo.Function) pgmo.OID { return f.OID })
		if err != nil {
			return nil, err
		}
		return target(f.Securable(), f.Owner, f.Privileges, nil), nil
	case kindProcedure:
		p, err := findRoutine(ctx, o, dbase.Procedures, func(p *pgmo.Procedure) pgmo.OID { return p.OID })
		if err != nil {
			return nil, err
		}
		return target(p.Securable(), p.Owner, p.Privileges, nil), nil
	case kindAggregate:
		a, err := findRoutine(ctx, o, dbase.Aggregates, func(a *pgmo.Aggregate) pgmo.OID { return a.OID })
		if err != nil {
			return nil, err
		}
		return target(a.Securable(), a.Owner, a.Privileges, nil), nil
	case kindType:
		t, err := dbase.TypeByName(ctx, o.Schema, o.Name)
		if err != nil {
			return nil, err
		}
		return target(t.Securable(), t.Owner, t.Privileges, nil), nil
	}
	m, err := dbase.DomainByName(ctx, o.Schema, o.Name)
	if err != nil {
		return nil, err
	}
	return target(m.Securable(), m.Owner, m.Privileges, nil), nil
}

func (d Deps) securityPrivilegeChange(action pgmo.PrivilegeAction) spec.Handler {
	return func(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
		req, err := newPrivilegeRequest(inv, action)
		if err != nil {
			return nil, err
		}
		res := &output.Result{}
		sc, err := d.connectGated(ctx, inv, res)
		if err != nil {
			return res, err
		}
		defer sc.Close()

		read, err := resolveGrantTarget(ctx, sc.Server, req.on)
		if err != nil {
			return res, err
		}
		t, err := read(ctx)
		if err != nil {
			return res, readError(err)
		}
		if err := req.narrow(t); err != nil {
			return res, err
		}
		principal, typ := "PUBLIC", "public"
		if req.role != "" {
			r, err := namedRole(ctx, sc.Server, req.role)
			if err != nil {
				return res, err
			}
			principal, typ = r.Name, roleType(r)
			if r.Superuser {
				res.Warnings = append(res.Warnings, superuserWarning(r))
			}
		}
		res.Fields = req.fields(t, principal, typ)
		res.Warnings = append(res.Warnings, req.targetWarnings(t)...)
		wanted := req.wanted(t, sc.Server.Version())
		if req.pending(t, wanted) == nil {
			res.Warnings = append(res.Warnings, req.noChange(t))
		}
		err = applyWrite(ctx, inv, res, func(ctx context.Context) error { return t.apply(ctx, sc.Server, req.change) })
		if err != nil {
			return res, privilegeError(t, err)
		}
		if !dryRun(inv) {
			if t, err = read(ctx); err != nil {
				res.Warnings = append(res.Warnings, "The change was made, but the object's privileges were not read back: "+readError(err).Message)
				return res, nil
			}
			if left := req.pending(t, wanted); left != nil {
				res.Warnings = append(res.Warnings, req.unlanded(t, left))
			}
		}
		if action == pgmo.ActionRevoke && !req.change.GrantOption {
			res.Warnings = append(res.Warnings, req.stillHeld(t, wanted)...)
			res.Warnings = append(res.Warnings, req.wideDefaults(t, wanted)...)
		}
		res.Sets = []output.Set{entriesSet(t, req.role)}
		return res, nil
	}
}

// narrow checks req's privileges and columns against the object t is, and
// sets t.on's columns.
func (req privilegeRequest) narrow(t *grantTarget) error {
	valid, what := t.on.Kind.Privileges(), t.identity
	if req.columns != nil {
		if t.columns == nil {
			return usageError(fmt.Sprintf("--columns: %s %s has no column privileges", t.class, t.identity),
				"Drop --columns: only a table's or a view's columns take privileges.")
		}
		cols, err := matchColumns(req.columns, t.columns, t.identity)
		if err != nil {
			return err
		}
		for _, c := range cols {
			t.on.Columns = append(t.on.Columns, c.Name)
		}
		valid, what = columnPrivileges, "a column of "+t.identity
	}
	for _, p := range req.change.Privileges {
		if !slices.Contains(valid, p) {
			return usageError(fmt.Sprintf("%s is not a privilege of %s (%s)", p, what, t.class), "It takes "+joinPrivileges(valid)+", or ALL.")
		}
	}
	return nil
}

// fields is the record, before dryRun.
func (req privilegeRequest) fields(t *grantTarget, principal, typ string) []output.Field {
	permission := joinPrivileges(req.change.Privileges)
	if req.change.All {
		permission = "ALL PRIVILEGES"
	}
	cols := slicex.Map(t.on.Columns, pgsql.QuoteIdent)
	var modifiers []string
	switch {
	case req.change.GrantOption && req.change.Action == pgmo.ActionGrant:
		modifiers = append(modifiers, "WITH GRANT OPTION")
	case req.change.GrantOption:
		modifiers = append(modifiers, "GRANT OPTION FOR")
	}
	if req.change.Cascade {
		modifiers = append(modifiers, "CASCADE")
	}
	objectCount := output.Field{Key: "objectCount", Null: true}
	if t.objects != nil {
		objectCount = output.Field{Key: "objectCount", Value: strconv.Itoa(len(t.objects))}
	}
	return []output.Field{
		{Key: "verb", Value: string(req.change.Action)},
		{Key: "permission", Value: permission},
		{Key: "class", Value: t.class},
		{Key: "object", Value: t.identity},
		objectCount,
		textField("owner", t.owner),
		textField("columns", strings.Join(cols, ", ")),
		{Key: "principal", Value: principal},
		{Key: "principalType", Value: typ},
		textField("modifier", strings.Join(modifiers, ", ")),
	}
}

// aclKey is one privilege the change is about, on a column or ("") the
// object; object names it on a target of several.
type aclKey struct {
	object, column string
	privilege      pgmo.Privilege
}

// wanted is every privilege the change grants or revokes on t, as t stands
// before it: ALL is what the server's release has, and a REVOKE on a whole
// table takes back its columns' entries too.
func (req privilegeRequest) wanted(t *grantTarget, v pgmo.ServerVersion) []aclKey {
	privs := req.change.Privileges
	columns := t.on.Columns
	if req.change.All {
		privs = t.on.Kind.Privileges()
		if columns != nil {
			privs = columnPrivileges
		}
		privs = releasePrivileges(privs, v)
	}
	if t.objects != nil {
		out := make([]aclKey, 0, len(privs)*len(t.objects))
		for _, p := range privs {
			for _, o := range t.objects {
				out = append(out, aclKey{object: o, privilege: p})
			}
		}
		return out
	}
	if columns == nil {
		columns = []string{""}
	}
	var out []aclKey
	for _, p := range privs {
		for _, c := range columns {
			out = append(out, aclKey{column: c, privilege: p})
		}
		if req.change.Action == pgmo.ActionRevoke && t.on.Columns == nil {
			for _, e := range t.entries {
				if k := (aclKey{column: e.column, privilege: p}); e.column != "" && e.Grantee == req.role && e.Privilege == p && !slices.Contains(out, k) {
					out = append(out, k)
				}
			}
		}
	}
	return out
}

// heldKey is an entry's grantee and what it holds.
type heldKey struct {
	role string
	aclKey
}

// held is role's entries for k on t, indexed on the first call: a schema's
// objects may hold tens of thousands. The slice is t's own.
func (t *grantTarget) held(role string, k aclKey) []aclEntry {
	if t.index == nil {
		t.index = make(map[heldKey][]aclEntry, len(t.entries))
		for _, e := range t.entries {
			hk := heldKey{e.Grantee, aclKey{e.object, e.column, e.Privilege}}
			t.index[hk] = append(t.index[hk], e)
		}
	}
	return t.index[heldKey{role, k}]
}

// pending is the wanted privileges t does not show as the change leaves
// them; nil when it shows them all.
func (req privilegeRequest) pending(t *grantTarget, wanted []aclKey) []aclKey {
	var out []aclKey
	for _, k := range wanted {
		es := t.held(req.role, k)
		if req.change.GrantOption {
			// The owner's grant options are implicit: its entries never
			// show one.
			es = slices.DeleteFunc(slices.Clone(es), func(e aclEntry) bool {
				return !e.Grantable && (req.change.Action == pgmo.ActionRevoke || req.role != t.owner)
			})
		}
		if (len(es) > 0) != (req.change.Action == pgmo.ActionGrant) {
			out = append(out, k)
		}
	}
	return out
}

// principal is req's role as a message names it.
func (req privilegeRequest) principal() string {
	if req.role == "" {
		return "PUBLIC"
	}
	return pgsql.QuoteIdent(req.role)
}

func (req privilegeRequest) option() string {
	if req.change.GrantOption {
		return " with grant option"
	}
	return ""
}

func (req privilegeRequest) noChange(t *grantTarget) string {
	if t.objects != nil && len(t.objects) == 0 {
		return fmt.Sprintf("Schema %s holds none: the statement changes nothing. For those created later, use DEFAULT instead of ALL.", t.identity)
	}
	if req.change.Action == pgmo.ActionGrant {
		return fmt.Sprintf("%s already holds all of it%s: the statement changes nothing, unless its grantor is another role.",
			req.principal(), req.option())
	}
	unless := ""
	if t.objects != nil && t.on.Kind == pgmo.SecurableTable {
		unless = ", but for grants on columns, which are not read here"
	}
	return fmt.Sprintf("%s is granted none of it%s: the statement changes nothing%s.", req.principal(), req.option(), unless)
}

// unlanded is the warning for left, what the object read back does not show.
func (req privilegeRequest) unlanded(t *grantTarget, left []aclKey) string {
	if req.change.Action == pgmo.ActionGrant {
		return fmt.Sprintf("Read back, %s does not hold %s%s: the server grants, with only a warning of its own, just what "+
			"the connected role may grant.", req.principal(), keysText(left), req.option())
	}
	var grantors []string
	for _, k := range left {
		for _, e := range t.held(req.role, k) {
			if g := pgsql.QuoteIdent(e.Grantor); !slices.Contains(grantors, g) {
				grantors = append(grantors, g)
			}
		}
	}
	return fmt.Sprintf("Read back, %s still holds %s%s, granted by %s: a REVOKE takes back one grantor's grant. Connect as "+
		"that role, or revoke its own grant option with --cascade.", req.principal(), keysText(left), req.option(), strings.Join(grantors, ", "))
}

// stillHeld is the warnings for what the role holds of wanted after a
// REVOKE by another way than its own entry: PUBLIC's, or for a column the
// whole table's.
func (req privilegeRequest) stillHeld(t *grantTarget, wanted []aclKey) []string {
	var public, table []aclKey
	for _, k := range wanted {
		whole := aclKey{object: k.object, privilege: k.privilege}
		if req.role != "" && (len(t.held("", k)) > 0 || len(t.held("", whole)) > 0) {
			public = append(public, k)
		}
		if k.column != "" && len(t.held(req.role, whole)) > 0 {
			table = append(table, k)
		}
	}
	var out []string
	if public != nil {
		out = append(out, fmt.Sprintf("PUBLIC holds %s, so every role does, %s included: --from PUBLIC revokes that.",
			keysText(public), req.principal()))
	}
	if table != nil {
		out = append(out, fmt.Sprintf("%s holds it on the whole of %s, columns included, whatever is revoked on them: %s.",
			req.principal(), t.identity, keysText(table)))
	}
	return out
}

// maxKeysShown is how many privileges a warning names: a schema's objects may
// be thousands.
const maxKeysShown = 10

// keysText is keys as "SELECT, UPDATE (a)", or "SELECT on app.t".
func keysText(keys []aclKey) string {
	more := ""
	if n := len(keys) - maxKeysShown; n > 0 {
		keys, more = keys[:maxKeysShown], fmt.Sprintf(" and %d more", n)
	}
	s := make([]string, len(keys))
	for i, k := range keys {
		s[i] = string(k.privilege)
		if k.column != "" {
			s[i] += " (" + pgsql.QuoteIdent(k.column) + ")"
		}
		if k.object != "" {
			s[i] += " on " + k.object
		}
	}
	return strings.Join(s, ", ") + more
}

// entriesSet is role's entries on t as the permissions set: security
// permissions' columns, the object NULL when the record names it.
func entriesSet(t *grantTarget, role string) output.Set {
	set := output.Set{Name: "permissions", Columns: []output.Column{
		{Name: "object", Type: "text", Nullable: true}, {Name: "column", Type: "text", Nullable: true}, {Name: "privilege", Type: "text"},
		{Name: "grantor", Type: "text", Nullable: true}, {Name: "grantable", Type: "bool"},
	}}
	for _, e := range t.entries {
		if e.Grantee == role {
			set.Rows = append(set.Rows, []*string{nonEmpty(e.object), nonEmpty(e.column), ptr(string(e.Privilege)), nonEmpty(e.Grantor), boolCell(e.Grantable)})
		}
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// privilegeError is applyWrite's error for a GRANT or REVOKE on an object,
// with the hint its refusals deserve.
func privilegeError(t *grantTarget, err error) error {
	e, ok := errors.AsType[*output.Error](err)
	switch {
	case !ok:
	case e.Code == output.CodePermissionDenied && t.defaults != nil:
		e.Hint = "A role's default privileges are changed by that role, by a member of it that inherits its privileges, or by a superuser."
	case e.Code == output.CodePermissionDenied && t.on.Kind == pgmo.SecurableParameter:
		e.Hint = "It needs a superuser, or a role holding the privilege on the parameter WITH GRANT OPTION."
	case e.Code == output.CodePermissionDenied:
		e.Hint = "It needs the object's owner, a member of the owner, or a role holding the privilege WITH GRANT OPTION. " +
			"Use a role that has it, or have it granted."
	case e.SQL != nil && e.SQL.SQLState == dependentPrivileges:
		e.Hint = "The role granted it on through its grant option: add --cascade to revoke those grants too."
	}
	return err
}
