package tui

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
)

// newQueryApp is a frame App with one query panel open and focused.
func newQueryApp(t *testing.T) (*App, *QueryPanel) {
	t.Helper()
	a := newFrameApp(120, 40)
	qp := a.openQueryWithText(nil, "", "")
	a.layoutAll()
	return a, qp
}

// fakeSession makes qp look connected to host's database "app": an open
// ServerConn (a bare one reads open) and a session nothing runs on.
func fakeSession(qp *QueryPanel, tx query.TxStatus) {
	qp.conn = &db.ServerConn{Opts: config.Connection{Host: "srv", User: "alice"}}
	qp.session = &query.Session{}
	qp.database, qp.pid, qp.tx = "app", 4242, tx
}

func TestEntraMissingChildOwnerAndReconnectFailClosed(t *testing.T) {
	a, qp := newQueryApp(t)
	sc := &db.ServerConn{Opts: config.Connection{
		AuthMethod: config.AuthEntraMFA, Host: "fixture.postgres.database.azure.com",
	}}
	a.connectForQueryPanel(qp, sc, "postgres", nil)
	if qp.conn == nil || !qp.conn.IsEntra() || qp.conn == sc || qp.connectingTo != "" || a.statusText != entraRecoveryMessage {
		t.Fatal("missing owner started a child dial or lost the tab's authentication marker")
	}
	qp.Reconnect()
	if queryReconnectable(qp) || a.statusText != entraUnsupportedMessage {
		t.Fatal("Entra query reconnect was available")
	}
	for _, guidance := range []string{qp.notConnectedMessage(), qp.lostSessionGuidance(), qp.lostConnectionGuidance(), qp.databaseReason()} {
		if !strings.Contains(guidance, "server root") || strings.Contains(guidance, "Query > Reconnect") {
			t.Fatalf("incorrect Entra recovery guidance: %s", guidance)
		}
	}
}

func TestEntraDisconnectPreservesQueryContentAndDetachesPendingTabs(t *testing.T) {
	a, qp := newQueryApp(t)
	root := &db.ServerConn{Opts: config.Connection{AuthMethod: config.AuthEntraMFA}}
	ordinary := &db.ServerConn{}
	a.connections = []*db.ServerConn{ordinary, root}
	a.entraWorkspace = root
	qp.conn = root
	qp.editor.SetText("SELECT 'retained editor'")
	qp.setResult(testResult(), false)
	result := qp.result
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	qp.executing, qp.cancel = true, cancel
	pending := a.openQueryWithText(nil, "", "SELECT 'pending editor'")
	pending.connectSource = root
	pending.connectingTo, pending.connectingDB = "fixture", "postgres"
	a.disconnect(root)
	if ctx.Err() == nil || qp.executing || qp.session != nil || qp.result != result || qp.editor.Text() != "SELECT 'retained editor'" {
		t.Fatal("disconnect lost editor/results or left execution attached")
	}
	if pending.connectSource != nil || pending.connectingTo != "" || pending.conn == nil || !pending.conn.IsEntra() || pending.conn == root {
		t.Fatal("pending tab lost its disconnected authentication marker")
	}
	if a.entraWorkspace != nil || !slices.Equal(a.connections, []*db.ServerConn{ordinary}) || a.confirmDialog().Visible() {
		t.Fatal("disconnect retained the slot, affected an ordinary root, or requested confirmation")
	}
	a.entraWorkspace = &db.ServerConn{Opts: root.Opts}
	a.connections = append(a.connections, a.entraWorkspace)
	if qp.session != nil || pending.session != nil || qp.conn == a.entraWorkspace || pending.conn == a.entraWorkspace {
		t.Fatal("old tabs reattached to a later root")
	}
	a.connectDialog().ShowForQueryPanel(pending, nil)
	if a.connectDialog().Visible() {
		t.Fatal("old pending Entra tab offered a standalone sign-in")
	}
}

// The connection bar says where the panel runs, with the database as its
// action, and in what transaction state the session is, a failed one with the
// way on.
func TestQueryConnectionHeader(t *testing.T) {
	a, qp := newQueryApp(t)
	check := func(name, left, action, state string) {
		t.Helper()
		a.draw()
		h := qp.connectionHeader
		if h.Left != left || h.ActionLabel != action {
			t.Errorf("%s: %q, action %q; want %q, %q", name, h.Left, h.ActionLabel, left, action)
		}
		row := screenOf(a).Row(qp.frame.Bounds().Y)
		if want := strings.TrimSpace(left + " " + action); !strings.Contains(row, want) || !strings.Contains(row, state) {
			t.Errorf("%s: row %q lacks %q or %q", name, row, want, state)
		}
		if state == "" && strings.Contains(row, "idle") {
			t.Errorf("%s: row %q shows a transaction state", name, row)
		}
	}
	check("unconnected", "(not connected)", "", "")
	qp.connectingTo, qp.connectingDB = "srv", "app"
	check("connecting", "Connecting to srv | app...", "", "")
	qp.connectingTo, qp.connectingDB = "", ""
	for tx, want := range map[query.TxStatus]string{
		query.TxIdle:   "idle",
		query.TxActive: "in transaction",
		query.TxFailed: "in failed transaction",
	} {
		fakeSession(qp, tx)
		check(want, "srv | alice (4242) |", "app ▾", want)
	}
	qp.conn.Close()
	check("closed", "srv | alice (4242) | app (disconnected)", "", "")
}

// A long server or profile name is cut to 20 columns, the port kept, so the
// database picker and the session's controls still fit (gossms 732ca99).
func TestConnectionHeaderShortensALongServerName(t *testing.T) {
	a, qp := newQueryApp(t)
	fakeSession(qp, query.TxIdle)
	for _, tc := range []struct {
		profile string
		opts    config.Connection
		want    string
	}{
		{"", config.Connection{Host: "srv"}, "srv"},
		{"", config.Connection{Host: "srv", Port: 5433}, "srv:5433"},
		{"", config.Connection{Host: "orders.postgres.database.azure.com", Port: 6432}, "orders:6432"},
		{"", config.Connection{Host: "a-very-long-server-name.postgres.database.azure.com"}, "a-very-long-serve..."},
		{"", config.Connection{Host: "database-server.example.com"}, "database-server.e..."},
		{"", config.Connection{Host: "database-server.example.com", Port: 5433}, "database-ser...:5433"},
		{"", config.Connection{Host: "192.168.100.100", Port: 5433}, "192.168.100.100:5433"},
		{"", config.Connection{Service: "pg18"}, "service pg18"},
		{"", config.Connection{Service: "a-long-service-name"}, "service a-long-se..."},
		{"Production", config.Connection{Host: "database-server.example.com"}, "Production"},
		{"Production cluster, Frankfurt", config.Connection{Host: "srv", Port: 5433}, "Production cluste..."},
		{"\u6570\u636e\u5e93\u6570\u636e\u5e93\u6570\u636e\u5e93\u6570\u636e", config.Connection{Host: "srv"},
			"\u6570\u636e\u5e93\u6570\u636e\u5e93\u6570\u636e..."},
	} {
		tc.opts.User = "alice"
		qp.profile, qp.conn.Opts = tc.profile, tc.opts
		if text, _ := qp.connInfoParts(); text != tc.want+" | alice (4242) |" {
			t.Errorf("profile %q, %s: header %q, want the name %q", tc.profile, tc.opts.Host, text, tc.want)
		}
		if w := core.DisplayWidth(tc.want); w > headerNameMax {
			t.Errorf("%q is %d columns", tc.want, w)
		}
	}
	// On the screen: the database is still on the row after the longest name.
	qp.profile, qp.conn.Opts.Host = "", strings.Repeat("long-", 30)+"name"
	a.draw()
	if row := screenOf(a).Row(qp.frame.Bounds().Y); !strings.Contains(row, "app \u25be") || !strings.Contains(row, "idle") {
		t.Errorf("row %q lost the database or the transaction state", row)
	}
}

// F5 with nothing to run says so; on an unconnected panel it opens the
// Connect dialog for that panel.
func TestQueryExecuteRefusals(t *testing.T) {
	a, qp := newQueryApp(t)
	a.handleEvent(key(tcell.KeyF5))
	if qp.resultsNotice != "No query to execute" || !qp.resultsShown {
		t.Fatalf("empty: notice %q shown %v", qp.resultsNotice, qp.resultsShown)
	}
	qp.editor.SetText("SELECT 1")
	a.handleEvent(key(tcell.KeyF5))
	if qp.resultsNotice != notConnectedMessage {
		t.Errorf("unconnected: %q", qp.resultsNotice)
	}
	d := a.connectDialog()
	if a.modals.Top() != Dialog(d) || d.target != qp || d.targetThen == nil {
		t.Fatalf("Connect dialog not opened for the panel: top %T", a.modals.Top())
	}
	d.Hide()
	if d.target != nil {
		t.Error("Hide kept the target")
	}
}

// testResult is a run's result with one set, a tag and an error pointing
// at editor line 3.
func testResult() *query.Result {
	set := query.ResultSet{Columns: []string{"n", "t"}, ColumnOIDs: []uint32{23, 25}, Rows: [][]string{{"1", "a"}, {"2", "NULL"}}}
	set.MarkNull(1, 1)
	return &query.Result{
		Sets: []query.ResultSet{set},
		Messages: []query.Message{
			{Text: "SELECT 2", Tag: "SELECT 2"},
			{Text: "WARNING:  w", Notice: &pgconn.Notice{Severity: "WARNING"}},
			{Text: "NOTICE:  n\nHINT:  h", Notice: &pgconn.Notice{Severity: "NOTICE"}},
			{Text: "ERROR:  42601: syntax error\nLINE 3: SELEC\n          ^", IsError: true, Line: 3, Col: 2,
				Err: &pgconn.PgError{Severity: "ERROR", Code: "42601"}},
		},
		Statements: 2,
	}
}

// A result with an error opens on Messages, its lines coloured by severity
// and tied to the error's editor line and column; Enter there takes the
// caret to that character.
func TestQuerySetResult(t *testing.T) {
	a, qp := newQueryApp(t)
	qp.editor.SetText("SELECT 1;\nSELECT 2;\nSELEC")
	qp.setResult(testResult(), false)
	if got := qp.resultTabs(); !slices.Equal(got, []string{"Results", "Messages"}) {
		t.Fatalf("tabs %v", got)
	}
	if !qp.onMessagesTab() {
		t.Fatal("an error run should open on Messages")
	}
	if !slices.Equal(qp.messageErrorLines, []bool{false, false, false, false, true, true, true}) ||
		!slices.Equal(qp.messageLines, []int{0, 0, 0, 0, 3, 3, 3}) ||
		!slices.Equal(qp.messageCols, []int{0, 0, 0, 0, 2, 2, 2}) {
		t.Fatalf("error lines %v, lines %v, cols %v", qp.messageErrorLines, qp.messageLines, qp.messageCols)
	}
	pal := theme.Active()
	doc := qp.messages.Document()
	for idx, want := range []struct {
		len int
		fg  tcell.Color
	}{{0, 0}, {11, pal.Warning}, {7, pal.Info}, {0, 0}, {27, pal.Error}} {
		runs := qp.messagesHighlighter(doc, idx)
		if want.len == 0 {
			if len(runs) != 0 {
				t.Errorf("line %d coloured: %+v", idx, runs)
			}
			continue
		}
		if len(runs) != 1 || runs[0].Len != want.len || runs[0].Style.GetForeground() != want.fg {
			t.Errorf("line %d runs %+v, want len %d", idx, runs, want.len)
		}
	}
	if !strings.Contains(a.statusText, "with errors") {
		t.Errorf("status %q", a.statusText)
	}
	if qp.goToMessageLine(0) {
		t.Error("a tag line went somewhere")
	}
	qp.setResultsFocused(true)
	if qp.goToMessageLine(1) {
		t.Error("a warning line went somewhere")
	}
	if !qp.goToMessageLine(5) || qp.resultsFocused {
		t.Fatal("the error line did not take focus to the editor")
	}
	if row, col := qp.editor.CursorPos(); row != 2 || col != 2 || qp.editor.HasSelection() {
		t.Errorf("caret at %d,%d, want 2,2 without a selection", row, col)
	}
	// Ctrl+PgUp to the grid: numeric columns right-aligned, NULLs marked.
	qp.tabs.SetActiveIndex(0)
	if set, ok := qp.activeResultSet(); !ok || !set.IsNull(1, 1) {
		t.Fatal("grid tab has no set")
	}
	if got := resultColumnAligns(qp.result.Sets[0]); got[0] == got[1] {
		t.Errorf("aligns %v: int4 and text alike", got)
	}
}

// Closing a panel whose session holds a transaction asks first; Cancel
// keeps it, and a failed transaction is offered only the rollback.
func TestQueryCloseAsksAboutTheTransaction(t *testing.T) {
	a, qp := newQueryApp(t)
	fakeSession(qp, query.TxActive)
	a.closeActivePanel()
	a.modals.Sync()
	cd := a.confirmDialog()
	if a.modals.Top() != Dialog(cd) || !strings.Contains(cd.Message(), "uncommitted transaction") {
		t.Fatalf("no prompt: top %T", a.modals.Top())
	}
	cd.Hide()
	if !a.panelHosted(qp) {
		t.Fatal("the panel closed without an answer")
	}
	qp.tx = query.TxFailed
	a.closeActivePanel()
	if !strings.Contains(cd.Message(), "can only be rolled back") {
		t.Errorf("failed-transaction prompt: %q", cd.Message())
	}
	cd.Hide()
	// Idle: closes outright.
	qp.tx = query.TxIdle
	a.closeActivePanel()
	if a.panelHosted(qp) {
		t.Error("an idle panel did not close")
	}
}

// Quitting asks about each panel holding a transaction, and quits outright
// when none does.
func TestQueryQuitAsksAboutTheTransaction(t *testing.T) {
	a, qp := newQueryApp(t)
	fakeSession(qp, query.TxActive)
	if a.requestQuit() || a.wake.Closed() {
		t.Fatal("quit without asking")
	}
	a.modals.Sync()
	if a.modals.Top() != Dialog(a.confirmDialog()) {
		t.Fatal("no prompt")
	}
	a.confirmDialog().Hide()
	qp.tx = query.TxIdle
	if !a.requestQuit() {
		t.Error("an idle panel held the quit")
	}
}

// The footer follows the run: Execute, ExecuteSelection with a selection,
// Stop while running.
func TestQueryStatusActions(t *testing.T) {
	a, qp := newQueryApp(t)
	a.focusPanels()
	want := []string{"Help", "New", "Execute", "Close", "Reconnect", "ObjectExplorerDetails", "Quit"}
	if got := statusLabels(a); !slices.Equal(got, want) {
		t.Fatalf("idle: %v, want %v", got, want)
	}
	qp.editor.SetText("SELECT 1")
	qp.editor.SelectAll()
	if got := statusLabels(a); got[2] != "ExecuteSelection" {
		t.Errorf("selection: %v", got)
	}
	qp.executing = true
	if got := statusLabels(a); got[2] != "Stop" {
		t.Errorf("running: %v", got)
	}
}

// Ctrl+Tab stops on the results once there are some.
func TestQueryCycleFocus(t *testing.T) {
	a, qp := newQueryApp(t)
	a.focusExplorer()
	a.cycleFocus(false)
	if !a.panels.Focused() || qp.resultsFocused {
		t.Fatal("explorer -> editor")
	}
	a.cycleFocus(false)
	if a.panels.Focused() {
		t.Fatal("no results yet: editor -> explorer")
	}
	qp.setResult(testResult(), false)
	a.cycleFocus(false)
	a.cycleFocus(false)
	if !a.panels.Focused() || !qp.resultsFocused {
		t.Fatal("editor -> results")
	}
	a.cycleFocus(true)
	if qp.resultsFocused {
		t.Error("reverse: results -> editor")
	}
}

// Any text is unsaved until File > Save exists (P9.7): EmergencySave keeps it.
func TestQueryDirty(t *testing.T) {
	_, qp := newQueryApp(t)
	if qp.Dirty() {
		t.Error("an empty panel is dirty")
	}
	qp.editor.SetText("SELECT 1\nSELECT 2")
	if !qp.Dirty() || qp.Text() != "SELECT 1\nSELECT 2" {
		t.Error("text not dirty")
	}
	var _ recoverablePanel = qp
}

// A node dropped on the editor is inserted there; elsewhere in the panel
// the status says where to drop.
func TestQueryDropInsertsTheName(t *testing.T) {
	a, qp := newQueryApp(t)
	n := &explorerNode{data: nodeData{Type: NodeTable, Schema: "app", Name: "Orders"}}
	r := qp.editor.Bounds()
	a.dropExplorerNode(n, r.X+2, r.Y)
	if got := qp.editor.Text(); got != `app."Orders"` {
		t.Errorf("editor %q", got)
	}
	a.dropExplorerNode(n, r.X+2, qp.frame.Bounds().Y) // the connection bar
	if !strings.HasPrefix(a.statusText, "Drop into the query editor") {
		t.Errorf("status %q", a.statusText)
	}
}

// Cancel says what it did.
func TestQueryCancelWording(t *testing.T) {
	a, qp := newQueryApp(t)
	qp.CancelExecution()
	if a.statusText != "No query is currently executing" {
		t.Errorf("%q", a.statusText)
	}
	cancelled := false
	qp.executing, qp.cancel = true, func() { cancelled = true }
	if !qp.cancellable() {
		t.Fatal("not cancellable")
	}
	qp.CancelExecution()
	if !cancelled {
		t.Error("cancel not called")
	}
	qp.ending = "Committing"
	if qp.cancellable() {
		t.Error("a COMMIT is cancellable")
	}
	qp.CancelExecution()
	if !strings.Contains(a.statusText, "cannot be stopped") {
		t.Errorf("%q", a.statusText)
	}
}

// TestQueryPanelBlockClickSelectsStatement: a gutter double-click or a
// triple-click in the query editor selects the statement there, as Ctrl+Enter
// does; a single gutter click selects the line, and single and double clicks on
// the text keep caret and word (gossms 323c6a6, 93a5403).
func TestQueryPanelBlockClickSelectsStatement(t *testing.T) {
	qp := NewQueryPanel(newTestApp(), "Query 1")
	qp.SetBounds(0, 0, 80, 24)
	qp.editor.SetText("SELECT 1;\nSELECT name\nFROM app.objects;")
	r := qp.editor.Bounds()
	click := func(x, y int) {
		qp.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
		qp.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
	}
	const want = "SELECT name\nFROM app.objects;"

	click(r.X, r.Y+1) // gutter
	if got := qp.editor.SelectedText(); got != "SELECT name\n" {
		t.Fatalf("gutter click selected %q, want the line", got)
	}
	click(r.X, r.Y+1)
	if got := qp.editor.SelectedText(); got != want {
		t.Fatalf("gutter double-click selected %q, want %q", got, want)
	}
	x := r.X + 10 // inside "app" on row 2
	click(x, r.Y+2)
	if qp.editor.HasSelection() {
		t.Fatalf("single click selected %q", qp.editor.SelectedText())
	}
	click(x, r.Y+2)
	if got := qp.editor.SelectedText(); got != "app" {
		t.Fatalf("double-click selected %q, want the word", got)
	}
	click(x, r.Y+2)
	if got := qp.editor.SelectedText(); got != want {
		t.Fatalf("triple-click selected %q, want %q", got, want)
	}

	// No statement on the row: the triple-click stays a plain press, whose drag
	// selects as usual.
	qp.editor.SetText("SELECT 1;\n\n\n\nSELECT 2")
	click(x, r.Y+2)
	click(x, r.Y+2)
	qp.HandleMouse(tcell.NewEventMouse(x, r.Y+2, tcell.Button1, tcell.ModNone))
	if qp.editor.HasSelection() {
		t.Fatalf("a triple-click on a blank row selected %q", qp.editor.SelectedText())
	}
	qp.HandleMouse(tcell.NewEventMouse(x, r.Y+4, tcell.Button1, tcell.ModNone))
	qp.HandleMouse(tcell.NewEventMouse(x, r.Y+4, tcell.ButtonNone, tcell.ModNone))
	if !qp.editor.HasSelection() {
		t.Fatal("a triple-click with no statement under it swallowed the press's drag")
	}
}

// F5, Ctrl+Enter and Ctrl+R are the panel's even with suggestions showing: the
// editor has no use for them, and Ctrl+Enter there would type a line break
// (gossms 6fefba3).
func TestQueryPanelRunKeysPassTheCompletionPopup(t *testing.T) {
	for name, tc := range map[string]struct {
		ev   *tcell.EventKey
		says bool // the key reports in the status line
	}{
		"F5":               {tcell.NewEventKey(tcell.KeyF5, "", tcell.ModNone), true},
		"Ctrl+R":           {tcell.NewEventKey(tcell.KeyCtrlR, "", tcell.ModCtrl), true},
		"Ctrl+Enter":       {tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModCtrl), false},
		"Ctrl+Enter (VTE)": {tcell.NewEventKey(tcell.KeyCtrlJ, "", tcell.ModCtrl), false},
	} {
		t.Run(name, func(t *testing.T) {
			// What the key says with no popup, so the popup is seen to change
			// nothing but itself.
			status := func(popup bool) string {
				a, qp := newQueryApp(t)
				qp.editor.SetCompletionProvider(func(editor.CompletionRequest) ([]editor.CompletionItem, int) {
					return []editor.CompletionItem{{Text: "select", Label: "select"}}, 0
				})
				qp.HandleKey(tcell.NewEventKey(tcell.KeyRune, "s", tcell.ModNone))
				if !qp.editor.OverlayActive() {
					t.Fatal("completion popup did not open")
				}
				if !popup {
					qp.editor.CloseCompletion()
				}
				a.statusText = ""
				if !qp.HandleKey(tc.ev) {
					t.Error("not handled")
				}
				if qp.editor.OverlayActive() {
					t.Error("the popup is still open")
				}
				if got := qp.editor.Text(); got != "s" {
					t.Errorf("the text changed to %q", got)
				}
				if core.IsCtrlEnter(tc.ev) && qp.editor.SelectedText() != "s" {
					t.Errorf("selected %q, want the statement", qp.editor.SelectedText())
				}
				return a.statusText
			}
			with, without := status(true), status(false)
			if with != without || (tc.says && with == "") {
				t.Errorf("status %q with the popup, %q without: the key did not act", with, without)
			}
		})
	}
}

// Running a column selection reads it without copying it: a column copied before
// the run must still paste as a column, not as plain lines.
func TestRunningAColumnSelectionKeepsAColumnCopy(t *testing.T) {
	for name, run := range map[string]func(*QueryPanel){
		"execute":           (*QueryPanel).Execute,
		"execute selection": (*QueryPanel).ExecuteSelection,
		"estimated plan":    (*QueryPanel).ShowEstimatedPlan,
	} {
		t.Run(name, func(t *testing.T) {
			_, qp := newQueryApp(t)
			qp.connectingTo = "pg" // the run is refused without the Connect dialog
			qp.editor.SetText("ab\ncd")
			block := tcell.ModAlt | tcell.ModShift
			selectColumn := func() {
				qp.editor.HandleKey(tcell.NewEventKey(tcell.KeyDown, "", block))
				qp.editor.HandleKey(tcell.NewEventKey(tcell.KeyRight, "", block))
			}
			selectColumn()
			clip := qp.editor.SelectedText()
			if clip != "a\nc" {
				t.Fatalf("setup: column copy %q", clip)
			}
			qp.editor.GoToLine(0)
			qp.editor.HandleKey(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModNone))
			selectColumn()
			if got := qp.editor.SelectionText(); got != "b\nd" {
				t.Fatalf("setup: second column %q", got)
			}
			run(qp)
			qp.editor.GoToLine(0)
			qp.editor.Paste(clip)
			if got := qp.editor.Text(); got != "aab\nccd" {
				t.Errorf("Text() = %q, want the first column pasted as a column", got)
			}
		})
	}
}

// A save in the middle of a word is a stop for Undo: the word typed on after it
// must not take the saved half back with it (gossms 628d80c).
func TestUndoStopsAtTheSavedText(t *testing.T) {
	_, qp := newQueryApp(t)
	typeInto(qp.editor, "ab")
	qp.markSaved()
	typeInto(qp.editor, "cd")
	qp.editor.Undo()
	if qp.editor.Text() != "ab" || qp.Dirty() {
		t.Errorf("undo left %q, dirty %v; want the saved %q", qp.editor.Text(), qp.Dirty(), "ab")
	}
}
