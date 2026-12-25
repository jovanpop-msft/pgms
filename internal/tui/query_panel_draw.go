package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
)

// Draw renders the connection bar, editor, splitter, results tab bar and
// the active tab.
func (p *QueryPanel) Draw(s tcell.Screen) {
	p.DrawContent(s)
	p.DrawOverlay(s)
}

// DrawContent is Draw without the overlays (layout.LayeredPanel).
func (p *QueryPanel) DrawContent(s tcell.Screen) {
	p.updateConnectionHeader()
	p.scanTableNames()
	p.frame.DrawContent(s, "")
}

// drawBody draws the editor, splitter, results tab bar and the active tab, clipped to the frame's body.
func (p *QueryPanel) drawBody(s tcell.Screen) {
	p.editor.Draw(s)
	if !p.resultsShown {
		return
	}
	p.splitter.Focus(p.resultsHasFocus())
	p.splitter.Draw(s)
	p.updateResultsStatus()
	// Per draw: the palette can change at run time.
	p.results.SetTrailingSeparator(theme.Active().ShowGridTrailingSeparator)
	p.messages.SetGutterVisible(!theme.Active().HideOutputLineNumbers)
	p.tabs.DrawContent(s)
}

// updateResultsStatus pushes the status line into the grid, which draws
// its own, and into the group's footer, which shows it under the other
// pages; recomputed every Draw so it tracks the cursor and the live timer.
func (p *QueryPanel) updateResultsStatus() {
	text := p.resultsStatusText()
	p.results.SetStatus(text)
	p.tabs.FooterText = text
	p.tabs.FooterStyle = p.resultsStatusStyle()
}

func (p *QueryPanel) DrawOverlay(s tcell.Screen) { p.frame.DrawOverlay(s) }

// drawBodyOverlay draws the active results tab's popups, then the editor's.
func (p *QueryPanel) drawBodyOverlay(s tcell.Screen) {
	if p.resultsShown {
		p.tabs.DrawOverlay(s)
	}
	// Last, over the grid's own overlay (tuikit ARCHITECTURE.md § Overlays).
	p.editor.DrawOverlay(s)
}

// updateConnectionHeader refreshes the connection bar from the panel's state;
// DrawContent calls it, so the bar never shows a value the panel no longer
// holds.
func (p *QueryPanel) updateConnectionHeader() {
	p.refreshSessionLabels()
	h := p.connectionHeader
	h.Left, h.ActionLabel = p.connInfoParts()
	h.ActionDisabled = p.databaseReason() != ""
	// The connection bar marks where keys go: lit only while the editor, not
	// the results, holds the panel's focus.
	h.Active = p.editorHasFocus()
}

// connInfoParts is the connection bar's text, "server | user (pid) |", and the
// database that follows it as the picker's action (gossms b95c04e). Without a
// usable session there is no action: the text says what the panel is
// connecting to, or was connected to.
func (p *QueryPanel) connInfoParts() (text, action string) {
	if p.connectingTo != "" {
		if p.connectingDB != "" {
			return fmt.Sprintf("Connecting to %s | %s...", p.connectingTo, p.connectingDB), ""
		}
		return fmt.Sprintf("Connecting to %s...", p.connectingTo), ""
	}
	if p.conn == nil {
		return "(not connected)", ""
	}
	user := cmp.Or(p.conn.User(), "(default user)")
	if p.pid != 0 {
		user += fmt.Sprintf(" (%d)", p.pid)
	}
	text = fmt.Sprintf("%s | %s |", p.headerServerName(headerNameMax), user)
	if !p.connected() {
		return text + " " + p.database + " (disconnected)", ""
	}
	return text, core.Truncate(p.database, sessionLabelMax) + " ▾"
}

// headerNameMax caps the profile or server name in the connection bar, so a
// long one cannot push the database and the session cells off it.
const headerNameMax = 20

// headerServerName is the server's name for the connection bar and the tab
// drop-down, at most limit columns.
func (p *QueryPanel) headerServerName(limit int) string {
	return shortServerName(p.profile, p.conn, limit)
}

// shortServerName is sc's name in at most limit columns: the profile, else the
// host[:port] the connection is on (an Azure or Fabric host cut to its first
// label), else the service it was opened through.
func shortServerName(profile string, sc *db.ServerConn, limit int) string {
	switch {
	case profile != "":
		return headerName(profile, "", limit)
	case sc.Opts.Host == "":
		return headerName(connectTarget(sc.Opts), "", limit)
	}
	_, port := sc.Endpoint()
	return headerName(sc.ShortAddress(), config.HostPort("", port), limit)
}

// headerName is name, or when it is wider than limit its first columns, "..."
// and tail, the end of name that must stay: a port tells two clusters on one
// host apart.
func headerName(name, tail string, limit int) string {
	if core.DisplayWidth(name) <= limit {
		return name
	}
	keep := limit - len("...") - core.DisplayWidth(tail)
	return strings.TrimSuffix(core.Truncate(strings.TrimSuffix(name, tail), keep+1), "\u2026") + "..." + tail
}

// listNameMax caps the profile or server name in the tab drop-down's label. It
// fits any IPv4 address with its port, so two hosts of one network stay apart.
// The tab title is never cut here: files that differ only near the end of a
// long name must stay apart, so the list widens for it, and where it cannot,
// the session and server are what get cut off.
const listNameMax = len("255.255.255.255:65535")

// ListTitle is the panel's label in the tab bar's drop-down (layout.ListTitled):
// its short tab title alone says nothing there, so it adds what the connection
// bar shows first, the backend PID and the profile or server, shortened.
func (p *QueryPanel) ListTitle() string {
	if p.conn == nil {
		return ""
	}
	title := p.Title()
	if p.pid != 0 {
		title += fmt.Sprintf(" (%d)", p.pid)
	}
	return title + " " + p.headerServerName(listNameMax)
}

// ListPreview is the start of the panel's query, shown while the mouse
// hovers its row in the tab bar's drop-down (layout.ListPreviewer). The list
// shows ten lines of fifty columns, so only that much is read: a minified
// one-line script must not be copied whole on every frame of a hover.
func (p *QueryPanel) ListPreview() string {
	const lines, runes = 10, 200
	doc := p.editor.Document()
	out := make([]string, 0, lines)
	for i := range min(lines, doc.Len()) {
		l := doc.Line(i)
		out = append(out, string(l[:min(len(l), runes)]))
	}
	return strings.Join(out, "\n")
}

// txState is the session's transaction state for the connection bar: in full,
// with a failed one's way on, and short for a narrow panel. Both are "" while
// there is no session to have one.
func (p *QueryPanel) txState() (full, short string) {
	if p.connectingTo != "" || !p.connected() {
		return "", ""
	}
	return txStateText(p.tx), p.tx.String()
}

// txStateText is the connection bar's transaction state.
func txStateText(tx query.TxStatus) string {
	if tx == query.TxFailed {
		return "in failed transaction — ROLLBACK to continue"
	}
	return tx.String()
}

// notConnectedMessage is runQuery's notice when connected() is false:
// connecting, dropped (Reconnect has something to redial) or never
// connected.
func (p *QueryPanel) notConnectedMessage() string {
	switch {
	case p.connectingTo != "":
		return fmt.Sprintf("Still connecting to %s — try again once it connects", p.connectingTo)
	case p.conn != nil:
		if p.conn.IsEntra() {
			return entraRecoveryMessage
		}
		return "Not connected — use Query > Reconnect"
	}
	return notConnectedMessage
}

// resultsStatusStyle is the status line's style: the usual one, or an alert
// while the line carries truncatedNotice, which must not read as a routine
// count.
func (p *QueryPanel) resultsStatusStyle() tcell.Style {
	if p.truncatedNotice() == "" {
		return theme.StyleGridStatus()
	}
	return theme.StyleAlert()
}

// truncatedNotice is the status line's shout that Max fetch rows cut a
// result short: for the active set on a grid or text tab, for any set on
// Messages. "" when nothing was cut, or the line shows something else (a
// notice, a run in flight).
func (p *QueryPanel) truncatedNotice() string {
	if p.resultsNotice != "" || p.executing || p.result == nil {
		return ""
	}
	// The cap is the cut set's own length, not cfg's: Options may have
	// changed it since the run.
	cut := -1
	if set, ok := p.activeResultSet(); ok {
		if set.Truncated {
			cut = len(set.Rows)
		}
	} else if i := slices.IndexFunc(p.result.Sets, func(rs query.ResultSet) bool { return rs.Truncated }); i >= 0 {
		cut = len(p.result.Sets[i].Rows)
	} else if p.result.SinkSetsTruncated > 0 { // Results To File
		cut = p.result.MaxRows
	}
	if cut < 0 {
		return ""
	}
	return fmt.Sprintf("MORE ROWS NOT FETCHED - MAX FETCH ROWS IS %d", cut)
}

// resultsStatusText is the results area's status line for the active tab,
// led by truncatedNotice when a result was cut short.
func (p *QueryPanel) resultsStatusText() string {
	text := p.statusDetailText()
	if n := p.truncatedNotice(); n != "" {
		return n + " | " + text
	}
	return text
}

// statusDetailText is the status line without truncatedNotice: the one-shot
// notice, the live "Executing..." counter, or the last run's figures.
func (p *QueryPanel) statusDetailText() string {
	if p.resultsNotice != "" {
		return p.resultsNotice
	}
	if p.executing {
		text := core.FormatClock(time.Since(p.execStart)) + " | Executing..."
		if p.ending != "" {
			return core.FormatClock(time.Since(p.execStart)) + " | " + p.ending + "..."
		}
		if p.progress != nil {
			text += fmt.Sprintf(" | %d rows", p.progress.Rows())
		}
		return text
	}
	if p.result == nil {
		// An estimated plan ran nothing: no elapsed time or rows to report.
		switch {
		case p.planView != nil && p.onMessagesTab():
			return fmt.Sprintf("Estimated execution plan | %d message(s)", len(p.planMessages))
		case p.planView != nil:
			return "Estimated execution plan"
		}
		return ""
	}
	elapsed := core.FormatClock(p.result.Elapsed)
	switch {
	case p.onMessagesTab():
		return fmt.Sprintf("%s | %d message(s)", elapsed, len(p.result.Messages))
	case p.planTabActive():
		return elapsed + " | Actual execution plan (rolled back)"
	}
	if p.runMode == ResultsModeFile && len(p.result.Sets) == 0 {
		return fmt.Sprintf("%s | %d row(s) written", elapsed, p.result.RowsWritten)
	}
	set, ok := p.activeResultSet()
	if !ok {
		return elapsed
	}
	if p.textTabActive() {
		if p.textFormatting() {
			return fmt.Sprintf("%s | Formatting %d rows...", elapsed, len(set.Rows))
		}
		return fmt.Sprintf("%s | %d rows", elapsed, len(set.Rows))
	}
	row, col := 0, 0
	if len(set.Rows) > 0 {
		r, c := p.results.SelectedCell()
		row, col = r+1, c+1
	}
	if p.sorting() {
		return fmt.Sprintf("%s | Row: %d, Col: %d | %d rows | Sorting...", elapsed, row, col, len(set.Rows))
	}
	return fmt.Sprintf("%s | Row: %d, Col: %d | %d rows", elapsed, row, col, len(set.Rows))
}
