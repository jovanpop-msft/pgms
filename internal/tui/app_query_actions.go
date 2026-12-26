package tui

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/radix29/gokit/fileutil"
	"github.com/radix29/gokit/textenc"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/format"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/dialogs"
)

// app_query_actions.go is what the Query menu, the toolbar and the footer do
// with query panels: open one, connect it, run, cancel, reconnect, save it
// to a file, and the open-transaction prompt that guards ending a session
// (gossms's app_panel_actions.go, app_query_actions.go and the query half of
// app_connections.go and app_panel_close.go, adapted).

// nextQueryTitle numbers a new untitled query panel: Q1, Q2, … — short, so
// more tabs fit. A panel opened from a file is titled with the file's name
// (gossms d1c62f1).
func (a *App) nextQueryTitle() string {
	a.queryPanelCnt++
	return fmt.Sprintf("Q%d", a.queryPanelCnt)
}

// newQueryPanel opens a query panel on the selected Object Explorer
// connection and database (Ctrl+N, Query > New Query), unconnected when
// nothing is connected.
func (a *App) newQueryPanel() {
	sc, database := a.selectedConnTarget()
	a.openQueryWithText(sc, database, "")
}

// openQueryWithText opens a query panel holding text, with its own
// connection cloned from sc in database ("" for sc's own), or unconnected
// for a nil sc.
func (a *App) openQueryWithText(sc *db.ServerConn, database, text string) *QueryPanel {
	return a.openQueryWithTextThen(sc, database, text, nil)
}

// openQueryWithTextAndExecute is openQueryWithText plus a run once the
// connection lands, for actions like Select Top 1000 Rows that hand the user
// a result set rather than a query to review (gossms 1613e24866d7,
// app_panel_actions.go; executeGenerated is gossms b7422a4).
func (a *App) openQueryWithTextAndExecute(sc *db.ServerConn, database, text string) {
	var qp *QueryPanel
	qp = a.openQueryWithTextThen(sc, database, text, func() { qp.executeGenerated(text) })
	// SetText normalizes tabs before the asynchronous completion uses this snapshot.
	text = qp.editor.Text()
}

// openQueryWithTextThen is openQueryWithText with onConnected run once the
// window's connection lands (connectForQueryPanel): a caller's status
// message set then is not overwritten by "Connected to …" (gossms
// 1613e24866d7, app_panel_actions.go).
func (a *App) openQueryWithTextThen(sc *db.ServerConn, database, text string, onConnected func()) *QueryPanel {
	qp := NewQueryPanel(a, a.nextQueryTitle())
	if text != "" {
		qp.editor.SetText(text)
	}
	a.panels.SetActiveIndex(a.panels.AddPanel(qp))
	a.focusPanels()
	// Not a connection closed since the caller took it (a script generated
	// meanwhile): that would dial a server the user disconnected (gossms
	// 8a3071a). An Entra one still leaves the panel its marker.
	if sc != nil && (sc.IsOpen() || sc.IsEntra()) {
		a.connectForQueryPanel(qp, sc, database, onConnected)
	}
	return qp
}

// toggleWordWrap flips Edit > Word Wrap (Alt+Z) for every open SQL editor:
// the setting is app-wide, so panels never disagree about it and a new one
// inherits it (NewQueryPanel, newObjectDetailPane). Display only: the text is
// not changed, and the gutter keeps numbering logical lines.
func (a *App) toggleWordWrap() {
	a.wordWrap = !a.wordWrap
	for i := range a.panels.Count() {
		if qp, ok := a.panels.PanelAt(i).(*QueryPanel); ok {
			qp.editor.SetWrapMode(a.wordWrap)
		}
	}
	if db := a.detailBrowser; db != nil && db.objectPane != nil && db.objectPane.definition != nil {
		db.objectPane.definition.SetWrapMode(a.wordWrap)
	}
	a.setStatus("Word Wrap: " + toggleStateWord(a.wordWrap))
}

// selectedConnTarget is the connection and database a new query opens on:
// the selected node's, else the first open connection in its own database.
// nil sc when nothing is connected.
func (a *App) selectedConnTarget() (sc *db.ServerConn, database string) {
	if node := a.explorer.Selected(); node != nil {
		if c := resolveConn(node); isConnected(c) {
			return c, node.data.DBName
		}
	}
	for _, c := range a.connections {
		if c.IsOpen() {
			return c, ""
		}
	}
	return nil, ""
}

// connectForQueryPanel opens qp's own connection from sc's options: every
// query window has its own (db.RoleQuery, application_name "pgMS - Query"),
// outliving Object Explorer's, and on it the one session every run uses
// (query.Open, pgmo's Server.OpenSession). database, if set, is where the
// session is; PostgreSQL binds a connection to one database. Async:
// Entra tabs retain an authentication marker even if their first dial fails.
// onConnected, if set, runs once the session lands.
func (a *App) connectForQueryPanel(qp *QueryPanel, sc *db.ServerConn, database string, onConnected func()) {
	a.connectForQueryPanelOn(qp, sc, database, nil, onConnected)
}

// connectForQueryPanelOn is connectForQueryPanel through hold, Query >
// Reconnect's hold on sc's SSH route (nil: none).
func (a *App) connectForQueryPanelOn(qp *QueryPanel, sc *db.ServerConn, database string, hold *db.SSHRouteHold, onConnected func()) {
	opts := sc.Opts
	if database != "" {
		opts.Database = database
	}
	// Scoped to sc, so disconnecting it aborts a dial still in flight —
	// unless sc is already closed (Reconnect hands in the panel's own,
	// just closed; an SSH one with hold), when only the connect timeout bounds it.
	parent := context.Background()
	if hold == nil && sc.Server != nil && sc.Server.Context().Err() == nil {
		parent = sc.Server.Context()
	}
	profile := a.profileOf(sc.Opts)
	if profile == "" && sc == qp.conn {
		profile = qp.profile
	}
	a.dialQueryPanel(parent, qp, opts, profile, sc, hold, nil, onConnected)
}

// dialQueryPanel dials opts for qp in the background, then opens the
// session, replacing qp's previous connection once both are up. A failure
// leaves the previous one (closed or not) in place, so Reconnect can retry.
//
// done is the Connect dialog's, when it dials for qp
// (ConnectDialog.ShowForQueryPanel): told the outcome first, it reports
// whether the attempt is still wanted, and a failure it wants gets an alert
// as well as the status bar.
//
// hold, if set, is the route the dial goes through (connectForQueryPanelOn);
// the user asked for it, so an SSH failure gets the error dialog too.
//
// ctx ending cancels the attempt even once it has succeeded, until its
// result is delivered here: nothing attaches or runs on a connection whose
// source was disconnected meanwhile (gossms 3dbb39e).
func (a *App) dialQueryPanel(ctx context.Context, qp *QueryPanel, opts config.Connection, profile string,
	source *db.ServerConn, hold *db.SSHRouteHold, done func(err error) bool, onConnected func()) {
	open := openQuerySession
	if hold != nil {
		if done == nil {
			// Wanted, and raised in its dialog.
			done = func(error) bool { return true }
		}
		open = func(ctx context.Context, source *db.ServerConn, opts config.Connection, pins []sessionPin) (
			*db.ServerConn, *query.Session, query.SessionState, []string, error) {
			return openQuerySessionVia(ctx, pins, func(ctx context.Context) (*db.ServerConn, error) {
				return db.ConnectChild(ctx, source, opts, db.RoleQuery, db.WithSSHRouteHold(hold))
			})
		}
	}
	a.dialQueryPanelUsing(ctx, qp, opts, profile, source, done, onConnected, open)
}

// openQuerySession dials opts, through source when there is one, and opens
// the query session on it with pins set: dialQueryPanel's background half.
func openQuerySession(ctx context.Context, source *db.ServerConn, opts config.Connection, pins []sessionPin) (
	conn *db.ServerConn, sess *query.Session, state query.SessionState, pinFailures []string, err error) {
	return openQuerySessionVia(ctx, pins, func(ctx context.Context) (*db.ServerConn, error) {
		if source != nil {
			return db.ConnectChild(ctx, source, opts, db.RoleQuery)
		}
		return db.Connect(ctx, opts, db.RoleQuery)
	})
}

// openQuerySessionVia is openQuerySession over dial.
func openQuerySessionVia(ctx context.Context, pins []sessionPin, dial func(context.Context) (*db.ServerConn, error)) (
	conn *db.ServerConn, sess *query.Session, state query.SessionState, pinFailures []string, err error) {
	conn, err = dial(ctx)
	if err != nil {
		return nil, nil, query.SessionState{}, nil, err
	}
	octx, cancel := context.WithTimeout(ctx, childFetchTimeout)
	defer cancel()
	octx, settle := conn.SSHSessionStart(octx)
	sess, state, err = query.Open(octx, conn.Server, "")
	if err = settle(err); err != nil {
		conn.Close()
		return nil, nil, query.SessionState{}, nil, fmt.Errorf("open a session: %w", err)
	}
	if len(pins) > 0 {
		state.Settings, pinFailures = applyPins(octx, sess, pins, state.Settings)
	}
	return conn, sess, state, pinFailures, nil
}

// dialQueryPanelUsing is dialQueryPanel with its background half a
// parameter, for tests.
func (a *App) dialQueryPanelUsing(ctx context.Context, qp *QueryPanel, opts config.Connection, profile string,
	source *db.ServerConn, done func(err error) bool, onConnected func(),
	open func(context.Context, *db.ServerConn, config.Connection, []sessionPin) (*db.ServerConn, *query.Session, query.SessionState, []string, error)) {
	if source != nil && source.IsEntra() {
		if qp.conn == nil {
			marker := opts
			marker.AuthMethod = source.Opts.AuthMethod
			qp.conn = &db.ServerConn{Opts: marker}
			qp.database = opts.Database
		}
		if !source.EntraActive() {
			a.setStatus(entraRecoveryMessage)
			return
		}
	}
	target := cmp.Or(profile, connectTarget(opts))
	qp.connectingTo, qp.connectingDB = target, opts.Database
	qp.connectSource = source
	pins := slices.Clone(qp.pins)
	a.setStatus(fmt.Sprintf("Connecting to %s...", target))
	ctx, seq := qp.connectRun.Begin(ctx)

	a.safego("connecting the query panel", func() {
		newConn, sess, state, pinFailures, err := open(ctx, source, opts, pins)
		a.postAndWake(func() {
			discard := func() {
				if sess != nil {
					a.safego("closing an abandoned query session", sess.Close)
				}
				if newConn != nil {
					a.safego("closing an abandoned query connection", newConn.Close)
				}
			}
			// Read first: Done cancels ctx itself.
			ctxErr := ctx.Err()
			if !qp.connectRun.Done(seq) {
				discard() // superseded by a newer dial, or the panel closed
				return
			}
			if source != nil && source.IsEntra() && !source.EntraActive() {
				discard()
				return
			}
			qp.connectingTo, qp.connectingDB = "", ""
			qp.connectSource = nil
			if err == nil && ctxErr != nil {
				discard()
				err = ctxErr
			}
			wanted := true
			if done != nil {
				wanted = done(err)
			}
			switch {
			case err != nil && ctxErr != nil:
				a.setStatus(fmt.Sprintf("Cancelled connecting to %s", target))
				return
			case err != nil:
				a.reportConnectError(target, err, done != nil && wanted)
				return
			}
			if !wanted || !a.panelHosted(qp) || source != nil && source.IsEntra() && !source.EntraActive() {
				// Cancelled, or qp closed while connecting; nothing else
				// references them.
				discard()
				if !wanted {
					a.setStatus(fmt.Sprintf("Cancelled connecting to %s", target))
				}
				return
			}
			if qp.conn != nil {
				qp.closeConnection()
			}
			// Accepted: the replacement holds its own reference to the route.
			qp.routeHold.Release()
			qp.routeHold = nil
			qp.conn, qp.session, qp.profile = newConn, sess, profile
			qp.database, qp.pid, qp.tx, qp.settings = state.Database, state.PID, state.Tx, state.Settings
			a.setStatus(fmt.Sprintf("Connected to %s, database %s (PID %d)", target, state.Database, state.PID))
			if onConnected != nil {
				onConnected()
			}
			if len(pinFailures) > 0 {
				a.alertDialog().ShowAlert("Session Settings",
					"The new session did not take the toolbar's settings:\n"+strings.Join(pinFailures, "\n"))
			}
		})
	})
}

// panelHosted reports whether p is still one of App's panels: how an async
// operation holding a panel detects it closed while in flight.
func (a *App) panelHosted(p any) bool {
	for i := range a.panels.Count() {
		if any(a.panels.PanelAt(i)) == p {
			return true
		}
	}
	return false
}

// activeQueryPanel is the active panel as a *QueryPanel, or nil.
func (a *App) activeQueryPanel() *QueryPanel {
	qp, _ := a.panels.ActivePanel().(*QueryPanel)
	return qp
}

// withQueryPanel runs fn on the active query panel, or says there is none.
func (a *App) withQueryPanel(fn func(qp *QueryPanel)) {
	if qp := a.activeQueryPanel(); qp != nil {
		fn(qp)
		return
	}
	a.setStatus("No active query window")
}

func (a *App) executeActiveQuery() { a.withQueryPanel(func(qp *QueryPanel) { qp.Execute() }) }

// executeSelectedQuery runs the toolbar's Execute Selection.
func (a *App) executeSelectedQuery() {
	a.withQueryPanel(func(qp *QueryPanel) { qp.ExecuteSelection() })
}

// cancelExecutingQuery runs Query > Cancel Executing Query and the toolbar's
// Stop.
func (a *App) cancelExecutingQuery() {
	a.withQueryPanel(func(qp *QueryPanel) { qp.CancelExecution() })
}

// reconnectActiveQuery runs Query > Reconnect.
func (a *App) reconnectActiveQuery() {
	a.withQueryPanel(func(qp *QueryPanel) { qp.Reconnect() })
}

// refreshCompletionCache runs Query > Refresh IntelliSense Cache (Ctrl+R).
func (a *App) refreshCompletionCache() {
	a.withQueryPanel(func(qp *QueryPanel) { qp.refreshCompletionCache() })
}

// refreshCompletionCache re-reads the IntelliSense catalog of the panel's
// database.
func (p *QueryPanel) refreshCompletionCache() {
	if !isConnected(p.conn) {
		p.app.setStatus(p.notConnectedMessage())
		return
	}
	p.app.reloadCompletion(p.conn, p.database)
	p.app.setStatus("Refreshing IntelliSense for " + p.database + "...")
}

// saveQuery runs File > Save (saveAs=false) or File > Save As... (saveAs=true).
func (a *App) saveQuery(saveAs bool) {
	// A plan panel holds no editable text — its Save is the .json plan.
	if pp, ok := a.panels.ActivePanel().(*PlanPanel); ok {
		a.savePlanPanel(pp, saveAs)
		return
	}
	// Nor does a picture panel — its Save is the cell's original bytes.
	if pp, ok := a.panels.ActivePanel().(*PicturePanel); ok {
		a.savePicturePanel(pp, saveAs)
		return
	}
	qp := a.activeQueryPanel()
	if qp == nil {
		a.setStatus("No active query to save")
		return
	}
	a.saveQueryPanel(qp, saveAs, nil)
}

// canSaveActivePanel gates File > Save / Save As...: a query panel saves its
// text, a plan panel its .json plan, a picture panel its picture; nothing
// else has anything to write.
func (a *App) canSaveActivePanel() bool {
	if a.activeQueryPanel() != nil {
		return true
	}
	switch a.panels.ActivePanel().(type) {
	case *PlanPanel, *PicturePanel:
		return true
	}
	return false
}

// saveQueryPanel saves qp — straight to qp.filePath when it has one and saveAs
// is false, otherwise via a path prompt — calling then only once the write
// succeeds, so requestClosePanel's panel closes only after the changes land.
//
// Writing over the panel's own file asks first, No focused, when another program
// changed it since the panel read or wrote it, and when it holds bytes that could
// not be decoded (fileLossy), which the save would replace with U+FFFD for good.
// A path from the prompt has had the file dialog's own overwrite question, and is
// refused when another panel shows that file (gossms 018ef73,
// 7de5e88).
func (a *App) saveQueryPanel(qp *QueryPanel, saveAs bool, then func()) {
	write := func(path string) {
		// Only a wide character added since needs asking: what was read as
		// Windows-1252 can be written as it.
		a.confirmStep(!textenc.CanEncode(qp.editor.Text(), qp.fileEnc), "Save as Unicode",
			qp.Title()+" now has characters Windows-1252 lacks. Save the file as UTF-8 instead?",
			func() {
				if a.writeQueryFile(qp, path) && then != nil {
					then()
				}
			})
	}
	confirmLossy := func(path string) {
		a.confirmStep(qp.fileLossy, "File Not Valid UTF-8",
			qp.Title()+" has bytes that could not be read as UTF-8, shown as \uFFFD. Saving over it replaces them for good. Save anyway?",
			func() { write(path) })
	}
	if !saveAs && qp.filePath != "" {
		a.confirmStep(qp.fileStamp.changedOnDisk(qp.filePath), "File Changed on Disk",
			qp.Title()+" was changed by another program since it was opened or last saved here. Overwrite it?",
			func() { confirmLossy(qp.filePath) })
		return
	}
	initial := qp.filePath
	if initial == "" {
		// The panel's own extension, not always .sql: a JSON cell value
		// offered as query.sql would turn SQL on the save (writeQueryFile).
		initial = "query" + qp.lang.Ext()
	}
	title := "Save Query"
	if saveAs {
		title = "Save Query As"
	}
	a.fileDialog().ShowSave(title, initial, func(path string) {
		if a.refuseSaveOverOpenFile(path, qp) {
			return
		}
		if qp.filePath != "" && sameFileAs(path, fileStats{})(qp.filePath) {
			confirmLossy(path)
			return
		}
		write(path)
	})
}

// confirmStep runs next, after a question with No focused when ask is set.
func (a *App) confirmStep(ask bool, title, message string, next func()) {
	if !ask {
		next()
		return
	}
	a.confirmDialog().ShowConfirmDefaultNo(title, message, func(ok bool) {
		if ok {
			next()
		}
	})
}

// writeQueryFile writes qp's editor content to path, reporting whether it
// succeeded so callers can proceed only then.
//
// The bytes are re-encoded in whatever shape the panel's file was opened in; a
// panel never opened from a file writes LF-separated UTF-8, fileEnc/fileEOL's
// zero value. WriteAtomic for the same reason config.Save uses it: a plain
// os.WriteFile truncates first, so a full disk mid-write leaves the user with
// neither their script nor the file it replaced.
//
// Text the file's encoding lacks characters for is written as UTF-8 with a mark,
// which saveQueryPanel has asked about: a '?' in its place would lose it.
func (a *App) writeQueryFile(qp *QueryPanel, path string) bool {
	text, enc := qp.editor.Text(), qp.fileEnc
	if !textenc.CanEncode(text, enc) {
		enc = textenc.UTF8BOM
	}
	if err := fileutil.WriteAtomic(path, encodeTextFile(text, enc, qp.fileEOL), 0o644); err != nil {
		a.setStatus(fmt.Sprintf("Save failed: %v", err))
		return false
	}
	qp.filePath, qp.fileStamp = path, stampFile(path)
	qp.fileEnc, qp.fileLossy = enc, false
	// Saved under a known extension, the panel becomes that kind of file — a
	// script saved as doc.json highlights (and formats) as JSON from now on.
	// Any other extension leaves the language alone.
	if l, ok := format.LanguageForExt(filepath.Ext(path)); ok && l != qp.lang {
		qp.setLanguage(l)
	}
	qp.markSaved()
	a.setStatus("Saved to " + path)
	return true
}

// queryReconnectable is Reconnect's Enabled: a panel that had a connection,
// idle.
func queryReconnectable(qp *QueryPanel) bool {
	return qp != nil && qp.conn != nil && !qp.conn.IsEntra() && !qp.executing && qp.connectingTo == ""
}

// activePanelIsSQL gates the entries that act on SQL text: the active panel is
// a query panel whose language is SQL.
func (a *App) activePanelIsSQL() bool {
	qp := a.activeQueryPanel()
	return qp != nil && qp.lang == format.LangSQL
}

// queryMenu is the Query menu (gossms's, less what has no PostgreSQL
// counterpart: Live Query Statistics).
func (a *App) queryMenu() controls.Menu {
	anyPanel := func() bool { return a.activeQueryPanel() != nil }
	return controls.Menu{Label: "Query", Items: append(append([]controls.MenuItem{
		{Label: "New Query", Shortcut: "Ctrl+N", Global: true, Action: a.newQueryPanel},
		{Divider: true},
		{Label: "Execute", Shortcut: "F5", Action: a.executeActiveQuery, Enabled: anyPanel},
		{Label: "Execute at Cursor", Shortcut: "Ctrl+Enter", Action: a.selectStatementAtCursor, Enabled: a.activePanelIsSQL},
		{Label: "Cancel Executing Query", Action: a.cancelExecutingQuery,
			Enabled: func() bool { qp := a.activeQueryPanel(); return qp != nil && qp.cancellable() }},
		{Label: "Reconnect", Action: a.reconnectActiveQuery,
			Enabled: func() bool { return queryReconnectable(a.activeQueryPanel()) }},
		{Divider: true},
	}, a.sessionMenuItems()...), []controls.MenuItem{
		{Divider: true},
		{Label: "Refresh IntelliSense Cache", Shortcut: "Ctrl+R", Action: a.refreshCompletionCache, Enabled: anyPanel},
		{Divider: true},
		{Label: "Estimated Execution Plan", Action: a.showEstimatedExecutionPlan, Enabled: anyPanel},
		{Label: "Actual Execution Plan", Action: a.toggleActualExecutionPlan,
			Checked: func() bool { return a.actualPlanEnabled }},
		{Label: "Output Column Metadata", Action: a.toggleOutputColumnMeta,
			Checked: func() bool { return a.metaEnabled }},
		{Divider: true},
		{Label: "What-If Index...", Action: a.showWhatIfIndex, Enabled: a.activePanelIsSQL},
		{Label: "Suggest Indexes", Action: a.showSuggestIndexes, Enabled: a.activePanelIsSQL},
		{Label: "Compare Showplan...", Action: a.compareShowplan,
			Enabled: func() bool { return a.activePlan() != nil }, Note: "no execution plan"},
		a.activeCompareWithItem(),
		{Divider: true},
		a.resultsModeItem("Results To Text", ResultsModeText),
		a.resultsModeItem("Results To Grid", ResultsModeGrid),
		a.resultsModeItem("Results To File", ResultsModeFile),
	}...)}
}

// resultsModeItem is the Query menu's Results To item for mode, checked
// while it is the active query panel's.
func (a *App) resultsModeItem(label string, mode ResultsMode) controls.MenuItem {
	return controls.MenuItem{Label: label,
		Action:  func() { a.withQueryPanel(func(qp *QueryPanel) { qp.SetResultsMode(mode) }) },
		Enabled: func() bool { return a.activeQueryPanel() != nil },
		Checked: func() bool { qp := a.activeQueryPanel(); return qp != nil && qp.resultsMode == mode }}
}

// queryToolbar is the toolbar: gossms's buildToolbar's query buttons, its
// plan and Meta buttons and Activity Monitor (P11.2). Narrowed, Meta and the
// plan buttons go first (DropRank), each kept in the Query menu.
func (a *App) queryToolbar() []controls.ToolbarButton {
	anyPanel := func() bool { return a.activeQueryPanel() != nil }
	return []controls.ToolbarButton{
		{Icon: "✚", Tooltip: "New Query", Action: a.newQueryPanel, DropRank: 2},
		{Divider: true, Icon: "|"},
		{Icon: "▶", Tooltip: "Execute", Action: a.executeActiveQuery, Enabled: anyPanel},
		{Icon: "▷", Tooltip: "Execute Selection", Action: a.executeSelectedQuery, DropRank: 3, Enabled: anyPanel},
		{Icon: "■", Tooltip: "Stop Execution", Action: a.cancelExecutingQuery, DropRank: 1,
			Enabled: func() bool { qp := a.activeQueryPanel(); return qp != nil && qp.cancellable() }},
		{Divider: true, Icon: "|"},
		{Icon: "Est.Plan", Tooltip: "Show Estimated Execution Plan", Action: a.showEstimatedExecutionPlan, DropRank: 5,
			Enabled: anyPanel},
		{Icon: "Act.Plan", Tooltip: "Include Actual Execution Plan", Action: a.toggleActualExecutionPlan, DropRank: 6,
			On: func() bool { return a.actualPlanEnabled }},
		{Icon: "Meta", Tooltip: "Show Output Column Metadata", Action: a.toggleOutputColumnMeta, DropRank: 7,
			On: func() bool { return a.metaEnabled }},
		{Divider: true, Icon: "|"},
		{Icon: "📈", Tooltip: "Activity Monitor", Action: a.showActivityMonitor, DropRank: 4,
			Enabled: a.activityMonitorEnabled},
	}
}

// hasOpenTransaction reports whether p's session holds a transaction block
// that ending the session would roll back. A panel mid-run is left out: its
// state is from before the run, which closing cancels anyway.
func (p *QueryPanel) hasOpenTransaction() bool {
	return p.tx.Open() && p.connected() && !p.executing
}

// confirmOpenTransaction asks SSMS's "There are uncommitted transactions"
// question before something that ends qp's session — closing it,
// reconnecting, exiting — and runs then once the transaction is dealt with:
// Yes commits, No rolls back, Cancel abandons the action. A failed
// transaction can only be rolled back, and the question says so.
func (a *App) confirmOpenTransaction(qp *QueryPanel, action string, then func()) {
	if !qp.hasOpenTransaction() {
		then()
		return
	}
	if qp.tx == query.TxFailed {
		a.confirmDialog().ShowConfirm("Failed Transaction",
			fmt.Sprintf("The transaction in %s has failed and can only be rolled back. Roll it back before %s?", qp.Title(), action),
			func(yes bool) {
				if yes {
					qp.endTransaction(false, then)
				}
			})
		return
	}
	a.confirmDialog().ShowConfirmCancel("Uncommitted Transaction",
		fmt.Sprintf("There is an uncommitted transaction in %s. Do you wish to commit it before %s?", qp.Title(), action),
		func(answer dialogs.ConfirmAnswer) {
			switch answer {
			case dialogs.ConfirmYes:
				qp.endTransaction(true, then)
			case dialogs.ConfirmNo:
				qp.endTransaction(false, then)
			}
			// ConfirmCancel: nothing happens; the transaction stays open.
		})
}
