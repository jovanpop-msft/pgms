# UI rules

Rules for `internal/tui` that the code doesn't make obvious — each is a bug
that shipped, in goSSMS or here. `ARCHITECTURE.md` has the reasoning behind
the mouse and async rules. The library-level form of the widget, dialog,
overlay and gesture rules is tuikit's `ARCHITECTURE.md` (`~/go/tuikit`), which
owns them.

## Inherited from goSSMS

**Every rule in goSSMS's `docs/ui-rules.md` (`~/go/gossms/docs/ui-rules.md`,
at the baseline in `CLAUDE.md`) applies to pgMS** wherever the same widget,
dialog or panel exists — its sections *Editor, widgets and grids*, *Dialogs
and the clipboard*, *Panels, toolbars and grid hosts* and *Mouse, overlays,
and async UI*. Read the relevant section there before writing the
corresponding pgMS code. When a rule is ported with its code, restate it here
in pgMS's terms and add a pointer to its test. Where a rule below says
otherwise, or a feature is listed as unported in `open-threads.md`, the pgMS
text wins: a gossms rule about it describes what to port, not what is here.

Rules that name a SQL Server feature (Agent, Always On, Query Store, Live
Query Statistics, Extended Events) apply to the pgMS feature that replaces it
(the SQL Server → PostgreSQL mapping is in `docs/decisions.md`) when the mechanism is the same.

## pgMS-specific

Added as code lands.

- **SQL's editing rules follow the panel's language** (`setLanguage`):
  completion, smart indent, Ctrl+/ and statement selection (Ctrl+Enter,
  triple-click, Execute at Cursor) are off in XML, JSON and text panels, and
  Ctrl+Enter is still consumed there. `sqledit.IndentRule(e)` adds nothing
  after a comment, literal or quoted identifier; a routine's body is code.
- **Dollar-quoted bodies are one token** to the Ctrl+Enter statement finder
  and the script splitter; the highlighter and completion look inside a
  routine's body (`sqltext/body.go` tells one from a string). All go through
  `internal/sqltext`; none lexes on its own. `sqledit.LineState` is the
  script's state: a line in a body is in a dollar quote.
- **A query tab's database is fixed by its connection.** Changing it
  reconnects the tab; the status bar shows the database from the session
  (`current_database()`), never from what the picker last asked for.
- **Transaction state is shown, not guessed**: the connection bar reads it from
  pgconn's `TxStatus` after each statement (`I`, `T`, `E`).
- **A query tab's connection bar is one persistent `controls.HeaderBar`**
  (gossms `b95c04e`): the database is its action, `sessionStrip` its
  `RightContent` (the transaction state, then the session cells). Give it
  presses through `pressHeader`, which also says why a greyed database is
  withheld. The strip measures itself: when the row is short the cells fold
  behind More before the state shortens to `TxStatus`' own words, and the
  Query menu has every control. Its cells are drawn `DrawOnGround`, not as
  toolbar chips: a selected chip has the active title's ground in Dark. Tests:
  `TestQueryConnectionHeader`, `TestSessionControlsShareTheHeaderRow`,
  `TestHeaderDatabaseClick`.

### Keys and the event loop

- **An app-wide key with a menu item is that item's `Global: true`**
  (`menu.go`, gossms `f915ccf`), not a `handleGlobalKey` case:
  `MenuBar.DispatchShortcut` runs it from the `Shortcut` text under the
  item's own `Enabled`, and a greyed item's key reports "<Label> is not
  available" (`reportDisabledShortcut`). `handleGlobalKey` keeps keys with no
  item (F10, Tab, Alt/Ctrl+digits) and keys that deliberately do more than
  their item (F5 asks the panel first, Ctrl+Q reports the quit). Add the key
  to F1 help too (`menu_shortcut_test.go`: `TestEveryMenuShortcutParses`,
  `TestEveryGlobalShortcutIsInHelp`, `TestGlobalShortcutFollowsItsGate`).
- **The event loop is tuikit's `loop.EventLoop`** (`App.eventLoop`, gossms
  `24b9517`): it drains `wake`, coalesces motion-only frames while more is
  queued, and draws. pgMS's own hook is the filter's first test — a drained
  callback that quit (`SaveOnSignal`) ends the dispatch before anything is
  routed or drawn on the finalized screen. The previous mouse mask is
  `a.events.LastButtons()`; tests dispatch through `App.handleEvent`.

### Dialogs

- **Options, Connection Profile and Filter Settings are
  `propsheet.FormDialog`s** (gossms `73bde4f`, `3fc45ef`): the dialog owns
  layout, focus ring, buttons, mouse capture and clipboard routing; fields,
  validation and saving stay here. Options opens on OK (`InitialButton`).
  Profile is two `FieldRow`s with a `Hint` row for a refusal, cleared by the
  name field's `OnChange` so typing, Cut and Paste agree. Filter rebuilds one
  `FieldsRow` per property with `Form.SetRows` on every showing;
  `DefaultButton` is OK, and a refused value takes the focus back through
  `FormDialog.FocusRow`. Its status line holds `filterHint` when there is no
  refusal. A new flat dialog starts from `FormDialog`, not
  `dialogs.FieldRing`. Tests: `profile_dialog_test.go`,
  `filter_dialog_test.go`, `options_dialog_test.go`.
- **Back Up, Restore and Back Up Globals are `propsheet.FormDialog`s whose
  other views replace the form in place** (gossms `daa66e5`, `ff03fe5`, `6b9d703`).
  Rows come from `backup_common.go` (`serverRow`, `pathRow`, `besideRow`,
  `fieldRows`); the status is `FormDialog.StatusFrame` (`formStatus`), wrapped into
  the `StatusRows` reserved for it. The form's rows and `StatusRows` fill an 80×24 terminal
  exactly: a new row must take one from the status or a blank. Choices are
  `BindDropDown` values: read `format()`/`contents()`, never a row index.
  A progress view is `ShowTaskProgress(dialogs.NewTaskProgress(…))`, called
  while the dialog is visible: FormDialog then owns its drawing, keys, mouse
  and Hide/Cancel/Close, retires the press that started the run, answers no
  clipboard target, and gives the form's footer back on `Hide`. The dialog
  supplies the header and `taskProgressMessage`, whose `done` closure reads
  the run's own result, not a dialog field a later showing resets. Input
  handlers pass everything to FormDialog, so the rules applied after it
  (`syncForm`, `applyRules`) return at once outside the form's mode.
  Restore's inspect view is still its own: `setMode` retires the form's input
  and a release still reaches `FormDialog.HandleMouse`. Tests: `backup_forms_test.go`, `dialog_common_test.go`.
- **Properties selection, filtering and action feedback are tuikit's**
  (gossms `e1cd025`, `8ed17f1`). A selected-record readout is
  `StaticBlock.BindGrid`; a filtered list is a `FilterGrid` over pointers or
  comparable values, never a `FilterIndex` with its own selected index. Its
  `Show` with `present` false must clear what depends on the selection: an
  edit left there would land on an item the page no longer lists. `Refresh`
  redraws cells only, so a `RevertFn` whose editors sit outside the grid also
  shows the selected item again (Server Settings). Restore a saved filter with
  `Filter.Edit` before `SetItems`: `SetValue` fills the box without narrowing
  the list. An immediate page button is `PropDialog.asyncStatusButton`
  (`StatusAction` text over the `GoOnce` latch); invalidation after a write
  comes before the showing guard, so closing the dialog cannot hide the write.
  Tests: `prop_selection_test.go`, `prop_dialog_action_test.go`,
  `prop_dialog_discard_test.go`.
- **Connect hosts its pages as Forms but keeps its own mouse router** (gossms
  `e83a909`): History, the pages and Custom Properties are not one Form.
  Authentication, SSL Mode, Service and Allowed Operations are
  `widgets.BindDropDown` values (`53b8431`): read `Selected()`, never map a
  row index, and do not set a bound dropdown's items directly.
- **Naming or deleting a saved connection refreshes what shows its profile**:
  `ConnectDialog.refreshConnectionTitles` rebuilds Object Explorer's roots and
  retitles Details without reloading it (gossms `4cbf700`).

- **A New dialog's pages take sheet rows only** (`propsheet.Text`, `Select`,
  `Check`, `ListEditor`…): `FieldRow`, `FieldsRow` and `Columns` carry no
  dirty tracking, so an edit in one would close without the discard prompt.
  They are for `FormDialog`. An ordered list's Move Up/Down is
  `propsheet.BindGridMove` (gossms `46da152`; `newItemList`), which also
  redraws a typed edit when there is nowhere to move. Static rows that follow
  a pick are one `StaticBlock`, so none keeps describing the last pick.
- **A Properties dialog that can change how the tree lists an object opens
  with `showReloading`**: Extension Properties' SET SCHEMA renames every
  member's node, and its menus went on acting on the old name.
  `TestPropertiesApplyReloadsTheFolderListingTheObject` has a row per dialog:
  the folders it reloads, or why none. One whose object stays put but whose
  owner or grants the node carries (`nodeData.Owner`, `Grants`: the menus'
  gate) opens with `showReloadingRights`: it reloads the one folder listing
  the object (`ReloadListing`: a partition's Partitions, not Tables), and only
  after an owner or grant change, since a reload folds what was open below.
  A page's load returns its apply through
  `gated` or one of its kin (`TestEveryWritablePropPageIsGated`).
- **A dropdown row's `OnChange` never gives that same row its items again,
  and keeps what it discards elsewhere** (gossms). It fires on every arrow key
  while the list is open, and `SetItems` closes the list. Browsing past an item
  is not choosing it: New Extension keeps each extension's version, and the
  schema while a control file fixes it, and puts them back with `Edit`
  (`SetSelected` would clear the dirty state). Test:
  `TestNewExtensionBrowsingKeepsTheChoices`.
- **A dialog showing one thing to copy is a copy-only clipboard host**
  (gossms `59d311f`, `DeviceCodeDialog`): Ctrl+C and a right-click's Copy take
  it wherever the focus is; `Cut` returns "" and no message repeats the code.

### Panels

- **One line between frames, never two or three** (gossms `dbcbd7c`,
  `856b76f`, `8547c18`). The panels share one frame (tuikit
  `PanelManager.SetFramed`), and
  Object Explorer's frame and theirs share the splitter bar as one border
  (`newVerticalSplitter`, `Splitter.SetJoinedFrames`), drawn after both
  frames so it joins their lines. Its ends are the focused frame's corners
  (`Splitter.SetActiveSide`): a focused `┬` would colour the other's border. The explorer's scrollbar is inset
  (`TreeView.SetInsetScrollbar`): a press on the bar is a resize. A grid
  flush against the frame calls `SetFrameEdges` for each side touching it
  and `SetFrameBottom` when a frame or splitter line is the next row down
  (not over the Details chart strip, which opens with a text bar); an
  editor there calls `Editor.SetFrameEdges` the same way. A new panel grid,
  editor or viewport does the same. Property
  sheets need nothing: tuikit's `PropertySheet` frames its forms. Test:
  `TestWorkspaceFrameTracksLayoutAndFocus`.
  Query results and Details read the palette's `ShowGridLeadingSeparator`/
  `ShowGridTrailingSeparator` at draw time (MC Retro hides both), so a theme
  change applies live; the Details leading bar still yields to `SetFrameEdges`.
- **A panel's title row comes from tuikit `layout.TitleFrame`** (gossms
  `f3a2af3`). The frame reserves the row, gives the body the rect below it
  (never a negative height) and clips the body's content draw; overlays draw
  after it, unclipped. A plain title uses the frame's title bar and
  `SetActive` (a child with `Focus(bool)` gets it too); a connection title
  with data or the ⟳ action passes a persistent `controls.HeaderBar`
  (`newRefreshHeader`, refreshed by `setRefreshHeader`) to `SetHeader`. The
  header owns the ⟳ click: route presses through
  `TitleFrame.HandleHeaderMouse`, never hit-test the button yourself. A panel
  that sometimes has no title row (an embedded Details browser) calls
  `SetTitleRow`. Do not hand-roll the title with `DrawTitleBar`, a `rect`
  field and `y+1`/`h-1` in `SetBounds`. A sectional report puts its title
  row in its `ReportRegions` tree instead: Top Queries' `HeaderBar` names the
  ranking above its two tool rows, lit as its tab is (gossms `b411c64`). Tests: `panel_frame_test.go`.
- **A composite Details pane is tuikit's Form, TabGroup and FocusGroup**
  (gossms `e486ee4`, `8953d7e`, `092b3de`). The object's folders are tabs
  over one embedded `DetailBrowser` (`SharedContent`); the owner's rows are
  the tabs, its own grid has no bounds. Change folder with
  `tabs.SetActiveIndex`, focus with `focusGroup.Select`, and re-run
  `layout` after a splitter move: `layoutDetailTabs` keeps what the user
  chose apart from what the height allows. The metrics are a form with
  `SetPane(true)`, whose rows Tab walks before the folder list;
  `ContentFocusOnly` keeps the strip out of the focus ring, and it hides on
  a body under seven rows. Drawing and resizing never load data. Folder listings cache in the owner's
  `childCache` under `embeddedFolders`, so they outlive the pane: every
  path that drops an object's entry drops its folders' (`Invalidate`,
  `Forget`, `PurgeConn`). A role's General page is a Form too: use
  `setPageStatus`, as `group.Grid(0)` is nil. Tests:
  `detail_browser_table_pane_test.go`, `detail_browser_roles_test.go`.
- **An empty Used by is a note, never an empty list** (`usedByNone`,
  `usedByBuiltin`; gossms hides the tab instead): `pg_depend` holds nothing
  of what a PL/pgSQL or string-bodied function reads, so an empty list would
  read as "safe to drop". The grid's status line says the same under any
  list (`detailResult.note`). A folder holding only a note stays
  `detailsStale`, so a drill from a row Details has read since reads the
  tree again. Any write pgMS makes reads the lists again (`reloadUsedBy`,
  from `ReloadFolders` and `PropDialog.saved`): a new write path goes through
  one of them. Tests: `explorer_dependencies_test.go`.
- **What waits on the server must check it is still wanted when it lands**
  (gossms `688a309`, `5b38094`, `7fa6e0a`, `cc9674c`, `8a3071a`). A pending
  Details drill is dropped on a focus change, an opened overlay, a moved
  cursor, replaced rows (`rowRevision`) or a collapse above it; Move to
  Schema's list (`schemaMoveRun`) on any new key, press or selection; a row
  Delete once its rows changed (`confirmDeleteObjectsWhen`); a filter on a
  retired folder is refused. Tests: `detail_browser_lifecycle_test.go`,
  `explorer_ownership_test.go`.
- **A Details result cut short is shown, never cached** (gossms `c59fbb7`,
  `b3b4501`): a loader that turns a failed read into N/A sets `uncacheable`
  through `summaryRetryable`, passing each error by itself. A lasting
  refusal is the answer and is cached.
- **A Details record's slow figures are written into the rows on screen**
  (`postUsage`, a database's size and strip), never by a second
  `applyResult`: that would close an open cell menu and move the cursor. The
  strip shrinks the grid, so the cursor is scrolled back into view.
- **A node press is read before the tree acts on it** (gossms `e1059aa`):
  collapsing can scroll another row under the pointer, and the drag must
  arm what was pressed. A key, or any overlay, ends a drag; a release under an
  open menu or popup reaches the layers below as `core.ReleaseNowhere`.
- **Tree style is projected, never stored** (gossms `30e0c2b`, `9c4c5a4`).
  `ObjectExplorer.row` adds the lines style's `/ ` root and `/Folder`
  decorations and drops icons per icon style; `explorerNode.label` stays
  what `sameObject` and the SQL see. A change goes through `rebuild`
  (`RebuildWithConnectedBranches`), which switches the prefix mode and the
  rows together. Object Explorer and the plan Tree tab share
  `core.AppendTreePrefix`, not input policies. Test:
  `explorer_tree_style_test.go`.
- **Panel popups are drawn after the frames are joined** (gossms
  `f47631a`, tuikit `89b448a`). A panel with floating children (a grid's
  cell menu or Show Value, a plan view's, the editor's completion)
  implements `layout.LayeredPanel`: `DrawContent` draws only content,
  `DrawOverlay` the popups, and the standalone `Draw` calls both. The
  composite Details pane draws its child the same way. `App.draw` draws
  `panels.DrawContent`, the explorer splitter, then `panels.DrawOverlay`,
  once, before the menus. Never repaint a popup to repair frame damage:
  Show Value dims its backdrop, so a second draw darkens it twice. An open
  panel popup takes every key, F5 included, even while Object Explorer keeps
  the focus. Tests: `TestPanelValuePopupComposesAfterWorkspaceFrames`,
  `TestPanelPopupOwnsKeysAboveExplorerFocus`.
- **Activity Monitor hosts its tabs as pages of one `TabGroup`** (gossms
  `e87fac0`, `tabBar`): the process tabs are their own `amProcTab` pages,
  the dashboards `charts.ChartCanvas`es (`canvasFor`, gossms `ae1060d`)
  owning render cache, plot hits, viewport, scrollbars and canvas input; the
  panel supplies size, `amCanvasKey`, renderer and the pin. Everything a
  render reads is in that key. The rate cells are a `ChoiceSelector` (gossms
  `20534d0`): refreshed before the row is laid out in `DrawContent`, retired
  on leaving the tab or panel, never by a draw.
  The group owns page geometry, focus, overlays, the tool row, the header's
  [⟳] and gesture cancellation (on a tab switch, a resize, a grid's new
  rows: `OnSourceChanging` → `CancelPageInput`). Tab cycles whole pages
  (no separate strip stop; a strip press focuses the content). Do not add a
  second tab or content router beside it. Tests:
  `activity_monitor_tabs_test.go`. A grid's hover previews
  (`SetCellTooltips` on every grid tab, gated per column by
  `CanShowCellTooltip` on Processes: its query alone) need no clearing on a tab switch: hiding a page re-bounds and
  unfocuses its grid, which drops its preview.
- **History and Sample are native chart compositions** (gossms `7a06dca`,
  `d969391`): their groups are declared through `containers.ChartSections`.
  Metric order, scales and sample times live in `internal/tui/dashboard`;
  never compute section offsets, panel rects or plot hits there.
- **A multi-grid panel is a `containers.ReportRegions`** (gossms's Plan
  Compare, Query Store and AG dashboard; here Plan Compare, Top Queries and
  Replication Dashboard, `initRegions`). The regions own placement, focus,
  Tab, popups, the gesture, releases and the clipboard target; the panel adds
  its own keys through `BeforeKey` and `Wrap = app.explorerHidden`. Do not
  add a zone enum, a focus field or a grid lookup beside it: ask
  `regions.Selected()`. A section too short for a data row is hidden by its
  `TitleMinRows`. `FocusedClipboardTarget` answers with the regions' grid:
  App swallows Ctrl+C, so a nil there leaves the key dead. Tests:
  `panel_regions_test.go`.
- **The Server Log viewer is a `containers.GridDetailView`** (gossms
  `46da152`, `newViewerPanel`): it owns the toolbar, grid, details pane,
  splitter and filter field, their focus, Tab and Shift+Tab, gestures and
  releases, and resets the details scroll on a selection; the panel adds its
  keys around it. Setters are silent: a programmatic row change resets
  `Details.Scroll` itself. `ReserveField` keeps the filter while buttons fold
  into More. Tests: `log_viewer_panel_test.go`.
- **A multi-choice menu is a `containers.ChecklistSelector`** (gossms
  `4152edc`; Select Files...): `ChecklistStaged` ticks a draft seeded on each
  showing, and only its last entry commits. It opens at `ToolRow.MenuAnchor`
  through its own `Show`, the one exception to `ShowMenu`.
- **A panel whose views share one rect is a `containers.Panes`**
  (Topology, `topology_panes.go`): each view is a stop whose `Bounds` is
  empty while hidden, which keeps it out of the focus and the hit test but
  not out of the releases. Chrome goes between `Intercept` and `Dispatch`,
  and a press it consumed is `Claim`ed, or its held repeats press the view it
  just opened. Tests: `topology_input_test.go`. A field opened over the
  footer is one more stop, with bounds only while it is open
  (`topology_filter.go`).
- **An asynchronous reading waits for the gesture and any popup to end**
  (gossms `91a6135`, `3ae4024`): `ReplicationDashboard.apply` asks
  `regions.InteractionBusy()`, `TopologyDashboard.receive` `panes.Held()` and
  `OverlayActive()`, `LogViewer.receiveFollow` its `held` flag and
  `OverlayActive()`; the event that ends them installs it. A reading landing
  while Topology's grid lists the servers to choose is stored, not shown
  (`refreshTopologyRows`, `topology_collection_test.go`). A grid's new rows
  end a splitter drag and close its cell menu and Show Value.
- **A toolbar selector is a `containers.ChoiceSelector`** (gossms
  `20534d0`; `top_queries_panel_choices.go`, Activity Monitor's rates): bound
  to a value, not an index, rebuilt with `Button` before each draw, and
  invalidated when the panel is left or closed so an open menu chooses
  nothing after it.
- **Grids sort natively** (tuikit `SetView`/`SetSortedView`, gossms
  `e87fac0`, `538d479`). The grid owns the header toggle, the cell menu's
  Sort items (before the host's `OnMenuItems`) and the permutation; the
  host keeps what is its own. Details: the per-node order (`OnSortChanged`
  into `sorts`), the rows' objects in the loader's order, read through
  `rowObject` (`SourceRow`) — never index `rowObjs` by grid row — and
  `CanSort` withholding the sort while a Refresh's old rows wait; a Refresh
  keeps the cursor on its row by `RowKey`: a list without row objects needs
  its identifying columns named in `detailRowIDOf`, unless the first cell is
  unique, and never a column a reload may change. Results: typed comparison through
  `OnSortRequest` (`setResultSort`), large sets off the UI goroutine, a tab's
  order cached per result (`SetSortedView`, `ApplySort`, `SetPendingSort`).
- **A grid showing no data row claims no key** (gossms `f47631a`). Its
  selected row is hidden; Enter, an arrow or Ctrl+Space would act on what
  the user cannot see (Details: `refusesHiddenRowKey`; a composite's folder
  tabs do not page while their strip is hidden). When its `/..` row still shows, that row
  takes the focus (`focusParentKeepingCursor`) and Enter there opens the
  parent. An open popup still takes its keys.
- **A context menu opened from the keyboard starts on its first item**;
  one opened by a right-click starts on nothing, the pointer choosing. A
  grid's cell menu (Ctrl+Space, Shift+F10, the Menu key) does it in tuikit
  (T10, T11); the Object
  Explorer's Shift+F10, Menu key and Ctrl+Space in `ObjectExplorer.HandleKey`
  (`hoverFirstItem`, the tree's opener being shared with the right-click).
  A new keyboard opener follows suit.
- **A palette role is drawn through its helper, on the thing it names**
  (gossms `da2c5ca`): Classic and Norton split roles the other themes draw
  alike, so a mistake shows only there. A right-click menu calls
  `ContextMenu.MarkContext()` after `Show`; drop-downs, choice lists and a
  panel editor's own clipboard menu stay unmarked, so the dialog and log
  filter callers of `showClipboardMenu` mark it themselves. A form inside a
  panel calls `SetPane(true)`; the bar between two panes of one document
  `SetInner(true)`; a hand-drawn scrollbar uses `StyleScrollThumb`, a view
  with no panel ground `StyleContent`, a heading of our own
  `StyleTitleWeight`. `StyleActiveBorder` is a window frame's: a selected
  tile takes only its foreground. Iterate all six palettes in a style test.
  Tests: `theme_roles_test.go`, `TestPlanDrawsInTheHostRoles`.
- **Midnight Commander's look in Details is the palette's, never a theme
  name check** (gossms `8032d32`, `a894673`). `GridShowParentRow` draws
  `/..` for a grid with `OnParentClick` (Details' top grid only: a
  composite's folder list sets it nil); `GridFolderPrefix` prefixes a fixed
  folder's name and `GridItemText` colours every other row
  (`detailRowSource`). Decoration is display-only: sorting, copying, Show
  Value and the rows' objects read the loader's cells. A key or a press
  elsewhere between two clicks on `/..` resets the pair
  (`ResetParentClickPair`); a press on an inert `/..` (a server root's)
  leaves the focus on the tree. A test that
  drives a grid's keys gives it a visible size first — a panel added to an
  unlaid-out manager is 0×0.
- **A grid too short for a data row but showing `/..` owns its keys**
  (tuikit's parent-only handling, gossms `845b3c9`): it focuses `/..`
  keeping the data cursor, Enter opens the parent, other keys change
  nothing. Details only refuses keys when no `/..` row shows either
  (`refusesHiddenRowKey`); it never moves the grid's focus itself
  (`TestDetailsParentOnlyGridTakesEnterToTheParent`).
- **tuikit resolves a grid's Copy, not the App** (gossms `113b234`, DG02):
  `copySelection` goes through `core.ClipboardCopyText` and Edit > Copy's
  gate through `core.ClipboardCanCopy`. A DataGrid copies its viewer's
  selection, else its cell, block or marked rows; an empty cell copies "",
  an empty grid nothing; a password field still refuses
  (`clipboard_native_test.go`). Which widget is the target stays the
  host's: Details names its grid only while the viewer is open (as gossms).
- **The clipboard has no target in a panel while Object Explorer has the
  focus**, unless the panel's popup is open and owns the keyboard:
  `activeClipboardTarget` asks before naming one, or Ctrl+X in the tree cuts
  the query's line (W100, `TestClipboardActsOnlyOnTheFocusedSide`).
- **A right-click clipboard menu acts on its own field or on nothing**
  (gossms `8a3071a`): each action of `showClipboardMenu` first checks that
  the field, and in a property sheet the row, is still the target. A script
  landing in a new query under the open menu lost its first line to Cut
  (W102). An owner that drops a field it opened the menu on calls
  `clearClipboardMenu`, as Details does for its definition
  (`clipboard_menu_test.go`).
- **Ctrl+Insert, Shift+Delete and Shift+Insert are Ctrl+C/X/V** (gossms
  `e7d8b25`), handled beside them in `App.handleKey`, on exactly those
  modifiers. Shift+Delete with nothing selected stays a plain Delete.
- **Copy and Cut with nothing selected take the editor's current line**
  (gossms `74eda3f`): `lineClipboardTarget`, through
  `core.ClipboardLineTarget`. The right-click menu does not: the click leaves
  the caret where it was. Edit's items use the target's `CanCut`, `CanPaste`,
  `CanUndo` and `CanRedo`, so each is grey while it would do nothing.
- **An edited `InputField` owns Ctrl+Z**, also once its history is used up, so
  one press too many can't revert a Properties page; an unedited one still
  leaves the key to Revert.
- **Read the editor's selection with `SelectionText` unless it is being
  copied**: `SelectedText` marks a column copy for Paste.
- **A toolbar menu opens through `ToolRow.ShowMenu`**, never
  `MenuAnchor` + `contextMenu.Show` (gossms `431b8cf`). A cell whose action
  or gate changes in place (Activity Monitor Pause ↔ Retry, Server Log
  Rotate) sets a `ToolCell.ID`, so an open More menu acts on the live cell
  and shows its live reason; a key doing a cell's job runs it with `RunID`
  and shares its gate (`p`, `+`/`-`; `toolbar_menus_test.go`). A cell whose
  command or target can change without a click (a toggle, an action on the
  selected row) sets `ToolCell.ID` or `LiveID`, or a stale click or open More
  item runs the replacement (gossms `5faaeb9`; `TopQueriesPanel.actID`).
- **A query window's connection belongs to its attempt until delivered**
  (gossms `3dbb39e`, `8a3071a`): `QueryPanel.connectRun` drops a queued
  result once a newer dial or `Close` superseded it, or its context (the
  source connection's) ended. Sample `ctx.Err()` before `Done`, which
  cancels the context itself.
- **A deferred action opens no prompt over newer UI** (gossms `31516bc`):
  one that would ask something checks first that its panel is still active
  and focused with no overlay open (`executeGenerated` under Results To
  File). A run that asks nothing goes ahead in the background.

### Menu row and footer

- **The menu row is one native `MenuBar` hosting the `Toolbar`**
  (`SetToolbar`, gossms `a2a8c80`): it owns their geometry, drawing, F10,
  hover and input. `App` passes its own press verdict
  (`HandleMouseWithFresh`; `false` for held input, off the row too), never
  the plain `HandleMouse`, and the same to the context menu; `DropWithHeld`
  keeps a held press's wheel ticks from an overlay it opened.
- **Hover hints are the lowest overlay**: `App.draw` draws the toolbar's and
  Object Explorer's only while no menu, popup or dialog is open. Tests:
  `app_menu_row_test.go`.
- **The footer is ten fixed buttons, Midnight Commander's function-key bar**
  (gossms `a048389`, `ae7c604`, `10f5be3`, `12a99d6`, `b8b09e4`;
  `status_menu.go`). Help is always 1 and Quit always 10; the focused pane's
  actions fill the slots between, the rest blank buttons that do nothing,
  sharing the width equally (`ToolRow.Uniform`). Labels are CamelCase with no
  spaces or dots; each lists shorter forms (`statusAction.abbreviated`), the
  last at most four columns, passed as the cell's `Shorts`:
  `ToolRow.LayoutCompact` steps the labels down (gossms `bdcb655`; keep no
  fitting code here) before giving up on the slots. Only then does the row pack, blank slots
  dropped but numbers kept (a packed row still ends `10Quit`), and only then
  does the remaining suffix go behind More, by full label. Alt+1..9 and Alt+0
  press them; a panel's open menu takes Alt+digit first. Footer buttons are
  not Tab stops. Tests: `status_menu_test.go`.
- **Every footer button is an existing command behind its existing gate**,
  asked again when the click lands, and only while the context it was drawn
  for (focus, panel, selection, Details row) still holds: a More menu opened
  over one selection must not run its Properties on the next.
- **Action order is stable.** Explorer: Connect, Disconnect, Refresh, then
  Properties where the node has a sheet; Details: Enter, Up (not at a server
  root), Refresh, Properties of the row's object (none for a multi-row
  selection); then ObjectExplorerDetails (Explorer visible, Details not shown)
  or ObjectExplorer (Explorer hidden), and Quit. gossms's NewQuery and Monitor
  take their slots when P9 and P11 bring them, moving the later numbers up as
  gossms numbers them.
- **Details Enter opens the selected row's child**, as double-click does
  (`DetailBrowser.OnRowEnter`, after the grid declines Enter); footer 2Enter
  is the same action.
- **Object Explorer hides its selection while unfocused**
  (`SetHideInactiveSelection`): the highlight marks where the keys and the
  footer's actions go.
- **Object Explorer database marks.** The active query tab's database is drawn
  current (`TreeNode.Emphasis`); the database the selection is on or inside is
  bold (`TreeNode.Bold`, colours kept), visible while the tree is unfocused.
  Both are synced after each event (`syncActiveDatabase`), never in Draw.
- **Query results are one persistent `TabGroup`** (gossms `a7538d2`):
  result pages borrow the shared grid or Results To Text editor; Messages
  and the Execution Plan are children of their own. `tabs.ActiveIndex()`
  is the only selection — no `activeTab` mirror; rebuild the pages through
  `bindResultTabs` whenever the result, plan or mode changes. The group
  owns the strip, child geometry, input, overlays and clipboard target;
  grid pages hide its footer (the grid draws its own status row).
  `ContentFocusOnly` keeps the editor/results ring the panel's: a strip
  click switches the tab without taking focus, a content click focuses;
  Ctrl+PgUp/PgDn go through `HandleNavigation` from either half. Release
  events reach the group, not each child, so a hidden page sees none.
- **The plan viewer is gossms's TabGroup PlanView** (gossms `8579388`,
  `eaa05f4`, `c2a9eca`, `7c815d9`, `cda64db`; its rule "Execution Plan hosts
  its inner pages in one native TabGroup" applies). Pages Plan / Tree /
  JSON / Text / Summary: Plan and Tree share one operator child (canvas +
  vertical Splitter + Node Properties `propsheet.Form`, Enter in, Escape
  out, `[x]` hides it); JSON and Text are the actual read-only editors;
  Summary is the actual DataGrid, sorted by its header. No letter or digit
  keys: the toolbar (Properties [+], Find Nodes [+], Next Warning, Open
  Source Plan in New Panel) and the strip are the commands. Properties and
  Find are disabled without a plan tree; the open Find row takes its selected
  tool's ground at draw time (gossms `57507db`). The Tree reveals nothing
  while its pane has zero height, or it reopens scrolled (`08ffb2e`). Node Properties lists
  explain's derived figures, then every key EXPLAIN reported under one
  "EXPLAIN properties" section — gossms's Additional XML attributes,
  without an alias merge (the raw keys are what psql shows). Summary's
  actual columns (rows, own time, row estimate) appear only on an analyzed
  plan, own time only on a timed one. Shares are of time on a timed plan:
  `nodeShare` memoizes the statement's time total, never `TimeShare` per
  row. The UI says node, PostgreSQL's word, where gossms says operator.
- **The framed PanelManager's `Focused()` is the only root focus bit**
  (gossms `6047c02`): true, the panels have the keyboard; false, Object
  Explorer. App keeps no mirror field. Only `focusPanels`
  (`explorer.Focus(false)`, then `panels.Focus(true)`) and `focusExplorer`
  (`explorer.Focus(true)`, `panels.Focus(false)`, then `showExplorer`)
  change it; the manager activates a newly selected panel with it, so
  Next/Prev/Ctrl+digit need no resync. Deferred checks snapshot it as a
  bool (`statusContext.panelsFocused`). Test fixtures use the framed
  manager (`newTestApp`). The Ctrl+Tab cycle's inner stops are the Query
  panel's (`enterCtrlCycle`, `stepCtrlCycle`).
- **Tab routing keeps panel overlays ahead of the main focus ring**
  (gossms `a048389`, `2b5ebf9`). Tab and Shift+Tab (KeyTab+Shift or
  Backtab) enter a panel with several stops through `core.FocusEntrant` —
  its first stop or its last — and return to Explorer at the opposite
  boundary: Details (a role's tabs at strip/page; parts the size leaves
  undrawn are skipped, `objectDetailPane.focus`'s `FocusStop.Available`),
  Plan Compare, Top Queries and Replication. A new multi-stop panel
  implements `FocusEntry` and joins the assertions in
  `panel_focus_entry_test.go`. A hidden Explorer stays skipped (the panel's
  ring wraps), the SQL editor keeps indent/dedent, and an open panel menu
  takes even Ctrl+Tab.
- **Below 20x5 the frame is only a resize hint** (`App.screenTooSmall`,
  `undersizeHint`), saying when a dialog is waiting. Keys other than Escape
  and Ctrl+Q do nothing and the clipboard has no target; Escape still
  reaches the dialog, menu or context menu nobody can see. A mouse press
  held across the shrink is swallowed to its release
  (`App.discardMouseGesture`), so it cannot land on what reappears.
