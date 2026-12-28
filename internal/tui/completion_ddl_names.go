package tui

import (
	"slices"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/controls/editor"
)

// completion_ddl_names.go is the objects DDL names that no query does: roles,
// databases, tablespaces, extensions and access methods, which have no schema,
// then sequences, indexes and triggers. The lists are completion_names.go's;
// what the server would refuse whoever asks is left out.

// bareNameKinds are the kinds outside any schema.
const bareNameKinds = serverNameKinds | sqlparse.DDLExtension | sqlparse.DDLIndexMethod

// bareNameKind is how one of bareNameKinds is shown.
var bareNameKind = map[sqlparse.DDLKind]struct {
	detail string
	node   NodeType
}{
	sqlparse.DDLRole:        {"role", NodeLoginRole},
	sqlparse.DDLDatabase:    {"database", NodeDatabase},
	sqlparse.DDLTablespace:  {"tablespace", NodeTablespace},
	sqlparse.DDLExtension:   {"extension", NodeExtension},
	sqlparse.DDLIndexMethod: {"access method", NodeIndex},
}

// ddlKeywords is words without those inv's server does not know.
func ddlKeywords(inv *completionInventory, words []string) []string {
	if inv.lacks(pgmo.PostgreSQL17) && slices.Contains(words, "MAINTAIN") {
		return slices.DeleteFunc(slices.Clone(words), func(w string) bool { return w == "MAINTAIN" })
	}
	return words
}

// bareNameItems is the names of d's kind, one of bareNameKinds. They need no
// catalog.
func (c *sqlCompletion) bareNameItems(pos *completionPosition, inv *completionInventory, d sqlparse.DDL) (items []editor.CompletionItem, ready bool) {
	if pos.cur.MemberAccess {
		return nil, true
	}
	names, ready := c.names(inv, d.Kinds)
	kind := bareNameKind[d.Kinds]
	pl := strings.ToLower(pos.cur.Prefix)
	for _, x := range names.list {
		if x.refused&d.Use != 0 {
			continue
		}
		if current := x.name == inv.database; d.Kinds == sqlparse.DDLDatabase &&
			(d.Use == sqlparse.DDLCurrent && !current || d.Use == sqlparse.DDLDropped && current) {
			continue
		}
		if ok, partial := nameMatch(x.name, pl); ok {
			items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(x.name), Label: x.name, Detail: kind.detail,
				Icon: c.icon(kind.node), Partial: partial})
		}
	}
	return sortItems(items), ready
}

// sequenceAndIndexItems is the sequences and indexes d takes, in schema when one
// is typed.
func (c *sqlCompletion) sequenceAndIndexItems(inv *completionInventory, path []string, schema, pl string, d sqlparse.DDL, offered func(string) bool) []editor.CompletionItem {
	var items []editor.CompletionItem
	if d.Kinds&sqlparse.DDLSequence != 0 {
		for _, n := range inv.catalog.Sequences {
			if offered(n.Schema) && (d.Use != sqlparse.DDLDropped || !inv.identitySequences[n]) {
				items = c.appendObject(items, objectName{schema, n.Schema, n.Name}, inv.classVisible(path, n, nil), pl, "sequence", NodeSequence)
			}
		}
	}
	if d.Kinds&sqlparse.DDLIndex != 0 {
		names, _ := c.names(inv, sqlparse.DDLIndex)
		for _, x := range names.list {
			if offered(x.table.Schema) && x.refused&d.Use == 0 {
				n := pgmo.ObjectName{Schema: x.table.Schema, Name: x.name}
				items = c.appendObject(items, objectName{schema, n.Schema, n.Name}, inv.classVisible(path, n, names.indexes), pl,
					"index on "+x.table.Name, NodeIndex)
			}
		}
	}
	return items
}

// tableIndexItems is the indexes of d's table that its statement takes, by their
// bare names: the server takes no schema there.
func (c *sqlCompletion) tableIndexItems(pos *completionPosition, inv *completionInventory, path []string, d sqlparse.DDL, names *completionNames) []editor.CompletionItem {
	if pos.cur.MemberAccess {
		return nil
	}
	table := inv.relation(path, d.Table.Schema, d.Table.Name)
	if table == nil {
		return nil
	}
	pl := strings.ToLower(pos.cur.Prefix)
	var items []editor.CompletionItem
	for _, x := range names.list {
		if x.refused&d.Use != 0 || x.table != (pgmo.ObjectName{Schema: table.Schema, Name: table.Name}) {
			continue
		}
		if ok, partial := nameMatch(x.name, pl); ok {
			items = append(items, editor.CompletionItem{Text: pgsql.QuoteIdent(x.name), Label: x.name, Detail: x.method + " index",
				Icon: c.icon(NodeIndex), Partial: partial})
		}
	}
	return sortItems(items)
}

// classVisible reports whether a bare name finds the sequence or index n
// through path: relations, sequences and indexes share their names, and the
// first schema holding one has the name.
func (inv *completionInventory) classVisible(path []string, n pgmo.ObjectName, indexes map[pgmo.ObjectName]*completionName) bool {
	for _, s := range path {
		if s == n.Schema {
			return true
		}
		o := pgmo.ObjectName{Schema: s, Name: n.Name}
		if inv.relations[s][n.Name] != nil || inv.sequences[o] || indexes[o] != nil {
			return false
		}
	}
	return false
}

// triggerItems is the triggers d takes. One brings the ON it cannot do without,
// unless the statement has it already, which then limits them to its table's; an
// ALTER TABLE's take none.
func (c *sqlCompletion) triggerItems(pos *completionPosition, inv *completionInventory, path []string, d sqlparse.DDL, names *completionNames) []editor.CompletionItem {
	if pos.cur.MemberAccess {
		return nil
	}
	on := len(pos.after) > 0 && wordIs(pos.after[0], "on")
	target := d.Table
	if target == nil {
		target = sqlparse.OnTable(pos.after)
	}
	var table *pgmo.CatalogRelation
	if target != nil {
		if table = inv.relation(path, target.Schema, target.Name); table == nil {
			return nil
		}
	}
	pl := strings.ToLower(pos.cur.Prefix)
	var items []editor.CompletionItem
	for _, x := range names.list {
		if x.refused&d.Use != 0 || table != nil && x.table != (pgmo.ObjectName{Schema: table.Schema, Name: table.Name}) {
			continue
		}
		ok, partial := nameMatch(x.name, pl)
		if !ok {
			continue
		}
		it := editor.CompletionItem{Text: pgsql.QuoteIdent(x.name), Label: x.name, Detail: "trigger", Icon: c.icon(NodeTrigger), Partial: partial}
		if d.Table == nil {
			text, label := pgsql.QualifiedName(x.table.Schema, x.table.Name), x.table.Schema+"."+x.table.Name
			if r := inv.relation(path, "", x.table.Name); r != nil && r.Schema == x.table.Schema {
				text, label = pgsql.QuoteIdent(x.table.Name), x.table.Name
			}
			it.Label += " ON " + label
			if !on {
				it.Text += " ON " + text
			}
		}
		items = append(items, it)
	}
	return sortItems(items)
}
