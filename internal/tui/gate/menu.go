package gate

import (
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls"
)

// menu.go wraps a menu item in the rule: its Enabled predicate ANDed with the
// gate's answer, and a Note saying what is missing while withheld.

// ItemAll is Item for an action needing a right from each of groups
// (AllowsAll): gated on the first group that refuses, its note the item's, or
// the first when none does. The menu is rebuilt on each open, from the cached
// probe, so which group refuses is settled here.
func ItemAll(item controls.MenuItem, sc *db.ServerConn, t Target, groups ...[]Right) controls.MenuItem {
	if len(groups) == 0 {
		return item
	}
	group := Refusing(FactsOf(sc), t, groups...)
	if group == nil {
		group = groups[0]
	}
	return Item(item, sc, t, group...)
}

// Item returns item with its Enabled predicate extended to ask the gate,
// ANDed with any it had: either reason withholds. The note names what is
// missing and shows only when the rights are why the item is grey.
func Item(item controls.MenuItem, sc *db.ServerConn, t Target, rights ...Right) controls.MenuItem {
	if len(rights) == 0 {
		return item
	}
	prev := item.Enabled
	// Read once: the menu is rebuilt on each open and Note is a string.
	item.Note = FactsOf(sc).note(t, rights...)
	// prev alone decides: NoteWhen is consulted only while disabled, and with
	// prev passing that means the gate said no.
	item.NoteWhen = func() bool { return prev == nil || prev() }
	item.Enabled = func() bool {
		if prev != nil && !prev() {
			return false
		}
		return Allows(sc, t, rights...)
	}
	return item
}
