package tui

import (
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
)

// NodeType identifies what kind of PostgreSQL object, or which folder, an
// Object Explorer node stands for. Application data; the generic tree
// rendering and navigation live in tuikit's controls.TreeView and TreeModel.
//
// The layout is goSSMS's (D13, P8.1): one server node, Databases, and under
// each database a folder per object family listing schema.name, with the
// system objects in a "System …" folder first, as SSMS's System Tables.
type NodeType int

const (
	NodeServer NodeType = iota
	NodeDatabases
	// NodeTemplateDatabases holds the databases with datistemplate set
	// (template0, template1, and any the user marked): SSMS's System
	// Databases folder, the clones-only ones kept out of the way.
	NodeTemplateDatabases
	NodeDatabase
	NodeSchemas
	NodeSystemSchemas
	NodeSchema
	NodeTables
	NodeSystemTables
	NodeTable
	NodeViews
	NodeSystemViews
	NodeView
	NodeMaterializedViews
	NodeMaterializedView
	NodeForeignTables
	NodeForeignTable
	NodeFunctions
	NodeSystemFunctions
	NodeFunction
	NodeProcedures
	NodeProcedure
	NodeAggregates
	NodeSystemAggregates
	NodeAggregate
	NodeSequences
	NodeSequence
	// NodeDataTypes, NodeSystemDataTypes and NodeDataType are the Types
	// folders and a type: "Type" would collide with NodeType itself.
	NodeDataTypes
	NodeSystemDataTypes
	NodeDataType
	NodeDomains
	NodeSystemDomains
	NodeDomain
	NodeExtensions
	NodeExtension
	NodeEventTriggers
	NodeEventTrigger
	NodeForeignDataWrappers
	NodeForeignDataWrapper
	// A wrapper's Foreign Servers folder and a server's User Mappings
	// folder (pgAdmin's nesting): each folder carries its wrapper's or
	// server's name in Name, the User Mappings folder its server's owner in
	// Owner and ACL in Grants. A user mapping has no name: Name is its role, "" for PUBLIC,
	// and Table its server's name, so two servers' mappings of one role
	// differ in nodeKey.
	NodeForeignServers
	NodeForeignServer
	NodeUserMappings
	NodeUserMapping
	// NodePublications and NodeSubscriptions are a database's logical
	// replication (P14.3): its publications, and the subscriptions it
	// applies changes in (pg_subscription is shared; subdbid says whose).
	NodePublications
	NodePublication
	NodeSubscriptions
	NodeSubscription
	NodeRoles
	NodeLoginRoles
	NodeGroupRoles
	// NodeSystemRoles is the predefined roles (pg_monitor, pg_read_all_data,
	// …), under Group Roles: none can log in.
	NodeSystemRoles
	NodeLoginRole
	NodeGroupRole
	NodeTablespaces
	NodeTablespace
	NodeSettings
	NodeSetting
	// NodeReplication is the server's Replication folder (P14.3), as gossms
	// hangs its after Server Objects; NodeReplicationSlots lists the
	// cluster's slots, physical and logical. Read only.
	NodeReplication
	NodeReplicationSlots
	NodeReplicationSlot
	// NodeCron is the server's pg_cron folder (P14.5), gossms's SQL Server
	// Agent, listed only where the extension is installed; its DBName is
	// the database pg_cron lives in. NodeCronJobs lists the jobs, a
	// NodeCronJob's Name its job id (a job's name is optional and unique
	// per user only); NodeCronJobHistory is the runs, a leaf whose Details
	// list them, as gossms's Job History.
	NodeCron
	NodeCronJobs
	NodeCronJob
	NodeCronJobHistory

	// A relation's folders (P8.2): under a table, view, materialized view or
	// foreign table, each listing one kind of its parts. The folder carries
	// the relation's Schema and Name, and its Relation; a part carries the
	// relation's name in Table.
	NodeColumns
	NodeColumn
	NodeConstraints
	NodeConstraint
	NodeIndexes
	NodeIndex
	NodeTriggers
	NodeTrigger
	NodePolicies
	NodePolicy
	// NodePartitions is a partitioned table's partitions: NodeTable nodes (a
	// foreign partition NodeForeignTable), each a table in its own right.
	NodePartitions
	NodeRules
	NodeRule
	NodeStatistics
	NodeStatistic
	// NodeUsedBy is the folder of what depends on an object
	// (explorer_dependencies.go), which its Relation names the type of;
	// a NodeUsedByObject refers to one such object, a read-only leaf.
	NodeUsedBy
	NodeUsedByObject

	// NodeSchemaGroup is one schema's bucket under a folder in Group by
	// Schema (P8.3, explorer_group_schema.go): no loader, its children are
	// the folder's objects in that schema, re-parented. Schema is the schema
	// and GroupOf the folder type it groups (groupedFolderTypes).
	NodeSchemaGroup

	// A role's Details pages after General (detail_browser_principal.go,
	// gossms's NodeRoleMembers…): never in the tree, each the hidden folder
	// node one page caches its rows under. Name is the role's.
	NodeRoleMembers
	NodeRoleMemberOf
	NodeRolePrivileges
	NodeRoleOwnership

	// NodeSchemaPrivileges is a schema's Privileges tab in Details
	// (detail_browser_schema.go, gossms's NodeSchemaPermissions): never in
	// the tree. Schema is the schema's.
	NodeSchemaPrivileges

	NodeLoading
	NodeError

	// nodeTypeCount is the number of NodeTypes, for tests that must cover every
	// one (a hand-written list silently misses a new type; 0..nodeTypeCount
	// can't). Keep it last.
	nodeTypeCount
)

// nodeData is the PostgreSQL payload of an explorerNode. Name is the object's
// bare, schema-free name as stored; never recover it by slicing the label,
// which is presentation only.
type nodeData struct {
	Type   NodeType
	Schema string
	Name   string
	// Args is a routine's input argument types as DDL writes them
	// (pgmo.RoutineIdentity.ArgumentTypeNames, comma-joined): with Schema and
	// Name, what tells one overload from another, so it is in nodeKey.
	Args string
	// ArgTypes is the same argument types as OIDs
	// (pgmo.RoutineIdentity.ArgumentTypes), never nil on a routine: the
	// overload Script As names exactly (scripting.Target.Args), empty for a
	// routine with none. Not in nodeKey; Args already tells overloads apart.
	ArgTypes []pgmo.OID
	// DBName is the database every node at or below a NodeDatabase belongs
	// to; "" at server scope. Each database is read through its own pool.
	DBName string

	// Relation is, on a relation's folder (Columns, Indexes…) and on its
	// parts, the type of the relation they belong to: NodeTable, NodeView,
	// NodeMaterializedView or NodeForeignTable; on a Used by folder, its
	// object's type, relation or not. Zero (NodeServer) elsewhere.
	// What a folder's loader reads the relation as, and what tells a view's
	// column from a table's (no ALTER TABLE on it) once there are actions.
	Relation NodeType
	// Table is a part's relation's bare name (a column's, an index's…):
	// Schema/Name are the part's own, so without it nothing downstream knows
	// which relation the part is on. Its schema is Schema, but for a
	// statistics object, which may live in another schema than its table.
	// In nodeKey: two tables may each have a column, a trigger or a
	// constraint of one name.
	Table string
	// Partitioned is a NodeTable that is a partitioned table: it has a
	// Partitions folder.
	Partitioned bool

	// DependencyType is a NodeUsedByObject's kind as pg_identify_object names
	// it ("table", "materialized view"). In nodeKey: a function and a table
	// may share a name.
	DependencyType string

	// GroupOf is, on a NodeSchemaGroup, the type of the folder it groups
	// (NodeTables, NodeSystemViews…). Zero (NodeServer) elsewhere.
	GroupOf NodeType

	// Extension is the extension owning the object (pgmo.Origin.Extension),
	// "" for none. An extension member is shown, marked, not hidden
	// (docs/db-rules.md).
	Extension string

	// Disabled is an object that is off: a database that allows no
	// connections (datallowconn false), a disabled event trigger, trigger or
	// rule, an invalid index (one no query uses). The row is drawn dimmed
	// (see dimmed).
	Disabled bool

	// System is an object pgmo reads as a system one (Origin.IsSystem: in
	// pg_catalog, information_schema, pg_toast, a pg_temp_N; pg_default and
	// pg_global), or a predefined role. It offers no Delete, Rename or Move.
	System bool
	// Template is a database with datistemplate set (Template Databases):
	// the server refuses to drop one, and renaming template1 breaks every
	// CREATE DATABASE that names no template.
	Template bool
	// Owner is the object's owning role as the listing read it — a
	// relation's part's is its relation's owner — "" where none was read.
	// RelationOwner is a statistics object's table's owner, which may drop
	// it as well, and SchemaOwner its schema's, likewise, read only where the
	// answer turns on it (readSchemas). Superuser and Replication are a role node's attributes.
	// What the gate (gate.Target) asks of the menus' writes.
	Owner, RelationOwner   string
	SchemaOwner            string
	Superuser, Replication bool
	// Grants is a table's (a partition's own) or materialized view's ACL as
	// the listing read it, and on a part taking its relation's owner (an index) the
	// relation's: what the Maintenance menu's gate reads for MAINTAIN (17
	// and later). On a foreign server, and its user mappings, the server's ACL.
	// nil where none was read.
	Grants []pgmo.PrivilegeGrant
	// SchemaGrants is the ACL of the schema an object, or a part's relation, is
	// in, whose USAGE every statement naming it needs: nil where it was not
	// read (readSchemas), empty but not nil for one granting nothing.
	SchemaGrants []pgmo.PrivilegeGrant

	// NoCluster is why CLUSTER refuses an index (clusterRefusal), "" when it
	// takes it.
	NoCluster string
	// NoConcurrent is why REINDEX CONCURRENTLY refuses an index, or REFRESH …
	// CONCURRENTLY a materialized view (concurrentRefreshRefusal), "" when it
	// takes it.
	NoConcurrent string
	// NoDelete, NoRename and NoMove are why the server refuses to drop, rename
	// or move an object whoever asks (inheritedPart, indexDropRefusal), "" when
	// it takes it. NoScript is why a part has no script of its own. NoCall is
	// why a function has no SELECT template: only its triggers call it.
	NoDelete, NoRename, NoMove, NoScript, NoCall string

	// Filter is a folder's folder filter (explorer_filter.go), nil when
	// unfiltered. Written on the UI goroutine only (applyNodeFilter), or on a
	// loading goroutine before the node is published (restoreFilters); a
	// fetch reads it from its snapshot.
	Filter *nodeFilter

	conn *db.ServerConn
}

// nodeKey is what names a node: equal keys stand for the same object or
// folder. Args tells overloaded routines apart, Table the parts of two
// relations; a node type whose name is not
// its identity adds its key here, so sameNodeAs-style matches and sameObject
// can't disagree.
type nodeKey struct {
	Type                              NodeType
	DBName, Schema, Name, Args, Table string
	DependencyType                    string
}

func (d nodeData) key() nodeKey {
	return nodeKey{d.Type, d.DBName, d.Schema, d.Name, d.Args, d.Table, d.DependencyType}
}
