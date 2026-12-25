package tui

import (
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/core"
)

// detail_browser_rows.go is what Object Explorer Details shows of each
// object, built by the tree's own loaders from the listing they already read
// (explorer_server.go, explorer_objects.go, explorer_relations.go): its row in
// its folder's list (cells, in detailColumns order) and the further fields
// only its own Property/Value record shows (extra). No round trip of its own
// — the pane re-runs the loader (detail_browser_loaders.go), so the tree and
// the pane list a folder the same way.
//
// gossms has a loader per family instead (detail_browser_*.go); here one
// listing per family already carries every field, so the pane reads it.
// Multi-line text (a view's query, a function's body) belongs to Properties
// (P8.5): a grid row would flatten it.

// nodeDetail is one object's Details, filled by the loader that listed it.
type nodeDetail struct {
	// cells is the object's row in its folder's Details, one per
	// detailColumns entry of the folder.
	cells []string
	// extra are Property/Value rows its own record adds after the cells.
	extra [][]string
}

// detailColumns is each listing folder's Details columns, the order of its
// objects' cells. A System folder shares its user folder's. A folder with
// no entry lists its children by name (folderColumns).
var detailColumns = map[NodeType][]string{
	NodeDatabases:         databaseColumns,
	NodeTemplateDatabases: databaseColumns,
	NodeLoginRoles:        roleColumns,
	NodeGroupRoles:        roleColumns,
	NodeSystemRoles:       roleColumns,
	NodeTablespaces:       {"Name", "Owner", "Location"},
	NodeSettings:          {"Name", "Value", "Unit", "Source", "Context", "Pending Restart"},
	NodeReplicationSlots:  replicationSlotColumns,
	NodeCronJobs:          cronJobColumns,

	NodeSchemas:             schemaColumns,
	NodeSystemSchemas:       schemaColumns,
	NodeTables:              tableColumns,
	NodeSystemTables:        tableColumns,
	NodeViews:               viewColumns,
	NodeSystemViews:         viewColumns,
	NodeMaterializedViews:   {"Name", "Owner", "Populated", "Row Estimate", "Tablespace"},
	NodeForeignTables:       {"Name", "Owner", "Server"},
	NodeFunctions:           functionColumns,
	NodeSystemFunctions:     functionColumns,
	NodeProcedures:          {"Name", "Arguments", "Language", "Security Definer", "Owner"},
	NodeAggregates:          aggregateColumns,
	NodeSystemAggregates:    aggregateColumns,
	NodeSequences:           {"Name", "Data Type", "Start", "Increment", "Min", "Max", "Cache", "Cycle", "Owned By"},
	NodeDataTypes:           typeColumns,
	NodeSystemDataTypes:     typeColumns,
	NodeDomains:             domainColumns,
	NodeSystemDomains:       domainColumns,
	NodeExtensions:          {"Name", "Version", "Schema", "Relocatable", "Owner"},
	NodeEventTriggers:       {"Name", "Event", "Function", "Enabled", "Tags", "Owner"},
	NodeForeignDataWrappers: {"Name", "Handler", "Validator", "Owner"},
	NodeForeignServers:      {"Name", "Server Type", "Version", "Options", "Owner"},
	NodeUserMappings:        {"Name", "Server", "Options"},
	NodePublications:        publicationColumns,
	NodeSubscriptions:       subscriptionColumns,

	NodeColumns:     {"Name", "Data Type", "Nullability", "Default", "Generated", "Collation"},
	NodeConstraints: {"Name", "Kind", "Columns", "Definition", "Validated", "Deferrable"},
	NodeIndexes:     {"Name", "Method", "Unique", "Primary", "Valid", "Key Columns", "Included Columns", "Predicate"},
	NodeTriggers:    {"Name", "Timing", "Events", "Level", "Enabled", "Function"},
	NodePolicies:    {"Name", "Command", "Permissive", "Roles", "Using", "With Check"},
	NodePartitions:  {"Name", "Kind", "Bound", "Detach Pending"},
	NodeRules:       {"Name", "Event", "Instead", "Enabled"},
	NodeStatistics:  {"Name", "Kinds", "Columns", "Expressions", "Statistics Target"},
	NodeUsedBy:      {"Name", "Type", "Through"},
}

// The column sets two folders share.
var (
	databaseColumns  = []string{"Name", "Owner", "Encoding", "Collation", "Allow Connections", "Connection Limit", "Tablespace"}
	roleColumns      = []string{"Name", "Superuser", "Create Role", "Create DB", "Replication", "Bypass RLS", "Connection Limit", "Valid Until"}
	schemaColumns    = []string{"Name", "Owner", "Comment"}
	tableColumns     = []string{"Name", "Owner", "Kind", "Persistence", "Row Estimate", "Tablespace", "Row Security"}
	viewColumns      = []string{"Name", "Owner", "Check Option", "Security Barrier", "Security Invoker"}
	functionColumns  = []string{"Name", "Arguments", "Returns", "Language", "Volatility", "Security Definer", "Owner"}
	aggregateColumns = []string{"Name", "Arguments", "Returns", "Kind", "State Type", "Owner"}
	typeColumns      = []string{"Name", "Kind", "Category", "Owner"}
	domainColumns    = []string{"Name", "Base Type", "Not Null", "Default", "Owner"}
)

// folderColumns is folder type t's Details columns.
func folderColumns(t NodeType) []string {
	if cols, ok := detailColumns[t]; ok {
		return cols
	}
	return []string{"Name"}
}

// row is n's row in a folder listing cols: its cells, or for a node without
// them (a System folder among the objects) its label and blanks.
func (n *explorerNode) detailRow(cols []string) []string {
	if n.detail != nil && len(n.detail.cells) == len(cols) {
		return n.detail.cells
	}
	row := make([]string, len(cols))
	row[0] = n.label
	return row
}

// detailProps is n's Property/Value record, listed in a folder whose
// columns are cols: its name and where it lives, its type, then the cells
// under their column names, then the extra rows.
func (n *explorerNode) detailProps(cols []string) [][]string {
	d := n.data
	if d.Type == NodeError {
		// A note in place of children has only its text.
		return [][]string{{"Status", n.label}}
	}
	name := d.Name
	if d.Type == NodeCronJob {
		// Its Name is its id, a column of its own; a job's name is optional.
		name = cronJobName(n)
	}
	rows := [][]string{{"Name", name}}
	switch {
	case d.Type == NodeUserMapping:
		// No name of its own: its role, and its server's row is a cell.
		rows[0][1] = userMappingRole(d.Name)
	case d.Table != "" && d.Type != NodeStatistic:
		rows = append(rows, []string{nodeTypeName(d.Relation), d.Schema + "." + d.Table})
	case d.Schema != "":
		rows = append(rows, []string{"Schema", d.Schema})
	}
	rows = append(rows, []string{"Type", nodeTypeName(d.Type)})
	if n.detail == nil {
		return rows
	}
	for i, c := range cols {
		if c == "Name" || i >= len(n.detail.cells) {
			continue
		}
		rows = append(rows, []string{c, n.detail.cells[i]})
	}
	return append(rows, n.detail.extra...)
}

// ---- value rendering ----

// boolStr renders a flag as gossms's grids do.
func boolStr(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

// oneLine flattens text for a grid cell: a cell shows one line, and a
// newline in it would hide everything after it.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// formatTime renders a timestamp in local time; "" for the zero time.
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04:05 -07")
}

// qualified renders a catalog name; "" for none.
func qualified(o pgmo.ObjectName) string {
	if o.Name == "" {
		return ""
	}
	return o.QualifiedName()
}

// settingsText renders name=value pairs (a database's or role's settings,
// a relation's storage options).
func settingsText(ps []pgmo.ParameterSetting) string {
	parts := slicex.Map(ps, func(p pgmo.ParameterSetting) string { return p.Name + "=" + p.Value })
	return strings.Join(parts, ", ")
}

// connectionLimit renders datconnlimit/rolconnlimit: -1 is no limit.
func connectionLimit(n int) string {
	if n < 0 {
		return "Unlimited"
	}
	return strconv.Itoa(n)
}

// rowEstimate renders reltuples, -1 before the first VACUUM or ANALYZE.
func rowEstimate(n int64) string {
	if n < 0 {
		return "Not analyzed"
	}
	return core.FormatThousands(n)
}

// enabledText renders a trigger's, rule's or event trigger's firing state
// as ALTER … ENABLE sets it.
func enabledText(e pgmo.TriggerEnabled) string {
	switch e {
	case pgmo.TriggerEnabledOrigin:
		return "Enabled"
	case pgmo.TriggerEnabledReplica:
		return "Replica only"
	case pgmo.TriggerEnabledAlways:
		return "Always"
	case pgmo.TriggerDisabled:
		return "Disabled"
	}
	return string(e)
}

// withCommon appends the rows every object's record ends with: the
// extension owning it and its comment, each when set.
func withCommon(extra [][]string, extension, comment string) [][]string {
	if extension != "" {
		extra = append(extra, []string{"Extension", extension})
	}
	if comment != "" {
		extra = append(extra, []string{"Comment", oneLine(comment)})
	}
	return extra
}

// ---- cluster scope ----

func databaseDetail(d *pgmo.Database) *nodeDetail {
	collation := d.Collate
	if d.LocaleProvider != pgmo.LocaleProviderLibc && d.Locale != "" {
		collation = d.Locale
	}
	extra := [][]string{
		{"Locale Provider", d.LocaleProvider.String()},
		{"LC_COLLATE", d.Collate},
		{"LC_CTYPE", d.CType},
		{"Template", boolStr(d.IsTemplate)},
	}
	if d.Locale != "" {
		extra = append(extra, []string{"Locale", d.Locale})
	}
	if d.ICURules != "" {
		extra = append(extra, []string{"ICU Rules", d.ICURules})
	}
	if d.CollationVersion != "" {
		extra = append(extra, []string{"Collation Version", d.CollationVersion})
	}
	if d.IsInvalid() {
		extra = append(extra, []string{"Invalid", boolStr(true)})
	}
	if len(d.Settings) > 0 {
		extra = append(extra, []string{"Settings", settingsText(d.Settings)})
	}
	limit := connectionLimit(d.ConnectionLimit)
	if d.IsInvalid() {
		limit = ""
	}
	return &nodeDetail{
		cells: []string{d.Name, d.Owner, d.Encoding, collation, boolStr(d.AllowConnections), limit, d.Tablespace},
		extra: withCommon(extra, "", d.Comment),
	}
}

func roleDetail(r *pgmo.Role) *nodeDetail {
	extra := [][]string{
		{"Can Login", boolStr(r.CanLogin)},
		{"Inherit", boolStr(r.Inherit)},
	}
	if names := membershipNames(r.MemberOf, func(m pgmo.RoleMembership) string { return m.Role }); names != "" {
		extra = append(extra, []string{"Member Of", names})
	}
	if names := membershipNames(r.Members, func(m pgmo.RoleMembership) string { return m.Member }); names != "" {
		extra = append(extra, []string{"Members", names})
	}
	if len(r.Settings) > 0 {
		extra = append(extra, []string{"Settings", settingsText(r.Settings)})
	}
	return &nodeDetail{
		cells: []string{
			r.Name, boolStr(r.Superuser), boolStr(r.CreateRole), boolStr(r.CreateDB),
			boolStr(r.Replication), boolStr(r.BypassRLS), connectionLimit(r.ConnectionLimit), validUntil(r.ValidUntil),
		},
		extra: withCommon(extra, "", r.Comment),
	}
}

// validUntil renders a password's expiry: none is "", and -infinity (a
// password that never logs in) says so.
func validUntil(t time.Time) string {
	if t.Equal(pgmo.ValidUntilNegativeInfinity) {
		return "-infinity"
	}
	return formatTime(t)
}

// membershipNames joins the role name side picks from each membership.
func membershipNames(ms []pgmo.RoleMembership, side func(pgmo.RoleMembership) string) string {
	names := slicex.Map(ms, side)
	return strings.Join(names, ", ")
}

func tablespaceDetail(ts *pgmo.Tablespace) *nodeDetail {
	location := ts.Location
	if location == "" {
		// pg_default and pg_global: the data directory's base and global.
		location = "(data directory)"
	}
	var extra [][]string
	if len(ts.Options) > 0 {
		extra = append(extra, []string{"Options", settingsText(ts.Options)})
	}
	return &nodeDetail{
		cells: []string{ts.Name, ts.Owner, location},
		extra: withCommon(extra, ts.Extension, ts.Comment),
	}
}

func settingDetail(s *pgmo.Setting) *nodeDetail {
	extra := [][]string{
		{"Category", s.Category},
		{"Description", s.Description},
		{"Value Type", string(s.Type)},
	}
	add := func(name, value string) {
		if value != "" {
			extra = append(extra, []string{name, value})
		}
	}
	add("Details", s.ExtraDescription)
	add("Minimum", s.Min)
	add("Maximum", s.Max)
	add("Allowed Values", strings.Join(s.EnumValues, ", "))
	add("Boot Value", s.BootValue)
	add("Reset Value", s.ResetValue)
	add("Source File", s.SourceFile)
	if s.SourceLine > 0 {
		add("Source Line", strconv.Itoa(s.SourceLine))
	}
	extra = append(extra, []string{"ALTER SYSTEM Allowed", boolStr(s.CanAlterSystem)})
	return &nodeDetail{
		cells: []string{s.Name, s.Value, s.Unit, s.Source, string(s.Context), boolStr(s.PendingRestart)},
		extra: extra,
	}
}

// ---- database scope ----

func schemaDetail(s *pgmo.Schema) *nodeDetail {
	return &nodeDetail{
		cells: []string{s.Name, s.Owner, oneLine(s.Comment)},
		extra: withCommon(nil, s.Extension, ""),
	}
}

func tableDetail(t *pgmo.Table) *nodeDetail {
	var extra [][]string
	if t.PartitionKey != "" {
		extra = append(extra, []string{"Partition Key", t.PartitionKey})
	}
	if t.PartitionBound != "" {
		extra = append(extra, []string{"Partition Bound", t.PartitionBound})
	}
	if len(t.Parents) > 0 {
		parents := slicex.Map(t.Parents, func(p pgmo.ObjectName) string { return p.QualifiedName() })
		label := "Inherits"
		if t.IsPartition {
			label = "Partition Of"
		}
		extra = append(extra, []string{label, strings.Join(parents, ", ")})
	}
	if len(t.Options) > 0 {
		extra = append(extra, []string{"Options", settingsText(t.Options)})
	}
	rls := "Off"
	switch {
	case t.RowSecurity && t.ForceRowSecurity:
		rls = "On, Forced"
	case t.RowSecurity:
		rls = "On"
	}
	return &nodeDetail{
		cells: []string{
			t.Schema + "." + t.Name, t.Owner, t.Kind.String(), t.Persistence.String(),
			rowEstimate(t.RowEstimate), t.Tablespace, rls,
		},
		extra: withCommon(extra, t.Extension, t.Comment),
	}
}

func viewDetail(v *pgmo.View) *nodeDetail {
	var extra [][]string
	if len(v.Options) > 0 {
		extra = append(extra, []string{"Options", settingsText(v.Options)})
	}
	return &nodeDetail{
		cells: []string{
			v.Schema + "." + v.Name, v.Owner, v.CheckOption.String(),
			boolStr(v.SecurityBarrier), boolStr(v.SecurityInvoker),
		},
		extra: withCommon(extra, v.Extension, v.Comment),
	}
}

func materializedViewDetail(m *pgmo.MaterializedView) *nodeDetail {
	var extra [][]string
	if len(m.Options) > 0 {
		extra = append(extra, []string{"Options", settingsText(m.Options)})
	}
	return &nodeDetail{
		cells: []string{m.Schema + "." + m.Name, m.Owner, boolStr(m.Populated), rowEstimate(m.RowEstimate), m.Tablespace},
		extra: withCommon(extra, m.Extension, m.Comment),
	}
}

func foreignTableDetail(t *pgmo.ForeignTable) *nodeDetail {
	var extra [][]string
	if t.PartitionBound != "" {
		extra = append(extra, []string{"Partition Bound", t.PartitionBound})
	}
	if len(t.Options) > 0 {
		extra = append(extra, []string{"Options", settingsText(t.Options)})
	}
	return &nodeDetail{
		cells: []string{t.Schema + "." + t.Name, t.Owner, t.Server},
		extra: withCommon(extra, t.Extension, t.Comment),
	}
}

func functionDetail(f *pgmo.Function) *nodeDetail {
	extra := [][]string{
		{"Strict", boolStr(f.Strict)},
		{"Leakproof", boolStr(f.Leakproof)},
		{"Parallel", f.Parallel.String()},
		{"Cost", strconv.FormatFloat(f.Cost, 'f', -1, 64)},
	}
	if f.ReturnsSet {
		extra = append(extra, []string{"Rows", strconv.FormatFloat(f.Rows, 'f', -1, 64)})
	}
	if len(f.Settings) > 0 {
		extra = append(extra, []string{"Settings", settingsText(f.Settings)})
	}
	return &nodeDetail{
		cells: []string{
			f.Schema + "." + f.Name, f.IdentityArguments, f.Result, f.Language,
			f.Volatility.String(), boolStr(f.SecurityDefiner), f.Owner,
		},
		extra: withCommon(extra, f.Extension, f.Comment),
	}
}

func procedureDetail(p *pgmo.Procedure) *nodeDetail {
	var extra [][]string
	if len(p.Settings) > 0 {
		extra = append(extra, []string{"Settings", settingsText(p.Settings)})
	}
	return &nodeDetail{
		cells: []string{p.Schema + "." + p.Name, p.IdentityArguments, p.Language, boolStr(p.SecurityDefiner), p.Owner},
		extra: withCommon(extra, p.Extension, p.Comment),
	}
}

func aggregateDetail(a *pgmo.Aggregate) *nodeDetail {
	extra := [][]string{
		{"Transition Function", qualified(a.TransitionFunction)},
		{"Parallel", a.Parallel.String()},
	}
	add := func(name, value string) {
		if value != "" {
			extra = append(extra, []string{name, value})
		}
	}
	add("Final Function", qualified(a.FinalFunction))
	add("Combine Function", qualified(a.CombineFunction))
	if a.HasInitialCondition {
		extra = append(extra, []string{"Initial Condition", a.InitialCondition})
	}
	add("Sort Operator", a.SortOperator)
	return &nodeDetail{
		cells: []string{
			a.Schema + "." + a.Name, a.IdentityArguments, a.Result, a.AggregateKind.String(), a.StateType, a.Owner,
		},
		extra: withCommon(extra, a.Extension, a.Comment),
	}
}

func sequenceDetail(s *pgmo.Sequence) *nodeDetail {
	ownedBy := ""
	if s.OwnedBy.Name != "" {
		ownedBy = s.OwnedBy.QualifiedName() + "." + s.OwnedByColumn
	}
	i64 := func(n int64) string { return strconv.FormatInt(n, 10) }
	extra := [][]string{
		{"Owner", s.Owner},
		{"Persistence", s.Persistence.String()},
		{"Identity", boolStr(s.Identity)},
	}
	return &nodeDetail{
		cells: []string{
			s.Schema + "." + s.Name, s.DataType, i64(s.Start), i64(s.Increment),
			i64(s.MinValue), i64(s.MaxValue), i64(s.Cache), boolStr(s.Cycle), ownedBy,
		},
		extra: withCommon(extra, s.Extension, s.Comment),
	}
}

func typeDetail(t *pgmo.Type) *nodeDetail {
	var extra [][]string
	if len(t.Labels) > 0 {
		extra = append(extra, []string{"Labels", strings.Join(t.Labels, ", ")})
	}
	if len(t.Attributes) > 0 {
		attrs := slicex.Map(t.Attributes, func(a pgmo.TypeAttribute) string { return a.Name + " " + a.Type })
		extra = append(extra, []string{"Attributes", strings.Join(attrs, ", ")})
	}
	if t.Subtype != "" {
		extra = append(extra, []string{"Subtype", t.Subtype})
	}
	if t.Element != "" {
		extra = append(extra, []string{"Element", t.Element})
	}
	return &nodeDetail{
		cells: []string{t.Schema + "." + t.Name, t.Kind.String(), t.Category.String(), t.Owner},
		extra: withCommon(extra, t.Extension, t.Comment),
	}
}

func domainDetail(d *pgmo.Domain) *nodeDetail {
	var extra [][]string
	if c := qualified(d.Collation); c != "" {
		extra = append(extra, []string{"Collation", c})
	}
	for _, c := range d.Constraints {
		if c.Kind == pgmo.ConstraintNotNull {
			continue // Not Null's column says it
		}
		extra = append(extra, []string{"Constraint " + c.Name, oneLine(c.Definition)})
	}
	return &nodeDetail{
		cells: []string{d.Schema + "." + d.Name, d.BaseType, boolStr(d.NotNull), d.Default, d.Owner},
		extra: withCommon(extra, d.Extension, d.Comment),
	}
}

func extensionDetail(e *pgmo.Extension) *nodeDetail {
	extra := [][]string{{"Default Version", e.DefaultVersion}}
	if len(e.Requires) > 0 {
		extra = append(extra, []string{"Requires", strings.Join(e.Requires, ", ")})
	}
	return &nodeDetail{
		cells: []string{e.Name, e.Version, e.Schema, boolStr(e.Relocatable), e.Owner},
		extra: withCommon(extra, "", e.Comment),
	}
}

func eventTriggerDetail(t *pgmo.EventTrigger) *nodeDetail {
	return &nodeDetail{
		cells: []string{
			t.Name, string(t.Event), qualified(t.Function), enabledText(t.Enabled), strings.Join(t.Tags, ", "), t.Owner,
		},
		extra: withCommon(nil, t.Extension, t.Comment),
	}
}

func foreignDataWrapperDetail(w *pgmo.ForeignDataWrapper) *nodeDetail {
	var extra [][]string
	if len(w.Options) > 0 {
		extra = append(extra, []string{"Options", settingsText(w.Options)})
	}
	return &nodeDetail{
		cells: []string{w.Name, qualified(w.Handler), qualified(w.Validator), w.Owner},
		extra: withCommon(extra, w.Extension, w.Comment),
	}
}

func foreignServerDetail(s *pgmo.ForeignServer) *nodeDetail {
	return &nodeDetail{
		cells: []string{s.Name, s.Type, s.Version, settingsText(s.Options), s.Owner},
		extra: withCommon([][]string{{"Foreign Data Wrapper", s.Wrapper}}, s.Extension, s.Comment),
	}
}

// userMappingDetail shows a password option's value masked, as pgmo's
// script writes a placeholder for it: a secret is not put on screen. The
// options the server withholds from the connected role read "(hidden)".
func userMappingDetail(m *pgmo.UserMapping) *nodeDetail {
	options := make([]pgmo.ParameterSetting, len(m.Options))
	for i, o := range m.Options {
		if o.Name == "password" {
			o.Value = "********"
		}
		options[i] = o
	}
	text := settingsText(options)
	if m.OptionsHidden {
		text = "(hidden)"
	}
	return &nodeDetail{cells: []string{userMappingRole(m.User), m.Server, text}}
}

// ---- a relation's parts ----

func columnDetail(c *pgmo.Column) *nodeDetail {
	null := "NULL"
	if c.NotNull {
		null = "NOT NULL"
	}
	generated := ""
	switch {
	case c.Identity == pgmo.IdentityAlways:
		generated = "ALWAYS AS IDENTITY"
	case c.Identity == pgmo.IdentityByDefault:
		generated = "BY DEFAULT AS IDENTITY"
	case c.Generated == pgmo.GeneratedStored:
		generated = "STORED: " + oneLine(c.GenerationExpression)
	case c.Generated == pgmo.GeneratedVirtual:
		generated = "VIRTUAL: " + oneLine(c.GenerationExpression)
	}
	extra := [][]string{
		{"Position", strconv.Itoa(c.Number)},
		{"Storage", c.Storage.String()},
	}
	if c.StatisticsTarget >= 0 {
		extra = append(extra, []string{"Statistics Target", strconv.Itoa(c.StatisticsTarget)})
	}
	if c.InheritCount > 0 {
		extra = append(extra, []string{"Inherited", boolStr(true)})
	}
	return &nodeDetail{
		cells: []string{c.Name, c.Type, null, oneLine(c.Default), generated, qualified(c.Collation)},
		extra: withCommon(extra, "", c.Comment),
	}
}

func constraintDetail(c *pgmo.Constraint) *nodeDetail {
	kind, ok := constraintKindNames[c.Kind]
	if !ok {
		kind = c.Kind.String()
	}
	extra := [][]string{
		{"Initially Deferred", boolStr(c.InitiallyDeferred)},
		{"Enforced", boolStr(c.Enforced)},
	}
	if c.NoInherit {
		extra = append(extra, []string{"No Inherit", boolStr(true)})
	}
	if c.Index != "" {
		extra = append(extra, []string{"Index", c.Index})
	}
	if c.Kind == pgmo.ConstraintForeignKey {
		extra = append(extra,
			[]string{"Referenced Table", qualified(c.ReferencedTable)},
			[]string{"Referenced Columns", strings.Join(c.ReferencedColumns, ", ")},
			[]string{"On Update", c.OnUpdate.String()},
			[]string{"On Delete", c.OnDelete.String()},
		)
	}
	return &nodeDetail{
		cells: []string{
			c.Name, kind, strings.Join(c.Columns, ", "), oneLine(c.Definition),
			boolStr(c.Validated), boolStr(c.Deferrable),
		},
		extra: withCommon(extra, "", c.Comment),
	}
}

func indexDetail(ix *pgmo.Index) *nodeDetail {
	extra := [][]string{
		{"Definition", oneLine(ix.Definition)},
		{"Clustered", boolStr(ix.Clustered)},
		{"Nulls Not Distinct", boolStr(ix.NullsNotDistinct)},
	}
	if ix.Constraint != "" {
		extra = append(extra, []string{"Constraint", ix.Constraint})
	}
	if ix.Tablespace != "" {
		extra = append(extra, []string{"Tablespace", ix.Tablespace})
	}
	if len(ix.Options) > 0 {
		extra = append(extra, []string{"Options", settingsText(ix.Options)})
	}
	return &nodeDetail{
		cells: []string{
			ix.Name, ix.Method, boolStr(ix.Unique), boolStr(ix.Primary), boolStr(ix.Valid),
			strings.Join(ix.KeyColumns, ", "), strings.Join(ix.IncludedColumns, ", "), oneLine(ix.Predicate),
		},
		extra: withCommon(extra, "", ix.Comment),
	}
}

func triggerDetail(t *pgmo.Trigger) *nodeDetail {
	events := slicex.Map(t.Events, func(e pgmo.TriggerEvent) string { return string(e) })
	level := "STATEMENT"
	if t.ForEachRow {
		level = "ROW"
	}
	extra := [][]string{{"Definition", oneLine(t.Definition)}}
	if len(t.UpdateColumns) > 0 {
		extra = append(extra, []string{"Update Columns", strings.Join(t.UpdateColumns, ", ")})
	}
	if len(t.Arguments) > 0 {
		extra = append(extra, []string{"Arguments", strings.Join(t.Arguments, ", ")})
	}
	if t.IsConstraint {
		extra = append(extra,
			[]string{"Constraint Trigger", boolStr(true)},
			[]string{"Deferrable", boolStr(t.Deferrable)},
			[]string{"Initially Deferred", boolStr(t.InitiallyDeferred)})
	}
	if t.Inherited {
		extra = append(extra, []string{"Inherited", boolStr(true)})
	}
	if t.OldTable != "" {
		extra = append(extra, []string{"Old Table", t.OldTable})
	}
	if t.NewTable != "" {
		extra = append(extra, []string{"New Table", t.NewTable})
	}
	return &nodeDetail{
		cells: []string{
			t.Name, string(t.Timing), strings.Join(events, ", "), level, enabledText(t.Enabled), qualified(t.Function),
		},
		extra: withCommon(extra, t.Extension, t.Comment),
	}
}

func policyDetail(p *pgmo.Policy) *nodeDetail {
	roles := make([]string, len(p.Roles))
	for i, r := range p.Roles {
		if r == "" {
			r = "PUBLIC"
		}
		roles[i] = r
	}
	return &nodeDetail{
		cells: []string{
			p.Name, p.Command.String(), boolStr(p.Permissive), strings.Join(roles, ", "),
			oneLine(p.Using), oneLine(p.WithCheck),
		},
		extra: withCommon(nil, "", p.Comment),
	}
}

func partitionDetail(c pgmo.ChildTable) *nodeDetail {
	return &nodeDetail{
		cells: []string{c.Schema + "." + c.Name, c.Kind.String(), c.PartitionBound, boolStr(c.DetachPending)},
	}
}

func ruleDetail(r *pgmo.Rule) *nodeDetail {
	return &nodeDetail{
		cells: []string{r.Name, r.Event.String(), boolStr(r.Instead), enabledText(r.Enabled)},
		extra: withCommon([][]string{{"Definition", oneLine(r.Definition)}}, r.Extension, r.Comment),
	}
}

func statisticDetail(s *pgmo.StatisticsObject) *nodeDetail {
	kinds := slicex.Map(s.Kinds, func(k pgmo.StatisticsKind) string { return k.String() })
	target := "Default"
	if s.StatisticsTarget >= 0 {
		target = strconv.Itoa(s.StatisticsTarget)
	}
	extra := [][]string{
		{"Table", qualified(s.Table)},
		{"Owner", s.Owner},
		{"Definition", oneLine(s.Definition)},
	}
	return &nodeDetail{
		cells: []string{
			s.Schema + "." + s.Name, strings.Join(kinds, ", "), strings.Join(s.Columns, ", "),
			strings.Join(s.Expressions, ", "), target,
		},
		extra: withCommon(extra, s.Extension, s.Comment),
	}
}
