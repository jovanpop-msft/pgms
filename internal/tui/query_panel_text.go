package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/core"
)

// query_panel_text.go is Results To Text: a result set laid out as psql's
// aligned format (gossms's text tab, in psql's look rather than SSMS's, as
// Messages are psql's words; docs/decisions.md § Results).

// textKey is what one Results To Text rendering depends on: the set (a result
// and a tab in it), the column cap, and the tab width a cell's own tabs
// expand to.
type textKey struct {
	result         *query.Result
	tab, max, tabW int
}

// textKeyNow is the key of the rendering the active tab wants now.
func (p *QueryPanel) textKeyNow() textKey {
	maxW := p.app.cfg.MaxTextColumnLength
	if maxW <= 0 { // a Config not from config.Load
		maxW = config.DefaultMaxTextColumnLength
	}
	return textKey{result: p.result, tab: p.tabs.ActiveIndex(), max: maxW, tabW: p.resultsText.IndentWidth()}
}

// textSyncCells is the largest set, in cells, that Results To Text formats
// on the UI goroutine; larger ones format in the background behind a
// placeholder (gossms measured a million rows of eight columns at seconds of
// frozen input).
const textSyncCells = 100_000

// showResultsText puts set into the resultsText editor: from the memo when it
// was the last one rendered, formatted in place when small, otherwise
// formatted off the UI goroutine and installed when it lands if the tab still
// wants it. A run for the same rendering already in flight is left to finish.
func (p *QueryPanel) showResultsText(set query.ResultSet) {
	key := p.textKeyNow()
	if m := &p.textMemo; m.lines != nil && m.key == key {
		p.resultsText.SetLineBuffer(m.lines)
		return
	}
	if len(set.Rows)*max(len(set.Columns), 1) <= textSyncCells {
		lines, _ := formatResultsAsText(context.Background(), set, key.max, key.tabW)
		p.textMemo.key, p.textMemo.lines = key, lines
		p.resultsText.SetLineBuffer(lines)
		return
	}
	p.resultsText.SetText(fmt.Sprintf("Formatting %d rows as text...", len(set.Rows)))
	if p.textFormatting() {
		return
	}
	// Rooted at Background: formatting reads no connection, and a
	// disconnect leaves the rows worth showing. A newer rendering, a new run
	// or a close still cancels it.
	ctx, token := p.textRun.Begin(context.Background())
	p.textRunKey = key
	repair := func() { p.textRun.Done(token) }
	p.app.safegoRepair("formatting results as text", repair, func() {
		lines, err := formatResultsAsText(ctx, set, key.max, key.tabW)
		p.app.postAndWake(func() {
			if !p.textRun.Done(token) || err != nil {
				return
			}
			p.textMemo.key, p.textMemo.lines = key, lines
			if p.textTabActive() && p.textKeyNow() == key {
				p.resultsText.SetLineBuffer(lines)
			}
		})
	})
}

// textFormatting reports whether the rendering the active tab wants is being
// formatted off the UI goroutine right now.
func (p *QueryPanel) textFormatting() bool {
	return !p.textRun.Idle() && p.textRunKey == p.textKeyNow()
}

// textCancelEvery is how many rows formatResultsAsText formats between
// checks of its context.
const textCancelEvery = 4096

// formatResultsAsText lays set out as psql's aligned format:
//
//	  n   | name | note
//	------+------+------
//	    1 | ab   | x   +
//	      |      | y
//	 1234 | c    | NULL
//	(2 rows)
//
// Headers centred, numbers right-aligned (query.ColumnKind.RightAligned), a
// cell's line breaks continued on the next line with psql's "+" marker, and
// the row count closing it. A NULL reads NULL, as in the grid (goSSMS's
// convention; psql's default shows nothing). No column is wider than maxW: a
// longer line is cut to it, as goSSMS does, or one megabyte-long cell would
// pad every row to a megabyte.
//
// It builds a LineBuffer so a large set is formatted, split and measured off
// the UI goroutine (showResultsText). A cancelled ctx stops it with ctx's
// error.
func formatResultsAsText(ctx context.Context, set query.ResultSet, maxW, tabW int) (*editor.LineBuffer, error) {
	n := len(set.Columns)
	widths := make([]int, n)
	for i, c := range set.Columns {
		widths[i] = linesWidth(c, maxW)
	}
	for r, row := range set.Rows {
		if r%textCancelEvery == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		for i := range min(n, len(row)) {
			widths[i] = max(widths[i], linesWidth(row[i], maxW))
		}
	}
	right := make([]bool, n)
	for i, k := range set.Kinds() {
		if i < n {
			right[i] = k.RightAligned()
		}
	}
	lines := editor.NewLineBuffer(tabW)
	t := textTable{widths: widths, right: right, out: lines}
	t.writeRow(set.Columns, true)
	var sb strings.Builder
	for i, w := range widths {
		if i > 0 {
			sb.WriteByte('+')
		}
		sb.WriteString(strings.Repeat("-", w+2))
	}
	lines.AppendText(sb.String())
	for r, row := range set.Rows {
		if r%textCancelEvery == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		t.writeRow(row, false)
	}
	if len(set.Rows) == 1 {
		lines.AppendText("(1 row)")
	} else {
		lines.AppendText(fmt.Sprintf("(%d rows)", len(set.Rows)))
	}
	return lines, nil
}

// linesWidth is the widest line of s, at most maxW.
func linesWidth(s string, maxW int) int {
	if !strings.ContainsRune(s, '\n') {
		return core.DisplayWidthAtMost(s, maxW)
	}
	w := 0
	for l := range strings.SplitSeq(s, "\n") {
		w = max(w, core.DisplayWidthAtMost(l, maxW))
	}
	return w
}

// textTable writes the rows of one psql-aligned table.
type textTable struct {
	widths []int
	right  []bool
	out    *editor.LineBuffer
	cells  [][]string // per column, the current row's lines; reused
	sb     strings.Builder
}

// writeRow writes one header or data row, as many lines as its tallest cell.
// psql's rules for border 1: a space before every cell, " | " between cells
// ("+|" where the cell goes on), and the last cell left unpadded unless it
// is the header, right-aligned or going on.
func (t *textTable) writeRow(cells []string, header bool) {
	n := len(t.widths)
	if cap(t.cells) < n {
		t.cells = make([][]string, n)
	}
	t.cells = t.cells[:n]
	height := 1
	for i := range n {
		c := ""
		if i < len(cells) {
			c = cells[i]
		}
		if strings.ContainsRune(c, '\n') {
			t.cells[i] = strings.Split(c, "\n")
		} else {
			t.cells[i] = append(t.cells[i][:0], c)
		}
		height = max(height, len(t.cells[i]))
	}
	for line := range height {
		sb := &t.sb
		sb.Reset()
		for i, w := range t.widths {
			text := ""
			if line < len(t.cells[i]) {
				text = t.cells[i][line]
			}
			more := line+1 < len(t.cells[i])
			last := i == n-1
			sb.WriteByte(' ')
			switch {
			case header:
				sb.WriteString(centerText(text, w))
			case t.right[i]:
				sb.WriteString(core.PadLeft(text, w))
			case last && !more && core.DisplayWidthAtMost(text, w+1) <= w:
				sb.WriteString(text)
			default:
				sb.WriteString(core.PadRight(text, w))
			}
			marker := " "
			if more {
				marker = "+"
			}
			switch {
			case !last:
				sb.WriteString(marker)
				sb.WriteString("|")
			case more || header:
				sb.WriteString(marker)
			}
		}
		t.out.AppendText(sb.String())
	}
}

// centerText centres s in w columns, the odd column of slack on the right,
// as psql centres a header; cut to w when wider.
func centerText(s string, w int) string {
	sw := core.DisplayWidthAtMost(s, w)
	if sw >= w {
		return core.PadRight(s, w)
	}
	left := (w - sw) / 2
	return strings.Repeat(" ", left) + core.PadRight(s, w-left)
}
