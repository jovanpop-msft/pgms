package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
)

// new_index_dialog.go is New Index (P8.7c, a table's or materialized view's
// Indexes folder), after gossms ffa8e8b6afc7 (new_index_dialog.go) adapted:
// PostgreSQL has no clustered or columnstore kinds, so there is no cascade —
// the access method is a picker. General (name, method, UNIQUE, NULLS NOT
// DISTINCT, CONCURRENTLY, INCLUDE, WHERE), Columns (key columns or
// expressions, each's order, nulls, operator class and collation), Storage
// (tablespace, WITH parameters) — one CREATE INDEX — then Comment. An index
// has no ACL of its own, so no Privileges page. It needs ownership of the
// relation (the menu's gate) and CREATE on its schema (refused at OK).

// relationRead is what a relation-folder New dialog reads of its relation.
type relationRead struct {
	owner     string
	grants    []pgmo.PrivilegeGrant
	columns   []string
	partition bool // a partitioned table
	rowSec    bool // a table's RowSecurity
	// triggers and policies are the names of the relation's, read when
	// asked for.
	triggers, policies nameSet
}

// relationParts are what readRelation reads besides the relation and its
// columns.
type relationParts struct{ triggers, policies bool }

// readRelation reads the relation at, of node type rel, in database dbName:
// its owner, ACL and columns, and the parts asked for.
func readRelation(ctx context.Context, sc *db.ServerConn, dbName string, rel NodeType, at pgmo.ObjectName, parts relationParts) (relationRead, error) {
	d := sc.Server.DatabaseRef(dbName)
	var r relationRead
	var cols []*pgmo.Column
	var trigs []*pgmo.Trigger
	switch rel {
	case NodeTable:
		t, err := d.TableByName(ctx, at.Schema, at.Name)
		if err != nil {
			return r, err
		}
		r.owner, r.grants, r.partition, r.rowSec = t.Owner, t.Privileges, t.IsPartitioned(), t.RowSecurity
		if cols, err = t.Columns(ctx); err != nil {
			return r, err
		}
		if parts.triggers {
			if trigs, err = t.Triggers(ctx); err != nil {
				return r, err
			}
		}
		if parts.policies {
			ps, err := t.Policies(ctx)
			if err != nil {
				return r, err
			}
			r.policies = namesOf(ps, func(p *pgmo.Policy) string { return p.Name })
		}
	case NodeView:
		v, err := d.ViewByName(ctx, at.Schema, at.Name)
		if err != nil {
			return r, err
		}
		r.owner, r.grants = v.Owner, v.Privileges
		if cols, err = v.Columns(ctx); err != nil {
			return r, err
		}
		if parts.triggers {
			if trigs, err = v.Triggers(ctx); err != nil {
				return r, err
			}
		}
	case NodeMaterializedView:
		m, err := d.MaterializedViewByName(ctx, at.Schema, at.Name)
		if err != nil {
			return r, err
		}
		r.owner, r.grants = m.Owner, m.Privileges
		if cols, err = m.Columns(ctx); err != nil {
			return r, err
		}
	case NodeForeignTable:
		t, err := d.ForeignTableByName(ctx, at.Schema, at.Name)
		if err != nil {
			return r, err
		}
		r.owner, r.grants = t.Owner, t.Privileges
		if cols, err = t.Columns(ctx); err != nil {
			return r, err
		}
		if parts.triggers {
			if trigs, err = t.Triggers(ctx); err != nil {
				return r, err
			}
		}
	default:
		return r, fmt.Errorf("%s is not a relation", nodeTypeName(rel))
	}
	for _, c := range cols {
		r.columns = append(r.columns, c.Name)
	}
	if parts.triggers {
		r.triggers = namesOf(trigs, func(t *pgmo.Trigger) string { return t.Name })
	}
	return r, nil
}

// nidxPrefetch is everything New Index reads.
type nidxPrefetch struct {
	inSchemaPrefetch
	rel         relationRead
	tablespaces []string
}

// NewIndexDialog is the New Index dialog.
type NewIndexDialog struct {
	relFolderDialog[nidxPrefetch]
}

// NewNewIndexDialog creates the dialog and wires its callbacks.
func NewNewIndexDialog(app *App) *NewIndexDialog {
	d := &NewIndexDialog{}
	d.initOnRelation(app, newObjectConfig[nidxPrefetch]{
		title: "New Index",
		noun:  "Index",
		pages: []string{"General", "Columns", "Storage", "Comment"},
		fetch: fetchNewIndexPrefetch,
		build: d.build,
	})
	return d
}

// fetchNewIndexPrefetch reads the schemas, the names in use, the relation
// and the tablespaces.
func fetchNewIndexPrefetch(ctx context.Context, sc *db.ServerConn, at fetchScope) (*nidxPrefetch, error) {
	base, err := fetchInSchema(ctx, sc, at.database)
	if err != nil {
		return nil, err
	}
	rel, err := readRelation(ctx, sc, at.database, at.relationType, at.relation, relationParts{})
	if err != nil {
		return nil, err
	}
	ts, err := tablespaceNames(ctx, sc)
	if err != nil {
		return nil, err
	}
	return &nidxPrefetch{inSchemaPrefetch: base, rel: rel, tablespaces: ts}, nil
}

// indexMethods are the Method picker's access methods, btree first: the
// core ones; an extension's is typed as SQL elsewhere (P9's editor).
var indexMethods = []string{"btree", "hash", "gist", "spgist", "gin", "brin"}

// nikeyItem is one key column (or expression) of the Columns page.
type nikeyItem struct {
	// column is a column's name, expression an expression's text (typed in
	// parentheses); exactly one is set.
	column, expression        string
	descending                bool
	nulls                     int // 0 the order's default, 1 FIRST, 2 LAST
	opclass, collation, label string
}

// indexKeysPage builds the Columns page over the relation's columns.
func indexKeysPage(columns []string) (*itemList[nikeyItem], *propsheet.Form) {
	var l *itemList[nikeyItem]
	desc := propsheet.Check("Descending", false)
	nulls := propsheet.Select("Nulls", []string{"(default)", "NULLS FIRST", "NULLS LAST"}, 0)
	opclass := propsheet.Text("Operator class", "", 30)
	collation := propsheet.Text("Collation", "", 30)
	l, f := newItemList(itemListSpec[nikeyItem]{
		noun:      "key column",
		nameLabel: "Column or (expression)",
		headers:   []string{"Key", "Order", "Nulls", "Operator class"},
		cells: func(k *nikeyItem) []string {
			order := "ASC"
			if k.descending {
				order = "DESC"
			}
			return []string{k.label, order, []string{"", "FIRST", "LAST"}[k.nulls], k.opclass}
		},
		newItem: func(typed string) (*nikeyItem, error) {
			t := strings.TrimSpace(typed)
			if strings.HasPrefix(t, "(") && strings.HasSuffix(t, ")") {
				return &nikeyItem{expression: strings.TrimSpace(t[1 : len(t)-1]), label: t}, nil
			}
			name := pgsql.FoldIdent(t)
			if !slices.Contains(columns, name) {
				return nil, fmt.Errorf("the relation has no column %s; type an expression in parentheses", pgsql.QuoteIdent(name))
			}
			if slices.ContainsFunc(l.items, func(k *nikeyItem) bool { return k.column == name }) {
				return nil, fmt.Errorf("column %s is already a key", pgsql.QuoteIdent(name))
			}
			return &nikeyItem{column: name, label: pgsql.QuoteIdent(name)}, nil
		},
		detail: []propsheet.Row{desc, nulls, opclass, collation},
		show: func(k *nikeyItem) {
			desc.SetChecked(k.descending)
			nulls.SetSelected(k.nulls)
			opclass.SetValue(k.opclass)
			collation.SetValue(k.collation)
		},
		commit: func(k *nikeyItem) {
			k.descending, k.nulls = desc.Checked(), max(nulls.Selected(), 0)
			k.opclass, k.collation = opclass.Value(), collation.Value()
		},
		blank: func() {
			opclass.SetValue("")
			collation.SetValue("")
		},
		heading:       "Key columns",
		detailHeading: "Selected key",
		ordered:       true,
		note: "Add a column by name (" + strings.Join(quotedNames(columns), ", ") + ") or an expression in parentheses: (lower(email)). " +
			"Operator class and collation are names, bare or schema.name, blank for the type's defaults.",
	})
	return l, f
}

// quotedNames is names each as SQL writes it.
func quotedNames(names []string) []string {
	return slicex.Map(names, pgsql.QuoteIdent)
}

// indexColumn is the key as CREATE INDEX takes it, or why it cannot be
// written.
func (k *nikeyItem) indexColumn() (pgmo.IndexColumn, error) {
	c := pgmo.IndexColumn{Column: k.column, Expression: k.expression, Descending: k.descending}
	if k.expression == "" && k.column == "" {
		return c, errors.New("an empty index key")
	}
	switch k.nulls {
	case 1:
		c.NullsFirst = new(true)
	case 2:
		c.NullsFirst = new(false)
	}
	var err error
	if c.OperatorClass, err = qualifiedObjectName("key "+k.label+": Operator class", k.opclass); err != nil {
		return c, err
	}
	if c.Collation, err = qualifiedObjectName("key "+k.label+": Collation", k.collation); err != nil {
		return c, err
	}
	return c, nil
}

func (d *NewIndexDialog) build(pf *nidxPrefetch) {
	sc, dbName, schema, table, relType := d.sc, d.dbName, d.schema, d.table, d.relationType
	name := newNameRow("Name")
	method := propsheet.Select("Method", indexMethods, 0)
	unique := propsheet.Check("Unique", false)
	nnd := propsheet.Check("Nulls not distinct", false)
	concurrently := propsheet.Check("Concurrently", false)
	include := propsheet.Text("Include", "", 40)
	where := propsheet.Text("Where", "", 40)
	d.forms[0] = propsheet.NewForm(
		propsheet.Section("Index"),
		name,
		d.relationRow(),
		propsheet.Static("Schema", schema),
		propsheet.Note("Type the name as SQL would: bare is lowered, \"Quoted\" keeps its case. Blank lets the server name it (table_column_idx); "+
			"it goes in its "+d.relationNoun()+"'s schema."),
		propsheet.Section("Options"),
		method,
		unique,
		nnd,
		concurrently,
		include,
		where,
		propsheet.Note("Unique refuses two equal keys; Nulls not distinct makes NULLs equal too. Concurrently builds without "+
			"blocking writes, more slowly, and a failure leaves an invalid index to drop. Include lists columns stored "+
			"but not keyed (btree, gist, spgist), comma-separated; Where makes a partial index, an expression as SQL."),
	)
	keys, keyForm := indexKeysPage(pf.rel.columns)
	d.forms[1] = keyForm
	ts := propsheet.Select("Tablespace", append([]string{"(database default)"}, pf.tablespaces...), 0)
	var options func() []pgmo.ParameterSetting
	d.forms[2], options = newParametersForm("Storage parameters",
		"WITH (…): fillfactor, deduplicate_items, fastupdate, pages_per_range… as the method takes them.",
		propsheet.Section("Location"), ts)

	var req pgmo.CreateIndexRequest
	writes := func() indexCreator {
		if relType == NodeMaterializedView {
			return sc.Server.DatabaseRef(dbName).MaterializedViewRef(schema, table)
		}
		return sc.Server.DatabaseRef(dbName).TableRef(schema, table)
	}
	d.objectName = func() string {
		if n := typedName(name); n != "" {
			return pgsql.QualifiedName(schema, n)
		}
		return "on " + pgsql.QualifiedName(schema, table)
	}
	d.preflight = func() error {
		req = pgmo.CreateIndexRequest{Name: typedName(name), Unique: unique.Checked(),
			NullsNotDistinct: nnd.Checked(), Concurrently: concurrently.Checked(),
			Predicate: strings.TrimSpace(where.Value()), Options: options()}
		if req.Name != "" {
			if err := checkNewName("index", req.Name, func(n string) bool { return pf.used.indexTaken(schema, n) },
				"in schema "+pgsql.QuoteIdent(schema)); err != nil {
				return err
			}
		}
		i := slices.IndexFunc(pf.schemas, func(s *pgmo.Schema) bool { return s.Name == schema })
		if i < 0 {
			return fmt.Errorf("schema %s is not readable here", pgsql.QuoteIdent(schema))
		}
		if why := schemaCreateRefusal(sc, pf.schemas[i]); why != "" {
			return errors.New(why)
		}
		if req.Name == "" && d.forms[3].Dirty() {
			return errors.New("name the index to give it a comment: the server's own name is not known until it exists")
		}
		if req.NullsNotDistinct && !req.Unique {
			return errors.New("tick Unique too: Nulls not distinct is a unique index's")
		}
		if m := method.Value(); m != "btree" {
			req.Method = m
		}
		if ts.Selected() > 0 {
			req.Tablespace = ts.Value()
		}
		var err error
		if req.Include, err = identifierList("Include", include.Value()); err != nil {
			return err
		}
		if len(keys.items) == 0 {
			return onPage(1, errors.New("an index needs a key: add a column or an expression on the Columns page"))
		}
		for _, k := range keys.items {
			c, err := k.indexColumn()
			if err != nil {
				return onPage(1, err)
			}
			req.Columns = append(req.Columns, c)
		}
		return nil
	}
	d.applyFns[0] = func(ctx context.Context) error { return writes().CreateIndex(ctx, req) }
	d.remains = func(err error) string {
		if !req.Concurrently || !failedBuilding(err) {
			return ""
		}
		return "An invalid index may be left, to drop before trying again"
	}
	d.forms[3], d.applyFns[3] = newCommentForm(func(ctx context.Context, text string) error {
		return writes().SetIndexComment(ctx, req.Name, text)
	})
}

// failedBuilding reports a CREATE INDEX CONCURRENTLY that may have failed once
// its index was in the catalog, where it stays, invalid (a duplicate key, an
// expression failing on a row, a lock timeout). A refusal of the statement
// itself comes before that: class 42 (syntax, names, privileges), 0A (what the
// method lacks), 22023 (a storage parameter), 25 (a transaction block). Probed
// on pg15 and pg18.
func failedBuilding(err error) bool {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pe.Code != "22023" &&
		!slices.ContainsFunc([]string{"42", "0A", "25"}, func(class string) bool { return strings.HasPrefix(pe.Code, class) })
}

// indexCreator is the relation New Index writes through: a table's or a
// materialized view's handle.
type indexCreator interface {
	CreateIndex(ctx context.Context, req pgmo.CreateIndexRequest) error
	SetIndexComment(ctx context.Context, name, text string) error
}

// showNewIndexDialog is a table's or materialized view's Indexes folder's
// New Index....
func (a *App) showNewIndexDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newIndexDialog().show(sc, node)
}
