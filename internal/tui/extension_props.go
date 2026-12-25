package tui

import (
	"context"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/propsheet"
)

// extension_props.go is Extension Properties (P8.5b): General (the schema, a
// picker on a relocatable extension — ALTER EXTENSION … SET SCHEMA — and the
// version, a picker over the versions the server's update scripts reach —
// ALTER EXTENSION … UPDATE TO), Members (read-only: what the extension owns)
// and Comment. An extension has no ACL and no ALTER … OWNER, so neither a
// Privileges page nor an owner picker. gossms has no counterpart.

func extensionPropPages(sc *db.ServerConn, dbName, name string) []propPage {
	return []propPage{
		pageExtensionGeneral(sc, dbName, name),
		pageExtensionMembers(sc, dbName, name),
		pageExtensionComment(sc, dbName, name),
	}
}

func findExtension(ctx context.Context, sc *db.ServerConn, dbName, name string) (*pgmo.Extension, error) {
	return sc.Server.DatabaseRef(dbName).ExtensionByName(ctx, name)
}

// extensionVersionItems is the Version picker's items: the installed version,
// marked, then every version an update reaches, in version order. value maps
// an item back to the version it names.
func extensionVersionItems(installed string, targets []string) (items []string, value func(item string) string) {
	current := installed + " (installed)"
	items = append([]string{current}, targets...)
	return items, func(item string) string {
		if item == current {
			return installed
		}
		return item
	}
}

// extensionDefaultVersion is the Default version row's text.
func extensionDefaultVersion(e *pgmo.Extension) string {
	if e.DefaultVersion == "" {
		return "(none: the server no longer has its control file)"
	}
	return e.DefaultVersion
}

// extensionConfigTables is the Configuration tables row's text: what pg_dump
// dumps the rows of although the extension owns them.
func extensionConfigTables(ts []pgmo.ExtensionConfigTable) string {
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = t.Table.QualifiedName()
		if t.Condition != "" {
			names[i] += " " + t.Condition
		}
	}
	return strings.Join(names, ", ")
}

// extensionSchemaItems is the Schema picker's items: the database's
// non-system schemas, the current one kept wherever it is.
func extensionSchemaItems(schemas []*pgmo.Schema) []string {
	return slicex.Map(schemas, func(s *pgmo.Schema) string { return s.Name })
}

func pageExtensionGeneral(sc *db.ServerConn, dbName, name string) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			e, err := findExtension(ctx, sc, dbName, name)
			if err != nil {
				return nil, nil, err
			}
			targets, err := e.UpdateTargets(ctx)
			if err != nil {
				return nil, nil, err
			}
			var schema *propsheet.PreservingSelectRow
			schemaRow := propsheet.Row(propsheet.Static("Schema", e.Schema))
			if e.Relocatable {
				system := false
				schemas, err := sc.Server.DatabaseRef(dbName).Schemas(ctx, pgmo.ObjectFilter{System: &system})
				if err != nil {
					return nil, nil, err
				}
				schema = propsheet.SelectPreserving("Schema", extensionSchemaItems(schemas), e.Schema, "(none)")
				schemaRow = schema
			}
			items, versionOf := extensionVersionItems(e.Version, targets)
			version := propsheet.Select("Version", items, 0)

			rows := []propsheet.Row{
				propsheet.Section("Extension"),
				propsheet.Static("Name", e.Name),
				propsheet.Static("OID", strconv.FormatUint(uint64(e.OID), 10)),
				propsheet.Static("Owner", e.Owner),
				propsheet.Static("System", boolStr(e.IsSystem)),
				schemaRow,
				propsheet.Static("Relocatable", boolStr(e.Relocatable)),
			}
			rows = append(rows, nonEmptyRows(
				[2]string{"Requires", strings.Join(e.Requires, ", ")},
				[2]string{"Configuration tables", extensionConfigTables(e.ConfigTables)},
			)...)
			rows = append(rows,
				propsheet.Section("Version"),
				version,
				propsheet.Static("Default version", extensionDefaultVersion(e)),
			)
			switch {
			case len(targets) == 0:
				rows = append(rows, propsheet.Note("No update script of the server's leads from the installed version to another."))
			default:
				rows = append(rows, propsheet.Note("The versions listed are those the server's update scripts reach from the installed one (ALTER EXTENSION … UPDATE TO)."))
			}
			if e.Relocatable {
				rows = append(rows, propsheet.Note("Changing the schema moves every object the extension owns (ALTER EXTENSION … SET SCHEMA)."))
			} else {
				rows = append(rows, propsheet.Note("Not relocatable: its objects stay in the schema it was created in."))
			}
			f := propsheet.NewForm(rows...)
			apply := func(ctx context.Context) error {
				ref := sc.Server.DatabaseRef(dbName).ExtensionRef(name)
				if schema != nil {
					if to, ok := schema.ChangedTo(); ok {
						if err := ref.SetSchema(ctx, to); err != nil {
							return err
						}
					}
				}
				if version.Dirty() {
					if to := versionOf(version.Value()); to != e.Version {
						return ref.Update(ctx, to)
					}
				}
				return nil
			}
			return ownerGated(sc, f, apply, e.Owner)
		},
	}
}

// extensionMemberColumns are the Members grid's columns.
var extensionMemberColumns = []string{"Type", "Object"}

func pageExtensionMembers(sc *db.ServerConn, dbName, name string) propPage {
	return propPage{
		title: "Members",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			e, err := findExtension(ctx, sc, dbName, name)
			if err != nil {
				return nil, nil, err
			}
			ms, err := e.Members(ctx)
			if err != nil {
				return nil, nil, err
			}
			rows := slicex.Map(ms, func(m pgmo.ExtensionMember) []string { return []string{m.Type, m.Identity} })
			grid := controls.NewDataGrid()
			grid.SetData(extensionMemberColumns, rows)
			return propsheet.NewForm(
				propsheet.Section("Objects the extension owns ("+strconv.Itoa(len(ms))+")"),
				propsheet.NewGridRow(grid, 16),
				propsheet.Note("DROP EXTENSION drops them all; each is dropped with it, not on its own."),
			), nil, nil
		},
	}
}

func pageExtensionComment(sc *db.ServerConn, dbName, name string) propPage {
	return commentPage(sc, func(ctx context.Context) (text, owner string, err error) {
		e, err := findExtension(ctx, sc, dbName, name)
		if err != nil {
			return "", "", err
		}
		return e.Comment, e.Owner, nil
	}, func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(dbName).ExtensionRef(name).SetComment(ctx, text)
	})
}

// extensionFolders are the database folders an extension or a member of one
// is listed in.
var extensionFolders = []NodeType{
	NodeExtensions, NodeSchemas, NodeTables, NodeViews, NodeMaterializedViews, NodeForeignTables,
	NodeFunctions, NodeProcedures, NodeAggregates, NodeSequences, NodeDataTypes, NodeDomains,
	NodeEventTriggers, NodeForeignDataWrappers,
}

// showExtensionPropertiesFor opens Extension Properties. The folders its
// members are listed in reload after a write: SET SCHEMA moves every member,
// whose node is named with its schema, and an update adds and drops some.
func (a *App) showExtensionPropertiesFor(sc *db.ServerConn, dbName, name string) {
	a.propDialog().showReloading(sc, dbName, "Extension Properties", "Extension: "+name, "Database: "+dbName,
		func() []propPage { return extensionPropPages(sc, dbName, name) },
		folderOf(dbName, extensionFolders...))
}
