package tui

import (
	"context"
	"strconv"

	"github.com/radix29/pgmo/pgsql"
	dbconn "github.com/radix29/pgms/internal/db"
)

// detail_browser_schema.go is the composite Schema Details (gossms's
// detail_browser_schema.go at cb04cc4b): a schema's record above its Tables,
// Views, Procedures, Functions and Privileges tabs. The schema stays a leaf
// in the tree; the tabs exist only in Details, each its database's folder
// listed as that folder's own Details would, narrowed to the schema. A
// system schema's tabs are the System folders, where its objects are listed.
// gossms's Permissions tab is Privileges here, the schema's ACL.

// schemaDetailFolders are a schema's tabs, in gossms's order: the folder
// listed for a user schema and for a system one.
var schemaDetailFolders = []struct {
	label        string
	user, system NodeType
}{
	{"Tables", NodeTables, NodeSystemTables},
	{"Views", NodeViews, NodeSystemViews},
	{"Procedures", NodeProcedures, NodeProcedures},
	{"Functions", NodeFunctions, NodeSystemFunctions},
	{"Privileges", NodeSchemaPrivileges, NodeSchemaPrivileges},
}

// schemaSummaryRows is the schema's record above the tabs: gossms's Name,
// Schema ID, Owner and Is System, the ID being the OID, then what a
// PostgreSQL schema adds. Called off the UI goroutine with a snapshot.
func schemaSummaryRows(ctx context.Context, sc *dbconn.ServerConn, node *explorerNode) ([][]string, error) {
	n := node.data
	rows := [][]string{{"Name", n.Name}}
	s, err := sc.Server.DatabaseRef(n.DBName).SchemaByName(ctx, n.Name)
	if err != nil {
		return append(rows, []string{"Status", displayError(err).Error()}), err
	}
	rows = append(rows,
		[]string{"OID", strconv.FormatUint(uint64(s.OID), 10)},
		[]string{"Owner", s.Owner},
		[]string{"Is System", boolStr(s.IsSystem)})
	if s.Extension != "" {
		rows = append(rows, []string{"Extension", s.Extension})
	}
	return append(rows, []string{"Comment", orNone(oneLine(s.Comment))}), nil
}

// schemaFolderDetails is the schema's tabs, one Name row each, the rows'
// objects the folders: each carries the schema in Schema, which tells it
// from the database's own folder of the type.
func schemaFolderDetails(_ loaderCtx, node *explorerNode) *detailResult {
	r := &detailResult{cols: []string{"Name"}}
	for _, f := range schemaDetailFolders {
		t := f.user
		if node.data.System {
			t = f.system
		}
		r.rows = append(r.rows, []string{f.label})
		r.objs = append(r.objs, nodeData{Type: t, DBName: node.data.DBName, Schema: node.data.Name})
	}
	return r
}

// isSchemaDetailFolder reports one of a schema's tabs: the tree has nothing
// under a schema.
func isSchemaDetailFolder(n *explorerNode) bool {
	return n != nil && n.Parent != nil && n.Parent.data.Type == NodeSchema
}

// schemaDetailTreeFolder is the database folder a schema's tab narrows.
func schemaDetailTreeFolder(d nodeData) nodeData {
	return nodeData{Type: d.Type, DBName: d.DBName}
}

// schemaDetailDependsOn reports whether a change to source stales the
// schema tab n: a folder of its family in its database, any schema's, or
// an object of the family in its schema.
func schemaDetailDependsOn(n *explorerNode, source nodeData) bool {
	switch source.Type {
	case NodeLoginRoles, NodeGroupRoles, NodeSystemRoles, NodeLoginRole, NodeGroupRole:
		// Catalog rows contain resolved owner, grantee and grantor names.
		return n.data.Type == NodeSchema || isSchemaDetailFolder(n)
	}
	if !isSchemaDetailFolder(n) || n.data.DBName != source.DBName ||
		source.Schema != "" && n.data.Schema != source.Schema {
		return false
	}
	if source.Type == NodeDatabase {
		return n.data.Type == NodeTables || n.data.Type == NodeSystemTables
	}
	typ := source.Type
	if typ == NodeSchemaGroup {
		typ = source.GroupOf
	}
	if source.Relation == NodeTable {
		switch typ {
		case NodeColumns, NodeColumn, NodeIndexes, NodeIndex, NodeConstraints, NodeConstraint:
			typ = NodeTable
		}
	}
	family := func(t NodeType) NodeType {
		switch t {
		case NodeTables, NodeSystemTables, NodeTable:
			return NodeTables
		case NodeViews, NodeSystemViews, NodeView:
			return NodeViews
		case NodeFunctions, NodeSystemFunctions, NodeFunction:
			return NodeFunctions
		case NodeProcedures, NodeProcedure:
			return NodeProcedures
		}
		return NodeServer
	}
	f := family(typ)
	return f != NodeServer && family(n.data.Type) == f
}

// schemaFolderContents lists a schema's tab: the privileges from the
// schema's ACL, else its folder's listing narrowed to the schema by a
// Schema filter, so the server returns only the schema's objects and their
// sizes. folder is a snapshot.
func schemaFolderContents(ctx context.Context, sc *dbconn.ServerConn, folder *explorerNode) *detailResult {
	schema := folder.data.Schema
	if folder.data.Type == NodeSchemaPrivileges {
		return schemaPrivileges(ctx, sc, folder.data.DBName, schema)
	}
	listing := folder.snapshot()
	listing.data.Schema = ""
	listing.data.Filter = &nodeFilter{criteria: []filterCriterion{{
		prop: filterProp{id: fpSchema, name: "Schema"}, op: opEquals, value: pgsql.QuoteIdent(schema),
	}}}
	r := folderDetails(loaderCtx{ctx: ctx, sc: sc}, listing)
	if r.err == nil {
		// The System sub-folder's row has no schema, and goes.
		r.rows, r.objs = rowsInSchema(r.rows, r.objs, schema)
	}
	return r
}

// schemaPrivilegeColumns are the Privileges tab's: one row per privilege
// per grantee and grantor, PUBLIC named as GRANT names it.
var schemaPrivilegeColumns = []string{"Grantee", "Privilege", "Grantor", "Grantable"}

// schemaPrivileges is the Privileges tab: the schema's ACL, its owner's
// defaults when no GRANT or REVOKE has set one.
func schemaPrivileges(ctx context.Context, sc *dbconn.ServerConn, dbName, schema string) *detailResult {
	s, err := sc.Server.DatabaseRef(dbName).SchemaByName(ctx, schema)
	if err != nil {
		return &detailResult{err: err}
	}
	rows := make([][]string, 0, len(s.Privileges))
	for _, g := range s.Privileges {
		grantee := g.Grantee
		if g.IsPublic() {
			grantee = "PUBLIC"
		}
		rows = append(rows, []string{grantee, string(g.Privilege), g.Grantor, boolStr(g.Grantable)})
	}
	return &detailResult{cols: schemaPrivilegeColumns, rows: rows}
}
