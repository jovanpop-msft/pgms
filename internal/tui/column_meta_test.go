package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/controls"
)

func metaText(msgs []query.Message) string {
	lines := make([]string, len(msgs))
	for i, m := range msgs {
		lines[i] = m.Text
	}
	return strings.Join(lines, "\n")
}

// The whole block for a two-result script: the blank line between sets, names
// quoted only where SQL needs it, and a type that could not be read left out.
func TestColumnMetaMessages(t *testing.T) {
	msgs := columnMetaMessages([]query.ResultSet{
		{Columns: []string{"id", "Full name"}, ColumnTypes: []string{"int4", "text"}},
		{Columns: []string{`od"d`, "?column?", "gone"}, ColumnTypes: []string{"app.mood", "_text", ""}},
		{Columns: []string{"a"}},
	})
	want := strings.Join([]string{
		"Result 1",
		"id int4",
		`"Full name" text`,
		"",
		"Result 2",
		`"od""d" app.mood`,
		`"?column?" _text`,
		"gone",
		"",
		"Result 3",
		"a",
	}, "\n")
	if got := metaText(msgs); got != want {
		t.Errorf("columnMetaMessages =\n%s\n\nwant\n%s", got, want)
	}
	// An error-styled line would make a successful query look failed.
	if slices.ContainsFunc(msgs, func(m query.Message) bool { return m.IsError }) {
		t.Error("a metadata line is marked IsError")
	}
}

// A script that returned no grid gets no block rather than an empty heading.
func TestColumnMetaMessagesNoSets(t *testing.T) {
	if got := columnMetaMessages(nil); got != nil {
		t.Errorf("columnMetaMessages(nil) = %v, want nil", got)
	}
}

// The toggle is off at startup; on, a finished run's Messages end with the
// block, once however often the tab is opened, with the grid still selected.
func TestOutputColumnMetadataInMessages(t *testing.T) {
	a := newFrameApp(120, 40)
	qp := a.openQueryWithText(nil, "", "SELECT 1")
	run := func() string {
		t.Helper()
		qp.setResult(&query.Result{
			Sets:     []query.ResultSet{{Columns: []string{"a"}, ColumnTypes: []string{"int4"}, Rows: [][]string{{"1"}}}},
			Messages: []query.Message{{Text: "SELECT 1", Tag: "SELECT 1"}},
		}, false)
		if qp.onMessagesTab() {
			t.Error("Messages selected instead of the grid")
		}
		for range 2 {
			qp.tabs.SetActiveIndex(0)
			qp.tabs.SetActiveIndex(qp.messagesTabIndex())
		}
		return qp.messages.Text()
	}
	if got := run(); got != "SELECT 1" {
		t.Errorf("off: messages %q", got)
	}
	a.toggleOutputColumnMeta()
	if got, want := run(), "SELECT 1\n\nResult 1\na int4"; got != want {
		t.Errorf("on: messages %q, want %q", got, want)
	}
	qp.setResult(&query.Result{Messages: []query.Message{{Text: "SET", Tag: "SET"}}}, false)
	if got := qp.messages.Text(); got != "SET" {
		t.Errorf("no result set: messages %q", got)
	}
}

// Output Column Metadata follows Actual Execution Plan in the Query menu, and
// both it and the toolbar's Meta read the state when drawn, usable with no
// query window open.
func TestOutputColumnMetadataToggle(t *testing.T) {
	a := newFrameApp(120, 40)
	items, buttons := a.queryMenu().Items, a.queryToolbar()
	i := slices.IndexFunc(items, func(it controls.MenuItem) bool { return it.Label == "Output Column Metadata" })
	b := slices.IndexFunc(buttons, func(b controls.ToolbarButton) bool { return b.Icon == "Meta" })
	if i < 1 || b < 0 || items[i-1].Label != "Actual Execution Plan" {
		t.Fatalf("menu item at %d, button at %d", i, b)
	}
	if items[i].Checked() || buttons[b].On() {
		t.Error("on at startup")
	}
	if buttons[b].Enabled != nil && !buttons[b].Enabled() {
		t.Error("disabled with no query window")
	}
	items[i].Action()
	if !items[i].Checked() || !buttons[b].On() || a.statusText != "Show Output Column Metadata: on" {
		t.Errorf("menu toggle: checked %v, on %v, status %q", items[i].Checked(), buttons[b].On(), a.statusText)
	}
	buttons[b].Action()
	if items[i].Checked() || buttons[b].On() {
		t.Error("the toolbar did not turn it off")
	}
}
