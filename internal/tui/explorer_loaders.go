package tui

import (
	"context"
	"errors"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
)

// explorer_loaders.go is the registry tying a NodeType to the loader of its
// children, and the machinery every loader shares (gossms's
// explorer_loaders.go). The loaders themselves are in explorer_server.go
// (cluster scope), explorer_objects.go (one database's objects) and
// explorer_relations.go (a table's, view's… parts), what uses an
// object in explorer_dependencies.go, replication's in explorer_replication.go, pg_cron's in explorer_cron.go.

// errNotConnected is returned by fetchChildren when a node's connection has
// already been closed (or was never resolved) by the time its children are
// fetched.
var errNotConnected = errors.New("not connected")

// loaderCtx is what every childLoader needs to build child nodes: the
// cancellable, timeout-bound context for its pgmo calls, and the connection
// to make them on.
type loaderCtx struct {
	ctx context.Context
	sc  *db.ServerConn
}

// node builds a child explorerNode bound to the same connection as the
// loader. id and parent are assigned later, on the UI goroutine, by
// ObjectExplorer.SetChildren.
func (l loaderCtx) node(label string, t NodeType, schema, name, dbName string) *explorerNode {
	return &explorerNode{
		label: label,
		data:  nodeData{Type: t, Schema: schema, Name: name, DBName: dbName, conn: l.sc},
	}
}

// folder builds a folder node of type t, labelled with its kind's name.
func (l loaderCtx) folder(t NodeType, dbName string) *explorerNode {
	return l.node(nodeTypeName(t), t, "", "", dbName)
}

// folders builds one folder node per type, in order.
func (l loaderCtx) folders(dbName string, types ...NodeType) []*explorerNode {
	return slicex.Map(types, func(t NodeType) *explorerNode { return l.folder(t, dbName) })
}

// database is the handle every database-scope loader reads through: a Ref,
// lookup-free, so a folder's listing is one round trip on the database's own
// pool (opened on first use, D13), not a pg_database read first.
func (l loaderCtx) database(name string) *pgmo.Database {
	return l.sc.Server.DatabaseRef(name)
}

// childLoader fetches the children of one explorer node.
type childLoader func(l loaderCtx, node *explorerNode) ([]*explorerNode, error)

// childLoaders maps every expandable NodeType to the function that fetches
// its children. A NodeType with no entry (a leaf, or NodeLoading/NodeError)
// yields no children; TestEveryExpandableTypeHasALoader keeps the two in step.
var childLoaders = map[NodeType]childLoader{
	NodeServer:            loadServerChildren,
	NodeDatabases:         databasesLoader(false),
	NodeTemplateDatabases: databasesLoader(true),
	NodeRoles:             loadRolesChildren,
	NodeLoginRoles:        rolesLoader(NodeLoginRoles),
	NodeGroupRoles:        rolesLoader(NodeGroupRoles),
	NodeSystemRoles:       rolesLoader(NodeSystemRoles),
	NodeTablespaces:       loadTablespacesChildren,
	NodeSettings:          loadSettingsChildren,
	NodeReplication:       loadReplicationChildren,
	NodeReplicationSlots:  loadReplicationSlotsChildren,
	NodeCron:              loadCronChildren,
	NodeCronJobs:          loadCronJobsChildren,

	NodeDatabase:            loadDatabaseChildren,
	NodeSchemas:             schemasLoader(false),
	NodeSystemSchemas:       schemasLoader(true),
	NodeTables:              tablesLoader(false),
	NodeSystemTables:        tablesLoader(true),
	NodeViews:               viewsLoader(false),
	NodeSystemViews:         viewsLoader(true),
	NodeMaterializedViews:   loadMaterializedViewsChildren,
	NodeForeignTables:       loadForeignTablesChildren,
	NodeFunctions:           functionsLoader(false),
	NodeSystemFunctions:     functionsLoader(true),
	NodeFunction:            loadUsedByFolder,
	NodeProcedures:          loadProceduresChildren,
	NodeProcedure:           loadUsedByFolder,
	NodeAggregates:          aggregatesLoader(false),
	NodeSystemAggregates:    aggregatesLoader(true),
	NodeAggregate:           loadUsedByFolder,
	NodeSequences:           loadSequencesChildren,
	NodeSequence:            loadUsedByFolder,
	NodeDataTypes:           typesLoader(false),
	NodeSystemDataTypes:     typesLoader(true),
	NodeDataType:            loadUsedByFolder,
	NodeDomains:             domainsLoader(false),
	NodeSystemDomains:       domainsLoader(true),
	NodeDomain:              loadUsedByFolder,
	NodeExtensions:          loadExtensionsChildren,
	NodeEventTriggers:       loadEventTriggersChildren,
	NodeForeignDataWrappers: loadForeignDataWrappersChildren,
	NodeForeignDataWrapper:  loadForeignDataWrapperChildren,
	NodeForeignServers:      loadForeignServersChildren,
	NodeForeignServer:       loadForeignServerChildren,
	NodeUserMappings:        loadUserMappingsChildren,
	NodePublications:        loadPublicationsChildren,
	NodeSubscriptions:       loadSubscriptionsChildren,

	NodeTable:            loadRelationChildren,
	NodeView:             loadRelationChildren,
	NodeMaterializedView: loadRelationChildren,
	NodeForeignTable:     loadRelationChildren,
	NodeColumns:          loadColumnsChildren,
	NodeConstraints:      loadConstraintsChildren,
	NodeIndexes:          loadIndexesChildren,
	NodeTriggers:         loadTriggersChildren,
	NodePolicies:         loadPoliciesChildren,
	NodePartitions:       loadPartitionsChildren,
	NodeRules:            loadRulesChildren,
	NodeStatistics:       loadStatisticsChildren,
	NodeUsedBy:           loadUsedByChildren,
}

// fetchChildren looks up and runs the loader for node.data.Type. Runs on a
// background goroutine (see App.loadChildren): it must not touch
// ObjectExplorer's ID allocation or map state.
func (a *App) fetchChildren(ctx context.Context, node *explorerNode) []*explorerNode {
	sc := resolveConn(node)
	if sc == nil || !sc.IsOpen() {
		return []*explorerNode{errExplorerNode(errNotConnected)}
	}
	loader, ok := childLoaders[node.data.Type]
	if !ok {
		return nil
	}
	children, err := loader(loaderCtx{ctx: ctx, sc: sc}, node)
	if err != nil {
		a.logStatus("fetchChildren [%s]: %v", nodeTypeName(node.data.Type), err)
		return []*explorerNode{errExplorerNode(err)}
	}
	a.restoreFilters(sc, children)
	return children
}

// listChildren runs a pgmo collection fetch and maps each item to an
// explorerNode via toNode, the shape every listing loader shares: fetch a
// collection, fail together or map every element. toNode returning nil
// leaves the item out.
func listChildren[T any](fetch func() ([]T, error), toNode func(T) *explorerNode) ([]*explorerNode, error) {
	items, err := fetch()
	if err != nil {
		return nil, err
	}
	out := make([]*explorerNode, 0, len(items))
	for _, it := range items {
		if n := toNode(it); n != nil {
			out = append(out, n)
		}
	}
	return out, nil
}

// errExplorerNode builds an error note. It carries no id; the id is assigned
// later by ObjectExplorer.SetChildren on the UI goroutine.
//
// A permission refusal is rendered as the server's own sentence
// (displayError).
func errExplorerNode(err error) *explorerNode {
	return &explorerNode{label: displayError(err).Error(), data: nodeData{Type: NodeError}}
}
