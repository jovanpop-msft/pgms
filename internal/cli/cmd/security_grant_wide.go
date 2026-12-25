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
	"github.com/radix29/pgms/internal/sqltext"
)

// The --on targets of security grant / revoke that are not one object with a
// name in a database: a configuration parameter, a large object, every object
// of a kind in a schema, and the default privileges of objects not created
// yet. gossms has none of them: SQL Server's counterpart of the last two is a
// grant on the schema itself.

const (
	onParameter   = "parameter"
	onLargeObject = "large object"
)

// onAllIn are the ALL … IN SCHEMA classes: each named by its schema.
var onAllIn = map[string]pgmo.SecurableKind{
	"all tables in schema":     pgmo.SecurableTable,
	"all sequences in schema":  pgmo.SecurableSequence,
	"all functions in schema":  pgmo.SecurableFunction,
	"all procedures in schema": pgmo.SecurableProcedure,
	"all routines in schema":   pgmo.SecurableRoutine,
}

// defaultClass is a DEFAULT class: the object type ALTER DEFAULT PRIVILEGES
// is on, and the kind such an object is granted on as.
type defaultClass struct {
	typ      pgmo.DefaultPrivilegeObjectType
	kind     pgmo.SecurableKind
	inSchema bool // has an IN SCHEMA form
}

var onDefaults = map[string]defaultClass{
	"default tables":        {pgmo.DefaultPrivilegeTables, pgmo.SecurableTable, true},
	"default sequences":     {pgmo.DefaultPrivilegeSequences, pgmo.SecurableSequence, true},
	"default functions":     {pgmo.DefaultPrivilegeFunctions, pgmo.SecurableFunction, true},
	"default routines":      {pgmo.DefaultPrivilegeFunctions, pgmo.SecurableFunction, true},
	"default types":         {pgmo.DefaultPrivilegeTypes, pgmo.SecurableType, true},
	"default schemas":       {pgmo.DefaultPrivilegeSchemas, pgmo.SecurableSchema, false},
	"default large objects": {pgmo.DefaultPrivilegeLargeObjects, pgmo.SecurableLargeObject, false},
}

const inSchemaSuffix = " in schema"

// defaultOf is the DEFAULT class named class, with or without its IN SCHEMA.
func defaultOf(class string) (c defaultClass, inSchema, ok bool) {
	base, inSchema := strings.CutSuffix(class, inSchemaSuffix)
	c, ok = onDefaults[base]
	return c, inSchema, ok && (c.inSchema || !inSchema)
}

// parameterTarget is the read of the parameter name. The server takes its
// ASCII case as any, and a dotted name no loaded library defines.
func parameterTarget(srv *pgmo.Server, name string) grantReader {
	return func(ctx context.Context) (*grantTarget, error) {
		setting, err := srv.SettingByName(ctx, name)
		if err != nil && !errors.Is(err, pgmo.ErrNotFound) {
			return nil, err
		}
		acl, aerr := srv.ParameterPrivileges(ctx, name)
		if aerr != nil {
			return nil, aerr
		}
		t := newGrantTarget(pgmo.Securable{Kind: pgmo.SecurableParameter, Name: name}, onParameter, name, "", acl, nil)
		switch {
		case err == nil:
			t.identity, t.on.Name, t.setContext = setting.Name, setting.Name, setting.Context
		case acl != nil:
		case !strings.Contains(name, "."):
			return nil, output.NewError(output.CodeNotFound, fmt.Sprintf("no parameter %s on the server", pgsql.QuoteIdent(name)),
				"Run `pgms server config list` for the parameters. One only a superuser may see is not found without pg_read_all_settings.")
		default:
			t.notes = append(t.notes, fmt.Sprintf("No loaded library defines %s: the server records the privilege for one that will.", name))
		}
		return t, nil
	}
}

// largeObjectTarget is the read of the large object name, its OID in decimal.
func largeObjectTarget(dbase *pgmo.Database, name string) (grantReader, error) {
	oid, err := strconv.ParseUint(name, 10, 32)
	if err != nil || oid == 0 {
		return nil, usageError(fmt.Sprintf("--on LARGE OBJECT::%s: a large object is named by its OID", name), "Such as LARGE OBJECT::16405.")
	}
	return func(ctx context.Context) (*grantTarget, error) {
		o, err := dbase.LargeObjectByOID(ctx, pgmo.OID(oid))
		if errors.Is(err, pgmo.ErrNotFound) {
			return nil, output.NewError(output.CodeNotFound, fmt.Sprintf("no large object %d in database %s", oid, pgsql.QuoteIdent(dbase.Name)),
				"Large objects are looked up in the connection's database (-d).")
		}
		if err != nil {
			return nil, err
		}
		on := o.Securable()
		return newGrantTarget(on, onLargeObject, on.Name, o.Owner, o.Privileges, nil), nil
	}, nil
}

// allInTarget is the read of every object of kind in the schema name, each
// entry with its object. A table's column entries are not read.
func allInTarget(ctx context.Context, dbase *pgmo.Database, class string, kind pgmo.SecurableKind, name string) (*grantTarget, error) {
	if _, err := dbase.SchemaByName(ctx, name); err != nil {
		return nil, err
	}
	t := newGrantTarget(pgmo.Securable{Kind: kind, Schema: name, AllInSchema: true}, class, pgsql.QuoteIdent(name), "", nil, nil)
	t.objects = []string{}
	f := pgmo.ObjectFilter{Schema: []pgmo.TextCriterion{{Op: pgmo.TextEquals, Value: pgsql.QuoteIdent(name)}}}
	var err error
	switch kind {
	case pgmo.SecurableTable:
		err = errors.Join(
			addAll(ctx, t, f, dbase.Tables, func(o *pgmo.Table) (string, []pgmo.PrivilegeGrant) { return o.QualifiedName(), o.Privileges }),
			addAll(ctx, t, f, dbase.Views, func(o *pgmo.View) (string, []pgmo.PrivilegeGrant) { return o.QualifiedName(), o.Privileges }),
			addAll(ctx, t, f, dbase.MaterializedViews, func(o *pgmo.MaterializedView) (string, []pgmo.PrivilegeGrant) {
				return o.QualifiedName(), o.Privileges
			}),
			addAll(ctx, t, f, dbase.ForeignTables, func(o *pgmo.ForeignTable) (string, []pgmo.PrivilegeGrant) {
				return o.QualifiedName(), o.Privileges
			}))
	case pgmo.SecurableSequence:
		err = addAll(ctx, t, f, dbase.Sequences, func(o *pgmo.Sequence) (string, []pgmo.PrivilegeGrant) {
			return o.QualifiedName(), o.Privileges
		})
	}
	if kind == pgmo.SecurableFunction || kind == pgmo.SecurableRoutine {
		err = errors.Join(
			addAll(ctx, t, f, dbase.Functions, func(o *pgmo.Function) (string, []pgmo.PrivilegeGrant) { return o.Signature(), o.Privileges }),
			addAll(ctx, t, f, dbase.Aggregates, func(o *pgmo.Aggregate) (string, []pgmo.PrivilegeGrant) { return o.Signature(), o.Privileges }))
	}
	if kind == pgmo.SecurableProcedure || kind == pgmo.SecurableRoutine {
		err = errors.Join(err, addAll(ctx, t, f, dbase.Procedures, func(o *pgmo.Procedure) (string, []pgmo.PrivilegeGrant) {
			return o.Signature(), o.Privileges
		}))
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// addAll adds one listing's objects and their entries to t.
func addAll[T any](ctx context.Context, t *grantTarget, f pgmo.ObjectFilter, list func(context.Context, pgmo.ObjectFilter) ([]T, error),
	of func(T) (string, []pgmo.PrivilegeGrant)) error {
	objects, err := list(ctx, f)
	if err != nil {
		return err
	}
	for _, o := range objects {
		name, acl := of(o)
		t.objects = append(t.objects, name)
		for _, g := range acl {
			t.entries = append(t.entries, aclEntry{object: name, PrivilegeGrant: g})
		}
	}
	return nil
}

// defaultTarget is the read of the default privileges on c's objects that
// role creates: in the schema named, or ("") anywhere in the database.
// roleGiven says --for-role named role, else it is the connected role and the
// statement names none.
func defaultTarget(ctx context.Context, dbase *pgmo.Database, v pgmo.ServerVersion, c defaultClass, schema, role string, roleGiven bool) (*grantTarget, error) {
	scope := pgmo.DefaultPrivilegeScope{ObjectType: c.typ}
	identity := c.typ.String()
	if schema != "" {
		if _, err := dbase.SchemaByName(ctx, schema); err != nil {
			return nil, err
		}
		scope.Schemas = []string{schema}
		identity += " IN SCHEMA " + pgsql.QuoteIdent(schema)
	}
	if roleGiven {
		scope.Roles = []string{role}
	}
	entries, err := dbase.DefaultPrivileges(ctx)
	if err != nil {
		return nil, err
	}
	find := func(schema string) ([]pgmo.PrivilegeGrant, bool) {
		i := slices.IndexFunc(entries, func(e pgmo.DefaultPrivileges) bool {
			return e.Role == role && e.Schema == schema && e.ObjectType == c.typ
		})
		if i < 0 {
			return nil, false
		}
		return entries[i].Grants, true
	}
	wide, ok := find("")
	if !ok {
		wide = hardWiredDefault(c.kind, role, v)
	}
	acl := wide
	if schema != "" {
		acl, _ = find(schema)
	}
	t := newGrantTarget(pgmo.Securable{Kind: c.kind}, "default privileges", identity, role, acl, nil)
	t.defaults = &scope
	if schema != "" {
		t.wide = newGrantTarget(t.on, t.class, c.typ.String(), role, wide, nil)
	}
	return t, nil
}

// hardWiredDefault is the server's acldefault for an object of kind owned by
// owner: what the database-wide default privileges are while no entry
// replaces them.
func hardWiredDefault(kind pgmo.SecurableKind, owner string, v pgmo.ServerVersion) []pgmo.PrivilegeGrant {
	out := slicex.Map(kind.PublicDefaults(), func(p pgmo.Privilege) pgmo.PrivilegeGrant {
		return pgmo.PrivilegeGrant{Grantor: owner, Privilege: p}
	})
	for _, p := range releasePrivileges(kind.Privileges(), v) {
		out = append(out, pgmo.PrivilegeGrant{Grantee: owner, Grantor: owner, Privilege: p})
	}
	return out
}

// releasePrivileges is ps less those v's release does not have.
func releasePrivileges(ps []pgmo.Privilege, v pgmo.ServerVersion) []pgmo.Privilege {
	if v >= pgmo.PostgreSQL17 {
		return ps
	}
	return slices.DeleteFunc(slices.Clone(ps), func(p pgmo.Privilege) bool { return p == pgmo.PrivilegeMaintain })
}

// apply runs c on the target.
func (t *grantTarget) apply(ctx context.Context, srv *pgmo.Server, c pgmo.PrivilegeChange) error {
	dbase := srv.DatabaseRef(srv.CurrentDatabase())
	switch {
	case t.defaults != nil:
		return dbase.AlterDefaultPrivileges(ctx, *t.defaults, c)
	case t.on.Kind == pgmo.SecurableDatabase, t.on.Kind == pgmo.SecurableTablespace, t.on.Kind == pgmo.SecurableParameter:
		return srv.ApplyPrivileges(ctx, t.on, c)
	}
	return dbase.ApplyPrivileges(ctx, t.on, c)
}

// targetWarnings is what the target itself says against the change having
// the effect it reads as.
func (req privilegeRequest) targetWarnings(t *grantTarget) []string {
	out := slices.Clone(t.notes)
	switch {
	case t.setContext == "", req.change.Action != pgmo.ActionGrant, !slices.Contains(req.change.Privileges, pgmo.PrivilegeSet),
		t.setContext == pgmo.ContextSuperuser, t.setContext == pgmo.ContextSuperuserBackend:
	default:
		out = append(out, fmt.Sprintf("SET matters on a parameter only a superuser may otherwise set; %s's context is %s.",
			t.identity, t.setContext))
	}
	return out
}

// wideDefaults is the warning for a REVOKE in a schema of what the
// database-wide default privileges give all the same: a schema's entry only
// adds to them.
func (req privilegeRequest) wideDefaults(t *grantTarget, wanted []aclKey) []string {
	if t.wide == nil {
		return nil
	}
	var out []string
	for _, role := range slices.Compact([]string{req.role, ""}) {
		held := slices.DeleteFunc(slices.Clone(wanted), func(k aclKey) bool { return len(t.wide.held(role, k)) == 0 })
		if len(held) == 0 {
			continue
		}
		who := "PUBLIC"
		if role != "" {
			who = pgsql.QuoteIdent(role)
		}
		out = append(out, fmt.Sprintf("New objects still give %s %s, by the database-wide default, which a schema's only adds to: "+
			"revoke it with --on 'DEFAULT %s'.", who, keysText(held), t.wide.identity))
	}
	return out
}

// classOf is an --on class as its messages write it.
func classOf(class string) string { return sqltext.UpperASCII(class) }
