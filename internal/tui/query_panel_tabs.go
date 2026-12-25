package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/gokit/textenc"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/theme"
)

// query_panel_tabs.go is the results area's tabs: one grid per result set,
// the Execution Plan when there is one, then Messages (gossms's
// query_panel_tabs.go adapted).

// messagesHighlighter colours a Messages line red when it belongs to an
// error (gossms's rule), and a notice's by its severity: a WARNING's every
// line in the warning colour; a NOTICE, INFO, LOG or DEBUG keeps its text
// plain, as SSMS's PRINT output is, with its severity label ("NOTICE:") in
// the info colour.
func (p *QueryPanel) messagesHighlighter(doc *editor.Document, idx int) []editor.ColorRun {
	pal := theme.Active()
	on := func(c tcell.Color) tcell.Style { return tcell.StyleDefault.Background(pal.EditorBg).Foreground(c) }
	line := doc.Line(idx)
	if idx < len(p.messageErrorLines) && p.messageErrorLines[idx] {
		return []editor.ColorRun{{Start: 0, Len: len(line), Style: on(pal.Error)}}
	}
	if idx >= len(p.messageNotices) || p.messageNotices[idx] == nil {
		return nil
	}
	n := p.messageNotices[idx]
	if (query.Message{Notice: n}).Severity() == "WARNING" {
		return []editor.ColorRun{{Start: 0, Len: len(line), Style: on(pal.Warning)}}
	}
	// The label is the (localized) severity the notice's first line opens
	// with; its DETAIL and HINT lines do not.
	if label := []rune(n.Severity + ":"); n.Severity != "" && slices.Equal(line[:min(len(label), len(line))], label) {
		return []editor.ColorRun{{Start: 0, Len: len(label), Style: on(pal.Info)}}
	}
	return nil
}

// tabCount is how many result tabs there are (resultTabs' count, without
// formatting labels).
func (p *QueryPanel) tabCount() int {
	if p.planView != nil && p.result == nil {
		return 2 // Execution Plan, Messages
	}
	if p.result == nil {
		return 0
	}
	n := len(p.result.Sets) + 1
	if p.planView != nil {
		n++ // Execution Plan, before Messages
	}
	return n
}

// messagesTabIndex is the Messages tab's index (always the last), or -1
// with no tabs.
func (p *QueryPanel) messagesTabIndex() int { return p.tabCount() - 1 }

// onMessagesTab reports whether the active tab is Messages.
func (p *QueryPanel) onMessagesTab() bool {
	return p.tabs.ActiveContent() == p.messages
}

// planTabActive reports whether the active tab is the Execution Plan: the
// first after an estimated plan (no result), after the Results tabs when
// Execute captured actual plans (bindResultTabs).
func (p *QueryPanel) planTabActive() bool {
	return p.planView != nil && p.tabs.ActiveContent() == p.planView
}

// textTabActive reports whether the active page is a result set shown as
// text (Results To Text) rather than the grid.
func (p *QueryPanel) textTabActive() bool {
	return p.result != nil && p.tabs.ActiveContent() == p.resultsText
}

// gridTabActive reports whether the grid is what the results area shows:
// neither Messages, the plan nor Results To Text. Only then does its popup
// get input.
func (p *QueryPanel) gridTabActive() bool {
	return p.tabs.ActiveContent() == p.results
}

// resultTabs is the tab labels: "Results" alone for one set, "Results N"
// for several, the Execution Plan when there is one, then Messages. An
// estimated plan, which ran nothing, has the plan and Messages alone.
func (p *QueryPanel) resultTabs() []string {
	if p.planView != nil && p.result == nil {
		return []string{"Execution Plan", "Messages"}
	}
	if p.result == nil {
		return nil
	}
	tabs := make([]string, 0, len(p.result.Sets)+2)
	if len(p.result.Sets) == 1 {
		tabs = append(tabs, "Results")
	} else {
		for i := range p.result.Sets {
			tabs = append(tabs, fmt.Sprintf("Results %d", i+1))
		}
	}
	if p.planView != nil {
		tabs = append(tabs, "Execution Plan")
	}
	return append(tabs, "Messages")
}

// bindResultTabs replaces the group's pages when the result, the plan or
// the results mode changes, and selects page selected (gossms a7538d2).
// Result pages borrow one shared control, the grid or (Results To Text with
// a result) resultsText; Messages and the plan view are pages of their own.
// The grid draws its own status row, so its pages hide the group's footer.
func (p *QueryPanel) bindResultTabs(selected int) {
	labels := p.resultTabs()
	pages := make([]controls.TabPage, len(labels))
	planIndex := len(labels) - 2 // the plan, when there is one, is just before Messages
	for i, label := range labels {
		pages[i] = controls.TabPage{Label: label}
		switch {
		case i == p.messagesTabIndex():
			pages[i].Content = p.messages
		case p.planView != nil && i == planIndex:
			pages[i].Content = p.planView
		default:
			pages[i].HideFooter = p.resultsMode != ResultsModeText
		}
	}
	var shared controls.TabContent = p.results
	if p.resultsMode == ResultsModeText && p.result != nil {
		shared = p.resultsText
	}
	if len(pages) == 0 {
		// Before a result the grid still shows execution and connection notices.
		pages = []controls.TabPage{{HideFooter: true}}
	}
	p.tabs.Layout.Hidden = len(labels) == 0
	p.tabs.Navigation.Paging = len(labels) > 0
	p.tabs.SetSharedContent(shared)
	p.tabs.SetPages(pages)
	p.layoutChildren()
	if p.tabs.ActiveIndex() == selected {
		p.renderActiveTab()
	} else {
		p.tabs.SetActiveIndex(selected)
	}
	p.syncFocusVisuals() // the group focuses only the active child
}

// renderActiveTab loads the active tab's content into the grid or the
// Messages editor.
func (p *QueryPanel) renderActiveTab() {
	if p.result == nil {
		if p.planView != nil && p.onMessagesTab() {
			p.setMessages(p.planMessages) // an estimated plan's notes
		}
		return
	}
	// +2: the Options "max cell length" is characters; the grid's clamp
	// counts a column of padding on each side.
	p.results.SetMaxCellWidth(p.app.cfg.MaxCellLength + 2)
	if p.onMessagesTab() {
		p.setMessages(p.result.Messages)
		return
	}
	if p.planTabActive() {
		return // the plan view draws itself
	}
	set, ok := p.activeResultSet()
	if !ok {
		return
	}
	if p.resultsMode == ResultsModeText {
		p.showResultsText(set)
		return
	}
	p.showResultSet(set)
}

// resultColumnAligns right-aligns set's number columns, as psql and SSMS's
// grid do (query.ColumnKind.RightAligned).
func resultColumnAligns(set query.ResultSet) []controls.ColumnAlign {
	aligns := make([]controls.ColumnAlign, len(set.ColumnOIDs))
	for i, k := range set.Kinds() {
		if k.RightAligned() {
			aligns[i] = controls.AlignRight
		}
	}
	return aligns
}

// setMessages installs msgs into the Messages editor, one rendered line per
// line of each message's text, keeping messageErrorLines, messageLines,
// messageCols and messageNotices in step. SetText ends a line at a CRLF and a
// lone CR too, so those are folded to "\n" before the split.
func (p *QueryPanel) setMessages(msgs []query.Message) {
	var textLines []string
	var errLines []bool
	var lineNos, cols []int
	var notices []*pgconn.Notice
	for _, m := range msgs {
		for l := range strings.SplitSeq(textenc.NormalizeEOL(m.Text), "\n") {
			textLines = append(textLines, l)
			errLines = append(errLines, m.IsError)
			lineNos = append(lineNos, m.Line)
			cols = append(cols, m.Col)
			notices = append(notices, m.Notice)
		}
	}
	p.messageErrorLines = errLines
	p.messageLines = lineNos
	p.messageCols = cols
	p.messageNotices = notices
	p.messages.SetText(strings.Join(textLines, "\n"))
}

// goToMessageLine moves the editor's caret to the character the error on
// Messages line idx points at (the server's error position), and focuses
// the editor: Enter or a double-click there. Reports whether idx had a
// line to go to.
//
// The place is where the error was when the script ran: an edit since then
// can leave it pointing elsewhere, as in SSMS (gossms's rule).
func (p *QueryPanel) goToMessageLine(idx int) bool {
	if idx < 0 || idx >= len(p.messageLines) || p.messageLines[idx] <= 0 {
		return false
	}
	line, col := p.messageLines[idx], p.messageCols[idx]
	// GoToLine's column is 0; an empty range places the caret on the
	// column instead, scrolled into view and clamped to the buffer.
	p.editor.SelectRange(line-1, col, line-1, col)
	p.editor.ClearSelection()
	p.setResultsFocused(false)
	p.wentToLine = true
	p.app.setStatus(fmt.Sprintf("Line %d", line))
	return true
}
