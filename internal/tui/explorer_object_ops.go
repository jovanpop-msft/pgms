package tui

import (
	"context"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
)

// explorer_object_ops.go is Object Explorer's Delete, Rename and Move to
// Schema (gossms ffa8e8b6afc7, explorer_object_ops.go): one table of what they
// mean per node type. A type absent from it offers none (folders, settings).
//
// Menu items and what withholds them: explorer_object_menu.go. The
// confirm/run/refresh flows: explorer_object_actions.go. The Details pane's
// multi-row Delete: detail_browser_ops.go.

// objectOp is what Delete, Rename and Move to Schema do for one node type. A
// nil drop, rename or move means the node does not offer that action.
//
// Each takes a nodeData by value, not the *explorerNode: they run on a
// background goroutine while the UI goroutine writes node.data. The flows copy
// before starting the work.
type objectOp struct {
	// noun names the object in dialog titles and messages ("Table").
	noun string
	// drop runs DROP; cascade is the confirmation's checkbox, false unless
	// it is ticked.
	drop func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error
	// cascadeLabel, when set, is the confirmation's CASCADE checkbox — never
	// ticked when it opens (DropOptions.Cascade is never a default). A
	// database's, which has no CASCADE, is WITH (FORCE). Empty for a DROP with
	// neither (a role, a tablespace, a policy).
	cascadeLabel string
	rename       func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error
	// move is ALTER … SET SCHEMA.
	move func(ctx context.Context, sc *db.ServerConn, n nodeData, schema string) error
	// warning is appended to the delete confirmation when the drop does more
	// than remove the object, or is refused in a way worth saying first.
	warning string
	// typed gates the delete behind retyping the object's name, for a drop
	// with a bigger blast radius (a database). It implies solo.
	typed bool
	// solo keeps the type out of a multi-object delete: one at a time, from
	// either surface. Roles and databases, whose drops have cluster-wide
	// consequences a batch's one shared warning cannot carry.
	solo bool
	// renameWarning is a question asked between the new-name prompt and the
	// rename itself, for a rename that costs more than the name change.
	renameWarning string
}

// cascadeDependents is the CASCADE checkbox of most drops.
const cascadeDependents = "Also drop the objects that depend on it (CASCADE)"

// dbOf is the database a node's object lives in: a lookup-free handle, as
// every statement names its object in the text.
func dbOf(sc *db.ServerConn, n nodeData) *pgmo.Database { return sc.Server.DatabaseRef(n.DBName) }

// relationOfPart is the relation a part (column, constraint, index) is on, as
// a TableRef: ALTER TABLE takes every relation kind for a part's rename, and a
// foreign table for its drops; an index's statements never name it.
func relationOfPart(sc *db.ServerConn, n nodeData) *pgmo.Table {
	return dbOf(sc, n).TableRef(n.Schema, n.Table)
}

// dropOpts is the DropOptions of a cascade answer.
func dropOpts(cascade bool) pgmo.DropOptions { return pgmo.DropOptions{Cascade: cascade} }

// schemaObject is a pgmo handle of a schema-scoped family that drops, renames
// and moves.
type schemaObject interface {
	Drop(context.Context, pgmo.DropOptions) error
	Rename(context.Context, string) error
	SetSchema(context.Context, string) error
}

// schemaObjectOp is the whole op of a family whose handle has all three:
// the handle is resolved per call (ref), so a routine can find its overload
// first.
func schemaObjectOp[T schemaObject](noun, warning string, ref func(context.Context, *db.ServerConn, nodeData) (T, error)) objectOp {
	return objectOp{
		noun: noun, warning: warning, cascadeLabel: cascadeDependents,
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			h, err := ref(ctx, sc, n)
			if err != nil {
				return err
			}
			return h.Drop(ctx, dropOpts(cascade))
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			h, err := ref(ctx, sc, n)
			if err != nil {
				return err
			}
			return h.Rename(ctx, newName)
		},
		move: func(ctx context.Context, sc *db.ServerConn, n nodeData, schema string) error {
			h, err := ref(ctx, sc, n)
			if err != nil {
				return err
			}
			return h.SetSchema(ctx, schema)
		},
	}
}

// refIn adapts a Database Ref method taking schema and name to
// schemaObjectOp's resolver.
func refIn[T any](ref func(*pgmo.Database, string, string) T) func(context.Context, *db.ServerConn, nodeData) (T, error) {
	return func(_ context.Context, sc *db.ServerConn, n nodeData) (T, error) {
		return ref(dbOf(sc, n), n.Schema, n.Name), nil
	}
}

// routineKeyOf is a routine node's key: schema, name and argument types.
func routineKeyOf(sc *db.ServerConn, n nodeData) routineKey {
	return routineKey{sc: sc, dbName: n.DBName, schema: n.Schema, name: n.Name, args: n.Args}
}

// The routine resolvers: the overload read by its argument types (one
// listing read, which Script runs too: WithScript holds back writes alone),
// then a Ref built from the types read, the only form pgmo writes a
// signature from.
func functionOf(ctx context.Context, sc *db.ServerConn, n nodeData) (*pgmo.Function, error) {
	k := routineKeyOf(sc, n)
	f, err := findFunction(ctx, k)
	if err != nil {
		return nil, err
	}
	return functionRef(k, f), nil
}

func procedureOf(ctx context.Context, sc *db.ServerConn, n nodeData) (*pgmo.Procedure, error) {
	k := routineKeyOf(sc, n)
	p, err := findProcedure(ctx, k)
	if err != nil {
		return nil, err
	}
	return procedureRef(k, p), nil
}

func aggregateOf(ctx context.Context, sc *db.ServerConn, n nodeData) (*pgmo.Aggregate, error) {
	k := routineKeyOf(sc, n)
	a, err := findAggregate(ctx, k)
	if err != nil {
		return nil, err
	}
	return dbOf(sc, n).AggregateRef(a.Schema, a.Name, a.ArgumentTypeNames), nil
}

// objectOps is the per-type table. Each entry calls a pgmo handle's Drop,
// Rename or SetSchema; pgmo writes the statement.
var objectOps = map[NodeType]objectOp{
	NodeDatabase: {
		noun:         "Database",
		warning:      "pgMS closes its own sessions to it first; the server refuses while any other session is connected, unless they are closed too.",
		typed:        true,
		cascadeLabel: "Close other sessions connected to it (FORCE)",
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, force bool) error {
			return sc.Server.DatabaseRef(n.Name).Drop(ctx, pgmo.DropDatabaseOptions{Force: force})
		},
		// ALTER DATABASE … RENAME TO needs no session in the database; pgmo
		// closes pgMS's own idle pool on it first.
		renameWarning: "Renaming a database needs no other session connected to it: pgMS closes its own first, and the server refuses while any other session is. Continue?",
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return sc.Server.DatabaseRef(n.Name).Rename(ctx, newName)
		},
	},
	NodeLoginRole: roleOp(true),
	NodeGroupRole: roleOp(false),
	NodeTablespace: {
		noun:    "Tablespace",
		warning: "The server refuses while any database still stores an object in it.",
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, _ bool) error {
			return sc.Server.TablespaceRef(n.Name).Drop(ctx)
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return sc.Server.TablespaceRef(n.Name).Rename(ctx, newName)
		},
	},

	// A schema has no schema to move to.
	NodeSchema: {
		noun:         "Schema",
		cascadeLabel: "Also drop every object in it (CASCADE)",
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return dbOf(sc, n).SchemaRef(n.Name).Drop(ctx, dropOpts(cascade))
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return dbOf(sc, n).SchemaRef(n.Name).Rename(ctx, newName)
		},
	},
	NodeTable:            schemaObjectOp("Table", "All of its data is deleted with it.", refIn((*pgmo.Database).TableRef)),
	NodeView:             schemaObjectOp("View", "", refIn((*pgmo.Database).ViewRef)),
	NodeMaterializedView: schemaObjectOp("Materialized View", "", refIn((*pgmo.Database).MaterializedViewRef)),
	NodeForeignTable:     schemaObjectOp("Foreign Table", "The remote data is not touched.", refIn((*pgmo.Database).ForeignTableRef)),
	NodeFunction:         schemaObjectOp("Function", "", functionOf),
	NodeProcedure:        schemaObjectOp("Procedure", "", procedureOf),
	NodeAggregate:        schemaObjectOp("Aggregate", "", aggregateOf),
	NodeSequence:         schemaObjectOp("Sequence", "", refIn((*pgmo.Database).SequenceRef)),
	NodeDataType:         schemaObjectOp("Type", "", refIn((*pgmo.Database).TypeRef)),
	NodeDomain:           schemaObjectOp("Domain", "", refIn((*pgmo.Database).DomainRef)),
	NodeStatistic:        schemaObjectOp("Statistics Object", "", refIn((*pgmo.Database).StatisticsObjectRef)),

	// Moving an extension's objects is Extension Properties' (SET SCHEMA,
	// offered only when the extension is relocatable); PostgreSQL has no
	// extension rename.
	NodeExtension: {
		noun:         "Extension",
		warning:      "Every object it installed is dropped with it.",
		cascadeLabel: cascadeDependents,
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return dbOf(sc, n).ExtensionRef(n.Name).Drop(ctx, dropOpts(cascade))
		},
	},
	NodeEventTrigger: {
		noun:         "Event Trigger",
		cascadeLabel: cascadeDependents,
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return dbOf(sc, n).EventTriggerRef(n.Name).Drop(ctx, dropOpts(cascade))
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return dbOf(sc, n).EventTriggerRef(n.Name).Rename(ctx, newName)
		},
	},
	NodeForeignDataWrapper: {
		noun:         "Foreign Data Wrapper",
		cascadeLabel: "Also drop its servers, user mappings and foreign tables (CASCADE)",
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return dbOf(sc, n).ForeignDataWrapperRef(n.Name).Drop(ctx, dropOpts(cascade))
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return dbOf(sc, n).ForeignDataWrapperRef(n.Name).Rename(ctx, newName)
		},
	},
	NodeForeignServer: {
		noun:         "Foreign Server",
		cascadeLabel: "Also drop its user mappings and foreign tables (CASCADE)",
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return dbOf(sc, n).ForeignServerRef(n.Name).Drop(ctx, dropOpts(cascade))
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return dbOf(sc, n).ForeignServerRef(n.Name).Rename(ctx, newName)
		},
	},
	// A user mapping has no name to rename, and nothing depends on it.
	NodeUserMapping: {
		noun: "User Mapping",
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, _ bool) error {
			return dbOf(sc, n).UserMappingRef(n.Table, n.Name).Drop(ctx)
		},
	},

	// A relation's parts: named on their relation (nodeData.Table). A
	// column's rename is ALTER TABLE's on every relation kind; its drop a
	// table's or foreign table's alone (objectOpFor).
	NodeColumn: {
		noun:         "Column",
		warning:      "Its data goes with it.",
		cascadeLabel: "Also drop the views, constraints and indexes that use it (CASCADE)",
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return relationOfPart(sc, n).DropColumn(ctx, n.Name, dropOpts(cascade))
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return relationOfPart(sc, n).RenameColumn(ctx, n.Name, newName)
		},
	},
	NodeConstraint: {
		noun:         "Constraint",
		cascadeLabel: "Also drop the foreign keys that reference it (CASCADE)",
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return relationOfPart(sc, n).DropConstraint(ctx, n.Name, dropOpts(cascade))
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return relationOfPart(sc, n).RenameConstraint(ctx, n.Name, newName)
		},
	},
	// An index lives in its relation's schema and moves with it. DROP INDEX and
	// ALTER INDEX name the index alone, so a materialized view's goes through
	// the same TableRef as a table's.
	NodeIndex: {
		noun:         "Index",
		cascadeLabel: cascadeDependents,
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return relationOfPart(sc, n).DropIndex(ctx, n.Name, pgmo.DropIndexOptions{Cascade: cascade})
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return relationOfPart(sc, n).RenameIndex(ctx, n.Name, newName)
		},
	},
	NodeTrigger: {
		noun:         "Trigger",
		cascadeLabel: cascadeDependents,
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return dbOf(sc, n).TriggerRef(n.Schema, n.Table, n.Name).Drop(ctx, dropOpts(cascade))
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return dbOf(sc, n).TriggerRef(n.Schema, n.Table, n.Name).Rename(ctx, newName)
		},
	},
	// Nothing depends on a policy, so its DROP has no CASCADE.
	NodePolicy: {
		noun: "Policy",
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, _ bool) error {
			return dbOf(sc, n).PolicyRef(n.Schema, n.Table, n.Name).Drop(ctx)
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return dbOf(sc, n).PolicyRef(n.Schema, n.Table, n.Name).Rename(ctx, newName)
		},
	},
	NodeRule: {
		noun:         "Rule",
		cascadeLabel: cascadeDependents,
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, cascade bool) error {
			return dbOf(sc, n).RuleRef(n.Schema, n.Table, n.Name).Drop(ctx, dropOpts(cascade))
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return dbOf(sc, n).RuleRef(n.Schema, n.Table, n.Name).Rename(ctx, newName)
		},
	},
}

// roleOp is a role's op, login or not. A login role's rename asks first: the
// server clears an MD5 password on a rename, the name being its salt.
func roleOp(login bool) objectOp {
	op := objectOp{
		noun:    "Role",
		warning: "The server refuses while it owns objects or holds privileges in any database (REASSIGN OWNED and DROP OWNED in each first).",
		solo:    true,
		drop: func(ctx context.Context, sc *db.ServerConn, n nodeData, _ bool) error {
			return sc.Server.RoleRef(n.Name).Drop(ctx)
		},
		rename: func(ctx context.Context, sc *db.ServerConn, n nodeData, newName string) error {
			return sc.Server.RoleRef(n.Name).Rename(ctx, newName)
		},
	}
	if login {
		op.renameWarning = "If its password is MD5-encrypted the rename clears it, the name being the hash's salt; a SCRAM password is kept. Continue?"
	}
	return op
}

// objectOpFor is node data n's Delete/Rename/Move behaviour, or nil when it
// has none. A column of a view or materialized view keeps its rename but
// loses its drop: ALTER TABLE … DROP COLUMN refuses a view.
func objectOpFor(n nodeData) *objectOp {
	op, ok := objectOps[n.Type]
	if !ok {
		return nil
	}
	if n.Type == NodeColumn && (n.Relation == NodeView || n.Relation == NodeMaterializedView) {
		op.drop, op.cascadeLabel, op.warning = nil, "", ""
	}
	return &op
}

// deletedAlone reports whether n refuses to be deleted as part of a
// selection. A typed confirmation implies it: it asks for one object's name.
func deletedAlone(op *objectOp) bool { return op.typed || op.solo }

// soloDeleteReason is what to tell the user about a type that has to be deleted
// on its own — the Details pane's menu note and the status line both, so the
// wording cannot drift between the withheld item and the refused action.
func soloDeleteReason(op *objectOp, n nodeData) string {
	return op.noun + " " + objectDataName(n) + " has to be deleted on its own — select just that row"
}

// lowerNoun is a noun inside a sentence ("table", "foreign data wrapper").
func lowerNoun(op *objectOp) string { return strings.ToLower(op.noun) }
