package tui

import (
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/controls"
)

// explorer_new_menu.go is the New <object>... item a folder offers (P8.7b,
// gossms ffa8e8b6afc7's per-folder menus): which folder opens which New
// dialog, and the gate on it. The item opens the menu, above the Filter pair
// and Refresh, as gossms's folderMenu has it (New Query leads:
// contextMenuItemsForNode).

// newObjectEntry is one folder type's New item: its label, the dialog it
// opens, and the rights the gate asks (none: offered, the dialog refusing
// what it alone can tell) of a target holding the folder's database and,
// on a relation's folder, the relation's owner. An entry with sub is a
// cascade (New Type ▸), each sub-entry an item with its own show.
type newObjectEntry struct {
	label  string
	show   func(a *App, node *explorerNode)
	rights []gate.Right
	sub    []newObjectEntry
}

// typeEntries are New Type ▸'s items, one per kind.
func typeEntries() []newObjectEntry {
	return slicex.Map(ntypeKinds, func(k ntypeKind) newObjectEntry {
		return newObjectEntry{label: k.label, show: func(a *App, n *explorerNode) { a.showNewTypeDialog(n, k) }}
	})
}

// newObjectEntries are the folders with a New item. A schema group of
// Sequences offers New Sequence too, starting at its schema
// (newObjectEntryFor).
var newObjectEntries = map[NodeType]newObjectEntry{
	NodeServer:      {label: "New Database...", show: (*App).showNewDatabaseDialog, rights: gate.DatabaseCreateRights()},
	NodeDatabases:   {label: "New Database...", show: (*App).showNewDatabaseDialog, rights: gate.DatabaseCreateRights()},
	NodeSchemas:     {label: "New Schema...", show: (*App).showNewSchemaDialog, rights: gate.SchemaCreateRights()},
	NodeExtensions:  {label: "New Extension...", show: (*App).showNewExtensionDialog, rights: gate.SchemaCreateRights()},
	NodeRoles:       {label: "New Role...", show: (*App).showNewRoleDialog, rights: gate.RoleCreateRights()},
	NodeLoginRoles:  {label: "New Role...", show: (*App).showNewRoleDialog, rights: gate.RoleCreateRights()},
	NodeGroupRoles:  {label: "New Role...", show: (*App).showNewRoleDialog, rights: gate.RoleCreateRights()},
	NodeTablespaces: {label: "New Tablespace...", show: (*App).showNewTablespaceDialog, rights: gate.TablespaceCreateRights()},
	// CREATE on the schema picked: no schema's ACL is at hand here, so the
	// dialog refuses one the role may not create in. A routine's language,
	// a trigger's TRIGGER on its relation: the same.
	NodeSequences:         {label: "New Sequence...", show: (*App).showNewSequenceDialog},
	NodeTables:            {label: "New Table...", show: (*App).showNewTableDialog},
	NodeViews:             {label: "New View...", show: (*App).showNewViewDialog},
	NodeMaterializedViews: {label: "New Materialized View...", show: (*App).showNewMatviewDialog},
	NodeFunctions:         {label: "New Function...", show: (*App).showNewFunctionDialog},
	NodeProcedures:        {label: "New Procedure...", show: (*App).showNewProcedureDialog},
	NodeDataTypes:         {label: "New Type", sub: typeEntries()},
	NodeDomains:           {label: "New Domain...", show: (*App).showNewDomainDialog},
	// A relation's folders (P8.7c): the folder carries the relation's owner.
	NodeIndexes:       {label: "New Index...", show: (*App).showNewIndexDialog, rights: gate.IndexCreateRights()},
	NodeTriggers:      {label: "New Trigger...", show: (*App).showNewTriggerDialog},
	NodePolicies:      {label: "New Policy...", show: (*App).showNewPolicyDialog, rights: gate.PolicyCreateRights()},
	NodeEventTriggers: {label: "New Event Trigger...", show: (*App).showNewEventTriggerDialog, rights: gate.EventTriggerCreateRights()},
}

// newObjectEntryFor is d's New entry, if it has one. A system relation's
// folders have none: nothing is created in a system schema.
func newObjectEntryFor(d nodeData) (newObjectEntry, bool) {
	t := d.Type
	if t == NodeSchemaGroup {
		// Its folder's entry; a group's GroupOf is always a grouped folder
		// (zero, NodeServer, never is).
		if !groupedFolderTypes[d.GroupOf] {
			return newObjectEntry{}, false
		}
		t = d.GroupOf
	}
	if d.Relation != NodeServer && d.System {
		return newObjectEntry{}, false
	}
	e, ok := newObjectEntries[t]
	return e, ok
}

// newObjectTarget is what the gate asks of node's New item: its database
// and, on a relation's folder, the relation's owner.
func newObjectTarget(node *explorerNode) gate.Target {
	return gate.Target{Database: node.data.DBName, Owner: node.data.Owner}
}

// newObjectMenuItems is node's New item (or cascade), gated, or nil.
func (a *App) newObjectMenuItems(node *explorerNode) []controls.MenuItem {
	e, ok := newObjectEntryFor(node.data)
	if !ok {
		return nil
	}
	sc := resolveConn(node)
	t := newObjectTarget(node)
	item := func(e newObjectEntry) controls.MenuItem {
		return gate.Item(controls.MenuItem{Label: e.label, Action: func() { a.showNewObject(node, e) }}, sc, t, e.rights...)
	}
	if e.sub == nil {
		return []controls.MenuItem{item(e)}
	}
	sub := make([]controls.MenuItem, len(e.sub))
	for i, s := range e.sub {
		s.rights = e.rights
		sub[i] = item(s)
	}
	return []controls.MenuItem{gate.Item(controls.MenuItem{Label: e.label, Sub: sub}, sc, t, e.rights...)}
}

// showNewObject opens e's dialog for node, the gate asked again: a menu item
// is the first of two guards.
func (a *App) showNewObject(node *explorerNode, e newObjectEntry) {
	sc := resolveConn(node)
	t := newObjectTarget(node)
	if !gate.Allows(sc, t, e.rights...) {
		a.setStatus(strings.TrimSuffix(e.label, "...") + ": " + gate.RequiresText(gate.FactsOf(sc), t, e.rights...))
		return
	}
	e.show(a, node)
}
