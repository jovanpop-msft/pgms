package tui

import (
	"context"
	"strconv"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/propsheet"
)

// schema_props.go is Schema Properties (P8.5a), after gossms 765e0891e2a3
// (schema_props.go): General (the owner, editable but on a system schema),
// Privileges (USAGE and CREATE per grantee), Default Privileges (read-only:
// what objects later created in the schema are granted) and Comment. The name is
// not edited here: Rename is the tree's (P8.7), so the tree label never changes
// under this dialog.

// schemaPropPages builds Schema Properties' pages for schema in dbName.
func schemaPropPages(sc *db.ServerConn, dbName, schema string) []propPage {
	return []propPage{
		pageSchemaGeneral(sc, dbName, schema),
		pageSchemaPrivileges(sc, dbName, schema),
		pageSchemaDefaultPrivileges(sc, dbName, schema),
		pageSchemaComment(sc, dbName, schema),
	}
}

// findSchema reads schema in dbName through that database's pool.
func findSchema(ctx context.Context, sc *db.ServerConn, dbName, schema string) (*pgmo.Schema, error) {
	return sc.Server.DatabaseRef(dbName).SchemaByName(ctx, schema)
}

// roleNames lists every role's name, the Owner picker's items.
func roleNames(roles []*pgmo.Role) []string {
	return slicex.Map(roles, func(r *pgmo.Role) string { return r.Name })
}

// ownerRow is a General page's Owner: a picker over every role, or the owner as
// static text where the page may not change it (a system object, a sequence a
// column owns). editable false returns a nil picker.
func ownerRow(owner string, roles []*pgmo.Role, editable bool) (propsheet.Row, *propsheet.PreservingSelectRow) {
	if !editable {
		return propsheet.Static("Owner", owner), nil
	}
	row := propsheet.SelectPreserving("Owner", roleNames(roles), owner, unknownOwnerItem)
	return row, row
}

// extensionRows is the "Extension" row of an object an extension owns, none
// otherwise.
func extensionRows(o pgmo.Origin) []propsheet.Row {
	if o.Extension == "" {
		return nil
	}
	return []propsheet.Row{propsheet.Static("Extension", o.Extension)}
}

func pageSchemaGeneral(sc *db.ServerConn, dbName, schema string) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			s, err := findSchema(ctx, sc, dbName, schema)
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			owner, picker := ownerRow(s.Owner, roles, !s.IsSystem)
			rows := []propsheet.Row{
				propsheet.Section("Schema"),
				propsheet.Static("Name", s.Name),
				propsheet.Static("OID", strconv.FormatUint(uint64(s.OID), 10)),
				owner,
				propsheet.Static("System", boolStr(s.IsSystem)),
			}
			rows = append(rows, extensionRows(s.Origin)...)
			rows = append(rows,
				propsheet.Section("Privileges"),
				propsheet.Static("Grantees", strconv.Itoa(granteeCount(s.Privileges))),
				propsheet.Static("Default privilege entries", strconv.Itoa(len(s.DefaultPrivileges))),
			)
			if s.IsSystem {
				rows = append(rows, propsheet.Note("A system schema's owner is not changed here."))
			} else {
				rows = append(rows, propsheet.Note("Changing the owner leaves the objects in the schema with their own owners."))
			}
			f := propsheet.NewForm(rows...)
			if picker == nil {
				return f, nil, nil
			}
			apply := func(ctx context.Context) error {
				to, ok := picker.ChangedTo()
				if !ok {
					return nil
				}
				return sc.Server.DatabaseRef(dbName).SchemaRef(schema).SetOwner(ctx, to)
			}
			return ownerGated(sc, f, apply, s.Owner)
		},
	}
}

// granteeCount is how many grantees (PUBLIC counted once) an ACL names.
func granteeCount(grants []pgmo.PrivilegeGrant) int {
	seen := map[string]bool{}
	for _, g := range grants {
		seen[g.Grantee] = true
	}
	return len(seen)
}

func pageSchemaPrivileges(sc *db.ServerConn, dbName, schema string) propPage {
	return propPage{
		title: "Privileges",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			s, err := findSchema(ctx, sc, dbName, schema)
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			d := sc.Server.DatabaseRef(dbName)
			sec := d.SchemaRef(schema).Securable()
			f, apply := buildPrivilegesForm(roles, pgmo.SecurableSchema.Privileges(), s.Privileges, s.PrivilegesDefault,
				func(ctx context.Context, c pgmo.PrivilegeChange) error { return d.ApplyPrivileges(ctx, sec, c) })
			return privilegesGated(sc, f, apply, s.Owner, s.Privileges)
		},
	}
}

// defaultPrivilegeColumns are the Default Privileges grid's columns.
var defaultPrivilegeColumns = []string{"For Role", "On", "Grantee", "Privileges"}

// defaultPrivilegeRows flattens entries to one row per entry and grantee, the
// privileges summarised as on the Privileges page (* the grant option).
func defaultPrivilegeRows(entries []pgmo.DefaultPrivileges) [][]string {
	var rows [][]string
	for _, e := range entries {
		var order []string
		held := map[string][]*privEdit{}
		for _, g := range e.Grants {
			if _, ok := held[g.Grantee]; !ok {
				order = append(order, g.Grantee)
			}
			st := privGrant
			if g.Grantable {
				st = privGrantWith
			}
			held[g.Grantee] = append(held[g.Grantee], &privEdit{privilege: g.Privilege, current: st})
		}
		if len(order) == 0 {
			rows = append(rows, []string{e.Role, e.ObjectType.String(), "", "(none)"})
		}
		for _, grantee := range order {
			rows = append(rows, []string{e.Role, e.ObjectType.String(), privGrantee{Name: grantee}.label(), privSummary(held[grantee])})
		}
	}
	return rows
}

func pageSchemaDefaultPrivileges(sc *db.ServerConn, dbName, schema string) propPage {
	return propPage{
		title: "Default Privileges",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			s, err := findSchema(ctx, sc, dbName, schema)
			if err != nil {
				return nil, nil, err
			}
			grid := controls.NewDataGrid()
			grid.SetData(defaultPrivilegeColumns, defaultPrivilegeRows(s.DefaultPrivileges))
			note := "Objects the role creates in this schema get these privileges on top of the database-wide defaults (ALTER DEFAULT PRIVILEGES … IN SCHEMA)."
			if len(s.DefaultPrivileges) == 0 {
				note = "No ALTER DEFAULT PRIVILEGES … IN SCHEMA entry names this schema. " + note
			}
			return propsheet.NewForm(
				propsheet.Section("Default privileges in this schema"),
				propsheet.NewGridRow(grid, 10),
				propsheet.Note(note),
			), nil, nil
		},
	}
}

func pageSchemaComment(sc *db.ServerConn, dbName, schema string) propPage {
	return commentPage(sc, func(ctx context.Context) (text, owner string, err error) {
		s, err := findSchema(ctx, sc, dbName, schema)
		if err != nil {
			return "", "", err
		}
		return s.Comment, s.Owner, nil
	}, func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(dbName).SchemaRef(schema).SetComment(ctx, text)
	})
}

// showSchemaPropertiesFor opens Schema Properties.
func (a *App) showSchemaPropertiesFor(sc *db.ServerConn, dbName, schema string) {
	a.propDialog().showReloadingRights(sc, dbName, "Schema Properties", "Schema: "+schema, "Database: "+dbName,
		func() []propPage { return schemaPropPages(sc, dbName, schema) },
		nodeData{Type: NodeSchema, DBName: dbName, Name: schema}.key(),
		NodeSchemas, NodeSystemSchemas)
}
