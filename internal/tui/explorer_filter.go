package tui

import (
	"fmt"
	"maps"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
)

// explorer_filter.go is the model behind Object Explorer's folder filter
// (SSMS's "Filter Settings", gossms's explorer_filter.go at 765e0891e2a3):
// what a folder can be filtered on, how a filter reaches the server, and
// where it is remembered. The editing dialog is in filter_dialog.go.
//
// A filter is applied at fetch time, never at draw time, and only by the
// server: the folder's loader hands it to pgmo as an ObjectFilter
// (docs/db-rules.md: pgMS never filters rows itself). gossms keeps a client
// pass as the authority and pushes down only what it can; here pgmo's
// filter is the only meaning, so changing or clearing a filter always goes
// through a folder reload (App.applyNodeFilter).
//
// Its text is typed input: pgmo folds it as PostgreSQL reads an identifier
// (cust and CUST find customers, "Cust" finds Customers alone) and then
// matches exactly — not gossms's case-insensitive match (docs/decisions.md §
// Filters fold typed text, then match exactly). PostgreSQL records no
// creation date, so gossms's Creation Date criterion and its date and
// True/False kinds do not carry over.

// filterPropID names one property a folder's children can be filtered on:
// one of pgmo.ObjectFilter's text criteria.
type filterPropID int

const (
	fpName filterPropID = iota
	fpSchema
)

// filterProp is one filterable property, as the dialog lists it.
type filterProp struct {
	id   filterPropID
	name string
}

// filterOp is one comparison a criterion makes: pgmo's TextOp, under the
// dialog's names.
type filterOp int

const (
	opContains filterOp = iota
	opNotContains
	opEquals
	opNotEquals
)

var filterOpNames = map[filterOp]string{
	opContains:    "Contains",
	opNotContains: "Does not contain",
	opEquals:      "Equals",
	opNotEquals:   "Does not equal",
}

func (o filterOp) String() string { return filterOpNames[o] }

// filterOps is the operators the dialog offers, in its order; the first is
// the default, as in SSMS.
var filterOps = []filterOp{opContains, opNotContains, opEquals, opNotEquals}

// textOp is o as pgmo's operator.
func (o filterOp) textOp() pgmo.TextOp {
	switch o {
	case opNotContains:
		return pgmo.TextNotContains
	case opEquals:
		return pgmo.TextEquals
	case opNotEquals:
		return pgmo.TextNotEquals
	}
	return pgmo.TextContains
}

// filterProps returns the properties a folder of type t offers, or nil when
// the folder can't be filtered (also how callers decide whether to offer the
// Filter menu items).
//
// Only folders whose listing takes a pgmo.ObjectFilter, and only the
// criteria that listing has a column for (pgmo's filterColumns): Schema on
// the schema-scoped families and Extensions (the schema it is installed
// in); Name alone where an object has no schema. A relation's folders
// (Columns, Indexes…) read through methods taking no filter, and a group
// (Group by Schema) is its folder's children, so neither is offered one.
func filterProps(t NodeType) []filterProp {
	name := filterProp{id: fpName, name: "Name"}
	schema := filterProp{id: fpSchema, name: "Schema"}

	switch t {
	case NodeTables, NodeSystemTables, NodeViews, NodeSystemViews,
		NodeMaterializedViews, NodeForeignTables,
		NodeFunctions, NodeSystemFunctions, NodeProcedures,
		NodeAggregates, NodeSystemAggregates, NodeSequences,
		NodeDataTypes, NodeSystemDataTypes, NodeDomains, NodeSystemDomains,
		NodeExtensions:
		return []filterProp{name, schema}
	// A schema's name is its schema: pgmo compares both against nspname, so
	// a Schema row would only repeat Name.
	case NodeSchemas, NodeSystemSchemas,
		NodeEventTriggers, NodeForeignDataWrappers, NodePublications, NodeSubscriptions,
		NodeDatabases, NodeTemplateDatabases,
		NodeLoginRoles, NodeGroupRoles, NodeSystemRoles,
		NodeTablespaces, NodeSettings:
		return []filterProp{name}
	}
	return nil
}

// filterCriterion is one property/operator/value triple. value is the text
// as typed, trimmed; pgmo folds it.
type filterCriterion struct {
	prop  filterProp
	op    filterOp
	value string
}

// nodeFilter is a folder's live filter. nil means unfiltered; the dialog
// drops empty rows, so a non-nil filter has at least one criterion. Never
// changed once built: a fetch's snapshot shares it with the live node.
type nodeFilter struct {
	criteria []filterCriterion
}

// active reports whether f filters anything; nil-safe, so callers can ask it
// of any folder node's Filter field.
func (f *nodeFilter) active() bool { return f != nil && len(f.criteria) > 0 }

// summary renders the filter for the status line, each value as typed —
// its quotes are meaningful (`"Cust"` keeps the case) — e.g. `Name contains
// cust, Schema equals "Sales"`.
func (f *nodeFilter) summary() string {
	if !f.active() {
		return ""
	}
	parts := slicex.Map(f.criteria, func(c filterCriterion) string {
		return fmt.Sprintf("%s %s %s", c.prop.name, strings.ToLower(c.op.String()), c.value)
	})
	return strings.Join(parts, ", ")
}

// objectFilter is base — the loader's own narrowing (a System half) —
// further narrowed by f's criteria. Every criterion is AND-ed, as pgmo's
// are and SSMS's rows are. base's slices are not written into.
func (f *nodeFilter) objectFilter(base pgmo.ObjectFilter) pgmo.ObjectFilter {
	if !f.active() {
		return base
	}
	out := base
	out.Name = append([]pgmo.TextCriterion(nil), base.Name...)
	out.Schema = append([]pgmo.TextCriterion(nil), base.Schema...)
	for _, c := range f.criteria {
		crit := pgmo.TextCriterion{Op: c.op.textOp(), Value: c.value}
		switch c.prop.id {
		case fpSchema:
			out.Schema = append(out.Schema, crit)
		default:
			out.Name = append(out.Name, crit)
		}
	}
	return out
}

// validFilterValue reports why a typed value is no criterion, or nil: a
// value that folds to nothing (`""`) would leave the folder labelled
// "(filtered)" over an unfiltered list, since pgmo drops it.
func validFilterValue(v string) error {
	if pgsql.FoldIdent(v) == "" {
		return fmt.Errorf("enter a name, not an empty quoted one")
	}
	return nil
}

// filterKey identifies a filterable folder by what it is, not by the
// *explorerNode holding it, since disconnecting drops the subtree and
// reconnecting builds fresh nodes. The connection's IdentityKey (cluster
// and sign-in), the database, and the folder type.
type filterKey struct {
	conn   string
	dbName string
	typ    NodeType
}

func newFilterKey(sc *db.ServerConn, d nodeData) filterKey {
	return filterKey{conn: connectionIdentity(sc), dbName: d.DBName, typ: d.Type}
}

// rememberFilter records (nil f forgets) a folder's filter so a reconnect, or
// a Refresh of a folder above it, within the session comes back filtered, as
// SSMS does. Nothing is persisted.
func (a *App) rememberFilter(sc *db.ServerConn, d nodeData, f *nodeFilter) {
	if sc == nil || sc.IsEntra() && !sc.EntraActive() {
		return
	}
	a.filterMu.Lock()
	defer a.filterMu.Unlock()
	if !f.active() {
		delete(a.savedFilters, newFilterKey(sc, d))
		return
	}
	if a.savedFilters == nil {
		a.savedFilters = make(map[filterKey]*nodeFilter)
	}
	a.savedFilters[newFilterKey(sc, d)] = f
}

// renameDatabaseFilters moves the filters remembered for one of sc's
// databases to its new name; newName "" forgets them, for a dropped one: a
// database created later under the name would open filtered.
func (a *App) renameDatabaseFilters(sc *db.ServerConn, oldName, newName string) {
	conn := connectionIdentity(sc)
	a.filterMu.Lock()
	defer a.filterMu.Unlock()
	moved := make(map[filterKey]*nodeFilter)
	for k, f := range a.savedFilters {
		if k.conn == conn && k.dbName == oldName {
			delete(a.savedFilters, k)
			k.dbName = newName
			moved[k] = f
		}
	}
	if newName != "" {
		maps.Copy(a.savedFilters, moved)
	}
}

func (a *App) forgetEntraFilters(sc *db.ServerConn) {
	key := connectionIdentity(sc)
	a.filterMu.Lock()
	defer a.filterMu.Unlock()
	for k := range a.savedFilters {
		if k.conn == key {
			delete(a.savedFilters, k)
		}
	}
}

// restoreFilters reattaches remembered filters to freshly loaded folder
// nodes. Called from fetchChildren on the loading goroutine, before the
// children are published: a folder's filter must be in place before its own
// children are fetched, or it would be labelled "(filtered)" over an
// unfiltered list.
func (a *App) restoreFilters(sc *db.ServerConn, children []*explorerNode) {
	a.filterMu.Lock()
	defer a.filterMu.Unlock()
	if len(a.savedFilters) == 0 {
		return
	}
	for _, c := range children {
		if len(filterProps(c.data.Type)) == 0 {
			continue
		}
		if f, ok := a.savedFilters[newFilterKey(sc, c.data)]; ok {
			c.data.Filter = f
		}
	}
}

// applyNodeFilter installs f (nil to clear) on a folder node and reloads it.
// The reload reads with the filter, and the rebuild repaints the
// "(filtered)" label suffix even while collapsed.
//
// A folder a background reload replaced under the dialog is refused: its
// replacement never got the filter (gossms 688a309).
func (a *App) applyNodeFilter(node *explorerNode, f *nodeFilter) {
	if node.Retired() {
		a.setStatus("Folder changed; reopen Filter Settings")
		return
	}
	if !a.requireConn(resolveConn(node)) {
		return
	}
	node.data.Filter = f
	a.rememberFilter(resolveConn(node), node.data, f)
	a.explorer.Reload(node)
	a.explorer.rebuild()
	if f.active() {
		a.setStatus(fmt.Sprintf("Filter applied to %s: %s", node.label, f.summary()))
		return
	}
	a.setStatus(fmt.Sprintf("Filter removed from %s", node.label))
}
