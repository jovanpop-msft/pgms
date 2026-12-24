package tui

import (
	"context"
	"math"
	"strconv"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/propsheet"
)

// database_props.go is Database Properties (P8.5b), after gossms ffa8e8b6afc7
// (database_props.go, database_props_options.go, database_props_permissions.go)
// adapted to PostgreSQL: General (the owner; encoding, locale and default
// tablespace, fixed at CREATE DATABASE), Options (ALLOW_CONNECTIONS,
// CONNECTION LIMIT, IS_TEMPLATE), Parameters (ALTER DATABASE … SET),
// Privileges (CREATE, CONNECT, TEMPORARY), Default Privileges (read-only) and
// Comment.
//
// Every write is ALTER DATABASE, GRANT or COMMENT on the Server's own session:
// a database is a cluster-wide object, so the dialog has no database of its
// own and none of its writes needs a connection to the database edited. The
// Default Privileges page is the exception: pg_default_acl is per database, so
// it reads through the database's pool and fails on one nobody can connect to.
//
// The name is not edited here (Rename is the tree's, P8.7), nor the default
// tablespace (ALTER DATABASE … SET TABLESPACE needs no session in the database,
// and pgMS holds one: docs/open-threads.md § Properties, Server Settings and the gate).

func databasePropPages(sc *db.ServerConn, name string) []propPage {
	return []propPage{
		pageDatabaseGeneral(sc, name),
		pageDatabaseOptions(sc, name),
		pageDatabaseParameters(sc, name),
		pageDatabasePrivileges(sc, name),
		pageDatabaseDefaultPrivileges(sc, name),
		pageDatabaseComment(sc, name),
	}
}

func findDatabase(ctx context.Context, sc *db.ServerConn, name string) (*pgmo.Database, error) {
	return sc.Server.DatabaseByName(ctx, name)
}

// databaseSize is the Size row's text: the size, or why it cannot be read.
func databaseSize(ctx context.Context, d *pgmo.Database) (string, error) {
	n, err := d.Server().DatabaseRef(d.Name).Size(ctx)
	switch {
	case pgmo.IsPermissionDenied(err):
		return "(not readable: needs CONNECT on the database, or pg_read_all_stats)", nil
	case err != nil:
		return "", err
	}
	return core.FormatBytes(n), nil
}

// nonEmptyRows is a Static row per label whose value is not empty.
func nonEmptyRows(pairs ...[2]string) []propsheet.Row {
	var rows []propsheet.Row
	for _, p := range pairs {
		if p[1] != "" {
			rows = append(rows, propsheet.Static(p[0], p[1]))
		}
	}
	return rows
}

// lastBackupByPgMS is when the newest backup of dbName on sc's cluster in
// the local history finished, its format, and where it was taken when that is
// another address or a copy of the server; "Never" without one.
func lastBackupByPgMS(sc *db.ServerConn, dbName string) string {
	cluster := sc.Cluster()
	recs := config.Backups().For(cluster, config.BackupKindDatabase, dbName)
	if len(recs) == 0 {
		return "Never"
	}
	s := recs[0].Finished.Local().Format("2006-01-02 15:04:05") + " (" + recs[0].Format + ")"
	if from := recs[0].Origin(cluster); from != "" {
		s += " from " + from
	}
	return s
}

func pageDatabaseGeneral(sc *db.ServerConn, name string) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			d, err := findDatabase(ctx, sc, name)
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			size, err := databaseSize(ctx, d)
			if err != nil {
				return nil, nil, err
			}
			owner, picker := ownerRow(d.Owner, roles, true)
			rows := []propsheet.Row{
				propsheet.Section("Database"),
				propsheet.Static("Name", d.Name),
				propsheet.Static("OID", strconv.FormatUint(uint64(d.OID), 10)),
				owner,
				propsheet.Static("Size", size),
				propsheet.Static("Default tablespace", d.Tablespace),
				// gossms's Last database backup, from msdb there; pgMS's own
				// history here (P13.6): PostgreSQL records no pg_dump run.
				propsheet.Static("Last backup by pgMS", lastBackupByPgMS(sc, d.Name)),
			}
			if d.IsInvalid() {
				rows = append(rows, propsheet.Note("A DROP DATABASE was interrupted on this database: nobody can connect to it, and dropping it is all that is left to do."))
			}
			rows = append(rows, propsheet.Section("Encoding and locale"),
				propsheet.Static("Encoding", d.Encoding),
				propsheet.Static("Locale provider", d.LocaleProvider.String()),
				propsheet.Static("LC_COLLATE", d.Collate),
				propsheet.Static("LC_CTYPE", d.CType),
			)
			rows = append(rows, nonEmptyRows(
				[2]string{"Locale", d.Locale},
				[2]string{"ICU rules", d.ICURules},
				[2]string{"Collation version", d.CollationVersion},
			)...)
			rows = append(rows, propsheet.Note("Encoding, locale and the default tablespace are set when the database is created. Changing the owner leaves the objects in it with their own owners."))
			f := propsheet.NewForm(rows...)
			apply := func(ctx context.Context) error {
				to, ok := picker.ChangedTo()
				if !ok {
					return nil
				}
				return sc.Server.DatabaseRef(name).SetOwner(ctx, to)
			}
			return ownerGated(sc, f, apply, d.Owner)
		},
	}
}

// databaseOptionRows are the Options page's editable rows.
type databaseOptionRows struct {
	allowConn, template *propsheet.CheckRow
	connLimit           *propsheet.TextRow
}

// changes reads the rows into one ALTER DATABASE … WITH: a row left as loaded
// stays nil. The rows' validators have run.
func (r databaseOptionRows) changes() pgmo.DatabaseChanges {
	var ch pgmo.DatabaseChanges
	if r.allowConn.Dirty() {
		ch.AllowConnections = new(r.allowConn.Checked())
	}
	if r.template.Dirty() {
		ch.IsTemplate = new(r.template.Checked())
	}
	if r.connLimit.Dirty() {
		if n, err := r.connLimit.IntValue(); err == nil {
			ch.ConnectionLimit = new(int(n))
		}
	}
	return ch
}

// databaseClosingWarning is the Options page's confirmation when Apply would
// close the database to connections: pgMS's own new sessions included.
func databaseClosingWarning(name string) string {
	return "Closing " + name + " to connections refuses every new session, superusers' and pgMS's own included; sessions already connected stay."
}

func pageDatabaseOptions(sc *db.ServerConn, name string) propPage {
	return propPage{
		title: "Options",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			d, err := findDatabase(ctx, sc, name)
			if err != nil {
				return nil, nil, err
			}
			if d.IsInvalid() {
				return propsheet.NewForm(
					propsheet.Section("Options"),
					propsheet.Static("Allow connections", boolStr(d.AllowConnections)),
					propsheet.Static("Template", boolStr(d.IsTemplate)),
					propsheet.Note("An invalid database (an interrupted DROP DATABASE) takes no option changes: drop it."),
				), nil, nil
			}
			r := databaseOptionRows{
				allowConn: propsheet.Check("Allow connections", d.AllowConnections),
				template:  propsheet.Check("Template", d.IsTemplate),
				connLimit: propsheet.Int("Connection limit", int64(d.ConnectionLimit), -1, math.MaxInt32, "(-1: no limit)"),
			}
			f := propsheet.NewForm(
				propsheet.Section("Connections"),
				r.allowConn,
				r.connLimit,
				propsheet.Note("The limit does not count superusers or background workers. Closing the database refuses every new session, superusers' included."),
				propsheet.Section("Template"),
				r.template,
				propsheet.Note("Any role with CREATEDB may create a database from a template, not only its owner. A template cannot be dropped until this is cleared."),
			)
			f.SetApplyConfirm(func() string {
				if r.allowConn.Dirty() && !r.allowConn.Checked() {
					return databaseClosingWarning(name)
				}
				return ""
			})
			apply := func(ctx context.Context) error {
				ch := r.changes()
				if ch == (pgmo.DatabaseChanges{}) {
					return nil
				}
				return sc.Server.DatabaseRef(name).Alter(ctx, ch)
			}
			return ownerGated(sc, f, apply, d.Owner)
		},
	}
}

func pageDatabaseParameters(sc *db.ServerConn, name string) propPage {
	return propPage{
		title: "Parameters",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			d, err := findDatabase(ctx, sc, name)
			if err != nil {
				return nil, nil, err
			}
			ref := sc.Server.DatabaseRef(name)
			f, apply := parametersForm(paramsSpec{
				settings: map[string][]pgmo.ParameterSetting{"": d.Settings},
				set: func(ctx context.Context, _, param string, values ...string) error {
					return ref.SetParameter(ctx, param, values...)
				},
				reset: func(ctx context.Context, _, param string) error { return ref.ResetParameter(ctx, param) },
				note: "ALTER DATABASE … SET: the defaults every session starting in this database gets, under a role's own " +
					"(ALTER ROLE … IN DATABASE) and a session's SET. Sessions already connected keep theirs.",
			})
			return ownerGated(sc, f, apply, d.Owner)
		},
	}
}

func pageDatabasePrivileges(sc *db.ServerConn, name string) propPage {
	sec := sc.Server.DatabaseRef(name).Securable()
	return clusterPrivilegesPage(sc, pgmo.SecurableDatabase, sec, func(ctx context.Context) (string, []pgmo.PrivilegeGrant, bool, error) {
		d, err := findDatabase(ctx, sc, name)
		if err != nil {
			return "", nil, false, err
		}
		return d.Owner, d.Privileges, d.PrivilegesDefault, nil
	})
}

// databaseDefaultPrivilegeColumns are the database's Default Privileges grid's
// columns: the schema-scoped entries too, with the schema each is limited to.
var databaseDefaultPrivilegeColumns = []string{"For Role", "In Schema", "On", "Grantee", "Privileges"}

// databaseDefaultPrivilegeRows is defaultPrivilegeRows with each entry's
// schema ("(all)" for a database-wide one) after the role.
func databaseDefaultPrivilegeRows(entries []pgmo.DefaultPrivileges) [][]string {
	var rows [][]string
	for _, e := range entries {
		schema := e.Schema
		if schema == "" {
			schema = "(all)"
		}
		for _, r := range defaultPrivilegeRows([]pgmo.DefaultPrivileges{e}) {
			rows = append(rows, append([]string{r[0], schema}, r[1:]...))
		}
	}
	return rows
}

func pageDatabaseDefaultPrivileges(sc *db.ServerConn, name string) propPage {
	return propPage{
		title: "Default Privileges",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			entries, err := sc.Server.DatabaseRef(name).DefaultPrivileges(ctx)
			if err != nil {
				return nil, nil, err
			}
			grid := controls.NewDataGrid()
			grid.SetData(databaseDefaultPrivilegeColumns, databaseDefaultPrivilegeRows(entries))
			note := "What objects a role creates later are granted (ALTER DEFAULT PRIVILEGES). A database-wide entry replaces the type's built-in default; one in a schema adds to it."
			if len(entries) == 0 {
				note = "No ALTER DEFAULT PRIVILEGES entry in this database: new objects get the built-in defaults. " + note
			}
			return propsheet.NewForm(
				propsheet.Section("Default privileges"),
				propsheet.NewGridRow(grid, 10),
				propsheet.Note(note),
			), nil, nil
		},
	}
}

func pageDatabaseComment(sc *db.ServerConn, name string) propPage {
	return commentPage(sc, func(ctx context.Context) (text, owner string, err error) {
		d, err := findDatabase(ctx, sc, name)
		if err != nil {
			return "", "", err
		}
		return d.Comment, d.Owner, nil
	}, func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(name).SetComment(ctx, text)
	})
}

// showDatabasePropertiesFor opens Database Properties. The Databases and
// Template Databases folders reload after a write: IS_TEMPLATE moves the
// database between them, ALLOW_CONNECTIONS dims it. Script Changes opens in
// the database itself, as gossms: its Default Privileges run only there.
func (a *App) showDatabasePropertiesFor(sc *db.ServerConn, name string) {
	a.propDialog().showReloading(sc, name, "Database Properties", "Database: "+name, sc.Label(),
		func() []propPage { return databasePropPages(sc, name) },
		folderOf("", NodeDatabases, NodeTemplateDatabases))
}
