package tui

import (
	"context"
	"slices"

	"github.com/gdamore/tcell/v3"
	dbconn "github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/sqledit"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/layout"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/theme"
)

// detail_browser_object_pane.go is the Details pane's object view (gossms's
// detail_browser_object_pane.go and detail_browser_tabs.go at df12c03): for
// an object whose type has an objectDetailConfig, the record grid gives way
// to one of two layouts.
//
//   - Definition only (d049b49): a read-only SQL editor over the whole
//     panel body holding a trigger's or event trigger's definition
//     (detail_browser_module_definition.go), or that of an object listed
//     under Used by (explorer_dependencies.go).
//   - Composite (e486ee4, 8953d7e, 092b3de): a table's metrics
//     (detail_browser_table_summary.go), a propsheet Form of StaticRows, or
//     a view's, materialized view's, function's or procedure's definition
//     (detail_browser_view_summary.go, detail_browser_module_definition.go) above a splitter, and below it a
//     TabGroup with one tab per folder of the object over one embedded
//     DetailBrowser listing the selected folder, as the folder's own
//     Details would (detail_browser_tabs.go). Tab walks a table's
//     metrics, then goes to the folder grid, then on to Object
//     Explorer; Ctrl+PgUp/PgDn switch folders from either.
//
// The definition wraps as the query editors do (App.toggleWordWrap). A write's
// completion that both invalidates the node and reloads a folder reads the
// composite once (DetailBrowser.batchInvalidations).

// objectDetailConfig is what an object type's Details view reads. An error
// is also in what the read returns, for the screen; it is returned so that a
// transient one is not cached (summaryRetryable).
type objectDetailConfig struct {
	// definition reads the node's definition text, an unreadable one's
	// reason as SQL comments. Called off the UI goroutine with a snapshot.
	definition func(context.Context, *dbconn.ServerConn, *explorerNode) (string, error)
	// summary reads a composite's metrics as Property/Value rows, shown in
	// place of a definition. Called as definition is.
	summary func(context.Context, *dbconn.ServerConn, *explorerNode) ([][]string, error)
	// folders makes the view composite: the node's folders (its tree
	// loader's children) as tabs, the selected one's listing in the embedded
	// grid.
	folders bool
	// folderTabs, when set, is the composite's tabs in place of its tree
	// loader's children: a schema's, which has none in the tree.
	folderTabs func(loaderCtx, *explorerNode) *detailResult
	// topRatio is a composite's summary's share of the body.
	topRatio float64
}

// objectDetailConfigs are the node types whose Details is an object view.
var objectDetailConfigs = map[NodeType]objectDetailConfig{
	NodeTrigger:      {definition: moduleDefinitionText},
	NodeEventTrigger: {definition: moduleDefinitionText},
	NodeUsedByObject: {definition: usedByDefinitionText},

	NodeTable:            {summary: tableSummaryRows, folders: true, topRatio: 0.4},
	NodeSchema:           {summary: schemaSummaryRows, folders: true, folderTabs: schemaFolderDetails, topRatio: 0.4},
	NodeView:             {definition: viewDefinitionText, folders: true, topRatio: 0.5},
	NodeMaterializedView: {definition: viewDefinitionText, folders: true, topRatio: 0.5},
	NodeFunction:         {definition: moduleDefinitionText, folders: true, topRatio: 0.5},
	NodeProcedure:        {definition: moduleDefinitionText, folders: true, topRatio: 0.5},
}

// objectDetailConfigFor is typ's config, and whether it has one.
func objectDetailConfigFor(typ NodeType) (objectDetailConfig, bool) {
	config, ok := objectDetailConfigs[typ]
	return config, ok && (config.definition != nil || config.summary != nil)
}

// objectDetailEnabled reports whether typ has a Details view of its own
// folders: an object view, or a role's pages.
func objectDetailEnabled(typ NodeType) bool {
	if config, ok := principalDetailConfigFor(typ); ok {
		return typ == config.types[0]
	}
	_, ok := objectDetailConfigFor(typ)
	return ok
}

// loadObjectDetails reads node's object view in the background: a
// definition-only view's text as the run's final result; a composite's
// folders first, shown at once so the embedded grid starts on the first,
// then its definition or metrics, cached with them. Cached as any other
// result, so reselecting the node shows it without a read.
func (db *DetailBrowser) loadObjectDetails(fetchCtx context.Context, app *App, sc *dbconn.ServerConn, node *explorerNode, seq int, config objectDetailConfig) {
	snap := node.snapshot()
	app.safegoRepair("loading object details", db.panicRepair(node, seq), func() {
		ctx, cancel := context.WithTimeout(fetchCtx, childFetchTimeout)
		defer cancel()
		if !config.folders {
			text, err := config.definition(ctx, sc, snap)
			db.postFinalResult(app, node, seq, &detailResult{
				definition: text, uncacheable: ctx.Err() != nil || summaryRetryable(err),
			})
			return
		}
		tabs := objectFolderDetails
		if config.folderTabs != nil {
			tabs = config.folderTabs
		}
		r := tabs(loaderCtx{ctx: ctx, sc: sc}, snap)
		if r.err != nil {
			db.postFinalResult(app, node, seq, r)
			return
		}
		db.postPartial(app, seq, r)
		full := *r
		var err error
		if config.summary != nil {
			full.properties, err = config.summary(ctx, sc, snap)
		} else {
			full.definition, err = config.definition(ctx, sc, snap)
		}
		// A read the timeout or a transient failure cut short is shown, not
		// cached: the next selection reads again.
		full.uncacheable = ctx.Err() != nil || summaryRetryable(err)
		app.postAndWake(func() {
			db.cacheIfCurrent(node, seq, &full)
			if db.run.Current(seq) && db.objectPane != nil {
				db.objectPane.setResult(&full)
			}
		})
	})
}

// objectFolderDetails is a composite's tabs: node's folders as its tree
// loader builds them, one Name row each, the rows' objects the folders.
// Called off the UI goroutine with a snapshot.
func objectFolderDetails(l loaderCtx, node *explorerNode) *detailResult {
	cols := []string{"Name"}
	load, ok := childLoaders[node.data.Type]
	if !ok {
		return &detailResult{cols: cols}
	}
	children, err := load(l, node)
	if err != nil {
		return &detailResult{err: err}
	}
	r := &detailResult{cols: cols}
	for _, c := range children {
		if c.data.Type != NodeError {
			r.rows = append(r.rows, []string{c.label})
			r.objs = append(r.objs, c.data)
		}
	}
	return r
}

// objectDetailPane is the object view on screen: one per node shown, made
// by prepareObjectPane and dropped when the selection leaves the node.
type objectDetailPane struct {
	app    *App
	owner  *DetailBrowser
	node   *explorerNode
	key    nodeKey
	config objectDetailConfig

	// definition is the SQL editor: the whole body of a definition-only
	// view, the top of a view's composite; nil for a table's.
	definition *editor.Editor
	// definitionSource is the text last given to the editor, as read: an
	// unchanged Refresh compares against it rather than the editor's text,
	// which the editor normalizes (CRLF, tabs), and so keeps the selection,
	// caret and scroll (gossms 15bcb18).
	definitionSource string

	// summary is a table's metrics (properties) as a read-only form, nil for
	// a view with a definition. propsRect is where either is drawn.
	summary    *propsheet.Form
	properties [][]string
	propsRect  core.Rect

	// child lists the selected folder, under tabs; both unused by a
	// definition-only view (tabs nil). folders are the folder nodes it was
	// shown, the owner's embeddedFolders for the node, so its cache serves a
	// folder selected again. tabFolders is what each tab stands for.
	child      *DetailBrowser
	tabs       *controls.TabGroup
	folders    map[nodeKey]*explorerNode
	tabFolders []nodeData

	// split divides the summary from the tabs. preferredRatio is where the
	// user put it, layoutRatio where the current height let it go: a panel
	// shrunk and grown back returns to the preference.
	split          *layout.Splitter
	preferredRatio float64
	layoutRatio    float64

	// focusGroup is what holds the panel's keys: the definition, the
	// summary or the folder grid.
	focusGroup core.FocusGroup[objectDetailZone]

	// gesture is what claimed the current press: the rest of it goes there
	// until release, wherever the pointer moves.
	gesture core.Gesture[objectDetailZone]
}

// objectDetailZone names a part of the pane, for the focus and for what
// owns the current mouse gesture.
type objectDetailZone int

const (
	objectDefinition objectDetailZone = iota
	objectSummary
	objectChild
	objectSplitter
	objectActed // the pane acted on the press; the rest is swallowed
)

// definitionLoading is the editor's text until the first read lands.
const definitionLoading = "-- Loading definition..."

// propertiesLoading is a composite's metrics until they land.
var propertiesLoading = [][]string{{"Status", "Loading..."}}

// prepareObjectPane installs the object view node's type calls for, or
// removes the one on screen when it calls for none. The same node keeps its
// pane, and with it the editor's selection and scroll and the selected
// folder, across a Refresh. An embedded browser never has one: it lists
// folders.
func (db *DetailBrowser) prepareObjectPane(app *App, node *explorerNode) {
	if db.embedded {
		return
	}
	var config objectDetailConfig
	enabled := false
	if node != nil {
		config, enabled = objectDetailConfigFor(node.data.Type)
	}
	if p := db.objectPane; p != nil && enabled && p.node == node && p.key == node.data.key() {
		return
	}
	if db.objectPane == nil && !enabled {
		return
	}
	// A press still held over the layout going away cannot be handed to
	// the new one: the rest of it is swallowed (HandleMouse).
	_, held := db.dragZone.Owner()
	if p := db.objectPane; p != nil {
		_, paneHeld := p.gesture.Owner()
		held = held || paneHeld
		p.cancelDrill()
		if p.definition != nil {
			p.app.clearClipboardMenu(p.definition)
		}
		p.child.close()
	}
	db.discardMouseGesture = db.discardMouseGesture || held
	db.objectPane = nil
	if enabled {
		db.objectPane = newObjectDetailPane(app, db, node, config)
	}
	db.layout()
	db.SetActive(db.active)
}

// newObjectDetailPane builds node's view, showing its loading text.
func newObjectDetailPane(app *App, db *DetailBrowser, node *explorerNode, config objectDetailConfig) *objectDetailPane {
	p := &objectDetailPane{app: app, owner: db, node: node, key: node.data.key(), config: config}
	p.child = app.newDetailBrowser()
	p.child.setEmbedded(true)
	// No /.. on the folder grid: a nil callback withholds the row whatever
	// the palette says.
	p.child.grid.OnParentClick = nil
	p.child.cache = db.childCache
	p.child.sorts = db.sorts
	if config.definition != nil {
		p.definition = editor.NewEditor(sqledit.Highlighter(theme.Active()))
		sqledit.Configure(p.definition)
		p.definition.SetReadOnly(true)
		// Against the panel frame's side, above the splitter bar (or,
		// definition only, the frame's bottom): docs/ui-rules.md § Panels.
		p.definition.SetFrameEdges(true, true)
		p.definition.SetWrapMode(app.wordWrap)
		p.definition.SetText(definitionLoading)
		p.definition.OnRightClick = func(x, y int) { app.showClipboardMenu(p.definition, x, y) }
	} else {
		p.setProperties(propertiesLoading)
	}
	if !config.folders {
		return p
	}
	p.folders = db.embeddedFolders[node]
	if p.folders == nil {
		p.folders = make(map[nodeKey]*explorerNode)
		db.embeddedFolders[node] = p.folders
	}
	p.split = layout.NewStackSplitter("─── Properties ─── " + layout.ResizeHint)
	// The document's own bar, as the query/results splitter.
	p.split.SetInner(true)
	p.split.SetRatio(config.topRatio)
	p.tabs = controls.NewTabGroupWithPages(nil, func(int) { p.selectFolder() })
	p.tabs.SharedContent = p.child
	p.tabs.Layout = controls.TabGroupLayout{MinWidth: 4, MinContentRows: 4}
	p.tabs.Navigation = controls.TabNavigation{Paging: true, ConsumeBoundary: true}
	p.tabs.ContentFocusOnly = true
	if p.definition == nil {
		// A press on the strip takes the focus from the summary; a
		// definition keeps it, and with it the clipboard.
		p.tabs.OnFocus = func() { p.focusGroup.Select(objectChild) }
	}
	return p
}

// layout places the view in body: the editor over all of it when
// definition-only, else the summary and the tabs around the splitter
// (layoutDetailTabs, detail_browser_tabs.go). The
// browser's own grid gets no room, so nothing draws or takes a click behind
// the view.
func (p *objectDetailPane) layout(body core.Rect) {
	p.owner.grid.SetBounds(body.X, body.Y, 0, 0)
	if p.tabs == nil {
		p.propsRect = body
		p.definition.SetBounds(body.X, body.Y, body.W, body.H)
		p.focus()
		return
	}
	p.layoutDetailTabs(body)
}

// focus binds the parts as the pane's focus stops, in Tab order and only
// while the current size shows them, and gives the panel's focus, while it
// has it, to the selected one alone; the splitter's bar draws as the
// panel's.
func (p *objectDetailPane) focus() {
	p.owner.grid.Focus(false)
	visible := func() bool { return p.propsRect.W > 0 && p.propsRect.H > 0 }
	var stops []core.FocusStop[objectDetailZone]
	if p.definition != nil {
		stops = append(stops, core.FocusStop[objectDetailZone]{ID: objectDefinition, Control: p.definition, Available: visible})
	} else {
		stops = append(stops, core.FocusStop[objectDetailZone]{ID: objectSummary, Control: p.summary, Available: visible})
	}
	if p.tabs != nil {
		stops = append(stops, core.FocusStop[objectDetailZone]{ID: objectChild, Control: p.tabs,
			Available: func() bool { return !gridShowsNoRows(p.child.grid) }})
		p.split.Focus(p.owner.active)
	}
	p.focusGroup.SetStops(stops...)
	p.focusGroup.Focus(p.owner.active)
}

// FocusEntry implements core.FocusEntrant: it lands focus on the view's first
// visible part (Tab from Object Explorer) or its last (Shift+Tab); a role's tabs enter at their
// strip or page. A plain list or a definition-only view keeps its one part.
func (db *DetailBrowser) FocusEntry(reverse bool) {
	if p := db.principalPane; p != nil {
		p.group.FocusEntry(reverse)
		return
	}
	if p := db.objectPane; p != nil {
		p.focus()
		p.focusGroup.FocusEntry(reverse)
	}
}

// cancelDrill drops a pending drill started from this pane, whose
// destination the pane's replacement or invalidation has made stale.
func (p *objectDetailPane) cancelDrill() {
	if h := p.app.explorer.drill; h != nil && (h.source == p.child || h.source == p.owner) {
		p.app.explorer.drill = nil
	}
}

// setDefinition shows text, unless it is what the editor already holds.
func (p *objectDetailPane) setDefinition(text string) {
	if p.definition == nil || text == p.definitionSource {
		return
	}
	p.definitionSource = text
	p.definition.SetText(text)
}

// setProperties shows rows as the summary, unless it already does: an
// unchanged Refresh keeps the form's row and scroll.
func (p *objectDetailPane) setProperties(rows [][]string) {
	if p.definition != nil || p.summary != nil && slices.EqualFunc(rows, p.properties, slices.Equal) {
		return
	}
	p.properties = rows
	if p.summary != nil {
		p.summary.CancelMouseDrag()
		if zone, held := p.gesture.Owner(); held && zone == objectSummary {
			p.gesture.Cancel()
		}
	}
	fields := make([]propsheet.Row, 0, len(rows))
	for _, row := range rows {
		if len(row) >= 2 {
			fields = append(fields, propsheet.Static(row[0], row[1]))
		}
	}
	p.summary = propsheet.NewForm(fields...)
	p.summary.SetAutoLabelWidth(true)
	p.summary.SetFrameRight(true)
	p.summary.SetPane(true)
	p.summary.SetBounds(p.propsRect.X, p.propsRect.Y, p.propsRect.W, p.propsRect.H)
	p.focus()
}

// setResult shows r's definition or metrics. A composite's partial result
// has neither yet and leaves the loading text up.
func (p *objectDetailPane) setResult(r *detailResult) {
	if r.definition != "" {
		p.setDefinition(r.definition)
	}
	if r.properties != nil {
		p.setProperties(r.properties)
	}
}

// setStatus shows why the view has nothing to show (not connected, a read
// that failed): in the editor as SQL comments, in the summary as a Status
// row, and the folder tabs and their list emptied.
func (p *objectDetailPane) setStatus(comment, status string) {
	p.setDefinition(comment)
	p.setProperties([][]string{{"Status", status}})
	p.child.ShowNodeDetails(p.app, nil)
	if p.tabs != nil {
		p.setFolderTabs()
	}
}

// selectFolder shows the selected tab's folder in the child: on a tab
// switch, and once the folders land.
func (p *objectDetailPane) selectFolder() {
	db := p.owner
	if p.tabs == nil || db.currentNode == nil || db.currentNode.Retired() || db.rowObjsNode != db.currentNode {
		return
	}
	i := p.tabs.ActiveIndex()
	if i < 0 || i >= len(db.rowObjs) {
		return
	}
	data := db.rowObjs[i]
	key := data.key()
	if cur := p.child.currentNode; cur != nil {
		if cur.data.key() == key {
			return
		}
		// A double-click in the folder leaving waits on no more.
		p.app.explorer.drill = nil
	}
	node := p.folders[key]
	if node == nil {
		node = &explorerNode{label: db.base.rows[i][0], Parent: db.currentNode, data: data}
		p.folders[key] = node
	}
	p.child.ShowNodeDetails(p.app, node)
	p.layout(db.bodyRect())
}

// matches reports whether match accepts one of the composite's folders:
// one the child was shown, or one the tabs list.
func (p *objectDetailPane) matches(match func(*explorerNode) bool) bool {
	for _, n := range p.folders {
		if match(n) {
			return true
		}
	}
	for _, data := range p.owner.rowObjs {
		if match(&explorerNode{Parent: p.owner.currentNode, data: data}) {
			return true
		}
	}
	return false
}

// draw renders the view, each part clipped to its bounds: a panel too
// small for it draws nothing outside. The popups are the owner's
// DrawOverlay's.
func (p *objectDetailPane) draw(s tcell.Screen) {
	if body := p.owner.bodyRect(); body.W <= 0 || body.H <= 0 {
		return
	}
	if p.tabs != nil {
		p.split.Draw(s)
	}
	if p.definition != nil {
		drawClipped(s, p.propsRect, p.definition.Draw)
	} else {
		drawClipped(s, p.propsRect, p.summary.Draw)
	}
	if p.tabs != nil {
		p.tabs.DrawContent(s)
	}
}

// drawClipped runs draw on a screen clipped to r; nothing for an empty r.
func drawClipped(s tcell.Screen, r core.Rect, draw func(tcell.Screen)) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	clip := core.NewClipScreen(s)
	clip.SetClip(r)
	draw(clip)
}

// handleKey routes a key: an open popup first, F5 for a Refresh,
// Ctrl+PgUp/PgDn to the folder tabs, Tab and Shift+Tab across the parts
// (a table's property rows first),
// Ctrl+Up/Down to the splitter, the rest to the focused part.
//
// Tab is declined past the last part, and Shift+Tab past the first, while
// Object Explorer shows, so the App moves the focus there; it re-enters
// through FocusEntry (gossms 30c4947, a048389).
func (p *objectDetailPane) handleKey(ev *tcell.EventKey) bool {
	// A key between two clicks on /.. makes them no double-click.
	p.child.grid.ResetParentClickPair()
	if p.focusGroup.OverlayActive() {
		return p.focusGroup.HandleKey(ev)
	}
	p.focus()
	if ev.Key() == tcell.KeyF5 {
		if p.owner.OnRefresh != nil {
			p.owner.OnRefresh()
		}
		return true
	}
	if p.tabs != nil && p.tabs.Rects().Tabs.H > 0 && p.tabs.HandleNavigation(ev) {
		return true
	}
	if core.TabDirection(ev) != 0 {
		if p.focusGroup.Selected() == objectSummary && p.summary.HandleKey(ev) {
			return true
		}
		if p.tabs == nil {
			return false // one part: Tab is the App's focus cycle's
		}
		p.focusGroup.Wrap = p.app.explorerHidden()
		return p.focusGroup.HandleNavigation(ev)
	}
	if p.tabs != nil && p.focusGroup.Selected() != objectDefinition {
		ratio := p.split.Ratio()
		if p.split.HandleKey(ev) {
			if p.focusGroup.Selected() == objectChild && p.tabs.Layout.Split(p.split.SecondRect()).Content.H <= 3 {
				p.split.SetRatio(ratio) // it would hide the focused grid's rows
			}
			p.layout(p.owner.bodyRect())
			return true
		}
	}
	if child, ok := p.focusGroup.Child().(core.KeyHandler); ok {
		return child.HandleKey(ev)
	}
	return false
}

// routeMouse hands an event of a held gesture to the part zone names.
func (p *objectDetailPane) routeMouse(ev *tcell.EventMouse, zone objectDetailZone) bool {
	switch zone {
	case objectChild:
		return p.tabs.HandleMouseWithFresh(ev, false)
	case objectSplitter:
		p.split.HandleMouse(ev)
		p.layout(p.owner.bodyRect())
	case objectDefinition:
		return p.definition.HandleMouse(ev)
	case objectSummary:
		return p.summary.HandleMouse(ev)
	}
	return true
}

// handleMouse routes a gesture to the part it starts on, or to the title
// bar's refresh button; a press or right-click on a part focuses it. A
// release reaches every part wherever it lands, so none's latch sticks —
// the grid's included, for a press it took before this pane replaced it.
func (p *objectDetailPane) handleMouse(ev *tcell.EventMouse) bool {
	db := p.owner
	if ev.Buttons() == tcell.ButtonNone {
		p.gesture.Release()
		db.dragZone.Release()
		db.grid.HandleMouse(ev)
		if p.tabs != nil {
			p.focusGroup.ReleaseMouse(ev, p.split)
		} else {
			p.focusGroup.ReleaseMouse(ev)
		}
		return true
	}
	if p.focusGroup.OverlayActive() {
		if p.tabs != nil && p.tabs.OverlayActive() {
			return p.tabs.HandleMouseWithFresh(ev, true)
		}
		if p.summary != nil {
			return p.summary.HandleMouse(ev)
		}
	}
	if zone, held := p.gesture.Owner(); held {
		return p.gesture.Cancelled() || p.routeMouse(ev, zone)
	}
	if p.summary != nil {
		p.summary.HandleMouse(core.ReleaseNowhere(ev))
	}
	x, y := ev.Position()
	press := ev.Buttons() == tcell.Button1
	if press && db.frame.HandleHeaderMouse(ev, true) {
		p.gesture.Arm(ev, objectActed)
		return true
	}
	if p.propsRect.Contains(x, y) {
		zone := objectSummary
		if p.definition != nil {
			zone = objectDefinition
		}
		if press || ev.Buttons() == tcell.Button2 {
			p.focusGroup.Select(zone)
		}
		p.gesture.Arm(ev, zone)
		p.routeMouse(ev, zone)
		return true
	}
	if p.tabs == nil || !p.split.SecondRect().Contains(x, y) {
		if p.tabs != nil && p.split.HandleMouse(ev) {
			p.gesture.Arm(ev, objectSplitter)
			p.layout(db.bodyRect())
			return true
		}
		inside := db.frame.Bounds().Contains(x, y)
		if press && inside {
			p.gesture.Arm(ev, objectActed)
		}
		return inside
	}
	if press || ev.Buttons() == tcell.Button2 {
		if !p.tabs.Rects().Tabs.Contains(x, y) {
			p.focusGroup.Select(objectChild)
		}
	}
	p.gesture.Arm(ev, objectChild)
	return p.tabs.HandleMouseWithFresh(ev, true)
}
