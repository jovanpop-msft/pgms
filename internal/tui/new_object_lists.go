package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/widgets"
)

// new_object_lists.go is the list page the P8.7c New dialogs share: the
// columns of a table, the key columns of an index, the arguments of a
// routine, the labels of an enum, the attributes of a composite type, the
// checks of a domain or a table. A propsheet.ListEditor over items that are
// all new — added by name under the grid, edited in the detail rows below,
// removed — with Move Up and Move Down where the order is the object's (a
// column's place, an enum's sort order).

// readOnlySetter is a detail row that can be locked while no item is
// selected.
type readOnlySetter interface{ SetReadOnly(bool) }

// itemListSpec describes one list page over items of type E.
type itemListSpec[E any] struct {
	// noun names one item in the hints ("column"); nameLabel is the Add
	// field's label, "" for "New <noun>".
	noun, nameLabel string
	headers         []string
	cells           func(*E) []string
	// newItem makes the item Add names; an error refuses the name, its text
	// the hint.
	newItem func(name string) (*E, error)
	// detail are the rows editing the selected item; show fills them from
	// one (never nil: with nothing selected they are blanked by blank, or
	// left, and locked), commit folds them back.
	detail []propsheet.Row
	show   func(*E)
	commit func(*E)
	blank  func()
	// edited, if set, runs after the user changes a detail row, the change
	// already in the item. Use it, not the row's SetOnChange, which
	// newItemList takes.
	edited func()
	// heading is the grid's section title, detailHeading the detail rows';
	// note the page's closing note.
	heading, detailHeading, note string
	// ordered adds Move Up and Move Down: the items' order is the object's.
	ordered bool
}

// itemList is a running list page: items in order, as the page has them.
type itemList[E any] struct {
	items []*E
	list  *propsheet.ListEditor[*E]
	// move moves the selected item by delta places, the selection with it
	// (propsheet.BindGridMove); nil on an unordered list.
	move func(delta int) bool
}

// newItemList builds the page over spec.
func newItemList[E any](spec itemListSpec[E]) (*itemList[E], *propsheet.Form) {
	l := &itemList[E]{}
	lock := func(v bool) {
		for _, r := range spec.detail {
			if s, ok := r.(readOnlySetter); ok {
				s.SetReadOnly(v)
			}
		}
	}
	l.list = propsheet.NewListEditor(propsheet.ListEditorSpec[*E]{
		Noun:       spec.noun,
		NameLabel:  spec.nameLabel,
		NameWidth:  32,
		Headers:    spec.headers,
		GridHeight: 8,
		Items:      func() []*E { return l.items },
		Cells:      spec.cells,
		Show: func(e *E) {
			if e == nil {
				if spec.blank != nil {
					spec.blank()
				}
				lock(true)
				return
			}
			lock(false)
			if spec.show != nil {
				spec.show(e)
			}
		},
		Commit: func(e *E) {
			if spec.commit != nil {
				spec.commit(e)
			}
		},
		Add: func(name string) (string, bool) {
			e, err := spec.newItem(name)
			if err != nil {
				return err.Error(), false
			}
			l.items = append(l.items, e)
			return "", true
		},
		Remove: func(e *E) (string, bool) {
			l.items = slices.DeleteFunc(l.items, func(x *E) bool { return x == e })
			return "", true
		},
		Dirty:  func() bool { return len(l.items) > 0 },
		Revert: func() { l.items = nil },
	})
	// The grid follows the detail rows as they are edited, not only once the
	// selection moves (gossms's policy categories do the same).
	onDetailEdit(spec.detail, func() {
		if l.list.Current() == nil {
			return // a Revert puts the rows back after the items are gone
		}
		l.list.Commit()
		l.list.Redraw()
		if spec.edited != nil {
			spec.edited()
		}
	})
	rows := []propsheet.Row{propsheet.Section(spec.heading), l.list.GridRow()}
	if spec.ordered {
		l.move = propsheet.BindGridMove(l.list.Grid(), spec.headers,
			func() [][]string {
				return slicex.Map(l.items, spec.cells)
			},
			l.list.Commit,
			func() {}, // the detail rows already show the item moved
			func(from, to int) bool {
				l.items[from], l.items[to] = l.items[to], l.items[from]
				return true
			})
		rows = append(rows, propsheet.Buttons(
			widgets.NewButton("Move Up", func() { l.move(-1) }),
			widgets.NewButton("Move Down", func() { l.move(1) })))
	}
	// Add and Remove under the grid, above the detail rows: a constraint's
	// thirteen rows pushed them off a 40-line screen (found driving it).
	rows = append(rows, addRemoveRows(l.list, spec.noun)...)
	if len(spec.detail) > 0 {
		rows = append(rows, propsheet.Section(spec.detailHeading))
		rows = append(rows, spec.detail...)
	}
	if spec.note != "" {
		rows = append(rows, propsheet.Note(spec.note))
	}
	return l, l.list.NewForm(rows...)
}

// addRemoveRows is list's Add and Remove rows, the name field refusing to be
// saved over: a name typed and never added would be dropped without a word by an
// OK that reports success.
func addRemoveRows[E comparable](list *propsheet.ListEditor[E], noun string) []propsheet.Row {
	rows := list.AddRemoveRows()
	for _, r := range rows {
		if name, ok := r.(*propsheet.TextRow); ok {
			name.SetValidate(func(v string) error {
				if v = strings.TrimSpace(v); v != "" {
					return fmt.Errorf("the %s %s is typed but not added: press Add, or clear the name", noun, v)
				}
				return nil
			})
		}
	}
	return rows
}

// onDetailEdit runs fn after the user changes any of rows; setting one from
// code does not. It replaces the rows' SetOnChange.
func onDetailEdit(rows []propsheet.Row, fn func()) {
	for _, r := range rows {
		switch r := r.(type) {
		case *propsheet.TextRow:
			r.SetOnChange(func(string) { fn() })
		case *propsheet.CheckRow:
			r.SetOnChange(func(bool) { fn() })
		case *propsheet.SelectRow:
			r.SetOnChange(func(string) { fn() })
		}
	}
}

// uniqueItemName refuses name when one of items already has it (as named
// reads it): the server refuses two columns, labels or attributes of one
// name.
func uniqueItemName[E any](what, name string, items []*E, named func(*E) string) error {
	if name == "" {
		return fmt.Errorf("type the %s's name", what)
	}
	for _, e := range items {
		if named(e) == name {
			return fmt.Errorf("there is already a %s named %s", what, name)
		}
	}
	return nil
}
