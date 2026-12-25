package tui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/propsheet"
)

// new_sequence_dialog.go is New Sequence (P8.7b, a database's Sequences folder
// or a schema group in it), after gossms ffa8e8b6afc7 (new_sequence_dialog.go):
// General (name, schema, and every CREATE SEQUENCE option), Privileges and
// Comment, the last two run after the CREATE against the typed name. Needs
// CREATE on the schema picked (gate.InSchemaCreateRights), which the menu
// cannot know — it holds no schema's ACL — so the dialog refuses it.

// nseqPrefetch is everything New Sequence reads before it opens.
type nseqPrefetch struct {
	// schemas are the database's non-system schemas, in the server's order.
	schemas []*pgmo.Schema
	// existing are the sequences already there, by pgsql.QualifiedName.
	existing nameSet
	roles    []*pgmo.Role
}

func fetchNewSequencePrefetch(ctx context.Context, sc *db.ServerConn, at fetchScope) (*nseqPrefetch, error) {
	dbName := at.database
	d := sc.Server.DatabaseRef(dbName)
	system := false
	schemas, err := d.Schemas(ctx, pgmo.ObjectFilter{System: &system})
	if err != nil {
		return nil, err
	}
	seqs, err := d.Sequences(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return nil, err
	}
	roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return nil, err
	}
	return &nseqPrefetch{
		schemas:  schemas,
		existing: namesOf(seqs, func(s *pgmo.Sequence) string { return pgsql.QualifiedName(s.Schema, s.Name) }),
		roles:    roles,
	}, nil
}

// NewSequenceDialog is the New Sequence dialog.
type NewSequenceDialog struct {
	dbFolderDialog[nseqPrefetch]
}

// NewNewSequenceDialog creates the dialog and wires its callbacks.
func NewNewSequenceDialog(app *App) *NewSequenceDialog {
	d := &NewSequenceDialog{}
	d.initInFolder(app, newObjectConfig[nseqPrefetch]{
		title: "New Sequence",
		noun:  "Sequence",
		pages: []string{"General", "Privileges", "Comment"},
		fetch: fetchNewSequencePrefetch,
		build: d.build,
	})
	return d
}

// schemaPickerItems is a New dialog's Schema row's items, and the one it
// starts at: start (the schema group it was opened from) when there, else
// public, else the first.
func schemaPickerItems(schemas []*pgmo.Schema, start string) ([]string, int) {
	names := slicex.Map(schemas, func(s *pgmo.Schema) string { return s.Name })
	for _, want := range []string{start, "public"} {
		if i := slices.Index(names, want); want != "" && i >= 0 {
			return names, i
		}
	}
	return names, 0
}

// schemaCreateRefusal is why the connected role may not create in schema s,
// "" when it may (or the probe does not know).
func schemaCreateRefusal(sc *db.ServerConn, s *pgmo.Schema) string {
	t := gate.Target{Owner: s.Owner, Grants: s.Privileges}
	if gate.RightsAllow(gate.FactsOf(sc), t, gate.InSchemaCreateRights()...) {
		return ""
	}
	return fmt.Sprintf("creating in schema %s requires %s", pgsql.QuoteIdent(s.Name),
		strings.TrimPrefix(gate.RequiresText(gate.FactsOf(sc), t, gate.InSchemaCreateRights()...), "Requires "))
}

// nseqRows are the General page's rows, which the request is read from.
type nseqRows struct {
	name                                        *propsheet.TextRow
	schema, dataType                            *propsheet.SelectRow
	start, increment, minValue, maxValue, cache *propsheet.TextRow
	cycle, unlogged                             *propsheet.CheckRow
}

func (d *NewSequenceDialog) build(pf *nseqPrefetch) {
	sc, dbName := d.sc, d.dbName
	schemas, at := schemaPickerItems(pf.schemas, d.schema)
	var r nseqRows
	r.name = newNameRow("Name")
	r.schema = propsheet.Select("Schema", schemas, at)
	r.dataType = propsheet.Select("Data type", sequenceTypes, slices.Index(sequenceTypes, "bigint"))
	num := func(label, v string, blank, nonZero bool) *propsheet.TextRow {
		row := propsheet.Text(label, v, 22)
		sequenceValue(row, blank, nonZero, r.dataType.Value)
		return row
	}
	r.start = num("Start value", "", true, false)
	r.increment = num("Increment by", "1", false, true)
	r.minValue = num("Minimum value", "", true, false)
	r.maxValue = num("Maximum value", "", true, false)
	r.cache = propsheet.Int("Cache", 1, 1, math.MaxInt64, "values")
	r.cycle = propsheet.Check("Cycle", false)
	r.unlogged = propsheet.Check("Unlogged", false)

	d.forms[0] = propsheet.NewForm(
		propsheet.Section("Sequence"),
		r.name,
		r.schema,
		propsheet.Static("Database", dbName),
		r.unlogged,
		propsheet.Note(newNameNote),
		propsheet.Section("Values"),
		r.dataType,
		r.start,
		r.increment,
		r.minValue,
		r.maxValue,
		r.cache,
		r.cycle,
		propsheet.Note("Leave a value blank for the server's default: an ascending sequence runs from 1 to the type's largest value, a descending one from -1 down to its smallest, starting at the end it counts from."),
	)

	var req pgmo.CreateSequenceRequest
	d.objectName = func() string { return pgsql.QualifiedName(r.schema.Value(), typedName(r.name)) }
	d.preflight = func() error {
		schemaName := r.schema.Value()
		i := slices.IndexFunc(pf.schemas, func(s *pgmo.Schema) bool { return s.Name == schemaName })
		if i < 0 {
			return fmt.Errorf("the database has no schema to create the sequence in")
		}
		name := typedName(r.name)
		if err := checkNewName("sequence", name, func(n string) bool {
			return pf.existing.has(pgsql.QualifiedName(schemaName, n))
		}, "in schema "+pgsql.QuoteIdent(schemaName)); err != nil {
			return err
		}
		if why := schemaCreateRefusal(sc, pf.schemas[i]); why != "" {
			return errors.New(why)
		}
		opts, err := newSequenceOptions(r)
		if err != nil {
			return err
		}
		req = pgmo.CreateSequenceRequest{Schema: schemaName, Name: name, Unlogged: r.unlogged.Checked(), SequenceOptions: opts}
		return nil
	}
	ref := func() *pgmo.Sequence { return sc.Server.DatabaseRef(dbName).SequenceRef(req.Schema, req.Name) }
	d.applyFns[0] = func(ctx context.Context) error {
		_, err := sc.Server.DatabaseRef(dbName).CreateSequence(ctx, req)
		return err
	}
	d.forms[1], d.applyFns[1] = newPrivilegesForm(pf.roles, pgmo.SecurableSequence,
		func(ctx context.Context, c pgmo.PrivilegeChange) error {
			return sc.Server.DatabaseRef(dbName).ApplyPrivileges(ctx, ref().Securable(), c)
		})
	d.forms[2], d.applyFns[2] = newCommentForm(func(ctx context.Context, text string) error {
		return ref().SetComment(ctx, text)
	})
}

// newSequenceOptions reads the Values rows into CREATE SEQUENCE's options,
// refusing what the server would: the rows' own validators run first, then
// the bounds as the server works them out — a blank one its default for the
// direction, the start defaulting to the bound counted from.
func newSequenceOptions(r nseqRows) (pgmo.SequenceOptions, error) {
	for _, row := range []*propsheet.TextRow{r.start, r.increment, r.minValue, r.maxValue, r.cache} {
		if err := row.Validate(); err != nil {
			return pgmo.SequenceOptions{}, err
		}
	}
	opt := func(row *propsheet.TextRow) *int64 {
		if strings.TrimSpace(row.Value()) == "" {
			return nil
		}
		n, _ := row.IntValue()
		return &n
	}
	o := pgmo.SequenceOptions{
		Start:     opt(r.start),
		Increment: opt(r.increment),
		MinValue:  opt(r.minValue),
		MaxValue:  opt(r.maxValue),
	}
	// What CREATE SEQUENCE would take naming none is left out: AS bigint,
	// INCREMENT BY 1, CACHE 1, NO CYCLE.
	dt := r.dataType.Value()
	if dt != "bigint" {
		o.DataType = dt
	}
	inc := *o.Increment
	if inc == 1 {
		o.Increment = nil
	}
	if c := opt(r.cache); c != nil && *c != 1 {
		o.Cache = c
	}
	if r.cycle.Checked() {
		o.Cycle = new(true)
	}
	typeLo, typeHi, _ := sequenceRange(dt)
	lo, hi := int64(1), typeHi
	if inc < 0 {
		lo, hi = typeLo, -1
	}
	if o.MinValue != nil {
		lo = *o.MinValue
	}
	if o.MaxValue != nil {
		hi = *o.MaxValue
	}
	if lo >= hi {
		return o, fmt.Errorf("the minimum value (%d) must be less than the maximum (%d)", lo, hi)
	}
	if o.Start != nil && (*o.Start < lo || *o.Start > hi) {
		return o, fmt.Errorf("the start value (%d) must lie between the minimum (%d) and the maximum (%d)", *o.Start, lo, hi)
	}
	return o, nil
}

// showNewSequenceDialog is the Sequences folder's (or a schema group's) New
// Sequence....
func (a *App) showNewSequenceDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newSequenceDialog().show(sc, node)
}
