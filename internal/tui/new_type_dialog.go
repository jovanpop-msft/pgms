package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
)

// new_type_dialog.go is New Type (P8.7c, a database's Types folder or a
// schema group in it, through the New Type ▸ cascade: Enum, Composite,
// Range, gossms's New Index ▸ pattern — the kind decides the pages) and New
// Domain (the Domains folder). Each is one CREATE TYPE or CREATE DOMAIN,
// then Privileges (USAGE, PUBLIC's by default) and Comment. A base type
// (CREATE TYPE … (INPUT = …)) is an extension's business and is not offered.

// ntypeKind is one entry of the cascade.
type ntypeKind struct {
	label, noun string
	// definition is the kind's own page after General, "" for none (a
	// range's options are on General).
	definition string
}

var (
	ntypeEnum      = ntypeKind{"Enum Type...", "Enum type", "Labels"}
	ntypeComposite = ntypeKind{"Composite Type...", "Composite type", "Attributes"}
	ntypeRange     = ntypeKind{"Range Type...", "Range type", ""}
	// ntypeKinds are the cascade's items, in order.
	ntypeKinds = []ntypeKind{ntypeEnum, ntypeComposite, ntypeRange}
)

// pages is the kind's page set.
func (k ntypeKind) pages() []string {
	if k.definition == "" {
		return []string{"General", "Privileges", "Comment"}
	}
	return []string{"General", k.definition, "Privileges", "Comment"}
}

// ntypePrefetch is everything New Type and New Domain read.
type ntypePrefetch struct{ inSchemaPrefetch }

func fetchNewTypePrefetch(ctx context.Context, sc *db.ServerConn, at fetchScope) (*ntypePrefetch, error) {
	base, err := fetchInSchema(ctx, sc, at.database)
	if err != nil {
		return nil, err
	}
	return &ntypePrefetch{base}, nil
}

// NewTypeDialog is the New Type dialog, of one kind per showing.
type NewTypeDialog struct {
	dbFolderDialog[ntypePrefetch]
	kind ntypeKind
}

// NewNewTypeDialog creates the dialog and wires its callbacks.
func NewNewTypeDialog(app *App) *NewTypeDialog {
	d := &NewTypeDialog{kind: ntypeEnum}
	d.initInFolder(app, newObjectConfig[ntypePrefetch]{
		title: "New Type",
		noun:  "Type",
		pages: ntypeEnum.pages(),
		fetch: fetchNewTypePrefetch,
		build: d.build,
	})
	return d
}

// showKind opens the dialog for node with kind's pages, chosen before the
// embedded show sets them.
func (d *NewTypeDialog) showKind(sc *db.ServerConn, node *explorerNode, kind ntypeKind) {
	d.kind = kind
	d.pages = kind.pages()
	d.title = "New " + kind.noun
	d.noun = kind.noun
	d.SetTitle(d.title)
	d.show(sc, node)
}

// nlabelItem is one label of an enum.
type nlabelItem struct{ label string }

// nattrItem is one attribute of a composite type.
type nattrItem struct{ name, dataType, collation string }

func (d *NewTypeDialog) build(pf *ntypePrefetch) {
	sc, dbName := d.sc, d.dbName
	r := newInSchemaRows(pf.schemas, d.schema)
	general := []propsheet.Row{
		propsheet.Section(d.kind.noun),
		r.name,
		r.schema,
		propsheet.Static("Database", dbName),
		propsheet.Note(newNameNote),
	}
	var spec func() (func(ctx context.Context, d *pgmo.Database, schema, name string) error, error)
	page := 1
	switch d.kind {
	case ntypeEnum:
		var labels *itemList[nlabelItem]
		labels, d.forms[page] = newItemList(itemListSpec[nlabelItem]{
			noun:      "label",
			nameLabel: "New label",
			headers:   []string{"Label"},
			cells:     func(l *nlabelItem) []string { return []string{l.label} },
			newItem: func(label string) (*nlabelItem, error) {
				if len(label) > maxIdentifierBytes {
					return nil, fmt.Errorf("a label is at most %d bytes; this one is %d", maxIdentifierBytes, len(label))
				}
				if err := uniqueItemName("label", label, labels.items, func(l *nlabelItem) string { return l.label }); err != nil {
					return nil, err
				}
				return &nlabelItem{label: label}, nil
			},
			heading: "Labels, in sort order",
			ordered: true,
			note:    "A label is a value, typed as it is stored: case and spaces are kept, no quotes needed. Their order is the type's sort order.",
		})
		spec = func() (func(context.Context, *pgmo.Database, string, string) error, error) {
			ls := slicex.Map(labels.items, func(l *nlabelItem) string { return l.label })
			return func(ctx context.Context, db *pgmo.Database, schema, name string) error {
				_, err := db.CreateEnumType(ctx, pgmo.CreateEnumTypeRequest{Schema: schema, Name: name, Labels: ls})
				return err
			}, nil
		}
	case ntypeComposite:
		var attrs *itemList[nattrItem]
		dataType := propsheet.Text("Data type", "", 30)
		collation := propsheet.Text("Collation", "", 30)
		attrs, d.forms[page] = newItemList(itemListSpec[nattrItem]{
			noun:    "attribute",
			headers: []string{"Attribute", "Data type", "Collation"},
			cells:   func(a *nattrItem) []string { return []string{a.name, a.dataType, a.collation} },
			newItem: func(name string) (*nattrItem, error) {
				name = pgsql.FoldIdent(name)
				if err := uniqueItemName("attribute", name, attrs.items, func(a *nattrItem) string { return a.name }); err != nil {
					return nil, err
				}
				return &nattrItem{name: name}, nil
			},
			detail: []propsheet.Row{dataType, collation},
			show: func(a *nattrItem) {
				dataType.SetValue(a.dataType)
				collation.SetValue(a.collation)
			},
			commit: func(a *nattrItem) { a.dataType, a.collation = dataType.Value(), collation.Value() },
			blank: func() {
				dataType.SetValue("")
				collation.SetValue("")
			},
			heading:       "Attributes",
			detailHeading: "Selected attribute",
			ordered:       true,
			note:          "Type the data type as SQL writes it; a collation (\"C\", pg_catalog.\"de-DE-x-icu\") only for a collatable type, blank for its own.",
		})
		spec = func() (func(context.Context, *pgmo.Database, string, string) error, error) {
			var as []pgmo.TypeAttributeSpec
			for _, a := range attrs.items {
				coll, err := qualifiedObjectName("attribute "+a.name+": Collation", a.collation)
				if err != nil {
					return nil, err
				}
				if strings.TrimSpace(a.dataType) == "" {
					return nil, fmt.Errorf("attribute %s has no data type", a.name)
				}
				as = append(as, pgmo.TypeAttributeSpec{Name: a.name, Type: strings.TrimSpace(a.dataType), Collation: coll})
			}
			return func(ctx context.Context, db *pgmo.Database, schema, name string) error {
				_, err := db.CreateCompositeType(ctx, pgmo.CreateCompositeTypeRequest{Schema: schema, Name: name, Attributes: as})
				return err
			}, nil
		}
	case ntypeRange:
		page = 0
		subtype := propsheet.Text("Subtype", "", 30)
		opclass := propsheet.Text("Subtype operator class", "", 30)
		collation := propsheet.Text("Collation", "", 30)
		canonical := propsheet.Text("Canonical function", "", 30)
		diff := propsheet.Text("Subtype difference function", "", 30)
		multirange := propsheet.Text("Multirange type name", "", 30)
		general = append(general,
			propsheet.Section("Range"),
			subtype, opclass, collation, canonical, diff, multirange,
			propsheet.Note("The subtype is the bounds' type as SQL writes it (numeric, timestamptz). The rest are names, "+
				"bare or schema.name, blank for the subtype's defaults; a blank multirange name is the server's "+
				"(the range's name with multirange for range, or _multirange appended)."))
		spec = func() (func(context.Context, *pgmo.Database, string, string) error, error) {
			req := pgmo.CreateRangeTypeRequest{Subtype: strings.TrimSpace(subtype.Value())}
			if req.Subtype == "" {
				return nil, fmt.Errorf("a range type needs its subtype")
			}
			for _, f := range []struct {
				label string
				row   *propsheet.TextRow
				dst   *pgmo.ObjectName
			}{
				{"Subtype operator class", opclass, &req.SubtypeOperatorClass},
				{"Collation", collation, &req.Collation},
				{"Canonical function", canonical, &req.Canonical},
				{"Subtype difference function", diff, &req.SubtypeDiff},
				{"Multirange type name", multirange, &req.Multirange},
			} {
				n, err := qualifiedObjectName(f.label, f.row.Value())
				if err != nil {
					return nil, err
				}
				*f.dst = n
			}
			return func(ctx context.Context, db *pgmo.Database, schema, name string) error {
				req.Schema, req.Name = schema, name
				_, err := db.CreateRangeType(ctx, req)
				return err
			}, nil
		}
	}
	d.forms[0] = propsheet.NewForm(general...)
	priv, comment := len(d.pages)-2, len(d.pages)-1

	var schema, name string
	var create func(context.Context, *pgmo.Database, string, string) error
	d.objectName = r.qualified
	d.preflight = func() error {
		var err error
		if schema, name, err = r.check(sc, "type", pf.schemas, pf.used.typeTaken); err != nil {
			return err
		}
		create, err = spec()
		return onPage(page, err)
	}
	ref := func() *pgmo.Type { return sc.Server.DatabaseRef(dbName).TypeRef(schema, name) }
	d.applyFns[0] = func(ctx context.Context) error {
		return create(ctx, sc.Server.DatabaseRef(dbName), schema, name)
	}
	d.forms[priv], d.applyFns[priv] = newPrivilegesForm(pf.roles, pgmo.SecurableType,
		func(ctx context.Context, c pgmo.PrivilegeChange) error {
			return sc.Server.DatabaseRef(dbName).ApplyPrivileges(ctx, ref().Securable(), c)
		})
	d.forms[comment], d.applyFns[comment] = newCommentForm(func(ctx context.Context, text string) error {
		return ref().SetComment(ctx, text)
	})
}

// NewDomainDialog is the New Domain dialog.
type NewDomainDialog struct {
	dbFolderDialog[ntypePrefetch]
}

// NewNewDomainDialog creates the dialog and wires its callbacks.
func NewNewDomainDialog(app *App) *NewDomainDialog {
	d := &NewDomainDialog{}
	d.initInFolder(app, newObjectConfig[ntypePrefetch]{
		title: "New Domain",
		noun:  "Domain",
		pages: []string{"General", "Constraints", "Privileges", "Comment"},
		fetch: fetchNewTypePrefetch,
		build: d.build,
	})
	return d
}

// ncheckItem is one named CHECK constraint.
type ncheckItem struct{ name, check string }

func (d *NewDomainDialog) build(pf *ntypePrefetch) {
	sc, dbName := d.sc, d.dbName
	r := newInSchemaRows(pf.schemas, d.schema)
	base := propsheet.Text("Base type", "", 30)
	collation := propsheet.Text("Collation", "", 30)
	def := propsheet.Text("Default", "", 40)
	notNull := propsheet.Check("Not null", false)
	d.forms[0] = propsheet.NewForm(
		propsheet.Section("Domain"),
		r.name,
		r.schema,
		propsheet.Static("Database", dbName),
		propsheet.Note(newNameNote),
		propsheet.Section("Definition"),
		base,
		collation,
		def,
		notNull,
		propsheet.Note("The base type as SQL writes it (text, numeric(10,2)); a collation for a collatable one, blank for its own; "+
			"the default an expression as SQL ('x', 0, now())."),
	)
	var checks *itemList[ncheckItem]
	check := propsheet.Text("Check", "", 40)
	checks, d.forms[1] = newItemList(itemListSpec[ncheckItem]{
		noun:    "constraint",
		headers: []string{"Constraint", "Check"},
		cells:   func(c *ncheckItem) []string { return []string{c.name, c.check} },
		newItem: func(name string) (*ncheckItem, error) {
			name = pgsql.FoldIdent(name)
			if err := uniqueItemName("constraint", name, checks.items, func(c *ncheckItem) string { return c.name }); err != nil {
				return nil, err
			}
			return &ncheckItem{name: name}, nil
		},
		detail:        []propsheet.Row{check},
		show:          func(c *ncheckItem) { check.SetValue(c.check) },
		commit:        func(c *ncheckItem) { c.check = check.Value() },
		blank:         func() { check.SetValue("") },
		heading:       "Check constraints",
		detailHeading: "Selected constraint",
		note:          "Each check is an expression as SQL, without CHECK's parentheses, VALUE standing for the value: VALUE > 0, VALUE ~ '^[A-Z]{2}$'.",
	})

	var req pgmo.CreateDomainRequest
	d.objectName = r.qualified
	d.preflight = func() error {
		schema, name, err := r.check(sc, "domain", pf.schemas, pf.used.typeTaken)
		if err != nil {
			return err
		}
		coll, err := qualifiedObjectName("Collation", collation.Value())
		if err != nil {
			return err
		}
		req = pgmo.CreateDomainRequest{Schema: schema, Name: name, BaseType: strings.TrimSpace(base.Value()),
			Collation: coll, Default: strings.TrimSpace(def.Value()), NotNull: notNull.Checked()}
		if req.BaseType == "" {
			return fmt.Errorf("a domain needs its base type")
		}
		for _, c := range checks.items {
			if strings.TrimSpace(c.check) == "" {
				return onPage(1, fmt.Errorf("constraint %s has no check expression", c.name))
			}
			req.Constraints = append(req.Constraints, pgmo.DomainConstraintSpec{Name: c.name, Check: strings.TrimSpace(c.check)})
		}
		return nil
	}
	ref := func() *pgmo.Domain { return sc.Server.DatabaseRef(dbName).DomainRef(req.Schema, req.Name) }
	d.applyFns[0] = func(ctx context.Context) error {
		_, err := sc.Server.DatabaseRef(dbName).CreateDomain(ctx, req)
		return err
	}
	d.forms[2], d.applyFns[2] = newPrivilegesForm(pf.roles, pgmo.SecurableDomain,
		func(ctx context.Context, c pgmo.PrivilegeChange) error {
			return sc.Server.DatabaseRef(dbName).ApplyPrivileges(ctx, ref().Securable(), c)
		})
	d.forms[3], d.applyFns[3] = newCommentForm(func(ctx context.Context, text string) error {
		return ref().SetComment(ctx, text)
	})
}

// showNewTypeDialog opens New Type of kind from the Types folder (or a
// schema group).
func (a *App) showNewTypeDialog(node *explorerNode, kind ntypeKind) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newTypeDialog().showKind(sc, node, kind)
}

// showNewDomainDialog is the Domains folder's (or a schema group's) New
// Domain....
func (a *App) showNewDomainDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newDomainDialog().show(sc, node)
}
