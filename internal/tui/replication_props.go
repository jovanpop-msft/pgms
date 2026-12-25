package tui

import (
	"context"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/propsheet"
)

// replication_props.go is the read-only Properties of a publication and a
// subscription (W11; gossms's replication_props.go): every page shows and
// none writes, as replication is browsed in v1, never configured
// (docs/decisions.md § Replication: read only). A publication's pages are
// gossms's General, Articles (here Tables: the FOR TABLE members with their
// column lists and row filters, and the TABLES IN SCHEMA schemas) and Filter
// Rows, plus Published Tables, the server's expansion of all of it
// (pg_publication_tables); SQL Server's Snapshot, Subscription Options and
// publisher-side Subscriptions have no PostgreSQL counterpart — a publisher
// does not know its subscribers, only their slots, which are the
// dashboard's. A subscription's are General and Tables, each table's
// synchronization state (pg_subscription_rel).
//
// The finders read through the database's pool, the one the Details pane's
// listing read through, so the two agree on what the object is.

// findPublication resolves a publication of dbName by name.
func findPublication(ctx context.Context, sc *db.ServerConn, dbName, name string) (*pgmo.Publication, error) {
	return sc.Server.DatabaseRef(dbName).PublicationByName(ctx, name)
}

// findSubscription resolves a subscription belonging to dbName by name.
func findSubscription(ctx context.Context, sc *db.ServerConn, dbName, name string) (*pgmo.Subscription, error) {
	return sc.Server.DatabaseRef(dbName).SubscriptionByName(ctx, name)
}

// replicationReadOnlyNote closes each General page, as gossms's does.
const replicationReadOnlyNote = "Replication is read-only here: publications and subscriptions are browsed, not created or altered."

// -- Publication ----------------------------------------------------------------

func publicationPropPages(sc *db.ServerConn, dbName, name string) []propPage {
	load := func(ctx context.Context) (*pgmo.Publication, error) { return findPublication(ctx, sc, dbName, name) }
	return []propPage{
		pagePublicationGeneral(load),
		pagePublicationTables(load),
		pagePublicationFilterRows(load),
		pagePublishedTables(load),
	}
}

func pagePublicationGeneral(find func(context.Context) (*pgmo.Publication, error)) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			p, err := find(ctx)
			if err != nil {
				return nil, nil, err
			}
			rows := []propsheet.Row{
				propsheet.Section("Publication"),
				propsheet.Static("Name", p.Name),
				propsheet.Static("OID", strconv.FormatUint(uint64(p.OID), 10)),
				propsheet.Static("Owner", p.Owner),
				propsheet.Static("Database", p.Database().Name),
			}
			rows = append(rows, nonEmptyRows([2]string{"Comment", p.Comment})...)
			rows = append(rows,
				propsheet.Section("Publishes"),
				propsheet.Static("All tables", boolStr(p.AllTables)),
				propsheet.Static("Operations", orNone(publishedOperations(p))),
				propsheet.Static("Via partition root", boolStr(p.ViaRoot)),
			)
			rows = append(rows, nonEmptyRows([2]string{"Generated columns", p.GeneratedColumns})...)
			rows = append(rows, propsheet.Note(replicationReadOnlyNote))
			return propsheet.NewForm(rows...), nil, nil
		},
	}
}

// publicationTableName is a member's "schema.table", as Details names a
// relation.
func publicationTableName(t *pgmo.PublicationTable) string {
	return t.Schema + "." + t.Name
}

// publishedColumns is a member's column list, "(all)" for none: every
// column is published.
func publishedColumns(t *pgmo.PublicationTable) string {
	if t.Columns == nil {
		return "(all)"
	}
	return strings.Join(t.Columns, ", ")
}

// publicationTableColumns are the Tables and Published Tables grids'
// columns.
var publicationTableColumns = []string{"Table", "Columns", "Row filter"}

// publicationTableRows is a grid row per member: its name, column list and
// row filter.
func publicationTableRows(ts []*pgmo.PublicationTable) [][]string {
	return slicex.Map(ts, func(t *pgmo.PublicationTable) []string {
		return []string{publicationTableName(t), publishedColumns(t), t.RowFilter}
	})
}

// publicationMembersNote is what the Tables page says of a publication whose
// tables are not (only) its FOR TABLE list; "" for one whose list is all.
func publicationMembersNote(p *pgmo.Publication, schemas []string) string {
	switch {
	case p.AllTables:
		return "FOR ALL TABLES: every table of the database, now and later, is published; Published Tables lists them."
	case len(schemas) > 0:
		return "Every table in the schemas above, now and later, is published too; Published Tables lists them all."
	}
	return ""
}

func pagePublicationTables(find func(context.Context) (*pgmo.Publication, error)) propPage {
	return propPage{
		title: "Tables",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			p, err := find(ctx)
			if err != nil {
				return nil, nil, err
			}
			tables, err := p.Tables(ctx)
			if err != nil {
				return nil, nil, err
			}
			schemas, err := p.Schemas(ctx)
			if err != nil {
				return nil, nil, err
			}
			grid := controls.NewDataGrid()
			grid.SetData(publicationTableColumns, publicationTableRows(tables))

			// The selected member's list and filter in full: a grid cell cuts
			// a long one.
			columns := propsheet.Static("Columns", "")
			filter := propsheet.Static("Row filter", "")
			propsheet.NewStaticBlock(columns, filter).BindGrid(grid, func(row int) []string {
				return []string{publishedColumns(tables[row]), orNone(tables[row].RowFilter)}
			})

			rows := []propsheet.Row{
				propsheet.Section("Tables (FOR TABLE): " + strconv.Itoa(len(tables))),
				propsheet.NewGridRow(grid, 8),
				propsheet.Section("Selected table"),
				columns, filter,
				propsheet.Section("Schemas (FOR TABLES IN SCHEMA)"),
				propsheet.Static("Schemas", orNone(strings.Join(schemas, ", "))),
			}
			if note := publicationMembersNote(p, schemas); note != "" {
				rows = append(rows, propsheet.Note(note))
			}
			return propsheet.NewForm(rows...), nil, nil
		},
	}
}

// publicationFilterRows is the Filter Rows grid's rows: the members with a
// row filter.
func publicationFilterRows(ts []*pgmo.PublicationTable) [][]string {
	var rows [][]string
	for _, t := range ts {
		if t.RowFilter != "" {
			rows = append(rows, []string{publicationTableName(t), t.RowFilter})
		}
	}
	return rows
}

func pagePublicationFilterRows(find func(context.Context) (*pgmo.Publication, error)) propPage {
	return propPage{
		title: "Filter Rows",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			p, err := find(ctx)
			if err != nil {
				return nil, nil, err
			}
			tables, err := p.Tables(ctx)
			if err != nil {
				return nil, nil, err
			}
			rows := publicationFilterRows(tables)
			grid := controls.NewDataGrid()
			grid.SetData([]string{"Table", "Row filter"}, rows)
			f := propsheet.NewForm(
				propsheet.Section("Filtered tables"),
				propsheet.NewGridRow(grid, 10),
			)
			// Only a FOR TABLE member takes WHERE (…): a schema's tables and
			// FOR ALL TABLES publish every row.
			if len(rows) == 0 {
				f.Add(propsheet.Note("No table of this publication is filtered: every row of every published table is replicated."))
			}
			return f, nil, nil
		},
	}
}

func pagePublishedTables(find func(context.Context) (*pgmo.Publication, error)) propPage {
	return propPage{
		title: "Published Tables",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			p, err := find(ctx)
			if err != nil {
				return nil, nil, err
			}
			tables, err := p.PublishedTables(ctx)
			if err != nil {
				return nil, nil, err
			}
			grid := controls.NewDataGrid()
			grid.SetData(publicationTableColumns, publicationTableRows(tables))
			note := "What the server publishes now (pg_publication_tables): FOR ALL TABLES and schemas expanded, the columns actually sent."
			if p.ViaRoot {
				note += " A partition's changes are published as its root's."
			}
			return propsheet.NewForm(
				propsheet.Section("Published tables: "+strconv.Itoa(len(tables))),
				propsheet.NewGridRow(grid, 14),
				propsheet.Note(note),
			), nil, nil
		},
	}
}

// showPublicationPropertiesFor opens the read-only Publication Properties.
func (a *App) showPublicationPropertiesFor(sc *db.ServerConn, dbName, name string) {
	a.propDialog().show(sc, dbName, "Publication Properties", "Publication: "+name, "Database: "+dbName,
		func() []propPage { return publicationPropPages(sc, dbName, name) })
}

// -- Subscription ---------------------------------------------------------------

func subscriptionPropPages(sc *db.ServerConn, dbName, name string) []propPage {
	load := func(ctx context.Context) (*pgmo.Subscription, error) { return findSubscription(ctx, sc, dbName, name) }
	return []propPage{
		pageSubscriptionGeneral(load),
		pageSubscriptionTables(load),
	}
}

// subscriptionSlot is the slot_name row: NONE, as CREATE SUBSCRIPTION
// writes it, for a subscription without one.
func subscriptionSlot(s *pgmo.Subscription) string {
	if s.SlotName == "" {
		return "NONE"
	}
	return s.SlotName
}

func pageSubscriptionGeneral(find func(context.Context) (*pgmo.Subscription, error)) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			s, err := find(ctx)
			if err != nil {
				return nil, nil, err
			}
			rows := []propsheet.Row{
				propsheet.Section("Subscription"),
				propsheet.Static("Name", s.Name),
				propsheet.Static("OID", strconv.FormatUint(uint64(s.OID), 10)),
				propsheet.Static("Owner", s.Owner),
				propsheet.Static("Database", s.Database),
				propsheet.Static("Enabled", boolStr(s.Enabled)),
			}
			rows = append(rows, nonEmptyRows([2]string{"Comment", s.Comment})...)
			rows = append(rows,
				propsheet.Section("Publisher"),
				propsheet.Static("Connection", subscriptionConnInfo(s)),
				propsheet.Static("Publications", strings.Join(s.Publications, ", ")),
				propsheet.Static("Slot", subscriptionSlot(s)),
				propsheet.Section("Options"),
				propsheet.Static("Synchronous commit", s.SynchronousCommit),
				propsheet.Static("Binary", boolStr(s.Binary)),
				propsheet.Static("Streaming", s.Streaming),
				propsheet.Static("Two-phase", s.TwoPhaseState),
				propsheet.Static("Disable on error", boolStr(s.DisableOnError)),
			)
			if s.SkipLSN != 0 {
				rows = append(rows, propsheet.Static("Skip LSN", s.SkipLSN.String()))
			}
			// 16's options; OriginFilter is "" before, where none exists.
			if s.OriginFilter != "" {
				rows = append(rows,
					propsheet.Static("Origin", s.OriginFilter),
					propsheet.Static("Password required", boolStr(s.PasswordRequired)),
					propsheet.Static("Run as owner", boolStr(s.RunAsOwner)))
			}
			if s.Failover {
				rows = append(rows, propsheet.Static("Failover", boolStr(true)))
			}
			rows = append(rows, propsheet.Note(replicationReadOnlyNote))
			return propsheet.NewForm(rows...), nil, nil
		},
	}
}

// subscriptionTableColumns are the subscription's Tables grid's columns.
var subscriptionTableColumns = []string{"Table", "State", "LSN"}

// subscriptionTableRows is a grid row per table: its name, state and the
// position of its last state change.
func subscriptionTableRows(ts []*pgmo.SubscriptionTable) [][]string {
	return slicex.Map(ts, func(t *pgmo.SubscriptionTable) []string {
		return []string{t.Schema + "." + t.Name, t.State.String(), lsnText(t.LSN)}
	})
}

// subscriptionStateSummary counts the tables by state, in the states' order
// of progress: "2 ready, 1 data copy"; "" for none.
func subscriptionStateSummary(ts []*pgmo.SubscriptionTable) string {
	counts := map[pgmo.SubscriptionTableState]int{}
	for _, t := range ts {
		counts[t.State]++
	}
	var parts []string
	for _, st := range []pgmo.SubscriptionTableState{pgmo.SubscriptionTableReady, pgmo.SubscriptionTableSynchronized,
		pgmo.SubscriptionTableFinishedCopy, pgmo.SubscriptionTableDataCopy, pgmo.SubscriptionTableInit} {
		if n := counts[st]; n > 0 {
			parts = append(parts, strconv.Itoa(n)+" "+st.String())
			delete(counts, st)
		}
	}
	// A state a later server adds, by its code.
	other := 0
	for _, n := range counts {
		other += n
	}
	if other > 0 {
		parts = append(parts, strconv.Itoa(other)+" other")
	}
	return strings.Join(parts, ", ")
}

func pageSubscriptionTables(find func(context.Context) (*pgmo.Subscription, error)) propPage {
	return propPage{
		title: "Tables",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			s, err := find(ctx)
			if err != nil {
				return nil, nil, err
			}
			tables, err := s.Tables(ctx)
			if err != nil {
				return nil, nil, err
			}
			grid := controls.NewDataGrid()
			grid.SetData(subscriptionTableColumns, subscriptionTableRows(tables))
			f := propsheet.NewForm(
				propsheet.Section("Tables: "+strconv.Itoa(len(tables))),
				propsheet.NewGridRow(grid, 14),
			)
			if len(tables) == 0 {
				f.Add(propsheet.Note("No table yet: created with connect = false, or its publications publish none; ALTER SUBSCRIPTION … REFRESH PUBLICATION reads them."))
			} else {
				f.Add(propsheet.Static("States", subscriptionStateSummary(tables)))
				f.Add(propsheet.Note("A table is ready once its initial copy is done and the apply worker has taken it over; the Replication Dashboard shows the workers."))
			}
			return f, nil, nil
		},
	}
}

// showSubscriptionPropertiesFor opens the read-only Subscription Properties.
func (a *App) showSubscriptionPropertiesFor(sc *db.ServerConn, dbName, name string) {
	a.propDialog().show(sc, dbName, "Subscription Properties", "Subscription: "+name, "Database: "+dbName,
		func() []propPage { return subscriptionPropPages(sc, dbName, name) })
}
