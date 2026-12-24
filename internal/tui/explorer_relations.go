package tui

import (
	"context"
	"fmt"
	"slices"

	"github.com/radix29/pgmo"
)

// explorer_relations.go is a relation's folders and their loaders (P8.2): a
// table's Columns, Constraints, Indexes, Triggers, Policies, Partitions,
// Rules and Statistics, and the subset a view, a materialized view or a
// foreign table has (gossms's loadTableChildren and its folders).
//
// A folder carries its relation's Schema, Name and type (Relation); its
// loader reads the relation by name, then its parts — two round trips, as
// pgmo's reads of a relation's parts are keyed by its OID and a Ref has none
// (TableRef: ErrHandleNotLoaded). A part carries the relation's name in
// Table.

// relationFolders is each relation type's folders, in tree order. What a
// relation has is what PostgreSQL allows on it: a view has no indexes or
// constraints, a materialized view no triggers or rules, a foreign table no
// indexes. A table's Partitions folder is there only on a partitioned one.
var relationFolders = map[NodeType][]NodeType{
	NodeTable: {NodeColumns, NodeConstraints, NodeIndexes, NodeTriggers, NodePolicies,
		NodePartitions, NodeRules, NodeStatistics, NodeUsedBy},
	NodeView:             {NodeColumns, NodeTriggers, NodeRules, NodeUsedBy},
	NodeMaterializedView: {NodeColumns, NodeIndexes, NodeStatistics, NodeUsedBy},
	NodeForeignTable:     {NodeColumns, NodeConstraints, NodeTriggers, NodeUsedBy},
}

// loadRelationChildren is a relation's folders, each carrying the relation.
func loadRelationChildren(l loaderCtx, node *explorerNode) ([]*explorerNode, error) {
	var out []*explorerNode
	for _, t := range relationFolders[node.data.Type] {
		if t == NodePartitions && !node.data.Partitioned {
			continue
		}
		f := l.folder(t, node.data.DBName)
		f.data.Schema, f.data.Name, f.data.Relation = node.data.Schema, node.data.Name, node.data.Type
		// What a folder's New item asks of the relation (P8.7c): its owner, and
		// whether it is a system one.
		f.data.Owner, f.data.System = node.data.Owner, node.data.System
		out = append(out, f)
	}
	return out, nil
}

// relationOf reads the relation a folder belongs to, by name, as the pgmo
// type of its Relation.
func relationOf(l loaderCtx, folder *explorerNode) (any, error) {
	d, s, n := l.database(folder.data.DBName), folder.data.Schema, folder.data.Name
	switch folder.data.Relation {
	case NodeTable:
		return asAny(d.TableByName(l.ctx, s, n))
	case NodeView:
		return asAny(d.ViewByName(l.ctx, s, n))
	case NodeMaterializedView:
		return asAny(d.MaterializedViewByName(l.ctx, s, n))
	case NodeForeignTable:
		return asAny(d.ForeignTableByName(l.ctx, s, n))
	}
	return nil, fmt.Errorf("%s is not a relation", nodeTypeName(folder.data.Relation))
}

// asAny is a ByName result as relationOf's: a nil interface on an error, not
// a typed nil pointer.
func asAny[T any](v T, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return v, nil
}

// partsLoader lists one folder's parts: the relation read by relationOf, then
// read on it — a method expression of R, the one-method interface every
// relation type with that folder satisfies. toNode returning nil leaves a
// part out.
func partsLoader[R, T any](read func(R, context.Context) ([]T, error), toNode func(l loaderCtx, folder *explorerNode, it T) *explorerNode) childLoader {
	return func(l loaderCtx, folder *explorerNode) ([]*explorerNode, error) {
		rel, err := relationOf(l, folder)
		if err != nil {
			return nil, err
		}
		r, ok := rel.(R)
		if !ok {
			return nil, fmt.Errorf("a %s has no %s", nodeTypeName(folder.data.Relation), nodeTypeName(folder.data.Type))
		}
		owner, grants, system := relationFacts(rel)
		t, isTable := rel.(*pgmo.Table)
		typed := isTable && t.OfType.Name != ""
		parts, err := listChildren(
			func() ([]T, error) { return read(r, l.ctx) },
			func(it T) *explorerNode {
				n := ownedPart(toNode(l, folder, it), owner, grants, system)
				if typed && n != nil {
					switch n.data.Type {
					case NodeColumn:
						n.data.NoDelete, n.data.NoRename = typedTablePart, typedTablePart
					case NodeConstraint:
						n.data.NoRename = typedTablePart
					}
				}
				return n
			})
		l.readSchemaOwners(folder.data.DBName, parts)
		return parts, err
	}
}

// relationFacts is the owner, ACL and system flag of a relation relationOf
// read.
func relationFacts(rel any) (owner string, grants []pgmo.PrivilegeGrant, system bool) {
	switch r := rel.(type) {
	case *pgmo.Table:
		return r.Owner, r.Privileges, r.IsSystem
	case *pgmo.View:
		return r.Owner, r.Privileges, r.IsSystem
	case *pgmo.MaterializedView:
		return r.Owner, r.Privileges, r.IsSystem
	case *pgmo.ForeignTable:
		return r.Owner, r.Privileges, r.IsSystem
	}
	return "", nil, false
}

// ownedPart gives a part its relation's owner, ACL and system flag, which the
// gate and the menus' writes read: a part's writes are its relation's
// owner's. A part with an owner of its own (a partition, a statistics
// object) keeps it, and a partition its own ACL; a statistics object's table's owner is RelationOwner,
// who may drop it too. nil stays nil.
func ownedPart(n *explorerNode, owner string, grants []pgmo.PrivilegeGrant, system bool) *explorerNode {
	if n == nil {
		return nil
	}
	n.data.System = n.data.System || system
	switch {
	case n.data.Type == NodeStatistic:
		n.data.RelationOwner = owner
	case n.data.Owner == "":
		n.data.Owner, n.data.Grants = owner, grants
	}
	return n
}

// partNode is a node for one of folder's relation's parts.
func (l loaderCtx) partNode(folder *explorerNode, label string, t NodeType, schema, name string) *explorerNode {
	n := l.node(label, t, schema, name, folder.data.DBName)
	n.data.Table, n.data.Relation = folder.data.Name, folder.data.Relation
	return n
}

// The one-method interfaces partsLoader reads a relation through.
type (
	columnsReader interface {
		Columns(context.Context) ([]*pgmo.Column, error)
	}
	constraintsReader interface {
		Constraints(context.Context) ([]*pgmo.Constraint, error)
	}
	indexesReader interface {
		Indexes(context.Context) ([]*pgmo.Index, error)
	}
	triggersReader interface {
		Triggers(context.Context) ([]*pgmo.Trigger, error)
	}
	rulesReader interface {
		Rules(context.Context) ([]*pgmo.Rule, error)
	}
	statsReader interface {
		StatisticsObjects(context.Context) ([]*pgmo.StatisticsObject, error)
	}
)

var loadColumnsChildren = partsLoader(columnsReader.Columns,
	func(l loaderCtx, folder *explorerNode, c *pgmo.Column) *explorerNode {
		n := l.partNode(folder, columnLabel(c), NodeColumn, folder.data.Schema, c.Name)
		if c.InheritCount > 0 {
			n.data.NoDelete, n.data.NoRename = inheritedPart, inheritedPart
		}
		n.detail = columnDetail(c)
		return n
	})

// inheritedPart is why a column, constraint or trigger a parent table gives its
// child or partition is neither dropped nor renamed there (checked on pg15 and
// pg18), one the child declares as well included.
const inheritedPart = "inherited: change it on the parent table"

// inheritedScript is why an inherited part has no script of its own.
const inheritedScript = "inherited: script the parent table's"

// typedTablePart is why the server refuses to drop or rename a column of a
// table made OF a type, or to rename its constraint (checked on pg15 and pg18).
const typedTablePart = "the table is of a type: change the type"

// indexDropRefusal is why the server refuses to drop ix on its own, "" when it
// does not.
func indexDropRefusal(ix *pgmo.Index) string {
	switch {
	case ix.Parent.Name != "":
		return "part of index " + ix.Parent.Name
	case ix.Constraint != "":
		return "belongs to constraint " + ix.Constraint
	}
	return ""
}

// columnLabel is a column node's label, gossms's: "name (type, null|not
// null)", the type with its modifier as a column definition writes it.
func columnLabel(c *pgmo.Column) string {
	null := "null"
	if c.NotNull {
		null = "not null"
	}
	return fmt.Sprintf("%s (%s, %s)", c.Name, c.Type, null)
}

// loadConstraintsChildren lists a table's or foreign table's constraints
// but its NOT NULL ones (from 18 a named row per such column): the column's
// own label already says "not null", and a table of thirty columns would
// bury its keys and checks under them.
var loadConstraintsChildren = partsLoader(constraintsReader.Constraints,
	func(l loaderCtx, folder *explorerNode, c *pgmo.Constraint) *explorerNode {
		if c.Kind == pgmo.ConstraintNotNull {
			return nil
		}
		n := l.partNode(folder, constraintLabel(c), NodeConstraint, folder.data.Schema, c.Name)
		if c.InheritCount > 0 {
			n.data.NoDelete = inheritedPart
			if c.Kind == pgmo.ConstraintCheck { // a partition's copy of a key has a name of its own
				n.data.NoRename = inheritedPart
			}
		}
		if !c.IsLocal {
			n.data.NoScript = inheritedScript
		}
		n.detail = constraintDetail(c)
		return n
	})

// constraintKindNames are the constraint kinds as a label names them.
var constraintKindNames = map[pgmo.ConstraintKind]string{
	pgmo.ConstraintPrimaryKey: "Primary Key",
	pgmo.ConstraintUnique:     "Unique",
	pgmo.ConstraintForeignKey: "Foreign Key",
	pgmo.ConstraintCheck:      "Check",
	pgmo.ConstraintExclusion:  "Exclusion",
}

// constraintLabel is "name (kind)", a constraint the server does not hold
// every row to marked: NOT VALID (new rows only, until validated) and NOT
// ENFORCED (18).
func constraintLabel(c *pgmo.Constraint) string {
	kind, ok := constraintKindNames[c.Kind]
	if !ok {
		kind = c.Kind.String()
	}
	if !c.Validated {
		kind += ", Not Valid"
	}
	if !c.Enforced {
		kind += ", Not Enforced"
	}
	return c.Name + " (" + kind + ")"
}

// loadIndexesChildren lists a table's or materialized view's indexes, those
// backing its keys included. An invalid one (a failed CREATE INDEX
// CONCURRENTLY) is marked and dimmed: no query uses it, and finding it to
// drop or rebuild it is the usual reason to look.
var loadIndexesChildren = partsLoader(indexesReader.Indexes,
	func(l loaderCtx, folder *explorerNode, ix *pgmo.Index) *explorerNode {
		n := l.partNode(folder, indexLabel(ix), NodeIndex, folder.data.Schema, ix.Name)
		n.data.Disabled, n.data.NoCluster, n.data.NoDelete = !ix.Valid, clusterRefusal(ix), indexDropRefusal(ix)
		if ix.Exclusion {
			n.data.NoConcurrent = "an exclusion constraint's index"
		}
		switch { // as pgmo's ScriptIndex refuses
		case ix.Constraint != "":
			n.data.NoScript = "script constraint " + ix.Constraint
		case ix.Parent.Name != "":
			n.data.NoScript = "script index " + ix.Parent.Name
		}
		n.detail = indexDetail(ix)
		return n
	})

// clusterRefusal is why the server refuses to CLUSTER on ix, "" when it does
// not. Of its own access methods only btree and gist cluster; an extension's
// is offered, for the server to answer.
func clusterRefusal(ix *pgmo.Index) string {
	switch {
	case slices.Contains([]string{"hash", "gin", "spgist", "brin"}, ix.Method):
		return "a " + ix.Method + " index has no order"
	case ix.Predicate != "":
		return "a partial index"
	case !ix.Valid:
		return "an invalid index"
	}
	return ""
}

// indexLabel is "name (method[, Unique][, Invalid])".
func indexLabel(ix *pgmo.Index) string {
	kind := ix.Method
	if ix.Unique {
		kind += ", Unique"
	}
	if !ix.Valid {
		kind += ", Invalid"
	}
	return ix.Name + " (" + kind + ")"
}

// loadTriggersChildren lists a relation's triggers (not the ones the server
// makes for a foreign key; pgmo leaves those out). A disabled one is marked
// and dimmed, as an event trigger is.
var loadTriggersChildren = partsLoader(triggersReader.Triggers,
	func(l loaderCtx, folder *explorerNode, t *pgmo.Trigger) *explorerNode {
		disabled := t.Enabled == pgmo.TriggerDisabled
		n := l.partNode(folder, disabledLabel(t.Name, disabled), NodeTrigger, folder.data.Schema, t.Name)
		n.data.Disabled = disabled
		if t.Inherited {
			n.data.NoDelete, n.data.NoRename, n.data.NoScript = inheritedPart, inheritedPart, inheritedScript
		}
		n.detail = triggerDetail(t)
		return n
	})

// disabledLabel is label, marked when the object is disabled.
func disabledLabel(label string, disabled bool) string {
	if disabled {
		return label + " (Disabled)"
	}
	return label
}

// loadPoliciesChildren lists a table's row-level security policies,
// whether or not row-level security is on: "name (command)", a restrictive
// one marked, since it narrows what the permissive ones allow.
var loadPoliciesChildren = partsLoader((*pgmo.Table).Policies,
	func(l loaderCtx, folder *explorerNode, p *pgmo.Policy) *explorerNode {
		kind := p.Command.String()
		if !p.Permissive {
			kind += ", Restrictive"
		}
		n := l.partNode(folder, p.Name+" ("+kind+")", NodePolicy, folder.data.Schema, p.Name)
		n.detail = policyDetail(p)
		return n
	})

// loadPartitionsChildren lists a partitioned table's partitions, labelled
// with their bounds (what tells one from another), a partition being
// detached concurrently marked. Each is a table of its own: a NodeTable (a
// foreign partition a NodeForeignTable), with folders of its own, a
// partitioned partition with Partitions of its own.
var loadPartitionsChildren = partsLoader((*pgmo.Table).Children,
	func(l loaderCtx, folder *explorerNode, c pgmo.ChildTable) *explorerNode {
		t := NodeTable
		if c.Kind == pgmo.RelationForeignTable {
			t = NodeForeignTable
		}
		n := l.node(partitionLabel(c), t, c.Schema, c.Name, folder.data.DBName)
		n.data.Partitioned = c.Kind == pgmo.RelationPartitionedTable
		n.data.Owner, n.data.Grants = c.Owner, c.Privileges
		n.detail = partitionDetail(c)
		return n
	})

// partitionLabel is "schema.name (bound)".
func partitionLabel(c pgmo.ChildTable) string {
	label := c.Schema + "." + c.Name
	if c.PartitionBound != "" {
		label += " (" + c.PartitionBound + ")"
	}
	if c.DetachPending {
		label += " (Detach Pending)"
	}
	return label
}

// loadRulesChildren lists a table's or view's rewrite rules, a view's
// _RETURN rule (its query) left out by pgmo: "name (event)", a DO INSTEAD
// rule marked, a disabled one marked and dimmed.
var loadRulesChildren = partsLoader(rulesReader.Rules,
	func(l loaderCtx, folder *explorerNode, r *pgmo.Rule) *explorerNode {
		kind := r.Event.String()
		if r.Instead {
			kind += ", Instead"
		}
		disabled := r.Enabled == pgmo.TriggerDisabled
		n := l.partNode(folder, disabledLabel(r.Name+" ("+kind+")", disabled), NodeRule, folder.data.Schema, r.Name)
		n.data.Disabled = disabled
		n.detail = ruleDetail(r)
		return n
	})

// loadStatisticsChildren lists the extended statistics objects on a table or
// materialized view. One may live in another schema than its table: then it
// is labelled, and keyed, schema-qualified.
var loadStatisticsChildren = partsLoader(statsReader.StatisticsObjects,
	func(l loaderCtx, folder *explorerNode, s *pgmo.StatisticsObject) *explorerNode {
		label := s.Name
		if s.Schema != folder.data.Schema {
			label = s.Schema + "." + s.Name
		}
		n := l.partNode(folder, memberLabel(label, s.Extension), NodeStatistic, s.Schema, s.Name)
		owned(n, s.Owner, s.IsSystem).data.Extension = s.Extension
		n.detail = statisticDetail(s)
		return n
	})
