package tui

import (
	"context"
	"slices"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/controls/editor"
)

// completion_names.go reads the names only DDL takes (completion_ddl_names.go):
// a database's indexes, triggers and extensions, a cluster's roles, databases
// and tablespaces. One list per kind, read the first time a place takes one, as
// gossms's completion_security_load.go: a database can have an index per
// column. UI goroutine only.

// serverNameKinds are the kinds every database of a cluster has in common.
const serverNameKinds = sqlparse.DDLRole | sqlparse.DDLDatabase | sqlparse.DDLTablespace

// completionName is one such name.
type completionName struct {
	name string
	// refused is the uses the server never lets a statement have it for.
	refused sqlparse.DDLUse
	// table is what an index or a trigger is on, method and partitioned an
	// index's.
	table       pgmo.ObjectName
	method      string
	partitioned bool
}

// completionNames is one kind's list.
type completionNames struct {
	sc       *db.ServerConn // the connection the last load read through
	loading  bool
	read     bool // list is an answer, if an old one
	err      error
	loadedAt time.Time
	load     latest

	list []completionName
	// indexes are the list by schema and name, in the list of indexes.
	indexes map[pgmo.ObjectName]*completionName

	// waiters are the editors showing the loading placeholder.
	waiters []*editor.Editor
}

// completionNameSet is the lists of a database, or of a cluster, by kind.
type completionNameSet map[sqlparse.DDLKind]*completionNames

// set installs list.
func (n *completionNames) set(list []completionName) {
	n.list, n.read = list, true
	n.indexes = make(map[pgmo.ObjectName]*completionName, len(list))
	for i := range list {
		if x := &list[i]; x.method != "" {
			n.indexes[pgmo.ObjectName{Schema: x.table.Schema, Name: x.name}] = x
		}
	}
}

// closeWaiters closes the popups left on the placeholder.
func (n *completionNames) closeWaiters() {
	for _, ed := range n.waiters {
		ed.CloseCompletion()
	}
	n.waiters = nil
}

// purge drops the lists read through sc, all of them for nil.
func (s completionNameSet) purge(sc *db.ServerConn) {
	for kind, n := range s {
		if sc == nil || n.sc == sc {
			n.load.Abandon()
			n.closeWaiters()
			delete(s, kind)
		}
	}
}

// completionServerNamesFor is the cluster's lists as sc's identity sees them.
func (a *App) completionServerNamesFor(sc *db.ServerConn) completionNameSet {
	if a.completionServerNames == nil {
		a.completionServerNames = map[string]completionNameSet{}
	}
	key := connectionIdentity(sc)
	if a.completionServerNames[key] == nil {
		a.completionServerNames[key] = completionNameSet{}
	}
	return a.completionServerNames[key]
}

// purgeServerNames drops the cluster's lists read through sc, on disconnect.
func (a *App) purgeServerNames(sc *db.ServerConn) {
	for key, s := range a.completionServerNames {
		if sc.IsEntra() && key == connectionIdentity(sc) {
			s.purge(nil)
			delete(a.completionServerNames, key)
			continue
		}
		s.purge(sc)
	}
}

// reloadNames re-reads the lists of s that were ever asked for.
func (a *App) reloadNames(s completionNameSet, sc *db.ServerConn, database string) {
	for kind, n := range s {
		if n.sc != nil {
			a.startNamesLoad(s, kind, sc, database)
		}
	}
}

// startNamesLoad reads s's list of kind through sc in the background. The
// previous list answers until the new one lands.
func (a *App) startNamesLoad(s completionNameSet, kind sqlparse.DDLKind, sc *db.ServerConn, database string) {
	n := s[kind]
	n.loading, n.sc = true, sc
	ctx, seq := n.load.BeginTimeout(sc.Server.Context(), completionInventoryTimeout)
	started := time.Now()
	land := func(list []completionName, err error) {
		if !n.load.Done(seq) {
			return
		}
		n.loading, n.err = false, err
		if err == nil {
			n.loadedAt = started
			n.set(list)
		} else if !n.read {
			a.setStatus("IntelliSense: " + err.Error())
		}
		waiters := n.waiters
		n.waiters = nil
		a.refreshCompletions(waiters)
	}
	a.safegoRepair("loading IntelliSense's names", func() {
		if s[kind] == n {
			delete(s, kind)
		}
		n.closeWaiters()
	}, func() {
		list, err := readCompletionNames(ctx, sc, database, kind)
		a.postAndWake(func() { land(list, err) })
	})
}

// names is inv's list of kind, starting its read when this is the first use or
// the editor is newer than it. ready is false while there is no list to answer
// from.
func (c *sqlCompletion) names(inv *completionInventory, kind sqlparse.DDLKind) (n *completionNames, ready bool) {
	set := inv.names
	if kind&serverNameKinds != 0 {
		set = inv.serverNames
	}
	if set == nil {
		return &completionNames{}, true // a sign-in to renew: nothing is known
	}
	n = set[kind]
	if n == nil {
		n = &completionNames{}
		set[kind] = n
	}
	unread := !n.read && n.err == nil || n.read && n.loadedAt.Before(c.since) || n.sc != nil && !n.sc.IsOpen()
	if !n.loading && unread && !c.app.completionRetryHeld(n.err) && inv.sc != nil && inv.sc.IsOpen() {
		c.app.startNamesLoad(set, kind, inv.sc, inv.database)
	}
	if n.loading && c.ed != nil && !slices.Contains(n.waiters, c.ed) {
		n.waiters = append(n.waiters, c.ed)
	}
	return n, n.read || n.err != nil
}

// refusedIf is use when refused, else none.
func refusedIf(refused bool, use sqlparse.DDLUse) sqlparse.DDLUse {
	if refused {
		return use
	}
	return 0
}

// readCompletionNames reads the names of kind, and what the server refuses to do
// with each whatever the role's rights (each run on pg15 to pg19).
func readCompletionNames(ctx context.Context, sc *db.ServerConn, database string, kind sqlparse.DDLKind) ([]completionName, error) {
	d := sc.Server.DatabaseRef(database)
	switch kind {
	case sqlparse.DDLIndex:
		list, err := d.IndexNames(ctx)
		return slicex.Map(list, func(x pgmo.CatalogIndex) completionName {
			return completionName{name: x.Name, table: x.Table, method: x.Method, partitioned: x.Partitioned,
				refused: refusedIf(x.Constraint || x.Attached, sqlparse.DDLDropped) |
					refusedIf(!x.Clusterable, sqlparse.DDLClusterBy|sqlparse.DDLClusterOn) |
					refusedIf(x.Partitioned, sqlparse.DDLClusterOn) |
					refusedIf(!x.Identity, sqlparse.DDLIdentity) |
					refusedIf(!x.Constrainable, sqlparse.DDLUnique|sqlparse.DDLPrimaryKey) |
					refusedIf(x.NullsNotDistinct, sqlparse.DDLPrimaryKey)}
		}), err
	case sqlparse.DDLTrigger:
		list, err := d.TriggerNames(ctx)
		return slicex.Map(list, func(x pgmo.CatalogTrigger) completionName {
			return completionName{name: x.Name, table: x.Table, refused: refusedIf(x.Cloned, sqlparse.DDLDropped|sqlparse.DDLAltered)}
		}), err
	case sqlparse.DDLExtension:
		list, err := d.Extensions(ctx, pgmo.ObjectFilter{})
		return slicex.Map(list, func(x *pgmo.Extension) completionName { return completionName{name: x.Name} }), err
	case sqlparse.DDLIndexMethod:
		list, err := d.AccessMethods(ctx, pgmo.ObjectFilter{})
		list = slices.DeleteFunc(list, func(x *pgmo.AccessMethod) bool { return x.Kind != pgmo.AccessMethodIndex })
		return slicex.Map(list, func(x *pgmo.AccessMethod) completionName { return completionName{name: x.Name} }), err
	case sqlparse.DDLRole:
		list, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
		user := sc.User()
		return slicex.Map(list, func(x *pgmo.Role) completionName {
			return completionName{name: x.Name, refused: refusedIf(x.Name == user, sqlparse.DDLDropped) |
				refusedIf(x.IsBootstrapSuperuser(), sqlparse.DDLDropped|sqlparse.DDLOwned) |
				refusedIf(x.IsPredefined(), sqlparse.DDLDropped|sqlparse.DDLAltered|sqlparse.DDLOwned) |
				refusedIf(x.IsDatabaseOwnerRole(), sqlparse.DDLMember)}
		}), err
	case sqlparse.DDLDatabase:
		list, err := sc.Server.Databases(ctx, pgmo.ObjectFilter{})
		return slicex.Map(list, func(x *pgmo.Database) completionName {
			return completionName{name: x.Name, refused: refusedIf(x.IsTemplate, sqlparse.DDLDropped)}
		}), err
	case sqlparse.DDLTablespace:
		list, err := sc.Server.Tablespaces(ctx, pgmo.ObjectFilter{})
		return slicex.Map(list, func(x *pgmo.Tablespace) completionName {
			return completionName{name: x.Name, refused: refusedIf(x.IsSystem, sqlparse.DDLDropped) |
				refusedIf(x.Name == "pg_global", sqlparse.DDLStored)}
		}), err
	}
	return nil, nil
}
