package tui

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/propsheet"
)

// table_props.go is Table Properties (P8.5c), after gossms ffa8e8b6afc7
// (table_props.go): General (the owner and row-level security), Columns and
// Constraints (read-only grids with the selected item's detail below, as
// gossms's Columns page), Storage (size, the tablespace and the storage
// parameters, ALTER TABLE … SET (…)), Privileges and Comment. gossms's
// Change Tracking has no PostgreSQL counterpart. The name and schema are not
// edited here: Rename and Move to Schema are the tree's (P8.7); a column or a
// constraint is changed there too.

func tablePropPages(sc *db.ServerConn, dbName, schema, name string) []propPage {
	return []propPage{
		pageTableGeneral(sc, dbName, schema, name),
		pageTableColumns(sc, dbName, schema, name),
		pageTableConstraints(sc, dbName, schema, name),
		pageTableStorage(sc, dbName, schema, name),
		pageTablePrivileges(sc, dbName, schema, name),
		pageTableComment(sc, dbName, schema, name),
	}
}

func findTable(ctx context.Context, sc *db.ServerConn, dbName, schema, name string) (*pgmo.Table, error) {
	return sc.Server.DatabaseRef(dbName).TableByName(ctx, schema, name)
}

// tableKindText is the General page's Kind row.
func tableKindText(t *pgmo.Table) string {
	switch {
	case t.IsPartitioned() && t.IsPartition:
		return "Partitioned table (a partition)"
	case t.IsPartitioned():
		return "Partitioned table"
	case t.IsPartition:
		return "Partition"
	}
	return "Table"
}

// rowEstimateText is a relation's reltuples as the pages show it.
func rowEstimateText(n int64) string {
	if n < 0 {
		return "(not yet analyzed)"
	}
	return strconv.FormatInt(n, 10)
}

// objectNames is names qualified and comma-joined, "(none)" for none.
func objectNames(names []pgmo.ObjectName) string {
	if len(names) == 0 {
		return "(none)"
	}
	out := slicex.Map(names, func(n pgmo.ObjectName) string { return n.QualifiedName() })
	return strings.Join(out, ", ")
}

func pageTableGeneral(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			t, err := findTable(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			cols, err := t.Columns(ctx)
			if err != nil {
				return nil, nil, err
			}
			cons, err := t.Constraints(ctx)
			if err != nil {
				return nil, nil, err
			}
			idxs, err := t.Indexes(ctx)
			if err != nil {
				return nil, nil, err
			}
			trigs, err := t.Triggers(ctx)
			if err != nil {
				return nil, nil, err
			}
			pols, err := t.Policies(ctx)
			if err != nil {
				return nil, nil, err
			}

			owner, picker := ownerRow(t.Owner, roles, !t.IsSystem)
			rls := propsheet.Check("Enabled", t.RowSecurity)
			force := propsheet.Check("Force for the owner", t.ForceRowSecurity)
			rows := []propsheet.Row{
				propsheet.Section("Table"),
				propsheet.Static("Name", t.Name),
				propsheet.Static("Schema", t.Schema),
				propsheet.Static("OID", strconv.FormatUint(uint64(t.OID), 10)),
				owner,
				propsheet.Static("Kind", tableKindText(t)),
				propsheet.Static("Persistence", t.Persistence.String()),
				propsheet.Static("Row estimate", rowEstimateText(t.RowEstimate)),
			}
			if t.IsPartitioned() {
				rows = append(rows, propsheet.Static("Partition key", t.PartitionKey))
			}
			if t.IsPartition {
				rows = append(rows,
					propsheet.Static("Partition of", objectNames(t.Parents)),
					propsheet.Static("Partition bound", t.PartitionBound))
			} else if len(t.Parents) > 0 {
				rows = append(rows, propsheet.Static("Inherits from", objectNames(t.Parents)))
			}
			rows = append(rows, extensionRows(t.Origin)...)
			rows = append(rows,
				propsheet.Section("Row-level security"),
				rls,
				force,
				propsheet.Static("Policies", strconv.Itoa(len(pols))),
				propsheet.Note("With row-level security on, rows are visible only through a policy; the owner bypasses the policies unless forced too."),
				propsheet.Section("Contents"),
				propsheet.Static("Columns", strconv.Itoa(len(cols))),
				propsheet.Static("Constraints", strconv.Itoa(len(cons))),
				propsheet.Static("Indexes", strconv.Itoa(len(idxs))),
				propsheet.Static("Triggers", strconv.Itoa(len(trigs))),
			)
			if t.IsSystem {
				rows = append(rows, propsheet.Note("A system table's owner is not changed here."))
			}
			apply := func(ctx context.Context) error {
				ref := sc.Server.DatabaseRef(dbName).TableRef(schema, name)
				if picker != nil {
					if to, ok := picker.ChangedTo(); ok {
						if err := ref.SetOwner(ctx, to); err != nil {
							return err
						}
					}
				}
				if rls.Dirty() {
					if err := ref.SetRowSecurity(ctx, rls.Checked()); err != nil {
						return err
					}
				}
				if force.Dirty() {
					return ref.SetForceRowSecurity(ctx, force.Checked())
				}
				return nil
			}
			return ownerGated(sc, propsheet.NewForm(rows...), apply, t.Owner)
		},
	}
}

// columnIdentityText is a column's identity or generation, "" for neither.
func columnIdentityText(c *pgmo.Column) string {
	switch c.Identity {
	case pgmo.IdentityAlways:
		return "GENERATED ALWAYS AS IDENTITY"
	case pgmo.IdentityByDefault:
		return "GENERATED BY DEFAULT AS IDENTITY"
	}
	switch c.Generated {
	case pgmo.GeneratedStored:
		return "GENERATED ALWAYS AS (" + c.GenerationExpression + ") STORED"
	case pgmo.GeneratedVirtual:
		return "GENERATED ALWAYS AS (" + c.GenerationExpression + ") VIRTUAL"
	}
	return ""
}

// columnDefaultText is the Columns grid's Default cell: the default, or the
// identity or generation that stands in for one.
func columnDefaultText(c *pgmo.Column) string {
	if c.Default != "" {
		return c.Default
	}
	return columnIdentityText(c)
}

// inheritedText says where a column or constraint comes from.
func inheritedText(isLocal bool, inheritCount int) string {
	switch {
	case inheritCount == 0:
		return "No"
	case isLocal:
		return "Yes, and defined locally (" + strconv.Itoa(inheritCount) + " parents)"
	}
	return "Yes (" + strconv.Itoa(inheritCount) + " parents)"
}

// grantsText summarises an ACL as "role: SELECT, UPDATE*; PUBLIC: SELECT",
// * marking the grant option; "(none)" for none.
func grantsText(grants []pgmo.PrivilegeGrant) string {
	if len(grants) == 0 {
		return "(none)"
	}
	var order []string
	held := map[string][]*privEdit{}
	for _, g := range grants {
		if _, ok := held[g.Grantee]; !ok {
			order = append(order, g.Grantee)
		}
		st := privGrant
		if g.Grantable {
			st = privGrantWith
		}
		held[g.Grantee] = append(held[g.Grantee], &privEdit{privilege: g.Privilege, current: st})
	}
	parts := slicex.Map(order, func(grantee string) string {
		return privGrantee{Name: grantee}.label() + ": " + privSummary(held[grantee])
	})
	return strings.Join(parts, "; ")
}

// relationColumnsForm is the Columns page of a table, view or materialized
// view: the columns in a grid, the selected one's detail below. table adds
// what only a table's column has (storage, statistics, inheritance).
func relationColumnsForm(cols []*pgmo.Column, table bool) *propsheet.Form {
	headers := []string{"#", "Name", "Type", "Not Null", "Default"}
	data := make([][]string, len(cols))
	for i, c := range cols {
		notNull := ""
		if c.NotNull {
			notNull = "Yes"
		}
		data[i] = []string{strconv.Itoa(c.Number), c.Name, c.Type, notNull, columnDefaultText(c)}
	}
	grid := controls.NewDataGrid()
	grid.SetData(headers, data)
	grid.SetCellCursor(true)

	collation := func(c *pgmo.Column) string {
		if c.Collation.Name == "" {
			return "(the type's)"
		}
		return c.Collation.QualifiedName()
	}
	statistics := func(c *pgmo.Column) string {
		if c.StatisticsTarget < 0 {
			return "(default_statistics_target)"
		}
		return strconv.Itoa(c.StatisticsTarget)
	}
	rows := []*propsheet.StaticRow{
		propsheet.Static("Name", ""),
		propsheet.Static("Data type", ""),
		propsheet.Static("Not null", ""),
		propsheet.Static("Default", ""),
		propsheet.Static("Identity / generated", ""),
		propsheet.Static("Collation", ""),
		propsheet.Static("Column privileges", ""),
		propsheet.Static("Comment", ""),
	}
	values := func(c *pgmo.Column) []string {
		return []string{c.Name, c.Type, boolStr(c.NotNull), orDash(c.Default), orDash(columnIdentityText(c)),
			collation(c), grantsText(c.Privileges), orDash(c.Comment)}
	}
	if table {
		rows = append(rows,
			propsheet.Static("Storage", ""),
			propsheet.Static("Statistics target", ""),
			propsheet.Static("Inherited", ""))
		base := values
		values = func(c *pgmo.Column) []string {
			return append(base(c), c.Storage.String(), statistics(c), inheritedText(c.IsLocal, c.InheritCount))
		}
	}
	block := propsheet.NewStaticBlock(rows...)
	block.BindGrid(grid, func(row int) []string { return values(cols[row]) })

	formRows := []propsheet.Row{
		propsheet.Section("Columns"),
		propsheet.NewGridRow(grid, min(max(len(cols), 3)+4, 14)),
		propsheet.Section("Selected column"),
	}
	for _, r := range rows {
		formRows = append(formRows, r)
	}
	return propsheet.NewForm(formRows...)
}

// orDash is s, or "(none)" when empty.
func orDash(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func pageTableColumns(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "Columns",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			t, err := findTable(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			cols, err := t.Columns(ctx)
			if err != nil {
				return nil, nil, err
			}
			return relationColumnsForm(cols, true), nil, nil
		},
	}
}

// constraintReferencesText is a foreign key's referenced table and columns,
// "(none)" for another kind.
func constraintReferencesText(c *pgmo.Constraint) string {
	if c.Kind != pgmo.ConstraintForeignKey {
		return "(none)"
	}
	cols := slicex.Map(c.ReferencedColumns, pgsql.QuoteIdent)
	return c.ReferencedTable.QualifiedName() + " (" + strings.Join(cols, ", ") + ")"
}

// foreignKeyActionsText is a foreign key's ON UPDATE / ON DELETE / MATCH.
func foreignKeyActionsText(c *pgmo.Constraint) string {
	if c.Kind != pgmo.ConstraintForeignKey {
		return "(none)"
	}
	return "ON UPDATE " + c.OnUpdate.String() + ", ON DELETE " + c.OnDelete.String() + ", MATCH " + c.Match.String()
}

// constraintsForm is the Constraints page: the table's constraints in a grid,
// the selected one's detail below.
func constraintsForm(cons []*pgmo.Constraint) *propsheet.Form {
	headers := []string{"Name", "Type", "Definition"}
	data := slicex.Map(cons, func(c *pgmo.Constraint) []string { return []string{c.Name, c.Kind.String(), c.Definition} })
	grid := controls.NewDataGrid()
	grid.SetData(headers, data)
	grid.SetCellCursor(true)

	rows := []*propsheet.StaticRow{
		propsheet.Static("Name", ""),
		propsheet.Static("Type", ""),
		propsheet.Static("Definition", ""),
		propsheet.Static("Columns", ""),
		propsheet.Static("Index", ""),
		propsheet.Static("References", ""),
		propsheet.Static("Actions", ""),
		propsheet.Static("Deferrable", ""),
		propsheet.Static("Initially deferred", ""),
		propsheet.Static("Validated", ""),
		propsheet.Static("Enforced", ""),
		propsheet.Static("Inherited", ""),
		propsheet.Static("No inherit", ""),
		propsheet.Static("Comment", ""),
	}
	block := propsheet.NewStaticBlock(rows...)
	block.BindGrid(grid, func(row int) []string {
		c := cons[row]
		cols := slicex.Map(c.Columns, pgsql.QuoteIdent)
		return []string{c.Name, c.Kind.String(), c.Definition, orDash(strings.Join(cols, ", ")), orDash(c.Index),
			constraintReferencesText(c), foreignKeyActionsText(c), boolStr(c.Deferrable), boolStr(c.InitiallyDeferred),
			boolStr(c.Validated), boolStr(c.Enforced), inheritedText(c.IsLocal, c.InheritCount), boolStr(c.NoInherit),
			orDash(c.Comment)}
	})
	formRows := []propsheet.Row{
		propsheet.Section("Constraints"),
		propsheet.NewGridRow(grid, min(max(len(cons), 3)+4, 14)),
		propsheet.Section("Selected constraint"),
	}
	for _, r := range rows {
		formRows = append(formRows, r)
	}
	if len(cons) == 0 {
		formRows = append(formRows, propsheet.Note("The table has no constraints."))
	}
	return propsheet.NewForm(formRows...)
}

func pageTableConstraints(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "Constraints",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			t, err := findTable(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			cons, err := t.Constraints(ctx)
			if err != nil {
				return nil, nil, err
			}
			return constraintsForm(cons), nil, nil
		},
	}
}

// tablespaceNames lists the tablespaces a relation can be moved to: every one
// but pg_global, which holds only shared catalogs.
func tablespaceNames(ctx context.Context, sc *db.ServerConn) ([]string, error) {
	all, err := sc.Server.Tablespaces(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return nil, err
	}
	var names []string
	for _, t := range all {
		if t.Name != "pg_global" {
			names = append(names, t.Name)
		}
	}
	return names, nil
}

// storageSpec is what a Storage page reads and writes: a table's, a
// materialized view's or an index's.
type storageSpec struct {
	// what names the object in the page's wording ("table", "index").
	what string
	// size is the Size section's rows, nil for none.
	size []propsheet.Row
	// tablespace is the object's own, "" for the database's default (named
	// by dbTablespace).
	tablespace, dbTablespace string
	// tablespaces are the picker's items (tablespaceNames).
	tablespaces []string
	// partitioned is an object holding no data, whose tablespace is where
	// its partitions' go.
	partitioned bool
	options     []pgmo.ParameterSetting

	setTablespace func(ctx context.Context, tablespace string) error
	setOption     func(ctx context.Context, name, value string) error
	resetOption   func(ctx context.Context, name string) error
	note          string
}

// storageForm builds a Storage page: the size, the tablespace picker and the
// storage parameters in the Parameters list editor. Moving
// the object asks first: the server copies its files under an ACCESS
// EXCLUSIVE lock.
func storageForm(spec storageSpec) (*propsheet.Form, propApply) {
	current := spec.tablespace
	if current == "" {
		current = spec.dbTablespace
	}
	ts := propsheet.SelectPreserving("Tablespace", spec.tablespaces, current, "(database default)")
	lead := append([]propsheet.Row{}, spec.size...)
	lead = append(lead,
		propsheet.Section("Location"),
		ts,
		propsheet.Static("Database default", spec.dbTablespace),
	)
	f, applyOptions := parametersForm(paramsSpec{
		settings: map[string][]pgmo.ParameterSetting{"": spec.options},
		heading:  "Storage parameters",
		lead:     lead,
		set: func(ctx context.Context, _, name string, values ...string) error {
			// One value: no storage parameter is list-quoted (ParameterSetting.Values).
			return spec.setOption(ctx, name, strings.Join(values, ", "))
		},
		reset: func(ctx context.Context, _, name string) error { return spec.resetOption(ctx, name) },
		note:  spec.note,
	})
	f.SetApplyConfirm(func() string {
		if _, ok := ts.ChangedTo(); !ok || spec.partitioned {
			return ""
		}
		return "Moving the " + spec.what + " copies its files to the new tablespace, locking it against reads and writes until done."
	})
	apply := func(ctx context.Context) error {
		if to, ok := ts.ChangedTo(); ok {
			if err := spec.setTablespace(ctx, to); err != nil {
				return err
			}
		}
		return applyOptions(ctx)
	}
	return f, apply
}

// sizeRows are a table's or materialized view's Size section.
func sizeRows(sz pgmo.TableSize, rowEstimate int64) []propsheet.Row {
	return []propsheet.Row{
		propsheet.Section("Size"),
		propsheet.Static("Row estimate", rowEstimateText(rowEstimate)),
		propsheet.Static("Data", core.FormatBytes(sz.Data)),
		propsheet.Static("Indexes", core.FormatBytes(sz.Indexes)),
		propsheet.Static("Total", core.FormatBytes(sz.Total)),
	}
}

// relationStorageNote is the Storage page's note on a table's or materialized
// view's parameters.
const relationStorageNote = "ALTER … SET (…): fillfactor, autovacuum_*, parallel_workers…; a TOAST table's with a toast. prefix " +
	"(toast.autovacuum_enabled). A value is a literal the server parses; removing one restores the default."

func pageTableStorage(sc *db.ServerConn, dbName, schema, name string) propPage {
	return propPage{
		title: "Storage",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			t, err := findTable(ctx, sc, dbName, schema, name)
			if err != nil {
				return nil, nil, err
			}
			sz, err := t.Size(ctx)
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
			ref := sc.Server.DatabaseRef(dbName).TableRef(schema, name)
			size := sizeRows(sz, t.RowEstimate)
			if t.IsPartitioned() {
				size = append(size, propsheet.Note("A partitioned table holds no rows itself: its partitions do, each with its own size."))
			}
			f, apply := storageForm(storageSpec{
				what:          "table",
				size:          size,
				tablespace:    t.Tablespace,
				dbTablespace:  d.Tablespace,
				tablespaces:   names,
				partitioned:   t.IsPartitioned(),
				options:       t.Options,
				setTablespace: func(ctx context.Context, ts string) error { return ref.SetTablespace(ctx, ts) },
				setOption: func(ctx context.Context, n, v string) error {
					return ref.SetOptions(ctx, pgmo.ParameterSetting{Name: n, Value: v})
				},
				resetOption: func(ctx context.Context, n string) error { return ref.ResetOptions(ctx, n) },
				note:        relationStorageNote,
			})
			return ownerGated(sc, f, apply, t.Owner)
		},
	}
}

// tablePrivilegeCatalog is the privileges a GRANT on a table (or view)
// accepts on this server: MAINTAIN is 17 and later.
func tablePrivilegeCatalog(sc *db.ServerConn) []pgmo.Privilege {
	privs := pgmo.SecurableTable.Privileges()
	if sc.Server.Version() < pgmo.PostgreSQL17 {
		privs = slices.DeleteFunc(privs, func(p pgmo.Privilege) bool { return p == pgmo.PrivilegeMaintain })
	}
	return privs
}

// relationACL is what a relation's Privileges page reads of it: columns for the
// grants on them alone, which a REVOKE on the relation takes too.
type relationACL struct {
	owner     string
	grants    []pgmo.PrivilegeGrant
	isDefault bool
	columns   []*pgmo.Column
}

// relationPrivilegesPage is the Privileges page of a table, view or
// materialized view: read gives the relation's owner and ACLs, sec the handle
// GRANT goes through.
func relationPrivilegesPage(sc *db.ServerConn, dbName string, sec pgmo.Securable,
	read func(ctx context.Context) (relationACL, error)) propPage {
	return propPage{
		title: "Privileges",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			acl, err := read(ctx)
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			d := sc.Server.DatabaseRef(dbName)
			f, changes := privilegesForm(roles, tablePrivilegeCatalog(sc), acl.grants, acl.isDefault)
			f.SetApplyConfirm(func() string { return columnRevokeWarning(changes(), acl.columns) })
			apply := applyPrivilegeChanges(changes,
				func(ctx context.Context, c pgmo.PrivilegeChange) error { return d.ApplyPrivileges(ctx, sec, c) })
			return privilegesGated(sc, f, apply, acl.owner, acl.grants)
		},
	}
}

// clusterPrivilegesPage is relationPrivilegesPage for an object of the whole
// cluster, a database or a tablespace: kind names the privileges it accepts,
// and GRANT runs on the server's own connection, not a database's.
func clusterPrivilegesPage(sc *db.ServerConn, kind pgmo.SecurableKind, sec pgmo.Securable,
	read func(ctx context.Context) (owner string, grants []pgmo.PrivilegeGrant, aclDefault bool, err error)) propPage {
	return propPage{
		title: "Privileges",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			owner, grants, aclDefault, err := read(ctx)
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			f, apply := buildPrivilegesForm(roles, kind.Privileges(), grants, aclDefault,
				func(ctx context.Context, c pgmo.PrivilegeChange) error { return sc.Server.ApplyPrivileges(ctx, sec, c) })
			return privilegesGated(sc, f, apply, owner, grants)
		},
	}
}

func pageTablePrivileges(sc *db.ServerConn, dbName, schema, name string) propPage {
	sec := sc.Server.DatabaseRef(dbName).TableRef(schema, name).Securable()
	return relationPrivilegesPage(sc, dbName, sec, func(ctx context.Context) (relationACL, error) {
		t, err := findTable(ctx, sc, dbName, schema, name)
		if err != nil {
			return relationACL{}, err
		}
		cols, err := t.Columns(ctx)
		return relationACL{owner: t.Owner, grants: t.Privileges, isDefault: t.PrivilegesDefault, columns: cols}, err
	})
}

func pageTableComment(sc *db.ServerConn, dbName, schema, name string) propPage {
	return commentPage(sc, func(ctx context.Context) (text, owner string, err error) {
		t, err := findTable(ctx, sc, dbName, schema, name)
		if err != nil {
			return "", "", err
		}
		return t.Comment, t.Owner, nil
	}, func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(dbName).TableRef(schema, name).SetComment(ctx, text)
	})
}

// showTablePropertiesFor opens Table Properties.
func (a *App) showTablePropertiesFor(sc *db.ServerConn, dbName, schema, name string) {
	a.propDialog().showReloadingRights(sc, dbName, "Table Properties", "Table: "+pgsql.QualifiedName(schema, name), "Database: "+dbName,
		func() []propPage { return tablePropPages(sc, dbName, schema, name) },
		nodeData{Type: NodeTable, DBName: dbName, Schema: schema, Name: name}.key(),
		NodeTables, NodeSystemTables, NodePartitions)
}
