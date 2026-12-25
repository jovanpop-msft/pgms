package tui

import (
	"context"
	"errors"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/widgets"
)

// prop_dialog.go is the Properties dialog (P8.5a), ported from gossms
// 765e0891e2a3 (prop_dialog.go): PropDialog owns the goroutines that load
// pages and apply edits around tuikit's propsheet.PropertySheet, which owns the
// page list, the per-page load state and the buttons. The apply pipeline and
// Script Changes are prop_apply.go's.
//
// The read-only banner (P8.6) is gated inside each page's load (gated), not
// before it as gossms's requires: ownership needs the owner the load reads.
//
// Not ported yet: the renaming page (no sheet renames: Rename is the tree's, P8.7) and the planned
// dialogs (no sheet needs them). showReloading came with P8.5b's Role and
// Database sheets; the page actions (asyncStatusButton) with Index
// Properties' Fragmentation page (W12).

// propFetchTimeout bounds a single property page's load: long enough for a slow
// server, short enough that a dead connection doesn't leave a page on
// "Loading..." forever. Mirrors childFetchTimeout.
const propFetchTimeout = 30 * time.Second

// propApply runs one page's pending edits against the server. Returned by a
// propPage's load func, closing over the row pointers it created, so the dialog
// needs no knowledge of each page's row shapes. It never writes page state
// (docs/ui-rules.md): it runs on the pipeline goroutine, and under Script
// Changes too.
type propApply func(ctx context.Context) error

// propPage is one page of a PropDialog: a title for the page list and a loader
// that fetches the page's data and builds its form. load runs on a background
// goroutine; see PropDialog.onLoadPage. A nil propApply is a read-only page.
type propPage struct {
	title string
	load  func(ctx context.Context) (*propsheet.Form, propApply, error)
}

// gated is a page load's result under the gate (P8.6): f and apply as built
// while the connected role may make the page's writes on t — any one of
// rights — and otherwise f read-only under the gate's banner, with no apply.
// The probe is read from its cache, so this costs no query.
func gated(sc *db.ServerConn, f *propsheet.Form, apply propApply, t gate.Target, rights ...gate.Right) (*propsheet.Form, propApply, error) {
	return gatedBy(f, apply, gate.ReadOnlyReason(gate.FactsOf(sc), t, rights...))
}

// gatedBy is gated over the gate's answer: reason, "" for a page that may be
// written. A page with nothing to write (apply nil) is never gated.
func gatedBy(f *propsheet.Form, apply propApply, reason string) (*propsheet.Form, propApply, error) {
	if apply == nil || reason == "" {
		return f, apply, nil
	}
	f.Prepend(propsheet.Note(reason))
	f.SetReadOnly(true)
	return f, nil, nil
}

// ownerGated is gated for a page whose writes need the object's owner's
// privileges (gate.OwnerRights): most General, Options, Storage and Comment
// pages.
func ownerGated(sc *db.ServerConn, f *propsheet.Form, apply propApply, owner string) (*propsheet.Form, propApply, error) {
	return gated(sc, f, apply, gate.Target{Owner: owner}, gate.OwnerRights()...)
}

// privilegesGated is gated for a Privileges page: the owner's privileges, or
// a grant option in grants (gate.PrivilegeRights).
func privilegesGated(sc *db.ServerConn, f *propsheet.Form, apply propApply, owner string, grants []pgmo.PrivilegeGrant) (*propsheet.Form, propApply, error) {
	return gated(sc, f, apply, gate.Target{Owner: owner, Grants: grants}, gate.PrivilegeRights()...)
}

// errPageLoadPanicked is a page whose loader panicked: the page says so rather
// than reading "Loading..." for the rest of the showing.
var errPageLoadPanicked = errors.New("loading stopped unexpectedly — see the log for details")

// PropDialog is the app-layer orchestrator for propsheet.PropertySheet: it owns
// the goroutines that load pages and apply edits, translating between the
// framework's page-index/seq contract and pgmo calls. One instance is reused for
// every invocation; show() re-seeds it with a fresh page set and context so
// edits and in-flight loads never leak between openings.
type PropDialog struct {
	*propsheet.PropertySheet

	app     *App
	pages   []propPage
	applyFn map[int]propApply

	sc       *db.ServerConn
	database string

	// detailNode is the node the Details pane was showing when the dialog opened:
	// the object it edits, or the folder listing it. A saved change stales that
	// node's cached view (staleDetails). Nil when the pane showed nothing.
	detailNode   *explorerNode
	detailTarget *explorerNode

	ctx    context.Context
	cancel context.CancelFunc

	// pageRuns is the cancel half of the latest-only contract for page loads, keyed
	// by page index. The sheet owns the seq that discards a superseded result, so
	// this side owns only the cancel that stops the fetch.
	//
	// Whoever starts a load for a page cancels that page's previous run first, so a
	// supersede (InvalidateAll after an Apply, a re-show) releases the pooled
	// connection at once, rather than at propFetchTimeout with the unwanted read
	// queued ahead of the wanted one. UI goroutine only.
	pageRuns map[int]*pageRun

	// run is the OK/Apply/Script pipeline in flight, if any.
	run applyRun

	// onSaved, when set, runs on the UI goroutine after a write has reached the
	// server (a full Apply, or a failed one some page of which landed), for a
	// dialog whose writes change how the tree lists its object (showReloading).
	// Never after Script Changes. Reset by every show, so one dialog's hook never
	// runs for the next.
	onSaved func()

	// rightsWritten reports that the last run changed an owner or a grant, or was
	// cancelled and may have: what a showReloadingRights dialog reloads on.
	rightsWritten bool
}

// NewPropDialog creates the properties dialog and wires its callbacks.
func NewPropDialog(app *App) *PropDialog {
	d := &PropDialog{
		app:           app,
		PropertySheet: propsheet.NewPropertySheet("Properties"),
	}
	d.OnLoadPage = d.onLoadPage
	d.OnApply = func() { d.runApply(false) }
	d.OnOK = func() { d.runApply(true) }
	d.OnClose = d.onClose
	d.ConfirmDiscard = d.onConfirmDiscard
	d.OnScript = d.runScript
	d.OnCancelApply = d.run.cancel
	return d
}

// show opens the dialog with a fresh page set. sc and database are what the
// pages read and write through: database is the one whose pool a
// database-scoped object is reached by ("" for a cluster-wide object). title is
// the window title; headerLeft/headerRight the two ends of the header line.
//
// The connection guard lives here, not in each caller: one that forgets it shows
// a dialog whose every page fails to load, one error per page, instead of the
// status line saying the obvious thing. pages is a builder so it stays behind
// the guard.
func (d *PropDialog) show(sc *db.ServerConn, database, title, headerLeft, headerRight string, pages func() []propPage) bool {
	if !d.app.requireConn(sc) {
		return false
	}
	cancelIfSet(d.cancel)
	d.ctx, d.cancel = context.WithCancel(sc.Server.Context())
	d.stopPageRuns()
	d.sc = sc
	d.database = database
	d.onSaved = nil
	d.rightsWritten = false
	d.detailNode = nil
	d.detailTarget = nil
	if d.app.detailBrowser != nil {
		d.detailNode = d.app.detailBrowser.currentNode
	}
	d.pages = pages()
	d.applyFn = make(map[int]propApply, len(d.pages))

	titles := slicex.Map(d.pages, func(p propPage) string { return p.title })
	d.SetTitle(title)
	d.SetHeader(headerLeft, headerRight)
	d.SetPages(titles)
	d.Show()
	return true
}

// showReloading is show for a dialog whose Apply can change how the tree lists
// its object: a role gaining LOGIN moves between Login Roles and Group Roles, a
// database made a template between Databases and Template Databases, one closed
// to connections is dimmed. After a write the folders folder matches are
// reloaded (ObjectExplorer.ReloadFolders).
func (d *PropDialog) showReloading(sc *db.ServerConn, database, title, headerLeft, headerRight string, pages func() []propPage,
	folder func(nodeData) bool) bool {
	if !d.show(sc, database, title, headerLeft, headerRight, pages) {
		return false
	}
	d.onSaved = func() { d.app.explorer.ReloadFolders(sc, folder) }
	return true
}

// showReloadingRights is show for a dialog whose Apply leaves its object where
// and as the tree lists it but can change the owner or grants the node carries,
// which the menus are gated on. After such a write, and no other (a reload folds
// away what was open below the folder), the folder listing object is reloaded:
// one of the types folders, in database (ObjectExplorer.ReloadListing).
func (d *PropDialog) showReloadingRights(sc *db.ServerConn, database, title, headerLeft, headerRight string, pages func() []propPage,
	object nodeKey, folders ...NodeType) bool {
	if !d.show(sc, database, title, headerLeft, headerRight, pages) {
		return false
	}
	d.onSaved = func() {
		if !d.rightsWritten {
			return
		}
		oe := d.app.explorer
		oe.ReloadListing(sc, object, folderOf(database, folders...))
		if object.Type == NodeTable {
			// ALTER TABLE … OWNER TO takes the sequences its columns own along.
			oe.ReloadFolders(sc, folderOf(database, NodeSequences))
		}
	}
	return true
}

func (d *PropDialog) onClose() {
	cancelIfSet(d.cancel)
	d.stopPageRuns()
}

// pageRun is one in-flight page load, held so a later load of the same page can
// stop it. A struct rather than a bare CancelFunc because the completed run must
// recognise itself in the map; funcs do not compare.
type pageRun struct{ cancel context.CancelFunc }

// startPageRun supersedes page's load in flight, if any, and returns the
// context the replacement runs under.
func (d *PropDialog) startPageRun(page int, parent context.Context) (context.Context, *pageRun) {
	d.stopPageRun(page)
	ctx, cancel := context.WithTimeout(parent, propFetchTimeout)
	run := &pageRun{cancel: cancel}
	if d.pageRuns == nil {
		d.pageRuns = make(map[int]*pageRun, len(d.pages))
	}
	d.pageRuns[page] = run
	return ctx, run
}

// stopPageRun cancels page's load in flight, if any, and forgets it.
func (d *PropDialog) stopPageRun(page int) {
	if run := d.pageRuns[page]; run != nil {
		run.cancel()
		delete(d.pageRuns, page)
	}
}

// endPageRun releases run's context once its result is in hand, unless a newer
// load for the same page has replaced it (that one owns the entry).
func (d *PropDialog) endPageRun(page int, run *pageRun) {
	run.cancel()
	if d.pageRuns[page] == run {
		delete(d.pageRuns, page)
	}
}

// stopPageRuns cancels every load in flight: the dialog is closing or being
// re-seeded. Cancelling d.ctx stops them too, but the map would keep a dead entry
// per page into the next showing.
func (d *PropDialog) stopPageRuns() {
	for page := range d.pageRuns {
		d.stopPageRun(page)
	}
}

// cancelIfSet calls cancel if non-nil: the shared body of every property
// dialog's OnClose.
func cancelIfSet(cancel context.CancelFunc) {
	if cancel != nil {
		cancel()
	}
}

// onLoadPage runs page's loader on a background goroutine and reports the result
// on the UI goroutine, guarded by seq like every other background fetch.
//
// safegoRepair, not safego: PropertySheet.startLoad latched the slot at
// PageLoading before calling this, and only the callback below clears it. A panic
// unwinds past that callback, and SelectPage refuses to retry a page not in
// PageNotLoaded, so the page would read "Loading..." for the rest of the showing.
func (d *PropDialog) onLoadPage(page, seq int) {
	if page < 0 || page >= len(d.pages) {
		return
	}
	p := d.pages[page]
	// On the UI goroutine, before the load starts: the superseded run must stop
	// now, and d.ctx must be read here, not inside the closure (show() rewrites it
	// for the next showing).
	ctx, run := d.startPageRun(page, d.ctx)

	d.app.safegoRepair("loading a properties page", func() {
		d.endPageRun(page, run)
		d.SetPageError(page, seq, errPageLoadPanicked)
	}, func() {
		form, apply, err := p.load(ctx)
		d.app.postAndWake(func() {
			d.endPageRun(page, run)
			if err != nil {
				d.SetPageError(page, seq, displayError(err))
				return
			}
			// applyFn only once the sheet has taken the form: a load left in flight by an
			// earlier showing, or superseded by a Refresh, would otherwise install its
			// apply (for another object, or over the newer form's rows) in this map.
			autoAlignFormGrids(form)
			if d.SetPageForm(page, seq, form) {
				d.applyFn[page] = apply
			}
		})
	})
}

// goPageActionOnce runs a page action's fn off the UI goroutine under the
// showing's context, latched by inFlight so a second press while it runs is
// refused, then posts onDone with its error — unless the showing ended
// (current() is no longer sessionCtx). after runs either way: what a write
// invalidates does not depend on the dialog still being open.
//
// Unlike gossms's, no propFetchTimeout: an action is maintenance (REINDEX),
// which takes as long as it takes — as runMaintenance's noTimeout. Closing
// the dialog cancels the showing's context, and with it the statement.
func goPageActionOnce(app *App, what string, inFlight *bool, sessionCtx context.Context, current func() context.Context,
	fn func(ctx context.Context) error, onDone func(err error), after ...func()) {
	app.runner().GoOnce(inFlight, what, func() func() {
		err := fn(sessionCtx)
		return func() {
			for _, done := range after {
				done()
			}
			if current() != sessionCtx {
				return
			}
			onDone(err)
		}
	})
}

// asyncStatusButton returns a button that runs fn off the UI goroutine, showing
// busyText in statusRow while in flight and fn's returned text or "Error: ..." on
// completion. fn's report, safe from any goroutine, replaces statusRow's text
// while it runs (a progress sentence). afterWrite invalidates captured object
// metadata after a real successful or uncertain cancelled write, even if the
// showing ended.
func (d *PropDialog) asyncStatusButton(label string, statusRow *propsheet.StaticRow, busyText string,
	fn func(ctx context.Context, report func(string)) (string, error), afterWrite ...func()) *widgets.Button {
	var inFlight bool
	var action *propsheet.StatusAction
	action = propsheet.NewStatusAction(propsheet.StatusActionSpec{
		Label: label, Status: statusRow, BusyText: busyText,
		Busy:        func() bool { return inFlight },
		FormatError: func(err error) string { return "Error: " + displayError(err).Error() },
		Run: func() bool {
			sessionCtx := d.ctx
			report := func(text string) {
				d.app.postAndWake(func() {
					if inFlight && d.ctx == sessionCtx {
						action.Complete(text, nil)
					}
				})
			}
			var result string
			var mayHaveWritten bool
			goPageActionOnce(d.app, "a properties page action", &inFlight, sessionCtx, func() context.Context { return d.ctx }, func(ctx context.Context) error {
				r, err := fn(ctx, report)
				result = r
				mayHaveWritten = !pgmo.Scripting(ctx) && (err == nil || ctx.Err() != nil)
				return err
			}, func(err error) {
				action.Complete(result, err)
			}, func() {
				if mayHaveWritten {
					for _, done := range afterWrite {
						done()
					}
				}
			})
			return inFlight
		},
	})
	return action.Button
}

// onConfirmDiscard prompts before Refresh discards a dirty page's edits, via the
// app's shared confirm dialog, shown nested on top of this one.
func (d *PropDialog) onConfirmDiscard(_ int, proceed func()) {
	d.app.confirmDiscardChanges(proceed)
}

// confirmDiscardChanges asks before throwing away a property page's unsaved
// edits, running proceed only if the user agrees.
func (a *App) confirmDiscardChanges(proceed func()) {
	a.confirmDialog().ShowConfirm("Discard Changes",
		"This page has unsaved changes. Discard them and refresh from the server?",
		func(confirmed bool) {
			if confirmed {
				proceed()
			}
		})
}

// requireConn reports whether sc is open, saying on the status line when it is
// not: the guard of every action that needs the connection.
func (a *App) requireConn(sc *db.ServerConn) bool {
	if isConnected(sc) {
		return true
	}
	a.setStatus(notConnectedMessage)
	return false
}

// notConnectedMessage is the single missing-connection wording.
const notConnectedMessage = "Not connected — use File > Connect"

// pipelineLabel is what the button-row spinner says while runCtx's pipeline
// runs. Script Changes runs the same apply closures as Apply, so the context
// alone tells them apart.
func pipelineLabel(runCtx context.Context) string {
	if pgmo.Scripting(runCtx) {
		return "Scripting..."
	}
	return "Applying..."
}
