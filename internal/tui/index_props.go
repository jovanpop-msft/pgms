package tui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/maintenance"
	"github.com/radix29/pgms/internal/sqltext"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/pgms/internal/tui/sqledit"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/widgets"
)

// index_props.go is Index Properties (P8.5c), after gossms ffa8e8b6afc7
// (index_props.go): General (what the index is: method, key, uniqueness,
// predicate, its CREATE INDEX), Storage (the tablespace and the storage
// parameters, ALTER INDEX … SET (…)), Fragmentation (pgstattuple's
// pgstatindex, W12) and Comment. gossms's Options page is SQL Server's;
// PostgreSQL's options are the storage parameters. An index's key cannot be
// altered: CREATE INDEX a new one (P8.7).

// indexRelation is the relation an index is on: a table's or a materialized
// view's, the two pgmo reads and writes indexes through.
type indexRelation struct {
	sc                  *db.ServerConn
	dbName, schema, rel string
	// matview is a materialized view's index.
	matview bool
}

// noun is the relation's kind as the header names it.
func (r indexRelation) noun() string {
	if r.matview {
		return "Materialized view"
	}
	return "Table"
}

// indexParent is what an index page needs of its relation: whether it is a
// partitioned table, whose indexes hold no data, its owner, whose privileges
// an index write needs (an index has its table's owner), and its ACL, whose
// MAINTAIN permits a REINDEX.
type indexParent struct {
	partitioned bool
	owner       string
	grants      []pgmo.PrivilegeGrant
}

// indexes reads the relation's indexes (both reads need a loaded handle) and
// what the pages need of the relation.
func (r indexRelation) indexes(ctx context.Context) ([]*pgmo.Index, indexParent, error) {
	d := r.sc.Server.DatabaseRef(r.dbName)
	if r.matview {
		m, err := d.MaterializedViewByName(ctx, r.schema, r.rel)
		if err != nil {
			return nil, indexParent{}, err
		}
		idxs, err := m.Indexes(ctx)
		return idxs, indexParent{owner: m.Owner, grants: m.Privileges}, err
	}
	t, err := d.TableByName(ctx, r.schema, r.rel)
	if err != nil {
		return nil, indexParent{}, err
	}
	idxs, err := t.Indexes(ctx)
	return idxs, indexParent{partitioned: t.IsPartitioned(), owner: t.Owner, grants: t.Privileges}, err
}

// find reads the index name, and what the pages need of its relation.
func (r indexRelation) find(ctx context.Context, name string) (*pgmo.Index, indexParent, error) {
	idxs, parent, err := r.indexes(ctx)
	if err != nil {
		return nil, indexParent{}, err
	}
	for _, i := range idxs {
		if i.Name == name {
			return i, parent, nil
		}
	}
	return nil, indexParent{}, fmt.Errorf("index %s: %w", pgsql.QualifiedName(r.schema, name), pgmo.ErrNotFound)
}

// indexWrites are the index writes of the relation, through a handle.
type indexWrites interface {
	SetIndexOptions(ctx context.Context, name string, options ...pgmo.ParameterSetting) error
	ResetIndexOptions(ctx context.Context, name string, names ...string) error
	SetIndexTablespace(ctx context.Context, name, tablespace string) error
	SetIndexComment(ctx context.Context, name, text string) error
}

func (r indexRelation) writes() indexWrites {
	d := r.sc.Server.DatabaseRef(r.dbName)
	if r.matview {
		return d.MaterializedViewRef(r.schema, r.rel)
	}
	return d.TableRef(r.schema, r.rel)
}

func indexPropPages(d *PropDialog, r indexRelation, name string) []propPage {
	return []propPage{
		pageIndexGeneral(r, name),
		pageIndexStorage(r, name),
		pageIndexFragmentation(d, r, name),
		pageIndexComment(r, name),
	}
}

// indexKeyText is the key columns, then the INCLUDE ones.
func indexKeyText(i *pgmo.Index) string {
	key := strings.Join(i.KeyColumns, ", ")
	if len(i.IncludedColumns) > 0 {
		inc := slicex.Map(i.IncludedColumns, pgsql.QuoteIdent)
		key += " INCLUDE (" + strings.Join(inc, ", ") + ")"
	}
	return key
}

// definitionEditorHeight is a read-only definition's editor height.
const definitionEditorHeight = 12

// definitionRow is a read-only editor showing a definition (a CREATE INDEX,
// a view's query, a routine's CREATE): copyable, never written back. Not
// sqledit.Configure: its tab rule would turn the text's tabs into spaces, and
// what is copied from here should be the stored text.
func definitionRow(label, text string, height int) *propsheet.EditorRow {
	ed := editor.NewEditor(sqledit.Highlighter(theme.Active()))
	ed.SetWordRune(sqltext.IsWordContinue)
	ed.SetMarkInvisibles(true)
	ed.SetGutterVisible(false)
	ed.SetWrapMode(true)
	row := propsheet.NewEditorRow(label, ed, height)
	row.SetValue(text)
	row.SetReadOnly(true)
	return row
}

func pageIndexGeneral(r indexRelation, name string) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			i, _, err := r.find(ctx, name)
			if err != nil {
				return nil, nil, err
			}
			rows := []propsheet.Row{
				propsheet.Section("Index"),
				propsheet.Static("Name", i.Name),
				propsheet.Static(r.noun(), pgsql.QualifiedName(r.schema, r.rel)),
				propsheet.Static("Method", i.Method),
				propsheet.Static("Key", indexKeyText(i)),
				propsheet.Static("Unique", boolStr(i.Unique)),
				propsheet.Static("Nulls not distinct", boolStr(i.NullsNotDistinct)),
				propsheet.Static("Primary key", boolStr(i.Primary)),
				propsheet.Static("Exclusion", boolStr(i.Exclusion)),
				propsheet.Static("Constraint", orNone(i.Constraint)),
				propsheet.Static("Predicate", orNone(i.Predicate)),
				propsheet.Static("Valid", boolStr(i.Valid)),
				propsheet.Static("Clustered", boolStr(i.Clustered)),
			}
			if i.Parent.Name != "" {
				rows = append(rows, propsheet.Static("Partition of", i.Parent.QualifiedName()))
			}
			if !i.Valid {
				rows = append(rows, propsheet.Note("An invalid index is not used by queries: a CREATE INDEX CONCURRENTLY that failed, or a partitioned index not yet on every partition. REINDEX or drop it."))
			}
			rows = append(rows,
				propsheet.Section("Definition"),
				definitionRow("Statement", i.Definition, 6),
				propsheet.Note("An index's key, method and predicate are fixed: create a new index to change them."),
			)
			return propsheet.NewForm(rows...), nil, nil
		},
	}
}

func pageIndexStorage(r indexRelation, name string) propPage {
	return propPage{
		title: "Storage",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			i, parent, err := r.find(ctx, name)
			if err != nil {
				return nil, nil, err
			}
			d, err := r.sc.Server.DatabaseByName(ctx, r.dbName)
			if err != nil {
				return nil, nil, err
			}
			names, err := tablespaceNames(ctx, r.sc)
			if err != nil {
				return nil, nil, err
			}
			w := r.writes()
			f, apply := storageForm(storageSpec{
				what:          "index",
				tablespace:    i.Tablespace,
				dbTablespace:  d.Tablespace,
				tablespaces:   names,
				partitioned:   parent.partitioned,
				options:       i.Options,
				setTablespace: func(ctx context.Context, ts string) error { return w.SetIndexTablespace(ctx, name, ts) },
				setOption: func(ctx context.Context, n, v string) error {
					return w.SetIndexOptions(ctx, name, pgmo.ParameterSetting{Name: n, Value: v})
				},
				resetOption: func(ctx context.Context, n string) error { return w.ResetIndexOptions(ctx, name, n) },
				note: "ALTER INDEX … SET (…): fillfactor, deduplicate_items (btree), fastupdate (gin), pages_per_range (brin)… " +
					"as the method takes them. A new fillfactor applies to pages written from now on; REINDEX rewrites the rest.",
			})
			return ownerGated(r.sc, f, apply, parent.owner)
		},
	}
}

// pctText is a pgstatindex percentage: "—" for its NaN (no leaf page).
func pctText(v float64) string {
	if math.IsNaN(v) {
		return "—"
	}
	return fmt.Sprintf("%.1f %%", v)
}

// indexStatsRows are the Fragmentation page's measured rows: pgstatindex's
// numbers and the recommendation, or the note saying why there are none —
// an index of another method, a partitioned one, pgstattuple not installed
// or not permitted. Only another error fails the page.
func indexStatsRows(ctx context.Context, r indexRelation, i *pgmo.Index, partitioned bool) ([]propsheet.Row, error) {
	switch {
	case partitioned:
		return []propsheet.Row{propsheet.Note("A partitioned index holds no data: each partition's index has its own Fragmentation page.")}, nil
	case i.Method != "btree":
		return []propsheet.Row{propsheet.Note(fmt.Sprintf("pgstatindex measures B-tree indexes only; this one is %s.", i.Method))}, nil
	}
	s, err := r.sc.Server.DatabaseRef(r.dbName).BTreeIndexStats(ctx, r.schema, i.Name)
	switch {
	case errors.Is(err, pgmo.ErrUnsupported):
		return []propsheet.Row{propsheet.Note("Not measured: the extension pgstattuple is not installed in this database (CREATE EXTENSION pgstattuple).")}, nil
	case pgmo.IsPermissionDenied(err):
		return []propsheet.Row{propsheet.Note("Not measured: pgstatindex needs a superuser or pg_stat_scan_tables.")}, nil
	case err != nil:
		return nil, err
	}
	recommendation := "None"
	reindex, reason := maintenance.ReindexAdvice(s)
	if reindex {
		recommendation = "Reindex"
	}
	return []propsheet.Row{
		propsheet.Section("Current fragmentation"),
		propsheet.Static("Avg leaf density", pctText(s.AvgLeafDensity)),
		propsheet.Static("Leaf fragmentation", pctText(s.LeafFragmentation)),
		propsheet.Static("Index size", core.FormatBytes(s.IndexBytes)),
		propsheet.Static("Tree level", fmt.Sprint(s.TreeLevel)),
		propsheet.Static("Leaf pages", fmt.Sprint(s.LeafPages)),
		propsheet.Static("Internal pages", fmt.Sprint(s.InternalPages)),
		propsheet.Static("Empty pages", fmt.Sprint(s.EmptyPages)),
		propsheet.Static("Deleted pages", fmt.Sprint(s.DeletedPages)),
		propsheet.Section("Maintenance recommendation"),
		propsheet.Static("Recommendation", recommendation),
		propsheet.Static("Reason", reason),
	}, nil
}

// pageIndexFragmentation is Index Properties' Fragmentation page, after
// gossms's (index_props.go pageIndexFragmentation): a B-tree's leaf density
// and fragmentation (pgstattuple's pgstatindex, which reads every page of
// it — so the page is read only when opened), a recommendation, and
// Reindex / Reindex Concurrently / Analyze actions that run at once,
// independent of OK/Cancel/Apply, through internal/maintenance as the
// tree's Maintenance cascade runs them. gossms's Reorganize has no
// PostgreSQL counterpart. F5 re-reads the numbers.
func pageIndexFragmentation(d *PropDialog, r indexRelation, name string) propPage {
	return propPage{
		title: "Fragmentation",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			i, parent, err := r.find(ctx, name)
			if err != nil {
				return nil, nil, err
			}
			rows, err := indexStatsRows(ctx, r, i, parent.partitioned)
			if err != nil {
				return nil, nil, err
			}
			database, err := r.sc.Server.DatabaseByName(ctx, r.dbName)
			if err != nil {
				return nil, nil, err
			}
			schema, err := database.SchemaByName(ctx, r.schema)
			if err != nil {
				return nil, nil, err
			}
			rows = append(rows, indexActionRows(d, r, i, gate.Target{Owner: parent.owner, Grants: parent.grants,
				SchemaGrants: schemaGrants(schema), Database: r.dbName, DatabaseOwner: database.Owner})...)
			return propsheet.NewForm(rows...), nil, nil
		},
	}
}

// indexActionRows are the Fragmentation page's actions on index i, each
// offered while the gate permits it on t (the relation's owner, its
// database's): REINDEX the maintainer's, ANALYZE of the relation the
// database owner's too, both with USAGE on the schema (maintenanceRights). Each runs as the tree's
// Maintenance cascade runs it (maintenance.Run), its progress in the status
// row; a finished one stales the Details pane, and a REINDEX reloads the
// relation's Indexes folder (CONCURRENTLY failing leaves an invalid
// …_ccnew index there).
func indexActionRows(d *PropDialog, r indexRelation, i *pgmo.Index, t gate.Target) []propsheet.Row {
	idx := maintenance.Target{Scope: maintenance.ScopeIndex, DBName: r.dbName, Schema: r.schema,
		Relation: r.rel, Index: i.Name, MaterializedView: r.matview}
	rel := maintenance.Target{Scope: maintenance.ScopeRelation, DBName: r.dbName, Schema: r.schema,
		Relation: r.rel, MaterializedView: r.matview}
	actions := []struct {
		label, busy string
		op          maintenance.Op
	}{
		{"Reindex", "Reindexing...", maintenance.Op{Command: maintenance.Reindex, Target: idx}},
		{"Reindex Concurrently", "Reindexing concurrently...", maintenance.Op{Command: maintenance.Reindex, Target: idx, Concurrently: true}},
		{"Analyze", "Analyzing...", maintenance.Op{Command: maintenance.Analyze, Target: rel}},
	}

	statusRow := propsheet.Static("Last action", "")
	facts := gate.FactsOf(r.sc)
	var btns []*widgets.Button
	var refused string
	for _, a := range actions {
		if a.op.Concurrently && i.Exclusion {
			continue // refused whoever asks: an exclusion constraint's index
		}
		if missing := gate.Refusing(facts, t, maintenanceRights(r.sc, a.op.Target, a.op)...); missing != nil {
			if refused == "" {
				refused = gate.ReadOnlyReason(facts, t, missing...)
			}
			continue
		}
		after := []func(){d.staleDetails}
		if a.op.Command == maintenance.Reindex {
			after = append(after, func() { d.app.explorer.ReloadFolders(r.sc, indexFolderOf(rel)) })
		}
		op, done := a.op, maintenanceDone(a.op)
		btns = append(btns, d.asyncStatusButton(a.label, statusRow, a.busy, func(ctx context.Context, report func(string)) (string, error) {
			res, err := maintenance.Run(ctx, r.sc.Server, op, maintenance.PollInterval, report)
			if err != nil {
				return "", err
			}
			if n := len(res.Notices); n > 0 {
				return fmt.Sprintf("%s finished: %s", done, strings.Join(res.Notices, "; ")), nil
			}
			return done + " finished", nil
		}, after...))
	}

	rows := []propsheet.Row{propsheet.Section("Actions")}
	if refused != "" {
		rows = append(rows, propsheet.Note(refused))
	}
	if len(btns) == 0 {
		return rows
	}
	return append(rows,
		propsheet.Buttons(btns...),
		statusRow,
		propsheet.Note("These actions run immediately, independent of OK/Cancel/Apply; closing the dialog cancels one in progress. "+
			"REINDEX blocks writes to the table while it runs, CONCURRENTLY does not but is slower. Press F5 to refresh this page's numbers afterward."),
	)
}

func pageIndexComment(r indexRelation, name string) propPage {
	return commentPage(r.sc, func(ctx context.Context) (text, owner string, err error) {
		i, parent, err := r.find(ctx, name)
		if err != nil {
			return "", "", err
		}
		return i.Comment, parent.owner, nil
	}, func(ctx context.Context, text string) error {
		return r.writes().SetIndexComment(ctx, name, text)
	})
}

// showIndexPropertiesFor opens Index Properties for the index name on r.
func (a *App) showIndexPropertiesFor(r indexRelation, name string) {
	d := a.propDialog()
	d.show(r.sc, r.dbName, "Index Properties", "Index: "+pgsql.QualifiedName(r.schema, name),
		r.noun()+": "+pgsql.QualifiedName(r.schema, r.rel),
		func() []propPage { return indexPropPages(d, r, name) })
}
