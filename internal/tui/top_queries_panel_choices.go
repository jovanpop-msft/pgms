package tui

import (
	"slices"
	"strconv"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/containers"
)

// top_queries_panel_choices.go binds the selector row's values, labels and
// menus to the panel's selections (gossms's query_store_panel_choices.go).
// A menu's items act on a value, not a position, and only while the panel is
// active and no read is out.

type tqChoices struct {
	order      containers.ChoiceSelector[pgmo.StatementOrder]
	window     containers.ChoiceSelector[tqWindow]
	database   containers.ChoiceSelector[bool]
	top        containers.ChoiceSelector[int]
	statements containers.ChoiceSelector[bool]
}

// invalidate retires every action already handed out; the next draw offers
// fresh ones.
func (c *tqChoices) invalidate() {
	c.order.Invalidate()
	c.window.Invalidate()
	c.database.Invalidate()
	c.top.Invalidate()
	c.statements.Invalidate()
}

// tqOrderIndex is o's position in tqOrders.
func tqOrderIndex(o pgmo.StatementOrder) int {
	return slices.IndexFunc(tqOrders, func(e tqOrder) bool { return e.order == o })
}

// bindChoices binds the five selectors. allDBs and topLevel are their own
// values: false and true are the Database and Statements menus' two items.
func (p *TopQueriesPanel) bindChoices() {
	p.choices.order.SetConfig(containers.ChoiceConfig[pgmo.StatementOrder]{
		Values: func() []pgmo.StatementOrder {
			return slicex.Map(tqOrders, func(o tqOrder) pgmo.StatementOrder { return o.order })
		},
		Current: func() (pgmo.StatementOrder, bool) { return p.order().order, true },
		Label:   func(o pgmo.StatementOrder) string { return tqOrders[tqOrderIndex(o)].label },
		Enabled: func(pgmo.StatementOrder) bool { return !p.busy },
		Choose:  func(o pgmo.StatementOrder) { p.orderIdx = tqOrderIndex(o); p.Load() },
		Prefix:  "Order:",
	})
	p.choices.window.SetConfig(containers.ChoiceConfig[tqWindow]{
		Values:  func() []tqWindow { return tqWindows },
		Current: func() (tqWindow, bool) { return tqWindows[p.windowIdx], true },
		Label:   func(w tqWindow) string { return w.label },
		Enabled: func(tqWindow) bool { return !p.busy },
		Choose:  func(w tqWindow) { p.windowIdx = slices.Index(tqWindows, w); p.Load() },
		Prefix:  "Window:",
	})
	p.choices.database.SetConfig(containers.ChoiceConfig[bool]{
		Values:  func() []bool { return []bool{false, true} },
		Current: func() (bool, bool) { return p.allDBs, true },
		Label: func(all bool) string {
			if all {
				return "All databases"
			}
			return p.dbName
		},
		Text: func(all, _ bool) string {
			if all {
				return "All"
			}
			return p.dbName
		},
		Enabled: func(bool) bool { return !p.busy },
		Choose:  func(all bool) { p.allDBs = all; p.Load() },
		Prefix:  "Database:",
	})
	p.choices.top.SetConfig(containers.ChoiceConfig[int]{
		Values:  func() []int { return tqTopCounts },
		Current: func() (int, bool) { return tqTopCounts[p.topIdx], true },
		Label:   strconv.Itoa,
		Enabled: func(int) bool { return !p.busy },
		Choose:  func(n int) { p.topIdx = slices.Index(tqTopCounts, n); p.Load() },
		Prefix:  "Top:",
	})
	p.choices.statements.SetConfig(containers.ChoiceConfig[bool]{
		Values:  func() []bool { return []bool{false, true} },
		Current: func() (bool, bool) { return p.topLevel, true },
		Label: func(top bool) string {
			if top {
				return "Top level (sent by a client)"
			}
			return "All (nested in functions too)"
		},
		Text: func(top, _ bool) string {
			if top {
				return "Top level"
			}
			return "All"
		},
		Enabled: func(bool) bool { return !p.busy },
		Choose:  func(top bool) { p.topLevel = top; p.Load() },
		Prefix:  "Statements:",
	})
}
