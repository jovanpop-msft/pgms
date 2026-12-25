package cmd

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
)

// The db commands' options.
const optIncludeTemplates = "include-templates"

// DBCommands is the db group: its node and its commands. Its summary names
// only what exists.
//
// Ported from gossms's db.go, db_space.go and db_table_sizes.go. gossms's
// --state and --include-system have no PostgreSQL meaning (a database has
// no state; template databases are what it leaves out instead), db files
// (PostgreSQL has a directory per tablespace, not files a database lists)
// and db log-usage (the WAL is the cluster's) are not ported, nor the
// scoped configurations (db set --parameter is what PostgreSQL has of them).
func DBCommands(d Deps) []*spec.Command {
	return append([]*spec.Command{
		{
			Path:    []string{"db"},
			Summary: "List, create, change and drop databases; a database's properties, space and largest tables",
			Class:   spec.ClassRead,
		},
		{
			Path:    []string{"db", "list"},
			Summary: "List databases: owner, encoding, locale, tablespace, connection settings, size",
			Description: "One row per database, by name (pg_database, which every role may read). Template " +
				"databases (template0, template1 and any marked IS_TEMPLATE) are left out unless " +
				"--include-templates. can_connect is whether the connected role may connect (CONNECT, " +
				"ALLOW_CONNECTIONS and not invalid); invalid marks a database an interrupted DROP DATABASE left, " +
				"which can only be dropped. size_mb is pg_database_size, read for each database on every call: it " +
				"needs CONNECT on the database or " + readAllStats + ", and is NULL, with one warning naming the " +
				"databases, where the role has neither.",
			Options: append(ConnectOptions(),
				spec.Option{Name: optIncludeTemplates, Type: spec.TypeBool, Help: "Also list the template databases"},
			),
			Class: spec.ClassRead,
			Run:   d.dbList,
			Examples: []string{
				"pgms db list -p dev",
				"pgms db list -p dev --include-templates -o json",
			},
		},
		{
			Path:    []string{"db", "info"},
			Summary: "Show one database's properties, its space by kind, its parameter settings and its privileges",
			Description: "A record of the Database Properties dialog's facts: pg_database's fields, whether the " +
				"role may connect, the size (pg_database_size) and, read inside the database, the space its " +
				"tables, indexes and TOAST tables hold (the rest is other: sequences and files no relation owns). " +
				"Two sets follow: settings, the parameter defaults ALTER DATABASE … SET stored for every role, and " +
				"privileges, the database's ACL, one row per grantee and privilege (grantee PUBLIC for every role; " +
				"a database whose ACL was never set reads as PostgreSQL's default, and aclDefault is true). The name " +
				"is matched exactly, as --database is. What cannot be read — the size without CONNECT or " +
				readAllStats + ", the space of a database the role cannot connect to — is NULL and named under " +
				"warnings; the rest of the record stands (exit 0).",
			Args:    []spec.Arg{{Name: "name", Help: "Database name, exactly as stored", Required: true}},
			Options: ConnectOptions(),
			Class:   spec.ClassRead,
			Run:     d.dbInfo,
			Examples: []string{
				"pgms db info -p dev appdb",
				"pgms db info -p dev postgres -o json",
			},
		},
		dbSpaceCommand(d),
		dbTableSizesCommand(d),
		dbSetCommand(d),
	}, dbCreateCommands(d)...)
}

// readAllStats is the predefined role that lets a role read the size of a
// database it may not connect to (pg_monitor holds it).
const readAllStats = "pg_read_all_stats"

// bytesMB is n bytes as MB with two decimals, as every size column shows it.
func bytesMB(n int64) string { return strconv.FormatFloat(float64(n)/(1024*1024), 'f', 2, 64) }

// nonEmpty is s as a cell, NULL when empty.
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// databasePrivileges is what the role may do with each database, nil with a
// warning in res when the read fails: the reads inside a database then
// answer for themselves.
func databasePrivileges(ctx context.Context, srv *pgmo.Server, res *output.Result) map[string]pgmo.DatabasePrivileges {
	privs, err := srv.DatabasePrivileges(ctx)
	if err != nil {
		res.Warnings = append(res.Warnings, "The role's database privileges were not read: "+err.Error())
		return nil
	}
	return privs
}

// canConnect is the role's being able to connect to name as a cell: NULL
// when privs is unread or does not know the database.
func canConnect(privs map[string]pgmo.DatabasePrivileges, name string) *string {
	p, ok := privs[name]
	if !ok {
		return nil
	}
	return boolCell(p.Connect && p.AllowConnections && !p.Invalid)
}

// sizeDeniedWarning is the warning for the databases whose size the role
// may not read, "" for none.
func sizeDeniedWarning(names []string) string {
	if len(names) == 0 {
		return ""
	}
	quoted := slicex.Map(names, pgsql.QuoteIdent)
	return fmt.Sprintf("Size not read for %s: pg_database_size needs CONNECT on the database or %s.",
		strings.Join(quoted, ", "), readAllStats)
}

func (d Deps) dbList(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	res := &output.Result{}
	sc, err := d.connectServer(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	srv := sc.Server

	dbs, err := srv.Databases(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return res, readError(err)
	}
	privs := databasePrivileges(ctx, srv, res)

	set := output.Set{Columns: []output.Column{
		{Name: "name", Type: "text"}, {Name: "oid", Type: "oid"}, {Name: "owner", Type: "text"},
		{Name: "encoding", Type: "text"}, {Name: "locale_provider", Type: "text"},
		{Name: "collate", Type: "text"}, {Name: "ctype", Type: "text"}, {Name: "locale", Type: "text", Nullable: true},
		{Name: "tablespace", Type: "text"}, {Name: "connection_limit", Type: "int4"},
		{Name: "allow_connections", Type: "bool"}, {Name: "is_template", Type: "bool"}, {Name: "invalid", Type: "bool"},
		{Name: "can_connect", Type: "bool", Nullable: true}, {Name: "size_mb", Type: "numeric", Nullable: true},
		{Name: "comment", Type: "text", Nullable: true},
	}}
	includeTemplates := inv.Values[optIncludeTemplates].(bool)
	var denied []string
	for _, db := range dbs {
		if db.IsTemplate && !includeTemplates {
			continue
		}
		var size *string
		switch n, err := db.Size(ctx); {
		case err == nil:
			size = ptr(bytesMB(n))
		case ctx.Err() != nil:
			return res, readError(err)
		case pgmo.IsPermissionDenied(err):
			denied = append(denied, db.Name)
		default:
			// Dropped since the listing, or the database's directory
			// unreadable: the row stands, the size is named.
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s: size not read: %v.", pgsql.QuoteIdent(db.Name), err))
		}
		set.Rows = append(set.Rows, []*string{
			ptr(db.Name), ptr(strconv.FormatUint(uint64(db.OID), 10)), ptr(db.Owner), ptr(db.Encoding),
			ptr(db.LocaleProvider.String()), ptr(db.Collate), ptr(db.CType), nonEmpty(db.Locale),
			ptr(db.Tablespace), ptr(strconv.Itoa(db.ConnectionLimit)), boolCell(db.AllowConnections),
			boolCell(db.IsTemplate), boolCell(db.IsInvalid()), canConnect(privs, db.Name), size, nonEmpty(db.Comment),
		})
	}
	if w := sizeDeniedWarning(denied); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	set.TotalRowCount = len(set.Rows)
	res.Sets = []output.Set{set}
	return res, nil
}

func (d Deps) dbInfo(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	res := &output.Result{}
	sc, err := d.connectServer(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	srv := sc.Server

	t, err := storageDatabase(ctx, srv, inv.Args[0], res)
	if err != nil {
		return res, err
	}
	db := t.DB

	f := []output.Field{
		{Key: "name", Value: db.Name},
		{Key: "oid", Value: strconv.FormatUint(uint64(db.OID), 10)},
		{Key: "owner", Value: db.Owner},
		{Key: "encoding", Value: db.Encoding},
		{Key: "localeProvider", Value: db.LocaleProvider.String()},
		{Key: "collate", Value: db.Collate},
		{Key: "ctype", Value: db.CType},
		{Key: "locale", Value: db.Locale, Null: db.Locale == ""},
		{Key: "icuRules", Value: db.ICURules, Null: db.ICURules == ""},
		{Key: "collationVersion", Value: db.CollationVersion, Null: db.CollationVersion == ""},
		{Key: "tablespace", Value: db.Tablespace},
		{Key: "isTemplate", Value: boolText(db.IsTemplate)},
		{Key: "allowConnections", Value: boolText(db.AllowConnections)},
		{Key: "connectionLimit", Value: strconv.Itoa(db.ConnectionLimit)},
		{Key: "invalid", Value: boolText(db.IsInvalid())},
	}
	connect := output.Field{Key: "canConnect", Null: true}
	if t.Known {
		connect = output.Field{Key: "canConnect", Value: boolText(t.Unreadable == "")}
	}
	f = append(f, connect)

	// The size is read from the server's own database; the role needs
	// CONNECT on the named one or pg_read_all_stats.
	size := output.Field{Key: "sizeMb", Null: true}
	switch n, err := db.Size(ctx); {
	case err == nil:
		size = output.Field{Key: "sizeMb", Value: bytesMB(n)}
	case ctx.Err() != nil:
		return res, readError(err)
	case pgmo.IsPermissionDenied(err):
		res.Warnings = append(res.Warnings, sizeDeniedWarning([]string{db.Name}))
	default:
		res.Warnings = append(res.Warnings, "Size not read: "+err.Error())
	}
	f = append(f, size)

	// The space by kind is read inside the database, which needs a
	// connection to it.
	space := []output.Field{{Key: "tablesMb", Null: true}, {Key: "indexesMb", Null: true},
		{Key: "toastMb", Null: true}, {Key: "otherMb", Null: true}}
	if t.Unreadable != "" {
		res.Warnings = append(res.Warnings, t.unreadableWarning("space by kind"))
	} else if sp, err := db.SpaceByKind(ctx); err != nil {
		if ctx.Err() != nil {
			return res, readError(err)
		}
		res.Warnings = append(res.Warnings, "Space by kind not read: "+err.Error())
	} else {
		for i, n := range []int64{sp.Tables, sp.Indexes, sp.TOAST, sp.Other()} {
			space[i] = output.Field{Key: space[i].Key, Value: bytesMB(n)}
		}
	}
	f = append(f, space...)
	f = append(f, output.Field{Key: "aclDefault", Value: boolText(db.PrivilegesDefault)},
		output.Field{Key: "comment", Value: db.Comment, Null: db.Comment == ""})
	res.Fields = f

	settings := output.Set{Name: "settings", Columns: []output.Column{
		{Name: "name", Type: "text"}, {Name: "value", Type: "text"},
	}}
	for _, s := range db.Settings {
		settings.Rows = append(settings.Rows, []*string{ptr(s.Name), ptr(s.Value)})
	}
	settings.TotalRowCount = len(settings.Rows)

	privileges := output.Set{Name: "privileges", Columns: []output.Column{
		{Name: "grantee", Type: "text"}, {Name: "privilege", Type: "text"}, {Name: "grantable", Type: "bool"},
		{Name: "grantor", Type: "text"},
	}}
	for _, g := range db.Privileges {
		grantee := g.Grantee
		if g.IsPublic() {
			grantee = "PUBLIC"
		}
		privileges.Rows = append(privileges.Rows, []*string{ptr(grantee), ptr(string(g.Privilege)),
			boolCell(g.Grantable), ptr(g.Grantor)})
	}
	privileges.TotalRowCount = len(privileges.Rows)
	res.Sets = []output.Set{settings, privileges}
	return res, nil
}
