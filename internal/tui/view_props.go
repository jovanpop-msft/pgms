package tui

import (
	"context"
	"strconv"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
)

// view_props.go is View Properties and Materialized View Properties (P8.5c).
// A view's: General (the owner and the three options — WITH CHECK OPTION,
// security_barrier, security_invoker — ALTER VIEW … SET/RESET), Definition
// (its query, read-only), Columns, Privileges and Comment. A materialized
// view's: General (the owner; whether it is populated), Definition, Columns,
// Storage (as a table's), Privileges and Comment. gossms has no view sheet
// (SSMS's is a read-only summary). The query is not edited here: CREATE OR
// REPLACE VIEW keeps only a superset of its columns, and is Script As's
// (P10).

func viewPropPages(sc *db.ServerConn, dbName, schema, name string) []propPage {
	return []propPage{
		pageViewGeneral(sc, dbName, schema, name),
		pageViewDefinition(sc, dbName, schema, name),
		pageViewColumns(sc, dbName, schema, name),
		pageViewPrivileges(sc, dbName, schema, name),
		pageViewComment(sc, dbName, schema, name),
	}
}

func findView(ctx context.Context, sc *db.ServerConn, dbName, schema, name string) (*pgmo.View, error) {
	return sc.Server.DatabaseRef(dbName).ViewByName(ctx, schema, name)
}

// checkOptions are the Check option picker's items, in ViewCheckOption order.
var checkOptions = []pgmo.ViewCheckOption{pgmo.CheckOptionNone, pgmo.CheckOptionLocal, pgmo.CheckOptionCascaded}

// checkOptionLabels are checkOptions as the picker shows them.
func checkOptionLabels() []string {
	return slicex.Map(checkOptions, func(o pgmo.ViewCheckOption) string { return o.String() })
}

// viewRows are a view's General page's editable rows.
type viewRows struct {
	owner           *propsheet.PreservingSelectRow
	checkOption     *propsheet.SelectRow
	barrier, invoke *propsheet.CheckRow
}

// viewChanges is the ALTER VIEW the rows ask for; a row left as loaded stays
// out of it.
func viewChanges(r viewRows) pgmo.ViewChanges {
	var c pgmo.ViewChanges
	if r.checkOption.Dirty() {
		c.CheckOption = new(checkOptions[r.checkOption.Selected()])
	}
	if r.barrier.Dirty() {
		c.SecurityBarrier = new(r.barrier.Checked())
	}
	if r.invoke.Dirty() {
		c.SecurityInvoker = new(r.invoke.Checked())
	}
	return c
}

func pageViewGeneral(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			v, err := findView(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			cols, err := v.Columns(ctx)
			if err != nil {
				return nil, nil, err
			}
			var r viewRows
			owner, picker := ownerRow(v.Owner, roles, !v.IsSystem)
			r.owner = picker
			sel := 0
			for i, o := range checkOptions {
				if o == v.CheckOption {
					sel = i
				}
			}
			r.checkOption = propsheet.Select("Check option", checkOptionLabels(), sel)
			r.barrier = propsheet.Check("Security barrier", v.SecurityBarrier)
			r.invoke = propsheet.Check("Security invoker", v.SecurityInvoker)
			rows := []propsheet.Row{
				propsheet.Section("View"),
				propsheet.Static("Name", v.Name),
				propsheet.Static("Schema", v.Schema),
				propsheet.Static("OID", strconv.FormatUint(uint64(v.OID), 10)),
				owner,
				propsheet.Static("Columns", strconv.Itoa(len(cols))),
			}
			rows = append(rows, extensionRows(v.Origin)...)
			rows = append(rows,
				propsheet.Section("Options"),
				r.checkOption,
				propsheet.Note("LOCAL: a row inserted or updated through the view must satisfy its own condition; CASCADED: and those of the views beneath."),
				r.barrier,
				propsheet.Note("A barrier view's conditions run before any a caller adds, so a leaky function never sees the rows it hides."),
				r.invoke,
				propsheet.Note("An invoker view reads its tables with the caller's privileges and row-level security, not its owner's."),
			)
			apply := func(ctx context.Context) error {
				ref := sc.Server.DatabaseRef(dbName).ViewRef(schema, name)
				if r.owner != nil {
					if to, ok := r.owner.ChangedTo(); ok {
						if err := ref.SetOwner(ctx, to); err != nil {
							return err
						}
					}
				}
				return ref.Alter(ctx, viewChanges(r))
			}
			return ownerGated(sc, propsheet.NewForm(rows...), apply, v.Owner)
		},
	}
}

// queryDefinitionForm is a view's or materialized view's Definition page.
func queryDefinitionForm(query string) *propsheet.Form {
	return propsheet.NewForm(
		definitionRow("Query", query, definitionEditorHeight+6),
		propsheet.Note("The query as the server stores it, its names resolved when the view was created. Script As (CREATE OR REPLACE) is where it is rewritten."),
	)
}

func pageViewDefinition(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "Definition",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			v, err := findView(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			return queryDefinitionForm(v.Definition), nil, nil
		},
	}
}

func pageViewColumns(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "Columns",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			v, err := findView(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			cols, err := v.Columns(ctx)
			if err != nil {
				return nil, nil, err
			}
			return relationColumnsForm(cols, false), nil, nil
		},
	}
}

func pageViewPrivileges(sc *db.ServerConn, dbName, schema, name string) propPage {
	sec := sc.Server.DatabaseRef(dbName).ViewRef(schema, name).Securable()
	return relationPrivilegesPage(sc, dbName, sec, func(ctx context.Context) (relationACL, error) {
		v, err := findView(ctx, sc, dbName, schema, name)
		if err != nil {
			return relationACL{}, err
		}
		cols, err := v.Columns(ctx)
		return relationACL{owner: v.Owner, grants: v.Privileges, isDefault: v.PrivilegesDefault, columns: cols}, err
	})
}

func pageViewComment(sc *db.ServerConn, dbName, schema, name string) propPage {
	return commentPage(sc, func(ctx context.Context) (text, owner string, err error) {
		v, err := findView(ctx, sc, dbName, schema, name)
		if err != nil {
			return "", "", err
		}
		return v.Comment, v.Owner, nil
	}, func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(dbName).ViewRef(schema, name).SetComment(ctx, text)
	})
}

// showViewPropertiesFor opens View Properties.
func (a *App) showViewPropertiesFor(sc *db.ServerConn, dbName, schema, name string) {
	a.propDialog().showReloadingRights(sc, dbName, "View Properties", "View: "+pgsql.QualifiedName(schema, name), "Database: "+dbName,
		func() []propPage { return viewPropPages(sc, dbName, schema, name) },
		nodeData{Type: NodeView, DBName: dbName, Schema: schema, Name: name}.key(),
		NodeViews, NodeSystemViews)
}

// ------------------------------------------------------------
// Materialized views
// ------------------------------------------------------------

func matviewPropPages(sc *db.ServerConn, dbName, schema, name string) []propPage {
	return []propPage{
		pageMatviewGeneral(sc, dbName, schema, name),
		pageMatviewDefinition(sc, dbName, schema, name),
		pageMatviewColumns(sc, dbName, schema, name),
		pageMatviewStorage(sc, dbName, schema, name),
		pageMatviewPrivileges(sc, dbName, schema, name),
		pageMatviewComment(sc, dbName, schema, name),
	}
}

func findMatview(ctx context.Context, sc *db.ServerConn, dbName, schema, name string) (*pgmo.MaterializedView, error) {
	return sc.Server.DatabaseRef(dbName).MaterializedViewByName(ctx, schema, name)
}

func pageMatviewGeneral(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			m, err := findMatview(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			owner, picker := ownerRow(m.Owner, roles, !m.IsSystem)
			rows := []propsheet.Row{
				propsheet.Section("Materialized view"),
				propsheet.Static("Name", m.Name),
				propsheet.Static("Schema", m.Schema),
				propsheet.Static("OID", strconv.FormatUint(uint64(m.OID), 10)),
				owner,
				propsheet.Static("Populated", boolStr(m.Populated)),
				propsheet.Static("Row estimate", rowEstimateText(m.RowEstimate)),
			}
			rows = append(rows, extensionRows(m.Origin)...)
			if !m.Populated {
				rows = append(rows, propsheet.Note("Not populated (WITH NO DATA): reading it is an error until it is refreshed."))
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
				return sc.Server.DatabaseRef(dbName).MaterializedViewRef(schema, name).SetOwner(ctx, to)
			}
			return ownerGated(sc, f, apply, m.Owner)
		},
	}
}

func pageMatviewDefinition(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "Definition",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			m, err := findMatview(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			return queryDefinitionForm(m.Definition), nil, nil
		},
	}
}

func pageMatviewColumns(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "Columns",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			m, err := findMatview(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			cols, err := m.Columns(ctx)
			if err != nil {
				return nil, nil, err
			}
			return relationColumnsForm(cols, false), nil, nil
		},
	}
}

func pageMatviewStorage(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "Storage",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			m, err := findMatview(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			sz, err := m.Size(ctx)
			if err != nil {
				return nil, nil, err
			}
			d, err := sc.Server.DatabaseByName(ctx, dbName)
			if err != nil {
				return nil, nil, err
			}
			names, err := tablespaceNames(ctx, sc)
			if err != nil {
				return nil, nil, err
			}
			ref := sc.Server.DatabaseRef(dbName).MaterializedViewRef(schema, name)
			f, apply := storageForm(storageSpec{
				what:          "materialized view",
				size:          sizeRows(sz, m.RowEstimate),
				tablespace:    m.Tablespace,
				dbTablespace:  d.Tablespace,
				tablespaces:   names,
				options:       m.Options,
				setTablespace: func(ctx context.Context, ts string) error { return ref.SetTablespace(ctx, ts) },
				setOption: func(ctx context.Context, n, v string) error {
					return ref.SetOptions(ctx, pgmo.ParameterSetting{Name: n, Value: v})
				},
				resetOption: func(ctx context.Context, n string) error { return ref.ResetOptions(ctx, n) },
				note:        relationStorageNote,
			})
			return ownerGated(sc, f, apply, m.Owner)
		},
	}
}

func pageMatviewPrivileges(sc *db.ServerConn, dbName, schema, name string) propPage {
	sec := sc.Server.DatabaseRef(dbName).MaterializedViewRef(schema, name).Securable()
	return relationPrivilegesPage(sc, dbName, sec, func(ctx context.Context) (relationACL, error) {
		m, err := findMatview(ctx, sc, dbName, schema, name)
		if err != nil {
			return relationACL{}, err
		}
		cols, err := m.Columns(ctx)
		return relationACL{owner: m.Owner, grants: m.Privileges, isDefault: m.PrivilegesDefault, columns: cols}, err
	})
}

func pageMatviewComment(sc *db.ServerConn, dbName, schema, name string) propPage {
	return commentPage(sc, func(ctx context.Context) (text, owner string, err error) {
		m, err := findMatview(ctx, sc, dbName, schema, name)
		if err != nil {
			return "", "", err
		}
		return m.Comment, m.Owner, nil
	}, func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(dbName).MaterializedViewRef(schema, name).SetComment(ctx, text)
	})
}

// showMatviewPropertiesFor opens Materialized View Properties.
func (a *App) showMatviewPropertiesFor(sc *db.ServerConn, dbName, schema, name string) {
	a.propDialog().showReloadingRights(sc, dbName, "Materialized View Properties", "Materialized view: "+pgsql.QualifiedName(schema, name),
		"Database: "+dbName, func() []propPage { return matviewPropPages(sc, dbName, schema, name) },
		nodeData{Type: NodeMaterializedView, DBName: dbName, Schema: schema, Name: name}.key(),
		NodeMaterializedViews)
}
