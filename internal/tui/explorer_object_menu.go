package tui

import (
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/controls"
)

// explorer_object_menu.go is the Rename / Move to Schema / Delete menu group
// (gossms ffa8e8b6afc7, explorer_object_menu.go and explorer_object_rights.go):
// which items a node offers, what withholds each — the object's own state
// first, then the gate — and the names the dialogs say. The table the actions
// come from is explorer_object_ops.go.

// objectAction is one of the three writes, for the gate's question.
type objectAction int

const (
	actionDelete objectAction = iota
	actionRename
	actionMove
)

// objectDataName is the object's name as the dialogs say it, in SQL's own
// form so a quoted name reads as one (app."Order"): schema-qualified where
// it has a schema, a part after its relation's name. Not the node's label,
// which carries decoration ("idx (btree, Unique)").
func objectDataName(n nodeData) string {
	switch n.Type {
	case NodeColumn, NodeConstraint, NodeTrigger, NodePolicy, NodeRule:
		return pgsql.QualifiedName(n.Schema, n.Table) + "." + pgsql.QuoteIdent(n.Name)
	case NodeFunction, NodeProcedure, NodeAggregate:
		return pgsql.QualifiedName(n.Schema, n.Name) + "(" + n.Args + ")"
	case NodeUserMapping:
		return userMappingSignature(n)
	}
	if n.Schema != "" {
		return pgsql.QualifiedName(n.Schema, n.Name)
	}
	return pgsql.QuoteIdent(n.Name)
}

// objectWithheld is why an action is withheld from n whatever the role holds,
// "" when it is not: the object's state, not a right. Asked before the gate,
// whose note would otherwise send the user after a privilege that cannot help.
//
//   - A system object, or a predefined role: pgmo reads it as one (D-rule:
//     never a name test here). The server refuses most of these; the rest
//     (renaming information_schema) break the server's own users.
//   - An extension's member: DROP refuses it ("extension x requires it"),
//     and a rename or move leaves the extension's scripts naming what is no
//     longer there. The extension is what is dropped or updated.
//   - A template database: DROP DATABASE refuses one, and renaming
//     template1 breaks every CREATE DATABASE naming no template. Is Template
//     in Database Properties clears it first.
//   - The database pgMS's connection is on: pgmo refuses both (it cannot
//     close its own session); connect to another to do this.
//   - The connected role: the server refuses both ("current user cannot be
//     renamed").
func objectWithheld(sc *db.ServerConn, n nodeData, act objectAction) string {
	switch {
	case act == actionDelete && n.NoDelete != "":
		return n.NoDelete
	case act == actionRename && n.NoRename != "":
		return n.NoRename
	case act == actionMove && n.NoMove != "":
		return n.NoMove
	case n.System && (n.Type == NodeLoginRole || n.Type == NodeGroupRole):
		return "a predefined role"
	case n.System:
		return "a system object"
	case n.Extension != "":
		return "a member of extension " + n.Extension
	case n.Type == NodeDatabase && n.Template:
		if act == actionDelete {
			return "a template — clear Is Template in its Properties first"
		}
		return "a template database"
	case n.Type == NodeDatabase && sc != nil && sc.Server != nil && sc.Server.CurrentDatabase() == n.Name:
		return "pgMS is connected to it"
	case n.Type == NodeLoginRole || n.Type == NodeGroupRole:
		if c := gate.FactsOf(sc).Caps; c.Probed() && c.Role == n.Name {
			return "the connected role"
		}
	}
	return ""
}

// droppedBySchemaOwner are the node types whose object is in a schema, which the
// schema's owner may drop too. A table's column, constraint, trigger, policy or
// rule is the table's owner's alone.
var droppedBySchemaOwner = map[NodeType]bool{
	NodeTable: true, NodeView: true, NodeMaterializedView: true, NodeForeignTable: true, NodeIndex: true,
	NodeFunction: true, NodeProcedure: true, NodeAggregate: true, NodeSequence: true, NodeDataType: true,
	NodeDomain: true, NodeStatistic: true,
}

// namedInSchema reports whether t's statements name an object in a schema, and so
// need USAGE on it: the object itself, or the relation a part is on. An
// extension's schema is not one: ALTER and DROP EXTENSION name the extension alone.
func namedInSchema(t NodeType) bool {
	switch t {
	case NodeColumn, NodeConstraint, NodeTrigger, NodePolicy, NodeRule:
		return true
	}
	return droppedBySchemaOwner[t]
}

// renameNeedsCreate reports whether renaming a t needs CREATE on its schema: the
// server checks it for a relation, routine or statistics object, not for a type,
// a domain or a relation's part.
func renameNeedsCreate(t NodeType) bool {
	return droppedBySchemaOwner[t] && t != NodeDataType && t != NodeDomain
}

// readSchemas fills in SchemaOwner and SchemaGrants on the nodes of database
// dbName whose menus turn on them: Delete, on an object whose owner's
// privileges the connected role does not hold; Delete, Rename, Move and
// Maintenance on any, unless the role may use every schema and the type's rename
// needs no more. Not on another
// owner's relation's part, which ownership alone withholds. One read, and none
// for a superuser. A read that fails leaves both unknown, and the actions offered.
func (l loaderCtx) readSchemas(dbName string, nodes []*explorerNode) {
	f := gate.FactsOf(l.sc)
	everySchema := gate.RightsAllow(f, gate.Target{SchemaGrants: []pgmo.PrivilegeGrant{}}, gate.SchemaUsageRights()...)
	createsAnywhere := gate.RightsAllow(f, gate.Target{SchemaGrants: []pgmo.PrivilegeGrant{}}, gate.InSchemaRenameRights()...)
	var asked []*explorerNode
	for _, n := range nodes {
		d := &n.data
		if d.System || !namedInSchema(d.Type) {
			continue
		}
		held := gate.RightsAllow(f, gate.Target{Owner: d.Owner}, gate.Ownership)
		usable := everySchema && (createsAnywhere || !renameNeedsCreate(d.Type))
		if held && !usable || !held && droppedBySchemaOwner[d.Type] {
			asked = append(asked, n)
		}
	}
	if len(asked) == 0 {
		return
	}
	schemas, err := l.database(dbName).Schemas(l.ctx, pgmo.ObjectFilter{})
	if err != nil {
		return
	}
	byName := make(map[string]*pgmo.Schema, len(schemas))
	for _, s := range schemas {
		byName[s.Name] = s
	}
	for _, n := range asked {
		if s := byName[n.data.Schema]; s != nil {
			n.data.SchemaOwner, n.data.SchemaGrants = s.Owner, schemaGrants(s)
		}
	}
}

// schemaGrants is s's ACL as gate.Target.SchemaGrants takes it: never nil,
// which there is an ACL not read.
func schemaGrants(s *pgmo.Schema) []pgmo.PrivilegeGrant {
	if s.Privileges == nil {
		return []pgmo.PrivilegeGrant{}
	}
	return s.Privileges
}

// objectGate is the gate's question for act on n: the target and the right
// groups, every group passing (gate.AllowsAll), each any-of. Checked live on
// pg15 and pg18 (docs/db-rules.md § Permission gating).
func objectGate(n nodeData, act objectAction) (gate.Target, [][]gate.Right) {
	t := gate.Target{Owner: n.Owner, RelationOwner: n.RelationOwner, SchemaOwner: n.SchemaOwner,
		SchemaGrants: n.SchemaGrants, Database: n.DBName}
	switch {
	case n.Type == NodeLoginRole || n.Type == NodeGroupRole:
		t = gate.Target{Role: n.Name, RoleSuperuser: n.Superuser, RoleReplication: n.Replication}
		return t, [][]gate.Right{gate.RoleDropRights()}
	case n.Type == NodeStatistic && act == actionDelete:
		return t, [][]gate.Right{gate.StatisticsDropRights(), gate.SchemaUsageRights()}
	case droppedBySchemaOwner[n.Type] && act == actionDelete:
		return t, [][]gate.Right{gate.InSchemaDropRights(), gate.SchemaUsageRights()}
	case renameNeedsCreate(n.Type) && act == actionRename:
		return t, [][]gate.Right{gate.DropRights(), gate.SchemaUsageRights(), gate.InSchemaRenameRights()}
	case namedInSchema(n.Type):
		return t, [][]gate.Right{gate.DropRights(), gate.SchemaUsageRights()}
	case n.Type == NodeUserMapping:
		t.Role, t.Grants = n.Name, n.Grants
		return t, gate.UserMappingDropRights()
	case n.Type == NodeSchema && act == actionRename:
		return t, gate.SchemaRenameRights()
	case n.Type == NodeDatabase && act == actionRename:
		return t, gate.DatabaseRenameRights()
	}
	return t, [][]gate.Right{gate.DropRights()}
}

// gatedObjectItem is item for act on n: withheld with a note when the object's
// state forbids it (objectWithheld), else gated on the rights objectGate
// names, the note the first missing group's.
func gatedObjectItem(item controls.MenuItem, sc *db.ServerConn, n nodeData, act objectAction) controls.MenuItem {
	if why := objectWithheld(sc, n, act); why != "" {
		item.Enabled = func() bool { return false }
		item.Note = why
		return item
	}
	t, groups := objectGate(n, act)
	return gate.ItemAll(item, sc, t, groups...)
}

// objectOpsMenuItems is the Rename / Move to Schema / Delete group a node
// offers, or nil. Every item a node's type has is shown, a withheld one
// greyed with its reason, as gossms: an item that vanished would read as the
// node having none.
func (a *App) objectOpsMenuItems(node *explorerNode) []controls.MenuItem {
	d := node.data
	op := objectOpFor(d)
	if op == nil {
		return nil
	}
	sc := resolveConn(node)
	var items []controls.MenuItem
	if op.rename != nil {
		items = append(items, gatedObjectItem(controls.MenuItem{Label: "Rename...",
			Action: func() { a.renameObject(node) }}, sc, d, actionRename))
	}
	if op.move != nil {
		items = append(items, gatedObjectItem(controls.MenuItem{Label: "Move to Schema...",
			Action: func() { a.moveObjectToSchema(node) }}, sc, d, actionMove))
	}
	if op.drop != nil {
		items = append(items, gatedObjectItem(controls.MenuItem{Label: "Delete...",
			Action: func() { a.deleteObject(node) }}, sc, d, actionDelete))
	}
	return items
}

// objectAllowed reports whether act on n may run: not withheld by its state,
// and the gate offering it. What the flows re-check before they write, since a
// menu item is only the first of two guards.
func objectAllowed(sc *db.ServerConn, n nodeData, act objectAction) bool {
	if objectWithheld(sc, n, act) != "" {
		return false
	}
	t, groups := objectGate(n, act)
	return gate.AllowsAll(gate.FactsOf(sc), t, groups...)
}
