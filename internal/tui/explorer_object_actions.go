package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/dialogs"
)

// explorer_object_actions.go is the Delete, Rename and Move to Schema flows
// (gossms ffa8e8b6afc7, explorer_object_actions.go): how each confirms,
// scripts or runs, and refreshes the tree afterwards. What each action means
// per node type is the table in explorer_object_ops.go.

// sameFolderAs matches, for ReloadFolders, the folder n is: by key, since the
// write's Refresh above it may have replaced the node itself.
func sameFolderAs(n *explorerNode) func(nodeData) bool {
	k := n.data.key()
	return func(d nodeData) bool { return d.key() == k }
}

// deleteObject confirms, drops, and reloads the folder listing node so the
// node disappears. The folder rather than the node: the node is gone, and its
// own reload would re-read a dropped object.
func (a *App) deleteObject(node *explorerNode) {
	sc, folder := resolveConn(node), node.listingParent()
	a.confirmDeleteObjects(sc, []nodeData{node.data}, func() {
		if folder != nil {
			a.explorer.ReloadFolders(sc, sameFolderAs(folder))
		}
	})
}

// confirmDeleteObjects is the whole of Delete for one or more objects: the
// confirmation, the drops, and after() once done. Object Explorer reaches it
// with a single node; the Details pane with every row its selection covers.
// One path, so a warning, the typed confirmation or the CASCADE checkbox
// cannot apply on one surface and not the other.
//
// The CASCADE checkbox is unticked on every showing: it widens what the drop
// takes, so it is asked each time, never remembered (DropOptions.Cascade is
// never a default).
func (a *App) confirmDeleteObjects(sc *db.ServerConn, objs []nodeData, after func()) {
	a.confirmDeleteObjectsWhen(sc, objs, after, func() bool { return true })
}

// confirmDeleteObjectsWhen is confirmDeleteObjects for objs taken from a list
// that can be re-read under the question: valid is asked before it is put and
// again once answered, and an answer about rows no longer shown does nothing
// (gossms 8a3071a).
func (a *App) confirmDeleteObjectsWhen(sc *db.ServerConn, objs []nodeData, after func(), valid func() bool) {
	// Re-checked here rather than trusted from the menu: this function issues
	// the DROP, so the guarantee belongs here.
	if len(objs) == 0 || !valid() || !a.requireConn(sc) {
		return
	}
	ops := make([]*objectOp, len(objs))
	for i, n := range objs {
		op := objectOpFor(n)
		if op == nil || op.drop == nil || !objectAllowed(sc, n, actionDelete) {
			return
		}
		ops[i] = op
	}
	answered := func(ans dialogs.ConfirmAnswer, cascade bool) {
		if ans != dialogs.ConfirmYes && ans != dialogs.ConfirmScript {
			return
		}
		if !isConnected(sc) || !valid() {
			a.setStatus("The list changed; select the objects again.")
			return
		}
		switch ans {
		case dialogs.ConfirmYes:
			a.runDeletes(sc, objs, ops, cascade, after)
		case dialogs.ConfirmScript:
			a.scriptDeletes(sc, objs, ops, cascade)
		}
	}

	if len(objs) == 1 {
		op, n := ops[0], objs[0]
		msg := fmt.Sprintf("Delete %s %s? This cannot be undone.", lowerNoun(op), objectDataName(n))
		if op.warning != "" {
			msg += " " + op.warning
		}
		title := "Delete " + op.noun
		if op.typed {
			a.confirmTypedDialog().ShowTypedConfirmScriptOption(title, msg, n.Name, op.cascadeLabel, false, answered)
			return
		}
		a.confirmDialog().ShowConfirmScriptDefaultNo(title, msg, op.cascadeLabel, false, answered)
		return
	}

	for i, op := range ops {
		if deletedAlone(op) {
			a.setStatus(soloDeleteReason(op, objs[i]))
			return
		}
	}
	// One flowing sentence: ConfirmDialog wraps and centres its message.
	msg := fmt.Sprintf("Delete these %d objects — %s? This cannot be undone.", len(objs), deleteListText(objs))
	if w := sharedDeleteWarning(ops); w != "" {
		// The op's warning is written about one object, so it is introduced
		// rather than repeated as is.
		msg += " Each object: " + w
	}
	// The checkbox only when every object answers to the same one: one tick
	// drives every drop in the batch.
	a.confirmDialog().ShowConfirmScriptDefaultNo("Delete Objects", msg, sharedCascadeLabel(ops), false, answered)
}

// scriptDeletes shows the DROP statements this delete would have run without
// running any: the same drop closures under pgmo.WithScript, so what the user
// reads is what the Yes would execute. The checkbox is passed through: it
// changes the statement.
func (a *App) scriptDeletes(sc *db.ServerConn, objs []nodeData, ops []*objectOp, cascade bool) {
	a.safego("scripting deletes", func() {
		ctx, cancel := context.WithTimeout(sc.Server.Context(), serverWriteTimeout)
		defer cancel()
		scriptCtx, script := pgmo.WithScript(ctx)
		var err error
		for i, n := range objs {
			if err = ops[i].drop(scriptCtx, sc, n, cascade); err != nil {
				break
			}
		}
		text := script.String()
		// A selection comes from one folder, so one database; a cluster-wide
		// object's is "".
		database := objs[0].DBName
		a.postAndWake(func() {
			switch {
			case err != nil:
				a.setStatus(fmt.Sprintf("Script failed: %v", displayError(err)))
			case text == "":
				a.setStatus("Nothing to script.")
			default:
				a.openQueryWithText(sc, database, text)
			}
		})
	})
}

// maxDeleteListNames caps how many names the multi-object confirmation spells
// out; the rest are counted.
const maxDeleteListNames = 10

// deleteListText is the object list the multi-object confirmation shows.
func deleteListText(objs []nodeData) string {
	var b strings.Builder
	for i, n := range objs {
		if i > 0 {
			b.WriteString(", ")
		}
		if i == maxDeleteListNames {
			fmt.Fprintf(&b, "and %d more", len(objs)-i)
			break
		}
		b.WriteString(objectDataName(n))
	}
	return b.String()
}

// sharedCascadeLabel is the CASCADE checkbox the whole selection answers to,
// or "" when they do not all carry the same one.
func sharedCascadeLabel(ops []*objectOp) string {
	l := ops[0].cascadeLabel
	for _, op := range ops[1:] {
		if op.cascadeLabel != l {
			return ""
		}
	}
	return l
}

// sharedDeleteWarning is the extra sentence the confirmation carries when every
// selected object has the same one; a mixed selection drops it rather than show
// a warning true of only some.
func sharedDeleteWarning(ops []*objectOp) string {
	w := ops[0].warning
	for _, op := range ops[1:] {
		if op.warning != w {
			return ""
		}
	}
	return w
}

// runDeletes drops each object in turn on one background goroutine, behind the
// progress dialog, and reports what happened. Sequential, not concurrent: it is
// DDL, and a batch that half succeeded has to say which half. Cancel stops the
// drop in flight and the batch with it; what already went stays gone, which is
// why the count leads the status line. Each DROP is its own transaction, as
// PostgreSQL runs a statement outside one.
func (a *App) runDeletes(sc *db.ServerConn, objs []nodeData, ops []*objectOp, cascade bool, after func()) {
	done := 0
	var failed nodeData
	job := progressJob{
		title:   "Delete Objects",
		message: fmt.Sprintf("Deleting %d objects...", len(objs)),
		what:    "deleting objects",
		sc:      sc,
	}
	if len(objs) == 1 {
		job.title = "Delete " + ops[0].noun
		job.message = fmt.Sprintf("Deleting %s %s...", lowerNoun(ops[0]), objectDataName(objs[0]))
	}
	a.runWithProgress(job, func(ctx context.Context, report progressReport) error {
		for i, n := range objs {
			if err := ctx.Err(); err != nil {
				failed = n
				return err
			}
			if len(objs) > 1 {
				report(fmt.Sprintf("Deleting %d of %d: %s", i+1, len(objs), objectDataName(n)))
			}
			// An earlier drop's CASCADE may have taken this one: gone, as asked.
			if err := ops[i].drop(ctx, sc, n, cascade); err != nil && !(cascade && i > 0 && objectGone(err)) {
				failed = n
				return err
			}
			done++
		}
		return nil
	}, func(err error, cancelled bool) {
		one := len(objs) == 1
		switch {
		case cancelled && one:
			a.setStatus(fmt.Sprintf("Delete of %s %s cancelled", lowerNoun(ops[0]), objectDataName(objs[0])))
		case cancelled:
			a.setStatus(fmt.Sprintf("Delete cancelled — %d of %d deleted", done, len(objs)))
		case err != nil && done == 0 && one:
			a.setStatus(fmt.Sprintf("Delete failed: %v", displayError(err)))
		case err != nil:
			// The count first: the drops already ran, and which landed is what the
			// user must know before retrying.
			a.setStatus(fmt.Sprintf("Deleted %d of %d — %s failed: %v",
				done, len(objs), objectDataName(failed), displayError(err)))
		case one:
			a.setStatus(fmt.Sprintf("%s %s deleted", ops[0].noun, objectDataName(objs[0])))
		default:
			a.setStatus(fmt.Sprintf("Deleted %d objects", done))
		}
		for _, n := range objs[:done] {
			if n.Type == NodeDatabase {
				a.renameDatabaseFilters(sc, n.Name, "")
			}
		}
		// Even a partial batch reloads: some objects are gone, and a folder still
		// listing them is worse than the failure. A cancelled one does too: the
		// cancel can reach the server after the interrupted drop committed.
		if done > 0 || err == nil || cancelled {
			a.detailBrowser.batchInvalidations(a, func() {
				after()
				if (cascade || objs[0].Type == NodeExtension) && objs[0].DBName != "" {
					dbName := objs[0].DBName
					if objs[0].Type == NodeExtension {
						a.explorer.ReloadFolders(sc, folderOf(dbName, extensionFolders...))
					} else {
						a.explorer.ReloadFolders(sc, func(n nodeData) bool {
							return n.DBName == dbName && groupedFolderTypes[n.Type]
						})
					}
					a.detailBrowser.InvalidateWhere(a, func(n *explorerNode) bool {
						return resolveConn(n) == sc && n.data.DBName == dbName &&
							(isSchemaDetailFolder(n) || n.data.Type == NodeSchemaGroup || groupedFolderTypes[n.data.Type])
					})
				}
			})
		}
	})
}

// objectGone reports whether a drop failed because its object does not exist:
// the server's word (a column's code is one IsUndefinedObject leaves out), or
// a routine's overload no longer listed.
func objectGone(err error) bool {
	if pgmo.IsUndefinedObject(err) || errors.Is(err, pgmo.ErrNotFound) {
		return true
	}
	pe, ok := pgmo.AsPgError(err)
	return ok && pe.Code == "42703"
}

// renameObject prompts for a new name and applies it. The name is typed as
// SQL writes one — folded as the server folds it (pgsql.FoldIdent: Orders is
// orders, "Orders" keeps its case) — and starts as the old name in that form,
// so accepting it unchanged is no change. A bare name even for a
// schema-scoped object: renaming never moves an object (Move to Schema does).
func (a *App) renameObject(node *explorerNode) {
	d := node.data
	op := objectOpFor(d)
	sc := resolveConn(node)
	if op == nil || op.rename == nil || !objectAllowed(sc, d, actionRename) || !a.requireConn(sc) {
		return
	}
	p := a.promptDialog()
	p.ShowPrompt("Rename "+op.noun,
		fmt.Sprintf("New name for %s %s (quote it to keep its case):", lowerNoun(op), objectDataName(d)),
		"Name:", pgsql.QuoteIdent(d.Name),
		func(typed string) {
			newName := pgsql.FoldIdent(typed)
			if newName == d.Name {
				return
			}
			if op.renameWarning != "" {
				a.confirmDialog().ShowConfirm("Rename "+op.noun, op.renameWarning, func(confirmed bool) {
					if confirmed {
						a.runRename(sc, node, op, newName)
					}
				})
				return
			}
			a.runRename(sc, node, op, newName)
		})
	// "" folds to nothing: refused on the prompt rather than sent.
	p.Validate = func(typed string) error {
		if pgsql.FoldIdent(typed) == "" {
			return errors.New("a name is required")
		}
		return nil
	}
}

// runRename performs the rename once the new name is known and any warning
// accepted, then reloads the listing folder with the selection following the
// object to its new name.
func (a *App) runRename(sc *db.ServerConn, node *explorerNode, op *objectOp, newName string) {
	data, folder := node.data, node.listingParent()
	old := objectDataName(data)
	a.runWithProgress(progressJob{
		title:   "Rename " + op.noun,
		message: fmt.Sprintf("Renaming %s %s to %s...", lowerNoun(op), old, pgsql.QuoteIdent(newName)),
		what:    "renaming an object",
		sc:      sc,
	}, func(ctx context.Context, _ progressReport) error {
		return op.rename(ctx, sc, data, newName)
	}, func(err error, cancelled bool) {
		// The folder, not the node: the node's label is the folder loader's, so
		// only its reload shows the new name. After a cancel too, since it may have
		// reached the server after the rename did.
		switch {
		case cancelled:
			a.setStatus(fmt.Sprintf("Rename of %s %s cancelled", lowerNoun(op), old))
		case err != nil:
			a.setStatus(fmt.Sprintf("Rename failed: %v", displayError(err)))
			return
		default:
			a.setStatus(fmt.Sprintf("%s %s renamed to %s", op.noun, old, pgsql.QuoteIdent(newName)))
			if data.Type == NodeDatabase {
				a.renameDatabaseFilters(sc, data.Name, newName)
			}
			a.explorer.Follow(node, renamedKey(data, newName))
		}
		if folder != nil {
			a.explorer.ReloadFolders(sc, sameFolderAs(folder))
		}
	})
}

// renamedKey is n's key once its object is renamed to newName. A database
// node carries its name in DBName too.
func renamedKey(n nodeData, newName string) nodeKey {
	k := n.key()
	k.Name = newName
	if n.Type == NodeDatabase {
		k.DBName = newName
	}
	return k
}

// moveObjectToSchema offers the database's other schemas for node's object
// and runs ALTER … SET SCHEMA on the one picked. The list is read before the
// menu opens rather than typed into a prompt: the legal answers are known.
// System schemas are left out; a schema the role may not CREATE in is the
// server's to refuse.
func (a *App) moveObjectToSchema(node *explorerNode) {
	a.schemaMoveRun.Abandon()
	d := node.data
	op := objectOpFor(d)
	sc := resolveConn(node)
	if op == nil || op.move == nil || !objectAllowed(sc, d, actionMove) || !a.requireConn(sc) {
		return
	}
	if !schemaMoveSourceLive(sc, node, d) {
		return
	}
	ctx, seq := a.schemaMoveRun.BeginTimeout(sc.Server.Context(), childFetchTimeout)
	valid := func() bool { return a.schemaMoveRun.Current(seq) && schemaMoveSourceLive(sc, node, d) }
	// Where the object is now, not where the selection is once the list lands.
	x, y, ok := a.explorer.SelectionAnchor()
	if !ok {
		x, y = 0, 0
	}
	a.setStatus(fmt.Sprintf("Reading schemas in %s...", pgsql.QuoteIdent(d.DBName)))
	a.safegoRepair("listing schemas", func() { a.schemaMoveRun.Done(seq) }, func() {
		user := false
		schemas, err := dbOf(sc, d).Schemas(ctx, pgmo.ObjectFilter{System: &user})
		var names []string
		for _, s := range schemas {
			if s.Name != d.Schema {
				names = append(names, s.Name)
			}
		}
		a.postAndWake(func() {
			if !a.schemaMoveRun.Done(seq) || !valid() {
				return
			}
			// The list must not open over what the user opened meanwhile.
			a.modals.Sync()
			if a.overlaySnapshot() != (overlayStack{}) {
				a.schemaMoveRun.Abandon()
				return
			}
			if err != nil {
				a.setStatus(fmt.Sprintf("Could not list schemas: %v", displayError(err)))
				return
			}
			if len(names) == 0 {
				a.setStatus(fmt.Sprintf("%s is the only schema in %s — nowhere to move it",
					pgsql.QuoteIdent(d.Schema), pgsql.QuoteIdent(d.DBName)))
				return
			}
			items := slicex.Map(names, func(name string) controls.MenuItem {
				return controls.MenuItem{Label: name, Action: func() {
					a.confirmMoveToSchema(sc, node, op, name, valid)
				}}
			})
			a.setStatus("")
			a.contextMenu.Show(x, y+1, items)
			a.contextMenu.MarkContext()
		})
	})
}

// schemaMoveSourceLive reports whether node, and every node above it, is
// still the tree's, names the object d did, and is on sc, still open. UI
// goroutine only.
func schemaMoveSourceLive(sc *db.ServerConn, node *explorerNode, d nodeData) bool {
	if node.data.key() != d.key() || resolveConn(node) != sc || !isConnected(sc) {
		return false
	}
	for n := node; n != nil; n = n.Parent {
		if n.Retired() {
			return false
		}
	}
	return true
}

// confirmMoveToSchema asks before the move: what names the object by its old
// schema — a function body, a search_path-less query — stops finding it.
// Views and defaults follow it, holding its OID. valid says the pick still
// stands, asked before the question and once it is answered.
func (a *App) confirmMoveToSchema(sc *db.ServerConn, node *explorerNode, op *objectOp, target string, valid func() bool) {
	if !valid() {
		return
	}
	name := objectDataName(node.data)
	a.confirmDialog().ShowConfirm("Move to Schema",
		fmt.Sprintf("Move %s %s into schema %s? Code naming it by its old schema stops finding it.",
			lowerNoun(op), name, pgsql.QuoteIdent(target)),
		func(confirmed bool) {
			if !confirmed || !valid() {
				return
			}
			data, folder := node.data, node.listingParent()
			a.runWithProgress(progressJob{
				title:   "Move to Schema",
				message: fmt.Sprintf("Moving %s %s into schema %s...", lowerNoun(op), name, pgsql.QuoteIdent(target)),
				what:    "moving an object between schemas",
				sc:      sc,
			}, func(ctx context.Context, _ progressReport) error {
				return op.move(ctx, sc, data, target)
			}, func(err error, cancelled bool) {
				switch {
				case cancelled:
					a.setStatus(fmt.Sprintf("Move of %s %s cancelled", lowerNoun(op), name))
				case err != nil:
					a.setStatus(fmt.Sprintf("Move failed: %v", displayError(err)))
					return
				default:
					a.setStatus(fmt.Sprintf("%s %s moved to schema %s", op.noun, name, pgsql.QuoteIdent(target)))
					to := data.key()
					to.Schema = target
					a.explorer.Follow(node, to)
				}
				if folder != nil {
					a.explorer.ReloadFolders(sc, sameFolderAs(folder))
				}
			})
		})
}
