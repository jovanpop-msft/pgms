package cmd

import (
	"context"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
)

// object_describe.go is object describe: gossms's object_describe.go over
// pgmo's per-family reads. gossms's created/modified dates have no
// PostgreSQL counterpart (the catalog keeps none), nor its hidden-definition
// warnings: PostgreSQL shows every role the catalog, definitions included.

func (d Deps) objectDescribe(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	res := &output.Result{}
	dbase, o, done, err := d.lookupObject(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer done()

	res.Fields = append(objectFields(o),
		output.Field{Key: "oid", Value: strconv.FormatUint(uint64(o.OID), 10)},
	)
	var describe func(context.Context, *pgmo.Database, *pgmo.SearchResult, *output.Result) error
	switch kindOf(o.Type) {
	case kindTable:
		describe = describeTable
	case kindView:
		describe = describeView
	case kindMaterializedView:
		describe = describeMaterializedView
	case kindForeignTable:
		describe = describeForeignTable
	case kindSequence:
		describe = describeSequence
	case kindFunction:
		describe = describeFunction
	case kindProcedure:
		describe = describeProcedure
	case kindAggregate:
		describe = describeAggregate
	case kindTrigger:
		describe = describeTrigger
	case kindType:
		describe = describeType
	case kindDomain:
		describe = describeDomain
	}
	if describe != nil {
		if err := describe(ctx, dbase, o, res); err != nil {
			return res, readError(err)
		}
	}
	return res, nil
}

// commonFields is what every kind's record has after objectFields and oid:
// owner ("" for a trigger, which has none of its own), whether it is in a
// system schema, its extension, its comment.
func commonFields(o *pgmo.SearchResult, owner, comment string) []output.Field {
	f := []output.Field{}
	if kindOf(o.Type) != kindTrigger {
		f = append(f, output.Field{Key: "owner", Value: owner})
	}
	return append(f,
		output.Field{Key: "isSystem", Value: boolText(o.IsSystem)},
		output.Field{Key: "extension", Value: o.Extension, Null: o.Extension == ""},
		output.Field{Key: "comment", Value: comment, Null: comment == ""},
	)
}

// textField is s as a record field, null when empty.
func textField(key, s string) output.Field { return output.Field{Key: key, Value: s, Null: s == ""} }

// rowEstimateField is the planner's row count, null before the first
// VACUUM, ANALYZE or CREATE INDEX.
func rowEstimateField(n int64) output.Field {
	if n < 0 {
		return output.Field{Key: "rowEstimate", Null: true}
	}
	return output.Field{Key: "rowEstimate", Value: strconv.FormatInt(n, 10)}
}

// qualifiedNames is names as a comma-separated list, each quoted.
func qualifiedNames(names []pgmo.ObjectName) string {
	out := slicex.Map(names, func(n pgmo.ObjectName) string { return n.QualifiedName() })
	return strings.Join(out, ", ")
}

func describeTable(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	t, err := dbase.TableByName(ctx, o.Schema, o.Name)
	if err != nil {
		return err
	}
	res.Fields = append(res.Fields, commonFields(o, t.Owner, t.Comment)...)
	res.Fields = append(res.Fields,
		output.Field{Key: "partitioned", Value: boolText(t.IsPartitioned())},
		output.Field{Key: "persistence", Value: t.Persistence.String()},
		rowEstimateField(t.RowEstimate),
		textField("partitionKey", t.PartitionKey),
		textField("partitionBound", t.PartitionBound),
		textField("inherits", qualifiedNames(t.Parents)),
		textField("tablespace", t.Tablespace),
		output.Field{Key: "rowSecurity", Value: boolText(t.RowSecurity)},
		output.Field{Key: "forceRowSecurity", Value: boolText(t.ForceRowSecurity)},
	)
	cols, err := t.Columns(ctx)
	if err != nil {
		return err
	}
	cons, err := t.Constraints(ctx)
	if err != nil {
		return err
	}
	idx, err := t.Indexes(ctx)
	if err != nil {
		return err
	}
	trs, err := t.Triggers(ctx)
	if err != nil {
		return err
	}
	res.Sets = []output.Set{columnsSet(cols, primaryKeyColumns(cons)), constraintsSet(cons), indexesSet(idx), triggersSet(trs)}
	return nil
}

func describeView(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	v, err := dbase.ViewByName(ctx, o.Schema, o.Name)
	if err != nil {
		return err
	}
	res.Fields = append(res.Fields, commonFields(o, v.Owner, v.Comment)...)
	res.Fields = append(res.Fields,
		textField("checkOption", string(v.CheckOption)),
		output.Field{Key: "securityBarrier", Value: boolText(v.SecurityBarrier)},
		output.Field{Key: "securityInvoker", Value: boolText(v.SecurityInvoker)},
	)
	cols, err := v.Columns(ctx)
	if err != nil {
		return err
	}
	trs, err := v.Triggers(ctx)
	if err != nil {
		return err
	}
	res.Sets = []output.Set{columnsSet(cols, nil), triggersSet(trs)}
	return nil
}

func describeMaterializedView(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	m, err := dbase.MaterializedViewByName(ctx, o.Schema, o.Name)
	if err != nil {
		return err
	}
	res.Fields = append(res.Fields, commonFields(o, m.Owner, m.Comment)...)
	res.Fields = append(res.Fields,
		output.Field{Key: "populated", Value: boolText(m.Populated)},
		rowEstimateField(m.RowEstimate),
		textField("tablespace", m.Tablespace),
	)
	cols, err := m.Columns(ctx)
	if err != nil {
		return err
	}
	idx, err := m.Indexes(ctx)
	if err != nil {
		return err
	}
	res.Sets = []output.Set{columnsSet(cols, nil), indexesSet(idx)}
	return nil
}

func describeForeignTable(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	f, err := dbase.ForeignTableByName(ctx, o.Schema, o.Name)
	if err != nil {
		return err
	}
	res.Fields = append(res.Fields, commonFields(o, f.Owner, f.Comment)...)
	res.Fields = append(res.Fields,
		output.Field{Key: "server", Value: f.Server},
		textField("options", settingsText(f.Options)),
		textField("partitionBound", f.PartitionBound),
		textField("inherits", qualifiedNames(f.Parents)),
	)
	cols, err := f.Columns(ctx)
	if err != nil {
		return err
	}
	res.Sets = []output.Set{columnsSet(cols, nil)}
	return nil
}

// settingsText is options as WITH (…) or OPTIONS (…) lists them.
func settingsText(options []pgmo.ParameterSetting) string {
	out := slicex.Map(options, func(s pgmo.ParameterSetting) string { return s.Name + "=" + s.Value })
	return strings.Join(out, ", ")
}

func describeSequence(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	s, err := dbase.SequenceByName(ctx, o.Schema, o.Name)
	if err != nil {
		return err
	}
	ownedBy := ""
	if s.OwnedBy.Name != "" {
		ownedBy = s.OwnedBy.QualifiedName() + "." + quoteColumn(s.OwnedByColumn)
	}
	i64 := func(n int64) string { return strconv.FormatInt(n, 10) }
	res.Fields = append(res.Fields, commonFields(o, s.Owner, s.Comment)...)
	res.Fields = append(res.Fields,
		output.Field{Key: "dataType", Value: s.DataType},
		output.Field{Key: "startValue", Value: i64(s.Start)},
		output.Field{Key: "increment", Value: i64(s.Increment)},
		output.Field{Key: "minValue", Value: i64(s.MinValue)},
		output.Field{Key: "maxValue", Value: i64(s.MaxValue)},
		output.Field{Key: "cache", Value: i64(s.Cache)},
		output.Field{Key: "isCycling", Value: boolText(s.Cycle)},
		textField("ownedBy", ownedBy),
		output.Field{Key: "isIdentity", Value: boolText(s.Identity)},
	)
	return nil
}

func describeFunction(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	f, err := findRoutine(ctx, o, dbase.Functions, func(f *pgmo.Function) pgmo.OID { return f.OID })
	if err != nil {
		return err
	}
	res.Fields = append(res.Fields, commonFields(o, f.Owner, f.Comment)...)
	res.Fields = append(res.Fields,
		output.Field{Key: "language", Value: f.Language},
		output.Field{Key: "returns", Value: f.Result},
		output.Field{Key: "volatility", Value: f.Volatility.String()},
		output.Field{Key: "strict", Value: boolText(f.Strict)},
		output.Field{Key: "securityDefiner", Value: boolText(f.SecurityDefiner)},
		output.Field{Key: "leakproof", Value: boolText(f.Leakproof)},
		output.Field{Key: "parallel", Value: f.Parallel.String()},
		textField("settings", settingsText(f.Settings)),
	)
	res.Sets = []output.Set{parametersSet(f.Arguments)}
	return nil
}

func describeProcedure(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	p, err := findRoutine(ctx, o, dbase.Procedures, func(p *pgmo.Procedure) pgmo.OID { return p.OID })
	if err != nil {
		return err
	}
	res.Fields = append(res.Fields, commonFields(o, p.Owner, p.Comment)...)
	res.Fields = append(res.Fields,
		output.Field{Key: "language", Value: p.Language},
		output.Field{Key: "securityDefiner", Value: boolText(p.SecurityDefiner)},
		textField("settings", settingsText(p.Settings)),
	)
	res.Sets = []output.Set{parametersSet(p.Arguments)}
	return nil
}

func describeAggregate(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	a, err := findRoutine(ctx, o, dbase.Aggregates, func(a *pgmo.Aggregate) pgmo.OID { return a.OID })
	if err != nil {
		return err
	}
	res.Fields = append(res.Fields, commonFields(o, a.Owner, a.Comment)...)
	res.Fields = append(res.Fields,
		output.Field{Key: "returns", Value: a.Result},
		output.Field{Key: "transitionFunction", Value: a.TransitionFunction.QualifiedName()},
		output.Field{Key: "stateType", Value: a.StateType},
		textField("finalFunction", objectNameText(a.FinalFunction)),
		textField("combineFunction", objectNameText(a.CombineFunction)),
		output.Field{Key: "parallel", Value: a.Parallel.String()},
	)
	res.Sets = []output.Set{parametersSet(a.Arguments)}
	return nil
}

// objectNameText is n quoted, "" for none.
func objectNameText(n pgmo.ObjectName) string {
	if n.Name == "" {
		return ""
	}
	return n.QualifiedName()
}

func describeTrigger(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	t, err := dbase.TriggerByName(ctx, o.Schema, o.Table, o.Name)
	if err != nil {
		return err
	}
	events, level := triggerShape(t)
	res.Fields = append(res.Fields, commonFields(o, "", t.Comment)...)
	res.Fields = append(res.Fields,
		output.Field{Key: "table", Value: t.QualifiedTable()},
		output.Field{Key: "timing", Value: string(t.Timing)},
		output.Field{Key: "events", Value: events},
		textField("updateColumns", strings.Join(t.UpdateColumns, ", ")),
		output.Field{Key: "level", Value: level},
		output.Field{Key: "function", Value: t.Function.QualifiedName()},
		output.Field{Key: "enabled", Value: t.Enabled.String()},
		output.Field{Key: "isConstraint", Value: boolText(t.IsConstraint)},
		output.Field{Key: "hasCondition", Value: boolText(t.HasCondition)},
		output.Field{Key: "inherited", Value: boolText(t.Inherited)},
	)
	return nil
}

func describeType(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	t, err := dbase.TypeByName(ctx, o.Schema, o.Name)
	if err != nil {
		return err
	}
	res.Fields = append(res.Fields, commonFields(o, t.Owner, t.Comment)...)
	res.Fields = append(res.Fields, output.Field{Key: "kind", Value: t.Kind.String()})
	switch t.Kind {
	case pgmo.TypeEnum:
		res.Fields = append(res.Fields, output.Field{Key: "labels", Value: strings.Join(t.Labels, ", ")})
	case pgmo.TypeRange:
		res.Fields = append(res.Fields, output.Field{Key: "subtype", Value: t.Subtype},
			textField("multirange", objectNameText(t.Multirange)))
	case pgmo.TypeComposite:
		set := output.Set{Name: "attributes", Columns: []output.Column{
			{Name: "number", Type: "int4"}, {Name: "name", Type: "text"}, {Name: "data_type", Type: "text"},
			{Name: "collation", Type: "text", Nullable: true},
		}}
		for i, a := range t.Attributes {
			set.Rows = append(set.Rows, []*string{ptr(strconv.Itoa(i + 1)), ptr(a.Name), ptr(a.Type),
				nonEmpty(objectNameText(a.Collation))})
		}
		set.TotalRowCount = len(set.Rows)
		res.Sets = []output.Set{set}
	}
	return nil
}

func describeDomain(ctx context.Context, dbase *pgmo.Database, o *pgmo.SearchResult, res *output.Result) error {
	m, err := dbase.DomainByName(ctx, o.Schema, o.Name)
	if err != nil {
		return err
	}
	res.Fields = append(res.Fields, commonFields(o, m.Owner, m.Comment)...)
	res.Fields = append(res.Fields,
		output.Field{Key: "baseType", Value: m.BaseType},
		output.Field{Key: "notNull", Value: boolText(m.NotNull)},
		textField("default", m.Default),
		textField("collation", objectNameText(m.Collation)),
	)
	set := output.Set{Name: "constraints", Columns: []output.Column{
		{Name: "name", Type: "text"}, {Name: "type", Type: "text"}, {Name: "definition", Type: "text"},
		{Name: "validated", Type: "bool"},
	}}
	for _, c := range m.Constraints {
		set.Rows = append(set.Rows, []*string{ptr(c.Name), ptr(c.Kind.String()), ptr(c.Definition), boolCell(c.Validated)})
	}
	set.TotalRowCount = len(set.Rows)
	res.Sets = []output.Set{set}
	return nil
}

// --- Sets ---------------------------------------------------------------------

// primaryKeyColumns is the primary key's columns among cons, nil for none.
func primaryKeyColumns(cons []*pgmo.Constraint) []string {
	for _, c := range cons {
		if c.Kind == pgmo.ConstraintPrimaryKey {
			return c.Columns
		}
	}
	return nil
}

// quoteColumn is a column name quoted where it must be.
func quoteColumn(name string) string { return pgmo.ObjectName{Name: name}.QualifiedName() }

// columnsSet is a relation's columns, pk its primary key's (nil for none).
func columnsSet(cols []*pgmo.Column, pk []string) output.Set {
	set := output.Set{Name: "columns", Columns: []output.Column{
		{Name: "number", Type: "int4"}, {Name: "name", Type: "text"}, {Name: "data_type", Type: "text"},
		{Name: "not_null", Type: "bool"}, {Name: "default", Type: "text", Nullable: true},
		{Name: "identity", Type: "text", Nullable: true}, {Name: "generated", Type: "text", Nullable: true},
		{Name: "collation", Type: "text", Nullable: true}, {Name: "primary_key", Type: "bool"},
		{Name: "comment", Type: "text", Nullable: true},
	}}
	for _, c := range cols {
		var identity, generated *string
		switch c.Identity {
		case pgmo.IdentityAlways:
			identity = ptr("ALWAYS")
		case pgmo.IdentityByDefault:
			identity = ptr("BY DEFAULT")
		}
		switch c.Generated {
		case pgmo.GeneratedStored:
			generated = ptr(c.GenerationExpression + " STORED")
		case pgmo.GeneratedVirtual:
			generated = ptr(c.GenerationExpression + " VIRTUAL")
		}
		isPK := false
		for _, k := range pk {
			isPK = isPK || k == c.Name
		}
		set.Rows = append(set.Rows, []*string{ptr(strconv.Itoa(c.Number)), ptr(c.Name), ptr(c.Type), boolCell(c.NotNull),
			nonEmpty(c.Default), identity, generated, nonEmpty(objectNameText(c.Collation)), boolCell(isPK), nonEmpty(c.Comment)})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// constraintsSet is a table's constraints — primary key, unique, foreign
// key, check, exclusion and (from 18) NOT NULL — as pgmo orders them.
func constraintsSet(cons []*pgmo.Constraint) output.Set {
	set := output.Set{Name: "constraints", Columns: []output.Column{
		{Name: "name", Type: "text"}, {Name: "type", Type: "text"}, {Name: "columns", Type: "text", Nullable: true},
		{Name: "references", Type: "text", Nullable: true}, {Name: "on_delete", Type: "text", Nullable: true},
		{Name: "on_update", Type: "text", Nullable: true}, {Name: "definition", Type: "text"},
		{Name: "validated", Type: "bool"}, {Name: "deferrable", Type: "bool"},
	}}
	for _, c := range cons {
		cols := slicex.Map(c.Columns, quoteColumn)
		var refs, onDelete, onUpdate *string
		if c.Kind == pgmo.ConstraintForeignKey {
			rc := slicex.Map(c.ReferencedColumns, quoteColumn)
			refs = ptr(c.ReferencedTable.QualifiedName() + " (" + strings.Join(rc, ", ") + ")")
			onDelete, onUpdate = ptr(c.OnDelete.String()), ptr(c.OnUpdate.String())
		}
		set.Rows = append(set.Rows, []*string{ptr(c.Name), ptr(c.Kind.String()), nonEmpty(strings.Join(cols, ", ")),
			refs, onDelete, onUpdate, ptr(c.Definition), boolCell(c.Validated), boolCell(c.Deferrable)})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// indexesSet is a relation's indexes.
func indexesSet(idx []*pgmo.Index) output.Set {
	set := output.Set{Name: "indexes", Columns: []output.Column{
		{Name: "name", Type: "text"}, {Name: "method", Type: "text"}, {Name: "unique", Type: "bool"},
		{Name: "primary_key", Type: "bool"}, {Name: "key_columns", Type: "text"},
		{Name: "included_columns", Type: "text", Nullable: true}, {Name: "predicate", Type: "text", Nullable: true},
		{Name: "constraint", Type: "text", Nullable: true}, {Name: "valid", Type: "bool"},
		{Name: "definition", Type: "text"},
	}}
	for _, i := range idx {
		set.Rows = append(set.Rows, []*string{ptr(i.Name), ptr(i.Method), boolCell(i.Unique), boolCell(i.Primary),
			ptr(strings.Join(i.KeyColumns, ", ")), nonEmpty(strings.Join(i.IncludedColumns, ", ")), nonEmpty(i.Predicate),
			nonEmpty(i.Constraint), boolCell(i.Valid), ptr(i.Definition)})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// triggersSet is a relation's triggers.
func triggersSet(trs []*pgmo.Trigger) output.Set {
	set := output.Set{Name: "triggers", Columns: []output.Column{
		{Name: "name", Type: "text"}, {Name: "timing", Type: "text"}, {Name: "events", Type: "text"},
		{Name: "level", Type: "text"}, {Name: "function", Type: "text"}, {Name: "enabled", Type: "text"},
	}}
	for _, t := range trs {
		events, level := triggerShape(t)
		set.Rows = append(set.Rows, []*string{ptr(t.Name), ptr(string(t.Timing)), ptr(events),
			ptr(level), ptr(t.Function.QualifiedName()), ptr(t.Enabled.String())})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// triggerShape is t's events, comma-separated, and its level: ROW or
// STATEMENT.
func triggerShape(t *pgmo.Trigger) (events, level string) {
	names := slicex.Map(t.Events, func(e pgmo.TriggerEvent) string { return string(e) })
	level = "STATEMENT"
	if t.ForEachRow {
		level = "ROW"
	}
	return strings.Join(names, ", "), level
}

// parametersSet is a routine's arguments, in declaration order.
func parametersSet(args []pgmo.RoutineArgument) output.Set {
	set := output.Set{Name: "parameters", Columns: []output.Column{
		{Name: "ordinal", Type: "int4"}, {Name: "name", Type: "text", Nullable: true}, {Name: "mode", Type: "text"},
		{Name: "data_type", Type: "text"}, {Name: "default", Type: "text", Nullable: true},
	}}
	for i, a := range args {
		set.Rows = append(set.Rows, []*string{ptr(strconv.Itoa(i + 1)), nonEmpty(a.Name), ptr(a.Mode.String()),
			ptr(a.Type), nonEmpty(a.Default)})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}
