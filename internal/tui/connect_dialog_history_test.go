package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/dialogs"
)

// Ported from gossms's connect_dialog_history_test.go at ebedb8c: the pane
// modes, the hosted pages and their focus, the string tab's mouse.

// screenRow is row y of s between columns x0 and x1.
func screenRow(s tcell.Screen, y, x0, x1 int) string {
	var b strings.Builder
	for x := x0; x < x1; x++ {
		str, _, _ := s.Get(x, y)
		b.WriteString(str)
	}
	return b.String()
}

func TestConnectDialogNarrowTerminalDropsTheHistoryPane(t *testing.T) {
	a, d := newConnectApp(t, config.Connection{Host: "ubusql1", User: "u"})
	scr := screenOf(a)
	scr.SetSize(80, 30)
	d.Show()
	defer d.Hide()
	d.layoutFields()

	if d.twoPane {
		t.Fatalf("an 80-column terminal still drew the History pane")
	}
	if i := dialogs.IndexOfFocusable(d.focusable, d.history); i >= 0 {
		t.Errorf("the History pane is in the focus ring at %d in one-pane mode", i)
	}
	if got := d.Rect().W; got > 80 {
		t.Errorf("dialog width = %d on an 80-column terminal", got)
	}
	if d.focusable[0] != focusable(d.tabs) || d.focusedWidget() != focusable(d.fHost) {
		t.Errorf("focus = %T, want the hosted Host field", d.focusedWidget())
	}

	// Widening brings it back, on the resize the host reports.
	scr.SetSize(140, 30)
	d.Relayout()
	d.layoutFields()
	if !d.twoPane {
		t.Fatalf("widening the terminal did not bring the History pane back")
	}
	if dialogs.IndexOfFocusable(d.focusable, d.history) < 0 {
		t.Errorf("the History pane is drawn but not in the focus ring")
	}
}

// Tab must never land on a control the hidden tab owns. The Custom Properties
// editor is on both tabs and stays reachable from either.
func TestConnectDialogTabRingHoldsOnlyTheVisibleTab(t *testing.T) {
	d := twoPaneConnectDialog(t)

	visit := func() map[focusable]bool {
		seen := make(map[focusable]bool)
		for range len(d.properties.Rows()) + len(d.focusable) + 1 {
			seen[d.focusedWidget()] = true
			d.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		}
		return seen
	}
	d.focusWidget(d.fHost)
	seen := visit()
	for _, w := range []focusable{d.fHost, d.ddAuth, d.fPassword, d.ddService, d.fExtraProps} {
		if !seen[w] {
			t.Errorf("%T is not reachable on the Connection Properties tab", w)
		}
	}
	if seen[d.fConnStr] {
		t.Error("the connection-string editor is reachable from the properties tab")
	}

	d.focusWidget(d.fConnStr)
	seen = visit()
	if !seen[d.fConnStr] {
		t.Error("the connection-string editor is not reachable on its own tab")
	}
	if !seen[d.fExtraProps] {
		t.Error("the Custom Properties editor is on both tabs but not in the ring")
	}
	for _, w := range []focusable{d.fHost, d.ddAuth, d.fPassword, d.cbRemember, d.ddSSLMode} {
		if seen[w] {
			t.Errorf("%T (properties tab) is reachable from the connection-string tab", w)
		}
	}

	// Every step of a full cycle stays inside the ring, whose last stop is the
	// button row at len(focusable).
	for range len(d.focusable) + 2 {
		d.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		if d.focusIdx < 0 || d.focusIdx > len(d.focusable) {
			t.Fatalf("Tab left focusIdx = %d, ring of %d", d.focusIdx, len(d.focusable))
		}
	}
}

// Clicking a tab switches the pane, and the columns hit-tested are the ones
// drawn — TabGroup supplies both.
func TestConnectDialogTabBarClickSwitchesPanes(t *testing.T) {
	d := twoPaneConnectDialog(t)
	segs := d.tabs.Segments()
	if len(segs) != len(connectTabLabels) {
		t.Fatalf("laid out %d tabs, want %d — the pane is too narrow for both", len(segs), len(connectTabLabels))
	}
	click := func(i int) {
		d.HandleMouse(tcell.NewEventMouse(segs[i][0].X+1, d.tabs.Rects().Tabs.Y, tcell.Button1, tcell.ModNone))
		d.HandleMouse(tcell.NewEventMouse(segs[i][0].X+1, d.tabs.Rects().Tabs.Y, tcell.ButtonNone, tcell.ModNone))
	}
	click(1)
	if d.tab() != connectTabString {
		t.Errorf("clicking %q left the tab at %d", connectTabLabels[1], d.tab())
	}
	// Leaving with an unparseable string keeps the tab, with the reason shown.
	d.fConnStr.SetText("host='unterminated")
	click(0)
	if d.tab() != connectTabString || d.connStrErr == "" {
		t.Errorf("a bad string: tab %d, error %q; want the string tab kept, with the error", d.tab(), d.connStrErr)
	}
	d.fConnStr.SetText("host=db7")
	click(0)
	if d.tab() != connectTabProperties || d.fHost.Value() != "db7" || d.connStrErr != "" {
		t.Errorf("clicking %q: tab %d, host %q, error %q", connectTabLabels[0], d.tab(), d.fHost.Value(), d.connStrErr)
	}
}

// The dialog's own geometry must fit what it lays out: every field row, the
// tab bar and the Custom Properties section sit above the separator, and the
// widest label is exactly connectLabelWidth.
func TestConnectDialogRowsFitAboveTheButtonRow(t *testing.T) {
	d := twoPaneConnectDialog(t)
	bottom := d.ButtonRowY() - 2
	rows := map[string]int{
		"tab bar":           d.tabs.Rects().Tabs.Y,
		"Authentication":    d.ddAuth.Bounds().Y,
		"Service":           d.ddService.Bounds().Y,
		"Custom Properties": d.extraPropsLabelY,
	}
	for name, y := range rows {
		if y < d.InnerRect().Y || y > bottom {
			t.Errorf("%s is drawn at row %d, outside the content band %d..%d",
				name, y, d.InnerRect().Y, bottom)
		}
	}
	if d.ddService.Bounds().Y >= d.extraPropsLabelY-1 {
		t.Errorf("the last field row (%d) collides with the Custom Properties section (%d)",
			d.ddService.Bounds().Y, d.extraPropsLabelY)
	}
	if got := core.DisplayWidth(d.fScope.Label()); got != connectLabelWidth {
		t.Errorf("the widest label is %d columns, want exactly %d", got, connectLabelWidth)
	}
}

// The string tab keeps a mouse selection: every click or drag motion runs a
// focus change, which must not rebuild the text under the drag.
func TestConnectDialogStringKeepsAMouseSelection(t *testing.T) {
	d := twoPaneConnectDialog(t)
	d.fHost.SetValue("myhost")
	d.refreshConnStr()
	d.setTab(connectTabString)
	d.Draw(d.app.screen)
	r := d.fConnStr.Bounds()
	mouse := func(x, y int, b tcell.ButtonMask) {
		d.HandleMouse(tcell.NewEventMouse(x, y, b, tcell.ModNone))
	}
	mouse(r.X, r.Y, tcell.Button1)
	mouse(r.X+5, r.Y, tcell.Button1)
	mouse(r.X+11, r.Y, tcell.Button1)
	mouse(r.X+11, r.Y, tcell.ButtonNone)
	if got, want := d.fConnStr.SelectedText(), "host=myhost"; got != want {
		t.Errorf("dragged selection = %q, want %q", got, want)
	}
	if d.focusedWidget() != focusable(d.fConnStr) {
		t.Errorf("focus = %T, want the connection string", d.focusedWidget())
	}
}

// A right-click in the string focuses it and opens its menu, whose Copy needs
// a selection and whose Copy Connection String takes the whole text.
func TestConnectDialogStringRightClickMenu(t *testing.T) {
	d := twoPaneConnectDialog(t)
	d.fHost.SetValue("myhost")
	d.refreshConnStr()
	d.setTab(connectTabString)
	d.Draw(d.app.screen)
	r := d.fConnStr.Bounds()
	d.HandleMouse(tcell.NewEventMouse(r.X+2, r.Y, tcell.Button2, tcell.ModNone))
	d.HandleMouse(tcell.NewEventMouse(r.X+2, r.Y, tcell.ButtonNone, tcell.ModNone))

	if !d.app.contextMenu.OverlayActive() {
		t.Fatal("right-click in the string opened no menu")
	}
	if d.focusedWidget() != focusable(d.fConnStr) {
		t.Errorf("focus = %T, want the connection string", d.focusedWidget())
	}
	enabled := map[string]bool{}
	var labels []string
	for _, it := range d.app.contextMenu.Items() {
		enabled[it.Label] = it.Enabled == nil || it.Enabled()
		labels = append(labels, it.Label)
	}
	if enabled["Copy"] {
		t.Error("Copy is enabled with nothing selected")
	}
	if !enabled["Copy Connection String"] || !enabled["Select All"] || !slices.Contains(labels, "Paste") {
		t.Errorf("menu %v enablement %v, want Paste, Copy Connection String and Select All", labels, enabled)
	}
	d.fConnStr.SelectAll()
	for _, it := range d.app.contextMenu.Items() {
		if it.Label == "Copy" && !it.Enabled() {
			t.Error("Copy is disabled with the string selected")
		}
	}
}

// A click that closes an open list does not capture the next field click.
func TestConnectDeclinedOverlayDoesNotCaptureNextFieldClick(t *testing.T) {
	d := twoPaneConnectDialog(t, config.Connection{Host: "saved", User: "fixture"})
	d.focusWidget(d.ddSSLMode)
	d.HandleKey(tcell.NewEventKey(tcell.KeyF4, "", 0))
	if !d.tabs.OverlayActive() {
		t.Fatal("fixture did not open the SSL Mode list")
	}
	click := func(x, y int) {
		d.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, 0))
		d.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, 0))
	}
	history := d.history.Bounds()
	click(history.X+1, history.Y)
	if d.tabs.OverlayActive() || d.focusedWidget() != focusable(d.history) {
		t.Fatal("clicking History did not close the list and focus History")
	}
	click(d.fHost.InputX()+1, d.fHost.Bounds().Y)
	if d.focusedWidget() != focusable(d.fHost) {
		t.Fatal("a declined overlay click captured the next fresh field click")
	}
}

// An open list owns a right-click over the field it covers.
func TestConnectFormOverlayOwnsRightClick(t *testing.T) {
	d := twoPaneConnectDialog(t)
	d.focusWidget(d.ddAuth)
	d.HandleKey(tcell.NewEventKey(tcell.KeyF4, "", 0))
	d.Draw(d.app.screen)
	if !d.tabs.OverlayActive() {
		t.Fatal("fixture did not open the Authentication list")
	}
	x, y := d.fHost.InputX()+1, d.fHost.Bounds().Y
	d.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button2, 0))
	d.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, 0))
	if !d.tabs.OverlayActive() || d.focusedWidget() != focusable(d.ddAuth) {
		t.Fatal("right-click passed through the open list to another field")
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyEscape, "", 0))
	if d.tabs.OverlayActive() || !d.Visible() || d.usingEntra() {
		t.Fatal("Escape did not dismiss only the Authentication list")
	}
	x, y = d.fRootCert.InputX()+1, d.fRootCert.Bounds().Y
	d.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, 0))
	d.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, 0))
	if d.focusedWidget() != focusable(d.fRootCert) {
		t.Fatal("the dismissed overlay captured the next fresh field click")
	}
}

// Browsing the Authentication list leaves the form as it is; the pick lays
// it out once the list closes.
func TestConnectAuthenticationFollowsTheClosedList(t *testing.T) {
	d := twoPaneConnectDialog(t)
	d.focusWidget(d.ddAuth)
	d.HandleKey(tcell.NewEventKey(tcell.KeyF4, "", 0))
	d.HandleKey(tcell.NewEventKey(tcell.KeyDown, "", 0))
	if !d.ddAuth.OverlayActive() || d.usingEntra() || connectReachable(d, d.fTenant) {
		t.Fatal("browsing the open list rebuilt the form under it")
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if d.ddAuth.OverlayActive() || d.auth != config.AuthEntraMFA || !connectReachable(d, d.fTenant) ||
		connectReachable(d, d.fPassword) || d.focusedWidget() != focusable(d.ddAuth) {
		t.Fatalf("after the pick: open %v, auth %v, focus %T", d.ddAuth.OverlayActive(), d.auth, d.focusedWidget())
	}
	if len(d.tabs.Segments()) != 1 || connectReachable(d, d.history) {
		t.Error("Entra kept the string tab or History")
	}
}

// Pages switch with Ctrl+PgUp/PgDn wherever focus is, without taking it from
// the shared editor or the button row; Tab leaves the string's page rather
// than indenting it.
func TestConnectHostedPagesKeepSharedAndButtonFocus(t *testing.T) {
	a, d := newConnectApp(t)
	d.Show()
	defer d.Hide()
	a.modals.Sync()
	d.fHost.SetValue("hosted-server")
	d.fExtraProps.SetText("search_path=app")
	d.focusWidget(d.fExtraProps)
	d.fExtraProps.SelectAll()
	key := func(k tcell.Key) { a.handleKey(tcell.NewEventKey(k, "", tcell.ModCtrl)) }
	key(tcell.KeyPgDn)
	d.Draw(a.screen)
	if d.tabs.ActiveContent() != d.connStrPage || !strings.Contains(d.fConnStr.Text(), "hosted-server") {
		t.Fatal("Ctrl+PgDn did not host the populated string")
	}
	if d.FocusedClipboardTarget() != d.fExtraProps || d.fExtraProps.SelectedText() != "search_path=app" {
		t.Fatal("switching pages lost the shared editor's focus or selection")
	}
	key(tcell.KeyPgDn)
	key(tcell.KeyPgDn)
	if d.tab() != connectTabSSH {
		t.Fatal("Ctrl+PgDn wrapped rather than staying on SSH Tunnel")
	}
	key(tcell.KeyPgUp)
	if !d.fExtraProps.Focused() || d.properties.Focused() || d.fConnStr.Focused() {
		t.Fatal("the page stole focus from the shared editor")
	}
	d.setFocus(len(d.focusable))
	key(tcell.KeyPgDn)
	if !d.onButtons() || d.fConnStr.Focused() {
		t.Fatal("global page navigation stole button-row focus")
	}
	d.focusWidget(d.fConnStr)
	a.handleKey(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if d.focusedWidget() != focusable(d.fExtraProps) || strings.Contains(d.fConnStr.Text(), "\t") {
		t.Fatalf("Tab from the string: focus %T, text %q", d.focusedWidget(), d.fConnStr.Text())
	}
}

// A short terminal scrolls the form; a resize retires a held press instead
// of handing it to a different tab; restoring the size restores the layout.
func TestConnectHostedFormScrollResizeAndHeldInput(t *testing.T) {
	d := twoPaneConnectDialog(t)
	screen := screenOf(d.app)
	d.fHost.SetValue("abcdefgh")
	screen.SetSize(140, 22)
	d.Relayout()
	d.focusWidget(d.ddService)
	d.Draw(screen)
	r := d.ddService.Bounds()
	if !d.tabs.Rects().Content.Contains(r.X, r.Y) || !strings.Contains(screenRow(screen, r.Y, r.X, r.Right()), "Service") {
		t.Fatalf("the short form did not scroll its last field into view:\n%s", screen.Snapshot())
	}
	d.focusWidget(d.fHost)
	d.Draw(screen)
	r = d.fHost.Bounds()
	d.HandleMouse(tcell.NewEventMouse(d.fHost.InputX()+1, r.Y, tcell.Button1, 0))
	if !d.tabs.MouseCaptured() {
		t.Fatal("the native field did not capture its press")
	}
	screen.SetSize(72, 20)
	d.Relayout()
	d.Draw(screen)
	segs := d.tabs.Segments()
	if len(segs) != 3 || len(segs[1]) == 0 {
		t.Fatal("fixture requires all three actual tabs after the narrow resize")
	}
	x, y := segs[1][0].X+1, d.tabs.Rects().Tabs.Y
	d.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, 0))
	if d.tab() != connectTabProperties || d.fHost.Value() != "abcdefgh" {
		t.Fatal("a resize transferred held field input onto a different tab")
	}
	d.HandleMouse(tcell.NewEventMouse(-1, -1, tcell.ButtonNone, 0))
	d.HandleMouse(tcell.NewEventMouse(x, y, tcell.Button1, 0))
	d.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, 0))
	if d.tabs.ActiveContent() != d.connStrPage {
		t.Fatal("a fresh tab click did not work after the discarded drag")
	}
	for _, size := range [][2]int{{24, 8}, {140, 40}} {
		screen.SetSize(size[0], size[1])
		d.Relayout()
		d.Draw(screen)
	}
	d.setTab(connectTabProperties)
	d.focusWidget(d.fHost)
	d.Draw(screen)
	if !d.twoPane || d.fHost.Value() != "abcdefgh" || !strings.HasPrefix(drawnFieldText(d.fHost), "abcdefgh") {
		t.Fatal("restoring the terminal lost the form's layout or field state")
	}
}

// A resize ends a drag in the shared editor rather than continuing it at the
// new geometry; a fresh drag works after.
func TestConnectResizeRetiresSharedEditorDrag(t *testing.T) {
	d := twoPaneConnectDialog(t)
	screen := screenOf(d.app)
	d.fExtraProps.SetText("abcdefgh")
	d.Draw(screen)
	r := d.fExtraProps.Bounds()
	d.HandleMouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.Button1, 0))
	d.HandleMouse(tcell.NewEventMouse(r.X+4, r.Y, tcell.Button1, 0))
	selected := d.fExtraProps.SelectedText()
	if selected == "" {
		t.Fatal("fixture did not select shared editor text")
	}
	screen.SetSize(72, 20)
	d.Relayout()
	d.Draw(screen)
	r = d.fExtraProps.Bounds()
	d.HandleMouse(tcell.NewEventMouse(r.X+7, r.Y, tcell.Button1, 0))
	if d.fExtraProps.SelectedText() != selected {
		t.Fatal("resize continued a shared editor drag at its new geometry")
	}
	d.HandleMouse(tcell.NewEventMouse(-1, -1, tcell.ButtonNone, 0))
	d.HandleMouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.Button1, 0))
	d.HandleMouse(tcell.NewEventMouse(r.X+3, r.Y, tcell.Button1, 0))
	d.HandleMouse(tcell.NewEventMouse(-1, -1, tcell.ButtonNone, 0))
	if d.fExtraProps.SelectedText() == selected || d.fExtraProps.SelectedText() == "" {
		t.Fatal("fresh shared editor drag did not work after resize")
	}
}

// Drawing never rebuilds the string; leaving a field does.
func TestConnectDrawDoesNotRebuildTheString(t *testing.T) {
	d := twoPaneConnectDialog(t)
	d.focusWidget(d.fHost)
	d.fHost.SetValue("before-blur")
	before := d.fConnStr.Text()
	d.Draw(d.app.screen)
	d.Draw(d.app.screen)
	if d.fConnStr.Text() != before {
		t.Fatal("drawing rebuilt the connection string")
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if !strings.Contains(d.fConnStr.Text(), "before-blur") {
		t.Fatal("leaving a borrowed field did not refresh the masked string")
	}
}

// Escape on an open list closes the list only; a second closes the dialog.
func TestConnectDialogEscapeClosesAnOpenListNotTheDialog(t *testing.T) {
	for _, name := range []string{"authentication", "sslmode", "service"} {
		t.Run(name, func(t *testing.T) {
			key := func(d *ConnectDialog, k tcell.Key) { d.HandleKey(tcell.NewEventKey(k, "", tcell.ModNone)) }
			_, d := newConnectApp(t)
			d.Show()
			dd := map[string]focusable{"authentication": d.ddAuth, "sslmode": d.ddSSLMode, "service": d.ddService}[name]
			d.focusWidget(dd)
			key(d, tcell.KeyF4)
			if !d.tabs.OverlayActive() {
				t.Fatal("F4 did not open the list")
			}
			key(d, tcell.KeyEscape)
			if d.tabs.OverlayActive() || !d.Visible() {
				t.Fatalf("after Escape: list open %v, dialog visible %v; want closed list, open dialog",
					d.tabs.OverlayActive(), d.Visible())
			}
			key(d, tcell.KeyEscape)
			if d.Visible() {
				t.Error("a second Escape left the dialog open")
			}
		})
	}
}

// Picking an SSL Mode or Service refreshes the string without a blur.
func TestConnectChoicesRefreshTheString(t *testing.T) {
	d := twoPaneConnectDialog(t)
	d.fHost.SetValue("db1")
	d.focusWidget(d.ddSSLMode)
	d.HandleKey(tcell.NewEventKey(tcell.KeyF4, "", 0))
	for d.sslMode() != "require" {
		d.HandleKey(tcell.NewEventKey(tcell.KeyDown, "", 0))
	}
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if got := d.fConnStr.Text(); !strings.Contains(got, "sslmode=require") {
		t.Errorf("after picking require the string is %q", got)
	}
	d.focusWidget(d.ddService)
	d.HandleKey(tcell.NewEventKey(tcell.KeyF4, "", 0))
	d.HandleKey(tcell.NewEventKey(tcell.KeyDown, "", 0))
	d.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if got := d.fConnStr.Text(); d.service() == "" || !strings.Contains(got, "service="+d.service()) {
		t.Errorf("after picking service %q the string is %q", d.service(), got)
	}
}

// A terminal wide enough for two panes but too short for a History row must
// not leave the empty list as the first stop: Down and Enter there would pick
// and connect to a saved entry nobody can see.
func TestConnectDialogShortTerminalKeepsAnEmptyHistoryOutOfTheRing(t *testing.T) {
	a, d := newConnectApp(t, config.Connection{Host: "unseen", User: "u"}, config.Connection{Host: "other", User: "u"})
	scr := screenOf(a)
	scr.SetSize(120, 7)
	d.Show()
	defer d.Hide()
	d.layoutFields()

	if !d.twoPane || d.history.Bounds().H != 0 {
		t.Fatalf("setup: twoPane=%v History rows=%d, want two panes with no History row",
			d.twoPane, d.history.Bounds().H)
	}
	if i := dialogs.IndexOfFocusable(d.focusable, d.history); i >= 0 {
		t.Errorf("an empty History pane is in the focus ring at %d", i)
	}
	if d.focusedWidget() != focusable(d.fHost) {
		t.Errorf("focus = %T, want the Host field", d.focusedWidget())
	}
	before := d.history.Selected()
	d.HandleKey(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone))
	if got := d.history.Selected(); got != before {
		t.Errorf("Down moved the unseen History selection %d -> %d", before, got)
	}

	// Growing the terminal gives History rows, and the ring takes it back.
	scr.SetSize(120, 30)
	d.Relayout()
	d.layoutFields()
	if d.history.Bounds().H == 0 || dialogs.IndexOfFocusable(d.focusable, d.history) < 0 {
		t.Errorf("History has %d rows but is not in the focus ring", d.history.Bounds().H)
	}
}
