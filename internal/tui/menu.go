package tui

import (
	"runtime"
	"strings"

	pgmoversion "github.com/radix29/pgmo/version"
	"github.com/radix29/pgms/internal/version"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/dialogs"
	"github.com/radix29/tuikit/layout"
)

// buildMenus assembles the top-level menu bar. It is the single place the
// structure is defined; MenuBar (tuikit/controls) knows nothing about pgms and
// just renders and navigates what it is given.
//
// gossms's menus, holding the items whose action exists in pgms; each further
// item lands with its action, in gossms's position (docs/open-threads.md
// § Connect dialog and status bar). The Query menu is app_query_actions.go's queryMenu.
//
// An item marked Global owns its Shortcut app-wide (MenuBar.DispatchShortcut
// from handleKey), gated by its Enabled; the rest are display-only, the key
// belonging to the focused control (Copy, Undo) or to handleGlobalKey (F5,
// Ctrl+Q). Alt+Shift+F follows VS Code; Alt+G has no SSMS default (G for
// Group). gossms f915ccf.
func (a *App) buildMenus() []controls.Menu {
	return []controls.Menu{
		{Label: "File", Items: []controls.MenuItem{
			{Label: "Connect...", Shortcut: "F9", Global: true, Action: func() { a.connectDialog().Show() }},
			{Label: "Disconnect", Action: func() { a.disconnectActive() },
				Enabled: func() bool { return a.selectedServerConn() != nil }},
			{Divider: true},
			{Label: "Open", Shortcut: "Ctrl+O", Global: true, Action: func() { a.openQueryFile() }},
			{Label: "Close", Shortcut: "Ctrl+W", Global: true, Action: func() { a.closeActivePanel() },
				Enabled: func() bool {
					p := a.panels.ActivePanel()
					return p != nil && layout.PanelClosable(p)
				}},
			{Divider: true},
			{Label: "Save", Shortcut: "Ctrl+S", Global: true, Action: func() { a.saveQuery(false) },
				Enabled: a.canSaveActivePanel},
			{Label: "Save As...", Action: func() { a.saveQuery(true) },
				Enabled: a.canSaveActivePanel},
			{Label: "Reopen as Windows-1252", Action: func() { a.reopenAsWindows1252() },
				Enabled: a.canReopenAsWindows1252},
			{Label: "Save Execution Plan As...", Action: a.saveExecutionPlanAs,
				Enabled: func() bool { return a.activePlan() != nil }},
			exportResultsMenu(a.activeQueryPanel),
			{Divider: true},
			{Label: "Exit", Shortcut: "Ctrl+Q", Action: func() { a.requestQuit() }},
		}},
		{Label: "Edit", Items: []controls.MenuItem{
			{Label: "Undo", Shortcut: "Ctrl+Z", Action: func() { a.editorUndo() },
				Enabled: func() bool { t, ok := a.activeClipboardTarget().(undoTarget); return ok && t.CanUndo() }},
			{Label: "Redo", Shortcut: "Ctrl+Y", Action: func() { a.editorRedo() },
				Enabled: func() bool { t, ok := a.activeClipboardTarget().(undoTarget); return ok && t.CanRedo() }},
			{Divider: true},
			{Label: "Cut", Shortcut: "Ctrl+X", Action: func() { a.cutSelection() },
				Enabled: func() bool {
					t := a.activeClipboardTarget()
					return t != nil && (t.CanCut() || t.CanPaste() && lineClipboardTarget(t) != nil)
				}},
			{Label: "Copy", Shortcut: "Ctrl+C", Action: func() { a.copySelection() },
				Enabled: func() bool {
					t := a.activeClipboardTarget()
					return core.ClipboardCanCopy(t) || lineClipboardTarget(t) != nil
				}},
			{Label: "Paste", Shortcut: "Ctrl+V", Action: func() { a.pasteFromClipboard() },
				Enabled: func() bool { t := a.activeClipboardTarget(); return t != nil && t.CanPaste() }},
			{Divider: true},
			{Label: "Select All", Shortcut: "Ctrl+A", Action: func() { a.selectAllInTarget() },
				Enabled: func() bool { return a.activeClipboardTarget() != nil }},
			{Divider: true},
			{Label: "Find...", Shortcut: "Ctrl+F", Global: true, Action: func() { a.findDialog().ShowFind() },
				Enabled: func() bool { return a.activeQueryPanel() != nil }},
			{Label: "Replace...", Action: func() { a.findDialog().ShowReplace() },
				Enabled: func() bool { return a.activeQueryPanel() != nil }},
			{Label: "Find Next", Shortcut: "F3", Action: func() { a.findNextInEditor(1) },
				Enabled: a.hasEditorSearch},
			{Label: "Find Previous", Shortcut: "Shift+F3", Action: func() { a.findNextInEditor(-1) },
				Enabled: a.hasEditorSearch},
			{Label: "Go to Line...", Shortcut: "Ctrl+G", Global: true, Action: func() { a.promptGoToLine() },
				Enabled: func() bool { return a.activeQueryPanel() != nil }},
			{Divider: true},
			{Label: "Format Document", Shortcut: "Alt+Shift+F", Global: true, Action: func() { a.formatActiveDocument() },
				Enabled: a.canFormatActiveDocument},
			{Divider: true},
			{Label: "Word Wrap", Shortcut: "Alt+Z", Global: true, Action: func() { a.toggleWordWrap() },
				Checked: func() bool { return a.wordWrap }},
		}},
		{Label: "View", Items: []controls.MenuItem{
			{Label: "Object Explorer", Action: func() { a.focusExplorer() }},
			{Label: "Object Explorer Details", Action: func() { a.showObjectExplorerDetails() }},
			{Label: "Next Panel", Shortcut: "Ctrl+Shift+Right", Global: true, Action: func() { a.nextPanel() },
				Enabled: func() bool { return a.panels.Count() > 1 }},
			{Label: "Prev Panel", Shortcut: "Ctrl+Shift+Left", Global: true, Action: func() { a.prevPanel() },
				Enabled: func() bool { return a.panels.Count() > 1 }},
			{Divider: true},
			{Label: "Group by Schema", Shortcut: "Alt+G", Global: true, Action: func() { a.toggleGroupBySchema() },
				Checked: func() bool { return a.groupBySchema }},
			{Divider: true},
			{Label: "Refresh", Shortcut: "F5", Action: func() { a.refreshSelected() },
				// Greyed while hidden: it would refresh a tree nobody sees.
				// Group by Schema stays live — a view setting its ✓ shows.
				Enabled: func() bool { return !a.explorerHidden() && a.explorer.Selected() != nil }},
		}},
		a.queryMenu(),
		{Label: "Tools", Items: []controls.MenuItem{
			{Label: "Replication Topology...", Action: a.showTopologyDashboard, Enabled: func() bool {
				for _, sc := range a.connections {
					if sc != nil && sc.IsOpen() {
						return true
					}
				}
				return false
			}},
			{Divider: true},
			{Label: "Activity Monitor", Action: a.showActivityMonitor, Enabled: a.activityMonitorEnabled},
			{Label: "Top Queries", Action: a.showTopQueries, Enabled: a.activityMonitorEnabled},
			{Label: "Server Log", Action: a.showServerLog, Enabled: a.activityMonitorEnabled},
			{Divider: true},
			{Label: "Background Tasks", Action: func() { a.tasksDialog().Show() }},
			{Divider: true},
			{Label: "Options", Action: func() { a.optionsDialog().Show() }},
		}},
		a.helpMenu(),
	}
}

// newMenuBar builds the menu bar over buildMenus, wired as buildUI uses it.
func (a *App) newMenuBar() *controls.MenuBar {
	mb := controls.NewMenuBar()
	mb.SetMenus(a.buildMenus())
	// Rebuilt on every open, as gossms's, so a submenu listing what is open
	// right now stays current. A Global shortcut rebuilds too.
	mb.OnBeforeOpen = func() { mb.SetMenus(a.buildMenus()) }
	mb.OnShortcutDisabled = a.reportDisabledShortcut
	return mb
}

// reportDisabledShortcut answers a Global item's key pressed while the item
// is greyed (MenuBar.OnShortcutDisabled): the status line says what the grey
// row would: "Save is not available", or the item's disabled note after its
// label. path[0] is the menu header, left out.
func (a *App) reportDisabledShortcut(path []string, note string) {
	labels := make([]string, 0, len(path))
	for _, l := range path[min(1, len(path)):] {
		labels = append(labels, strings.TrimSuffix(l, "..."))
	}
	what := strings.Join(labels, " > ")
	if note != "" {
		a.setStatus(what + ": " + note)
		return
	}
	a.setStatus(what + " is not available")
}

// helpMenu is the Help menu. Check for Updates is left out of a Microsoft
// Store install, whose updates the Store owns (Store policy 10.2,
// ~/go/gossms/docs/release/windows_store.md § 7; P15.2.5).
func (a *App) helpMenu() controls.Menu {
	items := []controls.MenuItem{
		{Label: "Help", Shortcut: "F1", Global: true, Action: func() { a.helpDialog().Show() }},
		{Label: "Key Diagnostics", Action: func() { a.keyDiagDialog().Show() }},
		{Divider: true},
	}
	if version.InstallChannel() != version.ChannelStore {
		items = append(items, controls.MenuItem{Label: "Check for Updates", Action: func() { a.checkForUpdates() }})
	}
	items = append(items, controls.MenuItem{Label: "About pgMS", Action: func() { a.showAbout() }})
	return controls.Menu{Label: "Help", Items: items}
}

// selectStatementAtCursor runs Query > Execute at Cursor on the active
// query panel's editor: it selects the statement for F5 to run.
func (a *App) selectStatementAtCursor() {
	a.withQueryPanel(func(qp *QueryPanel) { qp.selectStatementAtCursor() })
}

// undoTarget is a clipboard target with an undo history: editor.Editor and
// widgets.InputField.
type undoTarget interface {
	Undo()
	Redo()
	CanUndo() bool
	CanRedo() bool
}

// editorUndo and editorRedo act on whichever text Cut/Copy/Paste would act on
// (the query editor, a dialog's editor or field).
func (a *App) editorUndo() {
	if e, ok := a.activeClipboardTarget().(undoTarget); ok {
		e.Undo()
	}
}

func (a *App) editorRedo() {
	if e, ok := a.activeClipboardTarget().(undoTarget); ok {
		e.Redo()
	}
}

// showAbout displays the About pgMS properties dialog. pgmo's Commit/Built
// rows appear only when pgmo recorded them for this binary (pgmo/version): a
// plain semver dependency or a local `replace ... => ../pgmo` checkout carries
// no decodable commit info, so they stay omitted rather than show "unknown".
func (a *App) showAbout() {
	rows := []dialogs.PropertyRow{
		dialogs.PropertySection("Application"),
		{Key: "Name", Value: version.Name},
		{Key: "Description", Value: "PostgreSQL Management Studio TUI"},
		{Key: "Version", Value: version.Version},
		{Key: "Commit", Value: version.Commit},
		{Key: "Built", Value: version.Date},
		{Key: "Author", Value: "Radu Colceriu"},
		{Key: "Co-Author", Value: "Jovan Popovic"},
		{Key: "Repository", Value: "github.com/radix29/pgms"},

		dialogs.PropertySection("Contributors"),
		{Key: "Claudio Ferrari", Value: "https://github.com/cferr72"},

		dialogs.PropertySection("License"),
		{Key: "License", Value: version.License},
		{Key: "Copyright", Value: version.Copyright},
		{Key: "Source", Value: "https://github.com/radix29/pgms"},

		dialogs.PropertySection("Runtime"),
		{Key: "Platform", Value: version.Runtime()},
		{Key: "Go Version", Value: strings.TrimPrefix(runtime.Version(), "go")},

		dialogs.PropertySection("Components"),
		{Key: "DB Framework", Value: "github.com/radix29/pgmo " + pgmoversion.Version},
	}
	if pgmoversion.Commit != "unknown" {
		rows = append(rows, dialogs.PropertyRow{Key: "DB Framework Commit", Value: pgmoversion.Commit})
	}
	if pgmoversion.Date != "unknown" {
		rows = append(rows, dialogs.PropertyRow{Key: "DB Framework Built", Value: pgmoversion.Date})
	}
	rows = append(rows,
		dialogs.PropertyRow{Key: "TUI Library", Value: strings.TrimSpace("github.com/radix29/tuikit " + version.Dependency("github.com/radix29/tuikit"))},
		dialogs.PropertyRow{Key: "TUI Backend", Value: "github.com/gdamore/tcell/v3"},
	)
	// Sized to the whole list so the box doesn't open scrolled on a normal
	// terminal; the dialog clamps it on a small one.
	a.propsDialog().ShowPropertiesSized("About pgMS", rows, 82, len(rows)+7)
}
