package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/propsheet"
)

// new_trigger_dialog.go is New Trigger (P8.7c, a table's, view's or foreign
// table's Triggers folder) and New Event Trigger (a database's Event
// Triggers folder): General — one CREATE TRIGGER or CREATE EVENT TRIGGER —
// then Comment. The function is picked from those returning trigger (or
// event_trigger), as the server requires. A trigger needs TRIGGER on its
// relation (gate.TriggerCreateRights, read from the relation's ACL, refused
// at OK); an event trigger a superuser (the menu's gate).

// functionsReturning lists the database's functions returning typ ("trigger",
// "event_trigger"); see triggerFunctions.
func functionsReturning(ctx context.Context, sc *db.ServerConn, dbName, typ string) ([]pgmo.ObjectName, error) {
	fns, err := sc.Server.DatabaseRef(dbName).Functions(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return nil, err
	}
	return triggerFunctions(fns, typ), nil
}

// triggerFunctions are those of fns returning typ and taking no arguments
// the trigger could not pass — a trigger function takes none declared — by
// qualified name: the user's first, then the system's, each in the server's
// order. The picker starts at the first, which would otherwise be
// pg_catalog's (an RI_FKey_ internal on every database, found driving it).
func triggerFunctions(fns []*pgmo.Function, typ string) []pgmo.ObjectName {
	var user, system []pgmo.ObjectName
	for _, f := range fns {
		if f.ReturnType != typ || len(f.ArgumentTypes) != 0 {
			continue
		}
		n := pgmo.ObjectName{Schema: f.Schema, Name: f.Name}
		if f.IsSystem {
			system = append(system, n)
		} else {
			user = append(user, n)
		}
	}
	return append(user, system...)
}

// functionPicker is the Function row over fns, or a note when there is none.
func functionPicker(fns []pgmo.ObjectName) *propsheet.SelectRow {
	items := slicex.Map(fns, func(f pgmo.ObjectName) string { return f.QualifiedName() })
	return propsheet.Select("Function", items, 0)
}

// pickedFunction is the Function row's function, or why there is none.
func pickedFunction(row *propsheet.SelectRow, fns []pgmo.ObjectName, returning string) (pgmo.ObjectName, error) {
	i := row.Selected()
	if i < 0 || i >= len(fns) {
		return pgmo.ObjectName{}, fmt.Errorf("the database has no function returning %s: create one first", returning)
	}
	return fns[i], nil
}

// ntrigPrefetch is everything New Trigger reads.
type ntrigPrefetch struct {
	rel       relationRead
	functions []pgmo.ObjectName
}

func fetchNewTriggerPrefetch(ctx context.Context, sc *db.ServerConn, at fetchScope) (*ntrigPrefetch, error) {
	rel, err := readRelation(ctx, sc, at.database, at.relationType, at.relation, relationParts{triggers: true})
	if err != nil {
		return nil, err
	}
	fns, err := functionsReturning(ctx, sc, at.database, "trigger")
	if err != nil {
		return nil, err
	}
	return &ntrigPrefetch{rel: rel, functions: fns}, nil
}

// NewTriggerDialog is the New Trigger dialog.
type NewTriggerDialog struct {
	relFolderDialog[ntrigPrefetch]
}

// NewNewTriggerDialog creates the dialog and wires its callbacks.
func NewNewTriggerDialog(app *App) *NewTriggerDialog {
	d := &NewTriggerDialog{}
	d.initOnRelation(app, newObjectConfig[ntrigPrefetch]{
		title: "New Trigger",
		noun:  "Trigger",
		pages: []string{"General", "Comment"},
		fetch: fetchNewTriggerPrefetch,
		build: d.build,
	})
	return d
}

var (
	triggerTimingItems = []string{"BEFORE", "AFTER", "INSTEAD OF"}
	triggerTimings     = []pgmo.TriggerTiming{pgmo.TriggerBefore, pgmo.TriggerAfter, pgmo.TriggerInsteadOf}
)

// triggerArguments reads the Arguments row: string literals the function
// gets in TG_ARGV, comma-separated, each trimmed.
func triggerArguments(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	parts := strings.Split(text, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
}

func (d *NewTriggerDialog) build(pf *ntrigPrefetch) {
	sc, dbName, schema, table := d.sc, d.dbName, d.schema, d.table
	name := newNameRow("Name")
	timing := propsheet.Select("Timing", triggerTimingItems, 0)
	if d.relationType == NodeView {
		timing.SetSelected(2)
	}
	insert := propsheet.Check("Insert", false)
	update := propsheet.Check("Update", false)
	del := propsheet.Check("Delete", false)
	truncate := propsheet.Check("Truncate", false)
	updateOf := propsheet.Text("Update of columns", "", 40)
	level := propsheet.Select("For each", []string{"ROW", "STATEMENT"}, 0)
	when := propsheet.Text("When", "", 40)
	fn := functionPicker(pf.functions)
	args := propsheet.Text("Arguments", "", 40)
	constraint := propsheet.Check("Constraint trigger", false)
	deferrable := propsheet.Check("Deferrable", false)
	initially := propsheet.Check("Initially deferred", false)
	oldTable := propsheet.Text("Old table as", "", 30)
	newTable := propsheet.Text("New table as", "", 30)
	rows := []propsheet.Row{
		propsheet.Section("Trigger"),
		name,
		d.relationRow(),
		propsheet.Note(newNameNote),
		propsheet.Section("Firing"),
		timing,
		insert, update, del, truncate,
		updateOf,
		level,
		when,
		propsheet.Note("Update of columns (comma-separated names) narrows UPDATE. When is a condition as SQL, OLD and NEW in a row trigger. " +
			"A view takes INSTEAD OF row triggers and statement triggers; TRUNCATE is a table's, a statement trigger's."),
		propsheet.Section("Function"),
		fn,
		args,
		propsheet.Note("A function returning trigger. Arguments are strings it receives in TG_ARGV, comma-separated."),
		propsheet.Section("Advanced"),
		constraint, deferrable, initially,
		oldTable, newTable,
		propsheet.Note("A constraint trigger is AFTER … FOR EACH ROW and may be deferred to the end of the transaction. " +
			"Old and new table name the transition tables an AFTER trigger sees."),
	}
	if len(pf.functions) == 0 {
		fn.SetReadOnly(true)
		rows = append(rows, propsheet.Note("The database has no function returning trigger: create one first."))
	}
	d.forms[0] = propsheet.NewForm(rows...)

	var req pgmo.CreateTriggerRequest
	d.objectName = func() string {
		return pgsql.QuoteIdent(typedName(name)) + " on " + pgsql.QualifiedName(schema, table)
	}
	d.preflight = func() error {
		n := typedName(name)
		if err := checkNewName("trigger", n, pf.rel.triggers.has, "on "+pgsql.QualifiedName(schema, table)); err != nil {
			return err
		}
		t := gate.Target{Owner: pf.rel.owner, Grants: pf.rel.grants}
		if f := gate.FactsOf(sc); !gate.RightsAllow(f, t, gate.TriggerCreateRights()...) {
			return fmt.Errorf("creating a trigger on %s requires %s", pgsql.QualifiedName(schema, table),
				strings.TrimPrefix(gate.RequiresText(f, t, gate.TriggerCreateRights()...), "Requires "))
		}
		function, err := pickedFunction(fn, pf.functions, "trigger")
		if err != nil {
			return err
		}
		req = pgmo.CreateTriggerRequest{Schema: schema, Table: table, Name: n,
			Timing: triggerTimings[max(timing.Selected(), 0)], ForEachRow: level.Selected() == 0,
			When: strings.TrimSpace(when.Value()), Function: function, Arguments: triggerArguments(args.Value()),
			Constraint: constraint.Checked(), Deferrable: deferrable.Checked() || initially.Checked(),
			InitiallyDeferred: initially.Checked(),
			OldTable:          typedName(oldTable), NewTable: typedName(newTable)}
		for _, e := range []struct {
			row *propsheet.CheckRow
			ev  pgmo.TriggerEvent
		}{{insert, pgmo.TriggerInsert}, {update, pgmo.TriggerUpdate}, {del, pgmo.TriggerDelete}, {truncate, pgmo.TriggerTruncate}} {
			if e.row.Checked() {
				req.Events = append(req.Events, e.ev)
			}
		}
		if req.UpdateColumns, err = identifierList("Update of columns", updateOf.Value()); err != nil {
			return err
		}
		switch {
		case len(req.Events) == 0:
			return errors.New("tick at least one event: Insert, Update, Delete or Truncate")
		case len(req.UpdateColumns) > 0 && !update.Checked():
			return errors.New("tick the Update event: Update of columns narrows it")
		case req.Deferrable && !req.Constraint:
			return errors.New("only a constraint trigger can be deferred: tick Constraint trigger, or untick Deferrable")
		case req.Constraint && (req.Timing != pgmo.TriggerAfter || !req.ForEachRow):
			return errors.New("a constraint trigger is AFTER … FOR EACH ROW")
		}
		return nil
	}
	d.applyFns[0] = func(ctx context.Context) error {
		_, err := sc.Server.DatabaseRef(dbName).CreateTrigger(ctx, req)
		return err
	}
	d.forms[1], d.applyFns[1] = newCommentForm(func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(dbName).TriggerRef(req.Schema, req.Table, req.Name).SetComment(ctx, text)
	})
}

// netrigPrefetch is everything New Event Trigger reads.
type netrigPrefetch struct {
	existing  nameSet
	functions []pgmo.ObjectName
}

func fetchNewEventTriggerPrefetch(ctx context.Context, sc *db.ServerConn, at fetchScope) (*netrigPrefetch, error) {
	ets, err := sc.Server.DatabaseRef(at.database).EventTriggers(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return nil, err
	}
	fns, err := functionsReturning(ctx, sc, at.database, "event_trigger")
	if err != nil {
		return nil, err
	}
	return &netrigPrefetch{existing: namesOf(ets, func(e *pgmo.EventTrigger) string { return e.Name }), functions: fns}, nil
}

// NewEventTriggerDialog is the New Event Trigger dialog.
type NewEventTriggerDialog struct {
	dbFolderDialog[netrigPrefetch]
}

// NewNewEventTriggerDialog creates the dialog and wires its callbacks.
func NewNewEventTriggerDialog(app *App) *NewEventTriggerDialog {
	d := &NewEventTriggerDialog{}
	d.initInFolder(app, newObjectConfig[netrigPrefetch]{
		title: "New Event Trigger",
		noun:  "Event trigger",
		pages: []string{"General", "Comment"},
		fetch: fetchNewEventTriggerPrefetch,
		build: d.build,
	})
	return d
}

// eventTriggerEvents are the Event picker's, login from 17.
func eventTriggerEvents(v pgmo.ServerVersion) []pgmo.EventTriggerEvent {
	evs := []pgmo.EventTriggerEvent{pgmo.EventTriggerDDLCommandStart, pgmo.EventTriggerDDLCommandEnd,
		pgmo.EventTriggerSQLDrop, pgmo.EventTriggerTableRewrite}
	if v >= pgmo.PostgreSQL17 {
		evs = append(evs, pgmo.EventTriggerLogin)
	}
	return evs
}

func (d *NewEventTriggerDialog) build(pf *netrigPrefetch) {
	sc, dbName := d.sc, d.dbName
	events := eventTriggerEvents(sc.Server.Version())
	labels := slicex.Map(events, func(e pgmo.EventTriggerEvent) string { return string(e) })
	name := newNameRow("Name")
	event := propsheet.Select("Event", labels, 0)
	tags := propsheet.Text("When tag in", "", 40)
	fn := functionPicker(pf.functions)
	rows := []propsheet.Row{
		propsheet.Section("Event trigger"),
		name,
		propsheet.Static("Database", dbName),
		propsheet.Note(newNameNote),
		propsheet.Section("Firing"),
		event,
		tags,
		fn,
		propsheet.Note("When tag in narrows it to command tags, comma-separated (CREATE TABLE, DROP FUNCTION); blank fires for every command the event covers. " +
			"The function returns event_trigger. An event trigger is the database's, created and owned by a superuser."),
	}
	if len(pf.functions) == 0 {
		fn.SetReadOnly(true)
		rows = append(rows, propsheet.Note("The database has no function returning event_trigger: create one first."))
	}
	d.forms[0] = propsheet.NewForm(rows...)

	var req pgmo.CreateEventTriggerRequest
	d.objectName = func() string { return pgsql.QuoteIdent(typedName(name)) }
	d.preflight = func() error {
		n := typedName(name)
		if err := checkNewName("event trigger", n, pf.existing.has, "in database "+pgsql.QuoteIdent(dbName)); err != nil {
			return err
		}
		function, err := pickedFunction(fn, pf.functions, "event_trigger")
		if err != nil {
			return err
		}
		req = pgmo.CreateEventTriggerRequest{Name: n, Event: events[max(event.Selected(), 0)], Function: function}
		for _, t := range strings.Split(tags.Value(), ",") {
			if t = strings.TrimSpace(t); t != "" {
				req.Tags = append(req.Tags, strings.ToUpper(t))
			}
		}
		return nil
	}
	d.applyFns[0] = func(ctx context.Context) error {
		_, err := sc.Server.DatabaseRef(dbName).CreateEventTrigger(ctx, req)
		return err
	}
	d.forms[1], d.applyFns[1] = newCommentForm(func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(dbName).EventTriggerRef(req.Name).SetComment(ctx, text)
	})
}

// showNewTriggerDialog is a relation's Triggers folder's New Trigger....
func (a *App) showNewTriggerDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newTriggerDialog().show(sc, node)
}

// showNewEventTriggerDialog is the Event Triggers folder's New Event
// Trigger....
func (a *App) showNewEventTriggerDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newEventTriggerDialog().show(sc, node)
}
