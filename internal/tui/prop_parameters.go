package tui

import (
	"context"
	"slices"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/propsheet"
)

// prop_parameters.go is the Parameters page Database and Role Properties share
// (P8.5b): the configuration defaults ALTER DATABASE … SET and ALTER ROLE … SET
// store, applied when a session starts. A list editor — the settings in a
// grid, the selected one's value below it, a name field with Add and Remove —
// as gossms's resource-pool pages (resource_governor_props.go). A role's page
// also lists its ALTER ROLE … IN DATABASE … SET defaults, one Database column
// telling them apart.
//
// A value is typed as SHOW prints it and written back as
// pgmo.ParameterSetting.Values splits a stored one: a list-quoted parameter
// (search_path) one element each, any other one literal the server parses.
//
// P8.5c reuses the page for a routine's SET clauses (ALTER FUNCTION … SET)
// and for a relation's storage parameters (ALTER TABLE … SET (…)): no storage
// parameter is list-quoted, so Values hands each value back whole.

// paramEdit is one parameter default as loaded and as the page now says.
type paramEdit struct {
	propsheet.PendingState
	// scope is the database a role's setting is stored for, "" for every
	// database (and always "" on a database's page).
	scope     string
	name      string
	orig, cur string
}

func (e *paramEdit) changed() bool { return e.cur != e.orig }

// paramKey is a setting's identity on its page: one default per scope and
// parameter.
func paramKey(scope, name string) string { return scope + "\x00" + name }

// paramAllDatabases is the Database column's text for a role's setting stored
// for every database.
const paramAllDatabases = "(all databases)"

// paramScopeLabel is scope as the Database column shows it.
func paramScopeLabel(scope string) string {
	if scope == "" {
		return paramAllDatabases
	}
	return scope
}

// paramsSpec is what a Parameters page reads and writes.
type paramsSpec struct {
	// settings are the stored defaults by scope ("" for the page's own).
	settings map[string][]pgmo.ParameterSetting
	// scopes are the databases a role's setting may be added for, in order;
	// nil on a database's page, which has no Database column.
	scopes []string
	// set and reset write one default; set's values are Values' split.
	set   func(ctx context.Context, scope, name string, values ...string) error
	reset func(ctx context.Context, scope, name string) error
	note  string

	// heading is the grid's section title; "" for "Parameter defaults".
	heading string
	// lead are rows shown above the grid (a Storage page's size and
	// tablespace), which the caller's own apply writes.
	lead []propsheet.Row

	// setValue, when set, takes each set in place of set: the value as
	// typed, unsplit (a New dialog's, collected into its CREATE).
	setValue func(name, value string)
}

// sameParamName compares parameter names as the server does
// (guc_name_compare): case-insensitively, a custom name's case included.
func sameParamName(a, b string) bool { return strings.EqualFold(a, b) }

// paramEdits flattens spec's settings into edit rows: the page's own scope
// first, then each database's in scopes order.
func paramEdits(spec paramsSpec) []*paramEdit {
	order := append([]string{""}, spec.scopes...)
	var out []*paramEdit
	for _, scope := range order {
		for _, p := range spec.settings[scope] {
			out = append(out, &paramEdit{scope: scope, name: p.Name, orig: p.Value, cur: p.Value})
		}
	}
	return out
}

// parametersForm builds the Parameters page over spec and the apply writing
// its edits: removals (RESET), then changed values, then additions. A name
// already listed, one being removed included, cannot be added again
// (PendingEdits.Taken), so no two writes name one setting.
func parametersForm(spec paramsSpec) (*propsheet.Form, propApply) {
	loaded := paramEdits(spec)
	edits := propsheet.NewPendingEdits(loaded,
		func(a, b string) bool {
			sa, na, _ := strings.Cut(a, "\x00")
			sb, nb, _ := strings.Cut(b, "\x00")
			return sa == sb && sameParamName(na, nb)
		},
		func(e *paramEdit) string { return paramKey(e.scope, e.name) },
		(*paramEdit).changed,
		func(e *paramEdit) { e.cur = e.orig })

	scoped := spec.scopes != nil
	headers := []string{"Parameter", "Value"}
	if scoped {
		headers = []string{"Database", "Parameter", "Value"}
	}
	selected := propsheet.Static("Parameter", "")
	value := propsheet.Text("Value", "", 40)
	var addScope *propsheet.SelectRow
	if scoped {
		addScope = propsheet.Select("Add for", append([]string{paramAllDatabases}, spec.scopes...), 0)
		// Where the next Add goes, not an edit of its own.
		addScope.SetDirtyTracked(false)
	}

	list := propsheet.NewListEditor(propsheet.ListEditorSpec[*paramEdit]{
		Noun:       "parameter",
		NameLabel:  "New parameter",
		NameWidth:  32,
		Headers:    headers,
		GridHeight: min(max(len(loaded), 3)+2, 10),
		Items:      edits.Visible,
		Cells: func(e *paramEdit) []string {
			name := e.name
			if e.IsNew {
				name += " (new)"
			}
			if scoped {
				return []string{paramScopeLabel(e.scope), name, e.cur}
			}
			return []string{name, e.cur}
		},
		Show: func(e *paramEdit) {
			if e == nil {
				selected.SetValue("")
				value.SetValue("")
				value.SetReadOnly(true)
				return
			}
			label := e.name
			if scoped {
				label += " — " + paramScopeLabel(e.scope)
			}
			selected.SetValue(label)
			value.SetValue(e.cur)
			value.SetReadOnly(false)
		},
		Commit: func(e *paramEdit) { e.cur = value.Value() },
		Add: func(name string) (string, bool) {
			name = strings.TrimSpace(name)
			if name == "" {
				return "Type the parameter's name.", false
			}
			scope := ""
			if addScope != nil && addScope.Selected() > 0 {
				scope = addScope.Value()
			}
			if edits.Taken(paramKey(scope, name)) {
				return name + " is already listed for " + paramScopeLabel(scope) + " (Ctrl+Z restores one being removed): change its value instead.", false
			}
			edits.Add(&paramEdit{scope: scope, name: name})
			return "Type " + name + "'s value in Value above.", true
		},
		Remove: func(e *paramEdit) (string, bool) {
			edits.Remove(e)
			return "", true
		},
		Dirty:  edits.Dirty,
		Revert: edits.Revert,
	})
	// The grid shows the value as it is typed, not once the selection moves.
	onDetailEdit([]propsheet.Row{value}, func() {
		if list.Current() == nil {
			return // a Revert puts the row back after its item is gone
		}
		list.Commit()
		list.Redraw()
	})

	heading := spec.heading
	if heading == "" {
		heading = "Parameter defaults"
	}
	rows := append(slices.Clone(spec.lead),
		propsheet.Section(heading),
		list.GridRow(),
		propsheet.Section("Selected parameter"),
		selected,
		value,
	)
	addRemove := addRemoveRows(list, "parameter")
	if addScope != nil {
		// The scope picker beside the name it adds: after the section heading.
		addRemove = slices.Insert(addRemove, 1, propsheet.Row(addScope))
	}
	rows = append(rows, addRemove...)
	rows = append(rows, propsheet.Note(spec.note))

	apply := func(ctx context.Context) error {
		resets, sets := paramWrites(edits.All())
		for _, e := range resets {
			if err := spec.reset(ctx, e.scope, e.name); err != nil {
				return err
			}
		}
		for _, e := range sets {
			if spec.setValue != nil {
				spec.setValue(e.name, e.cur)
				continue
			}
			v := pgmo.ParameterSetting{Name: e.name, Value: e.cur}
			if err := spec.set(ctx, e.scope, e.name, v.Values()...); err != nil {
				return err
			}
		}
		return nil
	}
	return list.NewForm(rows...), apply
}

// paramWrites is what Apply writes of all, the page's rows: the loaded rows
// being removed to RESET, then the changed loaded rows and the added ones to
// SET, in that order. A row added and removed again is forgotten by
// PendingEdits and is not in all.
func paramWrites(all []*paramEdit) (resets, sets []*paramEdit) {
	var added []*paramEdit
	for _, e := range all {
		switch {
		case e.Removing:
			resets = append(resets, e)
		case e.IsNew:
			added = append(added, e)
		case e.changed():
			sets = append(sets, e)
		}
	}
	return resets, append(sets, added...)
}

// newParametersForm is a New dialog's Parameters page: the list editor over
// no settings, and collect, the settings added, in order, as typed — what
// the CREATE writes (a routine's SET clauses, a relation's WITH (…)). It
// reads the page's items alone, so it may run on the UI goroutine.
func newParametersForm(heading, note string, lead ...propsheet.Row) (*propsheet.Form, func() []pgmo.ParameterSetting) {
	var got []pgmo.ParameterSetting
	f, apply := parametersForm(paramsSpec{
		heading: heading,
		note:    note,
		lead:    lead,
		setValue: func(name, value string) {
			got = append(got, pgmo.ParameterSetting{Name: name, Value: value})
		},
	})
	return f, func() []pgmo.ParameterSetting {
		got = nil
		// Nothing loaded, so nothing resets: the apply reaches setValue alone.
		_ = apply(context.Background())
		return got
	}
}
